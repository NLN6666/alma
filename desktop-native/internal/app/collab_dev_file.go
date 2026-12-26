package app

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/egoist/mygo/ui/editor"
)

const devLimit = 512 << 10

var (
	errDevPath     = errors.New("文件不可用。仅支持工作树内的普通文件和目录，不跟随链接。")
	errDevText     = errors.New("仅支持不超过 512 KiB 的 UTF-8 文本，不能包含混合换行。")
	errDevConflict = errors.New("磁盘内容已变化，未覆盖文件。请比较后再决定。")
	devSaveMu      sync.Mutex // serialize the final compare/replace across windows
)

func devEnabled() bool { return os.Getenv("ALMA_DISABLE_COLLAB_DEV") != "1" }

type devFile struct {
	state      editor.State
	base, disk string
	diff       *editor.DiffState
	diffLabel  string
	checked    uint64
	modified   bool
	result     string
	diagnosed  uint64
}

func devBuffer(name, text string) *editor.Buffer {
	b := editor.NewBuffer(text)
	b.SetLanguage(editor.LanguageFor(name))
	return b
}

func newDevFile(name, text string) *devFile {
	return &devFile{base: text, disk: text, state: editor.State{Buffer: devBuffer(name, text), Label: name, SoftWrap: true}}
}

func (d *devFile) contents() string {
	var out strings.Builder
	d.state.Buffer.WriteTo(&out)
	return out.String()
}

func (d *devFile) compare(text string) {
	d.disk = text
	d.diffLabel = "磁盘"
	d.diff = &editor.DiffState{Old: devBuffer(d.state.Label, text), New: d.state.Buffer, Wrap: true}
}

func (d *devFile) dirty() bool {
	if v := d.state.Buffer.Version(); v != d.checked {
		d.checked, d.modified = v, d.state.Buffer.Modified()
	}
	return d.modified
}

func (d *devFile) keepDraft() {
	draft := d.state.Buffer.String()
	next := newDevFile(d.state.Label, d.disk)
	next.state.Buffer.Set(draft)
	*d = *next
}

// Never use a path from the page. Even a previously listed component can
// have been replaced by a junction between selection and save.
func devStat(root *os.Root, name string) (os.FileInfo, error) {
	if !filepath.IsLocal(name) || filepath.Clean(name) != name || strings.ContainsAny(name, "\x00\r\n:") {
		return nil, errDevPath
	}
	var st os.FileInfo
	part := ""
	for _, component := range strings.Split(name, string(filepath.Separator)) {
		if strings.EqualFold(strings.TrimRight(component, " ."), ".git") {
			return nil, errDevPath
		}
		part = filepath.Join(part, component)
		var err error
		st, err = root.Lstat(part)
		if err != nil || (!st.IsDir() && !st.Mode().IsRegular()) {
			return nil, errDevPath
		}
	}
	return st, nil
}

func devList(root *os.Root, name string) ([]os.DirEntry, error) {
	st, err := devStat(root, name)
	if err != nil || !st.IsDir() {
		return nil, errDevPath
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, errDevPath
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, errDevPath
	}
	out := entries[:0]
	for _, e := range entries {
		if !strings.EqualFold(e.Name(), ".git") && (e.IsDir() || e.Type().IsRegular()) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir() != out[j].IsDir() {
			return out[i].IsDir()
		}
		return out[i].Name() < out[j].Name()
	})
	return out, nil
}

func devText(s string) bool {
	crlf := strings.Count(s, "\r\n")
	return len(s) <= devLimit && utf8.ValidString(s) && !strings.ContainsRune(s, 0) && strings.Count(s, "\r") == crlf && (crlf == 0 || strings.Count(s, "\n") == crlf)
}

func devRead(root *os.Root, name string) (string, error) {
	st, err := devStat(root, name)
	if err != nil || !st.Mode().IsRegular() {
		return "", errDevPath
	}
	if st.Size() > devLimit {
		return "", errDevText
	}
	f, err := root.Open(name)
	if err != nil {
		return "", errDevPath
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, devLimit+1))
	if err != nil {
		return "", errDevPath
	}
	text := string(data)
	if !devText(text) {
		return "", errDevText
	}
	return text, nil
}

func devSave(ctx context.Context, root *os.Root, name, base, next string) (string, error) {
	if !devText(next) {
		return "", errDevText
	}
	st, err := devStat(root, name)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0222 == 0 {
		return "", errDevPath
	}
	tmp := filepath.Join(filepath.Dir(name), ".alma-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	defer root.Remove(tmp)
	_, err = f.WriteString(next)
	if err == nil {
		err = f.Chmod(st.Mode().Perm())
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	devSaveMu.Lock()
	defer devSaveMu.Unlock()
	disk, err := devRead(root, name)
	if err != nil {
		return "", err
	}
	if disk != base {
		return disk, errDevConflict
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	return next, root.Rename(tmp, name)
}

package app

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	centerUploadAttachments = 10 // CollabPanel's task comment limit
	centerUploadBytes       = 50 << 20
	centerUploadFileLimit   = 256
	centerUploadEntryLimit  = 8192
	centerUploadPathLimit   = 512
)

var errCenterUploadLimit = errors.New("local selection exceeds publication limits")
var errCenterUploadCollision = errors.New("selected folder contains ambiguous names")

// Only approved relative names and the exact bytes collected for the preview
// leave this layer. Local paths are not kept in the draft or in retry state.
type centerLocalFile struct {
	name string
	data []byte
}

type centerLocalGroup struct {
	name   string
	folder bool
	files  []centerLocalFile
}

func centerUploadComponent(name string) bool {
	if name == "" || !utf8.ValidString(name) || name[0] == '.' || strings.TrimSpace(name) != name ||
		strings.HasSuffix(name, ".") || len(name) > 512 {
		return false
	}
	units := 0
	for _, ch := range name {
		units++
		if ch > 0xffff {
			units++
		}
		if units > 176 || unicode.IsControl(ch) || unicode.Is(unicode.Cf, ch) || strings.ContainsRune(`/\:"<>|?*%`, ch) {
			return false
		}
	}
	return true
}

func centerUploadPrivate(name string) bool {
	name = strings.ToLower(name)
	switch path.Ext(name) {
	case ".env", ".key", ".pem", ".p12", ".pfx", ".ppk", ".kdbx", ".jks", ".sqlite", ".sqlite3", ".db", ".bak":
		return true
	}
	stem := strings.TrimSuffix(name, path.Ext(name))
	for _, part := range strings.FieldsFunc(stem, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		switch part {
		case "password", "passwords", "secret", "secrets", "credential", "credentials", "private", "token", "tokens", "keychain", "keystore", "netrc", "htpasswd":
			return true
		}
	}
	switch stem {
	case "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "authorized_keys", "known_hosts", "login data", "cookies", "thumbs", "desktop", "node_modules", "appdata":
		return true
	}
	return false
}

func centerUploadAllowedFile(name string, inFolder bool) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".txt", ".md", ".csv", ".c", ".h", ".cc", ".cpp", ".cxx", ".hh", ".hpp", ".hxx", ".cs", ".py", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs", ".json", ".yaml", ".yml", ".xml",
		".png", ".jpg", ".jpeg", ".webp", ".pdf", ".docx", ".xlsx":
		return true
	case ".go", ".rs", ".java", ".kt", ".swift", ".rb", ".php", ".sh", ".ps1", ".css", ".html", ".sql", ".toml", ".ini", ".svelte", ".vue":
		return inFolder
	default:
		// Do not smuggle an unreviewed nested archive or arbitrary file into a folder.
		return false
	}
}

// A selected path may itself be a link or have a linked ancestor. Inspect the
// path before opening it; afresh after capture as well, so replacement or a
// reparse point cannot turn an approved relative name into an outside read.
func centerUploadPathInfo(full string) (fs.FileInfo, error) {
	if !filepath.IsAbs(full) || strings.HasPrefix(full, `\\`) {
		return nil, errCenterResource
	}
	var original fs.FileInfo
	for dir := full; ; dir = filepath.Dir(dir) {
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		name := filepath.Base(dir)
		// System-managed temporary folders can have a private system directory
		// as an ancestor. Neither directory itself is a valid selection.
		systemAncestor := dir != full && (dir == "/private" || strings.EqualFold(name, "AppData"))
		if !centerUploadComponent(name) || (centerUploadPrivate(name) && !systemAncestor) {
			return nil, errCenterResource
		}
		info, err := os.Lstat(dir)
		if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) || (dir != full && !info.IsDir()) ||
			centerUploadPlatformHidden(info, dir == full) {
			return nil, errCenterResource
		}
		if original == nil {
			original = info
		}
	}
	if original == nil {
		return nil, errCenterResource
	}
	return original, nil
}

func centerUploadRead(ctx context.Context, root *os.Root, rel, full string, info fs.FileInfo, budget int64) ([]byte, error) {
	if info.Size() < 0 || info.Size() > budget {
		return nil, errCenterUploadLimit
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, errCenterResource
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) || opened.Size() != info.Size() || !opened.ModTime().Equal(info.ModTime()) {
		return nil, errCenterResource
	}
	current, err := centerUploadPathInfo(full)
	if err != nil || !os.SameFile(current, opened) {
		return nil, errCenterResource
	}
	data := make([]byte, int(info.Size()))
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, errCenterResource
	}
	current, err = centerUploadPathInfo(full)
	if err != nil || !os.SameFile(current, opened) || current.Size() != info.Size() || !current.ModTime().Equal(info.ModTime()) {
		return nil, errCenterResource
	}
	return data, ctx.Err()
}

func centerScanUpload(ctx context.Context, paths []string) (groups []centerLocalGroup, skipped int, err error) {
	if len(paths) > centerUploadAttachments {
		return nil, 0, errCenterUploadLimit
	}
	var entries, files int
	var used int64
	seen := make(map[string]bool, len(paths))
	for _, raw := range paths {
		if err := ctx.Err(); err != nil {
			return nil, skipped, err
		}
		full := filepath.Clean(raw)
		info, err := centerUploadPathInfo(full)
		if err != nil || seen[full] {
			skipped++
			continue
		}
		seen[full] = true
		group := centerLocalGroup{name: filepath.Base(full), folder: info.IsDir()}
		add := func(root *os.Root, rel, name string, fi fs.FileInfo) error {
			if !centerUploadAllowedFile(name, group.folder) || (!group.folder && fi.Size() == 0) {
				skipped++
				return nil
			}
			if files == centerUploadFileLimit {
				return errCenterUploadLimit
			}
			entry := full
			if group.folder {
				entry = filepath.Join(full, rel)
			}
			data, err := centerUploadRead(ctx, root, rel, entry, fi, centerUploadBytes-used)
			if err != nil {
				return err
			}
			group.files = append(group.files, centerLocalFile{name: name, data: data})
			files++
			used += int64(len(data))
			return nil
		}
		base := full
		if !group.folder {
			base = filepath.Dir(full)
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			return nil, skipped, errCenterResource
		}
		if group.folder {
			err = centerWalkUpload(ctx, root, full, ".", info, &entries, &skipped, add)
		} else {
			err = add(root, group.name, group.name, info)
		}
		root.Close()
		if err != nil {
			return nil, skipped, err
		}
		if len(group.files) == 0 {
			continue
		}
		if group.folder {
			group.name += ".zip"
		}
		groups = append(groups, group)
	}
	return groups, skipped, nil
}

// Read directory entries in bounded batches, rather than sorting an entire
// directory before noticing the preview limit. Sort approved names for display
// and archive creation separately.
func centerWalkUpload(ctx context.Context, root *os.Root, base, dir string, expected fs.FileInfo, entries, skipped *int, add func(*os.Root, string, string, fs.FileInfo) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	folder, err := root.Open(dir)
	if err != nil {
		return errCenterResource
	}
	defer folder.Close()
	opened, err := folder.Stat()
	checked, checkErr := centerUploadPathInfo(filepath.Join(base, dir))
	if err != nil || checkErr != nil || !opened.IsDir() || !os.SameFile(expected, opened) || !os.SameFile(checked, opened) {
		return errCenterResource
	}
	for {
		batch, readErr := folder.ReadDir(64)
		for _, entry := range batch {
			(*entries)++
			if *entries > centerUploadEntryLimit {
				return errCenterUploadLimit
			}
			name := entry.Name()
			if !centerUploadComponent(name) || centerUploadPrivate(name) {
				(*skipped)++
				continue
			}
			rel := filepath.Join(dir, name)
			wire := filepath.ToSlash(rel)
			if len(wire) > centerUploadPathLimit || strings.Count(wire, "/") >= 64 {
				return errCenterUploadLimit
			}
			info, err := root.Lstat(rel)
			if err != nil {
				return errCenterResource
			}
			if centerUploadPlatformHidden(info, true) {
				(*skipped)++
				continue
			}
			switch {
			case info.IsDir():
				if err := centerWalkUpload(ctx, root, base, rel, info, entries, skipped, add); err != nil {
					return err
				}
			case info.Mode().IsRegular():
				if err := add(root, rel, wire, info); err != nil {
					return err
				}
			default:
				(*skipped)++
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				return nil
			}
			return errCenterResource
		}
	}
}

func centerPackUpload(ctx context.Context, files []centerLocalFile) ([]byte, error) {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	seen := make(map[string]string, len(files))
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Panel's ZIP validation and the viewer compare paths case-insensitively.
		for name := file.name; name != "."; name = path.Dir(name) {
			folded := strings.ToUpper(name)
			if previous, ok := seen[folded]; ok && (previous != name || name == file.name) {
				return nil, errCenterUploadCollision
			}
			seen[folded] = name
		}
		entry, err := w.Create(file.name)
		if err != nil {
			return nil, err
		}
		if _, err := entry.Write(file.data); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	if b.Len() > centerUploadBytes {
		return nil, errCenterUploadLimit
	}
	return b.Bytes(), nil
}

func centerSortUpload(groups []centerLocalGroup) {
	for _, g := range groups {
		sort.Slice(g.files, func(i, j int) bool { return g.files[i].name < g.files[j].name })
	}
}

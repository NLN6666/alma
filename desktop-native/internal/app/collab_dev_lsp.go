package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"net/url"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui/editor"
)

func devLanguage(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".c":
		return "c"
	case ".cc", ".cpp", ".cxx", ".h", ".hh", ".hpp", ".hxx":
		return "cpp"
	}
	return ""
}

func devURI(path string) string {
	return (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(path), "/")}).String()
}

type devPosition struct{ Line, Character int }

func (p devPosition) offset(s editor.Snapshot) int {
	if p.Line < 0 {
		return 0
	}
	if p.Line >= s.LineCount() {
		return s.Len()
	}
	return min(s.LineStart(p.Line)+max(0, p.Character), s.LineEnd(p.Line))
}

// One local stdio session per explicit check. clangd's UTF-8 positions
// match MyGo byte offsets. Do not share indexes or accept workspace edits.
func devDiagnostics(ctx context.Context, dir, name string, s editor.Snapshot) ([]editor.Diagnostic, error) {
	lang := devLanguage(name)
	if lang == "" || s.Len() > devLimit {
		return nil, errDevText
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "clangd", "--background-index=false", "--enable-config=false", "--offset-encoding=utf-8", "--pch-storage=memory")
	cmd.Dir = dir
	edNoConsole(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, errors.New("无法启动本机 clangd，请检查 PATH。")
	}
	defer func() { in.Close(); cancel(); cmd.Wait() }()
	uri := devURI(filepath.Join(dir, name))
	send := func(id int, method string, params any) error {
		m := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
		if id != 0 {
			m["id"] = id
		}
		data, e := json.Marshal(m)
		if e != nil {
			return e
		}
		_, e = fmt.Fprintf(in, "Content-Length: %d\r\n\r\n%s", len(data), data)
		return e
	}
	if err = send(1, "initialize", map[string]any{"rootUri": devURI(dir), "capabilities": struct{}{}}); err != nil {
		return nil, err
	}
	r := textproto.NewReader(bufio.NewReader(out))
	opened := false
	for {
		h, e := r.ReadMIMEHeader()
		if e != nil {
			return nil, errors.New("clangd 未返回诊断结果，可能已退出或超时。")
		}
		n, e := strconv.Atoi(h.Get("Content-Length"))
		if e != nil || n <= 0 || n > 4<<20 {
			return nil, errors.New("clangd 消息长度无效。")
		}
		data := make([]byte, n)
		if _, e = io.ReadFull(r.R, data); e != nil {
			return nil, e
		}
		var m struct {
			ID     json.RawMessage
			Method string
			Result json.RawMessage
			Params struct {
				URI         string
				Version     *int
				Diagnostics []struct {
					Range           struct{ Start, End devPosition }
					Severity        int
					Message, Source string
				}
			}
		}
		if e = json.Unmarshal(data, &m); e != nil {
			return nil, e
		}
		if !opened && string(m.ID) == "1" && m.Method == "" {
			if len(m.Result) == 0 {
				return nil, errors.New("clangd 初始化失败。")
			}
			if e = send(0, "initialized", struct{}{}); e != nil {
				return nil, e
			}
			if e = send(0, "textDocument/didOpen", map[string]any{"textDocument": map[string]any{"uri": uri, "languageId": lang, "version": 1, "text": s.String()}}); e != nil {
				return nil, e
			}
			opened = true
		}
		p := m.Params
		if !opened || m.Method != "textDocument/publishDiagnostics" || p.Version != nil && *p.Version != 1 {
			continue
		}
		u, e := url.Parse(p.URI)
		if e != nil || u.Scheme != "file" || u.Host != "" || !strings.EqualFold(u.Path, "/"+strings.TrimPrefix(filepath.ToSlash(filepath.Join(dir, name)), "/")) {
			continue
		}
		var ds []editor.Diagnostic
		for _, d := range p.Diagnostics {
			start, end := d.Range.Start.offset(s), d.Range.End.offset(s)
			ds = append(ds, editor.Diagnostic{Start: start, End: max(start, end), Severity: editor.Severity(min(3, max(0, d.Severity-1))), Source: d.Source, Message: d.Message})
		}
		return ds, nil
	}
}

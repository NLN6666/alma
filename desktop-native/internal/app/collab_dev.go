package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/yetone/alma/desktop-native/internal/api"
)

type devScope struct{ account, project, task, workspace, path, branch string }

func (f *linkFlow) devKey() devScope {
	return devScope{f.key, f.target.Project, f.target.Task, f.tree.Workspace, f.tree.Path, f.tree.Branch}
}

type devDesk struct {
	client                           *api.Client
	files                            map[string]*devFile
	entries                          []os.DirEntry
	list                             ui.ListState
	dir, active, op, arg             string
	terminal                         *artState
	showTerm, hidden, blurred, check bool
	confirm                          string
}

// Only local edits survive a navigation. Reopen under the same account,
// task and actual worktree, after fresh authorization and a fresh disk read.
func (s *collabState) parkDev(f *linkFlow) {
	d := f.dev
	d.stopTerm()
	for name, file := range d.files {
		if !file.state.Buffer.Modified() {
			delete(d.files, name)
			continue
		}
		file.diff = nil
	}
	if len(d.files) > 0 {
		if s.devDrafts == nil {
			s.devDrafts = make(map[devScope]map[string]*devFile)
		}
		s.devDrafts[f.devKey()] = d.files
	}
}

func killDevTerm(client *api.Client, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = client.ArtTerminalKill(ctx, id)
}
func (d *devDesk) stopTerm() {
	if d.terminal == nil {
		return
	}
	st := &d.terminal.term
	go killDevTerm(d.client, st.active)
	st.closeAll()
	d.terminal = nil
	d.showTerm = false
}

func (a *App) devRequest(f *linkFlow, op, arg string) {
	if f.busy || a.collab.pending.ID != "" || !a.linkActive(f) {
		return
	}
	f.dev.op, f.dev.arg, f.dev.confirm = op, arg, ""
	a.loadLink(f, f.tree.Workspace, "dev")
}

func (a *App) runDev(f *linkFlow) {
	d := f.dev
	if d.client != a.client || !devEnabled() {
		a.collab.dropFlow()
		return
	}
	if d.files == nil {
		d.files = a.collab.devDrafts[f.devKey()]
		delete(a.collab.devDrafts, f.devKey())
		if d.files == nil {
			d.files = make(map[string]*devFile)
		}
	}
	op, name, t := d.op, d.arg, f.tree
	file := d.files[name]
	var base, next string
	var snap editor.Snapshot
	var line int
	if file != nil {
		base = file.base
		if op == "save" {
			next = file.contents()
		}
		if op == "diagnose" {
			snap = file.state.Buffer.Snapshot()
		}
		if op == "vscode" || op == "vs" {
			line = file.state.CursorPos().Line + 1
		}
	}
	ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
	f.cancel, f.busy = cancel, true
	go func() {
		defer cancel()
		var entries []os.DirEntry
		var disk, id, head string
		var diagnostics []editor.Diagnostic
		run := func() error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			root, err := os.OpenRoot(t.Path)
			if err != nil {
				return errDevPath
			}
			defer root.Close()
			switch op {
			case "list":
				entries, err = devList(root, name)
			case "terminal":
				id, err = d.client.ArtTerminalCreateIn(ctx, t.Workspace, "", "Alma · 轻量开发", t.Path)
			case "save":
				disk, err = devSave(ctx, root, name, base, next)
			default:
				disk, err = devRead(root, name)
				if err != nil {
					return err
				}
				if file != nil && disk != base && op != "reload" {
					return errDevConflict
				}
				switch op {
				case "diagnose":
					diagnostics, err = devDiagnostics(ctx, t.Path, name, snap)
				case "vscode", "vs":
					err = devIDE(op, t.Path, name, line)
				case "head":
					var out workOutput
					cmd := exec.CommandContext(ctx, "git", "-C", t.Path, "show", "HEAD:"+filepath.ToSlash(name))
					cmd.Stdout = &out
					if cmd.Run() != nil || out.overflow || !devText(out.buf.String()) {
						return errors.New("无法读取 HEAD 中的文本版本，请改用磁盘对比。")
					}
					head = out.buf.String()
				}
			}
			return err
		}
		err := run()
		a.update(func() {
			if !a.linkActive(f) || f.dev != d || !a.tpTrusted(t.Root) || d.client != a.client {
				if id != "" {
					go killDevTerm(d.client, id)
				}
				if a.collab.links.flow == f {
					a.collab.dropFlow()
				}
				return
			}
			f.busy = false
			if err != nil {
				f.notice = err.Error()
				if err == errDevConflict {
					d.active = name
					d.showTerm = false
					file.compare(disk)
				}
				return
			}
			switch op {
			case "list":
				d.dir, d.entries, d.list = name, entries, ui.ListState{}
			case "terminal":
				if id == "" {
					f.notice = "终端未返回会话标识。"
					return
				}
				d.terminal = &artState{wsID: t.Workspace, client: d.client}
				ss := &artTermSession{id: id, name: "轻量开发", mouseBtn: -1}
				st := &d.terminal.term
				st.sessions, st.active, st.focusReq = []*artTermSession{ss}, id, true
				a.connectTermWith(ss, d.client)
				d.showTerm = true
			case "open", "reload", "check":
				if file == nil || op == "reload" {
					d.files[name] = newDevFile(name, disk)
				} else if file.disk != disk {
					file.disk = disk
					file.diff = nil
				}
				d.active = name
				d.showTerm = false
			case "save":
				file.base, file.disk, file.diff = disk, disk, nil
				file.state.Buffer.MarkSaved()
				file.modified = false
				f.notice = "已保存 · " + name
			case "diff":
				file.compare(disk)
			case "head":
				file.diffLabel = "HEAD"
				file.diff = &editor.DiffState{Old: devBuffer(name, head), New: file.state.Buffer, Wrap: true}
			case "diagnose":
				if snap.Version() != file.state.Buffer.Version() {
					return
				}
				file.state.SetDiagnostics(snap.Version(), diagnostics)
				file.diagnosed = snap.Version()
				file.result = "clangd · " + itoa(len(diagnostics)) + " 条诊断"
				if len(diagnostics) > 0 {
					file.result += " · " + diagnostics[0].Message
				}
			case "vscode", "vs":
				f.notice = "已请求外部 IDE 打开磁盘版本。返回后将重新比较。"
			}
		})
	}()
}

func devIDE(kind, dir, name string, line int) error {
	path := filepath.Join(dir, name)
	if kind == "vs" {
		if p, e := exec.LookPath("devenv.exe"); e == nil {
			return edRun(p, "/Edit", path, "/Command", "Edit.GoTo "+strconv.Itoa(line))
		}
		return errors.New("未在 PATH 找到 Visual Studio 的 devenv.exe。")
	}
	argv, _ := edAtCommand(runtime.GOOS, "vscode", path, line, 0)
	if len(argv) > 0 && (runtime.GOOS != "windows" || strings.EqualFold(filepath.Ext(argv[0]), ".exe")) {
		return edRun(argv[0], argv[1:]...)
	}
	return errors.New("未找到 VS Code，请检查本机 code 命令。")
}

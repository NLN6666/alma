package app

import (
	"maps"
	"path/filepath"
	"slices"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) devView(c *ui.Context, p *theme.Palette, f *linkFlow) {
	d := f.dev
	file := d.files[d.active]
	if !c.WindowFocused() {
		d.blurred = true
	} else if d.blurred {
		d.blurred = false
		d.check = true
	}
	if d.check && !f.busy && !d.showTerm && file != nil {
		d.check = false
		a.devRequest(f, "check", d.active)
	}
	btn := func(key, label string, v btnVariant) bool {
		return mgBtn(c.Key(key), p, btnOpt{Label: label, V: v, Sm: true, Disabled: f.busy}).Clicked()
	}
	text := func(s string) { ui.Text(c, s).TextColor(p.Foreground).FontSize(13).MaxLines(2).MinWidth(0).Shrink(1) }
	request := func(op string) { a.devRequest(f, op, d.active) }
	cp := a.collabTheme(p)
	ui.Column(c.Key("dev")).Grow(1).FillWidth().MinHeight(0).Padding(12).Gap(10).Background(cp.shell).Children(func() {
		ui.Row(c).FillWidth().Padding(6, 10).Gap(6).AlignItems(ui.Center).Radius(10).Background(cp.surface).Border(1, cp.line).Children(func() {
			if mgBtn(c.Key("back"), p, btnOpt{Label: "返回任务", V: btnGhost, Icon: cpIcArrowLeft, Sm: true}).Clicked() {
				a.collab.dropFlow()
				return
			}
			if btn("toggle", "文件", btnOutline) {
				d.hidden = !d.hidden
			}
			text(f.tree.Path + "  ·  " + f.tree.Branch + "  ·  任务 " + f.target.Task)
			ui.Box(c).Grow(1)
			if d.terminal == nil {
				if btn("term", "新建终端", btnOutline) {
					a.devRequest(f, "terminal", "")
				}
			} else {
				label := "显示终端"
				if d.showTerm {
					label = "返回编辑器"
				}
				if btn("toggle-term", label, btnOutline) {
					d.showTerm = !d.showTerm
					d.check = true
					d.terminal.term.focusReq = d.showTerm
				}
				if btn("kill", "结束终端", btnGhost) {
					d.stopTerm()
					d.check = true
				}
			}
		})
		if f.notice != "" {
			text(f.notice)
		}
		if f.busy {
			text("正在核对任务、工作树和操作权限…")
			return
		}
		ui.Row(c).Grow(1).FillWidth().MinHeight(0).Gap(10).Children(func() {
			if !d.hidden {
				ui.Column(c.Key("files")).Width(200).FillHeight().MinHeight(0).Gap(5).Children(func() {
					if len(d.files) > 0 {
						text("已打开 · 草稿仅保留在本窗口")
						ui.Scroll(c.Key("tabs")).MaxHeight(132).FillWidth().Children(func() {
							ui.Column(c).FillWidth().Children(func() {
								for _, name := range slices.Sorted(maps.Keys(d.files)) {
									label := name
									if d.files[name].dirty() {
										label = "* " + name
									}
									v := btnGhost
									if name == d.active {
										v = btnOutline
									}
									if btn("tab:"+name, label, v) {
										a.devRequest(f, "open", name)
									}
								}
							})
						})
					}
					ui.Row(c).AlignItems(ui.Center).Gap(4).Children(func() {
						if d.dir != "." && btn("up", "上一级", btnGhost) {
							a.devRequest(f, "list", filepath.Dir(d.dir))
						}
						if btn("refresh", "刷新目录", btnGhost) {
							a.devRequest(f, "list", filepath.Clean(d.dir))
						}
					})
					text(d.dir)
					ui.List(c.Key("tree"), &d.list, len(d.entries), func(i int) {
						e := d.entries[i]
						arg := filepath.Join(d.dir, e.Name())
						label, op := e.Name(), "open"
						if e.IsDir() {
							label += "/"
							op = "list"
						}
						if btn("path:"+arg, label, btnGhost) {
							a.devRequest(f, op, arg)
						}
					}).Grow(1).FillWidth().MinHeight(0)
				})
			}
			ui.Column(c.Key("content")).Grow(1).FillHeight().MinWidth(0).MinHeight(0).Clip().Gap(6).Children(func() {
				if d.showTerm {
					ss := d.terminal.term.activeSession()
					text("本地终端 · " + ss.status + " · 离开任务时结束")
					a.artTermGrid(c.Key(ss.id), p, d.terminal, ss)
					return
				}
				if file == nil {
					text("选择文件开始编辑。支持 512 KiB 以内的 UTF-8 文本。")
					return
				}
				name := d.active
				label := name
				if file.dirty() {
					label += " · 未保存"
				}
				text(label)
				conflict := file.disk != file.base
				ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
					if !conflict && file.dirty() && (btn("save", "保存", btnPrimary) || file.state.Focused() && (c.Shortcut(ui.Ctrl, ui.KeyS) || c.Shortcut(ui.Super, ui.KeyS))) {
						request("save")
					}
					if file.diff != nil {
						if btn("edit", "编辑", btnOutline) {
							file.diff = nil
						}
					} else if btn("diff", "磁盘对比", btnOutline) {
						request("diff")
					}
					if !conflict && f.tree.Branch != "" && btn("head", "HEAD 对比", btnOutline) {
						request("head")
					}
					if btn("recheck", "检查磁盘", btnGhost) {
						request("check")
					}
					if btn("close", "关闭文件", btnGhost) {
						if file.dirty() {
							d.confirm = "close"
						} else {
							delete(d.files, name)
							d.active = ""
						}
					}
				})
				if conflict {
					text("磁盘版本已变化。左侧为磁盘，右侧为本地草稿。保留草稿不会写入文件。")
					ui.Row(c).Gap(5).Children(func() {
						if btn("keep", "保留草稿，按新版本继续编辑", btnOutline) {
							file.keepDraft()
							f.notice = ""
						}
						if btn("reload", "改用磁盘版本", btnGhost) {
							d.confirm = "reload"
						}
					})
				} else {
					ui.Row(c).Gap(5).Children(func() {
						if devLanguage(name) != "" && btn("lsp", "clangd 诊断", btnOutline) {
							file.diff = nil
							request("diagnose")
						}
						if btn("code", "VS Code", btnOutline) {
							request("vscode")
						}
						if btn("vs", "Visual Studio", btnOutline) {
							request("vs")
						}
						text("第 " + itoa(file.state.CursorPos().Line+1) + " 行 · 外部 IDE 打开磁盘版本")
					})
				}
				if d.confirm != "" {
					ui.Row(c).Gap(5).Children(func() {
						if btn("cancel", "取消", btnOutline) {
							d.confirm = ""
						}
						if btn("discard", "确认放弃当前草稿", btnGhost) {
							if d.confirm == "reload" {
								request("reload")
							} else {
								delete(d.files, name)
								d.active = ""
								d.confirm = ""
							}
						}
					})
				}
				if file.result != "" {
					if file.diagnosed == file.state.Buffer.Version() {
						text(file.result)
					} else {
						file.result = ""
						file.state.SetDiagnostics(file.state.Buffer.Version(), nil)
					}
				}
				if file.diff != nil {
					text(file.diffLabel + " → 当前编辑内容")
					editor.DiffView(c.Key("diff:"+name), file.diff).Grow(1).FillWidth().MinHeight(0)
				} else {
					editor.View(c.Key("editor:"+name), &file.state).Grow(1).FillWidth().MinHeight(0)
				}
			})
		})
	})
}

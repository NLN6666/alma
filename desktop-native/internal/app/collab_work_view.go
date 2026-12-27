package app

import (
	"fmt"
	"os"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) workView(c *ui.Context, p *theme.Palette, f *linkFlow, button func(string, string) bool) {
	cp := a.collabTheme(p)
	w := f.work
	text := func(v string) { ui.Text(c, v).FontSize(12.5).TextColor(cp.ink).FillWidth().Wrap() }
	input := func(key, placeholder string, v *string) {
		artGInput(c.Key(key), cp.pal, v, placeholder, 34).Label(placeholder).FillWidth()
	}
	if w.proof.Task == "" {
		cpBanner(c, cp, "work-empty", "danger", "", "未取得可验证的任务，请返回后重新打开。", nil)
		return
	}
	run := func(op string) { w.op = op; a.loadLink(f, f.workspace, "work") }
	if w.confirm != "" {
		cpCard(c, cp, "work-confirm", cp.cardPad(), func() {
			cpBanner(c, cp, "work-confirm-box", "warn", "请确认执行", w.confirm, func() {
				if mgBtn(c.Key("cancel-op"), cp.pal, btnOpt{Label: "取消本次操作", V: btnGhost, Sm: true}).Clicked() {
					w.confirm = ""
					w.op = ""
				}
				if mgBtn(c.Key("execute"), cp.pal, btnOpt{Label: "确认执行", V: btnPrimary, Sm: true}).Clicked() {
					w.confirm = ""
					run(w.op)
					return
				}
			})
		})
		return
	}
	stage := func(op, label, details string) bool {
		if !button("stage-"+op, label) {
			return false
		}
		w.op = op
		w.confirm = details
		return true
	}

	// Context & Worktree Status Card
	cpCard(c, cp, "work-ctx", cp.cardPad(), func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Wrap().Children(func() {
			ui.Text(c, "工作树与任务状态").FontSize(15).FontWeight(640).TextColor(cp.ink).Grow(1)
			if button("refresh-work", "刷新工作树与任务") {
				run("preview")
				return
			}
		})
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
			cpMonoChip(c, cp, w.tree.Branch)
			cpMonoChip(c, cp, cpShortID(w.tree.Head))
			cpMonoChip(c, cp, "周期 "+w.proof.Reference.Cycle)
			if w.model != "" {
				cpTagPill(c, cp, "brand", w.model)
			}
			if w.agent != "" {
				cpTagPill(c, cp, "done", "只读 MCP 已绑定")
			}
		})
		ui.Text(c, f.tree.Path).FontSize(12).TextColor(cp.muted).Wrap()
		if w.tree.Changes != "" {
			cpSubtleCard(c, cp, "work-diff", 10, func() {
				ui.Text(c, "工作区变更").FontSize(12).FontWeight(600).TextColor(cp.ink)
				text(w.tree.Changes)
				if w.tree.Diff != "" {
					ui.Text(c, w.tree.Diff).FontSize(11.5).TextColor(cp.muted).Wrap()
				}
			})
		} else {
			cpStatusPill(c, cp, "done", "工作区干净")
		}
		if os.Getenv("ALMA_COLLAB_MCP_FILE") != "" && w.agent == "" && button("agent", "使用项目限定的只读 MCP 核验") {
			run("agent")
			return
		}
	})

	// Quote & Send Composer Card
	ref := w.proof.Reference
	cpCard(c, cp, "work-quote", cp.cardPad(), func() {
		ui.Column(c).Gap(2).Children(func() {
			ui.Text(c, "发送引用到对话").FontSize(15).FontWeight(640).TextColor(cp.ink)
			ui.Text(c, "仅将选中内容追加到此对话，模型也会看到原有对话上下文。此轮不启用工具。").FontSize(12).TextColor(cp.muted).Wrap()
		})
		vals := []string{ref.Title, ref.Description, ref.Checklist, ref.Dependencies, f.quote.Text}
		ui.Row(c).FillWidth().Gap(6).Wrap().Children(func() {
			for j, label := range []string{"标题", "说明", "清单", "依赖", "所选差异行"} {
				if vals[j] == "" {
					continue
				}
				v := btnOutline
				if w.picked[j] {
					label = "移除" + label
					v = btnPrimary
				} else {
					label = "加入" + label
				}
				if mgBtn(c.Key("part-"+itoa(j)), cp.pal, btnOpt{Label: label, V: v, Sm: true, Disabled: f.busy}).Clicked() {
					w.picked[j] = !w.picked[j]
				}
			}
		})
		input("prompt", "补充要求（可选）", &w.prompt)
		msg := w.message(f.quote)
		if msg != "" {
			cpSubtleCard(c, cp, "work-msg-preview", 10, func() {
				ui.Text(c, msg).FontSize(12).TextColor(cp.ink).Wrap()
			})
		}
		if msg != "" && w.model != "" {
			ui.Row(c).Justify(ui.End).Children(func() {
				if mgBtn(c.Key("stage-send"), cp.pal, btnOpt{Label: "预览发送", V: btnPrimary, Icon: cpIcArrowRight, Sm: true, Disabled: f.busy}).Clicked() {
					w.op = "send"
					w.confirm = "发送到上述对话与模型，不执行工具：\n" + msg
				}
			})
		}
	})

	if !a.tpTrusted(f.tree.Root) {
		cpBanner(c, cp, "work-untrusted", "warn", "", "工作区未受信任。仅可发送引用；写入或测试前请在项目菜单核实信任。", nil)
		return
	}

	// Local Edit & Test Card
	cpCard(c, cp, "work-local", cp.cardPad(), func() {
		ui.Text(c, "本地修改与测试").FontSize(15).FontWeight(640).TextColor(cp.ink)
		ui.Text(c, "仅对已跟踪的单一文件操作，测试命令按空格分隔不经 shell。").FontSize(12).TextColor(cp.muted)
		old := w.file
		input("path", "相对路径，例如 src/main.go", &w.file)
		if old != w.file {
			w.proposal = ""
			w.original = ""
		}
		if w.file != "" {
			ui.Row(c).Gap(6).Wrap().Children(func() {
				if button("file", "预览将最后回复写入文件") {
					run("file")
					return
				}
				if w.proposal != "" && stage("apply", "检查替换", "仅替换 "+w.file+"，不提交。\n原文：\n"+w.original+"\n新内容：\n"+w.proposal) {
					return
				}
			})
			input("commit", "提交说明", &w.commit)
			if w.commit != "" && stage("commit", "预览单文件提交", "仅提交 "+w.file+" · "+w.commit+"\n"+w.tree.Diff) {
				return
			}
		}
		cpDivider(c, cp)
		input("test", "测试命令（按空格分隔，不经 shell）", &w.test)
		if w.tested == "" {
			cpTagPill(c, cp, "locked", "当前快照尚未测试")
		} else {
			tone, state := "danger", "未通过或工作树变化"
			if w.passed == w.tree.Digest {
				tone, state = "done", "通过"
			}
			cpStatusPill(c, cp, tone, "测试 · "+state+" · "+w.tested)
			if w.output != "" {
				cpSubtleCard(c, cp, "work-test-out", 10, func() {
					ui.Text(c, w.output).FontSize(11.5).TextColor(cp.muted).Wrap()
				})
			}
		}
		if strings.TrimSpace(w.test) != "" && stage("test", "预览测试", "仅在上述目录运行："+w.test) {
			return
		}
	})

	// Gitea PR Delivery Card
	if !ref.Submit || f.target.Binding == "" {
		cpBanner(c, cp, "work-nosubmit", "info", "", "当前任务不能提交绑定仓库 PR。仍可返回协作页面使用原流程。", nil)
		return
	}
	cpCard(c, cp, "work-pr", cp.cardPad(), func() {
		ui.Text(c, "Gitea PR 交付").FontSize(15).FontWeight(640).TextColor(cp.ink)
		ui.Text(c, f.target.URL+" · "+f.remote).FontSize(12).TextColor(cp.muted).Wrap()
		input("base", "目标分支（留空使用默认分支）", &w.base)
		ui.Row(c).Gap(6).Wrap().Children(func() {
			if button("verify", "核实远端分支与 PR") {
				run("verify")
				return
			}
			r := w.remote
			if r.User != "" && r.Base == w.base {
				if button("list", "选择已有 PR") {
					w.page = 1
					run("list")
					return
				}
				if w.page > 1 && button("prev", "上一页") {
					w.page--
					run("list")
					return
				}
				if w.more && button("next", "下一页") {
					w.page++
					run("list")
					return
				}
			}
		})
		r := w.remote
		if r.User == "" || r.Base != w.base {
			return
		}
		cpMonoChip(c, cp, fmt.Sprintf("gt · %s (%s) · %s → %s · %s", r.User, r.Account, r.Branch, r.Base, cpShortID(r.RemoteSHA)))
		for _, pr := range w.pulls {
			if button("pull-"+pr.Number, pr.Label) {
				w.number = pr.Number
				w.pullHead = ""
				run("choose")
				return
			}
		}
		if w.number != "" && w.pullHead != "" && stage("offer", "带入原交付表单", "仅填入草稿，不提交、不审核：\n"+f.target.URL+"pulls/"+w.number+"\n"+w.pullHead) {
			return
		}
		if w.passed != w.tree.Digest || w.test != w.tested {
			ui.Text(c, "当前提交测试通过后可推送或创建 PR。").FontSize(12).TextColor(cp.muted)
			return
		}
		if r.Branch == r.Base {
			cpBanner(c, cp, "work-branch-warn", "warn", "", "请在开发分支上操作，不直接推送目标分支。", nil)
			return
		}
		remote := r.User + " · " + f.target.URL + " · " + r.Branch + " · " + r.Head
		if r.RemoteSHA != r.Head {
			stage("push", "预览推送", "仅快进或新建远端分支，不创建 PR。\n"+remote+"\n远端原提交："+r.RemoteSHA)
			return
		}
		input("title", "PR 标题", &w.title)
		input("body", "PR 正文", &w.body)
		if strings.TrimSpace(w.title) != "" {
			stage("create", "预览创建 PR", remote+" → "+r.Base+" @ "+r.BaseSHA+"\n"+w.title+"\n"+w.body+"\n取消不会撤销已推送的提交。")
		}
	})
}

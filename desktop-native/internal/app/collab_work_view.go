package app

import (
	"fmt"
	"os"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) workView(c *ui.Context, p *theme.Palette, f *linkFlow, button func(string, string) bool) {
	w := f.work
	text := func(v string) { ui.Text(c, v).FontSize(13).TextColor(p.Foreground).FillWidth() }
	input := func(key, placeholder string, v *string) {
		artGInput(c.Key(key), p, v, placeholder, 34).Label(placeholder).FillWidth()
	}
	if w.proof.Task == "" {
		text("未取得可验证的任务，请返回后重新打开。")
		return
	}
	text(f.tree.Path + " · " + w.tree.Branch + " · " + w.tree.Head)
	text("账号 " + f.target.User + " · 周期 " + w.proof.Reference.Cycle + " · 对话 " + f.chat + " · 模型 " + w.model)
	if w.agent != "" {
		text("只读 MCP · 已绑定本次预览，执行前再次查权")
	}
	run := func(op string) { w.op = op; a.loadLink(f, f.workspace, "work") }
	if w.confirm != "" {
		text(w.confirm)
		if button("execute", "确认执行") {
			w.confirm = ""
			run(w.op)
			return
		}
		if button("cancel-op", "取消本次操作") {
			w.confirm = ""
			w.op = ""
		}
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
	if button("refresh-work", "刷新工作树与任务") {
		run("preview")
		return
	}
	if w.tree.Changes != "" {
		text("工作区变更\n" + w.tree.Changes)
		text(w.tree.Diff)
	} else {
		text("工作区干净")
	}
	if os.Getenv("ALMA_COLLAB_MCP_FILE") != "" && w.agent == "" && button("agent", "使用项目限定的只读 MCP 核验") {
		run("agent")
		return
	}
	ref := w.proof.Reference
	text("发送引用 · 仅将选中内容追加到此对话，模型也会看到原有对话上下文。此轮不启用工具。")
	vals := []string{ref.Title, ref.Description, ref.Checklist, ref.Dependencies, f.quote.Text}
	for j, label := range []string{"标题", "说明", "清单", "依赖", "所选差异行"} {
		if vals[j] == "" {
			continue
		}
		if w.picked[j] {
			label = "移除" + label
		} else {
			label = "加入" + label
		}
		if button("part-"+itoa(j), label) {
			w.picked[j] = !w.picked[j]
		}
	}
	input("prompt", "补充要求（可选）", &w.prompt)
	msg := w.message(f.quote)
	text(msg)
	if msg != "" && w.model != "" && stage("send", "预览发送", "发送到上述对话与模型，不执行工具：\n"+msg) {
		return
	}
	if !a.tpTrusted(f.tree.Root) {
		text("工作区未受信任。仅可发送引用；写入或测试前请在项目菜单核实信任。")
		return
	}
	text("本地修改 · 仅对已跟踪的单一文件操作")
	old := w.file
	input("path", "相对路径，例如 src/main.go", &w.file)
	if old != w.file {
		w.proposal = ""
		w.original = ""
	}
	if w.file != "" {
		if button("file", "预览将最后回复写入文件") {
			run("file")
			return
		}
		if w.proposal != "" && stage("apply", "检查替换", "仅替换 "+w.file+"，不提交。\n原文：\n"+w.original+"\n新内容：\n"+w.proposal) {
			return
		}
		input("commit", "提交说明", &w.commit)
		if w.commit != "" && stage("commit", "预览单文件提交", "仅提交 "+w.file+" · "+w.commit+"\n"+w.tree.Diff) {
			return
		}
	}
	input("test", "测试命令（按空格分隔，不经 shell）", &w.test)
	if w.tested == "" {
		text("当前快照尚未测试")
	} else {
		state := "未通过或工作树变化"
		if w.passed == w.tree.Digest {
			state = "通过"
		}
		text("测试 · " + state + " · " + w.tested + "\n" + w.output)
	}
	if strings.TrimSpace(w.test) != "" && stage("test", "预览测试", "仅在上述目录运行："+w.test) {
		return
	}
	if !ref.Submit || f.target.Binding == "" {
		text("当前任务不能提交绑定仓库 PR。仍可返回协作页面使用原流程。")
		return
	}
	text("Gitea · " + f.target.URL + " · " + f.remote)
	input("base", "目标分支（留空使用默认分支）", &w.base)
	if button("verify", "核实远端分支与 PR") {
		run("verify")
		return
	}
	r := w.remote
	if r.User == "" || r.Base != w.base {
		return
	}
	text(fmt.Sprintf("gt · %s (%s) · %s → %s · 远端提交 %s", r.User, r.Account, r.Branch, r.Base, r.RemoteSHA))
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
		text("当前提交测试通过后可推送或创建 PR。")
		return
	}
	if r.Branch == r.Base {
		text("请在开发分支上操作，不直接推送目标分支。")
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
}

package app

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

var codeErrors = map[string]string{
	"missing":     "未找到 Gitea CLI。请安装 gt 2.3.0，并在终端登录。",
	"unsupported": "需要支持指定实例和用户的 Gitea CLI（gt 2.3.0）。",
	"login":       "当前实例没有可用的 gt 登录。请通过 gt auth login --host 指定上方实例。",
	"account":     "CLI 账号与已核对身份不符。请切回原账号，或返回协作页面重新打开。",
	"repository":  "仓库 ID、实例或名称与绑定不符。请重新核对项目绑定。",
	"changed":     "提交已更新。请返回并重新打开该对象。",
	"denied":      "无权读取此对象，或对象已不存在。可返回协作页面查看授权摘要。",
	"limit":       "Gitea 已限制请求频率，请稍后重试。",
	"offline":     "无法连接 Alma 服务或 Gitea。请检查网络与服务版本。",
	"binary":      "二进制或非 UTF-8 文件，不显示正文。",
	"large":       "内容超出预览上限（文件 256 KiB，差异 512 Ki 字符）。",
	"invalid":     "无法验证 Gitea 响应或对象标识。",
}
var codeCI = map[string]string{"success": "通过", "failure": "失败", "error": "错误", "pending": "等待中", "none": "无检查", "denied": "检查读取权限不足", "warning": "警告", "partial": "检查已分页，请逐页核对"}

func (a *App) codeView(c *ui.Context, p *theme.Palette, f *linkFlow) {
	b := f.code
	s := &a.collab
	if f.key == "" {
		f.key = a.linkKey()
		f.current = a.current
		if f.key == "" {
			s.dropFlow()
			s.status = "仓库浏览需要连接本机 Alma 服务。"
			return
		}
		if b.here.kind == "" {
			b.here = codeLocation{kind: "identity"}
		}
		a.codeGo(f, b.here, false)
	}
	if !a.linkActive(f) {
		s.dropFlow()
		return
	}
	btn := func(k, label string) bool {
		return mgBtn(c.Key(k), p, btnOpt{Label: label, V: btnOutline, Sm: true}).Clicked()
	}
	text := func(v string) { ui.Text(c, v).TextColor(p.Foreground).FontSize(13).FillWidth() }
	if b.review != nil {
		a.reviewPane(c, f, btn, text)
		return
	}
	if btn("leave-code", "返回协作页面") {
		s.dropFlow()
		return
	}
	provider := "Gitea"
	gh := b.github
	if gh != nil {
		provider = "GitHub"
		if btn("change-code", "重新选择代码来源") {
			s.dropFlow()
			s.links.flow = &linkFlow{target: f.target}
			return
		}
	}
	if f.busy {
		text("正在核对权限并读取 " + provider + "…")
		return
	}
	loc, page := b.here, b.page
	ui.Scroll(c.Key("code-scroll")).Grow(1).FillWidth().MinHeight(0).Children(func() {
		ui.Column(c).FillWidth().Padding(16).Gap(8).Children(func() {
			original := b.url
			if gh != nil {
				text("GitHub · " + gh.host + "/" + gh.repo)
				if gh.repository != "" {
					text("仓库 ID " + gh.repository)
				}
				text("仅本人直读。协作服务未验证，任务链接仍为人工标签。")
				if loc.number != "" {
					original += "pull/" + loc.number
				}
			} else {
				text(f.target.URL + " · ID " + f.target.Repository)
			}
			if btn("original", "在浏览器中打开原对象") {
				go openExternal(original)
			}
			if page.Error != "" {
				msg := codeErrors[page.Error]
				if gh != nil && (githubErrors[page.Error] != "" || msg == "") {
					msg = githubErrors[page.Error]
					if msg == "" {
						msg = githubErrors["invalid"]
					}
				}
				if msg == "" {
					msg = codeErrors["invalid"]
				}
				text(msg)
				if btn("retry", "重新加载") {
					a.codeGo(f, loc, false)
					return
				}
			} else {
				text(provider + " · " + b.user + " · ID " + b.account + "  " + page.At)
				if loc.kind == "identity" {
					text("仅使用此账号读取远端，不切换本地分支，不修改仓库。")
					if btn("read", "使用此账号查看") {
						a.codeGo(f, b.initial, false)
					}
					return
				}
			}
			if n := len(b.history); n > 0 && btn("back", "返回上一层") {
				prev := b.history[n-1]
				b.history = b.history[:n-1]
				a.codeGo(f, prev, false)
				return
			}
			if page.Error != "" {
				return
			}
			ui.Row(c).Gap(6).FillWidth().Children(func() {
				for _, item := range []struct{ kind, label string }{{"branches", "分支"}, {"issues", "Issue"}, {"pulls", "PR"}} {
					if gh != nil && item.kind != "pulls" {
						continue
					}
					if btn(item.kind, item.label) {
						b.history = nil
						a.codeGo(f, codeLocation{kind: item.kind}, false)
						return
					}
				}
				if btn("reload", "刷新") {
					a.codeGo(f, loc, false)
				}
			})
			if f.busy {
				return
			}
			if gh == nil && btn("actions", "Actions · 运行与日志") {
				a.openReview(f, "actions")
				return
			}
			for _, link := range []struct{ path, label string }{
				{"wiki", "Wiki"}, {"releases", "Release"}, {"settings", "仓库设置"},
			} {
				if gh == nil && btn(link.path, "在 Gitea 打开 · "+link.label) {
					go openExternal(f.target.URL + link.path)
				}
			}
			if page.Empty {
				text("空仓库，尚无提交。")
				return
			}
			if loc.tip != "" {
				text(loc.branch + " · " + loc.tip)
				if btn("commits", "提交历史") {
					a.codeGo(f, codeLocation{kind: "commits", ref: loc.tip}, true)
					return
				}
			}
			if loc.path != "" {
				text(loc.path)
			}
			if loc.ref != "" && loc.ref != loc.tip {
				text(loc.ref)
			}
			if page.Head != "" {
				text("PR #" + loc.number + " · head " + page.Head)
				text("base " + page.Base)
			}
			if loc.kind == "pull" || loc.kind == "checks" {
				pull := "pulls/" + loc.number
				if gh == nil && btn("deep-review", "文件树、行评论与评审") {
					a.openReview(f, pull+"/files")
					return
				}
				if gh == nil && btn("conflict", "在 Gitea 查看合并与冲突") {
					go openExternal(f.target.URL + pull)
				}
				ci := codeCI[page.CI]
				if ci == "" {
					ci = "未知 · " + page.CI
				}
				text("CI · " + ci)
				items := []struct{ kind, label string }{{"files", "变更文件"}, {"diff", "查看差异"}, {"reviews", "评审"}}
				if gh != nil {
					items[2].kind, items[2].label = "checks", "检查详情"
				}
				for _, item := range items {
					if loc.kind == "checks" {
						break
					}
					if btn(item.kind, item.label) {
						a.codeGo(f, codeLocation{kind: item.kind, number: loc.number, head: page.Head, base: page.Base}, true)
						return
					}
				}
			}
			if loc.page > 1 && btn("previous", "上一页") {
				loc.page--
				a.codeGo(f, loc, false)
				return
			}
			if page.More && btn("next", "下一页") {
				loc.page++
				a.codeGo(f, loc, false)
				return
			}
			if len(page.Rows) == 0 && len(b.lines) == 0 {
				text("此页没有内容。")
			}
			for j, row := range page.Rows {
				if row.Kind != "" {
					if btn("entry-"+strconv.Itoa(j), row.Label) {
						next := codeLocation{kind: row.Kind, number: row.Number, ref: row.Ref}
						if loc.kind == "branches" {
							next.branch = row.Label
							next.tip = row.Ref
						} else if loc.kind == "tree" {
							next.branch = loc.branch
							next.tip = loc.tip
							next.path = loc.path + "/" + row.Label
						}
						a.codeGo(f, next, true)
						return
					}
				} else {
					text(row.Label)
				}
				if row.Ref != "" {
					text(row.Ref)
				}
				if row.Note != "" {
					text(row.Note)
				}
			}
			const block = 80
			if b.offset > 0 && btn("prev-lines", "前 80 行") {
				b.offset -= block
			}
			if b.offset+block < len(b.lines) && btn("more-lines", "后 80 行") {
				b.offset += block
			}
			if b.selected > 0 {
				text("已选 · " + b.selectionLabel() + " · " + b.lines[b.selected-1])
				if gh == nil && loc.kind == "diff" && f.target.Task != "" && !f.target.Archived && btn("quote", "交给 AI · 仅引用所选行") {
					s.links.flow = &linkFlow{target: f.target, assist: true, quote: workQuote{loc.number, page.Head, page.Base, b.user, b.account, b.selectionLabel(), b.lines[b.selected-1]}}
					return
				}
			}
			for j := b.offset; j < min(len(b.lines), b.offset+block); j++ {
				line := b.lines[j]
				if loc.kind != "diff" && loc.kind != "blob" {
					text(line)
					continue
				}
				lineNo := strconv.Itoa(j + 1)
				ui.Row(c.Key("line-" + lineNo)).FillWidth().Gap(8).Children(func() {
					if btn("select-"+lineNo, lineNo) {
						b.selected = j + 1
					}
					color := p.Foreground
					if loc.kind == "diff" {
						if strings.HasPrefix(line, "+") {
							color = p.Primary
						} else if strings.HasPrefix(line, "-") {
							color = p.Destructive
						}
					}
					ui.Text(c, artDiffTabs(line)).FontSize(13).TextColor(color).Grow(1).MinWidth(0)
				})
			}
		})
	})
}

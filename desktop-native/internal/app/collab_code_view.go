package app

import (
	"strconv"
	"strings"
	"time"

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
	cp := a.collabTheme(p)
	btn := func(k, label string) bool {
		return mgBtn(c.Key(k), cp.pal, btnOpt{Label: label, V: btnOutline, Sm: true}).Clicked()
	}
	text := func(v string) { ui.Text(c, v).TextColor(cp.ink).FontSize(13).FillWidth() }
	if b.github == nil && b.nativeSurface != nil {
		a.giteaNativeSurfaceView(c, cp.pal, f, btn, text)
		return
	}
	provider := "Gitea"
	gh := b.github
	if gh != nil {
		provider = "GitHub"
	}
	ui.Row(c.Key("code-topbar")).Shrink(0).FillWidth().Wrap().Padding(8, 16).Gap(8).AlignItems(ui.Center).Background(cp.rail).Children(func() {
		if mgBtn(c.Key("leave-code"), cp.pal, btnOpt{Label: "返回协作页面", V: btnGhost, Icon: cpIcArrowLeft, Sm: true}).Clicked() {
			a.collabLeaveFlow()
			return
		}
		if gh != nil {
			cpStatusPill(c, cp, "inreview", "GitHub 只读")
			if btn("change-code", "重新选择代码来源") {
				s.dropFlow()
				s.links.flow = &linkFlow{target: f.target}
				return
			}
		} else {
			cpStatusPill(c, cp, "done", "Gitea 已绑定核验")
		}
	})
	cpDivider(c, cp)
	if f.busy {
		cpPageSheet(c, cp, 1280, func() {
			cpCard(c, cp, "code-busy", 24, func() {
				ui.Text(c, "正在核对权限并读取 "+provider+"…").FontSize(13).TextColor(cp.muted)
			})
		})
		return
	}
	loc, page := b.here, b.page
	ui.Scroll(c.Key("code-scroll")).Grow(1).FillWidth().MinHeight(0).Background(cp.shell).Children(func() {
		if gh == nil && loc.kind == "identity" && page.Error == "" {
			cpPageSheet(c, cp, 650, func() {
				cpCard(c, cp, "read-identity", 22, func() {
					ui.Row(c).AlignItems(ui.Center).Gap(9).Children(func() {
						ui.Icon(c, cpIcShield).Size(20, 20).TextColor(cp.brand)
						ui.Text(c, "确认只读访问").FontSize(19).FontWeight(650).TextColor(cp.ink)
					})
					ui.Text(c, "使用以下 Gitea 账号读取远端内容。不会切换本地分支或修改仓库。").FontSize(13).TextColor(cp.muted).Wrap()
					cpSubtleCard(c, cp, "repo-identity", 14, func() {
						codeRepositoryHeader(c, cp, f, s.gitea)
						cpDivider(c, cp)
						ui.Text(c, "Gitea 账号 · "+b.user+"  (ID "+b.account+")").TextColor(cp.ink).FontSize(13).Wrap()
					})
					ui.Row(c).FillWidth().Justify(ui.End).Wrap().Gap(8).Children(func() {
						if mgBtn(c.Key("original"), cp.pal, btnOpt{Label: "在浏览器中打开原对象", Icon: cpIcArrowUpRight, V: btnGhost, Sm: true}).Clicked() {
							go openExternal(b.url)
						}
						if mgBtn(c.Key("read"), cp.pal, btnOpt{Label: "使用此账号查看", V: btnPrimary, Sm: true}).Clicked() {
							a.codeGo(f, b.initial, false)
						}
					})
				})
			})
			return
		}
		maxWidth := float32(1320)
		listing := gh == nil && (loc.kind == "branches" || loc.kind == "pulls" || loc.kind == "issues")
		if listing {
			maxWidth = 1060
		}
		ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
			ui.Column(c).FillWidth().MaxWidth(maxWidth).Padding(20, 24).Gap(10).Children(func() {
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
					codeRepositoryHeader(c, cp, f, s.gitea)
				}
				ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
					if page.Error == "" {
						at := page.At
						if stamp, err := time.Parse(time.RFC3339, at); err == nil {
							at = stamp.Local().Format("01-02 15:04")
						}
						ui.Text(c, provider+" · "+b.user+" · ID "+b.account+"  "+at).FontSize(12).TextColor(cp.muted).Wrap()
					}
					ui.Box(c).Grow(1)
					if mgBtn(c.Key("original"), cp.pal, btnOpt{Label: "在浏览器中打开原对象", Icon: cpIcArrowUpRight, V: btnGhost, Sm: true}).Clicked() {
						go openExternal(original)
					}
				})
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
				ui.Row(c).Gap(6).FillWidth().Wrap().AlignItems(ui.Center).Children(func() {
					for _, item := range []struct{ kind, label string }{{"branches", "分支"}, {"issues", "Issue"}, {"pulls", "PR"}} {
						if gh != nil && item.kind != "pulls" {
							continue
						}
						style := btnGhost
						if loc.kind == item.kind || item.kind == "branches" && (loc.kind == "tree" || loc.kind == "blob") {
							style = btnPrimary
						}
						if mgBtn(c.Key(item.kind), cp.pal, btnOpt{V: style, Label: item.label, Sm: true}).Clicked() {
							b.history = nil
							a.codeGo(f, codeLocation{kind: item.kind}, false)
							return
						}
					}
					if gh == nil {
						for _, link := range []struct{ mode, label string }{{"actions", "Actions · 运行与日志"}, {"wiki", "Wiki"}, {"releases", "Release"}, {"settings", "仓库设置"}} {
							if mgBtn(c.Key(link.mode), cp.pal, btnOpt{Label: link.label, V: btnGhost, Sm: true}).Clicked() {
								a.collabOpenNativeGiteaSurface(f, link.mode)
								return
							}
						}
					}
					ui.Box(c).Grow(1)
					if btn("reload", "刷新") {
						a.codeGo(f, loc, false)
					}
				})
				if f.busy || b.nativeSurface != nil {
					return
				}
				cpDivider(c, cp)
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
					if gh == nil && btn("deep-review", "文件树、行评论与评审") {
						a.collabOpenNativeGiteaSurface(f, "pr_review")
						return
					}
					if gh == nil && btn("conflict", "合并与冲突处理") {
						a.collabOpenNativeGiteaSurface(f, "pr_review")
						if f.code.nativeSurface != nil {
							f.code.nativeSurface.tab = "merge"
						}
						return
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
				if listing {
					a.codeRepositoryList(c, cp, f)
					return
				}
				if a.codePager(c, cp, f) {
					return
				}
				if len(page.Rows) == 0 && len(b.lines) == 0 {
					text("此页没有内容。")
				}
				for j, row := range page.Rows {
					if row.Kind != "" {
						if btn("entry-"+strconv.Itoa(j), row.Label) {
							next := codeLocation{kind: row.Kind, number: row.Number, ref: row.Ref}
							if loc.kind == "tree" {
								next.branch = loc.branch
								next.tip = loc.tip
								next.path = loc.path + "/" + row.Label
							} else if loc.kind == "commit" && next.kind == "tree" {
								next.tip = loc.ref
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
					selDisplay, _ := truncateCodeLineDisplay(b.lines[b.selected-1], 300)
					text("已选 · " + b.selectionLabel() + " · " + selDisplay)
					if gh == nil && (loc.kind == "diff" || loc.kind == "blob") && f.target.Task != "" {
						if btn("return-with-ref", "带所选行引用返回原任务") {
							repoName := strings.TrimSuffix(strings.TrimPrefix(f.target.URL, s.gitea), "/")
							a.collab.native.ws.task.lastCodeRef = &collabCodeSelectionRef{
								Provider:       "gitea",
								Host:           strings.TrimSuffix(s.gitea, "/"),
								User:           b.user,
								Account:        b.account,
								Repo:           repoName,
								RepositoryID:   f.target.Repository,
								Kind:           loc.kind,
								Number:         loc.number,
								HeadSHA:        page.Head,
								BaseSHA:        page.Base,
								RefSHA:         loc.ref,
								Location:       b.selectionLabel(),
								LineText:       selDisplay,
								ProjectID:      f.target.Project,
								TaskID:         f.target.Task,
								TaskVersion:    f.target.Version,
								ReadOnlyManual: false,
							}
							a.collabLeaveFlow()
							return
						}
					}
					if gh != nil && loc.kind == "diff" && f.target.Task != "" {
						if btn("return-with-gh-ref", "带只读行引用返回原任务") {
							a.collab.native.ws.task.lastCodeRef = &collabCodeSelectionRef{
								Provider:       "github",
								Host:           gh.host,
								User:           b.user,
								Account:        b.account,
								Repo:           gh.repo,
								RepositoryID:   gh.repository,
								Kind:           loc.kind,
								Number:         loc.number,
								HeadSHA:        page.Head,
								BaseSHA:        page.Base,
								Location:       b.selectionLabel(),
								LineText:       selDisplay,
								ProjectID:      f.target.Project,
								TaskID:         f.target.Task,
								TaskVersion:    f.target.Version,
								ReadOnlyManual: true,
							}
							a.collabLeaveFlow()
							return
						}
					}
					if gh == nil && loc.kind == "diff" && f.target.Task != "" && !f.target.Archived && btn("quote", "交给 AI · 仅引用所选行") {
						target := f.target
						quote := workQuote{loc.number, page.Head, page.Base, b.user, b.account, b.selectionLabel(), b.lines[b.selected-1]}
						retY := s.links.returnScrollY
						s.dropFlow()
						s.links.returnScrollY = retY
						s.links.flow = &linkFlow{target: target, assist: true, quote: quote, directFromTask: true}
						return
					}
				}
				for j := b.offset; j < min(len(b.lines), b.offset+block); j++ {
					line := b.lines[j]
					displayLine, _ := truncateCodeLineDisplay(artDiffTabs(line), maxCodeDisplayLineRunes)
					if loc.kind != "diff" && loc.kind != "blob" {
						text(displayLine)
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
						ui.Text(c, displayLine).FontSize(13).TextColor(color).Grow(1).MinWidth(0)
					})
				}
			})
		})
	})
}

func codeRepositoryHeader(c *ui.Context, cp cpTheme, f *linkFlow, base string) {
	i := f.target
	repo := strings.TrimSuffix(strings.TrimPrefix(i.URL, base), "/")
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, cpIcGitBranch).Size(17, 17).TextColor(cp.brand)
		ui.Text(c, repo).FontSize(18).FontWeight(640).TextColor(cp.ink).Wrap().Grow(1).MinWidth(0)
		cpMonoChip(c, cp, "ID "+i.Repository)
	})
	ui.Text(c, i.URL).FontSize(12).TextColor(cp.muted).Wrap().Selectable()
	if i.Project != "" {
		line := "项目 " + cpShortID(i.Project)
		if i.Task != "" {
			line += " · 任务 " + cpShortID(i.Task)
			if i.Version != "" {
				line += " v" + i.Version
			}
		}
		if i.Binding != "" {
			line += " · 绑定 " + cpShortID(i.Binding)
		}
		ui.Text(c, line).FontSize(12).TextColor(cp.muted).Wrap().Tooltip(i.Project + "  " + i.Task + "  " + i.Binding)
	}
}

func (a *App) codePager(c *ui.Context, cp cpTheme, f *linkFlow) bool {
	loc := f.code.here
	if loc.page <= 1 && !f.code.page.More {
		return false
	}
	ui.Row(c.Key("code-pages")).Wrap().FillWidth().Justify(ui.End).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "第 "+strconv.Itoa(max(1, loc.page))+" 页").FontSize(12).TextColor(cp.muted)
		if loc.page > 1 && mgBtn(c.Key("previous"), cp.pal, btnOpt{Label: "上一页", V: btnOutline, Sm: true}).Clicked() {
			loc.page--
			a.codeGo(f, loc, false)
			return
		}
		if f.code.page.More && mgBtn(c.Key("next"), cp.pal, btnOpt{Label: "下一页", V: btnOutline, Sm: true}).Clicked() {
			loc.page++
			a.codeGo(f, loc, false)
		}
	})
	return f.busy
}

func (a *App) codeRepositoryList(c *ui.Context, cp cpTheme, f *linkFlow) {
	rows := f.code.page.Rows
	kind := f.code.here.kind
	icon, noun := cpIcGitBranch, "分支"
	switch kind {
	case "pulls":
		icon, noun = cpIcGitPullRequest, "PR"
	case "issues":
		icon, noun = cpIcAlertCircle, "Issue"
	}
	if len(rows) == 0 {
		cpEmptyState(c, cp, icon, "暂无"+noun, "此页没有可显示的记录。", nil)
		a.codePager(c, cp, f)
		return
	}
	ui.Column(c.Key(kind+"-list")).FillWidth().Radius(10).Background(cp.surface).Border(1, cp.line).Clip().Children(func() {
		for j, r := range rows {
			if j > 0 {
				cpDivider(c, cp)
			}
			row := ui.ButtonBase(c.Key(kind+"-"+strconv.Itoa(j))).FillWidth().Padding(11, 14).Gap(10).AlignItems(ui.Center).Label(r.Label)
			if row.Hovered() {
				row.Background(cp.surfaceSubtle)
			}
			row.Children(func() {
				state := ""
				if kind != "branches" {
					switch r.Note {
					case "open":
						state = "开放"
					case "closed":
						state = "已关闭"
					case "merged":
						state = "已合并"
					case "draft":
						state = "草稿"
					}
				}
				ui.Icon(c, icon).Size(15, 15).TextColor(cp.muted).Shrink(0)
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, r.Label).FontSize(13).FontWeight(550).TextColor(cp.ink).Wrap()
					if r.Note != "" && state == "" {
						ui.Text(c, r.Note).FontSize(12).TextColor(cp.muted).Wrap()
					}
				})
				if state != "" {
					cpTagPill(c, cp, r.Note, state)
				}
				if r.Ref != "" {
					cpMonoChip(c, cp, cpShortID(r.Ref)).Tooltip(r.Ref)
				}
			})
			if row.Clicked() && r.Kind != "" {
				next := codeLocation{kind: r.Kind, number: r.Number, ref: r.Ref}
				if kind == "branches" {
					next.branch, next.tip = r.Label, r.Ref
				}
				a.codeGo(f, next, true)
				return
			}
		}
	})
	if !f.busy {
		a.codePager(c, cp, f)
	}
}

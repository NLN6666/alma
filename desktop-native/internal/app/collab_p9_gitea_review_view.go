package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) giteaNativeSurfaceView(c *ui.Context, p *theme.Palette, f *linkFlow, btn func(string, string) bool, text func(string)) {
	cp := a.collabTheme(p)
	b := f.code
	ns := b.nativeSurface
	if ns == nil {
		return
	}
	width := float32(1100)
	if ns.mode == "releases" {
		width = 900
	}
	if ns.mode == "pr_review" || ns.mode == "settings" {
		width = 0
	}
	ui.Row(c.Key("gt-surface-" + ns.mode)).Grow(1).FillWidth().MinHeight(0).Justify(ui.Center).Background(cp.shell).Children(func() {
		sheet := ui.Column(c).FillWidth().FillHeight().MinHeight(0).Padding(16, 20).Gap(12)
		if width > 0 {
			sheet.MaxWidth(width)
		}
		sheet.Children(func() {
			ui.Row(c.Key("gt-surface-bar")).FillWidth().Padding(8, 12).Gap(8).AlignItems(ui.Center).Wrap().
				Radius(12).Background(cp.surface).Border(1, cp.line).Children(func() {
				if mgBtn(c.Key("gt-surface-back"), cp.pal, btnOpt{Label: "返回仓库浏览", V: btnGhost, Icon: cpIcArrowLeft, Sm: true}).Clicked() {
					b.closeNativeSurface()
					return
				}
				label := map[string]string{
					"pr_review": "原生 PR 深度评审",
					"actions":   "Actions · 运行与日志",
					"wiki":      "Wiki",
					"releases":  "Release",
					"settings":  "原生仓库高级设置",
				}[ns.mode]
				ui.Text(c, label).FontSize(15).FontWeight(650).TextColor(cp.ink)
				if ns.busy {
					cpTagPill(c, cp, "inreview", "处理中…")
				}
				ui.Box(c).Grow(1)
				if btn("gt-surface-refresh", "刷新当前视图") {
					switch ns.mode {
					case "pr_review":
						a.giteaLoadPRBundle(f, ns, true)
					case "actions":
						a.giteaLoadActionsOverview(f, ns, ns.actions.selectedRunID, ns.actions.selectedAttempt)
					case "wiki":
						a.giteaLoadWikiList(f, ns)
					case "releases":
						a.giteaLoadReleases(f, ns)
					case "settings":
						a.giteaLoadSettings(f, ns)
					}
				}
			})
			ui.Text(c, fmt.Sprintf("%s · %s (ID %s)", f.target.URL, b.user, b.account)).FontSize(12).TextColor(cp.muted).Wrap()
			if ns.notice != "" {
				ui.Text(c, ns.notice).FontSize(12).TextColor(p.Primary).Wrap()
			}
			if ns.errText != "" {
				cpBanner(c, cp, "gt-error", "danger", "", ns.errText, nil)
			}
			switch ns.mode {
			case "pr_review":
				a.giteaPRReviewView(c, p, f, ns, btn, text)
			case "actions":
				a.giteaActionsView(c, p, f, ns, btn, text)
			case "wiki":
				a.giteaWikiView(c, p, f, ns, btn)
			case "releases":
				a.giteaReleasesView(c, p, f, ns, btn)
			case "settings":
				a.giteaSettingsView(c, p, f, ns, btn, text)
			}
		})
	})
}

// Both panes keep independent scroll positions. On narrow windows let the
// directory take the upper third so the editor/log still has a usable width.
func giteaPanes(c *ui.Context, cp cpTheme, key string, nav, detail func()) {
	host := ui.Column(c.Key(key)).Grow(1).MinHeight(0).FillWidth()
	narrow := host.Bounds().W > 0 && host.Bounds().W < 720
	host.Children(func() {
		var layout ui.Element
		if narrow {
			layout = ui.Column(c)
		} else {
			layout = ui.Row(c).AlignItems(ui.Stretch)
		}
		layout.Grow(1).MinHeight(0).FillWidth().Gap(12).Children(func() {
			for j, body := range []func(){nav, detail} {
				pane := ui.Scroll(c.Key(key+strconv.Itoa(j))).MinWidth(0).MinHeight(0).Radius(10).Background(cp.surface).Border(1, cp.line)
				if j == 1 {
					pane.Grow(1)
				} else if narrow {
					pane.HeightPercent(34)
				} else {
					pane.Width(265)
				}
				pane.Children(func() { ui.Column(c).FillWidth().Gap(10).Padding(14).Children(body) })
			}
		})
	})
}

func giteaListButton(c *ui.Context, cp cpTheme, label string, selected bool) bool {
	row := ui.ButtonBase(c).FillWidth().Padding(8, 10).Radius(7).Label(label)
	if selected {
		row.Background(cp.brandSoft)
	} else if row.Hovered() {
		row.Background(cp.surfaceWell)
	}
	row.Children(func() { ui.Text(c, label).Grow(1).MinWidth(0).FontSize(13).TextColor(cp.ink).Wrap() })
	return row.Clicked()
}

func (a *App) giteaPRReviewView(c *ui.Context, p *theme.Palette, f *linkFlow, ns *giteaNativeSurface, btn func(string, string) bool, text func(string)) {
	bd := ns.bundle
	if bd == nil {
		if !ns.busy && ns.errText == "" {
			text("尚未加载 PR 评审详情。")
		}
		return
	}
	pr := bd.PR
	ui.Column(c.Key("gt-pr-hdr")).FillWidth().Padding(10).Gap(4).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Text(c, fmt.Sprintf("PR #%s · %s [%s]", pr.Number, pr.Title, pr.State)).FontWeight(600).TextColor(p.Foreground).Wrap()
		ui.Text(c, fmt.Sprintf("作者 %s · %s -> %s · head %s · base %s · CI %s · +%d -%d",
			pr.Author, pr.HeadRef, pr.BaseRef, shortHash(pr.Head), shortHash(pr.Base), pr.CIState, pr.Additions, pr.Deletions)).FontSize(12).TextColor(p.MutedForeground).Wrap()
		ui.Text(c, "说明：代码评审不替代协作任务业务批准。").FontSize(12).TextColor(p.Primary)
		if ns.pinnedHead != "" && ns.pinnedHead != pr.Head {
			ui.Text(c, "警告：远端 head 已从 "+shortHash(ns.pinnedHead)+" 变为 "+shortHash(pr.Head)+"，写操作已锁定。").FontSize(12).TextColor(p.Destructive)
		}
		ui.Row(c.Key("gt-pr-tabs")).Gap(6).Wrap().Children(func() {
			for _, tb := range []struct{ id, label string }{
				{"diff", fmt.Sprintf("差异与行评论 (%d)", len(bd.Comments))},
				{"reviews", fmt.Sprintf("评审与提交 (%d)", len(bd.Reviews))},
				{"merge", "合并与冲突处理"},
			} {
				v := btnGhost
				if ns.tab == tb.id {
					v = btnOutline
				}
				if mgBtn(c.Key("prtab-"+tb.id), p, btnOpt{Label: tb.label, V: v, Sm: true}).Clicked() {
					ns.tab = tb.id
				}
			}
		})
	})

	switch ns.tab {
	case "diff":
		a.giteaPRDiffTab(c, p, f, ns, btn, text)
	case "reviews":
		a.giteaPRReviewsTab(c, p, f, ns, btn, text)
	case "merge":
		a.giteaPRMergeTab(c, p, f, ns, btn, text)
	}
}

func (a *App) giteaPRDiffTab(c *ui.Context, p *theme.Palette, f *linkFlow, ns *giteaNativeSurface, btn func(string, string) bool, text func(string)) {
	bd := ns.bundle
	ui.Row(c.Key("gt-diff-layout")).Grow(1).FillWidth().MinHeight(0).Gap(10).Children(func() {
		// Left 240px file tree
		ui.Scroll(c.Key("gt-file-tree")).Width(240).FillHeight().MinHeight(0).Children(func() {
			ui.Column(c).FillWidth().Gap(4).Padding(6).Children(func() {
				ui.Text(c, fmt.Sprintf("变更文件 (%d)", len(bd.Files))).FontWeight(600).FontSize(12).TextColor(p.Foreground)
				if btn("ft-all", "全部差异") {
					ns.selectedFile = ""
					ns.diffOffset = 0
				}
				for i, file := range bd.Files {
					fn := file.Filename
					lbl := fmt.Sprintf("%s (+%d/-%d)", fn, file.Additions, file.Deletions)
					v := btnGhost
					if ns.selectedFile == fn {
						v = btnOutline
					}
					if mgBtn(c.Key("ft-"+strconv.Itoa(i)), p, btnOpt{Label: lbl, V: v, Sm: true}).Clicked() {
						ns.selectedFile = fn
						if off, ok := ns.parsedDiff.fileOffsets[fn]; ok {
							ns.diffOffset = off
						} else {
							ns.diffOffset = 0
						}
					}
				}
			})
		})

		// Right sliced diff & inline comment editor
		ui.Scroll(c.Key("gt-diff-body")).Grow(1).FillHeight().MinHeight(0).Children(func() {
			ui.Column(c).FillWidth().Gap(6).Padding(6).Children(func() {
				if bd.DiffTruncated {
					ui.Text(c, "差异超过 2 MiB 上限，已安全截断展示。").FontSize(12).TextColor(p.Destructive)
				}
				total := len(ns.parsedDiff.lines)
				ui.Row(c.Key("gt-diff-pager")).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, fmt.Sprintf("第 %d–%d / %d 行", min(ns.diffOffset+1, max(total, 1)), min(ns.diffOffset+nativeDiffPageLines, total), total)).FontSize(12).TextColor(p.MutedForeground)
					if ns.diffOffset > 0 && btn("gt-diff-prev", "上一屏 80 行") {
						ns.diffOffset = max(0, ns.diffOffset-nativeDiffPageLines)
					}
					if ns.diffOffset+nativeDiffPageLines < total && btn("gt-diff-next", "下一屏 80 行") {
						ns.diffOffset += nativeDiffPageLines
					}
				})
				end := min(total, ns.diffOffset+nativeDiffPageLines)
				for idx := ns.diffOffset; idx < end; idx++ {
					ln := ns.parsedDiff.lines[idx]
					rowKey := "dl-" + strconv.Itoa(idx)
					ui.Row(c.Key(rowKey)).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
						lnLabel := ""
						if ln.oldLine > 0 {
							lnLabel += strconv.Itoa(ln.oldLine)
						}
						lnLabel += ":"
						if ln.newLine > 0 {
							lnLabel += strconv.Itoa(ln.newLine)
						}
						if (ln.kind == "add" || ln.kind == "del" || ln.kind == "ctx") && ln.file != "" {
							if btn("dls-"+strconv.Itoa(idx), lnLabel) {
								ns.inlineFile = ln.file
								if ln.kind == "del" {
									ns.inlineOldLine = ln.oldLine
									ns.inlineNewLine = 0
								} else {
									ns.inlineOldLine = 0
									ns.inlineNewLine = ln.newLine
								}
							}
						} else {
							ui.Text(c, lnLabel).FontSize(11).TextColor(p.MutedForeground).Width(56)
						}
						col := p.Foreground
						if ln.kind == "add" {
							col = p.Primary
						} else if ln.kind == "del" {
							col = p.Destructive
						} else if ln.kind == "hunk" || ln.kind == "meta" {
							col = p.MutedForeground
						}
						ui.Text(c, ln.text).FontSize(12).TextColor(col).Grow(1).MinWidth(0)
					})
				}

				if ns.inlineFile != "" {
					ui.Column(c.Key("gt-inline-compose")).FillWidth().Padding(10).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
						pos := fmt.Sprintf("新行 %d", ns.inlineNewLine)
						if ns.inlineOldLine > 0 {
							pos = fmt.Sprintf("旧行 %d", ns.inlineOldLine)
						}
						ui.Text(c, fmt.Sprintf("添加行评论草稿 · %s · %s", ns.inlineFile, pos)).FontWeight(600).FontSize(12).TextColor(p.Foreground)
						g3Textarea(c.Key("gt-inline-body"), p, &ns.inlineBody, "输入行评论内容", 3).FillWidth()
						ui.Row(c).Gap(6).Children(func() {
							if mgBtn(c.Key("gt-inline-add"), p, btnOpt{Label: "加入草稿队列", V: btnPrimary, Sm: true, Disabled: strings.TrimSpace(ns.inlineBody) == ""}).Clicked() {
								ns.draftComments = append(ns.draftComments, giteaDraftComment{
									Path:    ns.inlineFile,
									Body:    strings.TrimSpace(ns.inlineBody),
									OldLine: ns.inlineOldLine,
									NewLine: ns.inlineNewLine,
								})
								ns.inlineBody = ""
								ns.notice = fmt.Sprintf("已加入草稿（当前 %d 条行评论）", len(ns.draftComments))
							}
							if btn("gt-inline-cancel", "取消") {
								ns.inlineFile = ""
								ns.inlineBody = ""
							}
						})
					})
				}

				ui.Column(c.Key("gt-comments-list")).FillWidth().Padding(10).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, fmt.Sprintf("已有行评论 (%d)", len(bd.Comments))).FontWeight(600).FontSize(12).TextColor(p.Foreground)
						toggleLbl := "仅看当前文件"
						if !ns.showAllComments {
							toggleLbl = "显示全部文件"
						}
						if btn("gt-cm-toggle", toggleLbl) {
							ns.showAllComments = !ns.showAllComments
						}
					})
					for i, cm := range bd.Comments {
						if !ns.showAllComments && ns.selectedFile != "" && cm.Path != ns.selectedFile {
							continue
						}
						item := cm
						status := "未解决"
						if item.Resolved {
							status = "已解决（" + item.Resolver + "）"
						}
						ui.Column(c.Key("gt-cm-"+strconv.Itoa(i))).FillWidth().Padding(8).Gap(4).Radius(6).Border(1, p.Border).Children(func() {
							ui.Text(c, fmt.Sprintf("%s · %s:%d/%d · commit %s · %s", item.User, item.Path, item.Line, item.OldLine, shortHash(item.CommitID), status)).FontSize(11).TextColor(p.MutedForeground)
							text(item.Body)
							ui.Row(c).Gap(6).Children(func() {
								if btn("gt-cm-reply-"+item.ID, "回复") {
									ns.replyToID = item.ID
									ns.replyBody = ""
								}
								resLbl := "标记已解决"
								nextRes := true
								if item.Resolved {
									resLbl = "重新打开"
									nextRes = false
								}
								if btn("gt-cm-res-"+item.ID, resLbl) {
									v := nextRes
									a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
										Op:           "comment_resolve",
										Number:       bd.PR.Number,
										ExpectedHead: ns.pinnedHead,
										ExpectedBase: ns.pinnedBase,
										CommentID:    item.ID,
										Resolved:     &v,
									}, func(api.GiteaMutateResponse) {
										ns.notice = "已更新评论解决状态。"
										a.giteaLoadPRBundle(f, ns, false)
									})
								}
							})
							if ns.replyToID == item.ID {
								artGInput(c.Key("gt-reply-in-"+item.ID), p, &ns.replyBody, "输入回复内容", 30).FillWidth()
								ui.Row(c).Gap(6).Children(func() {
									if mgBtn(c.Key("gt-reply-send-"+item.ID), p, btnOpt{Label: "发送回复", V: btnPrimary, Sm: true, Disabled: ns.busy || strings.TrimSpace(ns.replyBody) == ""}).Clicked() {
										a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
											Op:           "comment_reply",
											Number:       bd.PR.Number,
											ExpectedHead: ns.pinnedHead,
											ExpectedBase: ns.pinnedBase,
											CommentID:    item.ID,
											Body:         strings.TrimSpace(ns.replyBody),
										}, func(api.GiteaMutateResponse) {
											ns.replyToID = ""
											ns.replyBody = ""
											ns.notice = "回复已提交。"
											a.giteaLoadPRBundle(f, ns, false)
										})
									}
									if btn("gt-reply-cancel-"+item.ID, "取消回复") {
										ns.replyToID = ""
										ns.replyBody = ""
									}
								})
							}
						})
					}
				})
			})
		})
	})
}

type reviewCommentPath struct{ api.GiteaReviewCommentItem }

func (rc reviewCommentPath) pathOrRoot() string { return rc.Path }

func (a *App) giteaPRReviewsTab(c *ui.Context, p *theme.Palette, f *linkFlow, ns *giteaNativeSurface, btn func(string, string) bool, text func(string)) {
	bd := ns.bundle
	ui.Scroll(c.Key("gt-reviews-scroll")).Grow(1).FillWidth().MinHeight(0).Children(func() {
		ui.Column(c).FillWidth().Gap(10).Padding(4).Children(func() {
			// Draft queue & submit panel
			ui.Column(c.Key("gt-rv-compose")).FillWidth().Padding(12).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
				ui.Text(c, fmt.Sprintf("新建 / 保存评审草稿（待发 %d 条行评论）", len(ns.draftComments))).FontWeight(600).TextColor(p.Foreground)
				if bd.CanSelfReview {
					ui.Text(c, "本人创建的 PR：不允许批准或驳回，仅可评论。").FontSize(12).TextColor(p.MutedForeground)
				}
				for i, dc := range ns.draftComments {
					ui.Row(c.Key("gt-dc-" + strconv.Itoa(i))).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, fmt.Sprintf("%s (旧 %d / 新 %d)：%s", dc.Path, dc.OldLine, dc.NewLine, dc.Body)).FontSize(12).TextColor(p.Foreground).Grow(1)
						if btn("gt-dc-rm-"+strconv.Itoa(i), "移除") {
							ns.draftComments = append(ns.draftComments[:i], ns.draftComments[i+1:]...)
						}
					})
				}
				ui.Row(c.Key("gt-rv-events")).Gap(6).Wrap().Children(func() {
					for _, ev := range []struct{ id, label string }{
						{"COMMENT", "评论 (COMMENT)"},
						{"APPROVED", "批准 (APPROVED)"},
						{"REQUEST_CHANGES", "要求修改 (REQUEST_CHANGES)"},
					} {
						v := btnGhost
						if ns.draftEvent == ev.id {
							v = btnOutline
						}
						disabled := bd.CanSelfReview && (ev.id == "APPROVED" || ev.id == "REQUEST_CHANGES")
						if mgBtn(c.Key("rvev-"+ev.id), p, btnOpt{Label: ev.label, V: v, Sm: true, Disabled: disabled}).Clicked() {
							ns.draftEvent = ev.id
						}
					}
				})
				g3Textarea(c.Key("gt-rv-body"), p, &ns.draftBody, "评审总结说明（要求修改时必填）", 3).FillWidth()
				ui.Row(c).Gap(6).Wrap().Children(func() {
					toInputs := func() []api.GiteaDraftCommentInput {
						out := make([]api.GiteaDraftCommentInput, len(ns.draftComments))
						for i, dc := range ns.draftComments {
							out[i] = api.GiteaDraftCommentInput{Path: dc.Path, Body: dc.Body, OldLine: dc.OldLine, NewLine: dc.NewLine}
						}
						return out
					}
					if mgBtn(c.Key("gt-rv-save-pending"), p, btnOpt{Label: "保存为 PENDING 草稿", V: btnOutline, Sm: true, Disabled: ns.busy}).Clicked() {
						a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
							Op:           "review_create",
							Number:       bd.PR.Number,
							ExpectedHead: ns.pinnedHead,
							ExpectedBase: ns.pinnedBase,
							Event:        "PENDING",
							Body:         strings.TrimSpace(ns.draftBody),
							Comments:     toInputs(),
						}, func(resp api.GiteaMutateResponse) {
							ns.draftComments = nil
							ns.draftBody = ""
							ns.notice = "已保存 PENDING 草稿 #" + resp.ReviewID
							a.giteaLoadPRBundle(f, ns, false)
						})
					}
					submitDisabled := ns.busy || (ns.draftEvent == "REQUEST_CHANGES" && strings.TrimSpace(ns.draftBody) == "") || (bd.CanSelfReview && ns.draftEvent != "COMMENT")
					if mgBtn(c.Key("gt-rv-submit-now"), p, btnOpt{Label: "正式提交评审", V: btnPrimary, Sm: true, Disabled: submitDisabled}).Clicked() {
						a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
							Op:           "review_create",
							Number:       bd.PR.Number,
							ExpectedHead: ns.pinnedHead,
							ExpectedBase: ns.pinnedBase,
							Event:        ns.draftEvent,
							Body:         strings.TrimSpace(ns.draftBody),
							Comments:     toInputs(),
						}, func(resp api.GiteaMutateResponse) {
							ns.draftComments = nil
							ns.draftBody = ""
							ns.notice = "已提交正式评审 #" + resp.ReviewID + "（" + ns.draftEvent + "）。"
							a.giteaLoadPRBundle(f, ns, false)
						})
					}
				})
			})

			// Commit filter & existing reviews
			ui.Row(c.Key("gt-rv-filter")).Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
				ui.Text(c, "按提交筛选：").FontSize(12).TextColor(p.MutedForeground)
				if btn("gt-rv-flt-all", "全部提交") {
					ns.commitFilter = ""
				}
				if btn("gt-rv-flt-head", "仅当前 head "+shortHash(bd.PR.Head)) {
					ns.commitFilter = bd.PR.Head
				}
			})
			for i, rv := range bd.Reviews {
				if ns.commitFilter != "" && rv.CommitID != ns.commitFilter {
					continue
				}
				item := rv
				staleTxt := ""
				if item.Stale {
					staleTxt = " · 已过期"
				}
				if item.Dismissed {
					staleTxt += " · 已驳回/撤回"
				}
				ui.Column(c.Key("gt-rv-"+strconv.Itoa(i))).FillWidth().Padding(10).Gap(4).Radius(6).Border(1, p.Border).Children(func() {
					ui.Text(c, fmt.Sprintf("#%s · %s · %s%s · commit %s", item.ID, item.User, item.State, staleTxt, shortHash(item.CommitID))).FontWeight(600).FontSize(12).TextColor(p.Foreground)
					if item.Body != "" {
						text(item.Body)
					}
					if item.State == "PENDING" && item.Own {
						ui.Row(c).Gap(6).Wrap().Children(func() {
							for _, ev := range []string{"COMMENT", "APPROVED", "REQUEST_CHANGES"} {
								disabled := ns.busy || (bd.CanSelfReview && ev != "COMMENT") || (ev == "REQUEST_CHANGES" && strings.TrimSpace(ns.draftBody) == "")
								if mgBtn(c.Key("gt-rvsub-"+item.ID+"-"+ev), p, btnOpt{Label: "提交为 " + ev, V: btnPrimary, Sm: true, Disabled: disabled}).Clicked() {
									a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
										Op:           "review_submit",
										Number:       bd.PR.Number,
										ExpectedHead: ns.pinnedHead,
										ExpectedBase: ns.pinnedBase,
										ReviewID:     item.ID,
										Event:        ev,
										Body:         strings.TrimSpace(ns.draftBody),
									}, func(api.GiteaMutateResponse) {
										ns.notice = "草稿 #" + item.ID + " 已正式提交为 " + ev
										a.giteaLoadPRBundle(f, ns, false)
									})
								}
							}
							if btn("gt-rvdel-"+item.ID, "删除草稿") {
								a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
									Op:           "review_delete",
									Number:       bd.PR.Number,
									ExpectedHead: ns.pinnedHead,
									ExpectedBase: ns.pinnedBase,
									ReviewID:     item.ID,
								}, func(api.GiteaMutateResponse) {
									ns.notice = "已删除草稿 #" + item.ID
									a.giteaLoadPRBundle(f, ns, false)
								})
							}
						})
					}
				})
			}
		})
	})
}

func (a *App) giteaPRMergeTab(c *ui.Context, p *theme.Palette, f *linkFlow, ns *giteaNativeSurface, btn func(string, string) bool, text func(string)) {
	bd := ns.bundle
	pr := bd.PR
	ui.Scroll(c.Key("gt-merge-scroll")).Grow(1).FillWidth().MinHeight(0).Children(func() {
		ui.Column(c).FillWidth().Gap(10).Padding(4).Children(func() {
			// Merge panel
			ui.Column(c.Key("gt-merge-card")).FillWidth().Padding(12).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
				status := "可合并"
				if pr.Merged {
					status = "已合并（" + shortHash(pr.MergedCommitSHA) + "）"
				} else if !pr.Mergeable {
					status = "存在合并冲突，无法直接合并"
				}
				ui.Text(c, "合并状态："+status).FontWeight(600).TextColor(p.Foreground)
				if pr.AutoMergeMethod != "" {
					ui.Text(c, "已预约自动合并："+pr.AutoMergeMethod).FontSize(12).TextColor(p.Primary)
					if btn("gt-cancel-automerge", "取消自动合并") {
						a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
							Op:           "pull_cancel_automerge",
							Number:       pr.Number,
							ExpectedHead: ns.pinnedHead,
							ExpectedBase: ns.pinnedBase,
						}, func(api.GiteaMutateResponse) {
							ns.notice = "已取消自动合并。"
							a.giteaLoadPRBundle(f, ns, false)
						})
					}
				}
				if !pr.Merged {
					ui.Row(c.Key("gt-merge-styles")).Gap(6).Wrap().Children(func() {
						for _, st := range []struct{ id, label string }{
							{"merge", "Merge"},
							{"squash", "Squash"},
							{"rebase", "Rebase"},
							{"rebase-merge", "Rebase-Merge"},
							{"fast-forward-only", "Fast-Forward"},
						} {
							v := btnGhost
							if ns.mergeStyle == st.id {
								v = btnOutline
							}
							if mgBtn(c.Key("ms-"+st.id), p, btnOpt{Label: st.label, V: v, Sm: true}).Clicked() {
								ns.mergeStyle = st.id
							}
						}
					})
					artGInput(c.Key("gt-merge-title"), p, &ns.mergeTitle, "合并提交标题", 30).FillWidth()
					g3Textarea(c.Key("gt-merge-msg"), p, &ns.mergeMessage, "合并提交说明（可选）", 2).FillWidth()
					ui.Row(c).Gap(6).Wrap().Children(func() {
						delLbl := "[ ] 合并后删除源分支"
						if ns.deleteBranch {
							delLbl = "[x] 合并后删除源分支"
						}
						if btn("gt-merge-delbr", delLbl) {
							ns.deleteBranch = !ns.deleteBranch
						}
						amLbl := "[ ] 等待检查通过后自动合并"
						if ns.autoMerge {
							amLbl = "[x] 等待检查通过后自动合并"
						}
						if btn("gt-merge-auto", amLbl) {
							ns.autoMerge = !ns.autoMerge
						}
					})
					ui.Row(c).Gap(6).Wrap().Children(func() {
						if mgBtn(c.Key("gt-merge-do"), p, btnOpt{Label: "执行合并 PR #" + pr.Number, V: btnPrimary, Sm: true, Disabled: ns.busy || (!pr.Mergeable && !ns.autoMerge)}).Clicked() {
							del := ns.deleteBranch
							am := ns.autoMerge
							a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
								Op:                     "pull_merge",
								Number:                 pr.Number,
								ExpectedHead:           ns.pinnedHead,
								ExpectedBase:           ns.pinnedBase,
								MergeStyle:             ns.mergeStyle,
								MergeTitle:             ns.mergeTitle,
								MergeMessage:           ns.mergeMessage,
								DeleteBranchAfterMerge: &del,
								MergeWhenChecksSucceed: &am,
							}, func(resp api.GiteaMutateResponse) {
								if resp.AutoMergeScheduled {
									ns.notice = "已预约自动合并。"
								} else {
									ns.notice = "PR #" + pr.Number + " 已合并。注意：协作任务仍需在协作流程中业务批准后才可流转完成。"
								}
								a.giteaLoadPRBundle(f, ns, true)
							})
						}
						if btn("gt-pull-update-merge", "从 base 更新分支 (Merge)") {
							a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
								Op:           "pull_update",
								Number:       pr.Number,
								ExpectedHead: ns.pinnedHead,
								ExpectedBase: ns.pinnedBase,
								UpdateStyle:  "merge",
							}, func(resp api.GiteaMutateResponse) {
								ns.pinnedHead = resp.Head
								ns.pinnedBase = resp.Base
								ns.notice = "已更新分支 head -> " + shortHash(resp.Head)
								a.giteaLoadPRBundle(f, ns, true)
							})
						}
						if btn("gt-pull-update-rebase", "从 base 更新分支 (Rebase)") {
							a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
								Op:           "pull_update",
								Number:       pr.Number,
								ExpectedHead: ns.pinnedHead,
								ExpectedBase: ns.pinnedBase,
								UpdateStyle:  "rebase",
							}, func(resp api.GiteaMutateResponse) {
								ns.pinnedHead = resp.Head
								ns.pinnedBase = resp.Base
								ns.notice = "已变基更新 head -> " + shortHash(resp.Head)
								a.giteaLoadPRBundle(f, ns, true)
							})
						}
					})
				}
			})

			// P5-02 #1: Conflict files & controlled local worktree conflict resolver
			ui.Column(c.Key("gt-conflict-card")).FillWidth().Padding(12).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
				ui.Text(c, "冲突处理（P5-02）· 远端冲突列表与受控本地工作树解决").FontWeight(600).TextColor(p.Foreground)
				if len(pr.ConflictedFiles) > 0 {
					ui.Text(c, "远端报告冲突文件："+strings.Join(pr.ConflictedFiles, "、")).FontSize(12).TextColor(p.Destructive).Wrap()
				} else if !pr.Mergeable {
					ui.Text(c, "远端标记存在冲突（当前 Gitea 版本未返回 conflicted_files 列表，请刷新本地工作树核对）。").FontSize(12).TextColor(p.MutedForeground).Wrap()
				} else {
					ui.Text(c, "当前远端无合并冲突。").FontSize(12).TextColor(p.MutedForeground)
				}
				cw := &ns.conflictWS
				artGInput(c.Key("gt-cw-dir"), p, &cw.dir, "本地关联 Git 工作树路径", 30).FillWidth()
				ui.Row(c).Gap(6).Wrap().Children(func() {
					if btn("gt-cw-scan", "扫描工作树冲突文件") {
						a.giteaRefreshConflictWorktree(f, ns)
					}
					artGInput(c.Key("gt-cw-remote"), p, &cw.remote, "远端名", 28).Width(100)
					artGInput(c.Key("gt-cw-branch"), p, &cw.branch, "目标分支", 28).Width(160)
				})
				if cw.notice != "" {
					ui.Text(c, cw.notice).FontSize(12).TextColor(p.Primary).Wrap()
				}
				if cw.errText != "" {
					ui.Text(c, cw.errText).FontSize(12).TextColor(p.Destructive).Wrap()
				}
				for i, cf := range cw.files {
					name := cf
					if btn("gt-cw-file-"+strconv.Itoa(i), "打开冲突文件："+name) {
						a.giteaOpenConflictFile(f, ns, name)
					}
				}
				if cw.selected != "" {
					ui.Text(c, "正在处理："+cw.selected).FontSize(12).FontWeight(600).TextColor(p.Foreground)
					g3Textarea(c.Key("gt-cw-editor"), p, &cw.content, "手工编辑并清除所有 <<<<<<< / ======= / >>>>>>> 标记", 8).FillWidth()
					ui.Row(c).Gap(6).Wrap().Children(func() {
						if btn("gt-cw-ours", "采用当前分支 (ours)") {
							ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
							defer cancel()
							txt, err := applyWorktreeConflictSide(ctx, cw.dir, cw.selected, "ours")
							if err != nil {
								cw.errText = err.Error()
							} else {
								cw.content = txt
								cw.notice = "已载入 ours 版本，请确认无冲突标记后暂存。"
								cw.errText = ""
							}
						}
						if btn("gt-cw-theirs", "采用合入分支 (theirs)") {
							ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
							defer cancel()
							txt, err := applyWorktreeConflictSide(ctx, cw.dir, cw.selected, "theirs")
							if err != nil {
								cw.errText = err.Error()
							} else {
								cw.content = txt
								cw.notice = "已载入 theirs 版本，请确认无冲突标记后暂存。"
								cw.errText = ""
							}
						}
						if mgBtn(c.Key("gt-cw-stage"), p, btnOpt{Label: "校验并暂存 (git add)", V: btnPrimary, Sm: true}).Clicked() {
							ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
							defer cancel()
							if err := saveAndStageWorktreeConflictFile(ctx, cw.dir, cw.selected, cw.content); err != nil {
								cw.errText = err.Error()
							} else {
								cw.errText = ""
								cw.notice = "已校验无冲突标记并暂存：" + cw.selected
								a.giteaRefreshConflictWorktree(f, ns)
							}
						}
					})
				}
				artGInput(c.Key("gt-cw-commit-msg"), p, &cw.commitMsg, "冲突解决提交说明", 30).FillWidth()
				ui.Row(c).Gap(6).Wrap().Children(func() {
					if btn("gt-cw-commit", "第 1 步：提交本地解决") {
						ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 15*time.Second)
						defer cancel()
						sha, err := commitWorktreeConflictResolution(ctx, cw.dir, cw.commitMsg)
						if err != nil {
							cw.errText = err.Error()
						} else {
							cw.committed = sha
							cw.errText = ""
							cw.notice = "已提交解决：" + shortHash(sha) + "，可执行第 2 步推送。"
						}
					}
					if mgBtn(c.Key("gt-cw-push"), p, btnOpt{Label: "第 2 步：显式推送 (非 force)", V: btnPrimary, Sm: true, Disabled: cw.committed == ""}).Clicked() {
						ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 20*time.Second)
						defer cancel()
						if err := pushWorktreeConflictResolution(ctx, cw.dir, cw.remote, cw.branch); err != nil {
							cw.errText = err.Error()
						} else {
							cw.pushed = true
							cw.errText = ""
							cw.notice = "已推送至 " + cw.remote + " " + cw.branch + "，正在刷新 PR…"
							a.giteaLoadPRBundle(f, ns, true)
						}
					}
				})
			})
		})
	})
}

func (a *App) giteaActionsView(c *ui.Context, p *theme.Palette, f *linkFlow, ns *giteaNativeSurface, btn func(string, string) bool, text func(string)) {
	ac := &ns.actions
	ov := ac.overview
	if ov == nil {
		if !ns.busy && ns.errText == "" {
			text("尚未加载 Actions 工作流。")
		}
		return
	}
	cp := a.collabTheme(p)
	ui.Row(c.Key("gt-act-dispatch")).FillWidth().Padding(12).Radius(10).Background(cp.surface).Border(1, cp.line).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
		giteaField(c.Key("gt-act-wf"), p, "工作流 ID", "输入工作流 ID", &ac.dispatchWF)
		giteaField(c.Key("gt-act-ref"), p, "分支或标签", "例如 main", &ac.dispatchRef)
		ui.Row(c).AlignSelf(ui.End).Children(func() {
			if mgBtn(c.Key("gt-act-go"), p, btnOpt{Label: "手动触发工作流", V: btnOutline, Sm: true, Disabled: ns.busy || strings.TrimSpace(ac.dispatchWF) == "" || strings.TrimSpace(ac.dispatchRef) == ""}).Clicked() {
				a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
					Op:             "actions_run_control",
					ActionsControl: "dispatch",
					WorkflowID:     strings.TrimSpace(ac.dispatchWF),
					Ref:            strings.TrimSpace(ac.dispatchRef),
				}, func(api.GiteaMutateResponse) {
					ns.notice = "已触发工作流 " + ac.dispatchWF
					a.giteaLoadActionsOverview(f, ns, "", 0)
				})
			}
		})
	})
	if len(ov.Runs) == 0 && len(ov.Jobs) == 0 {
		if !ns.busy && ns.errText == "" {
			cpCard(c, cp, "actions-empty", 16, func() {
				cpEmptyState(c, cp, cpIcTerminal, "暂无运行记录", "工作流运行后，可在这里选择作业并查看日志。", nil)
			})
		}
		return
	}
	giteaPanes(c, cp, "gt-act-layout", func() {
		ui.Text(c, fmt.Sprintf("运行记录 (%d)", len(ov.Runs))).FontWeight(600).FontSize(12).TextColor(p.Foreground)
		for i, run := range ov.Runs {
			r := run
			lbl := fmt.Sprintf("#%d · 第 %d 次 · %s", r.RunNumber, r.RunAttempt, r.DisplayTitle)
			if r.Conclusion != "" {
				lbl += " · " + r.Conclusion
			}
			if giteaListButton(c.Key("gt-run-"+strconv.Itoa(i)), cp, lbl, r.ID == ac.selectedRunID && r.RunAttempt == ac.selectedAttempt) {
				a.giteaLoadActionsOverview(f, ns, r.ID, r.RunAttempt)
			}
		}
		if ac.selectedRunID != "" {
			ui.Row(c.Key("gt-run-ctrls")).Gap(4).Wrap().Children(func() {
				for _, ctrl := range []struct{ id, label string }{
					{"cancel", "取消"},
					{"rerun", "重跑"},
					{"rerun_failed", "重跑失败作业"},
				} {
					if btn("gt-rctrl-"+ctrl.id, ctrl.label) {
						a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
							Op:             "actions_run_control",
							ActionsControl: ctrl.id,
							RunID:          ac.selectedRunID,
						}, func(api.GiteaMutateResponse) {
							ns.notice = "已发送运行控制指令：" + ctrl.label
							a.giteaLoadActionsOverview(f, ns, ac.selectedRunID, 0)
						})
					}
				}
			})
		}
		cpDivider(c, cp)
		ui.Text(c, fmt.Sprintf("作业 (%d)", len(ov.Jobs))).FontWeight(600).FontSize(12).TextColor(p.Foreground)
		for i, job := range ov.Jobs {
			j := job
			state := j.Conclusion
			if state == "" {
				state = j.Status
			}
			if giteaListButton(c.Key("gt-job-"+strconv.Itoa(i)), cp, j.Name+" · "+state, j.ID == ac.selectedJobID) {
				a.giteaStartJobLogStream(f, ns, j.RunID, j.RunAttempt, j.ID)
			}
		}
	}, func() {
		if len(ov.Jobs) == 0 || ac.selectedJobID == "" {
			cpEmptyState(c, cp, cpIcTerminal, "暂无作业日志", "选择有作业的运行记录后查看日志。", nil)
			return
		}
		streamStatus := "读取已停止"
		if ac.logStreaming {
			streamStatus = "分段流加载中…"
		} else if ac.logEOF {
			streamStatus = "已完成"
		}
		ui.Text(c, fmt.Sprintf("作业日志 · 运行 #%s · 第 %d 次 · 作业 #%s",
			ac.selectedRunID, ac.selectedAttempt, ac.selectedJobID)).FontSize(14).FontWeight(600).TextColor(cp.ink).Wrap()
		ui.Text(c, fmt.Sprintf("%s · %d/%d B", streamStatus, ac.logOffsetBytes, ac.logTotalBytes)).FontSize(12).TextColor(cp.muted)
		total := len(ac.logLines)
		ui.Row(c.Key("gt-log-pager")).Gap(6).Wrap().AlignItems(ui.Center).Children(func() {
			if total > 0 {
				ui.Text(c, fmt.Sprintf("显示 %d–%d / %d 行", ac.logLineOffset+1, min(ac.logLineOffset+nativeLogPageLines, total), total)).FontSize(12).TextColor(p.MutedForeground)
			} else if !ac.logStreaming {
				ui.Text(c, "此作业暂无日志。").FontSize(13).TextColor(cp.muted)
			}
			if ac.logLineOffset > 0 && btn("gt-log-prev", "上一屏 100 行") {
				ac.logLineOffset = max(0, ac.logLineOffset-nativeLogPageLines)
			}
			if ac.logLineOffset+nativeLogPageLines < total && btn("gt-log-next", "下一屏 100 行") {
				ac.logLineOffset += nativeLogPageLines
			}
			if ac.logStreaming && btn("gt-log-stop", "停止读取") {
				ac.stopStream()
			}
		})
		end := min(total, ac.logLineOffset+nativeLogPageLines)
		for i := ac.logLineOffset; i < end; i++ {
			ui.Text(c, fmt.Sprintf("%4d | %s", i+1, ac.logLines[i])).FontSize(12).TextColor(p.Foreground).FillWidth().Wrap().Selectable()
		}
	})
}

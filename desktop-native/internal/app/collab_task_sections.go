package app

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

func taskSectionLabel(c *ui.Context, cp cpTheme, title string) {
	ui.Text(c, title).FontSize(14).FontWeight(650).TextColor(cp.ink).Grow(1).MinWidth(0).Wrap()
}

func (ts *collabTaskDrawerState) rankPicker(c *ui.Context, cp cpTheme, id string, disabled bool) {
	rank := "member"
	if ts.assignPrimary == id {
		rank = "primary"
	} else if ts.assignDeputies[id] {
		rank = "deputy"
	}
	ui.Row(c.Key("rank-"+id)).FillWidth().Padding(0, 0, 4, 8).AlignItems(ui.Center).Wrap().Gap(4).Children(func() {
		ui.Text(c, "审核顺位").TextColor(cp.muted).FontSize(12).Grow(1)
		ui.Row(c).Disabled(disabled).Children(func() {
			cpSegTabs(c, cp, "rank-choices-"+id, []cpSegItem{{id: "primary", label: "主负责人"}, {id: "deputy", label: "副负责人"}, {id: "member", label: "成员"}}, rank, func(next string) {
				if disabled {
					return
				}
				if ts.assignPrimary == id {
					ts.assignPrimary = ""
				}
				delete(ts.assignDeputies, id)
				switch next {
				case "primary":
					ts.assignPrimary = id
				case "deputy":
					ts.assignDeputies[id] = true
				}
			})
		})
	})
}

func (a *App) taskAttachments(c *ui.Context, cp cpTheme, project, key, label string, files []collab.AttachmentView) {
	if len(files) == 0 {
		return
	}
	ui.Column(c.Key(key)).FillWidth().Gap(4).Children(func() {
		ui.Text(c, fmt.Sprintf("%s · %d", label, len(files))).FontSize(12).FontWeight(600).TextColor(cp.muted)
		for _, file := range files {
			ui.Row(c.Key(file.FileID)).FillWidth().Gap(8).AlignItems(ui.Center).Padding(6, 8).Radius(7).Background(cp.surfaceWell).Children(func() {
				ui.Column(c).MinWidth(0).Grow(1).Gap(2).Children(func() {
					ui.Text(c, file.Name).FontSize(13).TextColor(cp.ink).Wrap()
					ui.Text(c, cmpFileSize(int64(file.Size))).FontSize(11.5).TextColor(cp.muted)
				})
				if mgBtn(c.Key("download-"+file.FileID), cp.pal, btnOpt{V: btnOutline, Sm: true, Label: "下载", AriaLabel: "下载" + label + "：" + file.Name}).Shrink(0).Clicked() {
					a.collabDownloadAttachment(project, file)
				}
			})
		}
	})
}

type taskNoteOpen struct{}

// Keep the original rich text when expanded, including all inline references.
func (s cpRefScope) submissionText(c *ui.Context, cp cpTheme, key, title, text string, cur *collabNavEntry) {
	if text == "" {
		return
	}
	block := ui.Column(c.Key(key)).FillWidth().Gap(6)
	expanded := ui.Local(block, taskNoteOpen{}, func() bool { return false })
	long := utf8.RuneCountInString(text) > 140 || strings.Count(text, "\n") >= 4
	block.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(c, title).FontSize(12).FontWeight(600).TextColor(cp.muted).Grow(1)
			if long {
				label := "展开全文"
				if *expanded {
					label = "收起全文"
				}
				if mgBtn(c.Key(key+"-expand"), cp.pal, btnOpt{Label: label, V: btnGhost, Sm: true, AriaLabel: label + " · " + title}).Clicked() {
					*expanded = !*expanded
				}
			}
		})
		if long && !*expanded {
			ui.Text(c, text).FontSize(13).LineHeight(1.5).TextColor(cp.ink).FillWidth().Wrap().MaxLines(4)
			return
		}
		s.note(c, cp, text, 13, cur)
	})
}

func (a *App) taskHistoryRow(c *ui.Context, cp cpTheme, refs cpRefScope, cur *collabNavEntry, project, task, version string, h collab.TaskSubmissionView, button func(string, string, btnVariant, bool) bool) {
	cpSubtleCard(c, cp, "td-h-"+h.ID, 12, func() {
		label, tone := "待审核", "pending"
		if h.Review != nil {
			switch h.Review.Verdict {
			case "Approve":
				label, tone = "已通过", "done"
			case "Reject":
				label, tone = "已退回", "danger"
			default:
				label, tone = h.Review.Verdict, ""
			}
		}
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Text(c, agentMarked(fmt.Sprintf("第 %d 轮 · v%d", h.ExecutionCycle, h.SubmittedVersion), h.ViaAgent)).FontSize(14).FontWeight(650).TextColor(cp.ink).Grow(1)
			cpStatusPill(c, cp, tone, label)
		})
		refs.submissionText(c, cp, "submission-"+h.ID, "提交说明", cpField(h.Note), cur)
		if url := cpField(h.Link); url != "" {
			refs.note(c, cp, "交付链接："+url, 13, cur)
		}
		for idx, pr := range h.PullRequests {
			a.collabSubmittedPullRow(c, cp.pal, fmt.Sprintf("td-hpr-%s-%d", h.ID, idx), project, task, version, pr, button)
		}
		a.taskAttachments(c, cp, project, "attachments-"+h.ID, "提交附件", h.Attachments)
		if h.Review != nil && (cpField(h.Review.Reason) != "" || len(h.Review.Attachments) > 0) {
			cpDivider(c, cp)
			refs.submissionText(c, cp, "review-"+h.ID, "审核意见", cpField(h.Review.Reason), cur)
			a.taskAttachments(c, cp, project, "review-files-"+h.ID, "审核附件", h.Review.Attachments)
		}
		if reason := cpField(h.ReopenReason); reason != "" {
			cpBanner(c, cp, "reopen-"+h.ID, "warn", "重开原因", reason, nil)
		}
	})
}

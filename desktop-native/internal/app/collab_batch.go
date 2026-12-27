package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type panelBatchRow struct {
	name, summary, outcome string
	selected               bool
	payload                map[string]any
}
type panelBatchPlan struct {
	batch                       collab.ProjectBatchView
	template                    *collab.WorkflowTemplateView
	node, days, target          string
	cascade, set, busy, applied bool
	rows                        []panelBatchRow
}

func (b *panelBatchPlan) dueRows() []panelBatchRow {
	days, err := strconv.Atoi(strings.TrimSpace(b.days))
	if b.set {
		if _, err := time.Parse("2006-01-02T15:04", b.target); err != nil {
			return nil
		}
	} else if err != nil || days == 0 || days > 365 || days < -365 {
		return nil
	}
	var rows []panelBatchRow
	for _, g := range b.batch.Groups {
		row := panelBatchRow{name: g.GroupName, summary: "没有这个任务"}
		if g.Archived {
			row.summary = "项目已归档"
		} else {
			for _, t := range g.Tasks {
				if t.TemplateNodeID != b.node {
					continue
				}
				if t.State == "Done" && !t.CompletionStale {
					row.summary = "已完成"
					break
				}
				when := b.target
				if !b.set {
					if t.DueAt == nil {
						row.summary = "没有截止时间"
						break
					}
					// Shift the wall date, not the instant: preserve the hour across DST.
					local, e := time.Parse("2006-01-02 15:04", panelTime(t.DueAt, g.TimeZone))
					if e != nil {
						row.summary = "时区或截止时间无效"
						break
					}
					when = local.AddDate(0, 0, days).Format("2006-01-02T15:04")
				}
				row.payload = map[string]any{"projectId": g.ProjectID, "nodeId": t.NodeID, "expectedVersion": t.Version, "expectedTimeZone": g.TimeZone, "localDueAt": when}
				if b.cascade && t.DueAt != nil {
					row.payload["shiftDownstreamGraphRevision"] = g.GraphRevision
				}
				row.summary = panelTime(t.DueAt, g.TimeZone) + " → " + when + " · " + g.TimeZone
				row.selected = true
				break
			}
		}
		rows = append(rows, row)
	}
	return rows
}
func (a *App) panelBatchRun(b *panelBatchPlan, preview bool) {
	n := &a.collab.native
	if n.session == nil || b.busy || b.applied || b != n.ws.admin.batchPlan {
		return
	}
	b.busy = true
	if !preview {
		b.applied = true
	}
	gen, client := n.gen, n.session.Client
	rows := append([]panelBatchRow(nil), b.rows...)
	op := "task.due.update"
	if b.template != nil {
		op = "project.template.sync"
	}
	ctx, cancel := context.WithCancel(a.collabNativeCtx())
	n.ws.admin.batchCancel = cancel
	go func() {
		defer cancel()
		for i := range rows {
			row := &rows[i]
			if !row.selected || ctx.Err() != nil {
				continue
			}
			if op == "project.template.sync" {
				row.payload["apply"] = !preview
			}
			var receipt collab.CommandReceipt
			req, stop := context.WithTimeout(ctx, 15*time.Second)
			err := client.ExecuteCommand(req, op, collab.NewUUID(), row.payload, "", &receipt)
			stop()
			if err != nil {
				row.outcome = collab.DescribeError(err)
				row.selected = false
				if collab.IsUnauthorized(err) {
					a.update(func() {
						if n.gen == gen {
							a.collabNativeRevoked()
						}
					})
					return
				}
				continue
			}
			if preview {
				var r struct{ Updated, Added, Kept []string }
				if json.Unmarshal(receipt.Result, &r) != nil || r.Updated == nil || r.Added == nil || r.Kept == nil {
					row.outcome = "无法识别预览结果"
					row.selected = false
					continue
				}
				row.summary = fmt.Sprintf("更新 %d：%s · 新增 %d：%s · 已开工，保持不变 %d：%s", len(r.Updated), strings.Join(r.Updated, "、"), len(r.Added), strings.Join(r.Added, "、"), len(r.Kept), strings.Join(r.Kept, "、"))
			} else if op == "project.template.sync" {
				row.outcome = "已同步"
			} else {
				var r struct{ Shifted []json.RawMessage }
				if json.Unmarshal(receipt.Result, &r) != nil || r.Shifted == nil {
					row.outcome = "请核对改期结果"
				} else {
					row.outcome = fmt.Sprintf("已改，后续 %d 个任务一起移动", len(r.Shifted))
				}
			}
		}
		a.update(func() {
			if n.gen == gen && n.ws.admin.batchPlan == b {
				b.rows = rows
				b.busy = false
				n.ws.admin.batchCancel = nil
				if !preview {
					a.collabLoadBatches()
				}
			}
		})
	}()
}
func (a *App) panelBatchTable(c *ui.Context, p *theme.Palette, batch collab.ProjectBatchView, button func(string, string, btnVariant, bool) bool) {
	ad := &a.collab.native.ws.admin
	cp := a.collabTheme(p)
	var latest *collab.WorkflowTemplateView
	if ad.templates != nil {
		for i, t := range ad.templates.Templates {
			if t.ID == batch.TemplateID {
				latest = &ad.templates.Templates[i]
				break
			}
		}
	}
	total, done, count := 0, 0, 0
	avg := 0.0
	var behind []panelBatchRow
	var choices []collab.ProjectBatchTask
	seen := map[string]bool{}
	for _, g := range batch.Groups {
		total += g.TaskCount
		done += g.DoneCount
		if !g.Archived && g.TaskCount > 0 {
			count++
			avg += 100 * float64(g.DoneCount) / float64(g.TaskCount)
		}
		if !g.Archived && latest != nil && g.TemplateVersion < latest.Version {
			behind = append(behind, panelBatchRow{name: g.GroupName, selected: true, payload: map[string]any{"projectId": g.ProjectID, "templateId": latest.ID, "templateVersion": latest.Version, "expectedGraphRevision": g.GraphRevision}})
		}
		for _, t := range g.Tasks {
			if !seen[t.TemplateNodeID] {
				choices = append(choices, t)
				seen[t.TemplateNodeID] = true
			}
		}
	}
	avg /= float64(max(count, 1))
	ui.Text(c, batch.Name).FontSize(18).FontWeight(650).TextColor(cp.ink)
	summary := fmt.Sprintf("模板第 %d 版 · %d 个小组 · 共完成 %d / %d 个节点", batch.TemplateVersion, len(batch.Groups), done, total)
	if count >= 2 {
		summary += fmt.Sprintf(" · 各组平均完成 %.0f%%，低于平均 15 个百分点以上标为落后", avg)
	}
	ui.Text(c, summary).FontSize(13).TextColor(cp.muted).Wrap()
	for _, g := range batch.Groups {
		ui.Row(c.Key("btg-" + g.ProjectID)).FillWidth().Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
			ui.Text(c, g.GroupName).Width(100).TextColor(cp.ink)
			name := g.ProjectName
			if g.Archived {
				name += "（已归档）"
			}
			if button("btg-open-"+g.ProjectID, name, btnGhost, false) {
				a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: g.ProjectID, Tab: "canvas"})
			}
			ui.Box(c).Grow(1)
			cpProgressBar(c, cp, g.DoneCount, g.TaskCount, 112)
			ui.Text(c, fmt.Sprintf("%d / %d", g.DoneCount, g.TaskCount)).TextColor(cp.ink)
			if count >= 2 && !g.Archived && g.TaskCount > 0 && 100*float64(g.DoneCount)/float64(g.TaskCount) <= avg-15 {
				cpTagPill(c, cp, "danger", "落后")
			}
			ui.Text(c, fmt.Sprintf("逾期 %d · 待审核 %d", g.OverdueCount, g.InReviewCount)).TextColor(cp.muted)
		})
	}
	b := ad.batchPlan
	if b == nil || b.batch.ID != batch.ID {
		ui.Row(c).Wrap().Gap(8).Children(func() {
			if len(choices) > 0 && button("shift-"+batch.ID, "整批调整截止时间", btnOutline, b != nil) {
				ad.batchPlan = &panelBatchPlan{batch: batch, node: choices[0].TemplateNodeID, days: "1", cascade: true}
			}
			if len(behind) > 0 && button("sync-"+batch.ID, fmt.Sprintf("同步模板第 %d 版到 %d 个小组", latest.Version, len(behind)), btnOutline, b != nil) {
				ad.batchPlan = &panelBatchPlan{batch: batch, template: latest, rows: behind}
				a.panelBatchRun(ad.batchPlan, true)
			}
		})
		return
	}
	if b.template == nil && !b.busy && !b.applied {
		ui.Row(c).Gap(6).Wrap().Children(func() {
			for _, t := range choices {
				v := btnGhost
				if t.TemplateNodeID == b.node {
					v = btnOutline
				}
				if button("shift-node-"+t.TemplateNodeID, t.Title, v, false) {
					b.node = t.TemplateNodeID
				}
			}
		})
		ui.Row(c).Gap(8).Wrap().Children(func() {
			if button("shift-mode", map[bool]string{true: "统一改到同一时间", false: "按天顺延或提前"}[b.set], btnOutline, false) {
				b.set = !b.set
			}
			if b.set {
				artGInput(c.Key("shift-target"), p, &b.target, "YYYY-MM-DDTHH:MM", 32).Width(198)
			} else {
				artGInput(c.Key("shift-days"), p, &b.days, "天数（±365）", 32).Width(120)
			}
			if button("shift-next", map[bool]string{true: "一起移动后续任务：是", false: "一起移动后续任务：否"}[b.cascade], btnGhost, false) {
				b.cascade = !b.cascade
			}
		})
		b.rows = b.dueRows()
	}
	if b.busy {
		ui.Text(c, "正在按小组处理…").TextColor(cp.muted)
	} else {
		n := 0
		for i := range b.rows {
			row := &b.rows[i]
			ui.Row(c).Gap(8).FillWidth().Children(func() {
				if !b.applied && row.outcome == "" && b.template != nil && button(fmt.Sprintf("choose-%d", i), map[bool]string{true: "已选", false: "选择"}[row.selected], btnOutline, false) {
					row.selected = !row.selected
				}
				ui.Text(c, row.name+" · "+row.summary+" "+row.outcome).Grow(1).TextColor(cp.ink).Wrap()
			})
			if row.selected {
				n++
			}
		}
		if !b.applied && button("batch-apply", fmt.Sprintf("确认%s %d 个小组", map[bool]string{true: "同步", false: "改期"}[b.template != nil], n), btnPrimary, n == 0) {
			a.panelBatchRun(b, false)
		}
	}
	if button("batch-end", "完成", btnGhost, b.busy && b.applied) {
		if ad.batchCancel != nil {
			ad.batchCancel()
			ad.batchCancel = nil
		}
		ad.batchPlan = nil
	}
}

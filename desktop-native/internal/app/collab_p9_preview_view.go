package app

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func previewDecisionLabel(d string) string {
	switch d {
	case "Allowed":
		return "允许"
	case "Denied":
		return "拒绝"
	default:
		return "无法确定（取决于真实身份关系）"
	}
}

// collabRolePreviewPane renders the strictly isolated, read-only role preview workspace.
// Zero write commands, zero attachment downloads, zero AI/workspace-link triggers exist here.
func (a *App) collabRolePreviewPane(c *ui.Context, p *theme.Palette, button func(string, string, btnVariant, bool) bool) {
	cp := a.collabTheme(p)
	pv := &a.collab.native.ws.preview
	ui.Column(c.Key("pv-root")).Grow(1).FillWidth().FillHeight().MinWidth(0).MinHeight(0).Padding(20, 24).Gap(12).Background(cp.shell).Children(func() {
		ui.Column(c.Key("pv-head")).Shrink(0).Padding(14, 18).Gap(6).Radius(12).Background(cp.inReview.bg).Border(1, cp.inReview.border).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				cpStatusPill(c, cp, "inreview", "只读隔离")
				ui.Text(c, "角色预览 · 只读").FontSize(16).FontWeight(650).TextColor(cp.ink).Grow(1)
				if button("pv-exit", "退出预览", btnOutline, pv.exitBusy) {
					a.collabExitRolePreview(false)
					return
				}
			})
			rolesText := "正在核验"
			if pv.summary != nil {
				var names []string
				for _, r := range pv.summary.Roles {
					names = append(names, r.Name)
				}
				rolesText = strings.Join(names, "、")
			} else if pv.state.Phase == collab.SyncRevoked || pv.state.Phase == collab.SyncSessionExpired {
				rolesText = "已结束"
			}
			ui.Text(c, "目标角色："+rolesText).FontSize(12.5).FontWeight(550).TextColor(cp.ink)
			ui.Text(c, "仅展示真实身份与虚拟角色共同可见的数据。禁止写入、下载、导出或引用给 AI。").FontSize(12).TextColor(cp.inReview.fg).Wrap()
			if pv.summaryErr != "" {
				ui.Text(c, pv.summaryErr).FontSize(12).TextColor(cp.danger.fg)
			}
		})

		ui.Scroll(c.Key("pv-scroll")).Grow(1).FillWidth().MinWidth(0).MinHeight(0).Children(func() {
			ui.Column(c).FillWidth().Gap(12).Children(func() {
				switch pv.state.Phase {
				case collab.SyncHidden:
					ui.Column(c.Key("pv-hidden")).Padding(16).Radius(swCardRadius).Border(1, p.Border).Children(func() {
						ui.Text(c, "目标角色当前没有项目查看权。授权恢复后会自动显示。").TextColor(p.Foreground)
					})
				case collab.SyncRevoked, collab.SyncSessionExpired:
					ui.Column(c.Key("pv-revoked")).Padding(16).Radius(swCardRadius).Border(1, p.Border).Children(func() {
						ui.Text(c, "预览已结束或不可访问。").TextColor(p.Destructive)
					})
				case collab.SyncLive:
					proj := pv.state.Projection
					if proj == nil {
						ui.Text(c, "正在验证预览授权…").TextColor(p.MutedForeground)
						break
					}
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, proj.Name).FontWeight(600).TextColor(p.Foreground).Grow(1)
						tv, cv := btnOutline, btnGhost
						if pv.tab == "tasks" {
							tv, cv = btnGhost, btnOutline
						}
						if button("pv-tab-canvas", "流程画布", tv, false) {
							pv.tab = "canvas"
						}
						if button("pv-tab-tasks", "任务列表", cv, false) {
							pv.tab = "tasks"
						}
					})
					if pv.tab == "canvas" {
						// Read-only node summary list + canvas preview.
						ui.Column(c.Key("pv-canvas-list")).Padding(10).Gap(4).Radius(swCardRadius).Border(1, p.Border).Children(func() {
							for _, nd := range proj.Nodes {
								if nd.ArchivedAt != nil {
									continue
								}
								node := nd
								if button("pv-cn-"+node.ID, fmt.Sprintf("%s · %s", node.Title, collabTaskStateText(node)), btnGhost, false) {
									pv.taskID = node.ID
									pv.detail = nil
									pv.detailBefore = nil
									pv.detailReqKey = ""
								}
							}
							if len(proj.Nodes) == 0 {
								ui.Text(c, "没有可见的任务。").TextColor(p.MutedForeground)
							}
						})
					} else {
						ui.Column(c.Key("pv-tasks")).Padding(10).Gap(4).Radius(swCardRadius).Border(1, p.Border).Children(func() {
							for _, nd := range proj.Nodes {
								node := nd
								if button("pv-tk-"+node.ID, fmt.Sprintf("%s · %s", node.Title, collabTaskStateText(node)), btnOutline, false) {
									pv.taskID = node.ID
									pv.detail = nil
									pv.detailBefore = nil
									pv.detailReqKey = ""
								}
							}
							if len(proj.Nodes) == 0 {
								ui.Text(c, "没有可见的任务。").TextColor(p.MutedForeground)
							}
						})
					}

					// Read-only Preview Task Detail Drawer (metadata only, ZERO download/write buttons).
					if pv.taskID != "" {
						a.collabEnsurePreviewTaskDetail(pv.taskID)
						ui.Column(c.Key("pv-detail-"+pv.taskID)).Padding(12).Gap(6).Radius(swCardRadius).Border(1, p.Primary).Children(func() {
							ui.Row(c).AlignItems(ui.Center).Children(func() {
								ui.Text(c, "预览任务详情（只读 · 仅元数据）").FontWeight(600).TextColor(p.Foreground).Grow(1)
								if button("pv-det-close", "关闭详情", btnGhost, false) {
									pv.taskID = ""
									pv.detail = nil
								}
							})
							if pv.detailErr != "" {
								ui.Text(c, pv.detailErr).FontSize(12).TextColor(p.Destructive)
							} else if pv.detail == nil {
								ui.Text(c, "正在读取任务详情…").FontSize(12).TextColor(p.MutedForeground)
							} else {
								d := pv.detail
								ui.Text(c, d.Task.Title+" · "+collabTaskStateText(d.Task)).FontWeight(600).TextColor(p.Foreground)
								if d.Task.Description != "" {
									ui.Text(c, d.Task.Description).TextColor(p.Foreground).Wrap()
								}
								if len(d.CurrentAttachments) > 0 {
									ui.Text(c, "当前附件（仅元数据，不可下载）").FontWeight(600).FontSize(12).TextColor(p.Foreground)
									for _, att := range d.CurrentAttachments {
										ui.Text(c, fmt.Sprintf("• %s · %d 字节", att.Name, att.Size)).FontSize(12).TextColor(p.MutedForeground)
									}
								}
								for _, h := range d.History {
									ui.Text(c, fmt.Sprintf("提交轮次 #%d · 版本 v%d", h.ExecutionCycle, h.SubmittedVersion)).FontSize(12).TextColor(p.Foreground)
									if h.Note != nil && *h.Note != "" {
										ui.Text(c, *h.Note).FontSize(12).TextColor(p.MutedForeground).Wrap()
									}
									for _, att := range h.Attachments {
										ui.Text(c, fmt.Sprintf("  附件：%s · %d 字节（不可下载）", att.Name, att.Size)).FontSize(11).TextColor(p.MutedForeground)
									}
								}
								if d.NextBefore != nil {
									nb := *d.NextBefore
									if button("pv-det-more", "更早记录", btnOutline, pv.detailLoading) {
										pv.detailBefore = &nb
										pv.detailReqKey = ""
									}
								}
							}
						})
					}
				default:
					ui.Text(c, "正在验证预览授权，暂不显示项目内容。").TextColor(p.MutedForeground)
				}

				if pv.summary != nil {
					ui.Column(c.Key("pv-caps")).Padding(12).Gap(4).Radius(swCardRadius).Border(1, p.Border).Children(func() {
						ui.Text(c, "模拟能力").FontWeight(600).TextColor(p.Foreground)
						for _, capRow := range pv.summary.Capabilities {
							ui.Text(c, fmt.Sprintf("%s · %s", collab.ProjectPermissionLabel(capRow.Permission), previewDecisionLabel(capRow.Decision))).FontSize(12).TextColor(p.Foreground).Wrap()
						}
					})
				}
			})
		})
	})
}

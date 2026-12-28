package app

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) collabTaskDrawer(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, cur *collabNavEntry, node *collab.ProjectTaskView, height float32, button func(string, string, btnVariant, bool) bool) {
	cp := a.collabTheme(p)
	ws := &a.collab.native.ws
	ts := &ws.task
	a.collabEnsureTaskDetail(proj, node)

	root := ui.Column(c.Key("td-root-"+node.ID)).Radius(12).Border(1, cp.line).Background(cp.surface).Clip()
	if height > 0 {
		root.Width(380).Shrink(0).Height(height)
	} else {
		root.FillWidth()
	}
	root.Children(func() {
		ui.Row(c.Key("td-head")).FillWidth().Shrink(0).Padding(12, 18).AlignItems(ui.Center).Gap(6).Children(func() {
			ui.Text(c, "任务详情").FontSize(13).FontWeight(650).TextColor(cp.ink).Grow(1)
			if button("td-refresh", "刷新", btnGhost, ts.loading || ts.busy) {
				a.collabForceReloadTaskDetail()
			}
			if button("td-close", "关闭详情", btnGhost, false) {
				cur.TaskID = ""
				return
			}
		})
		cpDivider(c, cp)

		body := func() {
			// Title & semantic status pill row
			title := node.Title
			if node.Milestone {
				title = "◆ " + title
			}
			ui.Row(c).Gap(10).FillWidth().AlignItems(ui.Start).Children(func() {
				ui.Text(c, title).FontSize(16).FontWeight(650).TextColor(cp.ink).MinWidth(0).Grow(1).Wrap()
				tone := node.State
				if node.State == "Done" && node.CompletionStale {
					tone = "stale"
				}
				cpStatusPill(c, cp, tone, collabTaskStateText(*node)).Shrink(0)
			})
			if ts.detail != nil && ts.detail.IsOverdue {
				cpStatusPill(c, cp, "danger", "已逾期")
			}

			// Notices & Errors
			if ws.attachNotice != "" {
				cpBanner(c, cp, "td-att-notice", "info", "", ws.attachNotice, nil)
			}
			if ts.notice != "" {
				cpBanner(c, cp, "td-notice", "info", "", ts.notice, nil)
			}
			if ts.errText != "" {
				cpBanner(c, cp, "td-err", "danger", "", "读取任务详情失败："+ts.errText, nil)
			}
			if ts.actionErr != "" {
				cpBanner(c, cp, "td-act-err", "danger", "", ts.actionErr, nil)
			}

			// Lost-receipt / Unknown-outcome recovery banner
			if pend := ts.pending; pend != nil && pend.unknown {
				ui.Column(c.Key("td-unknown")).FillWidth().Padding(12).Gap(6).Radius(10).Background(cp.danger.bg).Border(1, cp.danger.border).Children(func() {
					ui.Text(c, "上次操作结果未知："+pend.label).FontWeight(600).FontSize(12.5).TextColor(cp.danger.fg)
					if pend.summary != "" {
						ui.Text(c, pend.summary).FontSize(12).TextColor(cp.ink).Wrap()
					}
					if pend.verified && pend.verifyNote != "" {
						ui.Text(c, pend.verifyNote).FontSize(12).TextColor(cp.ink).Wrap()
					} else {
						ui.Text(c, "为避免重复写入，必须先向服务器核实远端状态，再决定使用原幂等键重试或采纳当前状态。").FontSize(12).TextColor(cp.muted).Wrap()
					}
					ui.Row(c).Gap(6).Wrap().Children(func() {
						if button("td-unk-verify", "先核实远端状态", btnOutline, ts.busy) {
							a.collabVerifyPendingTaskCmd()
						}
						if pend.verified {
							if button("td-unk-retry", "使用原请求重试", btnPrimary, ts.busy) {
								a.collabRetryPendingTaskCmd()
							}
							if button("td-unk-adopt", "采纳当前远端状态并结束挂起", btnGhost, ts.busy) {
								a.collabAdoptRemoteAfterUnknown()
							}
						}
					})
				})
			}

			if ts.detail == nil {
				if ts.loading {
					ui.Text(c, "正在读取任务详情…").FontSize(13).TextColor(cp.muted)
				}
				return
			}
			detail := ts.detail
			refs := cpRefScope{detail.Mentionable, proj.Nodes, detail.GiteaReferences}
			caps := detail.Capabilities
			isArchived := proj.ArchivedAt != nil || detail.Task.ArchivedAt != nil
			actionsDisabled := ts.busy || isArchived || (ts.pending != nil && ts.pending.unknown)

			// Description & Description Attachments
			taskVerStr := strconv.FormatInt(int64(detail.Task.Version), 10)
			ui.Column(c.Key("td-desc")).Gap(4).Children(func() {
				if detail.Task.Description != "" {
					refs.note(c, cp, detail.Task.Description, 14, cur)
					a.collabGiteaReferencesSection(c, p, "td-desc-refs", proj.ProjectID, node.ID, taskVerStr, detail.Task.Description, detail.GiteaReferences, button)
				} else {
					ui.Text(c, "暂无任务说明。").FontSize(12.5).TextColor(cp.muted)
				}
				for _, att := range detail.DescriptionAttachments {
					aRow := att
					if button("td-datt-"+aRow.FileID, fmt.Sprintf("下载：%s（%d B）", aRow.Name, aRow.Size), btnGhost, false) {
						a.collabDownloadAttachment(proj.ProjectID, aRow)
					}
				}
			})

			// Checklist
			if len(detail.Task.Checklist) > 0 {
				cpDivider(c, cp)
				ui.Column(c.Key("td-cl")).FillWidth().Padding(8, 0).Gap(8).Children(func() {
					doneCnt := 0
					for _, it := range detail.Task.Checklist {
						if it.Checked {
							doneCnt++
						}
					}
					ui.Text(c, fmt.Sprintf("检查清单（%d/%d）", doneCnt, len(detail.Task.Checklist))).FontWeight(600).FontSize(12).TextColor(p.Foreground)
					for _, it := range detail.Task.Checklist {
						item := it
						mark := "☐"
						if item.Checked {
							mark = "☑"
						}
						req := ""
						if item.Required {
							req = " [必做]"
						}
						lbl := mark + " " + item.Text + req
						if caps.CanCheckList {
							if button("td-cli-"+item.ID, lbl, btnGhost, actionsDisabled) {
								a.collabExecTaskCmd("task.checklist.check", "更新检查项", item.Text, "", map[string]any{
									"projectId": proj.ProjectID,
									"nodeId":    node.ID,
									"itemId":    item.ID,
									"checked":   !item.Checked,
								}, nil)
							}
						} else {
							ui.Text(c, lbl).FontSize(12).TextColor(p.Foreground).Wrap()
						}
					}
				})
			}

			// Schedule & Due Date
			{
				cpDivider(c, cp)
				ui.Column(c.Key("td-sched")).FillWidth().Padding(8, 0).Gap(8).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Children(func() {
						ui.Text(c, "时间安排").FontWeight(600).FontSize(12).TextColor(p.Foreground).Grow(1)
						if button("td-sched-tog", map[bool]string{true: "收起", false: "展开"}[ts.showSchedule], btnGhost, false) {
							ts.showSchedule = !ts.showSchedule
						}
					})
					if ts.showSchedule {
						row := func(label string, value *string, empty string) {
							text := empty
							if value != nil {
								text = panelTime(value, proj.TimeZone)
							}
							ui.Row(c).FillWidth().Gap(8).Children(func() {
								ui.Text(c, label).FontSize(13).TextColor(cp.muted).Width(80)
								ui.Text(c, text).FontSize(13).TextColor(cp.ink)
							})
						}
						if !caps.CanEditDue {
							row("计划开始", detail.Task.PlannedStartAt, "未设置")
							row("截止时间", detail.Task.DueAt, "未设置截止时间")
						}
						if detail.Task.Milestone {
							row("确认达成", detail.Task.CompletedAt, "尚未确认")
						} else {
							row("实际开始", detail.Task.StartedAt, "尚未开工")
							row("实际完成", detail.Task.CompletedAt, "尚未审核通过")
						}
						if !caps.CanEditDue {
							return
						}
						if !ts.bindSchedule(&detail.Task, proj.TimeZone) {
							ui.Text(c, "无法按项目时区读取计划，请检查时间和时区。").TextColor(cp.danger.fg)
							return
						}
						ui.Text(c, "计划开始（"+proj.TimeZone+"）").FontSize(13).TextColor(cp.ink)
						artGInput(c.Key("td-plan-in"), p, &ts.planLocal, "计划开始 YYYY-MM-DDTHH:MM（留空清除）", 30).FillWidth()
						if button("td-plan-save", "保存计划开始", btnOutline, actionsDisabled) {
							var val *string
							if s := strings.TrimSpace(ts.planLocal); s != "" {
								val = &s
							}
							a.collabExecTaskCmd("task.plan.update", "更新计划开始", "", "", map[string]any{
								"projectId":           proj.ProjectID,
								"nodeId":              node.ID,
								"expectedTimeZone":    proj.TimeZone,
								"localPlannedStartAt": val,
							}, nil)
						}
						ui.Text(c, "截止时间（"+proj.TimeZone+"）").FontSize(13).TextColor(cp.ink)
						artGInput(c.Key("td-due-in"), p, &ts.dueLocal, "截止时间 YYYY-MM-DDTHH:MM（留空清除）", 30).FillWidth()
						ds := collab.DownstreamTasks(proj.Nodes, proj.EffectiveEdges, node.ID)
						if len(ds) > 0 {
							lbl := fmt.Sprintf("同时顺延下游 %d 个未完成任务：关", len(ds))
							if ts.shiftDownstream {
								lbl = fmt.Sprintf("同时顺延下游 %d 个未完成任务：开", len(ds))
							}
							if button("td-due-shift", lbl, btnGhost, false) {
								ts.shiftDownstream = !ts.shiftDownstream
							}
						}
						if button("td-due-save", "保存截止时间", btnOutline, actionsDisabled) {
							var val *string
							if s := strings.TrimSpace(ts.dueLocal); s != "" {
								val = &s
							}
							payload := map[string]any{
								"projectId":        proj.ProjectID,
								"nodeId":           node.ID,
								"expectedVersion":  detail.Task.Version,
								"expectedTimeZone": proj.TimeZone,
								"localDueAt":       val,
							}
							if ts.shiftDownstream && len(ds) > 0 && val != nil {
								payload["shiftDownstreamGraphRevision"] = proj.GraphRevision
							}
							a.collabExecTaskCmd("task.due.update", "更新截止时间", "", "", payload, nil)
						}
					}
				})
			}

			// Assignees & Ranks
			if !detail.Task.Milestone {
				cpDivider(c, cp)
				ui.Column(c.Key("td-assign")).FillWidth().Padding(8, 0).Gap(8).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Children(func() {
						ui.Text(c, fmt.Sprintf("负责人与审核顺位（%d 人）", len(detail.Task.AssigneeIDs))).FontWeight(600).FontSize(12).TextColor(p.Foreground).Grow(1)
						if proj.Capabilities.CanAssignTasks && button("td-assign-tog", map[bool]string{true: "收起", false: "管理"}[ts.showAssign], btnGhost, false) {
							ts.showAssign = !ts.showAssign
						}
					})
					ui.Row(c).FillWidth().Gap(6).Wrap().Children(func() {
						if len(detail.Task.AssigneeIDs) == 0 {
							ui.Text(c, "未指派").FontSize(13).TextColor(cp.muted)
						}
						for _, uid := range detail.Task.AssigneeIDs {
							label := taskMemberName(proj, detail, uid)
							if detail.Task.PrimaryAssigneeID != nil && *detail.Task.PrimaryAssigneeID == uid {
								label = "主 · " + label
							} else if slices.Contains(detail.Task.DeputyAssigneeIDs, uid) {
								label = "副 · " + label
							}
							cpTagPill(c, cp, "ready", label)
						}
					})
					if ts.showAssign && proj.Capabilities.CanAssignTasks {
						started := detail.ExecutionCycle > 0
						if started {
							ui.Text(c, "任务已开始：仅可移除负责人或调整主/副顺位；已完成任务仅可调整顺位。").FontSize(12).TextColor(p.MutedForeground).Wrap()
						}
						for _, m := range proj.AssignableMembers {
							mem := m
							sel := ts.assignDraft[mem.UserID]
							ui.Row(c.Key("td-as-" + mem.UserID)).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
								if cpMemberChoice(c.Key("td-as-chk-"+mem.UserID), cp, mem, sel, actionsDisabled) {
									ts.assignDraft[mem.UserID] = !sel
									if sel && ts.assignPrimary == mem.UserID {
										ts.assignPrimary = ""
									}
									if sel {
										delete(ts.assignDeputies, mem.UserID)
									}
								}
								if sel {
									pv := btnGhost
									if ts.assignPrimary == mem.UserID {
										pv = btnOutline
									}
									if button("td-as-pri-"+mem.UserID, "主", pv, actionsDisabled) {
										if ts.assignPrimary == mem.UserID {
											ts.assignPrimary = ""
										} else {
											ts.assignPrimary = mem.UserID
											delete(ts.assignDeputies, mem.UserID)
										}
									}
									dv := btnGhost
									if ts.assignDeputies[mem.UserID] {
										dv = btnOutline
									}
									if button("td-as-dep-"+mem.UserID, "副", dv, actionsDisabled) {
										if ts.assignDeputies[mem.UserID] {
											delete(ts.assignDeputies, mem.UserID)
										} else {
											ts.assignDeputies[mem.UserID] = true
											if ts.assignPrimary == mem.UserID {
												ts.assignPrimary = ""
											}
										}
									}
								}
							})
						}
						if button("td-as-save", "保存负责人设置", btnPrimary, actionsDisabled) {
							var ids, deps []string
							for id, ok := range ts.assignDraft {
								if ok {
									ids = append(ids, id)
								}
							}
							for id, ok := range ts.assignDeputies {
								if ok && ts.assignDraft[id] {
									deps = append(deps, id)
								}
							}
							payload := map[string]any{
								"projectId":       proj.ProjectID,
								"nodeId":          node.ID,
								"assigneeIds":     ids,
								"expectedVersion": detail.Task.Version,
							}
							if ts.assignPrimary != "" && ts.assignDraft[ts.assignPrimary] {
								payload["primaryId"] = ts.assignPrimary
							}
							if len(deps) > 0 {
								payload["deputyIds"] = deps
							}
							a.collabExecTaskCmd("task.assign", "调整负责人", "", "", payload, nil)
						}
					}
				})
			}

			// Access Scope
			{
				cpDivider(c, cp)
				ui.Column(c.Key("td-access")).FillWidth().Padding(8, 0).Gap(8).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Children(func() {
						scopeTxt := "全部成员可见"
						if detail.Task.AccessLimited {
							scopeTxt = "仅负责人与指定成员可见"
						}
						ui.Text(c, "访问范围："+scopeTxt).FontWeight(600).FontSize(12).TextColor(p.Foreground).Grow(1)
						if proj.Capabilities.CanAssignTasks && button("td-acc-tog", map[bool]string{true: "收起", false: "修改"}[ts.showAccess], btnGhost, false) {
							ts.showAccess = !ts.showAccess
						}
					})
					if ts.showAccess && proj.Capabilities.CanAssignTasks {
						limLbl := "限制为指定成员可见：关"
						if ts.accessLimited {
							limLbl = "限制为指定成员可见：开"
						}
						if button("td-acc-lim", limLbl, btnOutline, actionsDisabled) {
							ts.accessLimited = !ts.accessLimited
						}
						if ts.accessLimited {
							for _, m := range proj.AssignableMembers {
								mem := m
								sel := ts.accessViewers[mem.UserID]
								if cpMemberChoice(c.Key("td-acc-v-"+mem.UserID), cp, mem, sel, actionsDisabled) {
									ts.accessViewers[mem.UserID] = !sel
								}
							}
						}
						if button("td-acc-save", "保存可见范围", btnPrimary, actionsDisabled) {
							var vids []string
							if ts.accessLimited {
								for id, ok := range ts.accessViewers {
									if ok {
										vids = append(vids, id)
									}
								}
							}
							a.collabExecTaskCmd("task.access.set", "修改可见范围", "", "", map[string]any{
								"projectId":       proj.ProjectID,
								"nodeId":          node.ID,
								"limited":         ts.accessLimited,
								"viewerIds":       vids,
								"expectedVersion": detail.Task.Version,
							}, nil)
						}
					}
				})
			}

			// Upstream & Downstream Dependencies
			var upEdges, downEdges []collab.ProjectEdgeView
			for _, e := range proj.EffectiveEdges {
				if e.ToNodeID == node.ID {
					upEdges = append(upEdges, e)
				}
				if e.FromNodeID == node.ID {
					downEdges = append(downEdges, e)
				}
			}
			if len(upEdges) > 0 || len(downEdges) > 0 {
				cpHairlineSection(c, cp, "td-deps", fmt.Sprintf("可见依赖（汇合：%s）", collab.JoinText(detail.Task.EffectiveJoin)), nil, func() {
					if len(upEdges) > 0 {
						ui.Text(c, "上游前置").FontSize(11.5).TextColor(cp.muted)
						for _, e := range upEdges {
							fromID := e.FromNodeID
							if cpDependency(c, cp, "td-up-"+fromID, "←", taskNodeTitle(proj, fromID), collab.ThresholdText(e.Threshold)) {
								cur.TaskID = fromID
								return
							}
						}
					}
					if len(downEdges) > 0 {
						ui.Text(c, "下游依赖").FontSize(11.5).TextColor(cp.muted)
						for _, e := range downEdges {
							toID := e.ToNodeID
							if cpDependency(c, cp, "td-dn-"+toID, "→", taskNodeTitle(proj, toID), collab.ThresholdText(e.Threshold)) {
								cur.TaskID = toID
								return
							}
						}
					}
				})
			}

			// Quick Action Bar (Start / Override / Nudge / Milestone Confirm / Manual Release)
			if caps.CanStart || caps.CanStartWithOverride || caps.CanNudge || caps.CanRelease || caps.CanIssueOverride || caps.CanSignOff {
				cpHairlineSection(c, cp, "td-gates", "流转与放行", nil, func() {
					if detail.GateOverride != nil {
						if ts.gateExpired {
							ui.Text(c, "强制开工凭证已到期，请刷新或重新签发。").FontSize(12).TextColor(cp.danger.fg)
						} else {
							ui.Text(c, fmt.Sprintf("强制开工凭证有效至：%s", detail.GateOverride.ExpiresAt)).FontSize(12).TextColor(cp.ink)
						}
					}
					ui.Row(c).Gap(6).Wrap().Children(func() {
						if caps.CanStart && button("td-start", "开始任务", btnPrimary, actionsDisabled) {
							a.collabExecTaskCmd("task.start", "开始任务", "开始任务 "+node.Title, "", map[string]any{
								"projectId":       proj.ProjectID,
								"nodeId":          node.ID,
								"expectedVersion": detail.Task.Version,
							}, nil)
						}
						if caps.CanStartWithOverride && button("td-start-ov", "凭强制凭证开工", btnPrimary, actionsDisabled || ts.gateExpired) {
							a.collabExecTaskCmd("task.start.override", "强制开工", "凭放行凭证开工 "+node.Title, "", map[string]any{
								"projectId":     proj.ProjectID,
								"nodeId":        node.ID,
								"ticketVersion": detail.Task.Version,
							}, nil)
						}
						if caps.CanSignOff && button("td-signoff", "会签确认", btnOutline, actionsDisabled) {
							a.collabExecTaskCmd("task.signoff", "会签确认", "会签确认 "+node.Title, "", map[string]any{
								"projectId": proj.ProjectID,
								"nodeId":    node.ID,
							}, nil)
						}
						if caps.CanNudge && button("td-nudge", "催办负责人", btnOutline, actionsDisabled) {
							a.collabExecTaskCmd("task.nudge", "催办任务", "催办 "+node.Title, "", map[string]any{
								"projectId": proj.ProjectID,
								"nodeId":    node.ID,
							}, nil)
						}
					})
					if caps.CanRelease || caps.CanIssueOverride {
						artGInput(c.Key("td-gate-reason"), p, &ts.gateReason, "放行/签发原因（必填）", 30).FillWidth()
						ui.Row(c).Gap(6).Wrap().Children(func() {
							if caps.CanRelease && button("td-release", "手动放行", btnOutline, actionsDisabled || strings.TrimSpace(ts.gateReason) == "") {
								r := strings.TrimSpace(ts.gateReason)
								a.collabExecTaskCmd("task.gate.release", "手动放行", "手动放行："+r, "", map[string]any{
									"projectId":       proj.ProjectID,
									"nodeId":          node.ID,
									"expectedVersion": detail.Task.Version,
									"reason":          r,
								}, func() { ts.gateReason = "" })
							}
							if caps.CanIssueOverride && button("td-issue-ov", "签发强制开工凭证", btnOutline, actionsDisabled || strings.TrimSpace(ts.gateReason) == "") {
								r := strings.TrimSpace(ts.gateReason)
								a.collabExecTaskCmd("task.gate.override", "签发强制开工凭证", "强制放行凭证："+r, "", map[string]any{
									"projectId":           proj.ProjectID,
									"nodeId":              node.ID,
									"expectedTaskVersion": detail.Task.Version,
									"reason":              r,
								}, func() { ts.gateReason = "" })
							}
						})
					}
				})
			}

			// Code Repository, Worktree Binding & Returned Line Reference
			cpSubtleCard(c, cp, "td-repo", 12, func() {
				ui.Text(c, "代码仓库与工作树").FontWeight(620).FontSize(12.5).TextColor(cp.ink)
				var boundURL, boundName string
				if detail.Gitea != nil {
					if detail.Gitea.RepositoryURL != nil {
						boundURL = *detail.Gitea.RepositoryURL
					}
					if detail.Gitea.Repository != nil {
						boundName = *detail.Gitea.Repository
					}
				}
				if boundURL == "" && detail.GiteaRepositoryURL != nil {
					boundURL = *detail.GiteaRepositoryURL
				}
				if boundURL != "" {
					label := boundURL
					if boundName != "" {
						label = boundName + " · " + boundURL
					}
					ui.Text(c, "已绑定 Gitea 仓库").FontSize(12).TextColor(cp.muted)
					ui.Text(c, label).FontSize(12).TextColor(cp.ink).Wrap().FillWidth()
				} else {
					ui.Text(c, "未绑定 Gitea 仓库。").FontSize(12).TextColor(cp.muted)
				}
				if wt := a.collabLocalWorktreeSummary(proj.ProjectID); wt != "" {
					ui.Text(c, "本机工作树："+wt).FontSize(12).TextColor(cp.muted).Wrap()
				}
				ui.Row(c).FillWidth().Gap(6).Wrap().Children(func() {
					// Equal bases keep both columns aligned even with different labels.
					button := func(key, label string, v btnVariant, disabled bool) bool {
						return mgBtn(c.Key(key), p, btnOpt{V: v, Label: label, Disabled: disabled, Sm: true}).Basis(142).Grow(1).MinWidth(0).Height(32).Clicked()
					}
					if !webBuild && a.collab.gitea != "" && boundURL != "" && button("td-browse-repo", "浏览仓库", btnOutline, false) {
						a.collabOpenNativeCode(proj.ProjectID, node.ID, taskVerStr, "")
					}
					if button("td-link-wt", "关联工作树", btnOutline, false) {
						a.collabOpenLocalWorkspaceLink(proj.ProjectID, node.ID)
					}
					if !webBuild && collabGitHubHostsText() != "" && button("td-open-gh", "GitHub 只读 PR", btnOutline, false) {
						a.collabOpenNativeGitHub(proj.ProjectID, node.ID, taskVerStr, "", "", "")
					}
					if a.collab.native.ws.preview.client == nil {
						isTaskArchived := node.ArchivedAt != nil || proj.ArchivedAt != nil
						if !isTaskArchived && button("td-open-assist", "交给 AI · 引用与交付", btnOutline, false) {
							var q workQuote
							if ref := ts.lastCodeRef; ref != nil && ref.ProjectID == proj.ProjectID && ref.TaskID == node.ID &&
								!ref.ReadOnlyManual && ref.Provider == "gitea" && ref.Kind == "diff" && ref.HeadSHA != "" {
								q = workQuote{
									Number:   ref.Number,
									Head:     ref.HeadSHA,
									Base:     ref.BaseSHA,
									User:     ref.User,
									Account:  ref.Account,
									Location: ref.Location,
									Text:     ref.LineText,
								}
							}
							a.collabOpenNativeTaskSubflow(proj.ProjectID, node.ID, "assist", q)
						}
						if !webBuild && !isTaskArchived && designEnabled() && button("td-open-design", "Design · 设计画布", btnOutline, false) {
							a.collabOpenNativeTaskSubflow(proj.ProjectID, node.ID, "design", workQuote{})
						}
						if !webBuild && swarmEnabled() && button("td-open-swarm", "成员与分身", btnOutline, false) {
							a.collabOpenNativeTaskSubflow(proj.ProjectID, node.ID, "swarm", workQuote{})
						}
						if learningEnabled() && button("td-open-learning", "项目学习", btnOutline, false) {
							a.collabOpenNativeTaskSubflow(proj.ProjectID, node.ID, "learning", workQuote{})
						}
					}
				})
				if ref := ts.lastCodeRef; ref != nil && ref.ProjectID == proj.ProjectID && ref.TaskID == node.ID {
					ui.Column(c.Key("td-coderef")).Padding(10).Gap(4).Radius(8).Background(cp.surface).Border(1, cp.line).Children(func() {
						tag := "已绑定核验"
						tagTone := "done"
						if ref.ReadOnlyManual {
							tag = "人工标签 · 只读"
							tagTone = "inreview"
						}
						ui.Row(c).Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
							ui.Text(c, fmt.Sprintf("代码行引用（%s）", ref.Provider)).FontWeight(600).FontSize(11.5).TextColor(cp.ink)
							cpTagPill(c, cp, tagTone, tag)
						})
						ui.Text(c, fmt.Sprintf("实例：%s · 账号：%s（ID %s）· 仓库：%s（ID %s）", ref.Host, ref.User, ref.Account, ref.Repo, ref.RepositoryID)).FontSize(11).TextColor(cp.muted).Wrap()
						shaInfo := ""
						if ref.HeadSHA != "" {
							shaInfo = "head " + ref.HeadSHA
							if ref.BaseSHA != "" {
								shaInfo += " · base " + ref.BaseSHA
							}
						} else if ref.RefSHA != "" {
							shaInfo = "commit " + ref.RefSHA
						}
						if shaInfo != "" {
							ui.Text(c, shaInfo).FontSize(11).TextColor(cp.muted).Wrap()
						}
						ui.Text(c, ref.Location+" · "+ref.LineText).FontSize(12).TextColor(cp.ink).Wrap()
						if button("td-coderef-clear", "清除引用", btnGhost, false) {
							ts.lastCodeRef = nil
						}
					})
				}
			})

			// OA Sign-offs status
			if len(detail.Task.Signoffs) > 0 || caps.CanSetSigners {
				cpDivider(c, cp)
				ui.Column(c.Key("td-signers")).FillWidth().Padding(8, 0).Gap(8).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Children(func() {
						signed := 0
						for _, s := range detail.Task.Signoffs {
							if cpField(s.SignedAt) != "" {
								signed++
							}
						}
						ui.Text(c, fmt.Sprintf("OA 会签（%d/%d）", signed, len(detail.Task.Signoffs))).FontWeight(600).FontSize(13).TextColor(p.Foreground).Grow(1)
						if caps.CanSetSigners && button("td-signers-tog", map[bool]string{true: "收起", false: "设置会签人"}[ts.showSigners], btnGhost, false) {
							if ts.showSigners {
								ts.showSigners = false
							} else {
								ts.openSigners(detail)
							}
						}
					})
					for _, s := range detail.Task.Signoffs {
						nm := taskMemberName(proj, detail, s.UserID)
						if s.UserName != nil && *s.UserName != "" {
							nm = *s.UserName
						}
						st := "待会签"
						if s.SignedAt != nil && *s.SignedAt != "" {
							st = "已会签 " + *s.SignedAt
						}
						if slices.Contains(detail.IneligibleSigners, s.UserID) {
							st += "（已失去会签资格）"
						}
						ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							name := ui.Text(c, nm).FontSize(13).TextColor(cp.ink).MinWidth(0).Grow(1).Wrap()
							for _, m := range detail.Mentionable {
								if m.UserID == s.UserID {
									cpInfo(c, cp, name, cpMemberInfo(m))
									break
								}
							}
							ui.Text(c, st).FontSize(12).TextColor(cp.muted).MaxWidth(180).Wrap()
						})
					}
					if ts.showSigners && caps.CanSetSigners {
						ts.signerPicker(c, cp, detail, actionsDisabled, func(ids []string) {
							a.collabExecTaskCmd("task.signers.set", "设置会签人", fmt.Sprintf("共 %d 名会签人", len(ids)), "", map[string]any{
								"projectId": proj.ProjectID,
								"nodeId":    node.ID,
								"userIds":   ids,
							}, func() { ts.showSigners = false })
						})
					}
				})
			}

			// Milestone confirmation
			if detail.Task.Milestone && (caps.CanConfirm || len(detail.MilestoneConfirmations) > 0) {
				ui.Column(c.Key("td-ms")).Padding(10).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
					ui.Text(c, "里程碑确认").FontWeight(600).FontSize(12).TextColor(p.Foreground)
					if caps.CanConfirm {
						refs.editor(c, cp, "td-ms-note", &ts.milestoneNote, "确认说明（可选）", 3)
						if caps.CanAttachCommentFiles {
							a.collabUploadQueueView(c, p, "milestone", proj.ProjectID, node.ID, nil, actionsDisabled, button)
						}
						if button("td-ms-ok", "确认达成里程碑", btnPrimary, actionsDisabled || ts.hasBusyUpload("milestone")) {
							note := strings.TrimSpace(ts.milestoneNote)
							atts := ts.uploadedIDs("milestone")
							payload := map[string]any{
								"projectId":       proj.ProjectID,
								"nodeId":          node.ID,
								"expectedVersion": detail.Task.Version,
							}
							if note != "" {
								payload["note"] = note
								if ms := collab.ExtractMentions(note, detail.Mentionable); len(ms) > 0 {
									payload["mentions"] = ms
								}
							}
							if len(atts) > 0 {
								payload["attachmentIds"] = atts
							}
							a.collabExecTaskCmd("task.milestone.confirm", "确认里程碑", "确认 "+node.Title, "milestone", payload, func() {
								ts.milestoneNote = ""
							})
						}
					}
					for _, mc := range detail.MilestoneConfirmations {
						who := "已离开的成员"
						if mc.ConfirmerName != nil && *mc.ConfirmerName != "" {
							who = *mc.ConfirmerName
						}
						ui.Text(c, who+" · "+mc.At).FontSize(12).TextColor(p.MutedForeground)
						if mc.Note != nil && *mc.Note != "" {
							refs.note(c, cp, *mc.Note, 13, cur)
						}
						for _, att := range mc.Attachments {
							aRow := att
							if button("td-mcatt-"+aRow.FileID, fmt.Sprintf("下载：%s（%d B）", aRow.Name, aRow.Size), btnGhost, false) {
								a.collabDownloadAttachment(proj.ProjectID, aRow)
							}
						}
					}
				})
			}

			// Current Submission Summary
			if detail.CurrentSubmissionID != nil {
				ui.Column(c.Key("td-cursub")).Padding(10).Gap(5).Radius(swCardRadius).Border(1, p.Border).Children(func() {
					ui.Text(c, agentMarked("当前提交", detail.CurrentSubmissionViaAgent)).FontWeight(600).FontSize(12).TextColor(p.Foreground)
					if detail.CurrentNote != nil && *detail.CurrentNote != "" {
						refs.note(c, cp, *detail.CurrentNote, 13, cur)
						a.collabGiteaReferencesSection(c, p, "td-curnote-refs", proj.ProjectID, node.ID, taskVerStr, *detail.CurrentNote, detail.GiteaReferences, button)
					}
					if detail.CurrentLink != nil && *detail.CurrentLink != "" {
						ui.Text(c, "交付链接："+*detail.CurrentLink).FontSize(12).TextColor(p.Primary).Wrap()
					}
					for idx, pr := range detail.CurrentPullRequests {
						a.collabSubmittedPullRow(c, p, fmt.Sprintf("td-curpr-%d", idx), proj.ProjectID, node.ID, taskVerStr, pr, button)
					}
					if detail.Gitea != nil && detail.Gitea.Pull != nil && detail.Gitea.Pull.State != nil {
						ci := ""
						if detail.Gitea.Pull.CI != nil {
							ci = " · CI " + *detail.Gitea.Pull.CI
						}
						ui.Text(c, "Gitea PR 状态："+*detail.Gitea.Pull.State+ci).FontSize(12).TextColor(p.MutedForeground)
					}
					for _, att := range detail.CurrentAttachments {
						aRow := att
						if button("td-csatt-"+aRow.FileID, fmt.Sprintf("下载交付附件：%s（%d B）", aRow.Name, aRow.Size), btnOutline, false) {
							a.collabDownloadAttachment(proj.ProjectID, aRow)
						}
					}
				})
			}

			// Deliverable Submission Form (all 4 kinds)
			if caps.CanSubmit {
				ui.Column(c.Key("td-submit")).Padding(10).Gap(6).Radius(swCardRadius).Border(1, p.Primary).Children(func() {
					ui.Text(c, "提交交付（"+collab.DeliverableText(detail.Task.Deliverable)+"）").FontWeight(600).FontSize(12).TextColor(p.Foreground)
					var boundName, boundURL string
					if detail.Gitea != nil {
						if detail.Gitea.Repository != nil {
							boundName = *detail.Gitea.Repository
						}
						if detail.Gitea.RepositoryURL != nil {
							boundURL = *detail.Gitea.RepositoryURL
						}
					}
					if boundURL == "" && detail.GiteaRepositoryURL != nil {
						boundURL = *detail.GiteaRepositoryURL
					}
					if detail.Task.Deliverable == "PullRequest" {
						artGInput(c.Key("td-sub-pr"), p, &ts.subManualPRURL, "PR 链接（如 https://.../pull/12）", 30).FillWidth()
					}
					if detail.Task.Deliverable == "Link" {
						artGInput(c.Key("td-sub-link"), p, &ts.subLink, "HTTPS 交付链接（必填）", 30).FillWidth()
					}
					refs.editor(c, cp, "td-sub-note", &ts.subNote, "交付说明（可 @成员，也可粘贴 PR 链接）", 4)
					if caps.CanAttachFiles {
						verCopy := detail.Task.Version
						a.collabUploadQueueView(c, p, "submission", proj.ProjectID, node.ID, &verCopy, actionsDisabled, button)
					}
					extractedPRs := collab.ExtractSubmissionPulls(ts.subManualPRURL+"\n"+ts.subNote, boundName, boundURL)
					if len(extractedPRs) > 0 {
						ui.Text(c, fmt.Sprintf("已识别 %d 个 PR 链接。", len(extractedPRs))).FontSize(12).TextColor(p.MutedForeground)
					}
					atts := ts.uploadedIDs("submission")
					// Explicit confirmation banner (version, attachments, PRs, visibility)
					ui.Text(c, fmt.Sprintf("提交范围确认：基于任务版本 v%d · 附件 %d 个 · PR %d 个 · 提交后对所有可见成员及审核人开放。",
						detail.Task.Version, len(atts), len(extractedPRs))).FontSize(12).TextColor(p.MutedForeground).Wrap()

					canSubmitNow := !actionsDisabled && !ts.hasBusyUpload("submission")
					switch detail.Task.Deliverable {
					case "PullRequest":
						canSubmitNow = canSubmitNow && len(extractedPRs) > 0
					case "Files":
						canSubmitNow = canSubmitNow && len(atts) > 0
					case "Link":
						canSubmitNow = canSubmitNow && strings.HasPrefix(strings.ToLower(strings.TrimSpace(ts.subLink)), "https://")
					case "Text":
						canSubmitNow = canSubmitNow && strings.TrimSpace(ts.subNote) != ""
					}
					if button("td-sub-send", "提交审核", btnPrimary, !canSubmitNow) {
						payload := map[string]any{
							"projectId":       proj.ProjectID,
							"nodeId":          node.ID,
							"expectedVersion": detail.Task.Version,
						}
						if note := strings.TrimSpace(ts.subNote); note != "" {
							payload["note"] = note
							if ms := collab.ExtractMentions(note, detail.Mentionable); len(ms) > 0 {
								payload["mentions"] = ms
							}
						}
						if lnk := strings.TrimSpace(ts.subLink); lnk != "" {
							payload["link"] = lnk
						}
						if len(atts) > 0 {
							payload["attachmentIds"] = atts
						}
						if len(extractedPRs) == 1 {
							payload["pullRequest"] = extractedPRs[0]
						} else if len(extractedPRs) > 1 {
							payload["pullRequests"] = extractedPRs
						}
						a.collabExecTaskCmd("task.submit", "提交交付",
							fmt.Sprintf("v%d · 附件 %d · PR %d", detail.Task.Version, len(atts), len(extractedPRs)),
							"submission", payload, func() {
								ts.subNote = ""
								ts.subLink = ""
								ts.subManualPRURL = ""
							})
					}
				})
			}

			// Review / Revalidation Form
			if caps.CanReview || caps.CanRevalidate {
				isReval := caps.CanRevalidate && !caps.CanReview
				ui.Column(c.Key("td-review")).Padding(10).Gap(6).Radius(swCardRadius).Border(1, ui.Hex("#d97706")).Children(func() {
					title := "审核交付"
					if isReval {
						title = "成果重验"
					}
					ui.Text(c, title).FontWeight(600).FontSize(12).TextColor(p.Foreground)
					if detail.ReviewDraft != nil {
						draftLbl := "退回草稿"
						if detail.ReviewDraft.Approve {
							draftLbl = "通过草稿"
						}
						if button("td-rev-draft", agentMarked("采纳审核草稿（"+draftLbl+"）", detail.ReviewDraft.ViaAgent), btnGhost, false) {
							ts.reviewApprove = detail.ReviewDraft.Approve
							ts.reviewReason = detail.ReviewDraft.Reason
						}
					}
					if len(detail.ReviewEvidence) > 0 {
						var parts []string
						for _, ev := range detail.ReviewEvidence {
							okStr := "未满足"
							if ev.Satisfied {
								okStr = "已满足"
							}
							parts = append(parts, fmt.Sprintf("%s(%s:%s)", taskNodeTitle(proj, ev.NodeID), collab.ThresholdText(ev.Threshold), okStr))
						}
						ui.Text(c, "依赖依据："+strings.Join(parts, "；")).FontSize(12).TextColor(p.MutedForeground).Wrap()
					}
					ui.Row(c).Gap(6).Children(func() {
						av, rv := btnOutline, btnGhost
						if !ts.reviewApprove {
							av, rv = btnGhost, btnOutline
						}
						if button("td-rev-app-opt", "通过", av, false) {
							ts.reviewApprove = true
						}
						if button("td-rev-rej-opt", "退回修改", rv, false) {
							ts.reviewApprove = false
						}
					})
					placeholder := "审核意见（通过可选，退回必填）"
					if isReval {
						placeholder = "重验说明（必填）"
					}
					refs.editor(c, cp, "td-rev-reason", &ts.reviewReason, placeholder, 3)
					if !isReval && caps.CanAttachCommentFiles {
						a.collabUploadQueueView(c, p, "review", proj.ProjectID, node.ID, nil, actionsDisabled, button)
					}
					revAtts := ts.uploadedIDs("review")
					ui.Text(c, fmt.Sprintf("可见性确认：审核意见及 %d 个审核附件将与该次审核结果同范围可见。", len(revAtts))).FontSize(12).TextColor(p.MutedForeground).Wrap()

					needReason := !ts.reviewApprove || isReval
					canSend := !actionsDisabled && !ts.hasBusyUpload("review") && detail.CurrentSubmissionID != nil && detail.ReviewEvidenceDigest != nil &&
						(!needReason || strings.TrimSpace(ts.reviewReason) != "")
					if ts.reviewApprove && !isReval && !caps.CanApprove {
						canSend = false
					}
					btnLbl := "确认通过"
					if !ts.reviewApprove {
						btnLbl = "确认退回"
					}
					if button("td-rev-send", btnLbl, btnPrimary, !canSend) {
						reason := strings.TrimSpace(ts.reviewReason)
						var cmdType string
						payload := map[string]any{
							"projectId":       proj.ProjectID,
							"nodeId":          node.ID,
							"expectedVersion": detail.Task.Version,
							"submissionId":    *detail.CurrentSubmissionID,
							"evidenceDigest":  *detail.ReviewEvidenceDigest,
						}
						if isReval {
							if ts.reviewApprove {
								cmdType = "task.revalidate.approve"
							} else {
								cmdType = "task.revalidate.reject"
							}
							payload["reason"] = reason
						} else if ts.reviewApprove {
							cmdType = "review.approve"
							if reason != "" {
								payload["note"] = reason
								if ms := collab.ExtractMentions(reason, detail.Mentionable); len(ms) > 0 {
									payload["mentions"] = ms
								}
							}
							if len(revAtts) > 0 {
								payload["attachmentIds"] = revAtts
							}
						} else {
							cmdType = "review.reject"
							payload["reason"] = reason
							if ms := collab.ExtractMentions(reason, detail.Mentionable); len(ms) > 0 {
								payload["mentions"] = ms
							}
							if len(revAtts) > 0 {
								payload["attachmentIds"] = revAtts
							}
						}
						a.collabExecTaskCmd(cmdType, btnLbl, btnLbl+" "+node.Title, "review", payload, func() {
							ts.reviewReason = ""
						})
					}
				})
			} else if node.State == "InReview" && detail.CurrentSubmissionID != nil {
				// Clear explanation when user cannot review (self-review or review turn).
				if len(detail.ReviewTurnIDs) > 0 {
					var names []string
					for _, uid := range detail.ReviewTurnIDs {
						names = append(names, taskMemberName(proj, detail, uid))
					}
					ui.Text(c, "当前等待顺位审核人："+strings.Join(names, "、")).FontSize(12).TextColor(p.MutedForeground).Wrap()
				}
			}

			// Reopen Task
			if detail.Reopen != nil {
				ui.Column(c.Key("td-reopen")).Padding(10).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
					ui.Text(c, fmt.Sprintf("重开任务（将影响 %d 个下游节点）", len(detail.Reopen.AffectedNodeIDs))).FontWeight(600).FontSize(12).TextColor(p.Foreground)
					artGInput(c.Key("td-reopen-reason"), p, &ts.reopenReason, "重开原因（必填）", 30).FillWidth()
					if button("td-reopen-send", "确认重开", btnOutline, actionsDisabled || strings.TrimSpace(ts.reopenReason) == "") {
						r := strings.TrimSpace(ts.reopenReason)
						a.collabExecTaskCmd("task.reopen", "重开任务", r, "", map[string]any{
							"projectId":             proj.ProjectID,
							"nodeId":                node.ID,
							"expectedVersion":       detail.Task.Version,
							"expectedGraphRevision": detail.Reopen.GraphRevision,
							"reason":                r,
						}, func() { ts.reopenReason = "" })
					}
				})
			}

			// Public Comments
			cpDivider(c, cp)
			ui.Column(c.Key("td-comments")).FillWidth().Padding(8, 0).Gap(8).Children(func() {
				ui.Text(c, fmt.Sprintf("评论（%d）", len(detail.Comments))).FontWeight(600).FontSize(12).TextColor(p.Foreground)
				for _, cm := range detail.Comments {
					who := "已离开的成员"
					if cm.AuthorName != nil && *cm.AuthorName != "" {
						who = *cm.AuthorName
					}
					who = agentMarked(who, cm.ViaAgent)
					ui.Column(c.Key("td-cm-" + cm.ID)).Padding(8).Gap(3).Radius(swCardRadius).Background(p.Muted).Children(func() {
						ui.Text(c, who+" · "+cm.At).FontSize(11).TextColor(p.MutedForeground)
						refs.note(c, cp, cm.Body, 13, cur)
						a.collabGiteaReferencesSection(c, p, "td-cm-refs-"+cm.ID, proj.ProjectID, node.ID, taskVerStr, cm.Body, detail.GiteaReferences, button)
						for _, att := range cm.Attachments {
							aRow := att
							if button("td-cmatt-"+aRow.FileID, fmt.Sprintf("下载：%s（%d B）", aRow.Name, aRow.Size), btnGhost, false) {
								a.collabDownloadAttachment(proj.ProjectID, aRow)
							}
						}
					})
				}
				if caps.CanComment {
					refs.editor(c, cp, "td-cm-in", &ts.commentBody, "写评论（支持 @成员名 提醒）", 3)
					if caps.CanAttachCommentFiles {
						a.collabUploadQueueView(c, p, "comment", proj.ProjectID, node.ID, nil, actionsDisabled, button)
					}
					if button("td-cm-send", "发表评论", btnPrimary, actionsDisabled || ts.hasBusyUpload("comment") || strings.TrimSpace(ts.commentBody) == "") {
						body := strings.TrimSpace(ts.commentBody)
						atts := ts.uploadedIDs("comment")
						payload := map[string]any{
							"projectId": proj.ProjectID,
							"nodeId":    node.ID,
							"body":      body,
						}
						if ms := collab.ExtractMentions(body, detail.Mentionable); len(ms) > 0 {
							payload["mentions"] = ms
						}
						if len(atts) > 0 {
							payload["attachmentIds"] = atts
						}
						a.collabExecTaskCmd("task.comment.add", "发表评论", body, "comment", payload, func() {
							ts.commentBody = ""
						})
					}
				}
			})

			// Submission & Validation History (Paginated)
			cpDivider(c, cp)
			ui.Column(c.Key("td-history")).FillWidth().Padding(8, 0).Gap(8).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Children(func() {
					ui.Text(c, fmt.Sprintf("提交历史（%d）", len(detail.History))).FontWeight(600).FontSize(12).TextColor(p.Foreground).Grow(1)
					if button("td-hist-tog", map[bool]string{true: "收起", false: "展开"}[ts.showHistory], btnGhost, false) {
						ts.showHistory = !ts.showHistory
					}
				})
				if ts.showHistory {
					if len(detail.History) == 0 {
						ui.Text(c, "暂无提交记录。").FontSize(12).TextColor(p.MutedForeground)
					}
					for _, h := range detail.History {
						ui.Column(c.Key("td-h-"+h.ID)).Padding(8).Gap(3).Radius(swCardRadius).Border(1, p.Border).Children(func() {
							hdr := agentMarked(fmt.Sprintf("轮次 #%d · 版本 v%d", h.ExecutionCycle, h.SubmittedVersion), h.ViaAgent)
							if h.Review != nil {
								hdr += " · 审核：" + h.Review.Verdict
							}
							ui.Text(c, hdr).FontWeight(600).FontSize(12).TextColor(p.Foreground)
							if h.Note != nil && *h.Note != "" {
								refs.note(c, cp, *h.Note, 13, cur)
							}
							for idx, pr := range h.PullRequests {
								a.collabSubmittedPullRow(c, p, fmt.Sprintf("td-hpr-%s-%d", h.ID, idx), proj.ProjectID, node.ID, taskVerStr, pr, button)
							}
							for _, att := range h.Attachments {
								aRow := att
								if button("td-hatt-"+aRow.FileID, fmt.Sprintf("下载提交附件：%s（%d B）", aRow.Name, aRow.Size), btnGhost, false) {
									a.collabDownloadAttachment(proj.ProjectID, aRow)
								}
							}
							if h.Review != nil {
								if h.Review.Reason != nil && *h.Review.Reason != "" {
									refs.note(c, cp, "审核意见："+*h.Review.Reason, 13, cur)
								}
								for _, att := range h.Review.Attachments {
									aRow := att
									if button("td-ratt-"+aRow.FileID, fmt.Sprintf("下载审核附件：%s（%d B）", aRow.Name, aRow.Size), btnGhost, false) {
										a.collabDownloadAttachment(proj.ProjectID, aRow)
									}
								}
							}
							if h.ReopenReason != nil && *h.ReopenReason != "" {
								ui.Text(c, "重开原因："+*h.ReopenReason).FontSize(12).TextColor(p.Destructive).Wrap()
							}
						})
					}
					if detail.NextBefore != nil {
						nb := *detail.NextBefore
						if button("td-hist-more", "加载更早记录", btnOutline, ts.loading) {
							ts.before = &nb
							ts.hasRequested = false
						}
					}
				}
			})

			// Work Logs
			cpDivider(c, cp)
			ui.Column(c.Key("td-work")).FillWidth().Padding(8, 0).Gap(8).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Children(func() {
					ui.Text(c, fmt.Sprintf("工时记录（%d）", len(detail.WorkLogs))).FontWeight(600).FontSize(12).TextColor(p.Foreground).Grow(1)
					if button("td-work-tog", map[bool]string{true: "收起", false: "展开"}[ts.showWork], btnGhost, false) {
						ts.showWork = !ts.showWork
					}
				})
				if ts.showWork {
					for _, wl := range detail.WorkLogs {
						w := wl
						who := "已离开的成员"
						if w.UserName != nil && *w.UserName != "" {
							who = *w.UserName
						}
						ui.Row(c.Key("td-wl-" + w.ID)).Gap(6).AlignItems(ui.Center).Children(func() {
							note := ""
							if w.Note != nil && *w.Note != "" {
								note = " · " + *w.Note
							}
							ui.Text(c, fmt.Sprintf("%s · %s · %d 分钟%s", w.WorkedOn, agentMarked(who, w.ViaAgent), w.Minutes, note)).FontSize(12).TextColor(p.Foreground).Grow(1).Wrap()
							if w.Mine && button("td-wld-"+w.ID, "删", btnGhost, actionsDisabled) {
								a.collabExecTaskCmd("task.work.remove", "删除工时", "", "", map[string]any{
									"projectId": proj.ProjectID,
									"nodeId":    node.ID,
									"entryId":   w.ID,
								}, nil)
							}
						})
					}
					if caps.CanLogWork {
						ui.Row(c).Gap(6).Children(func() {
							artGInput(c.Key("td-wl-min"), p, &ts.workMinutes, "分钟", 28).Width(70)
							artGInput(c.Key("td-wl-date"), p, &ts.workDate, "YYYY-MM-DD", 28).Width(110)
							artGInput(c.Key("td-wl-note"), p, &ts.workNote, "备注", 28).Grow(1)
						})
						if button("td-wl-add", "登记工时", btnOutline, actionsDisabled) {
							mins, err := strconv.Atoi(strings.TrimSpace(ts.workMinutes))
							if err != nil || mins <= 0 {
								ts.actionErr = "请输入大于 0 的整数分钟数。"
							} else {
								payload := map[string]any{
									"projectId": proj.ProjectID,
									"nodeId":    node.ID,
									"minutes":   mins,
									"workedOn":  strings.TrimSpace(ts.workDate),
								}
								if note := strings.TrimSpace(ts.workNote); note != "" {
									payload["note"] = note
								}
								a.collabExecTaskCmd("task.work.log", "登记工时", "", "", payload, func() {
									ts.workMinutes = ""
									ts.workNote = ""
								})
							}
						}
					}
				}
			})

			// Activity Journal
			ui.Column(c.Key("td-act")).Padding(10).Gap(4).Radius(swCardRadius).Border(1, p.Border).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Children(func() {
					ui.Text(c, fmt.Sprintf("节点动态（%d）", len(detail.Activity))).FontWeight(600).FontSize(12).TextColor(p.Foreground).Grow(1)
					if button("td-act-tog", map[bool]string{true: "收起", false: "展开"}[ts.showActivity], btnGhost, false) {
						ts.showActivity = !ts.showActivity
					}
				})
				if ts.showActivity {
					for _, ac := range detail.Activity {
						who := "成员"
						if ac.ActorName != nil && *ac.ActorName != "" {
							who = *ac.ActorName
						}
						ui.Text(c, fmt.Sprintf("#%d %s · %s · %s", ac.Seq, collab.TaskActivityText(ac.Type), agentMarked(who, ac.ViaAgent), ac.At)).FontSize(11).TextColor(p.MutedForeground).Wrap()
					}
				}
			})

			// Danger Zone: Archive / Restore / Delete
			if caps.CanSetArchive || caps.CanDelete {
				ui.Column(c.Key("td-danger")).Padding(10).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Children(func() {
						ui.Text(c, "归档与删除").FontWeight(600).FontSize(12).TextColor(p.Foreground).Grow(1)
						if button("td-dng-tog", map[bool]string{true: "收起", false: "展开"}[ts.showDanger], btnGhost, false) {
							ts.showDanger = !ts.showDanger
						}
					})
					if ts.showDanger {
						if caps.CanSetArchive {
							arch := detail.Task.ArchivedAt == nil
							lbl := "归档任务"
							if !arch {
								lbl = "恢复任务"
							}
							if button("td-arch", lbl, btnOutline, ts.busy || proj.ArchivedAt != nil || (ts.pending != nil && ts.pending.unknown)) {
								a.collabExecTaskCmd("task.archive.set", lbl, node.Title, "", map[string]any{
									"projectId":       proj.ProjectID,
									"nodeId":          node.ID,
									"expectedVersion": detail.Task.Version,
									"archived":        arch,
								}, nil)
							}
						}
						if caps.CanDelete {
							artGInput(c.Key("td-del-name"), p, &ts.deleteConfirmName, "输入完整任务标题以确认删除", 28).FillWidth()
							if button("td-del-ok", "永久删除任务", btnOutline, ts.busy || proj.ArchivedAt != nil || ts.deleteConfirmName != detail.Task.Title) {
								a.collabExecTaskCmd("task.delete", "删除任务", node.Title, "", map[string]any{
									"projectId":       proj.ProjectID,
									"nodeId":          node.ID,
									"expectedVersion": detail.Task.Version,
									"confirmName":     ts.deleteConfirmName,
								}, func() { cur.TaskID = "" })
							}
						}
					}
				})
			}
		}
		inner := func() { ui.Column(c.Key("td-body")).FillWidth().Padding(16, 18, 22, 18).Gap(12).Children(body) }
		if height > 0 {
			ui.Scroll(c.Key("task-scroll-" + node.ID)).TrackScroll(&ws.drawerScroll).FillWidth().Grow(1).MinHeight(0).Children(inner)
		} else {
			inner()
		}
	})
}

func (a *App) collabUploadQueueView(c *ui.Context, p *theme.Palette, scope, projectID, nodeID string, expectedVersion *collab.Int64, disabled bool, button func(string, string, btnVariant, bool) bool) {
	ts := &a.collab.native.ws.task
	ui.Column(c.Key("td-up-" + scope)).Gap(4).Children(func() {
		if button("td-up-pick-"+scope, "添加附件", btnOutline, disabled) {
			a.collabPickAndUploadAttachment(scope, projectID, nodeID, expectedVersion)
		}
		for _, u := range ts.uploads[scope] {
			up := u
			status := "已上传"
			if up.busy {
				status = "上传中…"
			} else if up.errText != "" {
				status = "失败：" + up.errText
			} else if up.attachment != nil {
				status = fmt.Sprintf("已上传（%d B）", up.attachment.Size)
			}
			ui.Row(c.Key("td-upi-" + up.id)).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, up.fileName+" · "+status).FontSize(11).TextColor(p.MutedForeground).Grow(1).Wrap()
				if up.errText != "" {
					if up.expired {
						if button("td-up-new-"+up.id, "重新上传", btnGhost, up.busy) {
							a.collabStartUpload(scope, projectID, nodeID, up, true)
						}
					} else if button("td-up-ret-"+up.id, "重试", btnGhost, up.busy) {
						a.collabStartUpload(scope, projectID, nodeID, up, false)
					}
				}
				if button("td-up-rm-"+up.id, "移除", btnGhost, up.busy) {
					a.collabRemoveUpload(scope, up.id)
				}
			})
		}
	})
}

func (a *App) collabSubmittedPullRow(c *ui.Context, p *theme.Palette, key, projectID, taskID, taskVer string, pr collab.SubmittedPullRequestView, button func(string, string, btnVariant, bool) bool) {
	status := "人工标签"
	if pr.Verified {
		status = "已绑定验证"
	}
	ui.Column(c.Key(key)).Padding(6, 8).Gap(3).Radius(swCardRadius).Background(p.Muted).Children(func() {
		label := fmt.Sprintf("PR #%d · %s/%s · %s", pr.PrNumber, pr.Provider, pr.Repo, status)
		anchor := ui.Text(c, label).FontSize(12).TextColor(p.Foreground).Wrap()
		info := label + "\n" + pr.Url
		if d := a.collab.native.ws.task.detail; d != nil {
			for _, ref := range d.GiteaReferences {
				if pr.Url != "" && ref.URL == pr.Url {
					info += "\n" + cpRefSummary(ref)
					break
				}
			}
		}
		cpInfo(c, a.collabTheme(p), anchor, info)
		if !webBuild && pr.Verified && strings.EqualFold(pr.Provider, "gitea") && a.collab.gitea != "" && strings.HasPrefix(pr.Url, a.collab.gitea) {
			u := pr.Url
			if button(key+"-gt", fmt.Sprintf("在 Alma 查看 PR #%d", pr.PrNumber), btnOutline, false) {
				a.collabOpenNativeCode(projectID, taskID, taskVer, u)
			}
			return
		}
		if !webBuild && strings.EqualFold(pr.Provider, "github") {
			if host, repo, num, ok := collab.ParseGitHubPullURL(pr.Url); ok && githubAllowed(host, a.collab.gitea) {
				if button(key+"-gh", fmt.Sprintf("在 GitHub 只读查看 PR #%s", num), btnOutline, false) {
					a.collabOpenNativeGitHub(projectID, taskID, taskVer, host, repo, num)
				}
			}
		}
	})
}

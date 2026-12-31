package app

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/delivery"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func pilotModeLabel(m delivery.PilotMode) string {
	switch delivery.NormalizePilotMode(string(m)) {
	case delivery.PilotAssisted:
		return i18n.T("delivery.mode.assisted", "Assisted")
	case delivery.PilotAutonomous:
		return i18n.T("delivery.mode.autonomous", "Autonomous")
	default:
		return i18n.T("delivery.mode.observe", "Observe")
	}
}

func leavePolicyLabel(lp delivery.LeavePolicy) string {
	switch delivery.NormalizeLeavePolicy(string(lp)) {
	case delivery.LeaveContinueClaimedOnly:
		return i18n.T("delivery.leave.continueClaimed", "Continue claimed only")
	case delivery.LeaveAcceptNewTasks:
		return i18n.T("delivery.leave.acceptNew", "Accept new tasks in background")
	default:
		return i18n.T("delivery.leave.pauseOnLeave", "Pause on leave")
	}
}

func formatCurrencyMap(byCcy map[string]int64, hasUnknown bool) string {
	var parts []string
	var ccys []string
	for ccy := range byCcy {
		ccys = append(ccys, ccy)
	}
	sort.Strings(ccys)
	for _, ccy := range ccys {
		val := strconv.FormatFloat(float64(byCcy[ccy])/1e6, 'f', -1, 64)
		parts = append(parts, ccy+" "+val)
	}
	if hasUnknown {
		parts = append(parts, i18n.T("delivery.recap.costUnknown", "Unsettled cost"))
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, " · ")
}

// homeAwayRecap renders the P12-11a Away Recap card on the personal home page.
// Silent when there are no changes. Lists pending approvals and paused reasons FIRST,
// then per-project deduplicated rollups. Clicking jumps directly without approving or resuming.
func (a *App) homeAwayRecap(c *ui.Context, p *theme.Palette) {
	if webBuild {
		return
	}
	recap := a.deliveryAwayRecap()
	if !recap.HasChanges {
		return
	}
	ui.Column(c.Key("home-away-recap")).WidthPercent(100).MaxWidth(540).Margin(18, 0, 0, 0).
		Padding(14).Radius(radiusXl).Border(1, p.Border).Background(p.Card).Gap(10).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, i18n.T("delivery.recap.title", "While you were away")).
				FontSize(textSm).FontWeight(600).TextColor(p.Foreground).Grow(1)
			if recap.AwaySince != "" {
				ui.Text(c, recap.AwaySince).FontSize(11).TextColor(p.MutedForeground)
			}
			if mgBtn(c.Key("recap-mark-read"), p, btnOpt{Label: i18n.T("delivery.recap.markRead", "Mark reviewed"), V: btnGhost, Sm: true}).Clicked() {
				a.deliverySendCommand("global", 0, "away_mark_read", map[string]string{"user": recap.User, "panel": a.collab.panel})
			}
		})

		if recap.Offline || len(recap.DataGaps) > 0 {
			gapMsg := i18n.T("delivery.recap.dataGap", "Some data may be incomplete (offline or unsettled cost)")
			if len(recap.DataGaps) > 0 {
				gapMsg += ": " + strings.Join(recap.DataGaps, ", ")
			}
			ui.Text(c, gapMsg).FontSize(11).TextColor(p.MutedForeground).Wrap().FillWidth()
		}

		// 1. Pending outbound approvals FIRST (click opens approval; NEVER approves on open).
		for _, pa := range recap.PendingApprovals {
			item := pa
			ui.Row(c.Key("recap-appr-"+item.ApprovalID)).FillWidth().AlignItems(ui.Center).Gap(8).
				Padding(8, 10).Radius(radiusMd).Background(p.Muted).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, fmt.Sprintf("%s · %s", i18n.T("delivery.recap.pendingApproval", "Approval needed"), item.ProjectName)).
						FontSize(12).FontWeight(600).TextColor(p.Foreground).MaxLines(1).Ellipsis("…")
					ui.Text(c, fmt.Sprintf("%s (%s)", item.Target, strings.Join(item.Actions, ", "))).
						FontSize(11).TextColor(p.MutedForeground).MaxLines(1).Ellipsis("…")
				})
				if mgBtn(c.Key("recap-appr-open-"+item.ApprovalID), p, btnOpt{Label: i18n.T("delivery.recap.review", "Review"), V: btnOutline, Sm: true}).Clicked() {
					// Open collaboration project view for manual review; do NOT approve automatically.
					a.collab.shown = true
					a.collabOpenProjectTask(item.ProjectID, item.TaskID)
				}
			})
		}

		// 2. Paused items next (click opens control entry; NEVER auto-resumes).
		for _, pi := range recap.PausedItems {
			item := pi
			key := "recap-pause-" + item.ScopeID + "-" + item.TaskID
			ui.Row(c.Key(key)).FillWidth().AlignItems(ui.Center).Gap(8).
				Padding(8, 10).Radius(radiusMd).Background(p.Muted).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, fmt.Sprintf("%s · %s", i18n.T("delivery.recap.paused", "Paused"), item.ProjectName)).
						FontSize(12).FontWeight(600).TextColor(p.Foreground).MaxLines(1).Ellipsis("…")
					ui.Text(c, item.Reason).FontSize(11).TextColor(p.MutedForeground).MaxLines(1).Ellipsis("…")
				})
				if mgBtn(c.Key(key+"-open"), p, btnOpt{Label: i18n.T("delivery.recap.inspect", "Open"), V: btnOutline, Sm: true}).Clicked() {
					a.collab.shown = true
					a.collabOpenProjectTask(item.ProjectID, item.TaskID)
				}
			})
		}

		// 3. Per-project deduplicated rollups.
		for _, pr := range recap.Projects {
			proj := pr
			ui.Row(c.Key("recap-proj-"+proj.ProjectID)).FillWidth().AlignItems(ui.Center).Gap(8).
				Padding(6, 8).Radius(radiusMd).Border(1, p.Border).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					title := proj.ProjectName
					if len(proj.Avatars) > 0 {
						title += " · " + strings.Join(proj.Avatars, ", ")
					}
					ui.Text(c, title).FontSize(12).FontWeight(500).TextColor(p.Foreground).MaxLines(1).Ellipsis("…")
					summary := fmt.Sprintf("%s %d · PR %d · %s",
						i18n.T("delivery.recap.approved", "Approved"),
						proj.ApprovedTaskCount,
						proj.CreatedPRCount,
						formatCurrencyMap(proj.CostByCurrency, proj.HasUnknownCost))
					ui.Text(c, summary).FontSize(11).TextColor(p.MutedForeground).MaxLines(1).Ellipsis("…")
				})
				if mgBtn(c.Key("recap-proj-open-"+proj.ProjectID), p, btnOpt{Label: i18n.T("delivery.recap.inspect", "Open"), V: btnGhost, Sm: true}).Clicked() {
					a.collab.shown = true
					a.collabOpenProjectTask(proj.ProjectID, "")
				}
			})
		}
	})
}

func (a *App) collabOpenProjectTask(projectID, taskID string) {
	// P0-5: Re-verify active logged-in session AND current allowed project membership before jumping!
	if projectID == "" || !a.collab.native.connected || a.collab.native.session == nil || a.collab.native.session.Client == nil {
		return
	}
	allowed := false
	for _, pr := range a.collab.native.projects {
		if pr.ArchivedAt == nil && pr.ProjectID == projectID {
			allowed = true
			break
		}
	}
	if !allowed {
		return
	}
	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projectID, Tab: "tasks", TaskID: taskID})
}

// sidebarDeliveryStatus renders the unified BG03 background delivery status strip
// inside the personal chat sidebar whenever any delivery scope is configured.
func (a *App) sidebarDeliveryStatus(c *ui.Context, p *theme.Palette) {
	if webBuild || !a.deliveryHasScopes() {
		return
	}
	st := a.deliveryStatus()
	if len(st.Scopes) == 0 {
		return
	}
	activeCount, pendingAppr, pausedCount := 0, 0, 0
	for _, sc := range st.Scopes {
		if sc.AuthState == "active" && !sc.ExplicitlyPaused {
			activeCount++
		}
		if sc.PendingApproval != nil && sc.PendingApproval.Status == "pending" {
			pendingAppr++
		}
		if sc.ExplicitlyPaused {
			pausedCount++
		}
	}
	label := fmt.Sprintf("%s: %d", i18n.T("delivery.sidebar.label", "Background delivery"), activeCount)
	if pendingAppr > 0 {
		label += fmt.Sprintf(" · %s %d", i18n.T("delivery.sidebar.approvals", "Pending"), pendingAppr)
	}
	if pausedCount > 0 {
		label += fmt.Sprintf(" · %s %d", i18n.T("delivery.sidebar.paused", "Paused"), pausedCount)
	}
	if st.ExplicitStopAll {
		label = i18n.T("delivery.sidebar.stopped", "Background delivery stopped")
	}
	ui.Row(c.Key("sb-delivery-strip")).FillWidth().AlignItems(ui.Center).Gap(4).Padding(3, 6).Children(func() {
		if sButton(c.Key("sb-delivery-open"), p, btnGhost, label, false).Clicked() {
			a.collab.shown = true
		}
		ui.Spacer(c)
		if !st.ExplicitStopAll && activeCount > 0 {
			if mgBtn(c.Key("sb-delivery-pause-all"), p, btnOpt{Label: i18n.T("delivery.actions.pauseAll", "Pause all"), V: btnOutline, Sm: true}).Clicked() {
				a.deliveryPauseAll("sidebar_pause_all")
			}
		}
	})
}

// avatarDeliveryControlsView renders the P12 three-tier pilot mode selector, BG01 leave policy,
// lock-screen policy, Assisted outbound approval confirmation card, and unified BG03 status
// inside Project Avatar Settings (collab_avatar_view.go).
func (a *App) avatarDeliveryControlsView(c *ui.Context, p *theme.Palette, cp cpTheme, f *linkFlow) {
	if webBuild || f == nil || f.avatar == nil {
		return
	}
	d := f.avatar
	g := &d.grant
	dc := a.ensureDeliveryController()
	scopeID := delivery.ScopeIDOf(a.collab.panel, f.target.User, f.target.Project)
	curMode := delivery.NormalizePilotMode(g.PilotMode)
	curLeave := delivery.NormalizeLeavePolicy(g.LeavePolicy)

	cpCard(c, cp, "avatar-bg-policy", 18, func() {
		avatarHeading(c, cp, i18n.T("delivery.settings.title", "Background run mode & leave policy"))
		ui.Text(c, i18n.T("delivery.settings.desc", "Effective execution takes the intersection of trial mode, leave policy, local grant, and panel policy. Mode never upgrades automatically.")).
			FontSize(13).TextColor(cp.muted).Wrap().FillWidth()

		// Three-tier trial mode selector (P12-09a).
		ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(8).Children(func() {
			ui.Text(c, i18n.T("delivery.settings.trialMode", "Trial mode")).FontSize(14).TextColor(cp.ink).Grow(1)
			cpSegTabs(c, cp, "pilot-mode", []cpSegItem{
				{id: string(delivery.PilotObserve), label: pilotModeLabel(delivery.PilotObserve)},
				{id: string(delivery.PilotAssisted), label: pilotModeLabel(delivery.PilotAssisted)},
				{id: string(delivery.PilotAutonomous), label: pilotModeLabel(delivery.PilotAutonomous)},
			}, string(curMode), func(next string) {
				target := delivery.NormalizePilotMode(next)
				if delivery.PilotModeRank(target) > delivery.PilotModeRank(curMode) {
					// Upgrade requires explicit human confirmation!
					if dc != nil {
						dc.modeUpgrade[scopeID] = target
					}
					return
				}
				// Downgrade applies immediately and invalidates stale outbound approvals.
				g.PilotMode = string(target)
				if dc != nil {
					delete(dc.modeUpgrade, scopeID)
				}
				a.deliverySyncGrantWithConfirm(avatarGrantPath(avatarStoreDir(), f.key, f.target.Project), *g, true)
			})
		})

		// Explicit human confirmation box for PilotMode upgrade (P12-09a).
		if dc != nil {
			if pendingTarget, ok := dc.modeUpgrade[scopeID]; ok && pendingTarget != curMode {
				cpSubtleCard(c, cp, "pilot-upgrade-confirm", 12, func() {
					ui.Text(c, fmt.Sprintf("确认将试运行模式从「%s」升级为「%s」？升级仅对当前项目生效，不会自动放宽其他项目或跳过人工审核。",
						pilotModeLabel(curMode), pilotModeLabel(pendingTarget))).FontSize(13).TextColor(cp.ink).Wrap().FillWidth()
					ui.Row(c).Gap(8).Children(func() {
						if sButton(c.Key("pilot-upgrade-ok"), p, btnPrimary, "确认升级模式", false).Clicked() {
							g.PilotMode = string(pendingTarget)
							delete(dc.modeUpgrade, scopeID)
							a.deliverySyncGrantWithConfirm(avatarGrantPath(avatarStoreDir(), f.key, f.target.Project), *g, true)
						}
						if sButton(c.Key("pilot-upgrade-cancel"), p, btnOutline, "取消", false).Clicked() {
							delete(dc.modeUpgrade, scopeID)
						}
					})
				})
			}
		}

		// BG01 Leave policy selector.
		ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(8).Children(func() {
			ui.Text(c, i18n.T("delivery.settings.leavePolicy", "When leaving project")).FontSize(14).TextColor(cp.ink).Grow(1)
			cpSegTabs(c, cp, "leave-policy", []cpSegItem{
				{id: string(delivery.LeavePauseOnLeave), label: leavePolicyLabel(delivery.LeavePauseOnLeave)},
				{id: string(delivery.LeaveContinueClaimedOnly), label: leavePolicyLabel(delivery.LeaveContinueClaimedOnly)},
				{id: string(delivery.LeaveAcceptNewTasks), label: leavePolicyLabel(delivery.LeaveAcceptNewTasks)},
			}, string(curLeave), func(next string) {
				g.LeavePolicy = string(delivery.NormalizeLeavePolicy(next))
				a.deliverySyncGrant(avatarGrantPath(avatarStoreDir(), f.key, f.target.Project), *g)
			})
		})

		// Lock-screen separate authorization toggle (BG01: default off).
		if sCheckbox(c.Key("lock-screen-allow"), p, i18n.T("delivery.settings.allowLockScreen", "Allow model calls and writes while screen is locked (off by default)"), g.AllowOnLockScreen, false) {
			g.AllowOnLockScreen = !g.AllowOnLockScreen
			a.deliverySyncGrant(avatarGrantPath(avatarStoreDir(), f.key, f.target.Project), *g)
		}

		// Center group dependency flag (CEN07/GRP01-02: stops automatically when center is offline).
		if sCheckbox(c.Key("depends-on-group"), p, i18n.T("delivery.settings.dependsOnGroup", "Depends on center group (pause when center is offline)"), g.DependsOnGroup, false) {
			g.DependsOnGroup = !g.DependsOnGroup
			a.deliverySyncGrant(avatarGrantPath(avatarStoreDir(), f.key, f.target.Project), *g)
		}

		// Production renewable project session binding for server-go SSE Broker (#5 B02-B09).
		// Prefer acquiring a project-scoped token directly from the logged-in authorized native
		// CollabPanel session (never browser cookies or MCP tokens); mark blocked if panel lacks issuance.
		if dc != nil {
			cpDivider(c, cp)
			ui.Text(c, i18n.T("delivery.settings.sessionTitle", "Project event session (renewable; never uses MCP or control tokens)")).
				FontSize(12).FontWeight(500).TextColor(cp.ink)
			if blocked, bmsg := a.deliverySessionGrantStatus(); blocked {
				ui.Text(c, fmt.Sprintf("%s (%s)",
					i18n.T("delivery.settings.sessionGrantBlocked", "Project session grant blocked: panel does not support /api/projects/{id}/delivery-session (browser cookies forbidden)."),
					bmsg)).FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
			}
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Wrap().Children(func() {
				if mgBtn(c.Key("delivery-acquire-session"), p, btnOpt{Label: i18n.T("delivery.settings.acquireSession", "Acquire from logged-in session"), V: btnPrimary, Sm: true}).Clicked() {
					ctx, cancel := a.deliveryCtx()
					key := a.deliveryScopeKeyFor(g.Panel, g.User, g.Project, g.DeviceID)
					if tok, ttl, err := a.deliveryAcquireProjectSessionToken(ctx, key.InstanceID, key.UserID, key.ProjectID, key.DeviceID, key.MemberEpoch); err != nil {
						a.deliverySetLastError(err.Error())
					} else {
						_ = a.deliveryBindAndSubscribeProject(ctx, *g, tok, ttl)
						_ = a.deliveryRefreshSync(ctx)
					}
					cancel()
				}
			})
		}

		// Production Link / Note candidate input for non-code deliverables (#8 B20).
		cpDivider(c, cp)
		ui.Text(c, i18n.T("delivery.settings.nonCodeCandidates", "Non-code deliverable candidate (Link / Text note)")).
			FontSize(12).FontWeight(500).TextColor(cp.ink)
		artGInput(c.Key("delivery-candidate-link"), p, &g.CandidateLink, i18n.T("delivery.settings.candidateLinkPlaceholder", "HTTPS deliverable link (for Link tasks)"), 30).FillWidth()
		artGInput(c.Key("delivery-candidate-note"), p, &g.CandidateNote, i18n.T("delivery.settings.candidateNotePlaceholder", "Deliverable summary note (for Text / Link / Files tasks)"), 30).FillWidth()
		if mgBtn(c.Key("delivery-save-candidates"), p, btnOpt{Label: i18n.T("delivery.settings.saveCandidates", "Save candidate"), V: btnOutline, Sm: true}).Clicked() {
			a.deliverySyncGrant(avatarGrantPath(avatarStoreDir(), f.key, f.target.Project), *g)
		}

		if errMsg := a.deliveryLastError(); errMsg != "" {
			ui.Text(c, errMsg).FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
		}
		// Unified BG03 scope status, Observe previews, and Assisted outbound approval confirmation.
		st := a.deliveryStatus()
		for _, sc := range st.Scopes {
			if sc.ScopeID != scopeID {
				continue
			}
			cpDivider(c, cp)
			ui.Text(c, fmt.Sprintf("后台状态：%s · 授权 v%d · 最近核对 %s",
				sc.AuthState, sc.GrantVersion, firstNonEmptyUI(sc.LastVerifiedAt, "尚未核对"))).
				FontSize(13).TextColor(cp.muted).Wrap().FillWidth()
			if sub, ok := a.deliveryScopeEventStatus(scopeID); ok {
				ui.Text(c, fmt.Sprintf("%s: %s · cursor %s",
					i18n.T("delivery.settings.sseBroker", "Server SSE subscription"),
					sub.State, firstNonEmptyUI(sub.Cursor, "—"))).
					FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
			}
			curPrio := a.deliveryScopePriority(f.target.Project)
			prioBucket := "50"
			if curPrio <= 30 {
				prioBucket = "20"
			} else if curPrio >= 70 {
				prioBucket = "80"
			}
			ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(8).Children(func() {
				ui.Text(c, fmt.Sprintf("%s (%d)", i18n.T("delivery.settings.priority", "Scheduling priority"), curPrio)).
					FontSize(13).TextColor(cp.ink).Grow(1)
				cpSegTabs(c, cp, "bg-priority-"+f.target.Project, []cpSegItem{
					{id: "20", label: i18n.T("delivery.settings.priorityLow", "Low")},
					{id: "50", label: i18n.T("delivery.settings.priorityNormal", "Normal")},
					{id: "80", label: i18n.T("delivery.settings.priorityHigh", "High")},
				}, prioBucket, func(next string) {
					val, _ := strconv.Atoi(next)
					ctx, cancel := a.deliveryCtx()
					_ = a.deliverySetProjectPriority(ctx, a.collab.panel, f.target.User, f.target.Project, val)
					cancel()
				})
			})
			if sc.DegradedReason != "" {
				ui.Text(c, "降级补查中："+sc.DegradedReason+" · 下次重试 "+firstNonEmptyUI(sc.NextRetryAt, "即将")).
					FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
			}
			if sc.PendingRevokeSync {
				ui.Text(c, "本机已撤销，远端撤权待确认。").FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
			}

			// Observe preview plans.
			for _, plan := range sc.PreviewPlans {
				ui.Text(c, fmt.Sprintf("观察预览 [%s]：拟执行 %s（阻塞：%s）",
					plan.TaskID, strings.Join(plan.PlannedSteps, " → "), strings.Join(plan.BlockedReasons, ", "))).
					FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
			}

			// Assisted outbound approval cards bound per (taskId, cycle) (P12-09a / P1-3).
			pendingApprovals := sc.PendingApprovals
			if len(pendingApprovals) == 0 && sc.PendingApproval != nil && sc.PendingApproval.Status == "pending" {
				pendingApprovals = []delivery.OutboundApprovalBinding{*sc.PendingApproval}
			}
			for _, item := range pendingApprovals {
				if item.Status != "pending" {
					continue
				}
				pa := item
				cpSubtleCard(c, cp, "assisted-outbound-approval-"+pa.ApprovalID, 12, func() {
					ui.Text(c, "辅助模式对外交付确认（变化即失效）").FontSize(14).FontWeight(600).TextColor(cp.ink)
					ui.Text(c, fmt.Sprintf("任务 %s · 周期 #%d · 目标 %s · 摘要/SHA %s · 动作 %s",
						pa.TaskID, pa.ExecutionCycle, pa.Target, pa.ArtifactDigest, strings.Join(pa.Actions, "、"))).
						FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
					if pa.DiffSummary != "" {
						ui.Text(c, "差异摘要："+pa.DiffSummary).FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
					}
					if pa.TestSummary != "" {
						ui.Text(c, "测试结果："+pa.TestSummary).FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
					}
					ui.Row(c).Gap(8).Children(func() {
						if sButton(c.Key("assisted-approve-"+pa.ApprovalID), p, btnPrimary, "确认外发", false).Clicked() {
							a.deliverySendCommand(scopeID, sc.GrantVersion, "approve_outbound", map[string]string{
								"approvalId":          pa.ApprovalID,
								"expectedFingerprint": pa.Fingerprint(),
								"actor":               f.target.User,
							})
						}
						if sButton(c.Key("assisted-reject-"+pa.ApprovalID), p, btnOutline, "拒绝（保留本地成果）", false).Clicked() {
							a.deliverySendCommand(scopeID, sc.GrantVersion, "reject_outbound", map[string]string{
								"approvalId": pa.ApprovalID,
								"actor":      f.target.User,
							})
						}
					})
				})
			}

			// BG03 quick stop/pause/revoke/reverify controls (offline-safe).
			ui.Row(c).Gap(8).Wrap().Children(func() {
				if mgBtn(c.Key("bg-reverify"), p, btnOpt{Label: "重新核对", V: btnOutline, Sm: true}).Clicked() {
					a.deliverySendCommand(scopeID, sc.GrantVersion, "reverify", map[string]string{"taskId": f.target.Task, "reason": "settings_reverify"})
				}
				if !sc.ExplicitlyPaused && sc.AuthState != "revoked" {
					if mgBtn(c.Key("bg-pause"), p, btnOpt{Label: "暂停项目", V: btnOutline, Sm: true}).Clicked() {
						a.deliverySendCommand(scopeID, sc.GrantVersion, "pause", map[string]string{"reason": "bg_controls_pause"})
					}
				}
				if sc.ExplicitlyPaused && sc.AuthState != "revoked" {
					if mgBtn(c.Key("bg-resume"), p, btnOpt{Label: "恢复后台", V: btnOutline, Sm: true}).Clicked() {
						a.deliverySendCommand(scopeID, sc.GrantVersion, "resume", map[string]string{})
					}
				}
				if sc.AuthState != "revoked" {
					if mgBtn(c.Key("bg-revoke"), p, btnOpt{Label: "撤销本机授权", V: btnDanger, Sm: true}).Clicked() {
						path := avatarGrantPath(avatarStoreDir(), f.key, f.target.Project)
						if updated, uerr := stopAvatarGrant(path, *g, "Revoked", "bg_controls_revoke"); uerr == nil {
							*g = updated
							a.deliverySendCommand(scopeID, sc.GrantVersion, "revoke", map[string]string{
								"remoteOperationId": updated.PendingOperationID,
								"reason":            "bg_controls_revoke",
							})
						} else {
							a.deliverySetLastError("本机撤权落盘失败：" + uerr.Error())
						}
					}
				}
				if mgBtn(c.Key("bg-stop-all"), p, btnOpt{Label: "全部停止", V: btnDanger, Sm: true}).Clicked() {
					a.deliveryExplicitStopAll()
				}
			})
		}
	})
}

// collabP13IdentityCard renders the full interactive P13 native MyGo panel
// (local-only mode, CollabPanel login exchange, explicit Gitea binding & same-name
// verification, device presence & single-device revoke, device-targeted invites,
// and center group messaging with catch-up, receipts, recall, and failover).
func (a *App) collabP13IdentityCard(c *ui.Context, p *theme.Palette, cp cpTheme) {
	if webBuild {
		return
	}
	a.deliveryRefresh(false)
	a.collabP13CenterPanel(c, p, cp)
}

// collabP14RoomGovCard renders the full interactive native MyGo P14 room-avatar
// collaboration panel wired to server-go /api/room-avatar/* and alma-center /v1/summary-leases/*.
func (a *App) collabP14RoomGovCard(c *ui.Context, p *theme.Palette, cp cpTheme, roomID, projectID string) {
	if webBuild || roomID == "" {
		return
	}
	a.collabP14Panel(c, p, cp, roomID, projectID)
}

func firstNonEmptyUI(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

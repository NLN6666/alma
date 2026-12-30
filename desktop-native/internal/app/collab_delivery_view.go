package app

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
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

			// Assisted outbound approval card bound to cycle/target/SHA/actions/versions (P12-09a).
			if sc.PendingApproval != nil && sc.PendingApproval.Status == "pending" {
				pa := *sc.PendingApproval
				cpSubtleCard(c, cp, "assisted-outbound-approval", 12, func() {
					ui.Text(c, "辅助模式对外交付确认（变化即失效）").FontSize(14).FontWeight(600).TextColor(cp.ink)
					ui.Text(c, fmt.Sprintf("周期 #%d · 目标 %s · 摘要/SHA %s · 动作 %s",
						pa.ExecutionCycle, pa.Target, pa.ArtifactDigest, strings.Join(pa.Actions, "、"))).
						FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
					if pa.DiffSummary != "" {
						ui.Text(c, "差异摘要："+pa.DiffSummary).FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
					}
					if pa.TestSummary != "" {
						ui.Text(c, "测试结果："+pa.TestSummary).FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
					}
					ui.Row(c).Gap(8).Children(func() {
						if sButton(c.Key("assisted-approve"), p, btnPrimary, "确认外发", false).Clicked() {
							a.deliverySendCommand(scopeID, sc.GrantVersion, "approve_outbound", map[string]string{
								"approvalId":          pa.ApprovalID,
								"expectedFingerprint": pa.Fingerprint(),
								"actor":               f.target.User,
							})
						}
						if sButton(c.Key("assisted-reject"), p, btnOutline, "拒绝（保留本地成果）", false).Clicked() {
							a.deliverySendCommand(scopeID, sc.GrantVersion, "reject_outbound", map[string]string{
								"approvalId": pa.ApprovalID,
								"actor":      f.target.User,
							})
						}
					})
				})
			}

			// BG03 quick stop/reverify controls.
			ui.Row(c).Gap(8).Wrap().Children(func() {
				if mgBtn(c.Key("bg-reverify"), p, btnOpt{Label: "重新核对", V: btnOutline, Sm: true}).Clicked() {
					a.deliverySendCommand(scopeID, sc.GrantVersion, "reverify", map[string]string{"taskId": f.target.Task, "reason": "settings_reverify"})
				}
				if sc.ExplicitlyPaused && sc.AuthState != "revoked" {
					if mgBtn(c.Key("bg-resume"), p, btnOpt{Label: "恢复后台", V: btnOutline, Sm: true}).Clicked() {
						a.deliverySendCommand(scopeID, sc.GrantVersion, "resume", map[string]string{})
					}
				}
				if mgBtn(c.Key("bg-stop-all"), p, btnOpt{Label: "全部停止", V: btnDanger, Sm: true}).Clicked() {
					a.deliveryExplicitStopAll()
				}
			})
		}
	})
}

// collabP13IdentityCard displays real server-go persisted P13 clusterstate status
// and real control actions backed by /api/cluster/health & /api/cluster/bindings.
// Never guesses Gitea identity from CollabPanel username or ID.
func (a *App) collabP13IdentityCard(c *ui.Context, p *theme.Palette, cp cpTheme) {
	if webBuild {
		return
	}
	a.deliveryRefresh(false)
	cs, seen := a.deliveryClusterStatus()
	cpSubtleCard(c, cp, "p13-identity-card", 12, func() {
		ui.Text(c, i18n.T("delivery.p13.title", "Unified identity & devices")).FontSize(14).FontWeight(600).TextColor(cp.ink)
		if !seen {
			ui.Text(c, firstNonEmptyUI(a.deliveryLastError(), "未连接本机中心状态服务，当前保持本地模式。")).
				FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
			return
		}
		if cs.LocalOnly {
			ui.Text(c, i18n.T("delivery.p13.localOnly", "Local-only mode: no device registration, discovery, or local history upload.")).
				FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
		} else {
			ui.Text(c, fmt.Sprintf("中心健康：%s · 最近同步：%s · 已验证绑定：%d · 设备：%d · 邀请：%d · 成员：%d",
				firstNonEmptyUI(cs.CenterHealth, "unknown"), firstNonEmptyUI(cs.LastSyncAt, "—"),
				cs.BindingCount, cs.DeviceCount, cs.InviteCount, cs.MemberCount)).
				FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
			if cs.BindingCount == 0 {
				ui.Text(c, "Gitea 身份尚未经显式核验绑定（禁止按面板用户名或 ID 猜测）。").
					FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
			}
		}
		ui.Row(c).Gap(8).Wrap().Children(func() {
			toggleLabel := "切换为仅本地使用"
			nextLocal := true
			if cs.LocalOnly {
				toggleLabel = "启用本机中心状态（需经面板登录认证）"
				nextLocal = false
			}
			if mgBtn(c.Key("p13-toggle-local"), p, btnOpt{Label: toggleLabel, V: btnOutline, Sm: true}).Clicked() && a.client != nil {
				go func(local bool) {
					ctx, cancel := a.deliveryCtx()
					defer cancel()
					_, _ = a.client.ClusterSetHealth(ctx, &local, "")
					_ = a.deliveryRefreshSync(ctx)
					a.update(func() {})
				}(nextLocal)
			}
			if mgBtn(c.Key("p13-refresh"), p, btnOpt{Label: "刷新中心状态", V: btnGhost, Sm: true}).Clicked() {
				a.deliveryRefresh(true)
			}
			if cs.BindingCount > 0 && a.collab.activeUserID() != "" {
				if mgBtn(c.Key("p13-unbind"), p, btnOpt{Label: "解除身份绑定", V: btnOutline, Sm: true}).Clicked() && a.client != nil {
					uid := a.collab.activeUserID()
					go func() {
						ctx, cancel := a.deliveryCtx()
						defer cancel()
						_ = a.client.ClusterBind(ctx, "unbind", api.DeliveryClusterIdentityBinding{AlmaUserID: uid}, nil)
						_ = a.deliveryRefreshSync(ctx)
						a.update(func() {})
					}()
				}
			}
		})
	})
}

// collabP14RoomGovCard displays truthful persisted room-avatar governance backed by
// server-go /api/room-avatar/* with safe explicit policy refresh & default-off controls.
func (a *App) collabP14RoomGovCard(c *ui.Context, p *theme.Palette, cp cpTheme, roomID, projectID string) {
	if webBuild || roomID == "" {
		return
	}
	cs, seen := a.deliveryClusterStatus()
	cpSubtleCard(c, cp, "p14-room-gov-"+roomID, 12, func() {
		ui.Text(c, i18n.T("delivery.p14.title", "Project avatar room policy")).FontSize(13).FontWeight(600).TextColor(cp.ink)
		if !seen || cs.LocalOnly {
			ui.Text(c, "项目分身群策略由本机 server-go /api/room-avatar/* 持久管理；未启用中心协作或仅本地模式时保持关闭。").
				FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
			return
		}
		ui.Text(c, "默认关闭跨 Bot 自动唤醒与主动发言；草稿派发与经验回流经 /api/room-avatar/* 持久校验与撤回级联，主 Bot 私聊、个人凭据与工具权限不随入群复制。").
			FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
		if projectID != "" && a.client != nil {
			ui.Row(c).Gap(8).Wrap().Children(func() {
				if mgBtn(c.Key("p14-enforce-safe-"+roomID), p, btnOpt{Label: "写入保守群策略（关主动发言与跨Bot唤醒）", V: btnOutline, Sm: true}).Clicked() {
					go func() {
						ctx, cancel := a.deliveryCtx()
						defer cancel()
						_ = a.client.RoomAvatarPolicy(ctx, map[string]any{
							"roomId":                roomID,
							"projectId":             projectID,
							"allowCrossBotAutoWake": false,
							"allowProactiveSpeak":   false,
							"perBotConfirm":         true,
						}, nil)
						a.update(func() {})
					}()
				}
			})
		}
	})
}

func firstNonEmptyUI(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

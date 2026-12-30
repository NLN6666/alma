//go:build !js

package app

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func p14BillingLabel(src p14BillingSource) string {
	switch src {
	case p14BillingBYOK:
		return i18n.T("delivery.p14.billing.byok", "BYOK")
	case p14BillingSupportedSub:
		return i18n.T("delivery.p14.billing.supportedSub", "Supported subscription")
	case p14BillingUnsupportedSub:
		return i18n.T("delivery.p14.billing.unsupportedSub", "Unsupported subscription")
	default:
		return i18n.T("delivery.p14.billing.unknown", "Unknown")
	}
}

// collabP14ClusterRoomsCard lets the user select ANY room in g.view.Rooms (not just Rooms[0])
// and renders collabP14Panel for the selected room (P0-5).
func (a *App) collabP14ClusterRoomsCard(c *ui.Context, p *theme.Palette, cp cpTheme, projectID string, rooms []clusterRoomSummary) {
	if len(rooms) == 0 {
		return
	}
	st := a.ensureP14State()
	st.mu.Lock()
	if st.selectedRoom == nil {
		st.selectedRoom = make(map[string]string)
	}
	selRoom := st.selectedRoom[projectID]
	validSel := false
	for _, rm := range rooms {
		if rm.ID == selRoom {
			validSel = true
			break
		}
	}
	if !validSel {
		selRoom = rooms[0].ID
		st.selectedRoom[projectID] = selRoom
	}
	st.mu.Unlock()
	if len(rooms) > 1 {
		items := make([]cpSegItem, 0, len(rooms))
		for _, rm := range rooms {
			lbl := strings.TrimSpace(rm.Title)
			if lbl == "" {
				lbl = cpShortID(rm.ID)
			}
			items = append(items, cpSegItem{id: rm.ID, label: lbl})
		}
		cpSegTabs(c, cp, "p14-room-select-"+projectID, items, selRoom, func(next string) {
			st.mu.Lock()
			st.selectedRoom[projectID] = next
			st.mu.Unlock()
		})
	}
	a.collabP14RoomGovCard(c, p, cp, selRoom, projectID)
}

// collabP14Panel renders the interactive native MyGo P14 Project Avatar & Room
// governance panel (GRP01–GRP09) wired directly to server-go /api/room-avatar/*
// and alma-center /v1/summary-leases/*. Zero fake success; Advisor-independent.
func (a *App) collabP14Panel(c *ui.Context, p *theme.Palette, cp cpTheme, roomID, projectID string) {
	if roomID == "" {
		return
	}
	// GRP01/GRP04: Immediately clear stale summary/confirmation state whenever active room changes.
	a.p14OnRoomSwitch(roomID)
	st := a.ensureP14State()
	st.mu.Lock()
	var binding *p14RoomBinding
	if b := st.bindings[roomID]; b != nil {
		cpB := *b
		binding = &cpB
	}
	availBots := append([]api.P14AvailableBot(nil), st.availableBots...)
	selectedBotID := st.selectedBotID
	spent := st.spentMicros
	dailyLim := st.dailyLimitMicros
	perReqLim := st.perReqLimitMicros
	unkHold := st.budgetUnknownHold
	confirmOpen := st.summaryConfirmOpen && st.summaryConfirmKey == roomID
	var sumRes *p14SummaryResult
	if r := st.summaryResults[roomID]; r != nil {
		cpR := *r
		sumRes = &cpR
	}
	var drafts []p14DraftRecord
	for _, dr := range st.drafts {
		// P0-3: Strict room AND project isolation (NEVER || across rooms!).
		if dr.GroupID == roomID && (projectID == "" || dr.ProjectID == projectID) {
			drafts = append(drafts, *dr)
		}
	}
	sort.Slice(drafts, func(i, j int) bool { return drafts[i].DraftID < drafts[j].DraftID })
	var cands []p14CandidateRecord
	for _, cd := range st.candidates {
		if cd.Stage == "revoked" || (cd.SourceRef != "" && st.revokedSources[cd.SourceRef]) {
			continue
		}
		if !cd.IndependentlyPassed || (cd.Stage != "dual_approved" && cd.Stage != "promoted") {
			continue
		}
		cands = append(cands, *cd)
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].CandidateID < cands[j].CandidateID })
	p8View := st.p8View
	p8Index := st.p8Index
	p8Bound := st.p8BoundIdentity
	p8Revoked := make(map[string]bool, len(st.revokedSources))
	for k, v := range st.revokedSources {
		p8Revoked[k] = v
	}
	notice := st.notice
	errMsg := st.lastErr
	st.mu.Unlock()

	cpSubtleCard(c, cp, "p14-room-gov-"+roomID, 14, func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Wrap().Children(func() {
			ui.Text(c, i18n.T("delivery.p14.title", "Project avatar room collaboration")).
				FontSize(14).FontWeight(600).TextColor(cp.ink).Grow(1)
			scopeChip := i18n.T("delivery.p14.unbound", "Not joined")
			if binding != nil {
				role := firstNonEmptyUI(binding.VisibleRole, "Main Bot")
				name := firstNonEmptyUI(binding.BotName, binding.MainBotID)
				scopeChip = fmt.Sprintf("%s (%s · owner %s · %s · epoch %d)", name, role, binding.OwnerUserID, binding.RoomScope, binding.MemberEpoch)
			}
			cpMonoChip(c, cp, scopeChip)
		})

		if notice != "" {
			ui.Text(c, notice).FontSize(12).TextColor(cp.ink).Wrap().FillWidth()
		}
		if errMsg != "" {
			ui.Text(c, errMsg).FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
		}

		// 1. GRP01: Authoritative Production Bot Registry Selection & Explicit Join.
		// Free-text botId entry is strictly forbidden: caller MUST select a verified bot
		// returned by GET /api/room-avatar/bots.
		ui.Text(c, i18n.T("delivery.p14.joinDesc", "Joining binds your verified bot for this room only; private chats, other rooms, credentials, and extra tools are never copied.")).
			FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
		ui.Row(c).Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
			if mgBtn(c.Key("p14-load-bots-"+roomID), p, btnOpt{Label: i18n.T("delivery.p14.loadBots", "Load my bots"), V: btnOutline, Sm: true}).Clicked() {
				ctx, cancel := a.deliveryCtx()
				_, _ = a.p14LoadAvailableBots(ctx, roomID, projectID)
				cancel()
			}
			cpSegTabs(c, cp, "p14-room-scope-"+roomID, []cpSegItem{
				{id: "open", label: i18n.T("delivery.p14.scopeOpen", "Open room")},
				{id: "restricted", label: i18n.T("delivery.p14.scopeRestricted", "Restricted room")},
			}, st.roomScopeInput, func(next string) { st.roomScopeInput = next })
			if mgBtn(c.Key("p14-join-"+roomID), p, btnOpt{
				Label:    i18n.T("delivery.p14.joinBot", "Confirm join room"),
				V:        btnPrimary,
				Sm:       true,
				Disabled: selectedBotID == "",
			}).Clicked() {
				_, _ = a.p14JoinSelectedBot(roomID, projectID, st.roomScopeInput)
			}
		})
		if len(availBots) == 0 {
			ui.Text(c, i18n.T("delivery.p14.noVerifiedBots", "No verified bots loaded yet. Click 'Load my bots' to fetch your enabled bots from the production registry.")).
				FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
		}
		for _, bot := range availBots {
			curBot := bot
			bid := curBot.EffectiveID()
			usable := curBot.Enabled && curBot.IsProviderSupported()
			roleLabel := firstNonEmptyUI(curBot.Role, "Project Avatar")
			if curBot.IsMainBot() {
				roleLabel = i18n.T("delivery.p14.roleMainBot", "Main Bot")
			}
			label := fmt.Sprintf("%s (@%s) · %s · %s", firstNonEmptyUI(curBot.Name, bid), firstNonEmptyUI(curBot.Slug, bid), roleLabel, firstNonEmptyUI(curBot.Model, "server BYOK"))
			if !usable {
				label += " [" + firstNonEmptyUI(curBot.UnsupportedReason, "disabled/unadapted") + "]"
			}
			if bid == selectedBotID {
				label = "✓ " + label
			}
			ui.Row(c.Key("p14-bot-opt-"+roomID+"-"+bid)).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
				if mgBtn(c.Key("p14-bot-pick-"+roomID+"-"+bid), p, btnOpt{Label: label, V: btnGhost, Sm: true, Disabled: !usable}).Clicked() {
					_ = a.p14SelectVerifiedBot(bid)
				}
			})
		}

		// 2. GRP02: Per-Group Wake Policy Toggles & Anti-Loop Wake Check.
		if binding != nil {
			cpDivider(c, cp)
			ui.Text(c, i18n.T("delivery.p14.wakePolicy", "Per-room wake policy (cross-bot auto-wake & proactive off by default)")).
				FontSize(12).FontWeight(500).TextColor(cp.ink)
			if sCheckbox(c.Key("p14-allow-bot-"+roomID), p, i18n.T("delivery.p14.allowBotReq", "Allow cross-bot requests (max 2 hops)"), binding.AllowBotRequest, false) {
				st.mu.Lock()
				if cur := st.bindings[roomID]; cur != nil {
					cur.AllowBotRequest = !cur.AllowBotRequest
				}
				st.mu.Unlock()
			}
			if sCheckbox(c.Key("p14-allow-proactive-"+roomID), p, i18n.T("delivery.p14.allowProactive", "Allow proactive messages"), binding.AllowProactive, false) {
				st.mu.Lock()
				if cur := st.bindings[roomID]; cur != nil {
					cur.AllowProactive = !cur.AllowProactive
				}
				st.mu.Unlock()
			}
			if sCheckbox(c.Key("p14-room-paused-"+roomID), p, i18n.T("delivery.p14.pauseRoom", "Pause avatar in this room"), binding.RoomPaused, false) {
				st.mu.Lock()
				if cur := st.bindings[roomID]; cur != nil {
					cur.RoomPaused = !cur.RoomPaused
				}
				st.mu.Unlock()
			}
			ui.Row(c).Gap(8).Wrap().Children(func() {
				if mgBtn(c.Key("p14-policy-save-"+roomID), p, btnOpt{Label: i18n.T("delivery.p14.savePolicy", "Save room policy"), V: btnOutline, Sm: true}).Clicked() {
					ctx, cancel := a.deliveryCtx()
					_, _ = a.p14SaveRoomPolicy(ctx, roomID, projectID)
					cancel()
				}
				if mgBtn(c.Key("p14-state-hydrate-"+roomID), p, btnOpt{Label: i18n.T("delivery.p14.hydrateState", "Sync room state"), V: btnGhost, Sm: true}).Clicked() {
					ctx, cancel := a.deliveryCtx()
					_, _ = a.p14HydrateState(ctx, roomID, projectID)
					cancel()
				}
				if mgBtn(c.Key("p14-wake-check-"+roomID), p, btnOpt{Label: i18n.T("delivery.p14.checkWake", "Verify cross-bot wake"), V: btnOutline, Sm: true}).Clicked() {
					ctx, cancel := a.deliveryCtx()
					_, _ = a.p14CheckCrossBotWake(ctx, roomID, "ev-"+qwPaUUID()[:8], "", binding.ProjectAvatarID, "request_field", 1, time.Now().Add(2*time.Minute))
					cancel()
				}
			})
		}

		// 3. GRP03 & GRP04: Server-Authoritative Billing Status & Active Room Summary (POST /api/room-avatar/summary).
		// Manual budget reserve/settle, fake subscription toggles, and manual lease completion are removed.
		cpDivider(c, cp)
		ui.Text(c, fmt.Sprintf("%s · %s %d / %d micro-USD (max %d/req)",
			i18n.T("delivery.p14.billingTitle", "Owner billing & hard budget"),
			i18n.T("delivery.p14.spent", "Spent"), spent, dailyLim, perReqLim)).FontSize(12).FontWeight(500).TextColor(cp.ink)
		ui.Text(c, i18n.T("delivery.p14.billingPolicyNote", "Server-verified BYOK only; unadapted subscriptions stay disabled and usage is settled strictly from authoritative receipts.")).
			FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
		if unkHold {
			ui.Text(c, i18n.T("delivery.p14.budgetUnknownHold", "Budget frozen by unresolved unknown outcome (persisted across restart).")).
				FontSize(11).TextColor(cp.ink).Wrap().FillWidth()
		}
		artGInput(c.Key("p14-sum-topic-"+roomID), p, &st.summaryTopicInput, i18n.T("delivery.p14.topicPlaceholder", "Topic ID"), 30).FillWidth()
		artGInput(c.Key("p14-sum-root-"+roomID), p, &st.summaryRootEventInput, i18n.T("delivery.p14.rootEventPlaceholder", "Root event ID"), 30).FillWidth()
		ui.Row(c).Gap(8).Wrap().Children(func() {
			if mgBtn(c.Key("p14-sum-preview-"+roomID), p, btnOpt{
				Label:    i18n.T("delivery.p14.requestSummary", "Request summary"),
				V:        btnOutline,
				Sm:       true,
				Disabled: binding == nil || binding.RoomPaused || unkHold,
			}).Clicked() {
				st.mu.Lock()
				st.summaryConfirmOpen = true
				st.summaryConfirmKey = roomID
				st.lastErr = ""
				st.mu.Unlock()
			}
		})
		if confirmOpen && binding != nil {
			cpSubtleCard(c, cp, "p14-sum-confirm-"+roomID, 10, func() {
				ui.Text(c, i18n.T("delivery.p14.summaryDisclosureTitle", "Confirm summary call (pre-call disclosure)")).
					FontSize(12).FontWeight(600).TextColor(cp.ink)
				ui.Text(c, fmt.Sprintf("Bot: %s (%s) · Owner: %s · Model/Recipient: %s → %s",
					firstNonEmptyUI(binding.BotName, binding.MainBotID),
					firstNonEmptyUI(binding.VisibleRole, "Main Bot"),
					binding.OwnerUserID,
					firstNonEmptyUI(binding.Model, "server BYOK"),
					firstNonEmptyUI(binding.RecipientHost, "server-configured BYOK endpoint"))).
					FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
				ui.Text(c, fmt.Sprintf("%s: group %s (non-revoked room messages only; private chats, other rooms, and credentials excluded) · Budget: %d / %d micro-USD (cap %d/req)",
					i18n.T("delivery.p14.summaryDataScope", "Data scope"), roomID, spent, dailyLim, perReqLim)).
					FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
				ui.Row(c).Gap(8).Wrap().Children(func() {
					if mgBtn(c.Key("p14-sum-confirm-run-"+roomID), p, btnOpt{Label: i18n.T("delivery.p14.confirmSummary", "Confirm & generate summary"), V: btnPrimary, Sm: true}).Clicked() {
						ctx, cancel := a.deliveryCtx()
						_, _ = a.p14RequestSummary(ctx, roomID, projectID, st.summaryTopicInput, st.summaryRootEventInput, "", true)
						cancel()
					}
					if mgBtn(c.Key("p14-sum-confirm-cancel-"+roomID), p, btnOpt{Label: i18n.T("delivery.p14.cancelSummary", "Cancel"), V: btnGhost, Sm: true}).Clicked() {
						st.mu.Lock()
						st.summaryConfirmOpen = false
						st.summaryConfirmKey = ""
						st.mu.Unlock()
					}
				})
			})
		}
		if sumRes != nil && sumRes.GroupID == roomID {
			cpSubtleCard(c, cp, "p14-sum-result-"+roomID, 10, func() {
				switch sumRes.Status {
				case "completed":
					ui.Text(c, fmt.Sprintf("%s · receipt %s · usage %d micro-USD",
						i18n.T("delivery.p14.summaryCompleted", "Summary completed"), sumRes.Receipt, sumRes.UsageMicroUSD)).
						FontSize(11).FontWeight(500).TextColor(cp.ink).Wrap().FillWidth()
					ui.Text(c, sumRes.Summary).FontSize(12).TextColor(cp.ink).Wrap().FillWidth()
				case "unknown", "unknown_hold":
					ui.Text(c, fmt.Sprintf("%s (op %s): %s",
						i18n.T("delivery.p14.summaryUnknown", "Summary outcome unknown — frozen to prevent double billing"),
						sumRes.OperationID, sumRes.Error)).FontSize(11).TextColor(cp.ink).Wrap().FillWidth()
				default:
					ui.Text(c, fmt.Sprintf("%s (%s): %s",
						i18n.T("delivery.p14.summaryFailed", "Summary refused/failed"),
						sumRes.Status, sumRes.Error)).FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
				}
			})
		}

		// 4. GRP06/GRP07/P0-4: Versioned Formal Task Draft Preview & Panel Receipt Confirm.
		// Acquires project-scoped renewable session token from the logged-in authorized native
		// CollabPanel session (no extra manual token input box as normal path; browser cookies forbidden).
		cpDivider(c, cp)
		ui.Text(c, i18n.T("delivery.p14.dispatchTitle", "Formal task dispatch draft (previewHash + panel receipt)")).
			FontSize(12).FontWeight(500).TextColor(cp.ink)
		if blocked, bmsg := a.deliverySessionGrantStatus(); blocked {
			ui.Text(c, fmt.Sprintf("%s (%s)",
				i18n.T("delivery.settings.sessionGrantBlocked", "Project session grant blocked: panel does not support /api/projects/{id}/delivery-session (browser cookies forbidden)."),
				bmsg)).FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
		}
		artGInput(c.Key("p14-dr-id-"+roomID), p, &st.draftIDInput, i18n.T("delivery.p14.draftIdPlaceholder", "Draft ID"), 30).FillWidth()
		artGInput(c.Key("p14-dr-title-"+roomID), p, &st.draftTitleInput, i18n.T("delivery.p14.draftTitlePlaceholder", "Task title"), 30).FillWidth()
		artGInput(c.Key("p14-dr-assignee-"+roomID), p, &st.draftAssigneeInput, i18n.T("delivery.p14.draftAssigneePlaceholder", "Assignee"), 30).FillWidth()
		artGInput(c.Key("p14-dr-deps-"+roomID), p, &st.draftDepsInput, i18n.T("delivery.p14.draftDepsPlaceholder", "Dependencies (comma-separated task IDs)"), 30).FillWidth()
		artGInput(c.Key("p14-dr-due-"+roomID), p, &st.draftDueAtInput, i18n.T("delivery.p14.draftDueAtPlaceholder", "Due time (RFC3339)"), 30).FillWidth()
		artGInput(c.Key("p14-dr-accept-"+roomID), p, &st.draftAcceptanceInput, i18n.T("delivery.p14.draftAcceptancePlaceholder", "Acceptance criteria"), 30).FillWidth()
		artGInput(c.Key("p14-dr-attach-"+roomID), p, &st.draftAttachmentsInput, i18n.T("delivery.p14.draftAttachmentsPlaceholder", "Visible attachments (comma-separated)"), 30).FillWidth()
		artGInput(c.Key("p14-dr-src-"+roomID), p, &st.draftSourceInput, i18n.T("delivery.p14.sourceRefPlaceholder", "Source ref (e.g. msg:grp:1)"), 30).FillWidth()
		ui.Row(c).Gap(8).Wrap().Children(func() {
			if mgBtn(c.Key("p14-dr-preview-"+roomID), p, btnOpt{Label: i18n.T("delivery.p14.previewDraft", "Preview draft"), V: btnOutline, Sm: true}).Clicked() {
				ctx, cancel := a.deliveryCtx()
				_, _ = a.p14PreviewDraftWithAttachments(ctx, roomID, projectID, st.draftIDInput, st.draftTitleInput, st.draftAssigneeInput, st.draftDepsInput, st.draftDueAtInput, st.draftAcceptanceInput, st.draftAttachmentsInput, st.draftSourceInput)
				cancel()
			}
		})
		for _, dr := range drafts {
			cur := dr
			ui.Row(c.Key("p14-dr-row-"+cur.DraftID)).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
				desc := fmt.Sprintf("%s v%d · %s · hash=%s · %s", cur.DraftID, cur.DraftVersion, cur.Title, cur.PreviewHash, cur.Status)
				if cur.FormalTaskID != "" {
					desc += fmt.Sprintf(" → %s (rcpt %s, %s)", cur.FormalTaskID, cur.Receipt, cur.DeliveryStage)
				}
				ui.Text(c, desc).FontSize(11).TextColor(cp.ink).Grow(1).Wrap()
				if cur.Status == "preview" || cur.FormalTaskID != "" {
					if mgBtn(c.Key("p14-dr-confirm-"+cur.DraftID), p, btnOpt{Label: i18n.T("delivery.p14.confirmDispatch", "Confirm dispatch"), V: btnPrimary, Sm: true}).Clicked() {
						ctx, cancel := a.deliveryCtx()
						_, _ = a.p14ConfirmDraft(ctx, cur.DraftID, cur.PreviewHash)
						cancel()
					}
				}
			})
		}

		// 6. GRP05/GRP08: Real P8 Native Learning Flow (reusing collab_learning.go / collab_learning_view.go
		// in-memory native session — NEVER a UI checkbox, NEVER copied to background) & Source Revocation.
		cpDivider(c, cp)
		ui.Text(c, i18n.T("delivery.p14.p8Title", "P8 dual-approval memory & source revocation")).
			FontSize(12).FontWeight(500).TextColor(cp.ink)
		ui.Text(c, i18n.T("delivery.p14.p8NativeSessionNote", "Uses logged-in in-memory CollabPanel P8 learning (read/propose/approve/consent/verify/skill/revoke). Unverified, single-approved, or revoked candidates are never shown or promoted.")).
			FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
		artGInput(c.Key("p14-p8-task-"+roomID), p, &st.p8TaskIDInput, i18n.T("delivery.p14.p8TaskId", "Bound task ID"), 30).FillWidth()
		artGInput(c.Key("p14-p8-ver-"+roomID), p, &st.p8TaskVerInput, i18n.T("delivery.p14.p8TaskVer", "Task version"), 30).FillWidth()
		artGInput(c.Key("p14-cand-src-"+roomID), p, &st.candSourceInput, i18n.T("delivery.p14.sourceRefPlaceholder", "Source ref"), 30).FillWidth()
		ui.Row(c).Gap(8).Wrap().Children(func() {
			if mgBtn(c.Key("p14-p8-read-"+roomID), p, btnOpt{Label: i18n.T("delivery.p14.p8Read", "Read P8 records"), V: btnOutline, Sm: true}).Clicked() {
				ctx, cancel := a.deliveryCtx()
				_, _ = a.p14RunLearningOp(ctx, projectID, st.p8TaskIDInput, st.p8TaskVerInput, st.candSourceInput, learningRequest{Op: "read"})
				cancel()
			}
			if a.collab.links.flow != nil {
				if mgBtn(c.Key("p14-p8-open-full-"+roomID), p, btnOpt{Label: i18n.T("delivery.p14.p8OpenFull", "Open P8 learning"), V: btnGhost, Sm: true}).Clicked() {
					a.openLearning(a.collab.links.flow, roomID)
				}
			}
		})
		curUser := strings.TrimSpace(a.collab.activeUserID())
		p8ScopeMatches := curUser != "" && p8Bound.User == curUser && (projectID == "" || p8Bound.Project == projectID)
		if p8ScopeMatches && p8View.matches(p8Bound) && p8View.Policy.Level != "secret" && !p8Revoked[strings.TrimSpace(st.candSourceInput)] {
			for _, hit := range p8Index.hits {
				row := hit.record
				if row.Source != "" && p8Revoked[row.Source] {
					continue
				}
				rev := p8Index.reviews[row.ID]
				baseReq := learningRequest{ID: row.ID, Revision: rev.Revision}
				ui.Column(c.Key("p14-p8-rec-"+row.ID)).Gap(4).FillWidth().Children(func() {
					ui.Text(c, fmt.Sprintf("P8 %s · rev %d · grant %s · method=%s (approved=%v consented=%v failed=%v)",
						cpShortID(row.ID), rev.Revision, cpShortID(rev.Grant), firstNonEmptyUI(rev.Method, "—"), rev.Approved, rev.Consented, rev.Failed)).
						FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
					ui.Row(c).Gap(6).Wrap().Children(func() {
						if row.Author == p8View.User && row.Parent == swarmZero && rev.Method == "" {
							for _, mKind := range []string{"roots", "union", "intersection"} {
								mk := mKind
								if mgBtn(c.Key("p14-p8-prop-"+row.ID+"-"+mk), p, btnOpt{Label: "Propose:" + mk, V: btnGhost, Sm: true}).Clicked() {
									q := baseReq
									q.Op = "propose"
									q.Method = mk
									ctx, cancel := a.deliveryCtx()
									_, _ = a.p14RunLearningOp(ctx, projectID, st.p8TaskIDInput, st.p8TaskVerInput, st.candSourceInput, q)
									cancel()
								}
							}
						}
						if p8View.Owner && rev.Method != "" && !rev.Approved {
							if mgBtn(c.Key("p14-p8-approve-"+row.ID), p, btnOpt{Label: i18n.T("delivery.p14.approveProject", "Project approve"), V: btnOutline, Sm: true}).Clicked() {
								q := baseReq
								q.Op = "approve"
								ctx, cancel := a.deliveryCtx()
								_, _ = a.p14RunLearningOp(ctx, projectID, st.p8TaskIDInput, st.p8TaskVerInput, st.candSourceInput, q)
								cancel()
							}
						}
						if row.Author == p8View.User && rev.Method != "" && !rev.Consented {
							if mgBtn(c.Key("p14-p8-consent-"+row.ID), p, btnOpt{Label: i18n.T("delivery.p14.p8Consent", "Owner consent"), V: btnOutline, Sm: true}).Clicked() {
								q := baseReq
								q.Op = "consent"
								ctx, cancel := a.deliveryCtx()
								_, _ = a.p14RunLearningOp(ctx, projectID, st.p8TaskIDInput, st.p8TaskVerInput, st.candSourceInput, q)
								cancel()
							}
						}
						if row.Author == p8View.User && rev.Approved && rev.Consented && !rev.Failed && rev.Grant == swarmZero {
							if mgBtn(c.Key("p14-p8-verify-"+row.ID), p, btnOpt{Label: i18n.T("delivery.p14.p8Verify", "Independent verify"), V: btnPrimary, Sm: true}).Clicked() {
								q := baseReq
								q.Op = "verify"
								ctx, cancel := a.deliveryCtx()
								_, _ = a.p14RunLearningOp(ctx, projectID, st.p8TaskIDInput, st.p8TaskVerInput, st.candSourceInput, q)
								cancel()
							}
						}
						if m, okPersonal := p8Index.personal[rev.Grant]; okPersonal {
							if !rev.Skill {
								if mgBtn(c.Key("p14-p8-skill-"+row.ID), p, btnOpt{Label: i18n.T("delivery.p14.p8Skill", "Enable text skill"), V: btnOutline, Sm: true}).Clicked() {
									q := baseReq
									q.Op = "skill"
									q.Grant = rev.Grant
									ctx, cancel := a.deliveryCtx()
									_, _ = a.p14RunLearningOp(ctx, projectID, st.p8TaskIDInput, st.p8TaskVerInput, st.candSourceInput, q)
									cancel()
								}
							}
							if mgBtn(c.Key("p14-p8-sync-srv-"+row.ID), p, btnOpt{Label: i18n.T("delivery.p14.p8SyncServer", "Submit verified proof"), V: btnPrimary, Sm: true}).Clicked() {
								if evRef, meth, _, okEv := a.p14VerifiedEvidenceRef(row.ID, st.candSourceInput); okEv {
									if key, _, kerr := a.p14CurrentScopeKey(projectID); kerr == nil {
										ctx, cancel := a.deliveryCtx()
										_, _ = a.p14ApproveProjectCandidateWithEvidence(ctx, key, row.ID, st.candSourceInput, meth, evRef)
										cancel()
									}
								}
							}
							ui.Text(c, m.context()).FontSize(11).TextColor(cp.ink).Wrap().FillWidth()
						}
						if rev.Method != "" {
							if mgBtn(c.Key("p14-p8-revoke-"+row.ID), p, btnOpt{Label: i18n.T("delivery.p14.p8Revoke", "Revoke P8"), V: btnDanger, Sm: true}).Clicked() {
								q := baseReq
								q.Op = "revoke"
								q.Grant = rev.Grant
								ctx, cancel := a.deliveryCtx()
								_, _ = a.p14RunLearningOp(ctx, projectID, st.p8TaskIDInput, st.p8TaskVerInput, st.candSourceInput, q)
								cancel()
							}
						}
					})
				})
			}
		}
		for _, cd := range cands {
			ui.Text(c, fmt.Sprintf("%s · %s · %s (%s)", cd.CandidateID, cd.Stage, cd.AbstractedMethod, cd.SourceRef)).
				FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
		}

		artGInput(c.Key("p14-revoke-src-"+roomID), p, &st.revokeSrcInput, i18n.T("delivery.p14.revokeSourcePlaceholder", "Source ref to revoke"), 30).FillWidth()
		if mgBtn(c.Key("p14-revoke-src-btn-"+roomID), p, btnOpt{Label: i18n.T("delivery.p14.revokeSource", "Revoke source"), V: btnDanger, Sm: true}).Clicked() {
			ctx, cancel := a.deliveryCtx()
			_, _ = a.p14RevokeSource(ctx, st.revokeSrcInput)
			cancel()
		}
	})
}

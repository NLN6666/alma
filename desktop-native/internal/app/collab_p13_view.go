//go:build !js

package app

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func p13PresenceLabel(presence string) string {
	switch presence {
	case "online":
		return i18n.T("delivery.p13.presence.online", "Online")
	case "stale":
		return i18n.T("delivery.p13.presence.stale", "Heartbeat delayed")
	case "revoked":
		return i18n.T("delivery.p13.presence.revoked", "Revoked")
	default:
		return i18n.T("delivery.p13.presence.offline", "Offline")
	}
}

func p13MsgStateLabel(state string) string {
	switch state {
	case "local_pending":
		return i18n.T("delivery.p13.msgState.localPending", "Local pending")
	case "center_received":
		return i18n.T("delivery.p13.msgState.centerReceived", "Center received")
	case "delivered":
		return i18n.T("delivery.p13.msgState.delivered", "Delivered")
	case "read":
		return i18n.T("delivery.p13.msgState.read", "Read")
	case "recalled":
		return i18n.T("delivery.p13.msgState.recalled", "Recalled")
	case "unconfirmed_offline":
		return i18n.T("delivery.p13.msgState.unconfirmed", "Unconfirmed (center unreachable)")
	default:
		return state
	}
}

// collabP13CenterPanel renders the full native MyGo P13 Center & Identity panel
// covering CEN01–CEN07: local-only toggle, CollabPanel login exchange, explicit
// Gitea identity binding & same-name verification, device directory/presence/revoke,
// device-targeted invites (create/accept/reject/revoke), and center group messaging
// (send, catch-up, delivered/read cursors, recall, member removal, failover & outage).
func (a *App) collabP13CenterPanel(c *ui.Context, p *theme.Palette, cp cpTheme) {
	st := a.ensureP13State()

	st.mu.Lock()
	localOnly := st.localOnly
	health := st.centerHealth
	lastSync := st.lastSyncAt
	activeGW := st.activeGateway
	sess := st.session
	bound := st.boundIdentity
	sameNameWarn := st.sameNameWarning
	devices := append([]struct {
		ID       string
		Epoch    int64
		Revoked  bool
		LastSeen string
		Presence string
	}(nil), func() []struct {
		ID       string
		Epoch    int64
		Revoked  bool
		LastSeen string
		Presence string
	} {
		out := make([]struct {
			ID       string
			Epoch    int64
			Revoked  bool
			LastSeen string
			Presence string
		}, 0, len(st.devices))
		for _, d := range st.devices {
			out = append(out, struct {
				ID       string
				Epoch    int64
				Revoked  bool
				LastSeen string
				Presence string
			}{d.DeviceID, d.MemberEpoch, d.Revoked, d.LastSeenAt, d.Presence})
		}
		return out
	}()...)
	invites := append([]p13InviteEntry(nil), st.invites...)
	activeGroup := strings.TrimSpace(st.activeGroupInput)
	discoverable := st.discoverable
	discoveredDevs := append([]api.CenterDiscoverableDevice(nil), st.discoveredDevices...)
	discoveredGroup := st.discoveredGroupID
	var timelineMsgs []p13MessageItem
	var peerReceipts map[int64][]api.CenterMessageReceipt
	var visibleFrom, deliveredSeq, readSeq int64
	if sess != nil && activeGroup != "" {
		if tl, ok := st.groups[st.groupKeyLocked(activeGroup)]; ok {
			timelineMsgs = append([]p13MessageItem(nil), tl.Messages...)
			visibleFrom = tl.VisibleFromSeq
			deliveredSeq = tl.DeliveredSeq
			readSeq = tl.ReadSeq
			if len(tl.PeerReceipts) > 0 {
				peerReceipts = make(map[int64][]api.CenterMessageReceipt, len(tl.PeerReceipts))
				for k, v := range tl.PeerReceipts {
					peerReceipts[k] = append([]api.CenterMessageReceipt(nil), v...)
				}
			}
		}
	}
	errMsg := st.lastErr
	notice := st.notice
	st.mu.Unlock()

	cpSubtleCard(c, cp, "p13-identity-card", 14, func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Wrap().Children(func() {
			ui.Text(c, i18n.T("delivery.p13.title", "Unified identity & center")).
				FontSize(14).FontWeight(600).TextColor(cp.ink).Grow(1)
			statusText := health
			if health == "offline" || health == "unreachable" {
				statusText = fmt.Sprintf("%s (%s %s)",
					i18n.T("delivery.p13.centerUnreachable", "Center unreachable — status unknown"),
					i18n.T("delivery.p13.lastSync", "Last sync"),
					firstNonEmptyUI(lastSync, "—"))
			}
			cpMonoChip(c, cp, statusText)
		})

		if notice != "" {
			ui.Text(c, notice).FontSize(12).TextColor(cp.ink).Wrap().FillWidth()
		}
		if errMsg != "" {
			ui.Text(c, errMsg).FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
		}

		// 1. CEN01: Local-only vs Center mode toggle.
		ui.Row(c).Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
			if localOnly {
				ui.Text(c, i18n.T("delivery.p13.localOnly", "Local-only mode: no device registration, discovery, or local history upload.")).
					FontSize(12).TextColor(cp.muted).Wrap().Grow(1)
				if mgBtn(c.Key("p13-enable-center"), p, btnOpt{Label: i18n.T("delivery.p13.enableCenter", "Enable center"), V: btnOutline, Sm: true}).Clicked() {
					ctx, cancel := a.deliveryCtx()
					_ = a.p13SetLocalOnly(ctx, false)
					cancel()
				}
			} else {
				if mgBtn(c.Key("p13-switch-local"), p, btnOpt{Label: i18n.T("delivery.p13.useLocalOnly", "Use locally only"), V: btnOutline, Sm: true}).Clicked() {
					ctx, cancel := a.deliveryCtx()
					_ = a.p13SetLocalOnly(ctx, true)
					cancel()
				}
				if sess != nil {
					if mgBtn(c.Key("p13-sign-out"), p, btnOpt{Label: i18n.T("delivery.p13.signOut", "Sign out"), V: btnGhost, Sm: true}).Clicked() {
						ctx, cancel := a.deliveryCtx()
						a.p13SignOut(ctx)
						cancel()
					}
				}
			}
		})

		if localOnly {
			return
		}

		// 2. Center Gateways & CollabPanel Token Exchange (CEN01/CEN02/CEN05).
		cpDivider(c, cp)
		ui.Text(c, i18n.T("delivery.p13.gateways", "Center gateways (comma-separated for failover)")).
			FontSize(12).FontWeight(500).TextColor(cp.ink)
		artGInput(c.Key("p13-gateways"), p, &st.endpointsInput, "https://center-a.example, https://center-b.example", 32).FillWidth()
		if activeGW != "" {
			ui.Text(c, fmt.Sprintf("%s: %s · %s: %s",
				i18n.T("delivery.p13.activeGateway", "Active gateway"), activeGW,
				i18n.T("delivery.p13.lastSync", "Last sync"), firstNonEmptyUI(lastSync, "—"))).
				FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
		}

		if sess == nil {
			artGInput(c.Key("p13-panel-token"), p, &st.panelTokenInput, i18n.T("delivery.p13.panelTokenPlaceholder", "CollabPanel auth token for exchange"), 32).FillWidth()
			ui.Row(c).Gap(8).Wrap().Children(func() {
				if mgBtn(c.Key("p13-login"), p, btnOpt{Label: i18n.T("delivery.p13.signIn", "Sign in via CollabPanel"), V: btnPrimary, Sm: true}).Clicked() {
					if err := a.p13ConfigureEndpoints(st.endpointsInput); err == nil {
						ctx, cancel := a.deliveryCtx()
						_, _ = a.p13LoginExchange(ctx, st.panelTokenInput, "")
						cancel()
					}
				}
			})
			return
		}

		// Verified session summary (CEN02).
		ui.Text(c, fmt.Sprintf("%s: %s · ID: %s · %s: %s · epoch %d",
			i18n.T("delivery.p13.instance", "Instance"), sess.InstanceID,
			sess.UserID,
			i18n.T("delivery.p13.device", "Device"), sess.DeviceID,
			sess.MemberEpoch)).FontSize(12).TextColor(cp.ink).Wrap().FillWidth()

		// 3. Explicit Gitea Binding & Same-Name Disambiguation (CEN02).
		cpDivider(c, cp)
		ui.Text(c, i18n.T("delivery.p13.giteaBinding", "Verified Gitea binding (never guessed from username or ID)")).
			FontSize(12).FontWeight(500).TextColor(cp.ink)
		if sameNameWarn != "" {
			ui.Text(c, sameNameWarn).FontSize(12).TextColor(cp.ink).Wrap().FillWidth()
		}
		if bound != nil {
			ui.Text(c, fmt.Sprintf("Panel %s (%s) ↔ Gitea %s (%s / %s)",
				bound.PanelInstance, bound.PanelUserID,
				firstNonEmptyUI(bound.GiteaInstance, "—"),
				firstNonEmptyUI(bound.GiteaUserID, "—"),
				firstNonEmptyUI(bound.GiteaUsername, "—"))).FontSize(12).TextColor(cp.muted).Wrap().FillWidth()
			if mgBtn(c.Key("p13-unbind"), p, btnOpt{Label: i18n.T("delivery.p13.unbind", "Unbind identity"), V: btnOutline, Sm: true}).Clicked() {
				ctx, cancel := a.deliveryCtx()
				_ = a.p13UnbindIdentity(ctx)
				cancel()
			}
		} else {
			// CEN02: Never accept a client checkbox as Gitea identity verification.
			// Keep Gitea binding explicitly blocked until a server-issued Gitea proof is integrated;
			// group chat and non-code collaboration remain available without Gitea.
			ui.Text(c, i18n.T("delivery.p13.giteaServerProofRequired", "Gitea binding requires server-side Gitea identity proof (disabled offline; group chat and non-code work stay available without Gitea).")).
				FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
		}

		// 4. Device Directory, Opt-In Discoverability, Group Discovery, Heartbeat & Single-Device Revoke (CEN02/CEN04).
		cpDivider(c, cp)
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Wrap().Children(func() {
			ui.Text(c, fmt.Sprintf("%s (%d)", i18n.T("delivery.p13.devices", "Devices"), len(devices))).
				FontSize(12).FontWeight(500).TextColor(cp.ink).Grow(1)
			if mgBtn(c.Key("p13-heartbeat"), p, btnOpt{Label: i18n.T("delivery.p13.heartbeat", "Heartbeat"), V: btnGhost, Sm: true}).Clicked() {
				ctx, cancel := a.deliveryCtx()
				_ = a.p13HeartbeatOnce(ctx)
				_ = a.p13RefreshDevices(ctx)
				cancel()
			}
			if mgBtn(c.Key("p13-refresh-devices"), p, btnOpt{Label: i18n.T("delivery.p13.refresh", "Refresh"), V: btnGhost, Sm: true}).Clicked() {
				ctx, cancel := a.deliveryCtx()
				_ = a.p13RefreshDevices(ctx)
				cancel()
			}
		})
		if sCheckbox(c.Key("p13-discoverable"), p, i18n.T("delivery.p13.discoverableOptIn", "Allow active group members to discover this device"), discoverable, false) {
			ctx, cancel := a.deliveryCtx()
			_ = a.p13SetDiscoverability(ctx, !discoverable)
			cancel()
		}
		if activeGroup != "" {
			if mgBtn(c.Key("p13-discover-group"), p, btnOpt{Label: i18n.T("delivery.p13.discoverGroupDevices", "Discover group devices"), V: btnOutline, Sm: true}).Clicked() {
				ctx, cancel := a.deliveryCtx()
				_, _ = a.p13DiscoverGroupDevices(ctx, activeGroup)
				cancel()
			}
		}
		if discoveredGroup != "" && len(discoveredDevs) > 0 {
			for _, dd := range discoveredDevs {
				ui.Text(c, fmt.Sprintf("%s · %s / %s · %s",
					discoveredGroup, dd.UserID, dd.DeviceID, firstNonEmptyUI(dd.LastSeenAt, "—"))).
					FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
			}
		}
		for _, dev := range devices {
			d := dev
			ui.Row(c.Key("p13-dev-"+d.ID)).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Text(c, fmt.Sprintf("%s · %s · epoch %d · %s",
					d.ID, p13PresenceLabel(d.Presence), d.Epoch, firstNonEmptyUI(d.LastSeen, "—"))).
					FontSize(11).TextColor(cp.muted).Grow(1).Wrap()
				if !d.Revoked {
					if mgBtn(c.Key("p13-dev-revoke-"+d.ID), p, btnOpt{Label: i18n.T("delivery.p13.revokeDevice", "Revoke"), V: btnDanger, Sm: true}).Clicked() {
						ctx, cancel := a.deliveryCtx()
						_ = a.p13RevokeDevice(ctx, d.ID)
						cancel()
					}
				}
			})
		}

		// 5. Device-Targeted Invites (CEN03).
		cpDivider(c, cp)
		ui.Text(c, i18n.T("delivery.p13.invites", "Device-targeted group invites (no auto-bot join)")).
			FontSize(12).FontWeight(500).TextColor(cp.ink)
		artGInput(c.Key("p13-inv-group"), p, &st.inviteGroupInput, i18n.T("delivery.p13.groupId", "Group ID"), 30).FillWidth()
		artGInput(c.Key("p13-inv-user"), p, &st.inviteUserInput, i18n.T("delivery.p13.inviteeUser", "Invitee user ID"), 30).FillWidth()
		artGInput(c.Key("p13-inv-dev"), p, &st.inviteDeviceInput, i18n.T("delivery.p13.inviteeDevice", "Target device ID"), 30).FillWidth()
		ui.Row(c).Gap(8).Wrap().Children(func() {
			if mgBtn(c.Key("p13-inv-create"), p, btnOpt{Label: i18n.T("delivery.p13.createInvite", "Create invite"), V: btnOutline, Sm: true}).Clicked() {
				ctx, cancel := a.deliveryCtx()
				_, _ = a.p13CreateInvite(ctx, st.inviteGroupInput, st.inviteUserInput, st.inviteDeviceInput)
				cancel()
			}
		})
		artGInput(c.Key("p13-inv-id"), p, &st.inviteActionIDInput, i18n.T("delivery.p13.inviteId", "Invite ID"), 30).FillWidth()
		ui.Row(c).Gap(8).Wrap().Children(func() {
			if mgBtn(c.Key("p13-inv-accept"), p, btnOpt{Label: i18n.T("delivery.p13.acceptInvite", "Accept"), V: btnPrimary, Sm: true}).Clicked() {
				ctx, cancel := a.deliveryCtx()
				_, _ = a.p13AcceptInvite(ctx, st.inviteActionIDInput)
				cancel()
			}
			if mgBtn(c.Key("p13-inv-reject"), p, btnOpt{Label: i18n.T("delivery.p13.rejectInvite", "Reject"), V: btnOutline, Sm: true}).Clicked() {
				ctx, cancel := a.deliveryCtx()
				_ = a.p13RejectInvite(ctx, st.inviteActionIDInput)
				cancel()
			}
			if mgBtn(c.Key("p13-inv-revoke"), p, btnOpt{Label: i18n.T("delivery.p13.revokeInvite", "Revoke invite"), V: btnDanger, Sm: true}).Clicked() {
				ctx, cancel := a.deliveryCtx()
				_ = a.p13RevokeInvite(ctx, st.inviteActionIDInput)
				cancel()
			}
		})
		for _, inv := range invites {
			ui.Text(c, fmt.Sprintf("%s · %s → %s (%s) · %s",
				inv.InviteID, inv.GroupID, inv.InviteeUserID, inv.InviteeDevID, inv.Status)).
				FontSize(11).TextColor(cp.muted).Wrap().FillWidth()
		}

		// 6. Center Group Messaging, Catch-Up, Delivery/Read Receipts, Recall & Member Removal (CEN05–CEN07).
		cpDivider(c, cp)
		ui.Text(c, i18n.T("delivery.p13.groupMessages", "Center group messages & offline catch-up")).
			FontSize(12).FontWeight(500).TextColor(cp.ink)
		artGInput(c.Key("p13-active-group"), p, &st.activeGroupInput, i18n.T("delivery.p13.groupId", "Group ID"), 30).FillWidth()
		artGInput(c.Key("p13-compose"), p, &st.composeInput, i18n.T("delivery.p13.messagePlaceholder", "Message body"), 30).FillWidth()
		ui.Row(c).Gap(8).Wrap().Children(func() {
			if mgBtn(c.Key("p13-send-msg"), p, btnOpt{Label: i18n.T("delivery.p13.sendMessage", "Send"), V: btnPrimary, Sm: true}).Clicked() {
				body := st.composeInput
				st.composeInput = ""
				ctx, cancel := a.deliveryCtx()
				_, _ = a.p13SendMessage(ctx, st.activeGroupInput, "", body)
				cancel()
			}
			if mgBtn(c.Key("p13-catchup"), p, btnOpt{Label: i18n.T("delivery.p13.catchUp", "Catch up"), V: btnOutline, Sm: true}).Clicked() {
				ctx, cancel := a.deliveryCtx()
				_, _ = a.p13CatchUp(ctx, st.activeGroupInput)
				cancel()
			}
		})
		if activeGroup != "" {
			ui.Text(c, fmt.Sprintf("visible>=%d · delivered=%d · read=%d", visibleFrom, deliveredSeq, readSeq)).
				FontSize(11).TextColor(cp.muted)
		}
		for _, m := range timelineMsgs {
			msg := m
			ui.Row(c.Key(fmt.Sprintf("p13-msg-%s-%d-%s", activeGroup, msg.Seq, msg.ClientMsgID))).
				FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
				bodyText := msg.Body
				if msg.Revoked {
					bodyText = i18n.T("delivery.p13.msgRecalledBody", "[Message recalled]")
				}
				ui.Text(c, fmt.Sprintf("#%d [%s] %s: %s",
					msg.Seq, p13MsgStateLabel(msg.DeliveryState), msg.SenderUser, bodyText)).
					FontSize(11).TextColor(cp.ink).Grow(1).Wrap()
				if msg.Seq > 0 && !msg.Revoked {
					// CEN05-06: Recipients acknowledge their own receipt cursor; senders query
					// authoritative receiver-side receipts via GET /v1/messages/receipts (never self-report).
					if msg.SenderUser != sess.UserID {
						if mgBtn(c.Key(fmt.Sprintf("p13-msg-deliv-%d", msg.Seq)), p, btnOpt{Label: i18n.T("delivery.p13.markDelivered", "Delivered"), V: btnGhost, Sm: true}).Clicked() {
							ctx, cancel := a.deliveryCtx()
							_ = a.p13MarkDelivered(ctx, activeGroup, msg.Seq)
							cancel()
						}
						if mgBtn(c.Key(fmt.Sprintf("p13-msg-read-%d", msg.Seq)), p, btnOpt{Label: i18n.T("delivery.p13.markRead", "Read"), V: btnGhost, Sm: true}).Clicked() {
							ctx, cancel := a.deliveryCtx()
							_ = a.p13MarkRead(ctx, activeGroup, msg.Seq)
							cancel()
						}
					}
					if msg.SenderUser == sess.UserID {
						if rcpts := peerReceipts[msg.Seq]; len(rcpts) > 0 {
							var dCnt, rCnt int
							for _, rc := range rcpts {
								if rc.Delivered {
									dCnt++
								}
								if rc.Read {
									rCnt++
								}
							}
							ui.Text(c, fmt.Sprintf("peer D:%d R:%d", dCnt, rCnt)).FontSize(10).TextColor(cp.muted)
						}
						if mgBtn(c.Key(fmt.Sprintf("p13-msg-rcpts-%d", msg.Seq)), p, btnOpt{Label: i18n.T("delivery.p13.peerReceipts", "Receipts"), V: btnGhost, Sm: true}).Clicked() {
							ctx, cancel := a.deliveryCtx()
							_, _ = a.p13RefreshMessageReceipts(ctx, activeGroup, msg.Seq)
							cancel()
						}
						if mgBtn(c.Key(fmt.Sprintf("p13-msg-recall-%d", msg.Seq)), p, btnOpt{Label: i18n.T("delivery.p13.recall", "Recall"), V: btnDanger, Sm: true}).Clicked() {
							ctx, cancel := a.deliveryCtx()
							_ = a.p13RevokeMessage(ctx, activeGroup, msg.Seq)
							cancel()
						}
					}
				}
			})
		}

		artGInput(c.Key("p13-rm-member"), p, &st.removeMemberUserInput, i18n.T("delivery.p13.removeMemberPlaceholder", "Member user ID to remove"), 30).FillWidth()
		if mgBtn(c.Key("p13-rm-member-btn"), p, btnOpt{Label: i18n.T("delivery.p13.removeMember", "Remove member"), V: btnDanger, Sm: true}).Clicked() {
			ctx, cancel := a.deliveryCtx()
			_ = a.p13RemoveMember(ctx, st.activeGroupInput, st.removeMemberUserInput)
			cancel()
		}
	})
}

package app

import (
	"strings"

	"github.com/egoist/mygo/ui"
)

func (v centerControls) messageMenus(a *App, t centerTeam, message centerMessage, seq string, hasAvatar bool) botIMRowMenus {
	c, s := v.c, v.s
	var menus botIMRowMenus
	if !message.Retracted {
		menus.body = func(m *ui.Menu) {
			if message.Text != "" && m.Item(centerL("copyMessageText", "Copy message text")).Chosen() {
				c.WriteClipboard(message.Text)
			}
			if a.centerCurrent(s, t) {
				if message.Seq > t.Start && m.Item(centerL("quoteMessage", "Quote message")).Chosen() {
					a.addCenterRefs(s, t, centerRef{Kind: "message", Project: s.project, ID: seq})
				}
				if message.BotAuthor != nil {
					if m.Item(centerL("mentionSender", "Mention sender")).Chosen() {
						a.addCenterRefs(s, t, *message.BotAuthor)
					}
				} else if sender, ok := v.messageSender(t, message.Device); ok && m.Item(centerL("mentionSender", "Mention sender")).Chosen() {
					a.addCenterRefs(s, t, sender)
				}
			}
			if message.Device == s.view.Device && message.CanRetract {
				if m.Item(centerL("retract", "Withdraw message")).Disabled(!s.connected || s.foregroundBusy() || s.pending != nil).Chosen() {
					s.ui.confirm = "retract-" + seq
				}
			}
			if botIMSelected(c) {
				m.EditItems()
			}
		}
	}
	if hasAvatar && message.BotAuthor != nil {
		menus.avatar = func(m *ui.Menu) {
			if a.centerCurrent(s, t) && m.Item(centerL("mentionSender", "Mention sender")).Chosen() {
				a.addCenterRefs(s, t, *message.BotAuthor)
			}
		}
	} else if hasAvatar && message.Device != "" {
		if sender, ok := v.messageSender(t, message.Device); ok {
			menus.avatar = func(m *ui.Menu) {
				if a.centerCurrent(s, t) {
					if m.Item(centerL("memberProfile", "Member information")).Chosen() {
						a.openCenterDetail(s, t, sender)
					}
					if m.Item(centerL("mentionMember", "Mention member")).Chosen() {
						a.addCenterRefs(s, t, sender)
					}
				}
				if m.Item(centerL("copyVisibleDeviceID", "Copy visible device ID")).Chosen() {
					id := sender.Device
					if v.devices[id].Name != "" {
						id = cpShortID(id)
					}
					c.WriteClipboard(id)
				}
			}
		}
	}
	return menus
}

func (v centerControls) messageSender(t centerTeam, device string) (centerRef, bool) {
	for _, m := range t.Members {
		if m.Device == device && m.User != "" {
			return centerRef{Kind: "member", Project: v.s.project, ID: m.User, Device: m.Device, Title: "@" + v.device(m.Device)}, true
		}
	}
	return centerRef{}, false
}

// memberInfo describes only the authorized team seat in the current snapshot.
func (r centerReader) memberInfo(ref centerRef) string {
	if ref.Kind != "member" || ref.Project != r.home {
		return ""
	}
	for _, m := range r.team.Members {
		if m.Device != ref.Device || m.User != ref.ID {
			continue
		}
		role := centerL("refMember", "Member")
		if m.Device == r.team.Owner {
			role = centerL("owner", "Owner")
		}
		device := centerL("deviceID", "Device {{id}}", "id", m.Device)
		status := centerL("stateUnknown", "Status unknown")
		for _, d := range r.view.Devices {
			if d.Device != m.Device || d.User != m.User {
				continue
			}
			if d.Name != "" {
				device = d.Name + " · " + cpShortID(d.Device)
			}
			status = centerL("deviceOffline", "Offline")
			if d.Online && d.Until.After(r.view.Now) {
				status = centerL("deviceOnline", "Online")
			}
			break
		}
		account := centerL("account", "Account {{id}}", "id", cpShortID(m.User))
		if m.UserName != "" {
			account = m.UserName + " · " + account
		}
		return strings.Join([]string{device, account, role, status}, "\n")
	}
	return ""
}

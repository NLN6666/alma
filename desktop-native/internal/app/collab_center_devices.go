package app

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (v centerControls) header(identity, gitea string) {
	c, p, s := v.c, v.p, v.s
	ui.Row(c.Key("summary")).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
		ui.Icon(c, cpIcUsers).Size(19, 19).TextColor(p.Foreground)
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			centerHeading(c, p, centerL("title", "Project teams"))
			account, _, _ := strings.Cut(identity, " · ")
			if !s.view.Now.IsZero() {
				account += "  ·  " + centerL("lastSync", "Last synced: {{at}}", "at", centerTime(s.view.Now))
			}
			d6Xs(c, p, account).MaxLines(1).Ellipsis("…")
		})
		if mgBtn(c.Key("details"), p, btnOpt{V: btnGhost, Sm: true, Icon: luInfo, IconOnly: true, Label: centerL("details", "Account details")}).Clicked() {
			s.ui.details = !s.ui.details
		}
		if s.view.Device != "" && mgBtn(c.Key("refresh"), p, btnOpt{V: btnGhost, Sm: true, Icon: bpIRefreshCw, IconOnly: true, Label: centerL("refresh", "Refresh center"), Disabled: s.foregroundBusy() || s.pending != nil}).Clicked() {
			v.do(centerCommand{Op: "pulse"})
		}
	})
	if s.ui.details || s.view.Device == "" {
		ui.Column(c.Key("identity")).FillWidth().Gap(4).Children(func() {
			centerHint(c, p, identity)
			centerHint(c, p, gitea)
			if s.view.AlmaID != "" {
				centerHint(c, p, centerL("almaID", "Bound Alma identity: {{id}}", "id", s.view.AlmaID))
			}
		})
	}
}

func (v centerControls) tabs() {
	c, p, s := v.c, v.p, v.s
	ui.Row(c.Key("center-tabs")).FillWidth().Gap(3).Padding(3).Radius(8).Background(p.Muted).Children(func() {
		for _, tab := range []struct{ id, title string }{{"teams", centerL("teams", "Teams")}, {"devices", centerL("devices", "Devices")}, {"invites", centerL("invitations", "Invitations")}, {"migration", centerL("migration", "Migration")}} {
			b := ui.ButtonBase(c.Key(tab.id)).Grow(1).MinWidth(0).Height(29).Radius(6).Label(tab.title).AlignItems(ui.Center).Justify(ui.Center).Gap(4)
			fg := p.MutedForeground
			if tab.id == s.ui.tab {
				b.Background(p.Card)
				fg = p.Foreground
			} else if b.Hovered() {
				fg = p.Foreground
			}
			b.Children(func() {
				ui.Text(c, tab.title).FontSize(13).TextColor(fg).FontWeight(550).MaxLines(1).Ellipsis("…")
				if tab.id == "invites" && len(s.view.Invites) > 0 {
					ui.Text(c, strconv.Itoa(len(s.view.Invites))).FontSize(12).FontWeight(600).TextColor(p.Foreground)
				}
			})
			if b.Clicked() {
				s.ui.tab, s.ui.confirm = tab.id, ""
			}
		}
	})
}

func (v centerControls) discoverySwitch(key string, listed, disabled bool, toggle func()) {
	label := centerL("hidden", "Discovery off")
	if listed {
		label = centerL("listed", "Discovery on")
	}
	b := ui.ButtonBase(v.c.Key(key)).Label(label).Tooltip(label).Disabled(disabled).Shrink(0)
	switchIn(v.c, v.p, b, listed)
	if b.Clicked() && !disabled {
		toggle()
	}
}

func (v centerControls) visibilityToggle(key string, listed, disabled bool, toggle func()) {
	ui.Row(v.c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
		ui.Column(v.c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			d6Sm(v.c, v.p, centerL("discoverable", "Device discovery"))
			centerHint(v.c, v.p, centerL("visibilityHelp", "Discovery lets eligible project members find and invite this device. It does not grant access to a team."))
		})
		v.discoverySwitch(key, listed, disabled, toggle)
	})
}

func (v centerControls) presence(online bool) string {
	if !v.s.connected {
		return centerL("stateUnknown", "Status unknown")
	}
	if online {
		return centerL("deviceOnline", "Online")
	}
	return centerL("deviceOffline", "Offline")
}

func (v centerControls) presenceLabel(online bool) {
	color := v.p.MutedForeground
	if online && v.s.connected {
		color = cvCrewGreen(v.p)
	}
	ui.Row(v.c).Gap(6).Shrink(0).AlignItems(ui.Center).Children(func() {
		ui.Box(v.c).Size(6, 6).Radius(3).Background(color)
		ui.Text(v.c, v.presence(online)).FontSize(12).TextColor(color)
	})
}

func (v centerControls) deviceDirectory() {
	c, p, s := v.c, v.p, v.s
	ui.Row(c.Key("self")).FillWidth().Gap(12).AlignItems(ui.Center).Padding(6, 0).Children(func() {
		ui.Box(c).Size(36, 36).Radius(10).Background(p.Muted).AlignItems(ui.Center).Justify(ui.Center).Children(func() { ui.Icon(c, cpIcMonitor).Size(19, 19).TextColor(p.Foreground) })
		ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
			ui.Text(c, v.device(s.view.Device)).TextColor(p.Foreground).FontSize(14).FontWeight(600).MaxLines(1).Ellipsis("…").Tooltip(v.device(s.view.Device))
			d6Xs(c, p, centerL("thisDevice", "This device")+"  ·  "+centerL("discoverable", "Device discovery")).Wrap()
		})
		v.discoverySwitch("discoverable", s.discoverable, s.foregroundBusy() || s.pending != nil || !s.connected, func() { v.do(centerCommand{Op: "visibility", Discoverable: !s.discoverable}) })
	})
	if s.discoverable {
		d6Xs(c, p, centerL("localHelp", "Project members can find and invite this device.")).Wrap().FillWidth()
	}
	centerDivider(c, p, "devices-divider")
	var order []string
	grouped := make(map[string][]centerDevice)
	for _, device := range s.view.Devices {
		if device.Device == s.view.Device {
			continue
		}
		if _, ok := grouped[device.User]; !ok {
			order = append(order, device.User)
		}
		grouped[device.User] = append(grouped[device.User], device)
	}
	if s.ui.expanded == nil {
		s.ui.expanded = make(map[string]bool)
	}
	ui.Column(c.Key("directory")).FillWidth().Gap(4).Children(func() {
		centerHeading(c, p, centerL("deviceDirectory", "Device directory"))
		d6Xs(c, p, centerL("directoryHelp", "Only devices you are allowed to discover are listed. Each device needs its own team invitation.")).Wrap().FillWidth()
		for _, id := range order {
			v.accountDevices(id, grouped[id])
		}
	})
	centerDivider(c, p, "security-divider")
	b := ui.ButtonBase(c.Key("security")).FillWidth().AlignItems(ui.Center).Gap(9).Padding(4, 0).Label(centerL("security", "Device and account security"))
	b.Children(func() {
		ui.Icon(c, cpIcShield).Size(16, 16).TextColor(p.MutedForeground)
		ui.Text(c, centerL("security", "Device and account security")).Grow(1).MinWidth(0).FontSize(13).TextColor(p.Foreground).Wrap()
		centerChevron(c, p, s.ui.security)
	})
	if b.Clicked() {
		s.ui.security = !s.ui.security
		s.ui.confirm = ""
	}
	if s.ui.security {
		ui.Row(c.Key("access")).FillWidth().Wrap().Gap(6).Children(func() {
			if v.button("offline", centerL("disconnect", "Disconnect this device"), btnOutline, false) {
				v.do(centerCommand{Op: "offline"})
			}
			v.revokeDevice(s.view.Device)
			v.confirm("revoke-all", centerL("revokeAll", "Revoke my devices in this project"), centerL("revokeAllHelp", "All devices for this account lose center access and team memberships in this project."), centerCommand{Op: "revokeAll"})
			v.logoutAll()
		})
	}
}

func centerChevron(c *ui.Context, p *theme.Palette, expanded bool) {
	icon := luChevronRight
	if expanded {
		icon = luChevronDown
	}
	ui.Icon(c, icon).Size(14, 14).TextColor(p.MutedForeground).Shrink(0)
}

func (v centerControls) revokeDevice(id string) {
	v.confirm("revoke-"+id, centerL("revoke", "Revoke device"), centerL("revokeHelp", "This device loses center access and its team memberships in this project."), centerCommand{Op: "revoke", Target: id})
}

func (v centerControls) accountDevices(id string, devices []centerDevice) {
	c, p, s := v.c, v.p, v.s
	expanded := s.ui.expanded[id]
	online := false
	for _, d := range devices {
		if d.Online && d.Until.After(s.view.Now) {
			online = true
			break
		}
	}
	name := v.account(id)
	b := ui.ButtonBase(c.Key("account-"+id)).Label(name).AlignItems(ui.Center).FillWidth().Gap(10).Padding(8, 6).Radius(7)
	if b.Hovered() {
		b.Background(p.Muted)
	}
	b.Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, name).FontWeight(550).FontSize(14).TextColor(p.Foreground).MaxLines(1).Ellipsis("…").Tooltip(name)
			d6Xs(c, p, centerL("deviceCount", "Devices: {{count}}", "count", len(devices)))
		})
		v.presenceLabel(online)
		centerChevron(c, p, expanded)
	})
	if b.Clicked() {
		s.ui.expanded[id] = !expanded
		s.ui.confirm = ""
	}
	if !expanded {
		return
	}
	for _, d := range devices {
		ui.Row(c.Key("device-"+d.Device)).FillWidth().Padding(7, 12).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Icon(c, cpIcMonitor).Size(14, 14).TextColor(p.MutedForeground)
			ui.Text(c, v.device(d.Device)).Grow(1).MinWidth(0).FontSize(13).TextColor(p.Foreground).Wrap()
			v.presenceLabel(d.Online && d.Until.After(s.view.Now))
		})
		if id == s.view.User {
			ui.Row(c.Key("action-" + d.Device)).FillWidth().Wrap().Gap(6).Justify(ui.End).Children(func() { v.revokeDevice(d.Device) })
		}
	}
}

package app

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

const centerHistoryPage = 50

var centerFileID = regexp.MustCompile("^" + collabID + "$")

type centerUI struct {
	tab, deviceName, teamName, inviteDevice string
	team, generation                        string
	confirm                                 string
	migrationRequest, migrationSeat         string
	page                                    int
	pageAfter                               int64
	newTeam, inviteHistory, listed          bool
	list                                    *ui.ListState
	listPage                                int
	manage                                  bool
	initialized                             bool
	expanded                                map[string]bool
}

type centerSeat struct{ team, generation string }
type centerDraft struct {
	text, attachment string
	showFile         bool
}

func (s *centerState) draft(t centerTeam) *centerDraft {
	key := centerSeat{t.ID, t.Generation}
	if s.drafts == nil {
		s.drafts = make(map[centerSeat]*centerDraft)
	}
	if s.drafts[key] == nil {
		s.drafts[key] = &centerDraft{}
	}
	return s.drafts[key]
}

func (s *centerState) pruneDrafts(v centerView) {
	for key := range s.drafts {
		if t, ok := v.team(key.team); !ok || t.Generation != key.generation {
			delete(s.drafts, key)
		}
	}
}

func (s *centerState) centerConfirmed(q centerCommand) {
	u := &s.ui
	switch q.Op {
	case "create":
		u.teamName, u.newTeam = "", false
	case "invite":
		u.inviteDevice, u.inviteHistory = "", false
	case "send":
		// Keep an edited draft, including changes made while resolving a lost reply.
		d := s.drafts[centerSeat{q.Team, q.Generation}]
		if d != nil && q.Text == strings.TrimSpace(d.text) && q.Attachment == strings.TrimSpace(d.attachment) {
			*d = centerDraft{}
		}
	}
}

func centerL(key, fallback string, args ...any) string {
	return i18n.T("center."+key, fallback, args...)
}

func (a *App) centerViewUI(c *ui.Context, p *theme.Palette, project string) {
	s := a.centerFor(project)
	if s == nil {
		return
	}
	session := a.collab.native.session
	account := session.UserName
	if account == "" {
		account = session.Session.UserID
	}
	identity := account + " · " + strings.TrimSuffix(session.Base, "/") + " · " + session.Session.UserID
	gitea := centerL("giteaUnlinked", "No verified Gitea account. You can still use teams you have access to.")
	if session.Gitea.Linked && session.Gitea.UserName != nil {
		gitea = centerL("giteaLinked", "Verified Gitea account: {{name}}", "name", *session.Gitea.UserName)
	}
	names := map[string]string{session.Session.UserID: account}
	if proj := a.collab.native.ws.syncState.Projection; proj != nil && proj.ProjectID == project {
		for _, m := range proj.AssignableMembers {
			if m.UserName != "" {
				names[m.UserID] = m.UserName
			}
		}
	}
	renderCenter(c, p, s, identity, gitea, names, func(q centerCommand) {
		if q.Op == "chat" {
			a.openCenterChat(s, q.Team)
			return
		}
		a.centerDo(s, q)
	})
}

type centerSettingsUI struct{ project string }

func (a *App) centerSettings(c *ui.Context, p *theme.Palette) {
	if webBuild {
		return
	}
	selection := pageState[centerSettingsUI](&a.sw, "center-settings")
	native := &a.collab.native
	ui.Column(c.Key("center-settings")).FillWidth().Gap(10).Children(func() {
		if native.session == nil || native.session.Session.MustChangePassword {
			if native.session == nil {
				centerHint(c, p, centerL("local", "Local only. Sign in to CollabPanel to connect a device. Your private chats stay local."))
			} else {
				centerHint(c, p, centerL("passwordRequired", "Change your CollabPanel password before connecting a device."))
			}
			if centerButton(c, p, "panel", centerL("openPanel", "Open CollabPanel"), btnOutline, false) {
				a.collab.shown = true
			}
			return
		}
		options := []selOpt{{value: "", label: centerL("selectProject", "Choose a project")}}
		found := false
		for _, row := range native.projects {
			if row.ArchivedAt != nil {
				continue
			}
			options = append(options, selOpt{value: row.ProjectID, label: row.Name})
			found = found || selection.project == row.ProjectID
		}
		if !found {
			selection.project = ""
		}
		if len(options) == 1 {
			if native.projectsErr != "" {
				centerHint(c, p, centerL("projectsUnavailable", "Could not load projects. Open CollabPanel to check the connection."))
				return
			}
			centerHint(c, p, centerL("noProjects", "No active CollabPanel projects are available."))
			return
		}
		if key, ok := a.sw.sSelect(c, p, "center-project", selection.project, options); ok {
			selection.project = key
		}
		if selection.project != "" {
			a.centerViewUI(c, p, selection.project)
		}
	})
}

type centerControls struct {
	c       *ui.Context
	p       *theme.Palette
	s       *centerState
	do      func(centerCommand)
	names   map[string]string
	devices map[string]centerDevice
}

func centerHint(c *ui.Context, p *theme.Palette, label string) {
	ui.Text(c, label).FontSize(13).Wrap().FillWidth().TextColor(p.MutedForeground)
}

func centerHeading(c *ui.Context, p *theme.Palette, label string) {
	ui.Text(c, label).FontSize(15).FontWeight(650).Wrap().FillWidth().TextColor(p.Foreground)
}

func centerButton(c *ui.Context, p *theme.Palette, key, label string, variant btnVariant, disabled bool) bool {
	return mgBtn(c.Key(key), p, btnOpt{Label: label, V: variant, Sm: true, Disabled: disabled}).Clicked()
}

func renderCenter(c *ui.Context, p *theme.Palette, s *centerState, identity, gitea string, names map[string]string, dispatch func(centerCommand)) {
	v := centerControls{c: c, p: p, s: s, do: dispatch, names: names, devices: make(map[string]centerDevice, len(s.view.Devices))}
	for _, d := range s.view.Devices {
		v.devices[d.Device] = d
	}
	u := &s.ui
	ui.Column(c.Key("center-"+s.project)).Padding(18).FillWidth().MinWidth(0).Gap(12).Radius(12).Border(1, p.Border).Background(p.Card).Children(func() {
		centerHeading(c, p, centerL("title", "Project teams"))
		centerHint(c, p, identity)
		centerHint(c, p, gitea)
		if s.view.AlmaID != "" {
			centerHint(c, p, centerL("almaID", "Bound Alma identity: {{id}}", "id", s.view.AlmaID))
		}
		if s.status != "" {
			ui.Text(c, s.status).FontSize(13).Wrap().FillWidth().TextColor(p.Foreground)
		}
		if !s.view.Now.IsZero() {
			centerHint(c, p, centerL("lastSync", "Last synced: {{at}}", "at", centerTime(s.view.Now)))
		}
		if s.pending != nil {
			centerHint(c, p, centerL("pending", "The center has not confirmed this action. No delivery or membership change is assumed."))
			if centerButton(c, p, "retry", centerL("retry", "Retry the same request"), btnOutline, s.busy) {
				dispatch(centerCommand{Op: "retry"})
			}
		}
		if s.view.Device == "" {
			v.binding()
			return
		}
		if u.tab == "" {
			u.tab = "teams"
		}
		ui.Row(c.Key("center-tabs")).FillWidth().Wrap().Gap(7).Children(func() {
			for _, tab := range []struct{ id, title string }{
				{"teams", centerL("teams", "Teams")},
				{"devices", centerL("devices", "Devices")},
				{"invites", centerL("invitations", "Invitations")},
				{"migration", centerL("migration", "Migration")},
			} {
				style := btnOutline
				if tab.id == u.tab {
					style = btnPrimary
				}
				if centerButton(c, p, "center-tab-"+tab.id, tab.title, style, false) {
					u.tab, u.confirm = tab.id, ""
				}
			}
			if centerButton(c, p, "refresh", centerL("refresh", "Refresh center"), btnGhost, s.busy || s.pending != nil) {
				dispatch(centerCommand{Op: "pulse"})
			}
		})
		switch u.tab {
		case "devices":
			v.deviceDirectory()
		case "invites":
			v.invitations()
		case "migration":
			v.migrations()
		default:
			v.teams()
		}
	})
}

func centerTime(at time.Time) string { return at.Local().Format("2006-01-02 15:04") }

func (v centerControls) button(key, label string, variant btnVariant, disabled bool) bool {
	return centerButton(v.c, v.p, key, label, variant, disabled || v.s.busy || v.s.pending != nil || !v.s.connected)
}

func (v centerControls) confirm(key, label, detail string, q centerCommand) {
	u := &v.s.ui
	if u.confirm != key {
		if centerButton(v.c, v.p, key, label, btnOutline, v.s.busy || v.s.pending != nil || (!v.s.connected && q.Op != "logoutAll")) {
			u.confirm = key
		}
		return
	}
	centerHint(v.c, v.p, detail)
	if centerButton(v.c, v.p, key+"-confirm", centerL("confirm", "Confirm"), btnDestructive, v.s.busy || v.s.pending != nil || (!v.s.connected && q.Op != "logoutAll")) {
		u.confirm = ""
		v.do(q)
	}
	if centerButton(v.c, v.p, key+"-cancel", centerL("cancel", "Cancel"), btnGhost, false) {
		u.confirm = ""
	}
}

func (v centerControls) binding() {
	c, p, s := v.c, v.p, v.s
	u := &s.ui
	if s.busy && !s.bound && s.pending == nil {
		centerHint(c, p, centerL("checking", "Checking the saved device profile…"))
		return
	}
	centerHint(c, p, centerL("bindHelp", "Connect this device to the project using your CollabPanel account. This does not upload private chats, join a team, or grant permission to run tools."))
	if !u.initialized {
		u.deviceName, u.initialized = s.name, true
	}
	device := centerL("deviceName", "Device name")
	g5Input(c.Key("device-name"), p, &u.deviceName, device).Label(device).FillWidth()
	if !s.bound {
		v.visibilityToggle("discoverable-draft", u.listed, false, func() { u.listed = !u.listed })
	}
	name := strings.TrimSpace(u.deviceName)
	validName := centerTextLength(name) <= 64 && !strings.ContainsFunc(name, unicode.IsControl)
	if !validName {
		centerHint(c, p, centerL("deviceNameLimit", "Use no more than 64 characters and no control characters."))
	}
	label := centerL("bind", "Connect this device")
	if s.bound {
		label = centerL("reconnect", "Reconnect this device")
	}
	if centerButton(c, p, "register", label, btnPrimary, s.busy || s.pending != nil || name == "" || !validName) {
		listed := u.listed
		if s.bound {
			listed = s.discoverable
		}
		v.do(centerCommand{Op: "register", Name: name, Discoverable: listed})
	}
	if s.bound && centerButton(c, p, "forget", centerL("forget", "Forget local binding"), btnGhost, s.busy || s.pending != nil) {
		u.confirm = "forget"
	}
	if u.confirm == "forget" {
		centerHint(c, p, centerL("forgetDetail", "This clears the profile on this device. Revoke its access from another connected device if the center has not confirmed revocation."))
		if centerButton(c, p, "forget-confirm", centerL("confirm", "Confirm"), btnOutline, s.busy || s.pending != nil) {
			u.confirm = ""
			v.do(centerCommand{Op: "unbind"})
		}
		if centerButton(c, p, "forget-cancel", centerL("cancel", "Cancel"), btnGhost, false) {
			u.confirm = ""
		}
	}
	v.logoutAll()
}

func centerTextLength(text string) int {
	length := 0
	for _, r := range text {
		length++
		if r > '\uFFFF' {
			length++
		}
	}
	return length
}

func (v centerControls) logoutAll() {
	v.confirm("logout-all", centerL("logoutAll", "Sign out all CollabPanel sessions"), centerL("logoutAllHelp", "This signs out every session of this account on this CollabPanel instance, including other devices and browsers. It does not delete local chats."), centerCommand{Op: "logoutAll"})
}

func (v centerControls) visibilityToggle(key string, listed, disabled bool, toggle func()) {
	label := centerL("hidden", "Discovery off")
	if listed {
		label = centerL("listed", "Discovery on")
	}
	if centerButton(v.c, v.p, key, label, btnOutline, disabled) {
		toggle()
	}
	centerHint(v.c, v.p, centerL("visibilityHelp", "Discovery lets eligible project members find and invite this device. It does not grant access to a team."))
}

func (v centerControls) account(user string) string {
	if name := v.names[user]; name != "" {
		return name + " · " + cpShortID(user)
	}
	return centerL("account", "Account {{id}}", "id", cpShortID(user))
}

func (v centerControls) device(id string) string {
	if name := v.devices[id].Name; name != "" {
		return name + " · " + cpShortID(id)
	}
	return centerL("deviceID", "Device {{id}}", "id", id)
}

func (v centerControls) deviceDirectory() {
	c, p, s := v.c, v.p, v.s
	centerHeading(c, p, centerL("thisDevice", "This device"))
	centerHint(c, p, v.device(s.view.Device))
	v.visibilityToggle("discoverable", s.discoverable, s.busy || s.pending != nil || !s.connected, func() {
		v.do(centerCommand{Op: "visibility", Discoverable: !s.discoverable})
	})
	ui.Row(c).FillWidth().Wrap().Gap(8).Children(func() {
		if v.button("offline", centerL("disconnect", "Disconnect this device"), btnOutline, false) {
			v.do(centerCommand{Op: "offline"})
		}
	})
	v.confirm("revoke-all", centerL("revokeAll", "Revoke my devices in this project"), centerL("revokeAllHelp", "All devices for this account lose center access and team memberships in this project."), centerCommand{Op: "revokeAll"})
	v.logoutAll()
	centerHeading(c, p, centerL("deviceDirectory", "Device directory"))
	centerHint(c, p, centerL("directoryHelp", "Only devices you are allowed to discover are listed. Each device needs its own team invitation."))
	var order []string
	grouped := make(map[string][]centerDevice)
	for _, device := range s.view.Devices {
		if _, ok := grouped[device.User]; !ok {
			order = append(order, device.User)
		}
		grouped[device.User] = append(grouped[device.User], device)
	}
	if s.ui.expanded == nil {
		s.ui.expanded = make(map[string]bool)
	}
	for _, id := range order {
		centerDivider(c, p, "directory-"+id)
		expanded := s.ui.expanded[id]
		var sign string
		if expanded {
			sign = "− "
		} else {
			sign = "+ "
		}
		presence := centerL("stateUnknown", "Status unknown")
		if s.connected {
			presence = centerL("deviceOffline", "Offline")
			for _, d := range grouped[id] {
				if d.Online && d.Until.After(s.view.Now) {
					presence = centerL("deviceOnline", "Online")
					break
				}
			}
		}
		if centerButton(c, p, "account-"+id, sign+v.account(id)+" · "+presence, btnGhost, false) {
			s.ui.expanded[id] = !expanded
		}
		if !expanded {
			continue
		}
		for _, device := range grouped[id] {
			presence := centerL("stateUnknown", "Status unknown")
			if s.connected {
				presence = centerL("deviceOffline", "Offline")
				// Until uses the server clock. The heartbeat determines whether
				// this snapshot is current, not the workstation's wall clock.
				if device.Online && device.Until.After(s.view.Now) {
					presence = centerL("deviceOnline", "Online")
				}
			}
			centerHint(c, p, v.device(device.Device)+" · "+presence)
			if device.User == s.view.User {
				v.confirm("revoke-"+device.Device, centerL("revoke", "Revoke device"), centerL("revokeHelp", "This device loses center access and its team memberships in this project."), centerCommand{Op: "revoke", Target: device.Device})
			}
		}
	}
}

func centerDivider(c *ui.Context, p *theme.Palette, key string) {
	ui.Box(c.Key(key)).Height(1).FillWidth().Background(p.Border)
}

func (v centerControls) invitations() {
	c, p, s := v.c, v.p, v.s
	if len(s.view.Invites) == 0 {
		centerHint(c, p, centerL("noInvites", "No pending invitations for this device."))
		return
	}
	for _, invite := range s.view.Invites {
		ui.Column(c.Key("invitation-"+invite.ID)).FillWidth().MinWidth(0).Padding(12).Gap(8).Radius(8).Border(1, p.Border).Children(func() {
			centerHeading(c, p, invite.Name)
			centerHint(c, p, centerL("inviteScope", "From {{from}} to {{to}} · Ends {{at}}", "from", v.device(invite.From), "to", v.device(invite.Target), "at", centerTime(invite.Until)))
			centerHint(c, p, centerL("invitationTarget", "Target device ID: {{id}}", "id", invite.Target))
			centerHint(c, p, centerL("historyStart", "Visible messages begin after #{{seq}}.", "seq", strconv.FormatInt(invite.After, 10)))
			if !invite.Until.After(s.view.Now) {
				centerHint(c, p, centerL("expired", "Invitation expired."))
				return
			}
			ui.Row(c).FillWidth().Wrap().Gap(8).Children(func() {
				switch {
				case invite.Target == s.view.Device:
					if v.button("accept", centerL("accept", "Join on this device"), btnPrimary, false) {
						v.do(centerCommand{Op: "accept", Invite: invite.ID})
					}
					if v.button("decline", centerL("decline", "Decline invitation"), btnOutline, false) {
						v.do(centerCommand{Op: "decline", Invite: invite.ID})
					}
				case invite.From == s.view.Device:
					if v.button("cancel-invite", centerL("cancelInvite", "Withdraw invitation"), btnOutline, false) {
						v.do(centerCommand{Op: "cancel", Team: invite.Team, Invite: invite.ID})
					}
				}
			})
		})
	}
}

func (v centerControls) teams() {
	c, p, s := v.c, v.p, v.s
	u := &s.ui
	ui.Row(c).FillWidth().Wrap().Gap(8).Children(func() {
		for _, team := range s.view.Teams {
			if team.ID != s.selected && v.button("select-"+team.ID, team.Name, btnOutline, false) {
				v.do(centerCommand{Op: "select", Team: team.ID})
			}
		}
		if v.button("new-team", centerL("newTeam", "New team"), btnOutline, false) {
			u.newTeam = !u.newTeam
		}
	})
	if u.newTeam {
		label := centerL("teamName", "Team name")
		g5Input(c.Key("team-name"), p, &u.teamName, label).Label(label).FillWidth()
		name := strings.TrimSpace(u.teamName)
		tooLong := centerTextLength(name) > 80
		if tooLong {
			centerHint(c, p, centerL("teamLimit", "Use no more than 80 characters."))
		}
		if v.button("create", centerL("create", "Create team"), btnPrimary, name == "" || tooLong) {
			v.do(centerCommand{Op: "create", Name: name})
		}
	}
	for _, team := range s.view.Teams {
		if team.ID == s.selected {
			v.team(team)
			return
		}
	}
	if len(s.view.Teams) == 0 {
		centerHint(c, p, centerL("noTeams", "This device has not joined a team. Create one or accept a device invitation."))
	} else {
		centerHint(c, p, centerL("chooseTeam", "Choose a team to open its history."))
	}
}

func (u *centerUI) selectTeam(t centerTeam) {
	if u.team != t.ID || u.generation != t.Generation {
		u.team, u.generation = t.ID, t.Generation
		u.inviteDevice, u.confirm, u.page, u.pageAfter = "", "", 0, 0
		u.inviteHistory, u.manage, u.list = false, false, nil
	}
}

func (v centerControls) team(t centerTeam) {
	c, p, s := v.c, v.p, v.s
	s.ui.selectTeam(t)
	centerHeading(c, p, t.Name)
	ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
		if centerButton(c, p, "chat", centerL("openChat", "Open chat"), btnPrimary, false) {
			v.do(centerCommand{Op: "chat", Team: t.ID})
		}
		if centerButton(c, p, "manage", centerL("manageMembers", "Manage membership"), btnOutline, false) {
			s.ui.manage = !s.ui.manage
			s.ui.confirm = ""
		}
		if centerButton(c, p, "close-team", centerL("closeTeam", "Close team"), btnGhost, s.busy || s.pending != nil) {
			v.do(centerCommand{Op: "close"})
		}
	})
	centerHint(c, p, centerL("historyStart", "Visible messages begin after #{{seq}}.", "seq", strconv.FormatInt(t.Start, 10)))
	if !s.ui.manage {
		return
	}
	centerHeading(c, p, centerL("members", "Member devices"))
	for _, m := range t.Members {
		ui.Column(c.Key("member-" + m.Device)).FillWidth().Gap(4).Children(func() {
			label := v.device(m.Device) + " · " + v.account(m.User)
			if m.Device == t.Owner {
				label += " · " + centerL("owner", "Owner")
			}
			centerHint(c, p, label)
			if t.Owner == s.view.Device && m.Device != s.view.Device && m.Generation != "" {
				v.confirm("remove-"+m.Device+"-"+m.Generation, centerL("remove", "Remove device"), centerL("removeHelp", "This device loses access to team history. Files already downloaded are not removed."), centerCommand{Op: "remove", Team: t.ID, Target: m.Device, TargetGeneration: m.Generation})
			}
		})
	}
	if t.Owner == s.view.Device {
		v.invitePicker(t)
	} else {
		centerHint(c, p, centerL("ownerOnly", "Only the owner device can invite or remove devices."))
	}
	leaveHelp := centerL("leaveHelp", "This device loses access to team history. Files already downloaded stay on this device.")
	if t.Owner == s.view.Device {
		leaveHelp = centerL("leaveOwner", "Another eligible device becomes the owner. If none remain, the team is deleted. Files already downloaded are not removed.")
	}
	v.confirm("leave", centerL("leave", "Leave team"), leaveHelp, centerCommand{Op: "leave", Team: t.ID})
}

func (v centerControls) invitePicker(t centerTeam) {
	c, p, s := v.c, v.p, v.s
	u := &s.ui
	var candidates []centerDevice
	for _, d := range s.view.Devices {
		if d.Device == s.view.Device {
			continue
		}
		member := false
		for _, m := range t.Members {
			if m.Device == d.Device {
				member = true
				break
			}
		}
		for _, pending := range s.view.Invites {
			if pending.Team == t.ID && pending.Target == d.Device && pending.Until.After(s.view.Now) {
				member = true
				break
			}
		}
		if !member {
			candidates = append(candidates, d)
		}
	}
	if len(candidates) == 0 {
		centerHint(c, p, centerL("noTargets", "No eligible devices to invite."))
		return
	}
	centerHeading(c, p, centerL("inviteDevice", "Invite a device"))
	found := false
	ui.Row(c.Key("invite-choices")).FillWidth().Wrap().Gap(6).Children(func() {
		for _, d := range candidates {
			style := btnOutline
			if u.inviteDevice == d.Device {
				style, found = btnPrimary, true
			}
			if v.button("invite-select-"+d.Device, v.device(d.Device)+" · "+v.account(d.User), style, false) {
				u.inviteDevice, u.inviteHistory, found = d.Device, false, true
			}
		}
	})
	if !found {
		u.inviteDevice = ""
		return
	}
	after := t.Last
	label := centerL("newHistory", "New messages only")
	if u.inviteHistory {
		label, after = centerL("fullHistory", "Include earlier messages"), max(t.Start, t.Imported)
		if t.Imported > 0 {
			centerHint(c, p, centerL("inviteImportedFloor", "Later invitations cannot include imported messages."))
		}
	}
	if v.button("invite-history", label, btnOutline, false) {
		u.inviteHistory = !u.inviteHistory
	}
	centerHint(c, p, centerL("invitationTarget", "Target device ID: {{id}}", "id", u.inviteDevice))
	centerHint(c, p, centerL("historyStart", "Visible messages begin after #{{seq}}.", "seq", strconv.FormatInt(after, 10)))
	if v.button("send-invitation", centerL("sendInvite", "Send device invitation"), btnPrimary, false) {
		v.do(centerCommand{Op: "invite", Team: t.ID, Target: u.inviteDevice, After: after})
	}
}

func (u *centerUI) historyPage(msgs []centerMessage, start int64) (from, to, pageCount int, tail int64) {
	pageCount = max(1, (len(msgs)+centerHistoryPage-1)/centerHistoryPage)
	u.page = min(u.page, pageCount-1)
	tail = start
	if len(msgs) != 0 {
		tail = msgs[len(msgs)-1].Seq
	}
	if u.pageAfter > 0 && tail > u.pageAfter {
		firstNew := sort.Search(len(msgs), func(i int) bool { return msgs[i].Seq > u.pageAfter })
		u.page = firstNew / centerHistoryPage
		u.pageAfter = 0
	}
	return u.page * centerHistoryPage, min((u.page+1)*centerHistoryPage, len(msgs)), pageCount, tail
}

func (v centerControls) history(a *App, t centerTeam) {
	c, p, s := v.c, v.p, v.s
	u := &s.ui
	msgs := s.messages
	after := u.pageAfter
	from, to, pageCount, tail := u.historyPage(msgs, t.Start)
	if len(msgs) == 0 {
		ui.Column(c).FillWidth().Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			if t.Last > t.Start {
				centerHint(c, p, centerL("historyNotLoaded", "Team history has not loaded yet."))
			} else {
				centerHint(c, p, centerL("noMessages", "No messages in the visible history."))
			}
		})
	}
	if to > from {
		if u.list == nil || u.listPage != u.page {
			u.list, u.listPage = newBotIMList(), u.page
			if u.page > 0 || pageCount > 1 {
				u.list.ScrollTo(0, ui.Start)
			}
		}
		if after > 0 && tail > after {
			u.list.ScrollTo(sort.Search(to-from, func(j int) bool { return msgs[from+j].Seq > after }), ui.Start)
		}
		rows := make([]botIMRow, to-from)
		for j, m := range msgs[from:to] {
			rows[j] = botIMRow{t: m.At.Local(), s: botIMSender{key: m.Device, name: v.device(m.Device), self: m.Device == s.view.Device}}
		}
		groupBotRows(rows)
		ui.List(c.Key("history-"+strconv.Itoa(u.page)), u.list, len(rows), func(j int) {
			v.message(a, t, msgs[from+j], &rows[j])
		}).FillWidth().Grow(1).MinHeight(0).Padding(10, botIMPadX)
	}
	ui.Row(c.Key("history-actions")).FillWidth().Wrap().AlignItems(ui.Center).Gap(8).Children(func() {
		if u.page > 0 && centerButton(c, p, "history-previous", centerL("previousPage", "Earlier page"), btnOutline, false) {
			u.page--
			u.pageAfter = 0
		}
		if pageCount > 1 {
			ui.Text(c, centerL("page", "Page {{page}} of {{total}} loaded", "page", strconv.Itoa(u.page+1), "total", strconv.Itoa(pageCount))).FontSize(13).TextColor(p.MutedForeground)
		}
		if u.page+1 < pageCount {
			if centerButton(c, p, "history-next", centerL("nextPage", "Next page"), btnOutline, false) {
				u.page++
				u.pageAfter = 0
			}
		} else if (s.view.More || tail < t.Last) && v.button("history-more", centerL("more", "Load more history"), btnOutline, false) {
			u.pageAfter = tail
			v.do(centerCommand{Op: "sync", Team: t.ID, After: tail})
		}
		if to > from {
			seq := msgs[to-1].Seq
			for _, m := range t.Members {
				if m.Device == s.view.Device && m.Read < seq && m.Delivered >= seq && v.button("read", centerL("markRead", "Mark through #{{seq}} as read", "seq", strconv.FormatInt(seq, 10)), btnOutline, false) {
					v.do(centerCommand{Op: "read", Team: t.ID, Seq: seq})
				}
			}
		}
	})
	if s.pending != nil && s.pending.Op == "send" && s.pending.Team == t.ID {
		centerHint(c, p, centerL("sendPending", "Message pending. The center has not confirmed receipt."))
	}
	ref := centerL("attachment", "Project file ID (optional)")
	d := s.draft(t)
	if d.showFile || d.attachment != "" {
		g5Input(c.Key("attachment"), p, &d.attachment, ref).Label(ref).FillWidth()
	}
	body, attachment := strings.TrimSpace(d.text), strings.TrimSpace(d.attachment)
	valid := attachment == "" || centerFileID.MatchString(attachment)
	if attachment != "" {
		if valid {
			centerHint(c, p, centerL("attachmentHelp", "Only a project file reference is shared. Opening the file still requires project access."))
		} else {
			centerHint(c, p, centerL("attachmentInvalid", "Enter a project file ID in UUID format."))
		}
	}
	tooLong := centerTextLength(body) > 16000
	if tooLong {
		centerHint(c, p, centerL("messageLimit", "Use no more than 16,000 characters."))
	}
	blocked := !s.connected || s.busy || s.pending != nil || !valid
	send := func(text string) {
		text = strings.TrimSpace(text)
		if !blocked && (text != "" || attachment != "") && centerTextLength(text) <= 16000 {
			v.do(centerCommand{Op: "send", Team: t.ID, Text: text, Attachment: attachment})
		}
	}
	form, _ := a.composerFrame(c, p, false)
	form.Background(p.Background).FillWidth().Shrink(0)
	w3Composer(form)
	form.Children(func() {
		text := centerL("message", "Message")
		field := ui.TextAreaBase(c.Key("message"), &d.text)
		key := a.composerSendKey()
		composerTextField(field, p, text, false, 9.8).Label(text).FillWidth().OnTextKey(func(k ui.TextKey) bool {
			if k.Composing() || kbSFormat(k.Mods, k.Key) != key {
				return false
			}
			send(k.Text())
			return true
		})
		w3Field(field)
		a.composerToolbar(c).Children(func() {
			if ui.ButtonBase(c.Key("file")).Label(ref).Padding(5).Children(func() {
				ui.Icon(c, artXIPaperclip).Size(16, 16).TextColor(p.MutedForeground)
			}).Clicked() {
				d.showFile = !d.showFile
			}
			d6Xs(c, p, t.Name).Grow(1).MinWidth(0).MaxLines(1).Ellipsis("…")
			a.cmpSubmitButton(c, p, "ready", blocked || tooLong || (body == "" && attachment == ""), centerL("send", "Send to team"), func() { send(d.text) })
		})
	})
}

func (v centerControls) message(a *App, t centerTeam, m centerMessage, row *botIMRow) {
	c, p, s := v.c, v.p, v.s
	seq := strconv.FormatInt(m.Seq, 10)
	a.botIMRowFrame(c, p, row, seq, botIMMaxPct, false, nil, func() {
		if row.head {
			ui.Text(c, centerTime(m.At)).FontSize(textXs).TextColor(p.MutedForeground).AlignSelf(botIMBubbleAlign(row.s.self))
		}
		if m.Retracted {
			centerHint(c, p, centerL("retracted", "Message withdrawn."))
			return
		}
		if m.Source != "" {
			centerHint(c, p, centerL("migrationMessageSource", "Imported from {{source}}", "source", m.Source))
		}
		if m.Text != "" {
			bubble, fg := botIMBubbleFrame(c, p, row)
			bubble.Children(func() { a.botIMText(c, p, m.Text, fg, row.s.self) })
		}
		if m.Attachment != "" {
			centerHint(c, p, centerL("fileReference", "Project file: {{id}}", "id", m.Attachment))
			if centerButton(c, p, "copy-file", centerL("copyFile", "Copy project file ID"), btnGhost, false) {
				c.WriteClipboard(m.Attachment)
			}
		}
		if m.Device == s.view.Device {
			delivered := 0
			read := make(map[string]bool)
			for _, member := range t.Members {
				if member.Device == m.Device || m.Seq <= member.Start {
					continue
				}
				if member.Delivered >= m.Seq {
					delivered++
				}
				if member.User != s.view.User && member.Read >= m.Seq {
					read[member.User] = true
				}
			}
			centerHint(c, p, centerL("receipts", "Center received · Devices reached: {{devices}} · Accounts that read it: {{people}}", "devices", delivered, "people", len(read)))
			if m.CanRetract {
				v.confirm("retract-"+seq, centerL("retract", "Withdraw message"), centerL("retractHelp", "The message will be hidden in team history. Copies already saved elsewhere cannot be removed."), centerCommand{Op: "retract", Team: t.ID, Seq: m.Seq})
			}
		}
	})
}

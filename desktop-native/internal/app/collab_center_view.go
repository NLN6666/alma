package app

import (
	"slices"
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
	initialized, details, security          bool
	expanded                                map[string]bool
}

type centerSeat struct{ team, generation string }
type centerDraft struct {
	text string
	refs []centerRef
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
		if q.DerivedFrom != 0 {
			return
		}
		// Keep an edited draft, including changes made while resolving a lost reply.
		d := s.drafts[centerSeat{q.Team, q.Generation}]
		if d != nil && d.matches(q) {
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
	return mgBtn(c.Key(key), p, btnOpt{Label: label, V: variant, Sm: true, Disabled: disabled}).AlignSelf(ui.Start).Clicked()
}

func (v centerControls) option(key string, icon *ui.SVG, label, title, detail string, selected, disabled bool) bool {
	c, p := v.c, v.p
	b := ui.ButtonBase(c.Key(key)).Label(label).Disabled(disabled).FillWidth().AlignItems(ui.Center).Gap(10).Padding(9, 10).Radius(8)
	if selected || b.Hovered() {
		b.Background(p.Muted)
	}
	b.Children(func() {
		ui.Icon(c, icon).Size(17, 17).TextColor(p.MutedForeground).Shrink(0)
		ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
			ui.Text(c, title).TextColor(p.Foreground).FontWeight(550).FontSize(14).Wrap()
			d6Xs(c, p, detail).Wrap()
		})
		if selected {
			ui.Icon(c, cpIcCheck).Size(16, 16).TextColor(p.Foreground)
		} else {
			centerChevron(c, p, false)
		}
	})
	return b.Clicked()
}

func (v centerControls) actions(key string, draw func()) {
	ui.Row(v.c.Key(key)).FillWidth().Wrap().Gap(7).AlignItems(ui.Center).Justify(ui.End).Children(draw)
}

func renderCenter(c *ui.Context, p *theme.Palette, s *centerState, identity, gitea string, names map[string]string, dispatch func(centerCommand)) {
	v := centerControls{c: c, p: p, s: s, do: dispatch, names: names, devices: make(map[string]centerDevice, len(s.view.Devices))}
	for _, d := range s.view.Devices {
		v.devices[d.Device] = d
	}
	u := &s.ui
	ui.Column(c.Key("center-"+s.project)).Padding(18).FillWidth().MinWidth(0).Gap(12).Radius(12).Border(1, p.Border).Background(p.Card).Children(func() {
		v.header(identity, gitea)
		if s.status != "" {
			ui.Text(c, s.status).FontSize(13).Wrap().FillWidth().TextColor(p.Foreground)
		}
		if s.pending != nil {
			centerHint(c, p, centerL("pending", "The center has not confirmed this action. No delivery or membership change is assumed."))
			if centerButton(c, p, "retry", centerL("retry", "Retry the same request"), btnOutline, s.foregroundBusy()) {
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
		v.tabs()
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
	return centerButton(v.c, v.p, key, label, variant, disabled || v.s.foregroundBusy() || v.s.pending != nil || !v.s.connected)
}

func (v centerControls) confirm(key, label, detail string, q centerCommand) {
	u := &v.s.ui
	if u.confirm != key {
		if centerButton(v.c, v.p, key, label, btnOutline, v.s.foregroundBusy() || v.s.pending != nil || (!v.s.connected && q.Op != "logoutAll")) {
			u.confirm = key
		}
		return
	}
	centerHint(v.c, v.p, detail)
	if centerButton(v.c, v.p, key+"-confirm", centerL("confirm", "Confirm"), btnDestructive, v.s.foregroundBusy() || v.s.pending != nil || (!v.s.connected && q.Op != "logoutAll")) {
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
	if s.foregroundBusy() && !s.bound && s.pending == nil {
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
	if centerButton(c, p, "register", label, btnPrimary, s.foregroundBusy() || s.pending != nil || name == "" || !validName) {
		listed := u.listed
		if s.bound {
			listed = s.discoverable
		}
		v.do(centerCommand{Op: "register", Name: name, Discoverable: listed})
	}
	if s.bound && centerButton(c, p, "forget", centerL("forget", "Forget local binding"), btnGhost, s.foregroundBusy() || s.pending != nil) {
		u.confirm = "forget"
	}
	if u.confirm == "forget" {
		centerHint(c, p, centerL("forgetDetail", "This clears the profile on this device. Revoke its access from another connected device if the center has not confirmed revocation."))
		if centerButton(c, p, "forget-confirm", centerL("confirm", "Confirm"), btnOutline, s.foregroundBusy() || s.pending != nil) {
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

func centerDivider(c *ui.Context, p *theme.Palette, key string) {
	ui.Box(c.Key(key)).Height(1).FillWidth().Background(p.Border)
}

func (v centerControls) invitations() {
	c, p, s := v.c, v.p, v.s
	if len(s.view.Invites) == 0 {
		centerHint(c, p, centerL("noInvites", "No pending invitations for this device."))
		return
	}
	for i, invite := range s.view.Invites {
		if i > 0 {
			centerDivider(c, p, "divider-"+invite.ID)
		}
		ui.Column(c.Key("invitation-"+invite.ID)).FillWidth().MinWidth(0).Padding(4, 2).Gap(9).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
				icon := cpIcInbox
				if invite.From == s.view.Device {
					icon = cpIcArrowUpRight
				}
				ui.Box(c).Size(34, 34).Radius(9).Background(p.Muted).AlignItems(ui.Center).Justify(ui.Center).Children(func() { ui.Icon(c, icon).Size(18, 18).TextColor(p.Foreground) })
				ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
					centerHeading(c, p, invite.Name)
					d6Xs(c, p, centerL("inviteScope", "From {{from}} to {{to}} · Ends {{at}}", "from", v.device(invite.From), "to", v.device(invite.Target), "at", centerTime(invite.Until))).Wrap()
				})
			})
			ui.Column(c).FillWidth().Gap(3).Padding(9, 12).Radius(7).Background(p.Muted).Children(func() {
				d6Sm(c, p, centerL("historyStart", "Visible messages begin after #{{seq}}.", "seq", strconv.FormatInt(invite.After, 10))).Wrap()
				d6Xs(c, p, centerL("invitationTarget", "Target device ID: {{id}}", "id", invite.Target)).Wrap().Selectable()
			})
			if !invite.Until.After(s.view.Now) {
				centerHint(c, p, centerL("expired", "Invitation expired."))
				return
			}
			v.actions("invite-actions", func() {
				switch {
				case invite.Target == s.view.Device:
					if v.button("decline", centerL("decline", "Decline invitation"), btnGhost, false) {
						v.do(centerCommand{Op: "decline", Invite: invite.ID})
					}
					if v.button("accept", centerL("accept", "Join on this device"), btnPrimary, false) {
						v.do(centerCommand{Op: "accept", Invite: invite.ID})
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
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Text(c, centerL("myTeams", "My teams")+"  ·  "+strconv.Itoa(len(s.view.Teams))).FontWeight(600).FontSize(14).TextColor(p.Foreground).Grow(1)
		if mgBtn(c.Key("new-team"), p, btnOpt{V: btnOutline, Sm: true, Icon: cpIcPlus, Label: centerL("newTeam", "New team"), Disabled: s.foregroundBusy() || s.pending != nil || !s.connected}).Clicked() {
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
	ui.Column(c.Key("team-list")).FillWidth().Gap(3).Children(func() {
		for _, team := range s.view.Teams {
			detail := centerL("deviceCount", "Devices: {{count}}", "count", len(team.Members))
			if team.Owner == s.view.Device {
				detail += "   ·   " + centerL("owner", "Owner")
			}
			if v.option("select-"+team.ID, cpIcUsers, team.Name, team.Name, detail, team.ID == s.selected, s.foregroundBusy() || s.pending != nil || !s.connected) {
				if team.ID == s.selected {
					v.do(centerCommand{Op: "close"})
				} else {
					v.do(centerCommand{Op: "select", Team: team.ID})
				}
			}
		}
	})
	if team, ok := s.view.team(s.selected); ok {
		v.team(team)
		return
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
	centerDivider(c, p, "team-divider")
	ui.Row(c.Key("team-actions")).FillWidth().AlignItems(ui.Center).Wrap().Gap(7).Children(func() {
		ui.Text(c, t.Name).Grow(1).MinWidth(95).FontSize(15).FontWeight(600).TextColor(p.Foreground).Wrap()
		if centerButton(c, p, "manage", centerL("manageMembers", "Manage membership"), btnOutline, false) {
			s.ui.manage = !s.ui.manage
			s.ui.confirm = ""
		}
		if centerButton(c, p, "chat", centerL("openChat", "Open chat"), btnPrimary, false) {
			v.do(centerCommand{Op: "chat", Team: t.ID})
		}
		if mgBtn(c.Key("close-team"), p, btnOpt{V: btnGhost, Icon: cpIcX, IconOnly: true, Sm: true, Label: centerL("closeTeam", "Close team"), Disabled: s.foregroundBusy() || s.pending != nil}).Clicked() {
			v.do(centerCommand{Op: "close"})
		}
	})
	centerHint(c, p, centerL("historyStart", "Visible messages begin after #{{seq}}.", "seq", strconv.FormatInt(t.Start, 10)))
	if !s.ui.manage {
		return
	}
	v.teamMembers(t)
}

func (v centerControls) teamMembers(t centerTeam) {
	c, p, s := v.c, v.p, v.s
	centerDivider(c, p, "members-divider")
	centerHeading(c, p, centerL("members", "Member devices"))
	for _, m := range t.Members {
		ui.Row(c.Key("member-" + m.Device)).FillWidth().Wrap().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Icon(c, cpIcMonitor).Size(16, 16).TextColor(p.MutedForeground)
			label := v.account(m.User)
			if m.UserName != "" {
				label = m.UserName + " · " + cpShortID(m.User)
			}
			if m.Device == t.Owner {
				label += " · " + centerL("owner", "Owner")
			}
			ui.Column(c).Grow(1).MinWidth(112).Gap(2).Children(func() {
				d6Sm(c, p, v.device(m.Device)).Wrap()
				d6Xs(c, p, label).Wrap()
			})
			if t.Owner == s.view.Device && m.Device != s.view.Device && m.Generation != "" {
				v.confirm("remove-"+m.Device+"-"+m.Generation, centerL("remove", "Remove device"), centerL("removeHelp", "This device loses access to team history. Files already downloaded are not removed."), centerCommand{Op: "remove", Team: t.ID, Target: m.Device, TargetGeneration: m.Generation})
			}
		})
	}
	centerDivider(c, p, "members-end")
	if t.Owner == s.view.Device {
		v.invitePicker(t)
	} else {
		centerHint(c, p, centerL("ownerOnly", "Only the owner device can invite or remove devices."))
	}
	leaveHelp := centerL("leaveHelp", "This device loses access to team history. Files already downloaded stay on this device.")
	if t.Owner == s.view.Device {
		leaveHelp = centerL("leaveOwner", "Another eligible device becomes the owner. If none remain, the team is deleted. Files already downloaded are not removed.")
	}
	centerDivider(c, p, "leave-divider")
	v.actions("leave-action", func() {
		v.confirm("leave", centerL("leave", "Leave team"), leaveHelp, centerCommand{Op: "leave", Team: t.ID})
	})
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
	ui.Column(c.Key("invite-choices")).FillWidth().Gap(3).Children(func() {
		for _, d := range candidates {
			if u.inviteDevice == d.Device {
				found = true
			}
			if v.option("invite-select-"+d.Device, cpIcMonitor, v.device(d.Device)+" · "+v.account(d.User), v.device(d.Device), v.account(d.User), u.inviteDevice == d.Device, s.foregroundBusy() || s.pending != nil || !s.connected) {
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
	ui.Row(c.Key("invite-history")).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
			d6Sm(c, p, centerL("fullHistory", "Include earlier messages")).Wrap()
			d6Xs(c, p, centerL("historyStart", "Visible messages begin after #{{seq}}.", "seq", strconv.FormatInt(after, 10))).Wrap()
		})
		b := ui.ButtonBase(c).Label(label).Disabled(s.foregroundBusy() || s.pending != nil || !s.connected)
		switchIn(c, p, b, u.inviteHistory)
		if b.Clicked() {
			u.inviteHistory = !u.inviteHistory
		}
	})
	d6Xs(c, p, centerL("invitationTarget", "Target device ID: {{id}}", "id", u.inviteDevice)).Wrap().Selectable()
	v.actions("invite-send", func() {
		if v.button("send-invitation", centerL("sendInvite", "Send device invitation"), btnPrimary, false) {
			v.do(centerCommand{Op: "invite", Team: t.ID, Target: u.inviteDevice, After: after})
		}
	})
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

// Visible reports the last laid-out frame, not the extra rows built for measurement.
// Preserve disjoint intervals across jumps and in-flight delivery acknowledgements.
func (v centerControls) readVisible(a *App, t centerTeam, page []centerMessage) {
	s, c := v.s, v.c
	r := &s.resources
	if !c.WindowFocused() || !a.centerChatCurrent(s, t) {
		r.readFrame = 0
		return
	}
	first, last := s.ui.list.Visible()
	previous := r.readFrame
	r.readFrame = c.Frame()
	if previous == 0 || previous+1 != r.readFrame {
		c.AnimationFrame()
		return
	}
	for _, member := range t.Members {
		if member.Device != s.view.Device {
			continue
		}
		last = min(last, len(page)-1)
		key := centerSeat{t.ID, t.Generation}
		queue := s.receipts[key]
		for i := last; i >= max(0, first); i-- {
			m := page[i]
			if m.Device != s.view.Device && !m.Retracted && !member.hasRead(m.Seq) {
				if queue == nil {
					if s.receipts == nil {
						s.receipts = make(map[centerSeat]*centerReceipts)
					}
					queue = &centerReceipts{}
					s.receipts[key] = queue
				}
				queue.observe(page[max(0, first)].Seq-1, page[last].Seq)
				break
			}
		}
		if queue == nil || s.busy || s.pending != nil {
			return
		}
		if span, ok := queue.next(member, t.Start, s.view.ReadRanges); ok {
			v.do(centerCommand{Op: "read", Team: t.ID, Generation: t.Generation, After: span.After, Seq: span.Seq})
		}
		return
	}
}

// A transient failure resets the chat resources, not the seat's unconfirmed reads.
type centerReceipts struct{ seen []centerReadRange }

func (s *centerState) pruneReceipts(v centerView) {
	if s.view.Device != v.Device || s.view.User != v.User {
		s.receipts = nil
		return
	}
	for key := range s.receipts {
		if t, ok := v.team(key.team); !ok || t.Generation != key.generation {
			delete(s.receipts, key)
		}
	}
}

func (r *centerReceipts) next(member centerMember, start int64, ranges bool) (centerReadRange, bool) {
	for len(r.seen) > 0 {
		span := r.seen[0]
		span.After = max(start, span.After)
		if span.Seq <= start || member.covers(span.After, span.Seq) {
			r.seen = r.seen[1:]
			continue
		}
		// Legacy servers mark through Seq, so never send across a gap.
		return span, span.Seq <= member.Delivered && (ranges || span.After <= max(start, member.Read))
	}
	return centerReadRange{}, false
}

func (r *centerReceipts) observe(after, seq int64) {
	i := sort.Search(len(r.seen), func(i int) bool { return r.seen[i].Seq >= after })
	end := i
	for end < len(r.seen) && r.seen[end].After <= seq {
		after = min(after, r.seen[end].After)
		seq = max(seq, r.seen[end].Seq)
		end++
	}
	r.seen = slices.Replace(r.seen, i, end, centerReadRange{After: after, Seq: seq})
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
			rows[j] = botIMRow{t: m.At.Local(), s: v.chatSender(a, t, m)}
		}
		groupBotRows(rows)
		ui.List(c.Key("history-"+strconv.Itoa(u.page)), u.list, len(rows), func(j int) {
			v.message(a, t, msgs[from+j], &rows[j])
		}).FillWidth().Grow(1).MinHeight(0).Padding(10, botIMPadX)
		v.readVisible(a, t, msgs[from:to])
	}
	if pageCount > 1 || s.view.More || tail < t.Last {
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
		})
	}
	if s.pending != nil && s.pending.Op == "send" && s.pending.Team == t.ID {
		centerHint(c, p, centerL("sendPending", "Message pending. The center has not confirmed receipt."))
	}
	d := s.draft(t)
	if s.view.Resources {
		a.centerBotPanel(c, p, s, t)
		a.centerUploadUI(c, p, s, t)
		a.centerPickerUI(c, p, s, t)
		if len(d.refs) > 0 {
			ui.ScrollHorizontal(c.Key("refs")).Height(36).FillWidth().Children(func() {
				ui.Row(c).Gap(5).Children(func() {
					for i, x := range d.refs {
						if centerButton(c, p, "chip-"+strconv.Itoa(i), centerRefName(x)+" ×", btnOutline, false) {
							d.refs = slices.Delete(d.refs, i, i+1)
							break
						}
					}
				})
			})
		}
	} else {
		centerHint(c, p, centerUpgrade())
	}
	body := strings.TrimSpace(d.text)
	replies := a.centerReplyPlan(s, t, d.refs)
	if replies != nil {
		centerHint(c, p, replies.notice())
	}
	valid := len(d.refs) == 0 || s.view.Resources
	for _, x := range d.refs {
		if !t.bound(s.project, x.Project) {
			valid = false
			centerHint(c, p, centerUnavailable())
			break
		}
	}
	tooLong := centerTextLength(body) > 16000
	if tooLong {
		centerHint(c, p, centerL("messageLimit", "Use no more than 16,000 characters."))
	}
	blocked := !s.connected || s.foregroundBusy() || s.pending != nil || !valid || s.resources.picker.attaching || s.resources.upload.draft != nil
	send := func(text string) {
		text = strings.TrimSpace(text)
		if !blocked && (text != "" || len(d.refs) > 0) && centerTextLength(text) <= 16000 {
			v.do(centerCommand{Op: "send", Team: t.ID, Text: text, Refs: d.batch(), Replies: replies})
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
			if !k.Composing() && a.centerCompletionKey(s, t, k) {
				return true
			}
			if k.Composing() || kbSFormat(k.Mods, k.Key) != key {
				return false
			}
			send(k.Text())
			return true
		})
		w3Field(field)
		if s.view.Resources {
			a.centerCompletionUI(c, p, s, t, form, field)
		}
		a.composerToolbar(c).Children(func() {
			if s.view.Resources {
				if mgBtn(c.Key("local"), p, btnOpt{V: btnGhost, Sm: true, Icon: cpIcPlus, IconOnly: true, Label: centerL("localFiles", "Add files")}).Clicked() {
					a.centerPickLocal(s, t, false)
				}
				if centerButton(c, p, "mention", centerL("mentionTeam", "@ Mention"), btnGhost, false) {
					s.insertCenterTrigger(t, field, "@")
				}
				if centerButton(c, p, "forge", centerL("quickGitea", "# Gitea"), btnGhost, false) {
					s.insertCenterTrigger(t, field, "#")
				}
				if centerButton(c, p, "references", centerL("projectRefs", "Project references"), btnGhost, false) {
					a.centerOpenPicker(s, t, "project", "")
				}
				if centerButton(c, p, "code", centerL("codeRefs", "Code"), btnGhost, false) {
					a.centerOpenPicker(s, t, "code", "")
				}
			}
			d6Xs(c, p, t.Name).Grow(1).MinWidth(0).MaxLines(1).Ellipsis("…")
			a.cmpSubmitButton(c, p, "ready", blocked || tooLong || (body == "" && len(d.refs) == 0), centerL("send", "Send to team"), func() { send(d.text) })
		})
	})
}

func (v centerControls) message(a *App, t centerTeam, m centerMessage, row *botIMRow) {
	c, p, s := v.c, v.p, v.s
	if author := s.messageBot(t, m); author != nil {
		if m.BotAuthor == nil {
			m.Text = strings.TrimPrefix(m.Text, "@"+author.ID+" · ")
		}
		m.BotAuthor = author
	}
	seq := strconv.FormatInt(m.Seq, 10)
	menus := v.messageMenus(a, t, m, seq, row.head && !row.s.self)
	a.botIMRowFrame(c, p, row, t.ID+":"+t.Generation+":"+seq, botIMMaxPct, false, menus, nil, func() {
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
			if menus.body != nil {
				// The selectable bubble otherwise offers only its editing menu.
				bubble.ContextMenu(menus.body)
			}
			bubble.Children(func() { a.botIMText(c, p, m.Text, fg, row.s.self) })
		}
		if m.UnavailableRefs > 0 {
			centerHint(c, p, centerUnavailable())
		}
		for i, ref := range m.Refs {
			v.resourceCard(a, t, ref, seq+"-"+strconv.Itoa(i))
		}
		if s.view.Resources {
			a.centerBotActions(c, p, s, t, m)
		}
		if m.Attachment != "" {
			v.resourceCard(a, t, centerRef{Kind: "file", ID: m.Attachment, Project: s.project}, seq+"-legacy")
			if centerButton(c, p, "copy-file", centerL("copyFile", "Copy project file ID"), btnGhost, false) {
				c.WriteClipboard(m.Attachment)
			}
		}
		if m.Device == s.view.Device {
			if m.BotAuthor == nil {
				delivered := 0
				read := make(map[string]bool)
				for _, member := range t.Members {
					if member.Device == m.Device || m.Seq <= member.Start {
						continue
					}
					if member.Delivered >= m.Seq {
						delivered++
					}
					if member.User != s.view.User && member.hasRead(m.Seq) {
						read[member.User] = true
					}
				}
				centerHint(c, p, centerL("receipts", "Center received · Devices reached: {{devices}} · Accounts that read it: {{people}}", "devices", delivered, "people", len(read)))
			}
			if m.CanRetract && s.ui.confirm == "retract-"+seq {
				v.confirm("retract-"+seq, centerL("retract", "Withdraw message"), centerL("retractHelp", "The message will be hidden in team history. Copies already saved elsewhere cannot be removed."), centerCommand{Op: "retract", Team: t.ID, Seq: m.Seq})
			}
		}
	})
}

//go:build !js

package app

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabCenterVisibleReadTimeout(t *testing.T) {
	a, s, team, _ := centerPickerFixture(t)
	key := centerSeat{team.ID, team.Generation}
	q := &centerReceipts{}
	s.receipts = map[centerSeat]*centerReceipts{key: q}
	q.observe(40, 50)
	m := centerMember{Delivered: 50}
	first, ok := q.next(m, 0, true)
	if !ok || first.After != 40 || first.Seq != 50 {
		t.Fatal(first)
	}
	a.centerFailure(s, centerCommand{Op: "read", Team: team.ID, Generation: team.Generation, After: 40, Seq: 50}, context.DeadlineExceeded)
	defer s.stop()
	s.pruneReceipts(s.view)
	if s.receipts[key] == nil {
		t.Fatal("timeout lost unconfirmed receipt")
	}
	q.observe(10, 15)
	m.ReadRanges = []centerReadRange{{After: 10, Seq: 15}}
	if retry, ok := s.receipts[key].next(m, 0, true); !ok || retry != first {
		t.Fatal("scrolled-away read lost", retry)
	}
	m.ReadRanges = append(m.ReadRanges, first)
	if _, ok := q.next(m, 0, true); ok {
		t.Fatal("confirmed receipt replayed")
	}
	q.observe(20, 25)
	newView := s.view
	newView.Teams = []centerTeam{{ID: team.ID, Generation: "new-seat"}}
	s.pruneReceipts(newView)
	if len(s.receipts) != 0 {
		t.Fatal("receipt crossed seat generations")
	}
}

func TestCollabCenterVisibleRead(t *testing.T) {
	a, s, team, _ := centerPickerFixture(t)
	s.view.ReadRanges = true
	team.Last = 51
	team.Members = []centerMember{{User: s.view.User, Device: s.view.Device}, {User: "other", Device: "phone"}}
	s.view.Teams[0] = team
	for i := int64(1); i <= team.Last; i++ {
		s.messages = append(s.messages, centerMessage{Seq: i, Device: "phone", Text: "A team message", At: time.Unix(i, 0)})
	}
	p := theme.Light()
	var reads []int64
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Background(p.Background).Children(func() {
			a.centerConversation(c, p, s, team, func(q centerCommand) {
				if q.Op != "read" || q.Team != team.ID || q.Generation != team.Generation {
					t.Fatal(q)
				}
				reads = append(reads, q.Seq)
				seat := &team.Members[0]
				if q.After <= seat.Read {
					seat.Read = q.Seq
				} else {
					seen := centerReceipts{seen: seat.ReadRanges}
					seen.observe(q.After, q.Seq)
					seat.ReadRanges = seen.seen
				}
			})
		})
	}, 720, 420)
	tt.SetRendering(true)
	frame := func() { tt.Frame(); tt.Frame() }
	tt.SetFocused(false)
	frame()
	team.Members[0].Delivered = team.Last
	frame()
	a.cv.page = "/another-chat"
	tt.SetFocused(true)
	frame()
	a.cv.page = s.chatRoute(team)
	a.settingsOpen = true
	frame()
	a.settingsOpen = false
	team.Members[0].Delivered = 0
	frame()
	if len(reads) != 0 {
		t.Fatalf("hidden or unacknowledged messages were marked read: %v", reads)
	}
	team.Members[0].Delivered = team.Last
	frame()
	_, last := s.ui.list.Visible()
	if last < 0 || last >= 49 || len(reads) != 1 || reads[0] != int64(last+1) {
		t.Fatalf("visible end %d, receipts %v", last, reads)
	}
	overviewShot(t, tt, "center-visible-read")
	s.busy, s.background = true, true
	s.ui.list.ScrollTo(49, ui.End)
	frame()
	if len(reads) != 1 {
		t.Fatal("read overtook an in-flight request")
	}
	s.busy, s.background = false, false
	s.view.ReadRanges = false
	frame()
	if len(reads) != 1 {
		t.Fatal("legacy server received a cumulative ack across skipped messages")
	}
	s.view.ReadRanges = true
	frame()
	if len(reads) != 2 || reads[1] != 50 || team.Members[0].hasRead(25) || !team.Members[0].hasRead(50) {
		t.Fatalf("scroll did not advance the read cursor exactly once: %v", reads)
	}
	centerPickerClick(t, tt, "Next page")
	frame()
	if len(reads) != 3 || reads[2] != 51 {
		t.Fatalf("wrong page receipt: %v", reads)
	}
	centerPickerClick(t, tt, "Earlier page")
	if len(reads) != 3 {
		t.Fatalf("receipt replayed on scrollback: %v", reads)
	}
	s.ui.list.ScrollTo(24, ui.Center)
	frame()
	if len(reads) != 4 || reads[3] < 25 || reads[3] >= 50 || !team.Members[0].hasRead(25) || team.Members[0].hasRead(15) {
		t.Fatalf("missing receipt for skipped messages: %v", reads)
	}
}

func TestCollabCenterMyGo(t *testing.T) {
	lang := i18n.Language()
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(lang) })
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	const file = "961618ef-b16e-45cc-a1d0-f468bb5ef563"
	s := &centerState{project: "project"}
	var commands []centerCommand
	p := theme.Light()
	names := map[string]string{"my-user": "Morgan", "other-user": "Riley"}
	a := &App{}
	chat := false
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Background(p.Background).Padding(12).Children(func() {
			if chat {
				a.centerConversation(c, p, s, s.view.Teams[0], func(q centerCommand) { commands = append(commands, q) })
				return
			}
			renderCenter(c, p, s, "Morgan · https://panel.test · my-user", "No verified Gitea account.", names, func(q centerCommand) {
				commands = append(commands, q)
				switch q.Op {
				case "select":
					s.selected = q.Team
				case "chat":
					chat = true
				case "close":
					s.selected = ""
				}
			})
		})
	}, 860, 980)
	frame := func() {
		tt.Frame()
		tt.Frame()
	}
	click := func(label string) {
		t.Helper()
		frame()
		if err := tt.Click(label); err != nil {
			t.Fatalf("%s: %v\n%v", label, err, tt.Texts())
		}
		frame()
	}
	command := func(want centerCommand) {
		t.Helper()
		if len(commands) != 1 || !reflect.DeepEqual(commands[0], want) {
			t.Fatalf("want action %v, got %v", want, commands)
		}
		commands = commands[:0]
	}
	present := func(label string, want bool) {
		t.Helper()
		frame()
		if _, ok := tt.Find(label); ok != want {
			t.Fatalf("want %q visible=%t: %v", label, want, tt.Texts())
		}
	}
	shot := func(name string) {
		t.Helper()
		tt.SetRendering(true)
		frame()
		tt.Advance(time.Second)
		frame()
		img := tt.Image()
		if img.Bounds().Dx() == 0 || img.Bounds().Dy() == 0 {
			t.Fatal("center view did not render")
		}
		overviewShot(t, tt, "center-"+name)
		tt.SetRendering(false)
	}

	click("Device name")
	tt.Type("Desk")
	click("Discovery off")
	click("Connect this device")
	command(centerCommand{Op: "register", Name: "Desk", Discoverable: true})

	s.bound, s.connected = true, true
	s.discoverable = true
	s.view = centerView{
		Resources: true,
		User:      "my-user", Device: "desk", AlmaID: "alma-id", Now: now,
		Devices: []centerDevice{
			{User: "my-user", Device: "desk", Name: "Desk", Online: true, Until: now.Add(time.Minute)},
			{User: "other-user", Device: "laptop", Name: "Laptop", Online: true, Discoverable: true, Until: now.Add(time.Minute)},
			{User: "other-user", Device: "tablet", Name: "Tablet", Discoverable: true},
			{User: "other-user", Device: "phone", Name: "Phone", Discoverable: true},
		},
		Teams: []centerTeam{
			{ID: "team", Name: "Release room", Owner: "desk", Generation: "generation", Last: 2,
				Members: []centerMember{
					{User: "my-user", Device: "desk", Generation: "generation", Delivered: 2},
					{User: "other-user", Device: "laptop", Generation: "laptop-seat", Delivered: 2, Read: 2},
					{User: "other-user", Device: "tablet", Generation: "tablet-seat", Delivered: 1, Read: 1},
					{User: "late-user", Device: "later-device", Generation: "later-seat", Start: 1, Delivered: 2, Read: 2},
				}},
		},
		Invites: []centerInvite{{ID: "invitation", Team: "other-team", Name: "Design review", From: "laptop", Target: "desk", After: 5, Until: now.Add(time.Hour)}},
	}
	click("Devices")
	present("Revoke device", false)
	present("Bound Alma identity: alma-id", false)
	click("Account details")
	present("Bound Alma identity: alma-id", true)
	click("Account details")
	click("Riley · " + cpShortID("other-user"))
	present("Laptop · "+cpShortID("laptop"), true)
	present("Tablet · "+cpShortID("tablet"), true)
	present("Offline", true)
	present("Online", true)
	click("Discovery on")
	command(centerCommand{Op: "visibility", Discoverable: false})
	s.connected = false
	s.status = "Center unavailable. Status unknown."
	present("Status unknown", true)
	present("Online", false)
	click("Discovery on")
	if len(commands) != 0 {
		t.Fatalf("offline view dispatched a mutation: %v", commands)
	}
	click("Refresh center")
	command(centerCommand{Op: "pulse"})
	s.connected, s.status = true, ""
	shot("devices")

	click("Invitations")
	present("Visible messages begin after #5.", true)
	shot("invitation")
	click("Join on this device")
	command(centerCommand{Op: "accept", Invite: "invitation"})

	click("Teams")
	click("Release room")
	command(centerCommand{Op: "select", Team: "team"})
	click("Open chat")
	command(centerCommand{Op: "chat", Team: "team"})
	s.messages = []centerMessage{
		{Seq: 1, Device: "desk", Text: "I uploaded the release checklist.", Attachment: file, At: now, CanRetract: true},
		{Seq: 2, Device: "laptop", Text: "Withdrawn text must not appear", Attachment: file, At: now, Retracted: true},
	}
	present("Withdrawn text must not appear", false)
	present("Message withdrawn.", true)
	present("Center received · Devices reached: 2 · Accounts that read it: 1", true)
	shot("conversation")
	click("Copy project file ID")
	if tt.Clipboard() != file {
		t.Fatal("copy did not write the project file reference")
	}
	present("Mark through #2 as read", false)
	present("Withdraw message", false)

	click("Message")
	tt.Type("A second message")
	click("Send to team")
	q := centerCommand{Op: "send", Team: "team", Text: "A second message"}
	command(q)
	s.pending = &q
	present("Message pending. The center has not confirmed receipt.", true)
	click("Retry the same request")
	command(centerCommand{Op: "retry"})
	s.pending = nil
	q.Generation = "generation"
	s.centerConfirmed(q)
	if s.draft(s.view.Teams[0]).text != "" {
		t.Fatal("confirmed draft was not cleared")
	}
	click("Message")
	tt.Type("Keyboard send")
	tt.Key(0, ui.KeyEnter)
	frame()
	command(centerCommand{Op: "send", Team: "team", Text: "Keyboard send"})
	b := centerRefBatch{{Kind: "file", Project: s.project, ID: file}}
	s.draft(s.view.Teams[0]).refs = []centerRef{b[0]}
	saved := s.view.Teams[0]
	s.view.Teams[0] = centerTeam{ID: "second", Generation: "other", Name: "Another team"}
	s.selected = "second"
	frame()
	if !reflect.DeepEqual(*s.draft(s.view.Teams[0]), centerDraft{}) {
		t.Fatal("draft crossed teams")
	}
	s.view.Teams[0], s.selected = saved, saved.ID
	frame()
	click("Send to team")
	command(centerCommand{Op: "send", Team: "team", Text: "Keyboard send", Refs: &b})

	for seq := int64(3); seq <= 50; seq++ {
		s.messages = append(s.messages, centerMessage{Seq: seq, Device: "laptop", Text: "Earlier messages", At: now})
	}
	s.view.More, s.view.Teams[0].Last = true, 51
	click("Load more history")
	command(centerCommand{Op: "sync", Team: "team", After: 50})
	s.view.More = false
	s.messages = append(s.messages, centerMessage{Seq: 51, Device: "laptop", Text: "Next page message", At: now})
	present("Next page message", true)
	present("I uploaded the release checklist.", false)
	click("Earlier page")
	present("I uploaded the release checklist.", true)

	s.messages = s.messages[:40]
	s.view.More, s.view.Teams[0].Last = true, 90
	click("Load more history")
	command(centerCommand{Op: "sync", Team: "team", After: 40})
	s.view.More = false
	s.messages = append(s.messages, centerMessage{Seq: 41, Device: "laptop", Text: "First newly loaded message", At: now})
	for seq := int64(42); seq <= 90; seq++ {
		s.messages = append(s.messages, centerMessage{Seq: seq, Device: "laptop", Text: "Later messages", At: now})
	}
	present("First newly loaded message", true)
	click("Next page")
	present("First newly loaded message", false)

	chat = false
	click("Manage membership")
	click("Remove device")
	s.view.Teams[0].Members[1].Generation = "new-laptop-seat"
	present("Confirm", false)
	click("Remove device")
	click("Confirm")
	command(centerCommand{Op: "remove", Team: "team", Target: "laptop", TargetGeneration: "new-laptop-seat"})
	click("Phone · " + cpShortID("phone") + " · Riley · " + cpShortID("other-user"))
	click("Send device invitation")
	command(centerCommand{Op: "invite", Team: "team", Target: "phone", After: 90})
	s.view.Teams[0].Imported = 25
	click("New messages only")
	present("Later invitations cannot include imported messages.", true)
	click("Send device invitation")
	command(centerCommand{Op: "invite", Team: "team", Target: "phone", After: 25})
	s.view.Teams[0].Owner = "laptop"
	present("Remove device", false)
	present("Invite a device", false)
	click("Leave team")
	click("Confirm")
	command(centerCommand{Op: "leave", Team: "team"})
	click("Devices")
	present("Sign out all CollabPanel sessions", false)
	click("Device and account security")
	click("Revoke device")
	click("Cancel")
	if len(commands) != 0 {
		t.Fatal("cancelled revocation was sent")
	}
	click("Sign out all CollabPanel sessions")
	if len(commands) != 0 {
		t.Fatal("all account sessions were signed out without confirmation")
	}
	click("Confirm")
	command(centerCommand{Op: "logoutAll"})
}

func TestCollabCenterSettingsLayouts(t *testing.T) {
	old := i18n.Language()
	i18n.SetLanguage("zh")
	t.Cleanup(func() { i18n.SetLanguage(old) })
	now := time.Date(2026, 12, 31, 14, 56, 0, 0, time.Local)
	for _, width := range []int{380, 860} {
		p := theme.Dark()
		s := &centerState{project: "project", connected: true, discoverable: true, view: centerView{User: "mine", Device: "a8146f21", AlmaID: "internal-identity", Now: now, Devices: []centerDevice{
			{Device: "a8146f21", User: "mine", Name: "工作站", Online: true, Until: now.Add(time.Minute)},
			{Device: "98a1d752", User: "riley", Name: "设计工作站", Online: true, Until: now.Add(time.Minute)},
			{Device: "00184927", User: "riley", Name: "笔记本"},
			{Device: "1acc33fa", User: "5796061b", Name: "平板"},
		}}}
		s.ui.tab = "devices"
		s.ui.expanded = map[string]bool{"riley": true}
		s.view.Teams = []centerTeam{{ID: "team", Name: "产品设计", Owner: s.view.Device, Generation: "active", Last: 43, Members: []centerMember{
			{Device: s.view.Device, User: "mine", Generation: "active"}, {Device: "98a1d752", User: "riley", Generation: "other"},
		}}, {ID: "team2", Name: "项目周会", Members: []centerMember{{Device: s.view.Device, User: "mine"}}}}
		s.view.Invites = []centerInvite{
			{ID: "one", Name: "视觉评审", From: "98a1d752", Target: s.view.Device, After: 32, Until: now.Add(time.Hour)},
			{ID: "two", Name: "项目周会", From: s.view.Device, Target: "1acc33fa", After: 5, Until: now.Add(2 * time.Hour)},
		}
		s.view.Migrations = []centerMigrationView{{ID: "6bf7d9a1", Title: "产品讨论", Kind: "team", Source: "7f68a271", Owner: "98a1d752", Status: "pending", Until: now.Add(time.Hour), Seats: []centerLegacySeat{
			{ID: "88e67411", Device: "98a1d752", Confirmed: true}, {ID: "bd0abae6", Device: s.view.Device},
		}}}
		s.ui.migrationRequest = "6bf7d9a1"
		s.selected = "team"
		s.ui.selectTeam(s.view.Teams[0])
		s.ui.manage = true
		s.ui.inviteDevice = "00184927"
		tt := ui.NewTester(func(c *ui.Context) {
			ui.Column(c).Fill().Padding(12).Background(p.Background).Children(func() {
				renderCenter(c, p, s, "Morgan · https://panel.test · mine", "Gitea: Morgan", map[string]string{"riley": "林晓"}, func(q centerCommand) { t.Fatalf("unexpected %s", q.Op) })
			})
		}, width, 1020)
		tt.SetRendering(true)
		tt.Frame()
		tt.Frame()
		tt.Advance(time.Second)
		tt.Frame()
		if _, ok := tt.Find(centerL("security", "Device and account security")); !ok {
			t.Fatal(tt.Texts())
		}
		name := "center-devices-dark"
		if width < 400 {
			name += "-narrow"
		}
		overviewShot(t, tt, name)
		for _, tab := range []struct{ key, label string }{{"teams", "发送设备邀请"}, {"invites", "在此设备上加入"}, {"migration", "在旧频道同意迁移"}} {
			s.ui.tab = tab.key
			tt.Frame()
			tt.Frame()
			tt.Advance(time.Second)
			tt.Frame()
			if _, ok := tt.Find(tab.label); !ok {
				t.Fatal(tab.key, tt.Texts())
			}
			overviewShot(t, tt, name+"-"+tab.key)
		}
	}
}

func TestCollabCenterChatRoute(t *testing.T) {
	a := &App{}
	a.collab.native.connected = true
	st := &collab.SessionState{Base: "https://panel.test/", Session: collab.SessionView{UserID: "member"}}
	a.collab.native.session = st
	team := centerTeam{ID: "group", Name: "Project chat", Generation: "first", Last: 2}
	at := time.Date(2026, 12, 31, 14, 36, 0, 0, time.Local)
	s := &centerState{project: "project", connected: true, selected: team.ID,
		view:     centerView{Device: "desk", User: "member", Teams: []centerTeam{team}, Devices: []centerDevice{{Device: "other", Name: "Laptop"}}},
		messages: []centerMessage{{Seq: 1, Device: "other", Text: "Only this team", At: at}, {Seq: 2, Device: "desk", Text: "Thanks!", At: at.Add(time.Minute)}}}
	s.binding = centerBinding{Scope: centerKey(st, s.project), Device: "desk"}
	a.collab.centers = map[string]*centerState{s.project: s}
	a.collab.native.projects = []collab.ProjectSummary{{ProjectID: s.project, Name: "Demo"}}
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Background(theme.Dark().Background).Children(func() {
			if a.cv.page == "" {
				a.centerChatRows(c, theme.Dark())
				return
			}
			if !a.cvPage(c, theme.Dark()) {
				t.Fatal("team route fell through to model chat")
			}
		})
	}, 720, 540)
	frame := func() { tt.Frame(); tt.Frame(); tt.Frame() }
	frame()
	if err := tt.Click(team.Name); err != nil {
		t.Fatal(err, tt.Texts())
	}
	frame()
	if a.current != "" || a.cvRoute() != s.chatRoute(team) {
		t.Fatal("not a scoped team page")
	}
	if _, ok := tt.Find("Only this team"); !ok {
		t.Fatal(tt.Texts())
	}
	overviewShot(t, tt, "center-chat-dark")
	a.settingsOpen, s.selected = true, "another-team"
	frame()
	if _, ok := tt.Find("Only this team"); ok || s.selected != "another-team" {
		t.Fatal("background page reclaimed team selection")
	}
	a.settingsOpen, s.selected = false, team.ID
	st.Session.UserID = "different"
	frame()
	if _, ok := tt.Find("Only this team"); ok {
		t.Fatal("content crossed accounts")
	}
	st.Session.UserID = "member"
	s.view.Teams[0].Generation = "rejoined"
	frame()
	if _, ok := tt.Find("Only this team"); ok {
		t.Fatal("old page followed a new membership")
	}
}

func TestCollabCenterDraftLifetime(t *testing.T) {
	s := &centerState{}
	a, b := centerTeam{ID: "a", Generation: "one"}, centerTeam{ID: "b", Generation: "two"}
	s.draft(a).text = "edited after send"
	s.draft(b).text = "other"
	s.centerConfirmed(centerCommand{Op: "send", Team: a.ID, Generation: a.Generation, Text: "original"})
	if s.draft(a).text != "edited after send" {
		t.Fatal("lost later edit")
	}
	s.pruneDrafts(centerView{Teams: []centerTeam{b}})
	if s.draft(a).text != "" || s.draft(b).text != "other" {
		t.Fatal("wrong draft removed on leave")
	}
	s.draft(a).refs = []centerRef{{Kind: "file", ID: "old"}}
	a.Generation = "rejoined"
	s.pruneDrafts(centerView{Teams: []centerTeam{a, b}})
	if len(s.draft(a).refs) != 0 {
		t.Fatal("attachment crossed membership")
	}
	s.disconnect()
	if s.draft(b).text != "" {
		t.Fatal("draft survived disconnect")
	}
}

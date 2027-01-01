//go:build !js

package app

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabCenterMessageMenus(t *testing.T) {
	a, s, team, _ := centerPickerFixture(t)
	now := time.Date(2026, 2, 3, 12, 0, 0, 0, time.UTC)
	const other = "riley-laptop-long-id"
	team.Last = 4
	team.Members = []centerMember{{User: s.view.User, Device: s.view.Device}, {User: "riley", Device: other}}
	s.view.Teams[0] = team
	s.view.Devices = []centerDevice{{User: "riley", Device: other, Name: "Riley's laptop"}}
	s.messages = []centerMessage{
		{Seq: 1, Device: other, Text: "Release notes are ready.", At: now},
		{Seq: 2, Device: other, At: now.Add(time.Second), Refs: []centerRef{{Kind: "file", Project: s.project, ID: "file", Title: "release-notes.txt"}}},
		{Seq: 3, Device: s.view.Device, Text: "I'll check them now.", At: now, CanRetract: true},
		{Seq: 4, Device: s.view.Device, Text: "Hidden", At: now, Retracted: true},
	}
	var commands []centerCommand
	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() {
			a.centerConversation(c, p, s, team, func(q centerCommand) { commands = append(commands, q) })
		})
	}, 1040, 810)
	tt.Frame()
	tt.Frame()
	open := func(label string) []string {
		t.Helper()
		if err := tt.RightClick(label); err != nil {
			t.Fatal(err, tt.Texts())
		}
		return tt.Menu()
	}
	choose := func(label string) {
		t.Helper()
		if err := tt.ChooseMenuItem(label); err != nil {
			t.Fatal(err, tt.Menu())
		}
		tt.Frame()
		tt.Frame()
	}

	menu := open("Release notes are ready.")
	if !slices.Contains(menu, "Copy message text") || slices.Contains(menu, "Withdraw message") {
		t.Fatal("unexpected menu for another member's message:", menu)
	}
	choose("Copy message text")
	if got := tt.Clipboard(); got != s.messages[0].Text {
		t.Fatalf("copied %q, want %q", got, s.messages[0].Text)
	}

	// A grouped continuation without an avatar or text still owns its
	// message menu, even when the pointer is on its clickable reference.
	const card = "File · release-notes.txt"
	menu = open(card)
	if !slices.Contains(menu, "Mention sender") || slices.Contains(menu, "Copy message text") {
		t.Fatal("unexpected menu for reference-only row:", menu)
	}
	choose("Quote message")
	open(card)
	choose("Mention sender")
	draft := s.draft(team)
	if len(draft.refs) != 2 ||
		!centerSameRef(draft.refs[0], centerRef{Kind: "message", Project: s.project, ID: "2"}) ||
		!centerSameRef(draft.refs[1], centerRef{Kind: "member", Project: s.project, ID: "riley", Device: other}) ||
		draft.text != "" || len(commands) != 0 {
		t.Fatalf("menu must stage only the selected message and verified sender: draft=%+v commands=%+v", draft, commands)
	}

	if tt.HasText("Withdraw message") || !slices.Contains(open("I'll check them now."), "Withdraw message") {
		t.Fatal("withdrawal belongs only in the sender's context menu")
	}
	choose("Withdraw message")
	if len(commands) != 0 {
		t.Fatal("right-click withdrew a message without confirmation")
	}
	centerPickerClick(t, tt, "Cancel")
	if len(commands) != 0 {
		t.Fatal("cancel dispatched withdrawal")
	}
	open("I'll check them now.")
	choose("Withdraw message")
	centerPickerClick(t, tt, "Confirm")
	if len(commands) != 1 || commands[0].Op != "retract" || commands[0].Seq != 3 || commands[0].Team != team.ID {
		t.Fatal("confirmation did not withdraw the selected message:", commands)
	}
	if menu := open("Message withdrawn."); slices.Contains(menu, "Quote message") || slices.Contains(menu, "Copy message text") {
		t.Fatal("withdrawn row exposed content actions:", menu)
	}
}

func TestCollabCenterAvatarMenu(t *testing.T) {
	a, s, team, posts := centerPickerFixture(t)
	now := time.Date(2026, 2, 3, 12, 0, 0, 0, time.UTC)
	const other = "riley-laptop-long-id"
	team.Last, team.Owner = 1, other
	team.Members = []centerMember{{User: s.view.User, Device: s.view.Device}, {User: "riley", Device: other}}
	s.view.Teams[0] = team
	s.view.Now = now
	s.view.Devices = []centerDevice{{User: "riley", Device: other, Name: "Riley's laptop", Online: true, Until: now.Add(time.Minute)}}
	s.messages = []centerMessage{{Seq: 1, Device: other, Text: "This is the first message.", At: now}}
	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.centerConversation(c, p, s, team, nil) })
	}, 1040, 810)
	tt.Frame()
	tt.Frame()
	open := func() {
		t.Helper()
		line, ok := tt.Find("Riley's laptop · " + cpShortID(other))
		if !ok {
			t.Fatal("sender name not visible:", tt.Texts())
		}
		tt.RightClickAt(line.X-botIMAvatarGap-botIMAvatar/2, line.Y+line.H/2)
	}
	choose := func(label string) {
		t.Helper()
		if err := tt.ChooseMenuItem(label); err != nil {
			t.Fatal(err, tt.Menu())
		}
		tt.Frame()
		tt.Frame()
	}

	open()
	if slices.Contains(tt.Menu(), "Quote message") {
		t.Fatal("avatar got the message menu instead of member actions")
	}
	choose("Copy visible device ID")
	if got := tt.Clipboard(); got != cpShortID(other) {
		t.Fatal("avatar menu copied an identifier other than the visible one:", got)
	}
	open()
	choose("Mention member")
	d := s.draft(team)
	want := centerRef{Kind: "member", Project: s.project, ID: "riley", Device: other}
	if len(d.refs) != 1 || !centerSameRef(d.refs[0], want) {
		t.Fatalf("avatar mention staged the wrong team seat: %+v", d.refs)
	}
	open()
	choose("Member information")
	centerPickerAwait(t, posts)()
	detail := s.resources.detail
	if detail == nil || !centerSameRef(detail.item.Ref, want) || !strings.Contains(detail.item.Body, "Owner\nOnline") {
		t.Fatalf("avatar did not open authorized member details: %+v", detail)
	}

	r := a.centerReader(s, team)
	want.ID = s.view.User
	if info := r.memberInfo(want); info != "" {
		t.Fatal("member info accepted another account's device")
	}
}

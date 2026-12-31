//go:build !js

package app

import (
	"fmt"
	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCollabCenterCompletionAtCaret(t *testing.T) {
	for _, tc := range []struct{ input, kind, query string }{
		{"查找@2025", "mention", "2025"}, {"@/20(24|25).*go$/", "mention", "/20(24|25).*go$/"}, {"#128", "pr", "128"}, {"#PR:128", "pr", "128"}, {"#PR:{修复}", "pr", "修复"}, {"#FILES:{src/team docs/a.md}", "code", "src/team docs/a.md"}, {"#folders:{docs/2025}", "folder", "docs/2025"}, {"#FILES/FOLDERS:{2025}", "paths", "2025"}, {"#FILES:{src/m", "code", "src/m"}, {"#", "shortcut", ""}, {"https://forge.test/r/a#L1", "", ""}, {"x@y.example", "", ""}, {"#42 done", "", ""},
	} {
		got := centerCompletionAt(tc.input, utf8.RuneCountInString(tc.input))
		if got.kind != tc.kind || got.query != tc.query {
			t.Errorf("%q: got %q %q", tc.input, got.kind, got.query)
		}
	}
	_, s, team, _ := centerPickerFixture(t)
	d := s.draft(team)
	d.text = "请检查 #FILES:{main.go} 的改动"
	s.resources.picker.quick = centerCompletionAt(d.text, utf8.RuneCountInString("请检查 #FILES:{main.go"))
	s.replaceCompletion(team, "")
	if d.text != "请检查  的改动" {
		t.Fatal(d.text)
	}
}

func TestCollabCenterCompletionOverlay(t *testing.T) {
	a, s, team, posts := centerPickerFixture(t)
	team.Members = []centerMember{{User: centerReadTestUser, Device: "desk"}}
	s.view.Teams[0] = team
	panel := centerPanelTestReader(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/snapshot":
			fmt.Fprintf(w, `{"projectId":%q,"name":"Home Project","assignableMembers":[{"userId":%q,"userName":"Ada2025"}]}`, s.project, centerReadTestUser)
		case "/api/projects/" + team.DefaultProject + "/description":
			fmt.Fprintf(w, `{"attachments":[{"fileId":%q,"name":"Report 2025.pdf"},{"fileId":%q,"name":"2025-budget.xlsx"}]}`, centerReadTestFile, centerReadTestParent)
		case "/api/projects/" + team.DefaultProject + "/announcements", "/api/projects/" + team.DefaultProject + "/knowledge":
			fmt.Fprint(w, `{"items":[]}`)
		default:
			t.Error("unexpected request", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	a.collab.native.session.Client = panel.client
	p := theme.Dark()
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Padding(12).Background(p.Background).Children(func() {
			a.centerConversation(c, p, s, team, func(q centerCommand) { t.Fatalf("autocomplete sent %s", q.Op) })
		})
	}, 880, 570)
	tt.SetRendering(true)
	frame := func() { tt.Frame(); tt.Frame() }
	centerPickerClick(t, tt, "Message")
	tt.Type("Review @2025")
	frame()
	tt.Key(0, ui.KeyEnter)
	frame()
	centerPickerAwait(t, posts)()
	frame()
	texts := strings.Join(tt.Texts(), " ")
	if !strings.Contains(texts, "Ada2025") || !strings.Contains(texts, "Report 2025.pdf") {
		t.Fatal(texts)
	}
	overviewShot(t, tt, "team-quick-2025")
	tt.Key(0, ui.KeyDown)
	frame()
	tt.Key(0, ui.KeyUp)
	frame()
	tt.Key(0, ui.KeyEnter)
	frame()
	centerPickerAwait(t, posts)()
	frame()
	d := s.draft(team)
	if len(d.refs) != 1 || d.refs[0].ID != centerReadTestUser || d.text != "Review " {
		t.Fatalf("wrong keyboard selection: %+v", d)
	}
	tt.Type("#")
	frame()
	overviewShot(t, tt, "team-quick-gitea")
	tt.Key(0, ui.KeyDown)
	frame()
	tt.Key(0, ui.KeyEnter)
	frame()
	if d.text != "Review #FILES:{}" {
		t.Fatalf("wrong shortcut %q", d.text)
	}
	tt.Type("src")
	frame()
	if d.text != "Review #FILES:{src}" {
		t.Fatalf("caret outside braces: %s", d.text)
	}
	tt.Key(0, ui.KeyEscape)
	frame()
	if s.resources.picker.open || len(d.refs) != 1 {
		t.Fatal("escape modified selection or kept menu open")
	}
}

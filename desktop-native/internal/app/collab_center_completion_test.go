//go:build !js

package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabCenterCompletionAtCaret(t *testing.T) {
	for _, tc := range []struct{ input, kind, query string }{
		{"查找@2025", "mention", "2025"}, {"@/20(24|25).*go$/", "mention", "/20(24|25).*go$/"},
		{"@MEMBERS:Ana", "member", "Ana"}, {"@bots:", "bot", ""}, {"@FILES:report", "file", "report"},
		{"#128", "pr", "128"}, {"#PR:128", "pr", "128"}, {"#PR:", "pr", ""}, {"#PR:修复", "pr", "修复"},
		{"#FILES:src/team docs/a.md", "code", "src/team docs/a.md"}, {"#folders:docs/2025", "folder", "docs/2025"},
		{"#FILES/FOLDERS:2025", "paths", "2025"}, {"#FILES:src/m", "code", "src/m"},
		{"#", "shortcut", ""}, {"https://forge.test/r/a#L1", "", ""}, {"x@y.example", "", ""}, {"#42 done", "", ""},
	} {
		got := centerCompletionAt(tc.input, utf8.RuneCountInString(tc.input))
		if got.kind != tc.kind || got.query != tc.query {
			t.Errorf("%q: got %q %q", tc.input, got.kind, got.query)
		}
	}
	_, s, team, _ := centerPickerFixture(t)
	d := s.draft(team)
	d.text = "请检查 #FILES:main.go 的改动"
	s.resources.picker.quick = centerCompletionAt(d.text, utf8.RuneCountInString("请检查 #FILES:main.go"))
	s.replaceCompletion(team, "")
	if d.text != "请检查  的改动" {
		t.Fatal(d.text)
	}
}

func TestCollabCenterQuickSearchExplicitBots(t *testing.T) {
	r := newCenterBotTest(t, false).job.reader
	got, err := r.quickSearch(t.Context(), r.home, "bot", "")
	if err != nil || len(got) != 2 || got[0].Kind != "bot" || got[1].Kind != "bot" {
		t.Fatalf("Bot-only query: %+v, %v", got, err)
	}
}

func TestCollabCenterCompletionOverlay(t *testing.T) {
	a, s, team, posts := centerPickerFixture(t)
	team.Members = []centerMember{{User: centerReadTestUser, Device: "desk", UserName: "Ada2025"}, {User: "other", Device: "mobile", UserName: "Ben2025"}}
	s.view.Teams[0] = team
	const host = "https://gitea.test"
	s.view.Devices = []centerDevice{{Device: "desk", Name: "Studio"}}
	panel := centerPanelTestReader(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/projects/" + team.DefaultProject + "/association":
			fmt.Fprintf(w, `{"userId":%q,"projectId":%q,"repositoryId":"42","repositoryUrl":"https://gitea.test/org/demo","bindingId":"binding"}`, s.view.User, team.DefaultProject)
		case "/api/account/gitea":
			fmt.Fprint(w, `{"linked":true,"userName":"dev"}`)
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
	a.collab.native.session.GiteaBase = host
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q api.CodeQuery
		if json.NewDecoder(r.Body).Decode(&q) != nil {
			t.Error("bad query")
			return
		}
		out := api.CodePage{Provider: "gitea", Host: host, Repo: "org/demo", Repository: "42", User: "dev", Account: "9"}
		switch q.Kind {
		case "identity":
		case "pulls":
			out.Rows = []api.CodeRow{{Kind: "pull", Number: "12", Label: "#12 Release 2025"}, {Kind: "pull", Number: "7", Label: "#7 Docs"}}
		default:
			t.Error("unexpected repo operation", q.Kind)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer forge.Close()
	a.client = api.NewClient(forge.URL)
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
	if !strings.Contains(texts, "Ada2025") || !strings.Contains(texts, "Report 2025.pdf") || !strings.Contains(texts, "Release 2025") {
		t.Fatal(texts)
	}
	rows := s.resources.picker.results
	if len(rows) != 5 || rows[0].Kind != "member" || rows[1].Kind != "member" || rows[2].Kind != "file" || rows[3].Kind != "file" || rows[4].Kind != "pr" {
		t.Fatal(rows)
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
	tt.Type("PR:")
	frame()
	centerPickerAwait(t, posts)()
	frame()
	rows = s.resources.picker.results
	if len(rows) != 2 || rows[0].Kind != "pr" || rows[1].Kind != "pr" {
		t.Fatalf("explicit PR leaked other types: %+v", rows)
	}
	overviewShot(t, tt, "team-quick-pr")
	for range 3 {
		tt.Key(0, ui.KeyBackspace)
		frame()
	}
	tt.Key(0, ui.KeyEnter)
	frame()
	if d.text != "Review #FILES:" {
		t.Fatalf("wrong shortcut %q", d.text)
	}
	tt.Type("src")
	frame()
	if d.text != "Review #FILES:src" {
		t.Fatalf("caret not after colon: %s", d.text)
	}
	tt.Key(0, ui.KeyEscape)
	frame()
	if s.resources.picker.open || len(d.refs) != 1 {
		t.Fatal("escape modified selection or kept menu open")
	}
}

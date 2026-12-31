//go:build !js

package app

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func centerPickerFixture(t *testing.T) (*App, *centerState, centerTeam, chan func()) {
	t.Helper()
	lang := i18n.Language()
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(lang) })
	const home = "11111111-1111-1111-1111-111111111111"
	const linked = "22222222-2222-2222-2222-222222222222"
	session := &collab.SessionState{Base: "https://panel.test/", Session: collab.SessionView{UserID: "member"}}
	team := centerTeam{ID: "team", Name: "Readers", Generation: "first", Projects: []string{home, linked}, DefaultProject: linked}
	s := &centerState{project: home, connected: true, selected: team.ID,
		binding: centerBinding{Scope: centerKey(session, home), Device: "desk"},
		view:    centerView{Device: "desk", User: "member", Resources: true, Teams: []centerTeam{team}}}
	s.resources.ctx, s.resources.cancel = context.WithCancel(context.Background())
	t.Cleanup(s.resources.cancel)
	posts := make(chan func(), 8)
	a := &App{post: func(f func()) { posts <- f }}
	a.cv.page = s.chatRoute(team)
	a.collab.centers = map[string]*centerState{home: s}
	a.collab.native.connected = true
	a.collab.native.session = session
	a.collab.native.projects = []collab.ProjectSummary{{ProjectID: home, Name: "Home Project"}, {ProjectID: linked, Name: "Other Project"}}
	return a, s, team, posts
}

func centerPickerAwait[T any](t *testing.T, channel <-chan T) T {
	t.Helper()
	select {
	case value := <-channel:
		return value
	case <-time.After(2 * time.Second):
		t.Fatal("picker did not complete")
		var zero T
		return zero
	}
}

func centerPickerClick(t *testing.T, view *ui.Tester, label string) {
	t.Helper()
	view.Frame()
	view.Frame()
	if err := view.Click(label); err != nil {
		t.Fatal(err, view.Texts())
	}
	view.Frame()
	view.Frame()
}

func TestCollabCenterPickerNativeMentions(t *testing.T) {
	a, s, team, posts := centerPickerFixture(t)
	draft := s.draft(team)
	p := theme.Dark()
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Background(p.Background).Children(func() {
			a.centerConversation(c, p, s, team, func(q centerCommand) { t.Fatalf("unexpected dispatch %s", q.Op) })
		})
	}, 700, 460)
	centerPickerClick(t, tt, "Message")
	tt.Type("Please review @every")
	tt.Frame()
	tt.Frame()
	centerPickerAwait(t, posts)()
	centerPickerClick(t, tt, "Add @everyone")
	centerPickerAwait(t, posts)()
	tt.Frame()
	if len(draft.refs) != 1 || draft.refs[0].Kind != "everyone" || draft.refs[0].Project != s.project || draft.text != "Please review " {
		t.Fatalf("mention must attach a team-scoped ref without rewriting the prose: %+v", draft)
	}
	if _, ok := tt.Find("Add @everyone"); ok {
		t.Fatal("picker stayed open after a resolved mention")
	}
}

func TestCollabCenterPickerNativeProjectSwitch(t *testing.T) {
	a, s, team, _ := centerPickerFixture(t)
	a.centerOpenPicker(s, team, "link", "")
	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.centerPickerUI(c, p, s, team) })
	}, 700, 560)
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("Other Project (default)"); !ok {
		t.Fatal(tt.Texts())
	}
	centerPickerClick(t, tt, "Reference project")
	centerPickerClick(t, tt, "Home Project")
	if s.resources.picker.project != s.project {
		t.Fatal("selection did not switch the project for link lookup")
	}
	// Switch is for this catalog, not a mutation of the team's default.
	centerPickerClick(t, tt, "Close picker")
	a.centerOpenPicker(s, team, "link", "")
	if s.resources.picker.project != team.DefaultProject {
		t.Fatal("reopening did not use the team's default project")
	}
}

func TestCollabCenterPickerNativeChildFilter(t *testing.T) {
	a, s, team, _ := centerPickerFixture(t)
	state := &s.resources.picker
	state.openFor(team.DefaultProject, "folder", "")
	state.parent = centerRef{Kind: "folder", Project: team.DefaultProject, Title: "src"}
	state.results = []centerRef{
		{Kind: "code", Project: team.DefaultProject, Title: "driver.go", Path: "src/driver.go"},
		{Kind: "code", Project: team.DefaultProject, Title: "camera.go", Path: "src/camera.go"},
	}
	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.centerPickerUI(c, p, s, team) })
	}, 700, 560)
	centerPickerClick(t, tt, "Search this item's children")
	tt.Type("driver")
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("Add driver.go"); !ok {
		t.Fatal(tt.Texts())
	}
	if _, ok := tt.Find("Add camera.go"); ok {
		t.Fatal("filter leaked a nonmatching child")
	}
	centerPickerClick(t, tt, "Clear search")
	if _, ok := tt.Find("Add camera.go"); !ok {
		t.Fatal("clearing the query did not restore the directory contents", tt.Texts())
	}
}

func TestCollabCenterPickerNativeProjectChildBeyondPreview(t *testing.T) {
	a, s, team, posts := centerPickerFixture(t)
	const lateTitle = "Calibrate midnight sensor"
	var nodes strings.Builder
	for i := 1; i <= 81; i++ {
		if i > 1 {
			nodes.WriteByte(',')
		}
		title := fmt.Sprintf("Earlier task %d", i)
		if i == 81 {
			title = lateTitle
		}
		fmt.Fprintf(&nodes, `{"id":"abcdef00-abcd-4abc-8a00-%012d","title":%q,"version":"1"}`, i, title)
	}
	var attachments strings.Builder
	for i := 0; i < 41; i++ {
		fmt.Fprintf(&attachments, `{"fileId":%q,"name":"Earlier schedule.pdf"},`, centerReadTestFile)
	}
	fmt.Fprintf(&attachments, `{"fileId":%q,"name":"Earlier plan.pdf"}`, centerReadTestParent)
	project := team.DefaultProject
	reader := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/api/snapshot" && req.URL.Query().Get("projectId") == project:
			fmt.Fprintf(w, `{"projectId":%q,"name":"Other Project","nodes":[%s]}`, project, nodes.String())
		case req.URL.Path == "/api/projects/"+project+"/description":
			fmt.Fprintf(w, `{"text":"Equipment maintenance","attachments":[%s]}`, attachments.String())
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	})
	a.collab.native.session.Client = reader.client
	a.centerOpenPicker(s, team, "project", "")
	centerPickerAwait(t, posts)()
	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.centerPickerUI(c, p, s, team) })
	}, 700, 560)
	centerPickerClick(t, tt, "Browse")
	centerPickerAwait(t, posts)()
	tt.Frame()
	const lateAdd = "Add " + lateTitle
	if _, ok := tt.Find(lateAdd); ok {
		t.Fatal("late task unexpectedly appeared in the bounded preview")
	}
	centerPickerClick(t, tt, "Search this item's children")
	tt.Type("midnight")
	tt.Frame()
	tt.Frame()
	centerPickerAwait(t, posts)()
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find(lateAdd); !ok {
		t.Fatal("authorized 81st task missing from project-child search", tt.Texts())
	}
	centerPickerClick(t, tt, "Clear search")
	centerPickerClick(t, tt, "Search this item's children")
	tt.Type("Earlier")
	tt.Frame()
	tt.Frame()
	centerPickerAwait(t, posts)()
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("Add Earlier schedule.pdf"); !ok {
		t.Fatal("task matches crowded out project attachments", tt.Texts())
	}
	var files int
	for _, ref := range s.resources.picker.results {
		if ref.Kind == "file" {
			files++
		}
	}
	if files != 2 {
		t.Fatalf("expected the two distinct matching files, got %d", files)
	}
}

func TestCollabCenterPickerDropsLateSearch(t *testing.T) {
	a, s, team, posts := centerPickerFixture(t)
	p := &s.resources.picker
	p.openFor(team.DefaultProject, "link", "")
	oldStarted := make(chan context.Context, 1)
	releaseOld := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseOld) }) }
	t.Cleanup(release)
	apply := func(r centerResource, _ error) { p.results = r.Children }
	a.centerPickerQueue(s, team, 0, func(ctx context.Context) (centerResource, error) {
		oldStarted <- ctx
		<-releaseOld
		return centerResource{Children: []centerRef{{Title: "Wrong project"}}}, nil
	}, apply)
	ctx := centerPickerAwait(t, oldStarted)
	p.openFor(s.project, "link", "")
	a.centerPickerQueue(s, team, 0, func(context.Context) (centerResource, error) {
		return centerResource{Children: []centerRef{{Title: "Current project"}}}, nil
	}, apply)
	centerPickerAwait(t, ctx.Done())
	// Let a cancelled read finish, which must release the next lookup without
	// publishing any result from its old project.
	release()
	centerPickerAwait(t, posts)()
	if len(p.results) != 0 {
		t.Fatalf("cancelled result crossed the project gate: %+v", p.results)
	}
	centerPickerAwait(t, posts)()
	if len(p.results) != 1 || p.results[0].Title != "Current project" {
		t.Fatalf("newest lookup did not win: %+v", p.results)
	}
}

func TestCollabCenterPickerGitLinkAndRange(t *testing.T) {
	link := "https://gitea.test/forge/mo/demo/src/commit/abcdef0123456789/src/main.go#L4-L9"
	if got := centerPickerGitLink("See [code](" + link + ")。"); got != link {
		t.Fatalf("lost Git URL or line fragment: %q", got)
	}
	if got := centerPickerGitLink("https://gitea.test/mo/demo/settings https://user:secret@gitea.test/mo/demo/pulls/4"); got != "" {
		t.Fatalf("unstructured/credential-bearing link produced a suggestion: %q", got)
	}
	const email = "mail somebody@example.test"
	if got := centerCompletionAt(email, utf8.RuneCountInString(email)).token; got != "" {
		t.Fatalf("email address became a typed mention: %q", got)
	}
	code := centerRef{Kind: "code", Project: "linked", Repo: "mo/demo", Version: "commit", Anchor: "binding", Path: "main.go"}
	ref, ok := centerPickerLineRef(code, "4", "9")
	if !ok || ref.Kind != "lines" || ref.Start != 4 || ref.End != 9 || ref.Project != code.Project || ref.Path != code.Path || ref.Version != code.Version || ref.Anchor != code.Anchor {
		t.Fatalf("line range lost its pinned file: %+v", ref)
	}
	if _, ok := centerPickerLineRef(code, "9", "4"); ok {
		t.Fatal("accepted a reversed line range")
	}
}

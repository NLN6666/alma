//go:build !js

package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabCenterManageChat(t *testing.T) {
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "")
	for _, width := range []int{1024, 530} {
		a, s, team, posts := centerPickerFixture(t)
		s.ctx = t.Context()
		s.view.Device = qwPaUUID()
		s.binding.Device, s.binding.Name = s.view.Device, "Studio"
		local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/bots":
				if r.URL.Query().Get("includeDefaultModel") != "1" {
					t.Error("picker did not request the configured default")
				}
				fmt.Fprint(w, `{"defaultModel":"plugin:openai-codex-auth:openai-codex:codex:v2","bots":[{"id":"b1","slug":"reviewer","enabled":true,"model":"local:test:7b"},{"id":"b2","slug":"writer","enabled":true}]}`)
			case "/api/rooms":
				fmt.Fprint(w, `{"rooms":[]}`)
			case "/api/providers":
				fmt.Fprint(w, `[{"id":"local","name":"Studio","type":"custom","baseUrl":"http://localhost:1234/v1","enabled":true,"models":["test:7b","other"]},{"id":"plugin:openai-codex-auth:openai-codex","type":"plugin","pluginId":"openai-codex-auth","authType":"oauth","isAuthenticated":true,"enabled":true,"models":["codex:v2"]}]`)
			default:
				t.Errorf("unexpected local request: %s", r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(local.Close)
		a.client = api.NewClient(local.URL)
		team.Members = []centerMember{{User: s.view.User, Device: s.view.Device, UserName: "Ada"}}
		s.view.Teams[0] = team
		s.name = "Studio"
		p := theme.Dark()
		tt := ui.NewTester(func(c *ui.Context) {
			ui.Column(c).Fill().Background(p.Background).Children(func() {
				a.centerConversation(c, p, s, team, func(q centerCommand) { t.Fatalf("unexpected write: %s", q.Op) })
			})
		}, width, 620)
		tt.SetRendering(true)
		click := func(label string) { centerPickerClick(t, tt, label) }
		click("Manage team")
		if !strings.Contains(strings.Join(tt.Texts(), " "), "Studio") {
			t.Fatal(tt.Texts())
		}
		if width > 760 {
			overviewShot(t, tt, "team-management")
		} else {
			overviewShot(t, tt, "team-management-narrow")
		}
		click("Projects and repositories")
		for _, label := range []string{"Home Project", "Other Project"} {
			if !strings.Contains(strings.Join(tt.Texts(), " "), label) {
				t.Fatal(tt.Texts())
			}
		}
		click("Back")
		click("Members and permissions")
		if !strings.Contains(strings.Join(tt.Texts(), " "), "Ada") || !strings.Contains(strings.Join(tt.Texts(), " "), "Only the owner") {
			t.Fatal(tt.Texts())
		}
		click("Back")
		click("Bot tools and project access")
		click("Connect a personal Bot")
		click("Set up Bot host")
		centerPickerAwait(t, posts)()
		click("Choose a personal Bot or room")
		click("@reviewer")
		click("Choose the model to use")
		click("Use the Bot’s own model · test:7b")
		if !strings.Contains(strings.Join(tt.Texts(), " "), "Selected model: Studio · test:7b") {
			t.Fatal(tt.Texts())
		}
		if width > 760 {
			tt.Advance(time.Second)
			tt.Frame()
			overviewShot(t, tt, "team-host")
		}
		click("Use the Bot’s own model · test:7b")
		click("Studio · other")
		if !strings.Contains(strings.Join(tt.Texts(), " "), "Selected model: Studio · other") {
			t.Fatal(tt.Texts())
		}
		click("@reviewer")
		click("@writer")
		click("Choose the model to use")
		click("Use global default · codex:v2")
		f := a.collab.clusters[s.project].hostForm
		target := f.target(f.choice(), f.model)
		if !f.policy("panel", "user", s.project, f.choice(), target).InheritGlobalModel || target.ProviderID != clusterCodexID || !strings.Contains(strings.Join(tt.Texts(), " "), "Selected model: OpenAI Codex (OAuth) · codex:v2") {
			t.Fatal(tt.Texts())
		}
		tt.Advance(time.Second)
		tt.Frame()
		overviewShot(t, tt, "team-global-codex")
		click("Use global default · codex:v2")
		click("OpenAI Codex (OAuth) · codex:v2")
		if f.model != clusterCodexID+":codex:v2" {
			t.Fatal("explicit Codex selection stayed tied to global preference")
		}
		click("Cancel")
		click("Close team settings")
		if _, ok := tt.Find("Message"); !ok {
			t.Fatalf("chat not restored: %v", tt.Texts())
		}
	}
}

func TestCollabCenterManageBotPermissions(t *testing.T) {
	old := cvLocalPath
	path := filepath.Join(t.TempDir(), "prefs.json")
	cvLocalPath = func() string { return path }
	t.Cleanup(func() { cvLocalPath = old })
	a, s, _, _ := centerPickerFixture(t)
	f := newCenterBotTest(t, false)
	j := f.job
	r := j.reader
	team := r.team
	s.project, s.selected, s.view = r.home, team.ID, r.view
	a.collab.native.session.Base = r.panel
	a.collab.native.session.Client = r.client
	a.collab.native.session.Session.UserID = r.user
	a.client = r.local
	s.binding.Scope = centerKey(a.collab.native.session, r.home)
	s.binding.Device = s.view.Device
	a.collab.centers = map[string]*centerState{r.home: s}
	a.collab.clusters = map[string]*projectCluster{r.home: {ctx: t.Context(), policy: j.policy, view: r.cluster}}
	a.cv.page = s.chatRoute(team)
	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { v := centerControls{c: c, p: p, s: s}; v.botAccess(a, team) })
	}, 340, 710)
	tt.SetRendering(true)
	j.grants = s.botGrants(team, j.policy, j.bot.ID)
	if !j.policyOK(t.Context()) {
		t.Fatal("initially denied")
	}
	centerPickerClick(t, tt, "Read files and knowledge")
	overviewShot(t, tt, "team-access")
	if j.policyOK(t.Context()) {
		t.Fatal("pending approval survived permission change")
	}
	s.resources.grants = nil
	j.grants = s.botGrants(team, j.policy, j.bot.ID)
	if _, _, err := j.generate(t.Context()); err == nil || len(f.requests) > 0 {
		t.Fatal("blocked evidence sent to model")
	}
	if !s.botGrants(team, j.policy, "another").allows("files") {
		t.Fatal("another Bot lost access")
	}
	centerPickerClick(t, tt, "Read files and knowledge")
	j.grants = s.botGrants(team, j.policy, j.bot.ID)
	if !j.policyOK(t.Context()) {
		t.Fatal("permission not restored")
	}
	for _, tc := range []struct{ kind, key string }{{"message", "messages"}, {"node", "tasks"}, {"pr", "repo"}, {"folder", "repo"}, {"knowledge", "files"}, {"file", "project:linked"}} {
		probe := j
		probe.source.Refs = []centerRef{j.bot, {Kind: tc.kind, Project: "linked"}}
		probe.grants = &centerBotGrants{ctx: t.Context(), blocked: map[string]bool{tc.key: true}}
		if probe.allowedInputs() {
			t.Fatal(tc)
		}
	}
	j.grants = &centerBotGrants{ctx: t.Context(), blocked: map[string]bool{"post": true, "comment": true}}
	if j.teamPublishable(centerBotSnapshot{}) || j.reviewable(centerBotSnapshot{}, j.source.Refs[3]) {
		t.Fatal("blocked publication offered")
	}

	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "")
	j.policy.policy.Endpoint = "https://models.example.invalid/v1/chat/completions"
	approval := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() {
			a.centerBotActions(c, p, s, team, j.source)
			a.centerBotPanel(c, p, s, team)
		})
	}, 660, 510)
	approval.SetRendering(true)
	centerPickerClick(t, approval, "Ask @fixture-reviewer to reply")
	overviewShot(t, approval, "team-remote-consent")
	if !strings.Contains(strings.Join(approval.Texts(), " "), j.policy.policy.Endpoint) || !approval.HasText("Allow this remote call") || approval.HasText("Allow this local model call") {
		t.Fatal(approval.Texts())
	}
	centerPickerClick(t, approval, "Discard draft")
	if s.resources.bots.job != nil || len(f.requests) > 0 {
		t.Fatal("cancelled consent reached inference")
	}
}

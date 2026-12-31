//go:build !js

package app

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type centerBotTest struct {
	job           centerBotRun
	requests      chan centerBotPayload
	writes        atomic.Int32
	revoked       atomic.Bool
	retract       atomic.Bool
	revokeOnRun   atomic.Bool
	localOnly     atomic.Bool
	disableInRead atomic.Bool
	botDisabled   atomic.Bool
	limitedTask   atomic.Bool
	limitedParent atomic.Bool
}

func newCenterBotTest(t *testing.T, taskOnly bool) *centerBotTest {
	t.Helper()
	t.Setenv("ALMA_SWARM_FILE", filepath.Join(t.TempDir(), "bot-test.json"))
	t.Setenv("ALMA_DISABLE_SWARM", "")
	user, project := centerReadTestUser, centerReadTestProject
	device, authorDevice, authorUser := qwPaUUID(), qwPaUUID(), qwPaUUID()
	seat, clusterDevice, presence := qwPaUUID(), qwPaUUID(), qwPaUUID()
	centerPresence, profile := qwPaUUID(), qwPaUUID()
	bot := centerRef{Kind: "bot", Project: project, ID: "fixture-reviewer", Device: seat}
	document := []byte("Valve 2 was left open. The expected pressure is 17 kPa.")
	archive := func() []byte {
		var b bytes.Buffer
		writer := zip.NewWriter(&b)
		for _, item := range [][2]string{
			{"evidence/pressure.txt", "A second gauge recorded 18 kPa."},
			{"evidence/notes.md", "Sample B had 2 minutes of warm-up."},
			{"unselected.txt", "OUTSIDE_SELECTED_FOLDER"},
		} {
			file, err := writer.Create(item[0])
			if err != nil {
				t.Fatal(err)
			}
			if _, err = file.Write([]byte(item[1])); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}()
	folderID := qwPaUUID()
	makeFile := func(id, path string, data []byte) centerRef {
		hash := sha256.Sum256(data)
		return centerRef{Kind: "file", Project: project, ID: id, Version: hex.EncodeToString(hash[:]), Path: path}
	}
	node := centerRef{Kind: "node", Project: project, ID: centerReadTestNode, Version: "7"}
	source := centerMessage{
		Seq: 1, Device: authorDevice, Text: "Summarize the measured pressure.",
		Refs: []centerRef{bot, makeFile(centerReadTestFile, "", document), makeFile(folderID, "evidence", archive), node},
	}
	if taskOnly {
		source.Refs = []centerRef{bot, node}
	}
	team := centerTeam{
		ID: qwPaUUID(), Name: "Pressure testing", Generation: qwPaUUID(), Last: 1,
		Members: []centerMember{{User: user, Device: device}, {User: authorUser, Device: authorDevice}},
	}
	now := time.Now().UTC()
	cluster := clusterView{
		Project: project, User: user, DeviceID: clusterDevice, Presence: presence,
		Now: now, Until: now.Add(time.Minute), Interval: 15,
		Nodes: []clusterNode{
			{User: user, Name: "This device", DeviceID: clusterDevice, Seat: seat, Bots: 1, Roster: bot.ID},
			{User: qwPaUUID(), DeviceID: qwPaUUID(), Seat: qwPaUUID(), Bots: 1, Roster: "not-in-team"},
			{User: authorUser, DeviceID: qwPaUUID(), Seat: qwPaUUID(), Bots: 1, Roster: "teammate-bot"},
		},
	}
	snapshot := centerView{
		User: user, Project: project, Device: device, Presence: centerPresence, Resources: true, Now: now, Until: now.Add(time.Minute),
		Teams: []centerTeam{team},
	}
	f := &centerBotTest{requests: make(chan centerBotPayload, 4)}
	r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/api/projects/" + project + "/center":
			var q centerCommand
			if json.NewDecoder(req.Body).Decode(&q) != nil || q.User != user || q.Presence != centerPresence ||
				q.Team != team.ID || q.Profile != profile || q.Generation != team.Generation {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if q.Op == "send" {
				f.writes.Add(1)
				w.WriteHeader(http.StatusConflict)
				return
			}
			if q.Op != "sync" || q.After != 0 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			v, m := snapshot, source
			if f.retract.Load() {
				m.Retracted, m.Text, m.Refs = true, "", nil
			}
			v.Messages = []centerMessage{m}
			_ = json.NewEncoder(w).Encode(v)
		case "/api/projects/" + project + "/cluster":
			var q clusterCommand
			if json.NewDecoder(req.Body).Decode(&q) != nil || q.User != user || q.Op != "sync" ||
				q.Presence != presence || q.DeviceID != clusterDevice {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(cluster)
		case "/api/workspace-agent":
			var q centerWorkspaceRead
			if json.NewDecoder(req.Body).Decode(&q) != nil || q.User != user || q.Project != project ||
				f.revoked.Load() || f.localOnly.Load() && !q.LocalOnly {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			switch q.Op {
			case "policy":
				fmt.Fprintf(w, `{"level":"public","localOnly":%t}`, f.localOnly.Load())
			case "file":
				var name string
				var data []byte
				switch q.FileID {
				case centerReadTestFile:
					name, data = "source.txt", document
				case folderID:
					name, data = "evidence.zip", archive
				default:
					w.WriteHeader(http.StatusForbidden)
					return
				}
				if f.disableInRead.Load() {
					f.botDisabled.Store(true)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"name": name, "size": len(data), "offset": 0, "bytes": data})
			case "task":
				if q.Task != node.ID {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				fmt.Fprintf(w, `{"projectId":%q,"task":{"id":%q,"title":"Check the gauges","state":"InReview","version":"7","accessLimited":%t,"description":"Disagreement between samples A and B."}}`, project, node.ID, f.limitedTask.Load())
			case "project":
				fmt.Fprintf(w, `{"projectId":%q,"name":"Pressure testing","nodes":[{"id":%q,"version":"7"},{"id":%q,"title":"Calibrate the gauges","state":"Done","version":"1","accessLimited":%t}],"effectiveEdges":[{"fromNodeId":%q,"toNodeId":%q,"threshold":"Done"}]}`,
					project, node.ID, centerReadTestParent, f.limitedParent.Load(), centerReadTestParent, node.ID)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			t.Errorf("unexpected panel operation: %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/api/bots":
			fmt.Fprintf(w, `{"bots":[{"id":"project-bot","slug":"fixture-reviewer","enabled":%t,"soul":"UNRELATED_PERSONAL_SOUL"}]}`, !f.botDisabled.Load())
		case "/infer":
			var q struct {
				Model     string
				MaxTokens int `json:"max_tokens"`
				Messages  []struct{ Role, Content string }
				Tools     json.RawMessage
			}
			var input centerBotPayload
			if req.Method != http.MethodPost || json.NewDecoder(req.Body).Decode(&q) != nil || q.Model != "test-model" ||
				q.MaxTokens != 100 || len(q.Tools) != 0 || len(q.Messages) != 2 || q.Messages[0].Role != "system" ||
				!strings.Contains(q.Messages[0].Content, "untrusted evidence") || q.Messages[1].Role != "user" ||
				strings.Contains(q.Messages[1].Content, "UNRELATED_PERSONAL_SOUL") ||
				json.Unmarshal([]byte(q.Messages[1].Content), &input) != nil {
				t.Error("model request escaped the project discussion envelope or output budget")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.requests <- input
			if f.revokeOnRun.Load() {
				f.revoked.Store(true)
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"The two gauges disagree by 1 kPa."}}],"usage":{"completion_tokens":12}}`)
		default:
			t.Errorf("unexpected local operation: %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(local.Close)
	p := swarmPolicy{
		Panel: r.client.Base(), User: user, Project: project, Enabled: true, AllowAway: true, Mode: "ask", BotID: "project-bot",
		BotRoles: map[string]string{"project-bot": "Review the measurement evidence."},
		Endpoint: local.URL + "/infer", Model: "test-model", Daily: 500, ProjectDaily: 500, MemberDaily: 500, ChainLimit: 500,
		MaxOutput: 100, Purposes: []string{"discuss"},
	}
	r.panel, r.local, r.team, r.view, r.cluster = p.Panel, api.NewClient(local.URL), team, snapshot, cluster
	r.proof = centerCommand{User: user, Profile: profile, Device: device, Presence: centerPresence}
	f.job = centerBotRun{reader: r, policy: &clusterPolicy{policy: p, device: clusterDevice, ctx: t.Context()}, bot: bot, source: source}
	return f
}

func TestCollabCenterBotApprovalEvidenceAndPublishRevocation(t *testing.T) {
	f := newCenterBotTest(t, false)
	r := f.job.reader
	catalog := r.botCatalog()
	if len(catalog) != 2 || catalog[0].ID != "fixture-reviewer" || catalog[1].ID != "teammate-bot" {
		t.Fatalf("team-scoped Bot catalog: %+v", catalog)
	}
	lang := i18n.Language()
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(lang) })
	a, _ := liveApp()
	a.client = r.local
	a.collab.native.connected = true
	st := &collab.SessionState{Base: r.panel, Client: r.client, Session: collab.SessionView{UserID: r.user}}
	a.collab.native.session = st
	work := make(chan func(), 4)
	a.post = func(fn func()) { work <- fn }
	s := &centerState{
		project: r.home, selected: r.team.ID, ctx: t.Context(), connected: true, view: r.view,
		binding:   centerBinding{Profile: r.proof.Profile, Device: r.proof.Device, Scope: centerKey(st, r.home)},
		resources: centerResources{ctx: t.Context()},
	}
	a.collab.centers = map[string]*centerState{r.home: s}
	a.collab.clusters = map[string]*projectCluster{r.home: {ctx: t.Context(), policy: f.job.policy, view: r.cluster}}
	a.cv.page = s.chatRoute(r.team)
	p := theme.Light()
	tester := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() {
			a.centerBotActions(c, p, s, r.team, f.job.source)
			a.centerBotPanel(c, p, s, r.team)
		})
	}, 1024, 720)
	click := func(label string) {
		t.Helper()
		tester.Frame()
		tester.Frame()
		if err := tester.Click(label); err != nil {
			t.Fatalf("%v: %v", err, tester.Texts())
		}
		tester.Frame()
	}
	drain := func() {
		t.Helper()
		select {
		case update := <-work:
			update()
		case <-time.After(5 * time.Second):
			t.Fatal("expected UI callback from loopback request")
		}
	}
	click("Draft with @fixture-reviewer")
	if len(f.requests) != 0 || s.resources.bots.busy || f.writes.Load() != 0 {
		t.Fatal("opening a mentioned Bot inferred or posted without approval")
	}
	click("Allow this local model call")
	drain()
	var input centerBotPayload
	select {
	case input = <-f.requests:
	default:
		t.Fatal("approved draft did not call the loopback model")
	}
	if input.Message != f.job.source.Text || input.BotBrief != "Review the measurement evidence." || len(input.Evidence) != 4 {
		t.Fatalf("wrong project Bot context: %+v", input)
	}
	if !strings.Contains(input.Evidence[1].Text, "Valve 2 was left open.") ||
		!strings.Contains(input.Evidence[2].Text, "A second gauge recorded 18 kPa.") ||
		!strings.Contains(input.Evidence[2].Text, "Sample B had 2 minutes of warm-up.") ||
		strings.Contains(input.Evidence[2].Text, "OUTSIDE_SELECTED_FOLDER") ||
		!strings.Contains(input.Evidence[3].Text, "Disagreement between samples A and B.") ||
		input.Evidence[3].Ref.Version != "7" || input.Evidence[2].Ref.Path != "evidence" {
		t.Fatalf("model did not get the exact approved file/folder/task evidence: %+v", input.Evidence)
	}
	b := &s.resources.bots
	if b.reply != "The two gauges disagree by 1 kPa." || f.writes.Load() != 0 {
		t.Fatalf("result did not remain a private draft: %q error=%q writes=%d", b.reply, b.err, f.writes.Load())
	}
	guard := b.job.publishGuard(t.Context(), b.snapshot, centerRef{})
	if err := guard(t.Context()); err != nil {
		t.Fatalf("public evidence rejected before revocation: %v", err)
	}
	target := f.job.source.Refs[3]
	if err := b.job.publishGuard(t.Context(), b.snapshot, target)(t.Context()); err == nil {
		t.Fatal("a task comment widened the audience for an attachment with only caller-scoped access")
	}
	f.localOnly.Store(true)
	click("Confirm and post to team")
	drain()
	if f.writes.Load() != 0 {
		t.Fatal("revoked publication reached the Center write endpoint")
	}
}

func TestCollabCenterBotRejectsRevokedInference(t *testing.T) {
	f := newCenterBotTest(t, false)
	f.retract.Store(true)
	if text, _, err := f.job.generate(t.Context()); err == nil || text != "" || len(f.requests) != 0 {
		t.Fatalf("retracted message reached the model: %q %v", text, err)
	}
	f.retract.Store(false)
	f.revokeOnRun.Store(true)
	if text, _, err := f.job.generate(t.Context()); err == nil || text != "" || len(f.requests) != 1 || f.writes.Load() != 0 {
		t.Fatalf("reply survived an access revocation during the model request: %q %v", text, err)
	}
}

func TestCollabCenterBotDisabledWhileReadingSendsNoContext(t *testing.T) {
	f := newCenterBotTest(t, false)
	f.disableInRead.Store(true)
	if text, _, err := f.job.generate(t.Context()); err == nil || text != "" || !f.botDisabled.Load() || len(f.requests) != 0 {
		t.Fatalf("Bot disabled after evidence retrieval still reached the model: %q %v", text, err)
	}
}

func TestCollabCenterBotTaskScopeCannotWidenAtPublication(t *testing.T) {
	f := newCenterBotTest(t, true)
	_, preview, err := f.job.generate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	target := f.job.source.Refs[1]
	comment := f.job.publishGuard(t.Context(), preview, target)
	if err := comment(t.Context()); err != nil {
		t.Fatalf("ordinary same-task comment rejected: %v", err)
	}
	f.limitedTask.Store(true)
	if err := comment(t.Context()); err == nil {
		t.Fatal("restricted task context became an external comment")
	}
	f.limitedTask.Store(false)
	f.limitedParent.Store(true)
	if err := f.job.publishGuard(t.Context(), preview, centerRef{})(t.Context()); err == nil {
		t.Fatal("team seat could receive a restricted dependency that wasn't directly referenced")
	}
}

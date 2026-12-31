//go:build !js

package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

func TestCollabCenterHostExplicitModelSelection(t *testing.T) {
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "1")
	own := "local:chat:7b"
	choices := clusterChoices([]api.BotProfile{{ID: "bot", Slug: "reviewer", Enabled: true, Model: &own}}, []api.BotRoom{{
		ThreadID: "room", Members: []api.BotRoomMember{{BotID: "bot", Enabled: true, Role: "reviewer"}},
	}})
	f := teamHostForm{
		name: "Workstation", choices: choices,
		models: clusterModels([]api.ProvConfig{
			{ID: "local", Type: "custom", Enabled: true, BaseURL: "http://localhost:1234/v1", Models: []string{"chat:7b"}},
			{ID: "local2", Type: "custom", Enabled: true, BaseURL: "http://localhost:4321/v1", Models: []string{"chat:7b"}},
		}),
	}
	f.setBot("bot:bot")
	selection := func() clusterModel { return f.target(f.choice(), f.model) }
	if validTeamHostChoice(f.name, f.choice(), selection()) {
		t.Fatal("selecting a Bot should not implicitly approve its model")
	}
	f.model = teamHostInherit
	p := f.policy("panel", "user", "project", f.choice(), selection())
	if p.ProviderID != "local" || p.Model != "chat:7b" || !p.InheritBotModel {
		t.Fatal("the exact provider of the personal Bot was not inherited")
	}
	f.model = "local2:chat:7b"
	p = f.policy("panel", "user", "project", f.choice(), selection())
	if p.ProviderID != "local2" || p.Endpoint != "http://localhost:4321/v1/chat/completions" || p.InheritBotModel {
		t.Fatal("the override did not stay independent of the personal Bot")
	}
	f.setBot("room:room")
	f.model = teamHostInherit
	if validTeamHostChoice(f.name, f.choice(), selection()) {
		t.Fatal("a room should not inherit one member's model")
	}
	f.model = "local2:chat:7b"
	if !validTeamHostChoice(f.name, f.choice(), selection()) {
		t.Fatal("a room should accept an explicit shared BYOK model")
	}
	f.setBot("bot:bot")
	f.models = f.models[1:]
	f.model = teamHostInherit
	if validTeamHostChoice(f.name, f.choice(), selection()) {
		t.Fatal("an unavailable inherited model silently fell back to a different provider")
	}
}

func TestCollabCenterHostRefusesInheritedModelDrift(t *testing.T) {
	_, p, x := swarmFixture(t)
	var current atomic.Value
	current.Store("local:chat:7b")
	var modelCalls atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/bots":
			m := current.Load().(string)
			_ = json.NewEncoder(w).Encode(api.BotsListResponse{Bots: []api.BotProfile{{ID: "bot", Slug: "review", Model: &m, Enabled: true}}})
		case "/api/providers":
			_ = json.NewEncoder(w).Encode([]api.ProvConfig{{
				ID: "local", Type: "custom", BaseURL: "http://" + r.Host + "/v1", Enabled: true, APIKey: "private-api-key",
				Models: []string{"chat:7b", "replacement"},
			}})
		case "/v1/chat/completions":
			modelCalls.Add(1)
			var body struct {
				Model string `json:"model"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "chat:7b" {
				t.Error("inference used a different model than the approved selection")
			}
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"completion_tokens":3}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer local.Close()
	client := api.NewClient(local.URL)
	p.BotID, p.InheritBotModel = "bot", true
	p.ProviderID, p.Endpoint, p.Model = "local", local.URL+"/v1/chat/completions", "chat:7b"
	infer := func() error {
		_, _, err := swarmRoleInfer(t.Context(), client, p, x, "")
		return err
	}
	if err := infer(); err != nil || modelCalls.Load() != 1 {
		t.Fatalf("approved original model was not used: %v", err)
	}
	current.Store("local:replacement")
	if err := infer(); err == nil || modelCalls.Load() != 1 {
		t.Fatal("an inherited approval sent data after the Bot's personal model changed")
	}
	p.InheritBotModel = false
	if err := infer(); err != nil || modelCalls.Load() != 2 {
		t.Fatalf("personal-model drift unexpectedly invalidated an explicit override: %v", err)
	}
}

func TestCollabCenterHostModelChangeKeepsDevicePresence(t *testing.T) {
	i, p, _ := swarmFixture(t)
	p.Mode, p.BotID, p.RoomProfile = "ask", "bot", qwPaUUID()
	p.BotRoles = map[string]string{"bot": "review"}
	a, _ := liveApp()
	a.collab.native.session = &collab.SessionState{Base: p.Panel, Session: collab.SessionView{UserID: p.User}}
	ctx, cancel := context.WithCancel(t.Context())
	view := clusterView{User: p.User, Project: p.Project, DeviceID: qwPaUUID(), Presence: qwPaUUID()}
	g := &projectCluster{ctx: ctx, cancel: cancel, view: view}
	defer g.stop()
	a.collab.clusters = map[string]*projectCluster{p.Project: g}
	a.installClusterPolicy(g, p, view, false)
	previous := g.policy
	p.Model, p.Endpoint = "replacement", "http://127.0.0.1:1234/v1/chat/completions"
	a.connectCluster(g, p, false, true)
	active, digest, err := g.policy.settings(p.Panel, i)
	if err != nil || digest == previous.digest || active.Model != "replacement" || active.RoomProfile != p.RoomProfile {
		t.Fatal("model edit did not install an independent approval for the new model")
	}
	if _, _, err := previous.settings(p.Panel, i); err == nil {
		t.Fatal("model edit left the old approval usable")
	}
	if !g.online() || g.ctx != ctx || g.view.DeviceID != view.DeviceID || g.view.Presence != view.Presence || g.replacing != nil {
		t.Fatal("a model-only edit unnecessarily rejoined the server or dropped the current device")
	}
}

func TestCollabCenterHostCommittedHandoffSurvivesImmediateCancellation(t *testing.T) {
	_, p, _ := swarmFixture(t)
	a, _ := liveApp()
	oldCtx, stopOld := context.WithCancel(t.Context())
	defer stopOld()
	newCtx, stopNew := context.WithCancel(t.Context())
	defer stopNew()
	old := clusterView{Presence: qwPaUUID(), Rooms: []clusterRoomSummary{{ID: "existing-room"}}}
	next := clusterView{Presence: qwPaUUID(), DeviceID: qwPaUUID(), SupportsRooms: true}
	pending := &clusterReplacement{cancel: stopNew}
	g := &projectCluster{ctx: oldCtx, cancel: stopOld, view: old, replacing: pending}
	a.collab.clusters = map[string]*projectCluster{p.Project: g}
	a.installClusterPolicy(g, p, old, false)
	a.post = func(commit func()) {
		commit()
		// Both the confirmed commit and cancellation are observable before
		// the worker can decide which remote presence to retire.
		g.stop()
	}
	rooms, committed := a.handoffCluster(newCtx, g, pending, g.policy, p, next, false)
	if !committed || len(rooms) != 1 || rooms[0].ID != "existing-room" || oldCtx.Err() == nil || newCtx.Err() == nil {
		t.Fatal("immediate exit misclassified the committed handoff as an abandoned join")
	}
}

//go:build !js

package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func TestCollabCenterCodexGlobalDraft(t *testing.T) {
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "")
	f := newCenterBotTest(t, true)
	j := f.job
	p := &j.policy.policy
	p.ProviderID, p.Model, p.Endpoint, p.InheritGlobalModel = clusterCodexID, "codex:v2", clusterCodexName, true
	var calls atomic.Int32
	var drift, loggedOut, changeDuringCall atomic.Bool
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/bots":
			m := clusterCodexID + ":codex:v2"
			if drift.Load() {
				m = "other:codex:v2"
			}
			if r.URL.Query().Get("includeDefaultModel") != "1" {
				m = ""
			}
			fmt.Fprintf(w, `{"defaultModel":%q,"bots":[{"id":"project-bot","slug":"fixture-reviewer","enabled":true}]}`, m)
		case "/api/providers":
			_ = json.NewEncoder(w).Encode([]api.ProvConfig{{ID: clusterCodexID, Type: "plugin", PluginID: "openai-codex-auth", AuthType: "oauth", IsAuthenticated: !loggedOut.Load(), Enabled: true, Models: []string{"codex:v2"}, APIKey: "must-not-forward", CustomHeaders: `{"X-Private":"no"}`}})
		case "/api/collab/model-policy":
			fmt.Fprint(w, `{"localOnly":false}`)
		case "/api/collab/codex/draft":
			calls.Add(1)
			var body struct {
				Model, System, Text string
				Limit               int
			}
			var evidence centerBotPayload
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if r.Method != "POST" || r.Header.Get("X-Alma-Team-Model") != "codex" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Private") != "" || decoder.Decode(&body) != nil || body.Model != "codex:v2" || body.Limit != 100 || !strings.Contains(body.System, "untrusted evidence") || json.Unmarshal([]byte(body.Text), &evidence) != nil || evidence.Message != j.source.Text || !strings.Contains(body.Text, "Disagreement between samples") {
				t.Error("unapproved provider, credentials, budget or evidence")
			}
			if changeDuringCall.Load() {
				drift.Store(true)
			}
			fmt.Fprint(w, `{"text":"draft only","used":9}`)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	j.reader.local = api.NewClient(host.URL)
	if j.localModel() || p.permitted(true) {
		t.Fatal("local OAuth bridge classified as local inference")
	}
	deny := func(expected int32) {
		t.Helper()
		if text, _, err := j.generate(t.Context()); err == nil || text != "" || calls.Load() != expected {
			t.Fatal("unauthorized model call or reply", calls.Load(), err)
		}
	}
	deny(0)
	j.remoteApproved = true
	loggedOut.Store(true)
	deny(0)
	loggedOut.Store(false)
	drift.Store(true)
	deny(0)
	drift.Store(false)
	f.localOnly.Store(true)
	deny(0)
	f.localOnly.Store(false)
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "1")
	deny(0)
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "")
	changeDuringCall.Store(true)
	deny(1)
	changeDuringCall.Store(false)
	drift.Store(false)
	text, snap, err := j.generate(t.Context())
	if err != nil || text != "draft only" || calls.Load() != 2 || f.writes.Load() != 0 {
		t.Fatal("approved OAuth draft", err, calls.Load())
	}
	drift.Store(true)
	if j.publishGuard(t.Context(), snap, centerRef{})(t.Context()) == nil {
		t.Fatal("draft published after global model changed")
	}
	p.InheritGlobalModel = false
	if _, err := p.resolveProvider(t.Context(), j.reader.local); err != nil {
		t.Fatal("explicit Codex choice depended on global default", err)
	}
}

func TestCollabClusterCodexSelection(t *testing.T) {
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "")
	c := api.ProvConfig{ID: clusterCodexID, Type: "plugin", PluginID: "openai-codex-auth", AuthType: "oauth", Enabled: true, IsAuthenticated: true, Models: []string{"codex:v2", "dall-e-3"}}
	models := clusterModels([]api.ProvConfig{c})
	if len(models) != 1 || models[0].key() != clusterCodexID+":codex:v2" {
		t.Fatal(models)
	}
	for _, mutate := range []func(*api.ProvConfig){func(p *api.ProvConfig) { p.Enabled = false }, func(p *api.ProvConfig) { p.IsAuthenticated = false }, func(p *api.ProvConfig) { p.PluginID = "other" }, func(p *api.ProvConfig) { p.ID = "plugin:other:openai-codex" }, func(p *api.ProvConfig) { p.Type = "custom" }} {
		invalid := c
		mutate(&invalid)
		if len(clusterModels([]api.ProvConfig{invalid})) > 0 {
			t.Fatal("unavailable or unrelated plugin offered")
		}
	}
}

func TestCollabClusterCodexRoomApproval(t *testing.T) {
	_, p, x := swarmFixture(t)
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "")
	p.ProviderID, p.Model, p.Endpoint, p.Mode, p.RoomID = clusterCodexID, "codex:v2", clusterCodexName, "ask", "room"
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/providers":
			fmt.Fprint(w, `[{"id":"plugin:openai-codex-auth:openai-codex","type":"plugin","pluginId":"openai-codex-auth","authType":"oauth","enabled":true,"isAuthenticated":true,"models":["codex:v2"]}]`)
		case "/api/collab/codex/draft":
			var input struct {
				Text, System, Model string
				Limit               int
			}
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.Text != x.Text || input.Model != p.Model || input.Limit != x.Limit || !strings.Contains(input.System, "reviewer") {
				t.Error("room evidence lost")
			}
			if calls.Add(1) == 1 {
				fmt.Fprint(w, `{"text":"room reply","used":15}`)
			} else {
				fmt.Fprint(w, `{"text":"over budget","used":129}`)
			}
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	local := api.NewClient(host.URL)
	infer := func() (string, int, error) { return swarmRoleInfer(t.Context(), local, p, x, " reviewer") }
	local.Remote = true
	if _, _, err := infer(); err == nil || calls.Load() != 0 {
		t.Fatal("remote desktop used local credentials")
	}
	local.Remote = false
	if text, used, err := infer(); err != nil || text != "room reply" || used != 15 {
		t.Fatal(text, used, err)
	}
	if _, _, err := infer(); err == nil || calls.Load() != 2 {
		t.Fatal("over-budget response accepted")
	}
}

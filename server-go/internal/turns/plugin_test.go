package turns

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/ai/provider"
	"github.com/yetone/alma/server-go/internal/nodebridge"
	"github.com/yetone/alma/server-go/internal/paneltools"
	"github.com/yetone/alma/server-go/internal/turntools"
)

var errStop = errors.New("stop")

func TestPluginModelPerSDKType(t *testing.T) {
	key := "k"
	cases := []struct {
		sdk, base, wantPath, wantAuth string
		responses                     bool
	}{
		{"openai", "https://chatgpt.example/backend", "/backend/responses", "Bearer k", true},
		{"openai", "https://api.example/v1", "/v1/responses", "Bearer k", false},
		{"openai-compatible", "https://cursor.example/v1", "/v1/chat/completions", "Bearer k", false},
		{"anthropic", "https://claude.example/v1", "/v1/messages", "", false},
		{"google", "https://gemini.example/v1beta", "/v1beta/models/m:streamGenerateContent", "", false},
	}
	for _, c := range cases {
		var got *http.Request
		fetch := func(r *http.Request) (*http.Response, error) {
			got = r
			return nil, errStop
		}
		p := &nodebridge.TurnPrepareResponse{ProviderID: "plugin:x:y", ModelID: "m", ThreadID: "t1",
			Plugin: &nodebridge.TurnPlugin{SDKType: c.sdk, APIKey: &key, BaseURL: c.base, Headers: map[string]string{"X-Plugin": "1"}, UseResponsesAPI: c.responses}}
		m, err := pluginModel(p, fetch)
		if err != nil {
			t.Fatalf("%s: %v", c.sdk, err)
		}
		_, _ = m.DoStream(context.Background(), provider.CallOptions{Prompt: provider.Prompt{{Role: "user", Content: []provider.Part{{Type: "text", Text: "hi"}}}}})
		if got == nil {
			t.Fatalf("%s: no request", c.sdk)
		}
		if got.URL.Path != c.wantPath {
			t.Errorf("%s: path %s, want %s", c.sdk, got.URL.Path, c.wantPath)
		}
		if got.Header.Get("X-Plugin") != "1" {
			t.Errorf("%s: plugin headers missing: %v", c.sdk, got.Header)
		}
		if c.wantAuth != "" && got.Header.Get("Authorization") != c.wantAuth {
			t.Errorf("%s: auth %q", c.sdk, got.Header.Get("Authorization"))
		}
		if c.sdk == "anthropic" && got.Header.Get("X-Api-Key") != "k" {
			t.Errorf("anthropic: x-api-key %q", got.Header.Get("X-Api-Key"))
		}
		if c.sdk == "google" && got.Header.Get("X-Goog-Api-Key") != "k" {
			t.Errorf("google: x-goog-api-key %q", got.Header.Get("X-Goog-Api-Key"))
		}
	}
}

type pluginFetchBridge struct {
	*fakeBridge
	thread string
}

func (b *pluginFetchBridge) PluginFetch(threadID string) func(*http.Request) (*http.Response, error) {
	b.thread = threadID
	return func(*http.Request) (*http.Response, error) { return nil, errors.New("via node") }
}

func TestPluginBaseFetch(t *testing.T) {
	b := &pluginFetchBridge{fakeBridge: newFakeBridge()}
	own := func(*http.Request) (*http.Response, error) { return nil, errors.New("own") }
	r := &Runner{Bridge: b, Fetch: own}
	req, _ := http.NewRequest(http.MethodGet, "https://x.example", nil)
	p := &nodebridge.TurnPrepareResponse{ThreadID: "t9", Plugin: &nodebridge.TurnPlugin{SDKType: "openai", Fetch: true}}
	if _, err := r.pluginBaseFetch(p)(req); err == nil || err.Error() != "via node" || b.thread != "t9" {
		t.Fatalf("plugin fetch: %v thread=%q", err, b.thread)
	}
	p.Plugin.Fetch = false
	if _, err := r.pluginBaseFetch(p)(req); err == nil || err.Error() != "own" {
		t.Fatalf("no plugin fetch: %v", err)
	}
	if _, err := r.pluginBaseFetch(&nodebridge.TurnPrepareResponse{})(req); err == nil || !strings.Contains(err.Error(), "own") {
		t.Fatalf("db provider: %v", err)
	}
}

type codexWireBridge struct {
	*fakeBridge
	client *nodebridge.Client
}

func (b *codexWireBridge) PluginFetch(threadID string) func(*http.Request) (*http.Response, error) {
	return b.client.PluginFetch(threadID)
}

type codexWirePanel struct{ reports chan []string }

func (codexWirePanel) Connected() bool { return true }
func (codexWirePanel) Targets() []any  { return nil }

func (h codexWirePanel) Request(_ context.Context, op string, body any) (int, any) {
	if msg, ok := body.(map[string]any); ok && op == "collab" && msg["tool"] == "request-tools" && msg["ref"] == "ref" {
		h.reports <- msg["wireTools"].([]string)
		return 200, nil
	}
	if op != "collab" || body.(map[string]any)["tool"] != "catalog" {
		return 403, nil
	}
	return 200, map[string]any{
		"production": true, "ref": "ref", "endpoint": "endpoint", "account": "account",
		"scope": "node", "project": "project", "task": "task", "initial": "CollabContext",
		"tools": []string{"CollabContext", "CollabRead"},
	}
}

func TestCodexPluginFullPickerResponsesTools(t *testing.T) {
	for _, key := range []string{"ALMA_COLLAB_NATIVE", "ALMA_G3_ROOT", "ALMA_G1_GATE_EVIDENCE"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ALMA_MCP_SEARCH", "local")
	t.Setenv("ALMA_MCP_POLICY", "on")
	// The local-models-only setting rejects all plugin models. The only
	// transport available below is the synthetic loopback Node bridge.
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "0")
	const (
		providerID = "plugin:openai-codex-auth:openai-codex"
		modelID    = "gpt-6.2-sol-high"
		baseURL    = "https://codex.example.invalid/backend-api/codex"
	)
	host := codexWirePanel{reports: make(chan []string, 1)}
	binding := paneltools.DiscoverProduction(t.Context(), host, "thread", "workspace", providerID+":"+modelID,
		paneltools.Production{Current: func(context.Context) bool { return true }})
	if binding == nil {
		t.Fatal("missing production panel binding")
	}

	// Start at the runner boundary, after production turn policy has appended
	// the granted panel tools. A full explicit picker drops ToolSearch.
	active := []string{"Task", "TodoWrite", "EnterPlanMode", "ExitPlanMode", "Skill", "SlashCommand",
		"Bash", "BashOutput", "KillShell", "Glob", "Grep", "Read", "Edit", "Write", "NotebookEdit", "WebFetch", "WebSearch"}
	key := "dummy-key" // OAuth plugins replace this in their fetch.
	p := &nodebridge.TurnPrepareResponse{
		Kind: "go", TurnID: "turn", ThreadID: "thread", MessageStorageID: "thread--ui", UIMessageID: "ui",
		ProviderID: providerID, ModelID: modelID, ModelMessages: json.RawMessage(`[{"role":"user","content":"Read the linked task"}]`),
		Plugin:          &nodebridge.TurnPlugin{SDKType: "openai", APIKey: &key, BaseURL: baseURL, UseResponsesAPI: true, Fetch: true},
		GoEntered:       &nodebridge.TurnEnteredFacts{PanelForeground: true, PanelAllTools: true},
		StreamTimeoutMs: 2000, PanelNativeOnly: true,
	}
	for _, name := range active {
		if _, shared := turntools.Builtin(name); shared {
			p.Tools = append(p.Tools, nodebridge.TurnTool{Name: name, Builtin: name})
		} else {
			p.Tools = append(p.Tools, nodebridge.TurnTool{Name: name, Type: "function", InputSchema: json.RawMessage(`{"type":"object"}`)})
		}
	}
	for _, name := range binding.Tools {
		spec := paneltools.Specs[name]
		p.Tools = append(p.Tools, nodebridge.TurnTool{Name: name, Type: "function", Description: spec.Description, InputSchema: spec.InputSchema, Panel: binding})
		active = append(active, name)
	}
	p.Tools = append(p.Tools,
		nodebridge.TurnTool{Name: "mcp__allowed__read", Type: "function", MCP: &nodebridge.TurnMCPTool{Server: "allowed", Tool: "read"}},
		nodebridge.TurnTool{Name: "mcp__deferred__read", Type: "function", MCP: &nodebridge.TurnMCPTool{Server: "deferred", Tool: "read"}},
		nodebridge.TurnTool{Name: "CollabComment", Type: "function"},
	)
	active = append(active, "mcp__allowed__read")
	want := slices.Clone(active)
	slices.Sort(want)
	// Even if selected, a Collab name without a grant must not be serialized.
	active = append(active, "CollabComment")
	p.InitialActiveTools = &active

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var meta struct {
			ThreadID, URL, Method string
			Body                  bool
		}
		raw, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Alma-Fetch"))
		if r.Method != http.MethodPost || r.URL.Path != "/__alma_go/plugin-fetch" ||
			r.Header.Get(nodebridge.SecretHeader) != "wire-secret" || err != nil ||
			json.Unmarshal(raw, &meta) != nil || meta.ThreadID != p.ThreadID ||
			meta.Method != http.MethodPost || meta.URL != baseURL+"/responses" || !meta.Body {
			t.Error("not a Codex Responses POST through the plugin fetch bridge")
			http.Error(w, "wrong route", http.StatusBadRequest)
			return
		}
		var body struct {
			Model string
			Tools []struct{ Type, Name string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode Responses request: %v", err)
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		got := make([]string, 0, len(body.Tools))
		for _, tool := range body.Tools {
			if tool.Type != "function" {
				t.Errorf("tool %q has type %q, want function", tool.Name, tool.Type)
			}
			got = append(got, tool.Name)
		}
		slices.Sort(got)
		if body.Model != modelID || !slices.Equal(got, want) {
			t.Errorf("Codex model %q tools %v, want model %q tools %v", body.Model, got, modelID, want)
		}
		w.Header().Set("X-Alma-Status", "200")
		w.Header().Set("X-Alma-Headers", base64.StdEncoding.EncodeToString([]byte(`[["content-type","text/event-stream"]]`)))
		io.WriteString(w, `data: {"type":"response.completed","response":{"incomplete_details":null,"output":[{"type":"message","id":"msg_test","role":"assistant","content":[{"type":"output_text","text":"Done"}]}],"usage":{"input_tokens":5,"output_tokens":1}}}`+"\n\n")
	}))
	defer srv.Close()
	b := &codexWireBridge{fakeBridge: newFakeBridge(), client: nodebridge.New(func() string { return strings.TrimPrefix(srv.URL, "http://") }, "wire-secret")}
	r := New(b, func() *sqlDB { return nil }, &fakeThreads{})
	r.IAB = func() IABHost { return host }
	r.Fetch = func(*http.Request) (*http.Response, error) {
		return nil, errors.New("unexpected direct provider fetch")
	}
	r.AdmitTool = func(name string) bool { return !strings.HasPrefix(name, "Collab") }
	r.RunPrepared(p)
	select {
	case fin := <-b.finish:
		if fin.Error != nil || fin.Outcome == nil {
			t.Fatalf("Codex turn failed: %+v", fin.Error)
		}
	case <-time.After(5 * time.Second):
		r.Abort(p.TurnID)
		t.Fatal("Codex turn did not finish")
	}
	select {
	case names := <-host.reports:
		slices.Sort(names)
		if !slices.Equal(names, []string{"CollabContext", "CollabRead"}) {
			t.Fatalf("picker report disagrees with request: %v", names)
		}
	case <-time.After(time.Second):
		t.Fatal("missing picker report")
	}
}

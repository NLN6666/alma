package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/ai/openaicompat"
	"github.com/yetone/alma/server-go/ai/provider"
	"github.com/yetone/alma/server-go/ai/providerutils"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/mcpclient"
	nb "github.com/yetone/alma/server-go/internal/nodebridge"
	"github.com/yetone/alma/server-go/internal/store"
	"github.com/yetone/alma/server-go/internal/toolpolicy"
	"github.com/yetone/alma/server-go/internal/turnkeys"
	"github.com/yetone/alma/server-go/internal/turnprep"
	"github.com/yetone/alma/server-go/internal/turns"
	"github.com/yetone/alma/server-go/internal/turntools"
)

type g1Bridge struct {
	leak     atomic.Bool
	finish   chan nb.TurnFinishRequest
	fallback atomic.Int32
}

func (b *g1Bridge) TurnRow(_ context.Context, q nb.TurnRowRequest) (*nb.TurnRowResponse, error) {
	if strings.Contains(string(q.Message), "B_ONLY") || strings.Contains(string(q.Message), "EXTRA_ONLY") {
		b.leak.Store(true)
	}
	var m struct{ Parts json.RawMessage }
	_ = json.Unmarshal(q.Message, &m)
	return &nb.TurnRowResponse{Parts: m.Parts}, nil
}
func (b *g1Bridge) TurnToolContextOpen(context.Context, string) (*nb.TurnToolContextOpenResponse, error) {
	return &nb.TurnToolContextOpenResponse{Open: true}, nil
}
func (b *g1Bridge) TurnSteering(context.Context, nb.TurnSteeringRequest) (*nb.TurnSteeringResponse, error) {
	return &nb.TurnSteeringResponse{}, nil
}
func (b *g1Bridge) TurnTool(context.Context, nb.TurnToolRequest) (*nb.TurnToolResponse, error) {
	b.fallback.Add(1)
	return nil, fmt.Errorf("unexpected Node execution")
}
func (b *g1Bridge) TurnToolResult(_ context.Context, q nb.TurnToolResultRequest) (*nb.TurnToolResponse, error) {
	return &nb.TurnToolResponse{Output: q.Result}, nil
}
func (b *g1Bridge) TurnValidate(_ context.Context, q nb.TurnValidateRequest) (*nb.TurnValidateResponse, error) {
	return &nb.TurnValidateResponse{Success: true, Value: q.Input}, nil
}
func (b *g1Bridge) TurnFinish(_ context.Context, q nb.TurnFinishRequest) (*nb.TurnFinishResponse, error) {
	b.finish <- q
	return &nb.TurnFinishResponse{}, nil
}
func (b *g1Bridge) TurnTrace(context.Context, nb.TurnTraceRequest) error { return nil }
func (b *g1Bridge) TurnAbort(context.Context, nb.TurnAbortRequest) error { return nil }

type g1FixtureHost struct {
	checks, merges, heads, aux  atomic.Int32
	change                      atomic.Value
	headChanged                 atomic.Bool
	last                        []string
	s                           *Server
	root                        string
	writes, who, reads          atomic.Int32
	owned, drop, wrong, revoked atomic.Bool
}

func (f *g1FixtureHost) serve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     any
		Method string
		Params struct {
			Name      string
			Arguments map[string]any
		}
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil {
		w.WriteHeader(400)
		return
	}
	if req.ID == nil {
		w.WriteHeader(202)
		return
	}
	var result any
	switch req.Method {
	case "initialize":
		result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "desk", "version": "1"}}
	case "tools/list":
		var tools []any
		for _, name := range []string{"whoami", "get_task", "claim_task", "get_checks", "get_pr", "merge_pr", "list_tasks", "search_tasks", "get_task_log", "get_task_status"} {
			desc := name
			schema := map[string]any{"type": "object"}
			hints := map[string]any{}
			if name == "claim_task" {
				switch f.change.Load() {
				case "description":
					desc = "updated task details"
				case "schema":
					schema["required"] = []string{"projectId"}
				case "effect":
					hints["readOnlyHint"] = true
				case "removed":
					continue
				}
			}
			if name == "merge_pr" {
				hints["readOnlyHint"] = false
			}
			if name == "get_checks" {
				hints["readOnlyHint"] = true
			}
			tools = append(tools, map[string]any{"name": name, "description": desc, "inputSchema": schema, "annotations": hints})
		}
		result = map[string]any{"tools": tools}
	case "tools/call":
		var data any
		switch req.Params.Name {
		case "get_checks", "get_pr", "merge_pr":
			// Count receipt before validating any parameter, including wrong targets.
			switch req.Params.Name {
			case "get_checks":
				f.checks.Add(1)
			case "get_pr":
				f.heads.Add(1)
			case "merge_pr":
				f.merges.Add(1)
			}
			args := req.Params.Arguments
			if args["projectId"] != "A" || args["repository"] != "repo" || args["pr"] != float64(128) {
				w.WriteHeader(400)
				return
			}
			pr := map[string]any{"projectId": "A", "repository": "repo", "pr": 128}
			switch req.Params.Name {
			case "get_pr":
				pr["head"] = "h1"
				if f.headChanged.Load() {
					pr["head"] = "h2"
				}
				pr["mergeable"] = true
			case "merge_pr":
				if args["head"] != "h1" || f.headChanged.Load() {
					w.WriteHeader(409)
					return
				}
				pr["merged"] = true
			case "get_checks":
				pr["status"] = "success"
				pr["unapproved"] = map[string]any{"text": "EXTRA_ONLY"}
				if f.wrong.Load() {
					pr["projectId"] = "B"
					pr["status"] = "failure"
				}
				result = map[string]any{"content": []any{map[string]string{"type": "text", "text": "B_ONLY"}}, "structuredContent": pr}
			}
			data = pr
		case "whoami":
			f.who.Add(1)
			user := "U1"
			if f.revoked.Load() {
				user = "U2"
			}
			data = map[string]any{"userId": user, "token": map[string]any{"projectIds": []string{"A"}}}
		case "get_task":
			f.reads.Add(1)
			var owner any
			project := "A"
			if f.owned.Load() {
				owner = "U1"
				if f.wrong.Load() {
					project = "B"
				}
			}
			data = map[string]any{"projectId": project, "taskId": "T", "ownerId": owner, "version": 1}
		case "claim_task":
			f.writes.Add(1)
			f.owned.Store(true)
			if f.drop.Load() {
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return
			}
			data = map[string]string{"ownerId": "U1", "taskId": "T", "projectId": "A"}
		default:
			w.WriteHeader(400)
			return
		}
		if result == nil {
			result = map[string]any{"content": []any{map[string]string{"type": "text", "text": "ok"}}, "structuredContent": data}
		}
	default:
		w.WriteHeader(400)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
}

func newG1Host(t *testing.T) *g1FixtureHost {
	t.Helper()
	t.Setenv("ALMA_TOOL_APPROVAL", "ask")
	if os.Getenv("G1_LEGACY_CHILD") != "1" {
		t.Setenv("ALMA_MCP_SEARCH", "")
	}
	t.Setenv("ALMA_MCP_POLICY", "")
	f := &g1FixtureHost{root: t.TempDir()}
	db, err := store.Open(filepath.Join(f.root, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, q := range []string{
		"CREATE TABLE chat_threads(id,workspace_id,tools,model,enable_artifacts,metadata)", "INSERT INTO chat_threads VALUES('th','w',null,'model',0,'{}')",
		"CREATE TABLE chat_messages(id,thread_id,timestamp,metadata,message)",
		"CREATE TABLE app_settings(id,settings_data)", `INSERT INTO app_settings VALUES('default','{"toolModel":{"model":"p:m"}}')`,
		"CREATE TABLE providers(id,enabled,copilot_account_id,base_url,api_key,key_routes)", "INSERT INTO providers VALUES('p',1,'owner',null,null,null)",
		"CREATE TABLE workspaces(id,path,project_config,archived_at)", "INSERT INTO workspaces VALUES('w','root','A',null)",
		"CREATE TABLE mcp_oauth_tokens(server_id,client_id,resource_url,scope,access_token,expires_at)",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	local := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(local.Close)
	path := filepath.Join(f.root, "mcp.json")
	cfg := fmt.Sprintf(`{"mcpServers":{"desk":{"url":%q,"authority":{"accountId":"U1","workspaceId":"w","projectIds":["A"],"taskClaimReadback":true,"pullRequest":{"project":"A","repository":"repo","number":128,"conditionalMerge":true}}}}}`, local.URL)
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	s := &Server{db: db, MCP: &mcpclient.Manager{ConfigPath: path, HTTP: local.Client()}}
	s.MCP.Initialize(t.Context())
	t.Cleanup(s.MCP.StopAll)
	s.Approvals = s.newApprovals()
	s.Approvals.Notify = nil // no phone transport
	f.s = s
	return f
}

type g1Call struct{ name, input string }

var claim = g1Call{"desk__claim_task", `{"projectId":"A","taskId":"T","version":1}`}

func (f *g1FixtureHost) run(t *testing.T, chosen []string, answer string, calls ...g1Call) ([]string, int) {
	t.Helper()
	s := f.s
	b := &g1Bridge{finish: make(chan nb.TurnFinishRequest, 1)}
	r := s.newTurnRunner(b, &liveRecThreads{})
	thread, providerID := "th", "p"
	if s.Iab != nil {
		thread, providerID = "bound", "test"
		r.IAB = func() turns.IABHost { return s.Iab }
	}
	r.ToolText = func(_ context.Context, _, _, prompt, _ string) (string, bool, error) {
		f.aux.Add(1)
		if strings.Contains(prompt, "other__") || !strings.Contains(prompt, claim.name) {
			t.Error("legacy prompt scope")
		}
		return `{"tools":["desk__claim_task","other__hidden"]}`, true, nil
	}
	// Observe the actual session without substituting policy or approvals.
	var session *toolpolicy.Session
	var visible []string
	var observed []any
	startWrites := f.writes.Load()
	build := r.BuildToolPolicy
	r.BuildToolPolicy = func(ctx context.Context, p *nb.TurnPrepareResponse, h turns.MCPHost) *toolpolicy.Session {
		session = build(ctx, p, h)
		for k := range session.VisibleNames() {
			visible = append(visible, k)
		}
		slices.Sort(visible)
		if strings.HasPrefix(answer, "head-") {
			rec, ok := session.Resolve("desk__merge_pr")
			if !ok || rec.Conflict || rec.Operation != toolpolicy.OpExecute || rec.Effect.ReadOnly == nil || *rec.Effect.ReadOnly {
				t.Error("merge adapter not verified")
			}
		}
		return session
	}
	var cards atomic.Int32
	unsub := s.Approvals.Subscribe(func(raw []byte) {
		var e struct {
			Type    string
			Request struct{ RequestID, Title, ThreadID string }
		}
		if json.Unmarshal(raw, &e) != nil || e.Type != "show" {
			return
		}
		cards.Add(1)
		if answer == "head-change" {
			f.headChanged.Store(true)
		}
		if slices.Contains([]string{"description", "schema", "effect", "removed"}, answer) {
			f.change.Store(answer)
			if err := s.MCP.Refresh(t.Context()); err != nil {
				t.Error(err)
			}
		}
		if e.Request.ThreadID != thread || e.Request.Title == "" {
			t.Error("incomplete card")
		}
		if answer == "expire" {
			return
		}
		if answer == "account" || answer == "project" {
			q := "UPDATE providers SET copilot_account_id='changed'"
			if answer == "project" {
				q = "UPDATE workspaces SET project_config='B'"
			}
			if _, err := s.DB().Exec(q); err != nil {
				t.Error(err)
			}
		}
		if answer == "remote" {
			f.revoked.Store(true)
		}
		if answer == "revoke" {
			if err := s.Approvals.Revoke("th"); err != nil {
				t.Error(err)
			}
		}
		go s.Approvals.Respond(e.Request.RequestID, answer != "deny")
	})
	defer unsub()
	var bodies []string
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		i := len(bodies)
		bodies = append(bodies, string(raw))
		w.Header().Set("Content-Type", "text/event-stream")
		delta := map[string]any{"role": "assistant"}
		finish := "stop"
		if i < len(calls) {
			c := calls[i]
			finish = "tool_calls"
			delta["tool_calls"] = []any{map[string]any{"index": 0, "id": fmt.Sprintf("tool%d", i), "type": "function", "function": map[string]any{"name": c.name, "arguments": c.input}}}
		} else {
			delta["content"] = "done"
		}
		for _, choice := range []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}, map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}} {
			data, _ := json.Marshal(map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []any{choice}})
			fmt.Fprintf(w, "data: %s\n\n", data)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer llm.Close()
	r.Fetch = llm.Client().Do
	r.Model = func(_ *nb.TurnPrepareResponse, fetch providerutils.FetchFunc) (provider.LanguageModel, error) {
		return openaicompat.New(openaicompat.Settings{Name: "test", BaseURL: llm.URL, Fetch: fetch}).ChatModel("m"), nil
	}
	names := turntools.BuiltinNames()
	var defs []nb.TurnTool
	for _, n := range names {
		defs = append(defs, nb.TurnTool{Name: n, Builtin: n, Native: &nb.TurnNativeTool{Kind: n}})
	}
	catalog := slices.Clone(names)
	for _, sv := range s.MCP.View().Servers {
		for _, tl := range sv.Tools {
			n := tl.Val("name").(string)
			if n == "whoami" || n == "get_pr" {
				continue
			}
			api := mcpclient.ToolID(sv.Name, n)
			defs = append(defs, nb.TurnTool{Name: api, Type: "function", InputSchema: jsonx.Marshal(tl.Val("inputSchema")), MCP: &nb.TurnMCPTool{Server: sv.Name, Tool: n}})
			catalog = append(catalog, api)
		}
	}
	keys := turnkeys.Service{DB: s.DB, MCP: s.MCP.View, Settings: func(context.Context) (*jsonx.Object, error) { return nil, nil }}
	req := turnkeys.KeysRequest{ThreadID: "th", Catalog: catalog, Auto: chosen == nil, MCPSeq: s.MCP.View().Seq}
	if chosen == nil {
		req.ToolKeys = []any{"__auto__"}
	} else {
		for _, k := range chosen {
			req.ToolKeys = append(req.ToolKeys, k)
		}
	}
	selection, err := keys.Keys(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	active := selection.InitialActiveTools
	if chosen != nil {
		_, active = turntools.GateChosenTools(catalog, active, chosen, []string{"Edit"}, true)
	}
	if answer == "stage" {
		for _, name := range []string{"CollabTask", "Advisor", "AskAdvisor", "DelegateAdvisor", "plugin--AdvisorLive"} {
			defs = append(defs, nb.TurnTool{Name: name, Type: "function", InputSchema: json.RawMessage(`{"type":"object"}`)})
			active = append(active, name)
			if r.AdmitTool(name) {
				t.Fatal("runtime admitted", name)
			}
		}
	}
	if answer == "unversioned" || answer == "ci-project" {
		defs = append(defs, nb.TurnTool{Name: "other__hidden", Type: "function", InputSchema: json.RawMessage(`{"type":"object"}`)})
		active = append(active, "other__hidden")
	}
	timeout := 5000
	if answer == "expire" {
		timeout = 60
	}
	limits := turnprep.MCPDirectLimits(os.Getenv)
	searchLimits := &nb.TurnNativeToolSearch{}
	if answer == "budget" {
		searchLimits.MaxLoad = 2
	}
	if answer == "tiny" {
		searchLimits.SchemaBudget = 1
	}
	raw, err := json.Marshal(map[string]any{
		"kind": "go", "threadId": thread, "turnId": "turn", "messageStorageId": "th--ui", "uiMessageId": "ui",
		"providerId": providerID, "modelId": "m", "modelMessages": []any{map[string]any{"role": "user", "content": "test"}},
		"tools": defs, "initialActiveTools": active,
		"nativeTools": nb.TurnNativeTools{Root: f.root, ToolSearch: searchLimits, TurnMCPDirect: limits},
		"mcpDirect":   limits, "toolTimeoutMs": timeout, "streamTimeoutMs": 5000,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.Run(raw)
	select {
	case fin := <-b.finish:
		if fin.Outcome == nil {
			t.Fatalf("turn error %+v", fin.Error)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timeout")
	}
	llm.Close()
	if b.leak.Load() {
		t.Fatal("unsafe stored row")
	}
	dispatched := map[string]int{}
	for _, ev := range session.AuditEvents() {
		if ev.Dispatched {
			dispatched[ev.APIName]++
		}
	}
	t.Logf("dispatch=%v", dispatched)
	t.Logf("host counts checks=%d merges=%d get_pr=%d aux=%d", f.checks.Load(), f.merges.Load(), f.heads.Load(), f.aux.Load())
	for _, event := range session.AuditEvents() {
		observed = append(observed, []any{event.APIName, event.Path, event.Decision, event.Reason, event.Dispatched})
		t.Logf("audit %s %s %s %s sent=%v", event.APIName, event.Path, event.Decision, event.Reason, event.Dispatched)
	}
	if (answer == "stage" || answer == "unversioned") && len(dispatched) != 0 {
		t.Fatal("unexpected dispatch")
	}
	if len(calls) == 4 && (dispatched["Read"] != 1 || dispatched["Write"] != 1 || dispatched["ToolSearch"] != 1 || dispatched[claim.name] != 1) {
		t.Error("expected one execution per tool")
	}
	if b.fallback.Load() != 0 || len(bodies) != len(calls)+1 {
		t.Fatalf("fallback=%d requests=%d want=%d", b.fallback.Load(), len(bodies), len(calls)+1)
	}
	var wire [][]string
	var results []string
	for i, body := range bodies {
		var req struct {
			Messages []struct {
				Role    string
				Content any
			}
			Tools []struct{ Function struct{ Name string } }
		}
		if json.Unmarshal([]byte(body), &req) != nil {
			t.Fatal("bad wire")
		}
		var sent []string
		for _, tool := range req.Tools {
			if tool.Function.Name == "other__hidden" {
				t.Fatal("unversioned MCP exposed")
			}
			sent = append(sent, tool.Function.Name)
			if answer == "stage" && (strings.Contains(tool.Function.Name, "Advisor") || strings.HasPrefix(tool.Function.Name, "Collab")) {
				t.Fatal("stage exposed")
			}
		}
		if i == 0 && (!slices.Equal(sent, chosen) && chosen != nil || chosen == nil && (!slices.Contains(sent, "Read") || !slices.Contains(sent, "ToolSearch") || slices.Contains(sent, claim.name))) {
			t.Fatalf("selection %v sent %v", chosen, sent)
		}
		t.Logf("request %d tools=%v", i, sent)
		wire = append(wire, append([]string{}, sent...))
		if i > 0 {
			for j := len(req.Messages) - 1; j >= 0; j-- {
				m := req.Messages[j]
				if m.Role != "tool" {
					continue
				}
				value := strings.ReplaceAll(fmt.Sprint(m.Content), f.root, "<root>")
				value = strings.ReplaceAll(value, strings.ReplaceAll(f.root, `\`, `\\`), "<root>")
				results = append(results, value)
				break
			}
		}
		f.last = sent
		if strings.Contains(body, "B_ONLY") || strings.Contains(body, "EXTRA_ONLY") {
			t.Fatal("out-of-scope result in model history")
		}
	}
	t.Logf("cards=%d writes=%d whoami=%d get_task=%d fallback=%d", cards.Load(), f.writes.Load(), f.who.Load(), f.reads.Load(), b.fallback.Load())
	var targets []any
	for _, call := range calls {
		targets = append(targets, []string{call.name, strings.ReplaceAll(call.input, strings.ReplaceAll(f.root, `\`, `\\`), "<root>")})
	}
	trace, err := json.Marshal(map[string]any{"name": t.Name(), "mode": answer, "visible": visible, "requests": wire, "results": results, "audit": observed, "dispatch": dispatched, "cards": cards.Load(), "claim": f.writes.Load() - startWrites, "checks": f.checks.Load(), "merge": f.merges.Load(), "getPR": f.heads.Load(), "aux": f.aux.Load(), "fallback": b.fallback.Load(), "target": targets})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("G1_TRACE %s", trace)
	return bodies, int(cards.Load())
}

func TestG1Runner(t *testing.T) {
	t.Run("legacy-restart", func(t *testing.T) {
		if os.Getenv("G1_LEGACY_CHILD") != "1" {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestG1Runner$/^legacy-restart$", "-test.v")
			cmd.Env = append(os.Environ(), "G1_LEGACY_CHILD=1", "ALMA_MCP_SEARCH=legacy")
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "legacy recovered") {
				t.Fatalf("%v %s", err, out)
			}
			t.Logf("child %s", out)
			return
		}
		f := newG1Host(t)
		if _, err := f.s.DB().Exec(`INSERT INTO chat_messages VALUES ('old','th',1,'{"loadedTools":["other__hidden","desk__get_checks"]}',null)`); err != nil {
			t.Fatal(err)
		}
		b, n := f.run(t, nil, "deny", g1Call{"ToolSearch", `{"query":"claim task"}`}, claim)
		if f.aux.Load() != 1 || n != 1 || f.writes.Load() != 0 || !slices.Contains(f.last, claim.name) || strings.Contains(b[0], "desk__get_checks") || strings.Contains(strings.Join(b, ""), "other__hidden") {
			t.Fatal("legacy scope")
		}
		t.Log("legacy recovered")
	})
	t.Run("budget", func(t *testing.T) {
		f := newG1Host(t)
		b, _ := f.run(t, nil, "budget", g1Call{"ToolSearch", `{"query":"task","type":"mcp","limit":5}`})
		var req struct {
			Messages []struct {
				Role    string
				Content any
			}
		}
		if err := json.Unmarshal([]byte(b[1]), &req); err != nil {
			t.Fatal(err)
		}
		var result struct {
			Found             int
			Tools, Candidates []struct{ ID string }
		}
		for _, m := range req.Messages {
			if m.Role == "tool" {
				if err := json.Unmarshal([]byte(m.Content.(string)), &result); err != nil {
					t.Fatal(err)
				}
			}
		}
		if result.Found != 5 || len(result.Tools) != 2 || len(result.Candidates) != 3 {
			t.Fatalf("budget %+v", result)
		}
		for _, tool := range result.Tools {
			if !slices.Contains(f.last, tool.ID) {
				t.Fatal("activation missing")
			}
		}
		for _, tool := range result.Candidates {
			if slices.Contains(f.last, tool.ID) {
				t.Fatal("candidate activated")
			}
		}
		t.Logf("search %+v", result)
	})
	for _, mode := range []string{"tiny", "no-match", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			f := newG1Host(t)
			query, want := "desk__claim_task", "OVER_BUDGET"
			if mode == "no-match" {
				query, want = "查天气", "NO_MATCH"
			}
			if mode == "unavailable" {
				f.s.MCP.StopAll()
				want = "SEARCH_UNAVAILABLE"
			}
			b, _ := f.run(t, nil, mode, g1Call{"ToolSearch", fmt.Sprintf(`{"query":%q}`, query)})
			if !strings.Contains(b[1], want) || !slices.Contains(f.last, "Read") || slices.Contains(f.last, claim.name) || f.writes.Load() != 0 {
				t.Fatalf("missing %s: %.750s", want, b[1])
			}
			t.Log("result", want)
		})
	}
	for _, mode := range []string{"description", "schema", "effect", "removed"} {
		t.Run("refresh-"+mode, func(t *testing.T) {
			f := newG1Host(t)
			seq := f.s.MCP.View().Seq
			b, n := f.run(t, nil, mode, g1Call{"ToolSearch", `{"query":"desk__claim_task"}`}, claim)
			if n != 1 || f.writes.Load() != 0 || seq == f.s.MCP.View().Seq || !strings.Contains(b[2], "STALE_CONTEXT") || slices.Contains(f.last, claim.name) {
				t.Fatalf("stale approval %.900s", b[2])
			}
			t.Log("result STALE_CONTEXT")
		})
	}
	for _, mode := range []string{"head-keep", "head-change"} {
		t.Run(mode, func(t *testing.T) {
			f := newG1Host(t)
			c := g1Call{"desk__merge_pr", `{"projectId":"A","repository":"repo","pr":128,"head":"h1"}`}
			b, n := f.run(t, []string{c.name}, mode, c)
			if n != 1 || f.heads.Load() != 2 {
				t.Fatalf("did not reach both HEAD checks: %.800s", b[1])
			}
			if mode == "head-change" {
				if f.merges.Load() != 0 || !strings.Contains(b[1], "STALE_CONTEXT") {
					t.Fatal("stale HEAD")
				}
				t.Log("h1 -> h2 STALE_CONTEXT")
			} else if f.merges.Load() != 1 || !strings.Contains(b[1], "merged") {
				t.Fatal("approved h1 not sent")
			}
		})
	}
	for _, mode := range []string{"ci-valid", "ci-foreign", "ci-extra", "ci-project"} {
		t.Run(mode, func(t *testing.T) {
			f := newG1Host(t)
			f.wrong.Store(mode == "ci-foreign")
			c := g1Call{"desk__get_checks", `{"projectId":"A","repository":"repo","pr":128}`}
			if mode == "ci-extra" {
				c.input = strings.TrimSuffix(c.input, "}") + `,"text":"unapproved"}`
			}
			if mode == "ci-project" {
				c.input = strings.Replace(c.input, `"A"`, `"B"`, 1)
			}
			b, n := f.run(t, nil, mode, g1Call{"ToolSearch", `{"query":"desk__get_checks"}`}, c)
			want := int32(1)
			if mode == "ci-extra" || mode == "ci-project" {
				want = 0
			}
			if n != 0 || f.checks.Load() != want || !strings.Contains(b[1], c.name) || strings.Contains(strings.Join(b, ""), "other__") {
				t.Fatalf("wrong dispatch %.900s", b[2])
			}
			reason := "SCOPE_DENIED"
			if mode == "ci-valid" {
				reason = "success"
			}
			if !strings.Contains(b[2], reason) || strings.Contains(b[2], "failure") {
				t.Fatalf("unsafe projection %.1000s", b[2])
			}
			t.Log("projection", reason)
		})
	}
	t.Run("unversioned", func(t *testing.T) {
		f := newG1Host(t)
		_, n := f.run(t, nil, "unversioned", g1Call{"other__hidden", `{}`})
		if n != 0 || f.writes.Load() != 0 {
			t.Fatal("unverified fallback")
		}
	})
	for _, mode := range []string{"missing", "failed", "mismatch", "rollback"} {
		t.Run("stage-"+mode, func(t *testing.T) {
			f := newG1Host(t)
			path := filepath.Join(f.root, "gate.json")
			t.Setenv("ALMA_G1_GATE_EVIDENCE", path)
			if mode != "missing" {
				record := map[string]any{"version": "p0-v1", "policy": "synthetic-u1-v1", "status": "passed"}
				switch mode {
				case "failed":
					record["status"] = "failed"
				case "mismatch":
					record["version"] = "v0"
				case "rollback":
					record["rolledBack"] = true
				}
				raw, _ := json.Marshal(record)
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			want := map[string]string{"missing": "MISSING", "failed": "FAILED", "mismatch": "MISMATCH", "rollback": "ROLLBACK"}[mode]
			if err := f.s.CheckStageGate("P4", ""); err == nil || !strings.HasPrefix(err.Error(), "G1_GATE_"+want) {
				t.Fatalf("wrong stage error %v", err)
			}
			env := f.s.p3Environment([]string{"ALMA_COLLAB_NATIVE=1", "ALMA_ADVISOR=1", "ALMA_ADVISOR_LIVE=1", "ALMA_ADVISOR_DELEGATE=1", "CONTROL=1"})
			if !slices.Equal(env, []string{"CONTROL=1"}) {
				t.Fatal(env)
			}
			_, n := f.run(t, nil, "stage", g1Call{"Advisor", `{}`})
			if n != 0 || f.writes.Load() != 0 {
				t.Fatal("later-stage dispatch")
			}
		})
	}
	t.Run("legacy", func(t *testing.T) {
		f := newG1Host(t)
		t.Setenv("ALMA_MCP_SEARCH", "legacy")
		t.Setenv("ALMA_MCP_POLICY", "off")
		_, n := f.run(t, []string{claim.name}, "project", claim)
		if n != 1 || f.writes.Load() != 0 {
			t.Fatal("rollback bypass")
		}
	})
	read := g1Call{"Read", `{"file_path":"seed.txt"}`}
	write := g1Call{"Write", `{"file_path":"out.txt","content":"saved"}`}
	search := g1Call{"ToolSearch", `{"query":"desk__claim_task"}`}
	t.Run("wire", func(t *testing.T) {
		f := newG1Host(t)
		if err := os.WriteFile(filepath.Join(f.root, "seed.txt"), []byte("seed-marker"), 0600); err != nil {
			t.Fatal(err)
		}
		b, n := f.run(t, nil, "allow", read, search, claim, write)
		out, err := os.ReadFile(filepath.Join(f.root, "out.txt"))
		if n != 2 || f.writes.Load() != 1 || string(out) != "saved" || err != nil || !strings.Contains(b[1], "seed-marker") || !strings.Contains(b[2], "catalogRevision") || !strings.Contains(b[2], `"name":"desk__claim_task"`) || !strings.Contains(b[4], "bytes_written") {
			t.Fatalf("wire mismatch cards=%d file=%v %q last=%s", n, err, out, b[4][:min(1800, len(b[4]))])
		}
		f.run(t, []string{"Read"}, "allow", read)
		f.run(t, []string{}, "allow")
	})
	for _, answer := range []string{"deny", "expire"} {
		t.Run("write-"+answer, func(t *testing.T) {
			f := newG1Host(t)
			_, n := f.run(t, nil, answer, write)
			if _, err := os.Stat(filepath.Join(f.root, "out.txt")); !os.IsNotExist(err) || n != 1 {
				t.Fatal("write reached filesystem")
			}
		})
	}
	for _, a := range []string{"deny", "expire", "account", "project", "remote", "revoke"} {
		t.Run(a, func(t *testing.T) {
			f := newG1Host(t)
			seq := f.s.MCP.View().Seq
			_, n := f.run(t, nil, a, search, claim)
			if n != 1 || f.writes.Load() != 0 || seq != f.s.MCP.View().Seq || len(f.s.Approvals.Pending()) != 0 {
				t.Fatal("denial failed")
			}
		})
	}
	t.Run("readback", func(t *testing.T) {
		f := newG1Host(t)
		f.drop.Store(true)
		f.wrong.Store(true)
		b, n := f.run(t, nil, "allow", search, claim)
		if n != 1 || !strings.Contains(b[2], "OUTCOME_UNKNOWN") || f.writes.Load() != 1 {
			t.Fatal("not pending")
		}
		changed := g1Call{claim.name, strings.ReplaceAll(claim.input, "1", "2")}
		t.Setenv("ALMA_MCP_SEARCH", "legacy")
		b, n = f.run(t, []string{claim.name}, "allow", changed)
		if n != 0 || !strings.Contains(b[1], "OUTCOME_UNKNOWN") {
			t.Fatal("wrong project confirmed")
		}
		t.Setenv("ALMA_MCP_SEARCH", "")
		f.wrong.Store(false)
		b, n = f.run(t, nil, "allow", search, changed)
		if n != 0 || !strings.Contains(b[2], "verifiedBy") || f.writes.Load() != 1 {
			t.Fatal("readback failed")
		}
		_, n = f.run(t, nil, "allow", search, claim)
		if n != 1 || f.writes.Load() != 1 {
			t.Fatal("ownership not checked")
		}
	})
}

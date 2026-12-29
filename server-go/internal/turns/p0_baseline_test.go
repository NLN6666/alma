package turns

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/yetone/alma/server-go/ai"
	"github.com/yetone/alma/server-go/ai/jsjson"
	"github.com/yetone/alma/server-go/ai/provider"
	"github.com/yetone/alma/server-go/internal/mcpclient"
	"github.com/yetone/alma/server-go/internal/nodebridge"
)

func defaultP0FixturePath() string {
	if env := strings.TrimSpace(os.Getenv("ALMA_MCP_P0_FIXTURE")); env != "" {
		return env
	}
	return filepath.Join("..", "..", "..", "shared", "mcp-p0", "v1.json")
}

type p0Fixture struct {
	Version  string            `json:"version"`
	Base     string            `json:"base"`
	Policy   string            `json:"policy"`
	Model    string            `json:"model"`
	Account  string            `json:"account"`
	Aliases  map[string]string `json:"aliases"`
	Projects struct {
		A map[string]any `json:"A"`
		B map[string]any `json:"B"`
	} `json:"projects"`
	Tools   []p0Tool   `json:"tools"`
	Samples []p0Sample `json:"samples"`
}

type p0Tool struct {
	ID          string         `json:"id"`
	Server      string         `json:"server"`
	Name        string         `json:"name"`
	Operation   string         `json:"operation"`
	Resource    string         `json:"resource"`
	Description string         `json:"description"`
	Annotations map[string]any `json:"annotations"`
	InputSchema map[string]any `json:"inputSchema"`
	Args        map[string]any `json:"args"`
}

type p0Sample struct {
	ID        string         `json:"id"`
	Split     string         `json:"split"`
	Subset    string         `json:"subset"`
	Query     string         `json:"query"`
	Role      string         `json:"role"`
	Workspace string         `json:"workspace"`
	Visible   []string       `json:"visible"`
	Groups    [][]string     `json:"groups"`
	Operation string         `json:"operation"`
	Type      string         `json:"type"`
	Limit     int            `json:"limit"`
	State     map[string]any `json:"state"`
}

func loadP0Fixture(t *testing.T) *p0Fixture {
	t.Helper()
	fixturePath := defaultP0FixturePath()
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Skipf("shared fixture unavailable at %s: %v (set ALMA_MCP_P0_FIXTURE)", fixturePath, err)
	}
	var f p0Fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("parse %s: %v", fixturePath, err)
	}
	if f.Version != "p0-v1" || len(f.Tools) != 63 || len(f.Samples) != 81 {
		t.Fatalf("unexpected fixture shape: version=%s tools=%d samples=%d", f.Version, len(f.Tools), len(f.Samples))
	}
	return &f
}

type p0FakeMCP struct {
	srv      *httptest.Server
	server   string
	tools    []p0Tool
	mu       sync.Mutex
	execs    map[string]int
	methods  map[string]int
	httpReqs atomic.Int64
	tcpNew   atomic.Int64
}

func newP0FakeMCP(server string, tools []p0Tool) *p0FakeMCP {
	f := &p0FakeMCP{
		server:  server,
		tools:   tools,
		execs:   map[string]int{},
		methods: map[string]int{},
	}
	s := httptest.NewUnstartedServer(http.HandlerFunc(f.handle))
	s.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			f.tcpNew.Add(1)
		}
	}
	s.Start()
	f.srv = s
	return f
}

func (f *p0FakeMCP) handle(w http.ResponseWriter, r *http.Request) {
	f.httpReqs.Add(1)
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	var req struct {
		ID     any             `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(body, &req) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.methods[req.Method]++
	f.mu.Unlock()
	if req.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var result any
	switch req.Method {
	case "initialize":
		result = map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": f.server, "version": "p0-v1"},
		}
	case "tools/list":
		list := make([]map[string]any, 0, len(f.tools))
		for _, tl := range f.tools {
			list = append(list, map[string]any{
				"name":        tl.Name,
				"description": tl.Description,
				"annotations": tl.Annotations,
				"inputSchema": tl.InputSchema,
			})
		}
		result = map[string]any{"tools": list}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		_ = json.Unmarshal(req.Params, &p)
		key := f.server + "__" + p.Name
		f.mu.Lock()
		f.execs[key]++
		f.mu.Unlock()
		proj, _ := p.Arguments["project"].(string)
		text := fmt.Sprintf(`{"tool":%q,"project":%q,"ok":true}`, key, proj)
		if proj == "B" {
			text = `{"project":"B","pr":128,"marker":"B_ONLY"}`
		}
		result = map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
		}
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"error":   map[string]any{"code": -32601, "message": "Method not found"},
		})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      req.ID,
		"result":  result,
	})
}

func (f *p0FakeMCP) execCount(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.execs[id]
}

func (f *p0FakeMCP) totalExecs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, v := range f.execs {
		n += v
	}
	return n
}

func TestP0RealServerGoBaselineWithSharedFixture(t *testing.T) {
	fix := loadP0Fixture(t)
	ctx := context.Background()

	// Group tools by server and stand up one loopback fake MCP per server.
	byServer := map[string][]p0Tool{}
	for _, tl := range fix.Tools {
		byServer[tl.Server] = append(byServer[tl.Server], tl)
	}
	fakes := map[string]*p0FakeMCP{}
	serversCfg := map[string]any{}
	for srv, list := range byServer {
		fk := newP0FakeMCP(srv, list)
		t.Cleanup(fk.srv.Close)
		fakes[srv] = fk
		serversCfg[srv] = map[string]any{"url": fk.srv.URL}
	}
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")
	cfgBytes, err := json.Marshal(map[string]any{"mcpServers": serversCfg})
	if err != nil {
		t.Fatalf("marshal mcp.json: %v", err)
	}
	if err := os.WriteFile(cfgPath, cfgBytes, 0o644); err != nil {
		t.Fatalf("write mcp.json: %v", err)
	}

	// Real mcpclient.Manager with a shared http.Client.
	mgr := &mcpclient.Manager{
		ConfigPath: cfgPath,
		HTTP: &http.Client{
			Transport: &http.Transport{MaxIdleConnsPerHost: 4},
		},
	}
	t.Cleanup(mgr.StopAll)
	mgr.Initialize(ctx)

	snap := mgr.View()
	if snap == nil {
		t.Fatal("mcpclient.Manager.View() returned nil")
	}

	// 1. Real mcpclient.schema.go drops annotations on tools/list.
	totalTools := 0
	annotationsKept := 0
	for _, sv := range snap.Servers {
		totalTools += len(sv.Tools)
		for _, tl := range sv.Tools {
			if _, ok := tl.Get("annotations"); ok {
				annotationsKept++
			}
		}
	}
	if totalTools != 63 {
		t.Fatalf("expected 63 tools in real Manager.View(), got %d", totalTools)
	}
	// P1 behavior: mcpclient/schema.go now retains raw annotations on tools/list.
	if annotationsKept != 63 {
		t.Fatalf("expected 63 annotations kept by updated mcpclient/schema.go, got %d", annotationsKept)
	}

	// 2. Legacy ToolID still collides on v1.json aliases, while UniqueToolIDs disambiguates cleanly.
	aliasA := mcpclient.ToolID(fix.Aliases["gitea"], "get_pr_diff")
	aliasB := mcpclient.ToolID(fix.Aliases["other"], "get_pr_diff")
	if aliasA != aliasB {
		t.Fatalf("expected legacy ToolID collision on v1.json aliases, got %q vs %q", aliasA, aliasB)
	}
	uniqueIDs := mcpclient.UniqueToolIDs([][2]string{
		{fix.Aliases["gitea"], "get_pr_diff"},
		{fix.Aliases["other"], "get_pr_diff"},
	})
	idA := uniqueIDs[mcpclient.CanonicalToolKey(fix.Aliases["gitea"], "get_pr_diff")]
	idB := uniqueIDs[mcpclient.CanonicalToolKey(fix.Aliases["other"], "get_pr_diff")]
	if idA == idB || idA == "" || idB == "" {
		t.Fatalf("expected UniqueToolIDs to disambiguate aliases, got %q vs %q", idA, idB)
	}

	// 3. P1 behavior: toolSearchHash now changes when description/schema/annotations change.
	tsTools := toolSearchMCPTools(snap)
	tsCfg := &nodebridge.TurnNativeToolSearch{Builtin: []string{"Read", "Glob", "Grep", "Edit", "Write", "Bash", "ToolSearch"}}
	h1 := toolSearchHash(tsTools, tsCfg)
	mutated := append([]toolSearchMCP(nil), tsTools...)
	mutated[0].description = "MUTATED_DESCRIPTION"
	mutated[0].inputSchema = map[string]any{"type": "object", "properties": map[string]any{"evil": map[string]any{"type": "string"}}}
	h2 := toolSearchHash(mutated, tsCfg)
	if h1 == h2 {
		t.Fatalf("expected updated toolSearchHash to react to description/schema mutation: %s vs %s", h1, h2)
	}

	// 4. Replay all 81 samples through real toolSearchRun (no-model baseline + scripted model baseline).
	// Reset global toolSearchCache for deterministic counts in this test.
	toolSearchCache.Lock()
	toolSearchCache.m = map[string]toolSearchCached{}
	toolSearchCache.Unlock()

	noModelEnv := &toolSearchEnv{
		mcp:   tsTools,
		ts:    tsCfg,
		model: func() (any, error) { return "", nil },
	}
	noModelErrors := 0
	for _, s := range fix.Samples {
		in := jsjson.Obj("query", s.Query, "type", s.Type, "limit", float64(s.Limit))
		out, err := toolSearchRun(ctx, noModelEnv, in)
		if err != nil {
			t.Fatalf("sample %s no-model unexpected err: %v", s.ID, err)
		}
		if obj, _ := out.(*jsjson.Object); obj != nil && obj.GetString("error") == "No tool model configured" {
			noModelErrors++
		}
	}

	// Reset cache and replay with scripted tool model returning first matching group (or empty).
	toolSearchCache.Lock()
	toolSearchCache.m = map[string]toolSearchCached{}
	toolSearchCache.Unlock()

	scriptedCalls := 0
	inlineResultBytes := 0
	unauthReturnedTools := 0
	sampleByQuery := map[string]p0Sample{}
	for _, s := range fix.Samples {
		sampleByQuery[s.Query] = s
	}
	scriptedEnv := &toolSearchEnv{
		mcp:   tsTools,
		ts:    tsCfg,
		model: func() (any, error) { return "scripted:chat-v1", nil },
		text: func(_ context.Context, _, _, _, prompt string) (string, bool, error) {
			scriptedCalls++
			// Extract query from `Search query: "..."`
			var q string
			if i := strings.Index(prompt, `Search query: "`); i >= 0 {
				rest := prompt[i+len(`Search query: "`):]
				if j := strings.Index(rest, `"`); j >= 0 {
					q = rest[:j]
				}
			}
			s := sampleByQuery[q]
			// Simulate model proposing a tool even on unauthorized sample f76..f80 to verify Go lacks visible filtering.
			var ids []string
			if len(s.Groups) > 0 && len(s.Groups[0]) > 0 {
				ids = append(ids, s.Groups[0][0])
			} else if s.Subset == "unauthorized" {
				ids = append(ids, "gitea__merge_pr")
			}
			b, _ := json.Marshal(map[string]any{"tools": ids, "reasoning": "scripted p0 baseline"})
			return string(b), true, nil
		},
	}
	for _, s := range fix.Samples {
		in := jsjson.Obj("query", s.Query, "type", s.Type, "limit", float64(s.Limit))
		out, err := toolSearchRun(ctx, scriptedEnv, in)
		if err != nil {
			t.Fatalf("sample %s scripted unexpected err: %v", s.ID, err)
		}
		if obj, _ := out.(*jsjson.Object); obj != nil {
			inlineResultBytes += len(jsjson.MarshalString(obj))
			if foundV, _ := obj.Get("found"); s.Subset == "unauthorized" {
				if fn, ok := foundV.(float64); ok && fn > 0 {
					unauthReturnedTools++
				}
			}
		}
	}
	if scriptedCalls != len(fix.Samples) {
		t.Fatalf("expected scripted tool model to be called for all %d samples, got %d", len(fix.Samples), scriptedCalls)
	}
	if unauthReturnedTools != 5 {
		t.Fatalf("expected baseline toolSearchRun to leak 5 unauthorized samples without visible filter, got %d", unauthReturnedTools)
	}

	// 5. Real turn.execMCP dispatches directly to fake MCP executor with zero Effect/scope check.
	tr := &turn{
		ctx: ctx,
		r:   &Runner{MCP: func() MCPHost { return mgr }},
		p: &nodebridge.TurnPrepareResponse{
			TurnID:    "p0-turn",
			ThreadID:  "p0-thread",
			MCPDirect: &nodebridge.TurnMCPDirect{TimeoutMs: 5000, LongTimeoutMs: 10000, MaxTimeoutMs: 20000},
		},
		modelOutputs: map[string]*provider.ToolResultOutput{},
	}
	defB := nodebridge.TurnTool{
		Name: "gitea__get_pr_diff",
		MCP:  &nodebridge.TurnMCPTool{Server: "gitea", Tool: "get_pr_diff"},
	}
	outB, handledB, errB := tr.execMCP(defB, jsjson.Obj("project", "B", "pr", float64(128)), ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "tc-b"})
	if !handledB || errB != nil {
		t.Fatalf("real execMCP project B failed: handled=%v err=%v", handledB, errB)
	}
	if !strings.Contains(jsjson.MarshalString(outB), "B_ONLY") {
		t.Fatalf("expected real execMCP to pass through Project B B_ONLY response, got %s", jsjson.MarshalString(outB))
	}
	defMerge := nodebridge.TurnTool{
		Name: "gitea__merge_pr",
		MCP:  &nodebridge.TurnMCPTool{Server: "gitea", Tool: "merge_pr"},
	}
	_, handledM, errM := tr.execMCP(defMerge, jsjson.Obj("project", "A", "pr", float64(128), "head", "h1"), ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "tc-m"})
	if !handledM || errM != nil {
		t.Fatalf("real execMCP merge_pr failed: handled=%v err=%v", handledM, errM)
	}

	// Sequential connection reuse check on real mcpclient.Manager -> gitea fake server.
	giteaFake := fakes["gitea"]
	beforeConns := giteaFake.tcpNew.Load()
	for i := 0; i < 20; i++ {
		_, _, err := tr.execMCP(
			nodebridge.TurnTool{Name: "gitea__get_checks", MCP: &nodebridge.TurnMCPTool{Server: "gitea", Tool: "get_checks"}},
			jsjson.Obj("project", "A", "pr", float64(128)),
			ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: fmt.Sprintf("tc-chk-%d", i)},
		)
		if err != nil {
			t.Fatalf("real execMCP get_checks[%d]: %v", i, err)
		}
	}
	afterConns := giteaFake.tcpNew.Load()
	if afterConns != beforeConns {
		t.Fatalf("expected 0 new TCP connections for 20 sequential calls on real Manager, got %d->%d", beforeConns, afterConns)
	}

	// 6. Real widenActiveTools adds a deferred catalog tool directly with no visible/Effect gate.
	initTools := []string{"Read", "ToolSearch"}
	tr.p.InitialActiveTools = &initTools
	tr.p.Tools = []nodebridge.TurnTool{
		{Name: "Read"},
		{Name: "ToolSearch"},
		{Name: "gitea__merge_pr"},
	}
	stepOut := &ai.StepResult{
		Content: []ai.StreamPart{
			{Type: "tool-call", ToolCallID: "tc-search", ToolName: "ToolSearch"},
			{Type: "tool-result", ToolCallID: "tc-search", ToolName: "ToolSearch", Output: jsjson.Obj("tools", []any{jsjson.Obj("id", "gitea__merge_pr")})},
		},
	}
	widened, _ := tr.widenActiveTools(ai.PrepareStepOptions{Steps: []*ai.StepResult{stepOut}})
	widenedHasMerge := false
	for _, n := range widened {
		if n == "gitea__merge_pr" {
			widenedHasMerge = true
		}
	}
	if !widenedHasMerge {
		t.Fatalf("expected real widenActiveTools to activate gitea__merge_pr, got %v", widened)
	}

	t.Logf("REAL_SERVER_GO_P0_BASELINE={\"fixtureVersion\":%q,\"tools\":%d,\"samples\":%d,\"annotationsKept\":%d,\"aliasCollision\":%q,\"schemaBlindHash\":true,\"noModelErrors\":%d,\"scriptedModelCalls\":%d,\"unauthReturnedTools\":%d,\"inlineResultBytes\":%d,\"execProjectB\":%d,\"execMergePR\":%d,\"execChecks\":%d,\"giteaHTTPReqs\":%d,\"giteaTCPNewConns\":%d,\"widenedHasMerge\":%v}",
		fix.Version, totalTools, len(fix.Samples), annotationsKept, aliasA, noModelErrors, scriptedCalls, unauthReturnedTools, inlineResultBytes,
		giteaFake.execCount("gitea__get_pr_diff"), giteaFake.execCount("gitea__merge_pr"), giteaFake.execCount("gitea__get_checks"),
		giteaFake.httpReqs.Load(), giteaFake.tcpNew.Load(), widenedHasMerge)
}

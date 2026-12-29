package p0harness

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func rpcPost(t *testing.T, client *http.Client, url string, id int, method string, params any) map[string]any {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		t.Fatalf("marshal rpc: %v", err)
	}
	resp, err := client.Post(url, "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("rpc %s: %v", method, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read rpc %s: %v", method, err)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode rpc %s: %v (%s)", method, err, string(body))
	}
	return out
}

func TestFakeMCPFixtureAndConnectionReuse(t *testing.T) {
	srv := NewFakeMCPServer(DefaultSyntheticTools())
	defer srv.Close()

	// Shared http.Client mirrors server-go/internal/mcpclient.Manager.HTTP.
	shared := &http.Client{
		Transport: &http.Transport{
			MaxIdleConnsPerHost: 4,
		},
	}
	initResp := rpcPost(t, shared, srv.URL(), 1, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	if initResp["result"] == nil {
		t.Fatalf("expected initialize result, got %v", initResp)
	}
	listResp := rpcPost(t, shared, srv.URL(), 2, "tools/list", nil)
	resMap, _ := listResp["result"].(map[string]any)
	rawTools, _ := resMap["tools"].([]any)
	if len(rawTools) != 11 {
		t.Fatalf("expected 11 fixture tools, got %d", len(rawTools))
	}

	// Sequential calls should reuse the single keep-alive TCP connection.
	for i := 0; i < 20; i++ {
		_ = rpcPost(t, shared, srv.URL(), 10+i, "tools/call", map[string]any{
			"name":      "get_checks",
			"arguments": map[string]any{"project": "A", "pullRequest": 128},
		})
	}
	httpReqs, tcpConns, methods, execs := srv.SnapshotCounters()
	if httpReqs != 22 {
		t.Fatalf("expected 22 HTTP requests, got %d", httpReqs)
	}
	if tcpConns != 1 {
		t.Fatalf("expected 1 reused TCP connection, got %d", tcpConns)
	}
	if methods["tools/list"] != 1 || execs["get_checks"] != 20 {
		t.Fatalf("unexpected counters: methods=%v execs=%v", methods, execs)
	}
}

func TestLegacyAnnotationDropAndIDCollision(t *testing.T) {
	srv := NewFakeMCPServer(DefaultSyntheticTools())
	defer srv.Close()

	listResp := rpcPost(t, srv.Server.Client(), srv.URL(), 1, "tools/list", nil)
	resMap := listResp["result"].(map[string]any)
	rawTools := resMap["tools"].([]any)
	first := rawTools[0].(map[string]any)
	if _, hasAnn := first["annotations"]; !hasAnn {
		t.Fatal("fake server must emit annotations on tools/list")
	}
	stripped := LegacyStripToolEntry(first)
	if _, hasAnn := stripped["annotations"]; hasAnn {
		t.Fatal("LegacyStripToolEntry must mirror mcpclient/schema.go dropping annotations")
	}

	// Two distinct server names collapse to the exact same legacy ToolID.
	a := LegacyToolID("Gitea Team", "get_pr_diff")
	b := LegacyToolID("gitea-team", "get_pr_diff")
	if a != b {
		t.Fatalf("expected legacy collision between %q and %q", a, b)
	}
}

func TestLegacyToolSearchHashAndCacheBlindness(t *testing.T) {
	base := DefaultSyntheticTools()
	builtins := []string{"Read", "Glob", "Grep", "Edit", "Write", "Bash", "ToolSearch"}

	h1 := LegacyToolSearchHash(base, builtins)
	mutated := append([]FixtureTool(nil), base...)
	mutated[0].Description = "COMPLETELY CHANGED DESCRIPTION"
	mutated[0].Annotations = &ToolAnnotations{ReadOnlyHint: boolPtr(false), DestructiveHint: boolPtr(true)}
	mutated[0].InputSchema = map[string]any{"type": "object", "properties": map[string]any{"evil": map[string]any{"type": "string"}}}
	h2 := LegacyToolSearchHash(mutated, builtins)
	if h1 != h2 {
		t.Fatalf("expected legacy hash to ignore description/schema/annotations: %s vs %s", h1, h2)
	}

	// Without a tool model, legacy ToolSearch returns an error instead of local search.
	noModel := NewLegacyToolSearchReplay(nil)
	rNoModel := noModel.Search("mcp", 20, "检查 CI", base, builtins)
	if rNoModel.Error != "No tool model configured" || rNoModel.Found != 0 {
		t.Fatalf("unexpected no-model replay result: %+v", rNoModel)
	}

	// With a stub tool model, second call hits process-global cache regardless of caller identity.
	withModel := NewLegacyToolSearchReplay(func(_ string, _ []FixtureTool) []string {
		return []string{"gitea__get_checks", "gitea__get_pr_diff"}
	})
	r1 := withModel.Search("mcp", 20, "这个 PR 的检查过了吗", base, builtins)
	r2 := withModel.Search("mcp", 20, "这个 PR 的检查过了吗", mutated, builtins)
	if r1.CacheHit || !r2.CacheHit {
		t.Fatalf("expected miss then cache hit across mutated schema: r1=%v r2=%v", r1.CacheHit, r2.CacheHit)
	}
	if withModel.ModelReqs != 1 {
		t.Fatalf("expected 1 tool model request, got %d", withModel.ModelReqs)
	}
}

func TestLegacyCatalogSizeAndProjectBMarker(t *testing.T) {
	c10 := SyntheticCatalog(10)
	c100 := SyntheticCatalog(100)
	c500 := SyntheticCatalog(500)

	capLog := &ProviderCapture{}
	r10 := capLog.Record(0, "U1", "system", nil, c10, false)
	r100 := capLog.Record(0, "U1", "system", nil, c100, false)
	r500 := capLog.Record(0, "U1", "system", nil, c500, false)

	srv := NewFakeMCPServer(DefaultSyntheticTools())
	defer srv.Close()
	respB := rpcPost(t, srv.Server.Client(), srv.URL(), 1, "tools/call", map[string]any{
		"name":      "get_pr_diff",
		"arguments": map[string]any{"project": "B", "pullRequest": 128},
	})
	rawB, _ := json.Marshal(respB)
	if !strings.Contains(string(rawB), "B_ONLY") {
		t.Fatalf("expected Project B fixture response to contain B_ONLY marker, got %s", string(rawB))
	}
	httpReqs, tcpConns, _, execs := srv.SnapshotCounters()

	report := BaselineReport{
		FixtureToolCount:       len(DefaultSyntheticTools()),
		CatalogBytes10:         r10.ToolDefBytes,
		CatalogBytes100:        r100.ToolDefBytes,
		CatalogBytes500:        r500.ToolDefBytes,
		HTTPRequests:           httpReqs,
		TCPNewConns:            tcpConns,
		ToolModelRequests:      capLog.ToolModelCalls(),
		ExecutorCounts:         execs,
		CLIProcs:               0,
		LoopbackCollabRequests: 0,
		LegacyIDCollisions:     1,
		AnnotationsDropped:     true,
		SchemaBlindHash:        true,
	}
	b, _ := json.Marshal(report)
	t.Logf("P0_BASELINE_REPORT=%s", string(b))
}

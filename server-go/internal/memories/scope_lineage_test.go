package memories

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/routetest"
)

func TestSearchBeyondRestrictedPrefix(t *testing.T) {
	e := ssetup(t)
	for range 30 {
		e.add(t, `{"content":"aaaa","metadata":{"scope":"project","projectId":"other"}}`)
	}
	want := e.add(t, `{"content":"aaaaa"}`)
	got := resultIDs(e.search(t, `{"query":"aaaa","rewriteQuery":false,"limit":1}`))
	if !slices.Equal(got, []string{want}) {
		t.Fatalf("got %v, want %s", got, want)
	}
}

func TestSleepSynthesisIsolation(t *testing.T) {
	v, err := jsonx.Parse([]byte(`{"scope":"project","projectId":"x","visibility":"private","agentId":"a","lineageStatus":"invalidated"}`))
	if err != nil {
		t.Fatal(err)
	}
	m := &sleepMemory{metadata: v}
	meta, _, err := buildSynthesisMetadata([]*sleepMemory{m}, m, "permanent")
	orig := v.(*jsonx.Object)
	if err != nil || sleepPartitionKey(orig, "") != sleepPartitionKey(meta, "") {
		t.Fatalf("synthesis changed isolation: %v %v", meta, err)
	}
	meta.Set("visibility", "shared")
	if sleepPartitionKey(orig, "") == sleepPartitionKey(meta, "") {
		t.Fatal("shared and private memories would merge")
	}
}

func TestMemoryScopeSharedVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "shared", "lib", "testdata", "memory_scope_vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vec struct {
		AllowCases []struct {
			Name string `json:"name"`
			Mem  struct {
				Scope            string `json:"scope"`
				ProjectID        string `json:"projectId"`
				AgentID          string `json:"agentId"`
				Visibility       string `json:"visibility"`
				LineageStatus    string `json:"lineageStatus"`
				HasExplicitScope bool   `json:"hasExplicitScope"`
			} `json:"mem"`
			Ctx struct {
				CurrentProjectID   string `json:"currentProjectId"`
				OnlyProject        string `json:"onlyProject"`
				MemProjectName     string `json:"memProjectName"`
				AgentID            string `json:"agentId"`
				BotScoped          bool   `json:"botScoped"`
				ScopeFilter        string `json:"scopeFilter"`
				IsolationMode      string `json:"isolationMode"`
				IncludeCandidates  bool   `json:"includeCandidates"`
				IncludeInvalidated bool   `json:"includeInvalidated"`
			} `json:"ctx"`
			Want bool `json:"want"`
		} `json:"allowCases"`
		SleepKeyCases []struct {
			Name              string         `json:"name"`
			Meta              map[string]any `json:"meta"`
			ResolvedProjectID string         `json:"resolvedProjectId"`
			Want              string         `json:"want"`
		} `json:"sleepKeyCases"`
	}
	if err := json.Unmarshal(raw, &vec); err != nil {
		t.Fatal(err)
	}
	for _, tc := range vec.AllowCases {
		t.Run("allow/"+tc.Name, func(t *testing.T) {
			got := memoryAllowedInContext(
				resolvedScope{
					scope:            tc.Mem.Scope,
					projectID:        tc.Mem.ProjectID,
					agentID:          tc.Mem.AgentID,
					visibility:       tc.Mem.Visibility,
					lineageStatus:    tc.Mem.LineageStatus,
					hasExplicitScope: tc.Mem.HasExplicitScope,
				},
				scopeQueryCtx{
					currentProjectID:   tc.Ctx.CurrentProjectID,
					onlyProject:        tc.Ctx.OnlyProject,
					memProjectName:     tc.Ctx.MemProjectName,
					agentID:            tc.Ctx.AgentID,
					botScoped:          tc.Ctx.BotScoped,
					scopeFilter:        tc.Ctx.ScopeFilter,
					isolationMode:      tc.Ctx.IsolationMode,
					includeCandidates:  tc.Ctx.IncludeCandidates,
					includeInvalidated: tc.Ctx.IncludeInvalidated,
				},
			)
			if got != tc.Want {
				t.Fatalf("got %v, want %v", got, tc.Want)
			}
		})
	}
	for _, tc := range vec.SleepKeyCases {
		t.Run("sleepKey/"+tc.Name, func(t *testing.T) {
			b, _ := json.Marshal(tc.Meta)
			parsed, _ := jsonx.Parse(b)
			mo, _ := jsonx.AsObject(parsed)
			got := sleepPartitionKey(mo, tc.ResolvedProjectID)
			if got != tc.Want {
				t.Fatalf("got %q, want %q", got, tc.Want)
			}
		})
	}
}

func TestHardIsolationAndLineageInvalidation(t *testing.T) {
	e := rsetup(t)
	for _, q := range []string{
		`ALTER TABLE chat_threads ADD COLUMN workspace_id TEXT`,
		`CREATE TABLE workspaces (id TEXT PRIMARY KEY, path TEXT NOT NULL DEFAULT '', name TEXT NOT NULL, is_temporary INTEGER NOT NULL DEFAULT 0, is_session INTEGER NOT NULL DEFAULT 0, is_worktree INTEGER NOT NULL DEFAULT 0, parent_workspace_id TEXT, project_config TEXT)`,
		`INSERT INTO workspaces (id, name, project_config) VALUES ('wa', 'alpha', NULL), ('wb', 'beta', '{"memoryIsolation":"project_only"}')`,
		`INSERT INTO chat_threads (id, workspace_id) VALUES ('ta', 'wa'), ('tb', 'wb')`,
	} {
		if _, err := e.db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	e.settings(t, `{"memory":{"maxRetrievedMemories":10,"similarityThreshold":0,"queryRewriting":false}}`)
	add := func(body string) string {
		return routetest.Obj(t, e.reg, "POST", "/api/memories", body, 201).Val("id").(string)
	}
	pA := add(`{"content":"aaaa","threadId":"ta","metadata":{"scope":"project","visibility":"project"}}`)
	pB := add(`{"content":"aaab","threadId":"tb","metadata":{"scope":"project","visibility":"project"}}`)
	pers := add(`{"content":"aaac","metadata":{"scope":"personal"}}`)
	cand := add(`{"content":"aaad","threadId":"ta","metadata":{"scope":"candidate"}}`)

	// Soft mode still hard-blocks explicit scope=project from other projects and scope=candidate
	resA := routetest.Obj(t, e.reg, "POST", "/api/memories/search", `{"query":"aaaa","rewriteQuery":false,"contextThreadId":"ta"}`, 200).Val("results").([]any)
	idsA := []string{}
	for _, r := range resA {
		idsA = append(idsA, r.(*jsonx.Object).Val("id").(string))
	}
	slices.Sort(idsA)
	wantA := []string{pA, pers}
	slices.Sort(wantA)
	if !reflect.DeepEqual(idsA, wantA) {
		t.Fatalf("alpha search got %v, want %v (cand=%s, pB=%s)", idsA, wantA, cand, pB)
	}

	// project_only workspace blocks even personal memories
	resB := routetest.Obj(t, e.reg, "POST", "/api/memories/search", `{"query":"aaaa","rewriteQuery":false,"contextThreadId":"tb"}`, 200).Val("results").([]any)
	if len(resB) != 1 || resB[0].(*jsonx.Object).Val("id") != pB {
		t.Fatalf("beta project_only got %v, want only %s", resB, pB)
	}

	// Lineage invalidation propagates transitively and hides memory from default search
	routetest.Obj(t, e.reg, "POST", "/api/memories/lineage", `{"memoryId":"`+pA+`","sourceKind":"task_node","sourceId":"sw_1:N03","relation":"derived_from"}`, 201)
	inv, err := PropagateSourceInvalidation(context.Background(), e.db, "task_node", "sw_1:N03", "rejected", "invalidated")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(inv, []string{pA}) {
		t.Fatalf("invalidated = %v, want [%s]", inv, pA)
	}
	resAfter := routetest.Obj(t, e.reg, "POST", "/api/memories/search", `{"query":"aaaa","rewriteQuery":false,"contextThreadId":"ta"}`, 200).Val("results").([]any)
	for _, r := range resAfter {
		if r.(*jsonx.Object).Val("id") == pA {
			t.Fatalf("invalidated memory %s leaked into search", pA)
		}
	}
	lin := routetest.Obj(t, e.reg, "GET", "/api/memories/"+pA+"/lineage", "", 200)
	if lin.Val("status") != "invalidated" {
		t.Fatalf("lineage status = %v", lin.Val("status"))
	}

	// Sleep partition wall keeps identical content in separate scopes untouched
	pA2 := add(`{"content":"shared fact","threadId":"ta","metadata":{"scope":"project","projectId":"wa"}}`)
	pB2 := add(`{"content":"shared fact","threadId":"tb","metadata":{"scope":"project","projectId":"wb"}}`)
	if pA2 == pB2 {
		t.Fatal("expected distinct ids")
	}
	sleep := &Sleep{svc: e.svc}
	archived, err := sleep.layer1Exact(context.Background(), "run1", true)
	if err != nil {
		t.Fatal(err)
	}
	if archived != 0 {
		t.Fatalf("layer1Exact archived %v across project scopes, want 0", archived)
	}
	var cnt int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM memories WHERE id IN (?, ?)`, pA2, pB2).Scan(&cnt)
	if cnt != 2 || strings.Contains("", "unused") {
		t.Fatalf("expected both scoped memories kept, got %d", cnt)
	}
}

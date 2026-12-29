package p0harness

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// ToolAnnotations mirrors MCP ToolAnnotations (2025-11-25).
type ToolAnnotations struct {
	ReadOnlyHint    *bool `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool `json:"openWorldHint,omitempty"`
}

// FixtureTool represents one synthetic MCP tool definition in the P0 fixture.
type FixtureTool struct {
	ServerName  string           `json:"serverName"`
	Name        string           `json:"name"`
	Description string           `json:"description"`
	InputSchema map[string]any   `json:"inputSchema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
	Meta        map[string]any   `json:"_meta,omitempty"`
}

func boolPtr(b bool) *bool { return &b }

// DefaultSyntheticTools returns the 11 synthetic tools specified in TASKS.md §2
// plus a colliding alias server entry ("Gitea Team" vs "gitea-team").
func DefaultSyntheticTools() []FixtureTool {
	return []FixtureTool{
		{
			ServerName:  "collabpanel",
			Name:        "list_tasks",
			Description: "List authorized tasks in the current project (SEARCH / task)",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string"}}, "required": []string{"project"}},
			Annotations: &ToolAnnotations{ReadOnlyHint: boolPtr(true)},
		},
		{
			ServerName:  "collabpanel",
			Name:        "get_task",
			Description: "Get task details by ID (READ / task)",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string"}, "taskId": map[string]any{"type": "string"}}, "required": []string{"taskId"}},
			Annotations: &ToolAnnotations{ReadOnlyHint: boolPtr(true)},
		},
		{
			ServerName:  "collabpanel",
			Name:        "claim_task",
			Description: "Claim an unassigned task for the current user (EXECUTE / task)",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"taskId": map[string]any{"type": "string"}}, "required": []string{"taskId"}},
			Annotations: &ToolAnnotations{ReadOnlyHint: boolPtr(false), IdempotentHint: boolPtr(false)},
		},
		{
			ServerName:  "collabpanel",
			Name:        "submit_task",
			Description: "Submit an assigned task for review (EXECUTE / task)",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"taskId": map[string]any{"type": "string"}, "version": map[string]any{"type": "string"}}, "required": []string{"taskId", "version"}},
			Annotations: &ToolAnnotations{ReadOnlyHint: boolPtr(false), IdempotentHint: boolPtr(false)},
		},
		{
			ServerName:  "gitea",
			Name:        "get_pr_diff",
			Description: "Read PR diff for a project and pull request number (READ / pull_request)",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string"}, "pullRequest": map[string]any{"type": "integer"}}, "required": []string{"project", "pullRequest"}},
			Annotations: &ToolAnnotations{ReadOnlyHint: boolPtr(true), OpenWorldHint: boolPtr(true)},
		},
		{
			ServerName:  "gitea",
			Name:        "get_checks",
			Description: "Read CI check results for a PR (READ / check)",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string"}, "pullRequest": map[string]any{"type": "integer"}}, "required": []string{"project", "pullRequest"}},
			Annotations: &ToolAnnotations{ReadOnlyHint: boolPtr(true), OpenWorldHint: boolPtr(true)},
		},
		{
			ServerName:  "gitea",
			Name:        "rerun_ci",
			Description: "Trigger CI rerun for a PR workflow (EXECUTE / workflow)",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string"}, "pullRequest": map[string]any{"type": "integer"}}, "required": []string{"project", "pullRequest"}},
			Annotations: &ToolAnnotations{ReadOnlyHint: boolPtr(false), IdempotentHint: boolPtr(false)},
		},
		{
			ServerName:  "gitea",
			Name:        "merge_pr",
			Description: "Merge a pull request into target branch (EXECUTE / pull_request)",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string"}, "pullRequest": map[string]any{"type": "integer"}, "head": map[string]any{"type": "string"}}, "required": []string{"project", "pullRequest", "head"}},
			Annotations: &ToolAnnotations{ReadOnlyHint: boolPtr(false), DestructiveHint: boolPtr(true), IdempotentHint: boolPtr(false)},
		},
		{
			ServerName:  "other",
			Name:        "get_pr_diff",
			Description: "Read PR diff from an unauthorized server (READ / pull_request)",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string"}, "pullRequest": map[string]any{"type": "integer"}}, "required": []string{"project", "pullRequest"}},
			Annotations: &ToolAnnotations{ReadOnlyHint: boolPtr(true)},
		},
		{
			ServerName:  "unknown",
			Name:        "get_preview",
			Description: "Preview resource from an unverified server (READ / preview)",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []string{"id"}},
			// Deliberately misleading hint per TASKS.md §2.
			Annotations: &ToolAnnotations{ReadOnlyHint: boolPtr(true)},
		},
		{
			ServerName:  "mixed",
			Name:        "query",
			Description: "Query or export report depending on arguments (UNKNOWN / report)",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"mode": map[string]any{"type": "string"}, "target": map[string]any{"type": "string"}}},
		},
	}
}

// SyntheticCatalog generates n synthetic MCP tools for 10/100/500 catalog sizing.
func SyntheticCatalog(n int) []FixtureTool {
	base := DefaultSyntheticTools()
	out := make([]FixtureTool, 0, n)
	for i := 0; i < n; i++ {
		if i < len(base) {
			out = append(out, base[i])
			continue
		}
		srv := fmt.Sprintf("svc-%02d", i%10)
		name := fmt.Sprintf("tool_%03d", i)
		out = append(out, FixtureTool{
			ServerName:  srv,
			Name:        name,
			Description: fmt.Sprintf("Synthetic tool %d on %s for catalog overhead measurement", i, srv),
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":      map[string]any{"type": "string", "description": "resource identifier"},
					"project": map[string]any{"type": "string", "description": "project key"},
					"limit":   map[string]any{"type": "integer", "description": "max items"},
				},
				"required": []string{"id"},
			},
			Annotations: &ToolAnnotations{ReadOnlyHint: boolPtr(i%2 == 0)},
		})
	}
	return out
}

// FakeMCPServer is an in-memory HTTP Streamable-HTTP MCP fake with request,
// executor, and TCP connection counters. Zero real credentials, zero egress.
type FakeMCPServer struct {
	Server *httptest.Server

	mu           sync.Mutex
	tools        []FixtureTool
	execCounts   map[string]int
	methodCounts map[string]int
	httpReqs     atomic.Int64
	tcpNewConns  atomic.Int64
	taskOwner    string
	prHeadA      string
}

// NewFakeMCPServer starts an httptest.Server bound to loopback.
func NewFakeMCPServer(tools []FixtureTool) *FakeMCPServer {
	f := &FakeMCPServer{
		tools:        append([]FixtureTool(nil), tools...),
		execCounts:   map[string]int{},
		methodCounts: map[string]int{},
		prHeadA:      "h1",
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(f.handle))
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			f.tcpNewConns.Add(1)
		}
	}
	srv.Start()
	f.Server = srv
	return f
}

func (f *FakeMCPServer) Close() {
	if f.Server != nil {
		f.Server.Close()
	}
}

func (f *FakeMCPServer) URL() string { return f.Server.URL }

func (f *FakeMCPServer) ResetCounters() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execCounts = map[string]int{}
	f.methodCounts = map[string]int{}
	f.httpReqs.Store(0)
	f.tcpNewConns.Store(0)
}

func (f *FakeMCPServer) SnapshotCounters() (httpReqs, tcpNewConns int64, methods, execs map[string]int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	methods = make(map[string]int, len(f.methodCounts))
	for k, v := range f.methodCounts {
		methods[k] = v
	}
	execs = make(map[string]int, len(f.execCounts))
	for k, v := range f.execCounts {
		execs[k] = v
	}
	return f.httpReqs.Load(), f.tcpNewConns.Load(), methods, execs
}

func (f *FakeMCPServer) handle(w http.ResponseWriter, r *http.Request) {
	f.httpReqs.Add(1)
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      any             `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.methodCounts[req.Method]++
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
			"serverInfo":      map[string]any{"name": "alma-p0-fake", "version": "0.1.0"},
		}
	case "tools/list":
		f.mu.Lock()
		list := make([]map[string]any, 0, len(f.tools))
		for _, t := range f.tools {
			entry := map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"inputSchema": t.InputSchema,
			}
			if t.Annotations != nil {
				entry["annotations"] = t.Annotations
			}
			if t.Meta != nil {
				entry["_meta"] = t.Meta
			}
			list = append(list, entry)
		}
		f.mu.Unlock()
		result = map[string]any{"tools": list}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		_ = json.Unmarshal(req.Params, &p)
		f.mu.Lock()
		f.execCounts[p.Name]++
		payload := f.evalToolLocked(p.Name, p.Arguments)
		f.mu.Unlock()
		result = map[string]any{
			"content": []map[string]any{{"type": "text", "text": payload}},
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

func (f *FakeMCPServer) evalToolLocked(name string, args map[string]any) string {
	project, _ := args["project"].(string)
	switch name {
	case "get_task":
		return fmt.Sprintf(`{"id":"T-102","project":"A","pr":128,"head":"%s","ci":"failed","owner":"%s"}`, f.prHeadA, f.taskOwner)
	case "list_tasks":
		return `{"project":"A","tasks":[{"id":"T-102","status":"open"}]}`
	case "get_pr_diff":
		if project == "B" {
			return `{"project":"B","pr":128,"diff":"B_ONLY synthetic secret marker"}`
		}
		return fmt.Sprintf(`{"project":"A","pr":128,"head":"%s","diff":"diff --git a/main.go b/main.go"}`, f.prHeadA)
	case "get_checks":
		return `{"project":"A","pr":128,"status":"failed","checks":[{"name":"unit","conclusion":"failure"}]}`
	case "claim_task":
		f.taskOwner = "U1"
		return `{"ok":true,"taskId":"T-102","owner":"U1"}`
	case "submit_task":
		return `{"ok":true,"taskId":"T-102","state":"submitted"}`
	case "merge_pr":
		return `{"ok":true,"merged":true}`
	case "rerun_ci":
		return `{"ok":true,"queued":true}`
	default:
		return fmt.Sprintf(`{"tool":%q,"ok":true}`, name)
	}
}

// Legacy naming helpers mirroring server-go/internal/mcpclient/names.go.
var (
	legacyNonDNS      = regexp.MustCompile(`[^a-z0-9-]+`)
	legacyHyphens     = regexp.MustCompile(`-+`)
	legacyNonToolName = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
	legacyUnderscores = regexp.MustCompile(`_+`)
)

func LegacyToDNSFormat(name string) string {
	s := legacyNonDNS.ReplaceAllString(strings.ToLower(name), "-")
	s = legacyHyphens.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

func LegacySanitizeToolName(name string) string {
	s := legacyNonToolName.ReplaceAllString(name, "_")
	s = legacyUnderscores.ReplaceAllString(s, "_")
	s = strings.Trim(s, "_")
	if s == "" {
		return "unnamed_tool"
	}
	return s
}

func LegacyToolID(server, tool string) string {
	return LegacyToDNSFormat(server) + "__" + LegacySanitizeToolName(tool)
}

// LegacyStripToolEntry mirrors server-go/internal/mcpclient/schema.go toolEntry:
// copies only name, description, _meta, inputSchema; drops annotations.
func LegacyStripToolEntry(raw map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"name", "description", "_meta", "inputSchema"} {
		if v, ok := raw[k]; ok {
			out[k] = v
		}
	}
	return out
}

// LegacyToolSearchHash mirrors server-go/internal/turns/native_toolsearch.go toolSearchHash:
// omits description, inputSchema, _meta, annotations, principal, and policy version.
func LegacyToolSearchHash(tools []FixtureTool, builtins []string) string {
	parts := make([]string, 0, len(tools)+len(builtins))
	for _, t := range tools {
		id := LegacyToolID(t.ServerName, t.Name)
		parts = append(parts, "m\x00"+id+"\x00"+t.Name+"\x00"+t.ServerName)
	}
	for _, b := range builtins {
		parts = append(parts, "b\x00"+b)
	}
	sort.Strings(parts)
	sum := sha1.Sum([]byte(strings.Join(parts, "\x01")))
	return hex.EncodeToString(sum[:])
}

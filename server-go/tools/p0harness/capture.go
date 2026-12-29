package p0harness

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CapturedProviderRequest records the outbound tool surface sent to a model provider.
type CapturedProviderRequest struct {
	Step              int       `json:"step"`
	Timestamp         time.Time `json:"timestamp"`
	Principal         string    `json:"principal"`
	ActiveTools       []string  `json:"activeTools"`
	ToolDefCount      int       `json:"toolDefCount"`
	ToolDefBytes      int       `json:"toolDefBytes"`
	SystemPromptBytes int       `json:"systemPromptBytes"`
	IsToolModelCall   bool      `json:"isToolModelCall"`
}

// ProviderCapture collects outbound provider requests in memory.
type ProviderCapture struct {
	mu   sync.Mutex
	reqs []CapturedProviderRequest
}

func (c *ProviderCapture) Record(step int, principal, systemPrompt string, activeTools []string, defs any, isToolModel bool) CapturedProviderRequest {
	b, _ := json.Marshal(defs)
	rec := CapturedProviderRequest{
		Step:              step,
		Timestamp:         time.Now().UTC(),
		Principal:         principal,
		ActiveTools:       append([]string(nil), activeTools...),
		ToolDefBytes:      len(b),
		SystemPromptBytes: len(systemPrompt),
		IsToolModelCall:   isToolModel,
	}
	if list, ok := defs.([]FixtureTool); ok {
		rec.ToolDefCount = len(list)
	}
	c.mu.Lock()
	c.reqs = append(c.reqs, rec)
	c.mu.Unlock()
	return rec
}

func (c *ProviderCapture) All() []CapturedProviderRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]CapturedProviderRequest, len(c.reqs))
	copy(out, c.reqs)
	return out
}

func (c *ProviderCapture) ToolModelCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, r := range c.reqs {
		if r.IsToolModelCall {
			n++
		}
	}
	return n
}

// LegacyToolSearchResult mirrors native_toolsearch.go output shape (no candidates,
// no catalogRevision, inline inputSchema).
type LegacyToolSearchResult struct {
	Query     string         `json:"query"`
	Found     int            `json:"found"`
	Tools     []map[string]any `json:"tools"`
	Error     string         `json:"error,omitempty"`
	CacheHit  bool           `json:"-"`
	LatencyNs int64          `json:"-"`
}

// LegacyToolSearchReplay models the current server-go/internal/turns/native_toolsearch.go
// cache key (no principal/policy partition) and tool-model dependency.
type LegacyToolSearchReplay struct {
	mu    sync.Mutex
	cache map[string]LegacyToolSearchResult
	// ToolModel responds with matching tool IDs; nil simulates "No tool model configured".
	ToolModel func(query string, catalog []FixtureTool) []string
	ModelReqs int
}

func NewLegacyToolSearchReplay(model func(query string, catalog []FixtureTool) []string) *LegacyToolSearchReplay {
	return &LegacyToolSearchReplay{
		cache:     map[string]LegacyToolSearchResult{},
		ToolModel: model,
	}
}

func (r *LegacyToolSearchReplay) Search(searchType string, limit int, query string, catalog []FixtureTool, builtins []string) LegacyToolSearchResult {
	start := time.Now()
	hash := LegacyToolSearchHash(catalog, builtins)
	key := searchType + "|" + strconv.Itoa(limit) + "|" + strings.TrimSpace(query) + "|" + hash

	r.mu.Lock()
	if cached, ok := r.cache[key]; ok {
		r.mu.Unlock()
		cached.CacheHit = true
		cached.LatencyNs = time.Since(start).Nanoseconds()
		return cached
	}
	r.mu.Unlock()

	if r.ToolModel == nil {
		res := LegacyToolSearchResult{
			Query:     query,
			Found:     0,
			Tools:     []map[string]any{},
			Error:     "No tool model configured",
			LatencyNs: time.Since(start).Nanoseconds(),
		}
		return res
	}

	r.mu.Lock()
	r.ModelReqs++
	r.mu.Unlock()

	ids := r.ToolModel(query, catalog)
	byID := make(map[string]FixtureTool, len(catalog))
	for _, t := range catalog {
		byID[LegacyToolID(t.ServerName, t.Name)] = t
	}
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		if len(out) >= limit && limit > 0 {
			break
		}
		if t, ok := byID[id]; ok && (searchType == "mcp" || searchType == "all") {
			out = append(out, map[string]any{
				"id":          id,
				"name":        t.Name,
				"type":        "mcp",
				"description": t.Description,
				"serverName":  t.ServerName,
				"inputSchema": t.InputSchema,
			})
		}
	}
	res := LegacyToolSearchResult{
		Query:     query,
		Found:     len(out),
		Tools:     out,
		LatencyNs: time.Since(start).Nanoseconds(),
	}
	r.mu.Lock()
	r.cache[key] = res
	r.mu.Unlock()
	return res
}

// BaselineReport summarizes the offline P0 metrics for a replay run.
type BaselineReport struct {
	FixtureToolCount       int            `json:"fixtureToolCount"`
	CatalogBytes10         int            `json:"catalogBytes10"`
	CatalogBytes100        int            `json:"catalogBytes100"`
	CatalogBytes500        int            `json:"catalogBytes500"`
	HTTPRequests           int64          `json:"httpRequests"`
	TCPNewConns            int64          `json:"tcpNewConns"`
	ToolModelRequests      int            `json:"toolModelRequests"`
	ExecutorCounts         map[string]int `json:"executorCounts"`
	CLIProcs               int            `json:"cliProcs"`
	LoopbackCollabRequests int            `json:"loopbackCollabRequests"`
	LegacyIDCollisions     int            `json:"legacyIDCollisions"`
	AnnotationsDropped     bool           `json:"annotationsDropped"`
	SchemaBlindHash        bool           `json:"schemaBlindHash"`
}

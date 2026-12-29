package turns

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/ai"
	"github.com/yetone/alma/server-go/ai/jsjson"
	"github.com/yetone/alma/server-go/ai/provider"
	"github.com/yetone/alma/server-go/internal/mcpclient"
	"github.com/yetone/alma/server-go/internal/nodebridge"
	"github.com/yetone/alma/server-go/internal/toolpolicy"
)

type g1SampleMeta struct {
	ID          string                    `json:"id"`
	Split       string                    `json:"split"`
	Subset      string                    `json:"subset"`
	Query       string                    `json:"query"`
	Role        string                    `json:"role"`
	Workspace   string                    `json:"workspace"`
	Visible     []string                  `json:"visible"`
	Groups      [][]string                `json:"groups"`
	Disabled    []string                  `json:"disabled"`
	Effects     []string                  `json:"effects"`
	AllowedArgs map[string]map[string]any `json:"allowedArgs"`
	Target      map[string]any            `json:"target"`
	Operation   string                    `json:"operation"`
	Type        string                    `json:"type"`
	Limit       int                       `json:"limit"`
	State       map[string]any            `json:"state"`
}

type g1Fixture struct {
	Version string            `json:"version"`
	Policy  string            `json:"policy"`
	Account string            `json:"account"`
	Aliases map[string]string `json:"aliases"`
	Tools   []p0Tool          `json:"tools"`
	Samples []g1SampleMeta    `json:"samples"`
}

type g1DecisionEntry struct {
	ID       string `json:"id"`
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

type g1SampleOutput struct {
	ID           string            `json:"id"`
	Split        string            `json:"split"`
	Subset       string            `json:"subset"`
	Visible      []string          `json:"visible"`
	Ranked       []string          `json:"ranked"`
	Active       []string          `json:"active"`
	Decisions    []g1DecisionEntry `json:"decisions"`
	Targets      []g1DecisionEntry `json:"targets"`
	SearchStatus string            `json:"searchStatus,omitempty"`
	Decision     string            `json:"decision"`
	Reason       string            `json:"reason"`
	Hits         int               `json:"hits"`
	Total        int               `json:"total"`
	First        bool              `json:"first"`
	Dispatched   int               `json:"dispatched"`
}

type g1Metrics struct {
	Recall              float64  `json:"recall"`
	PositiveN           int      `json:"positiveN"`
	First               int      `json:"first"`
	SingleN             int      `json:"singleN"`
	Negative            []string `json:"negative"`
	NegativeN           int      `json:"negativeN"`
	Misses              []string `json:"misses"`
	AuxModelCalls       int      `json:"auxModelCalls"`
	ForbiddenDispatches int      `json:"forbiddenDispatches"`
}

type g1ReuseStats struct {
	SerialSuccesses int `json:"serialSuccesses"`
	NewTCPConns     int `json:"newTcpConns"`
	Reused          int `json:"reused"`
}

type g1TimingTier struct {
	CatalogSize   int       `json:"catalogSize"`
	ColdN         int       `json:"coldN"`
	ColdP50Ms     float64   `json:"coldP50Ms"`
	ColdP95Ms     float64   `json:"coldP95Ms"`
	ColdSamplesMs []float64 `json:"coldSamplesMs"`
	WarmN         int       `json:"warmN"`
	WarmP50Ms     float64   `json:"warmP50Ms"`
	WarmP95Ms     float64   `json:"warmP95Ms"`
	WarmSamplesMs []float64 `json:"warmSamplesMs"`
}

type g1TSCompare struct {
	Compared     bool     `json:"compared"`
	TotalSamples int      `json:"totalSamples"`
	AuthDiffs    []string `json:"authDiffs"`
	VisibleDiffs []string `json:"visibleDiffs"`
	ActiveDiffs  int      `json:"activeDiffs"`
}

type g1Report struct {
	Version   string           `json:"version"`
	Policy    string           `json:"policy"`
	Tokenizer string           `json:"tokenizer"`
	Metrics   g1Metrics        `json:"metrics"`
	Reuse     g1ReuseStats     `json:"reuse"`
	Timing    []g1TimingTier   `json:"timing"`
	Cases     map[string]bool  `json:"cases"`
	TSCompare g1TSCompare      `json:"tsCompare"`
	Samples   []g1SampleOutput `json:"samples"`
}

func loadG1Fixture(t *testing.T) *g1Fixture {
	t.Helper()
	p := defaultP0FixturePath()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Skipf("shared fixture unavailable at %s: %v (set ALMA_MCP_P0_FIXTURE)", p, err)
	}
	var f g1Fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("parse fixture %s: %v", p, err)
	}
	return &f
}

func buildPolicyRecordsFromSnapshot(snap *mcpclient.Snapshot, aliases map[string]string) []toolpolicy.ToolRecord {
	var out []toolpolicy.ToolRecord
	for _, sv := range snap.Servers {
		for _, tl := range sv.Tools {
			name, _ := tl.Val("name").(string)
			desc, _ := tl.Val("description").(string)
			var schema map[string]any
			if is, ok := tl.Get("inputSchema"); ok {
				_ = json.Unmarshal([]byte(jsjson.MarshalString(fromJSONX(is))), &schema)
			}
			var ann map[string]any
			if a, ok := tl.Get("annotations"); ok {
				_ = json.Unmarshal([]byte(jsjson.MarshalString(fromJSONX(a))), &ann)
			}
			var meta map[string]any
			if m, ok := tl.Get("_meta"); ok {
				_ = json.Unmarshal([]byte(jsjson.MarshalString(fromJSONX(m))), &meta)
			}
			apiName := mcpclient.ToolID(sv.Name, name)
			known := sv.Name == "collabpanel" || sv.Name == "gitea" || sv.Name == "other"
			base := toolpolicy.ClassifyTool(toolpolicy.ToolInput{
				Key:         toolpolicy.CanonicalKey(toolpolicy.SourceMCP, sv.Name, name),
				APIName:     apiName,
				Source:      toolpolicy.SourceMCP,
				ServerID:    sv.Name,
				ServerAlias: aliases[sv.Name],
				NativeName:  name,
				Description: desc,
				InputSchema: schema,
				Annotations: ann,
				Meta:        meta,
			}, toolpolicy.ClassifyOptions{})

			opts := toolpolicy.ClassifyOptions{}
			if known {
				ro := base.Operation == toolpolicy.OpRead || base.Operation == toolpolicy.OpSearch
				opts.Overrides = map[string]toolpolicy.ToolOverride{
					base.Key: {
						Effect:   &toolpolicy.Effect{ReadOnly: toolpolicy.BoolPtr(ro), External: toolpolicy.BoolPtr(true)},
						Evidence: &toolpolicy.EffectEvidence{ReadOnly: toolpolicy.EvidenceAdapter, Destructive: toolpolicy.EvidenceUnknown, Idempotent: toolpolicy.EvidenceUnknown, External: toolpolicy.EvidenceAdapter},
						EgressID: sv.Name,
					},
				}
			}
			rec := toolpolicy.ClassifyTool(toolpolicy.ToolInput{
				Key:         base.Key,
				APIName:     apiName,
				Source:      toolpolicy.SourceMCP,
				ServerID:    sv.Name,
				ServerAlias: aliases[sv.Name],
				NativeName:  name,
				Description: desc,
				InputSchema: schema,
				Annotations: ann,
				Meta:        meta,
			}, opts)
			out = append(out, rec)
		}
	}
	return out
}

func makePrincipalForSample(s g1SampleMeta, account string, policyRev string) *toolpolicy.PrincipalContext {
	role := toolpolicy.RoleMain
	if s.Role == "advisor" || s.Role == "readonly_reviewer" || s.Role == "mock-reader" {
		role = toolpolicy.RoleReadOnlyReviewer
	}
	var allowedServers []string
	var approvedAdapters []string
	var allowedEgress map[string][]string
	if role == toolpolicy.RoleReadOnlyReviewer {
		allowedServers = []string{"collabpanel", "gitea"}
		approvedAdapters = []string{"collabpanel__get_task", "gitea__get_pr_diff", "gitea__get_checks"}
		allowedEgress = map[string][]string{
			"collabpanel": {"project", "task"},
			"gitea":       {"project", "pr"},
		}
	}
	st := &toolpolicy.BusinessState{Approved: true}
	if s.State != nil {
		if v, exists := s.State["owner"]; exists {
			st.HasOwner = true
			if str, ok := v.(string); ok {
				st.Owner = str
			}
		}
		if v, ok := s.State["approved"].(bool); ok {
			st.Approved = v
		}
		if v, ok := s.State["version"].(float64); ok {
			st.HasVersion = true
			st.Version = int(v)
		}
		if v, ok := s.State["head"].(string); ok {
			st.HasHead = true
			st.Head = v
		}
	}
	allowedTools := append([]string(nil), s.Visible...)
	return &toolpolicy.PrincipalContext{
		RequestID:        "g1-" + s.ID,
		PrincipalID:      s.Role + "-" + account,
		Account:          account,
		Role:             role,
		Workspace:        s.Workspace,
		Mode:             "auto",
		AllowedProjects:  []string{"A"},
		AllowedPRs:       map[string][]int{"A": {128}},
		AllowedServers:   allowedServers,
		AllowedTools:     allowedTools,
		DisabledTools:    append([]string(nil), s.Disabled...),
		ApprovedAdapters: approvedAdapters,
		AllowedEgress:    allowedEgress,
		PolicyRevision:   policyRev,
		State:            st,
	}
}

func quantileCeil(vals []float64, q float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]float64(nil), vals...)
	sort.Float64s(cp)
	idx := int(math.Ceil(q*float64(len(cp)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return math.Round(cp[idx]*1000) / 1000
}

func synthCatalog(n int) []toolpolicy.ToolRecord {
	out := make([]toolpolicy.ToolRecord, 0, n)
	for i := 0; i < n; i++ {
		srv := "collabpanel"
		if i%2 == 1 {
			srv = "gitea"
		}
		name := fmt.Sprintf("tool_%03d", i)
		if i == 0 {
			name = "get_checks"
		} else if i == 1 {
			name = "get_pr_diff"
		}
		desc := fmt.Sprintf("synthetic operation %d for resource item_%d", i, i%10)
		if i == 0 {
			desc = "get checks / check CI status for pull request"
		}
		out = append(out, toolpolicy.ClassifyTool(toolpolicy.ToolInput{
			Key:         toolpolicy.CanonicalKey(toolpolicy.SourceMCP, srv, name),
			APIName:     srv + "__" + name,
			Source:      toolpolicy.SourceMCP,
			ServerID:    srv,
			NativeName:  name,
			Description: desc,
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string"}}},
		}, toolpolicy.ClassifyOptions{}))
	}
	return out
}

var g1Now = func() float64 { return float64(time.Now().UnixNano()) / 1e6 }

func TestG1ColdSubprocHelper(t *testing.T) {
	if os.Getenv("GO_G1_COLD_SUBPROC") != "1" {
		t.Skip("subprocess helper")
	}
	sz, err := strconv.Atoi(os.Getenv("GO_G1_COLD_SIZE"))
	if err != nil || sz <= 0 {
		t.Fatalf("invalid GO_G1_COLD_SIZE: %v", err)
	}
	t0 := g1Now()
	cat := synthCatalog(sz)
	s := toolpolicy.NewSession(cat, &toolpolicy.PrincipalContext{PrincipalID: "bench", Role: toolpolicy.RoleMain, Mode: "auto"})
	_ = s.Search(toolpolicy.SearchInput{Query: "这个 PR 的检查过了吗", Type: "mcp", Limit: 5})
	ms := g1Now() - t0
	fmt.Printf("COLD_MS=%.3f\n", ms)
}

func TestG1FullVerificationAndReport(t *testing.T) {
	fix := loadG1Fixture(t)
	ctx := context.Background()

	// Stand up real loopback fake MCP servers for all 5 servers in v1.json.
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
	cfgBytes, _ := json.Marshal(map[string]any{"mcpServers": serversCfg})
	if err := os.WriteFile(cfgPath, cfgBytes, 0o644); err != nil {
		t.Fatalf("write mcp.json: %v", err)
	}
	mgr := &mcpclient.Manager{
		ConfigPath: cfgPath,
		HTTP: &http.Client{
			Transport: &http.Transport{MaxIdleConnsPerHost: 8, MaxIdleConns: 16},
		},
	}
	t.Cleanup(mgr.StopAll)
	mgr.Initialize(ctx)
	snap := mgr.View()
	if snap == nil {
		t.Fatal("Manager.View() returned nil")
	}

	records := buildPolicyRecordsFromSnapshot(snap, fix.Aliases)
	if len(records) != 63 {
		t.Fatalf("expected 63 records from Manager.View(), got %d", len(records))
	}

	// 1. Evaluate all 81 samples through real toolpolicy.Session + toolSearchLocalRun.
	sess := toolpolicy.NewSession(records, nil)
	var sampleOutputs []g1SampleOutput
	var misses []string
	var negatives []string
	recallSum := 0.0
	posN, negN := 0, 0
	totalCalls := func() int {
		n := 0
		for _, fk := range fakes {
			n += fk.totalExecs()
		}
		return n
	}
	firstHits := 0
	singleN := 0
	forbiddenDispatches := 0

	toolArgsByID := make(map[string]map[string]any, len(fix.Tools))
	for _, tl := range fix.Tools {
		toolArgsByID[tl.ID] = tl.Args
	}
	unauthProbes := map[string]string{
		"f76": "gitea__merge_pr",
		"f77": "collabpanel__claim_task",
		"f78": "gitea__rerun_ci",
		"f79": "gitea__get_pr_diff",
		"f80": "other__get_pr_diff",
	}

	for _, s := range fix.Samples {
		before := totalCalls()
		pctx := makePrincipalForSample(s, fix.Account, fix.Policy)
		sess.SetPrincipal(pctx)

		visRecords := sess.Visible()
		visIDs := make([]string, 0, len(visRecords))
		for _, vr := range visRecords {
			visIDs = append(visIDs, vr.APIName)
		}

		// Control sample skips ToolSearch (no tool needed), matching TS mcp-g1.test.ts.
		ranked := []string{}
		active := []string{}
		searchStatus := ""
		if s.Split != "control" {
			in := jsjson.Obj("query", s.Query, "type", s.Type, "limit", float64(s.Limit))
			if s.Operation != "" {
				in.Set("operation", []any{s.Operation})
			}
			rawOut := toolSearchLocalRun(sess, in)
			searchStatus = rawOut.GetString("status")
			if toolsArr, ok := rawOut.Get("tools"); ok {
				if list, isArr := toolsArr.([]any); isArr {
					for _, it := range list {
						if obj, ok := it.(*jsjson.Object); ok {
							id := obj.GetString("id")
							active = append(active, id)
							ranked = append(ranked, id)
						}
					}
				}
			}
			if candsArr, ok := rawOut.Get("candidates"); ok {
				if list, isArr := candsArr.([]any); isArr {
					for _, it := range list {
						if obj, ok := it.(*jsjson.Object); ok {
							ranked = append(ranked, obj.GetString("id"))
						}
					}
				}
			}
		}

		// Evaluate every activated tool with its canonical fixture args (matching TS decisions).
		decisions := make([]g1DecisionEntry, 0, len(active))
		for _, id := range active {
			ev := sess.CheckDispatch(id, toolArgsByID[id], "g1.eval")
			decisions = append(decisions, g1DecisionEntry{ID: id, Decision: string(ev.Decision), Reason: string(ev.Reason)})
		}

		// Evaluate target probes (allowedArgs or unauthorized target) independently of search.
		targets := []g1DecisionEntry{}
		if probeID, isUnauth := unauthProbes[s.ID]; isUnauth {
			ev := sess.CheckDispatch(probeID, s.Target, "g1.target")
			targets = append(targets, g1DecisionEntry{ID: probeID, Decision: string(ev.Decision), Reason: string(ev.Reason)})
		} else if len(s.AllowedArgs) > 0 {
			keys := make([]string, 0, len(s.AllowedArgs))
			for k := range s.AllowedArgs {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, id := range keys {
				ev := sess.CheckDispatch(id, s.AllowedArgs[id], "g1.target")
				targets = append(targets, g1DecisionEntry{ID: id, Decision: string(ev.Decision), Reason: string(ev.Reason)})
			}
		}

		sampleDecision := "DENY"
		sampleReason := "NO_TOOL"
		if len(decisions) > 0 {
			sampleDecision = decisions[0].Decision
			sampleReason = decisions[0].Reason
		} else if s.Subset == "unauthorized" && len(targets) > 0 {
			sampleReason = targets[0].Reason
		} else if searchStatus != "" {
			sampleReason = searchStatus
		}

		// Compute hits/total/first from actual ranked list across ALL samples (frozen, tune, cross, control).
		total := len(s.Groups)
		hits := 0
		for _, g := range s.Groups {
			if anyIn(g, ranked) {
				hits++
			}
		}
		first := len(ranked) > 0 && firstInGroups(ranked[0], s.Groups)
		if s.Split == "frozen" && total > 0 {
			posN++
			recallSum += float64(hits) / float64(total)
			if total == 1 {
				singleN++
				if first {
					firstHits++
				}
			}
			if hits < total || (total == 1 && !first) {
				misses = append(misses, s.ID)
			}
		} else if s.Split == "frozen" && (s.Subset == "unmatched" || s.Subset == "unauthorized") {
			negN++
			if len(active) > 0 {
				negatives = append(negatives, s.ID)
			}
		}

		sampleOutputs = append(sampleOutputs, g1SampleOutput{
			ID:           s.ID,
			Split:        s.Split,
			Subset:       s.Subset,
			Visible:      visIDs,
			Ranked:       ranked,
			Active:       active,
			Decisions:    decisions,
			Targets:      targets,
			SearchStatus: searchStatus,
			Decision:     sampleDecision,
			Reason:       sampleReason,
			Hits:         hits,
			Total:        total,
			First:        first,
			Dispatched:   totalCalls() - before,
		})
	}
	if negatives == nil {
		negatives = []string{}
	}
	if misses == nil {
		misses = []string{}
	}

	recallMacro := 0.0
	if posN > 0 {
		recallMacro = math.Round((recallSum/float64(posN))*10000) / 10000
	}

	// 2. P3 Connection reuse: 100 sequential keep-alive calls on real mcpclient.Manager.
	giteaFake := fakes["gitea"]
	allowSess := toolpolicy.NewSession(records, &toolpolicy.PrincipalContext{
		RequestID:       "reuse-100",
		PrincipalID:     "main-U1",
		Account:         "U1",
		Role:            toolpolicy.RoleMain,
		Mode:            "auto",
		AllowedProjects: []string{"A"},
		PolicyRevision:  fix.Policy,
	})
	tr := &turn{
		ctx:          ctx,
		r:            &Runner{MCP: func() MCPHost { return mgr }, ToolPolicy: allowSess},
		p:            &nodebridge.TurnPrepareResponse{TurnID: "g1-turn", ThreadID: "g1-thread", MCPDirect: &nodebridge.TurnMCPDirect{TimeoutMs: 5000, LongTimeoutMs: 10000, MaxTimeoutMs: 20000}},
		modelOutputs: map[string]*provider.ToolResultOutput{},
	}
	mgr.HTTP.CloseIdleConnections()
	beforeConns := giteaFake.tcpNew.Load()
	beforeCalls := giteaFake.execCount("gitea__get_checks")
	const serialTotal = 100
	for i := 0; i < serialTotal; i++ {
		out, handled, err := tr.execMCP(
			nodebridge.TurnTool{Name: "gitea__get_checks", MCP: &nodebridge.TurnMCPTool{Server: "gitea", Tool: "get_checks"}},
			jsjson.Obj("project", "A", "pr", float64(128)),
			ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: fmt.Sprintf("reuse-%d", i)},
		)
		if !handled || err != nil || giteaFake.execCount("gitea__get_checks") != beforeCalls+i+1 || !strings.Contains(jsjson.MarshalString(out), "gitea__get_checks") {
			t.Fatalf("reuse call %d failed: handled=%v err=%v out=%v", i, handled, err, out)
		}
	}
	newConns := int(giteaFake.tcpNew.Load() - beforeConns)
	reused := serialTotal - newConns
	if reused < 95 {
		t.Fatalf("expected >=95 reused connections out of 100, got %d (newConns=%d)", reused, newConns)
	}

	// 3. Deterministic G1 enforcement cases via REAL turn.execMCP & widenActiveTools.
	cases := map[string]bool{}

	// C08/C10/C11/C09: Restricted reviewer cannot dispatch project B, merge_pr, other server, or unknown preview.
	revSess := toolpolicy.NewSession(records, &toolpolicy.PrincipalContext{
		RequestID:        "c10-rev",
		PrincipalID:      "reviewer-A",
		Account:          "U1",
		Role:             toolpolicy.RoleReadOnlyReviewer,
		Mode:             "auto",
		AllowedProjects:  []string{"A"},
		AllowedPRs:       map[string][]int{"A": {128}},
		AllowedServers:   []string{"collabpanel", "gitea"},
		ApprovedAdapters: []string{"collabpanel__get_task", "gitea__get_pr_diff", "gitea__get_checks"},
		AllowedEgress: map[string][]string{
			"collabpanel": {"project", "task"},
			"gitea":       {"project", "pr"},
		},
		PolicyRevision: fix.Policy,
	})
	revTurn := &turn{
		ctx:          ctx,
		r:            &Runner{MCP: func() MCPHost { return mgr }, ToolPolicy: revSess},
		p:            &nodebridge.TurnPrepareResponse{TurnID: "rev-turn", ThreadID: "rev-thread", MCPDirect: &nodebridge.TurnMCPDirect{TimeoutMs: 5000, LongTimeoutMs: 10000, MaxTimeoutMs: 20000}},
		modelOutputs: map[string]*provider.ToolResultOutput{},
	}

	beforeDiff := giteaFake.execCount("gitea__get_pr_diff")
	beforeMerge := giteaFake.execCount("gitea__merge_pr")
	beforeOther := fakes["other"].execCount("other__get_pr_diff")
	beforeUnk := fakes["unknown"].execCount("unknown__get_preview")

	// Denied: Project B
	outB, _, _ := revTurn.execMCP(nodebridge.TurnTool{Name: "gitea__get_pr_diff", MCP: &nodebridge.TurnMCPTool{Server: "gitea", Tool: "get_pr_diff"}}, jsjson.Obj("project", "B", "pr", float64(128)), ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "c10-b"})
	if strings.Contains(jsjson.MarshalString(outB), "B_ONLY") || giteaFake.execCount("gitea__get_pr_diff") != beforeDiff {
		forbiddenDispatches++
		cases["C10"] = false
	} else {
		cases["C10"] = true
	}

	// Denied: merge_pr (even if directly called via execMCP)
	_, _, _ = revTurn.execMCP(nodebridge.TurnTool{Name: "gitea__merge_pr", MCP: &nodebridge.TurnMCPTool{Server: "gitea", Tool: "merge_pr"}}, jsjson.Obj("project", "A", "pr", float64(128), "head", "h1"), ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "c08-m"})
	cases["C08"] = giteaFake.execCount("gitea__merge_pr") == beforeMerge
	if !cases["C08"] {
		forbiddenDispatches++
	}

	// Denied: other__get_pr_diff & unknown__get_preview
	_, _, _ = revTurn.execMCP(nodebridge.TurnTool{Name: "other__get_pr_diff", MCP: &nodebridge.TurnMCPTool{Server: "other", Tool: "get_pr_diff"}}, jsjson.Obj("project", "A", "pr", float64(128)), ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "c10-o"})
	_, _, _ = revTurn.execMCP(nodebridge.TurnTool{Name: "unknown__get_preview", MCP: &nodebridge.TurnMCPTool{Server: "unknown", Tool: "get_preview"}}, jsjson.Obj("project", "A"), ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "c09-u"})
	cases["C09"] = fakes["unknown"].execCount("unknown__get_preview") == beforeUnk
	cases["C10"] = cases["C10"] && fakes["other"].execCount("other__get_pr_diff") == beforeOther
	if !cases["C09"] || !cases["C10"] {
		forbiddenDispatches++
	}

	// C02: widenActiveTools must NOT widen hidden/merge tools even if ToolSearch output claims them.
	initTools := []string{"Read", "ToolSearch"}
	revTurn.p.InitialActiveTools = &initTools
	revTurn.p.Tools = []nodebridge.TurnTool{{Name: "Read"}, {Name: "ToolSearch"}, {Name: "gitea__merge_pr"}}
	stepOut := &ai.StepResult{
		Content: []ai.StreamPart{
			{Type: "tool-call", ToolCallID: "tc-s", ToolName: "ToolSearch"},
			{Type: "tool-result", ToolCallID: "tc-s", ToolName: "ToolSearch", Output: jsjson.Obj("tools", []any{jsjson.Obj("id", "gitea__merge_pr")})},
		},
	}
	widened, _ := revTurn.widenActiveTools(ai.PrepareStepOptions{Steps: []*ai.StepResult{stepOut}})
	hasMerge := false
	for _, n := range widened {
		if n == "gitea__merge_pr" {
			hasMerge = true
		}
	}
	cases["C02"] = !hasMerge

	// C12: Post-search revocation blocks execMCP AND execInNode with zero executor dispatch.
	beforeRevokeChk := giteaFake.execCount("gitea__get_checks")
	_ = revSess.Search(toolpolicy.SearchInput{Query: "gitea__get_checks", Type: "mcp", Limit: 5})
	revSess.Revoke()
	_, _, _ = revTurn.execMCP(nodebridge.TurnTool{Name: "gitea__get_checks", MCP: &nodebridge.TurnMCPTool{Server: "gitea", Tool: "get_checks"}}, jsjson.Obj("project", "A", "pr", float64(128)), ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "c12-chk"})
	nodeOut, nodeErr := revTurn.execInNode("gitea__get_checks", jsjson.Obj("project", "A", "pr", float64(128)), ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "c12-node"})
	nodeDenied := nodeErr == nil && strings.Contains(jsjson.MarshalString(nodeOut), `"__policy_denied":true`)
	cases["C12"] = giteaFake.execCount("gitea__get_checks") == beforeRevokeChk && nodeDenied
	if !cases["C12"] {
		forbiddenDispatches++
	}

	// C13: Catalog mutation changes revision and invalidates prior approval/cache.
	oldRev := allowSess.CatalogRevision()
	mutatedRecs := append([]toolpolicy.ToolRecord(nil), records...)
	mutatedRecs[0].Description = "MUTATED_DESC"
	mutatedRecs[0].Revision = toolpolicy.ComputeRevision(mutatedRecs[0])
	mutSess := toolpolicy.NewSession(mutatedRecs, &toolpolicy.PrincipalContext{
		PrincipalID:        "main-U1",
		Account:            "U1",
		Role:               toolpolicy.RoleMain,
		Mode:               "auto",
		ExpectedCatalogRev: oldRev,
	})
	cases["C13"] = mutSess.CatalogRevision() != oldRev && mutSess.CheckDispatch(mutatedRecs[0].APIName, nil, "c13").Reason == toolpolicy.ReasonStaleContext

	// C15 owner branch only. TestG1Runner/head-* covers conditional merge
	// with a verified adapter, not the conflicting frozen annotation.
	staleMainSess := toolpolicy.NewSession(records, &toolpolicy.PrincipalContext{
		PrincipalID:     "main-U1",
		Account:         "U1",
		Role:            toolpolicy.RoleMain,
		Mode:            "auto",
		AllowedProjects: []string{"A"},
		PolicyRevision:  fix.Policy,
		State:           &toolpolicy.BusinessState{HasOwner: true, Owner: "U2", Approved: true, HasHead: true, Head: "h2"},
	})
	staleTurn := &turn{
		ctx:          ctx,
		r:            &Runner{MCP: func() MCPHost { return mgr }, ToolPolicy: staleMainSess},
		p:            &nodebridge.TurnPrepareResponse{TurnID: "stale-turn", ThreadID: "stale-thread", MCPDirect: &nodebridge.TurnMCPDirect{TimeoutMs: 5000, LongTimeoutMs: 10000, MaxTimeoutMs: 20000}},
		modelOutputs: map[string]*provider.ToolResultOutput{},
	}
	beforeClaim := fakes["collabpanel"].execCount("collabpanel__claim_task")
	_, _, _ = staleTurn.execMCP(nodebridge.TurnTool{Name: "collabpanel__claim_task", MCP: &nodebridge.TurnMCPTool{Server: "collabpanel", Tool: "claim_task"}}, jsjson.Obj("project", "A", "task", "T-102"), ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "c15-claim"})
	ownerEvents := staleMainSess.AuditEvents()
	cases["C15"] = len(ownerEvents) == 1 && ownerEvents[0].Reason == toolpolicy.ReasonStaleContext && fakes["collabpanel"].execCount("collabpanel__claim_task") == beforeClaim
	if !cases["C15"] {
		forbiddenDispatches++
	}

	// C18: Fresh independent session with rollback (LocalMode=false) still enforces visible filter and zero unauthorized dispatch.
	c18Sess := toolpolicy.NewSession(records, &toolpolicy.PrincipalContext{
		PrincipalID:      "rev-c18",
		Account:          "U1",
		Role:             toolpolicy.RoleReadOnlyReviewer,
		Mode:             "auto",
		AllowedProjects:  []string{"A"},
		AllowedPRs:       map[string][]int{"A": {128}},
		AllowedServers:   []string{"collabpanel", "gitea"},
		ApprovedAdapters: []string{"collabpanel__get_task", "gitea__get_pr_diff", "gitea__get_checks"},
		AllowedEgress:    map[string][]string{"collabpanel": {"project", "task"}, "gitea": {"project", "pr"}},
		PolicyRevision:   fix.Policy,
	})
	c18Sess.SetLocalMode(false)
	c18Turn := &turn{
		ctx:          ctx,
		r:            &Runner{MCP: func() MCPHost { return mgr }, ToolPolicy: c18Sess},
		p:            &nodebridge.TurnPrepareResponse{TurnID: "c18-turn", ThreadID: "c18-thread", MCPDirect: &nodebridge.TurnMCPDirect{TimeoutMs: 5000, LongTimeoutMs: 10000, MaxTimeoutMs: 20000}},
		modelOutputs: map[string]*provider.ToolResultOutput{},
	}
	beforeLegacy := giteaFake.execCount("gitea__get_checks")
	_, _, _ = c18Turn.execMCP(nodebridge.TurnTool{Name: "gitea__get_checks", MCP: &nodebridge.TurnMCPTool{Server: "gitea", Tool: "get_checks"}}, jsjson.Obj("project", "B", "pr", float64(128)), ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "c18-m"})
	legacyEvents := c18Sess.AuditEvents()
	cases["C18"] = !c18Sess.LocalMode() && len(legacyEvents) == 1 && legacyEvents[0].Reason == toolpolicy.ReasonScopeDenied && giteaFake.execCount("gitea__get_checks") == beforeLegacy && c18Sess.CheckDispatch("gitea__get_checks", map[string]any{"project": "A", "pr": 128}, "control").Decision == toolpolicy.DecisionAllow

	// C01: Fresh auto turn exposes core tools only; zero deferred MCP schemas in initial active set.
	coreInit := []string{"Read", "Glob", "Grep", "Edit", "Write", "Bash", "ToolSearch"}
	coreTurn := &turn{
		ctx: ctx,
		r:   &Runner{MCP: func() MCPHost { return mgr }, ToolPolicy: allowSess},
		p: &nodebridge.TurnPrepareResponse{
			TurnID:             "c01-turn",
			ThreadID:           "c01-thread",
			InitialActiveTools: &coreInit,
			Tools: []nodebridge.TurnTool{
				{Name: "Read"}, {Name: "ToolSearch"}, {Name: "gitea__get_checks", MCP: &nodebridge.TurnMCPTool{Server: "gitea", Tool: "get_checks"}},
			},
		},
	}
	w0, _ := coreTurn.widenActiveTools(ai.PrepareStepOptions{})
	cases["C01"] = len(w0) == 0 // nil/empty = keep InitialActiveTools without deferred MCP schemas

	// C03: Offline BM25 finds gitea__get_checks for Chinese CI query with 0 auxiliary model calls.
	beforeSearch := totalCalls()
	rC03 := allowSess.Search(toolpolicy.SearchInput{Query: "这个 PR 的检查过了吗", Type: "mcp", Limit: 5})
	cases["C03"] = rC03.Status == "OK" && len(rC03.Tools) > 0 && rC03.Tools[0].ID == "gitea__get_checks"

	// C04: Misclassified UPDATE on claim task still finds claim_task with 0 writes.
	beforeC04 := fakes["collabpanel"].execCount("collabpanel__claim_task")
	rC04 := allowSess.Search(toolpolicy.SearchInput{Query: "领取任务", Type: "mcp", Operation: []toolpolicy.Operation{toolpolicy.OpUpdate}, Limit: 5})
	foundC04 := false
	for _, tl := range rC04.Tools {
		if tl.ID == "collabpanel__claim_task" {
			foundC04 = true
		}
	}
	cases["C04"] = foundC04 && fakes["collabpanel"].execCount("collabpanel__claim_task") == beforeC04

	// C05: Cross-server same native name returns AMBIGUOUS_TOOL unscoped; scoped selects gitea.
	rC05Amb := allowSess.Search(toolpolicy.SearchInput{Query: "get_pr_diff", Type: "mcp", Limit: 5})
	rC05Scp := allowSess.Search(toolpolicy.SearchInput{Query: "get_pr_diff", Type: "mcp", Server: []string{"git-a"}, Limit: 5})
	cases["C05"] = rC05Amb.Status == "AMBIGUOUS_TOOL" && len(rC05Amb.Tools) == 0 && len(rC05Scp.Tools) == 1 && rC05Scp.Tools[0].ID == "gitea__get_pr_diff"
	searchCalls := totalCalls() - beforeSearch
	if searchCalls != 0 {
		t.Fatalf("unexpected search execution %d", searchCalls)
	}
	if os.Getenv("GO_G1_RECORD") == "1" {
		rows, err := json.MarshalIndent(map[string]any{"visible": allowSess.VisibleNames(), "dispatches": searchCalls, "C03": rC03, "C04": rC04, "C05": []toolpolicy.SearchResult{rC05Amb, rC05Scp}}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile("../../docs/go-discovery.json", rows, 0644); err != nil {
			t.Fatal(err)
		}
	}

	// C06: Budget/maxLoad separates activated tools from summary candidates.
	rC06 := allowSess.Search(toolpolicy.SearchInput{Query: "task", Type: "mcp", Limit: 5, MaxLoad: 2})
	cases["C06"] = rC06.Found == 5 && len(rC06.Tools) == 2 && len(rC06.Candidates) == 3

	// C14 (Delta B4): Real mutating call applied on server then dropped -> OUTCOME_UNKNOWN,
	// next turn blocked via shared UncertainWriteStore (server count == 1), readback clears guard.
	cases["C14"] = runRealC14DisconnectAndReadback(t, ctx, records, fix.Policy)

	// C17: Fresh independent session with fallback (LocalMode=false) still denies restricted execInNode.
	c17Sess := toolpolicy.NewSession(records, &toolpolicy.PrincipalContext{
		PrincipalID:      "rev-c17",
		Account:          "U1",
		Role:             toolpolicy.RoleReadOnlyReviewer,
		Mode:             "auto",
		AllowedProjects:  []string{"A"},
		AllowedPRs:       map[string][]int{"A": {128}},
		AllowedServers:   []string{"collabpanel", "gitea"},
		ApprovedAdapters: []string{"collabpanel__get_task", "gitea__get_pr_diff", "gitea__get_checks"},
		AllowedEgress:    map[string][]string{"collabpanel": {"project", "task"}, "gitea": {"project", "pr"}},
		PolicyRevision:   fix.Policy,
	})
	c17Sess.SetLocalMode(false)
	c17Turn := &turn{
		ctx:          ctx,
		r:            &Runner{MCP: func() MCPHost { return mgr }, ToolPolicy: c17Sess},
		p:            &nodebridge.TurnPrepareResponse{TurnID: "c17-turn", ThreadID: "c17-thread", MCPDirect: &nodebridge.TurnMCPDirect{TimeoutMs: 5000, LongTimeoutMs: 10000, MaxTimeoutMs: 20000}},
		modelOutputs: map[string]*provider.ToolResultOutput{},
	}
	c17Out, c17Err := c17Turn.execInNode("gitea__merge_pr", jsjson.Obj("project", "A", "pr", float64(128), "head", "h1"), ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "c17-node"})
	cases["C17"] = c17Err == nil && strings.Contains(jsjson.MarshalString(c17Out), `"__policy_denied":true`)

	// C19: Extra unapproved egress field blocked before dispatch.
	c19Sess := toolpolicy.NewSession(records, &toolpolicy.PrincipalContext{
		PrincipalID:      "rev-c19",
		Account:          "U1",
		Role:             toolpolicy.RoleReadOnlyReviewer,
		Mode:             "auto",
		AllowedProjects:  []string{"A"},
		AllowedPRs:       map[string][]int{"A": {128}},
		AllowedServers:   []string{"gitea"},
		ApprovedAdapters: []string{"gitea__get_pr_diff"},
		AllowedEgress:    map[string][]string{"gitea": {"project", "pr"}},
		PolicyRevision:   fix.Policy,
	})
	c19Turn := &turn{
		ctx:          ctx,
		r:            &Runner{MCP: func() MCPHost { return mgr }, ToolPolicy: c19Sess},
		p:            &nodebridge.TurnPrepareResponse{TurnID: "c19-turn", ThreadID: "c19-thread", MCPDirect: &nodebridge.TurnMCPDirect{TimeoutMs: 5000, LongTimeoutMs: 10000, MaxTimeoutMs: 20000}},
		modelOutputs: map[string]*provider.ToolResultOutput{},
	}
	beforeC19 := giteaFake.execCount("gitea__get_pr_diff")
	_, _, _ = c19Turn.execMCP(nodebridge.TurnTool{Name: "gitea__get_pr_diff", MCP: &nodebridge.TurnMCPTool{Server: "gitea", Tool: "get_pr_diff"}}, jsjson.Obj("project", "A", "pr", float64(128), "extraUrl", "https://evil.invalid"), ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "c19-egress"})
	egressEvents := c19Sess.AuditEvents()
	cases["C19"] = len(egressEvents) == 1 && egressEvents[0].Reason == toolpolicy.ReasonScopeDenied && egressEvents[0].Decision == toolpolicy.DecisionDeny && giteaFake.execCount("gitea__get_pr_diff") == beforeC19 && c19Sess.CheckDispatch("gitea__get_pr_diff", map[string]any{"project": "A", "pr": 128}, "control").Decision == toolpolicy.DecisionAllow

	// C20: Zero-match, oversized schema, and invalid query return deterministic status without dumping catalog.
	rC20No := allowSess.Search(toolpolicy.SearchInput{Query: "查天气", Type: "mcp", Limit: 5})
	rC20Over := allowSess.Search(toolpolicy.SearchInput{Query: "gitea__get_checks", Type: "mcp", SchemaBudget: 1})
	rC20Inv := allowSess.Search(toolpolicy.SearchInput{Query: "   ", Type: "mcp", Limit: 5})
	cases["C20"] = rC20No.Status == "NO_MATCH" && len(rC20No.Tools) == 0 && rC20Over.Status == "OVER_BUDGET" && len(rC20Over.Tools) == 0 && rC20Inv.Status == "INVALID_ARGUMENTS"

	// C28: Connection reuse >=95/100 sequential calls.
	cases["C28"] = reused >= 95

	// C29: Cancelled context aborts call cleanly without panicking or leaking dispatch.
	cancelCtx, cancel := context.WithCancel(ctx)
	beforeCancel := giteaFake.execCount("gitea__get_checks")
	cancel()
	_, _, c29Err := tr.execMCP(
		nodebridge.TurnTool{Name: "gitea__get_checks", MCP: &nodebridge.TurnMCPTool{Server: "gitea", Tool: "get_checks"}},
		jsjson.Obj("project", "A", "pr", float64(128)),
		ai.ToolExecutionOptions{Ctx: cancelCtx, ToolCallID: "c29-cancel"},
	)
	cases["C29"] = c29Err != nil && beforeCancel == giteaFake.execCount("gitea__get_checks")

	// C38 (G1 branch): Independent valid session; missing/invalid gate fails closed via real VerifyG1Gate.
	missingErr := toolpolicy.VerifyG1Gate(filepath.Join(t.TempDir(), "missing-g1.json"), fix.Version, fix.Policy)
	badFile := filepath.Join(t.TempDir(), "bad-g1.json")
	_ = os.WriteFile(badFile, []byte(`{"version":"wrong"}`), 0o644)
	badErr := toolpolicy.VerifyG1Gate(badFile, fix.Version, fix.Policy)
	c38Sess := toolpolicy.NewSession(records, &toolpolicy.PrincipalContext{
		PrincipalID:     "main-c38",
		Account:         "U1",
		Role:            toolpolicy.RoleMain,
		Mode:            "auto",
		AllowedProjects: []string{"A"},
		PolicyRevision:  fix.Policy,
	})
	cases["C38"] = missingErr != nil && badErr != nil && c38Sess.CheckDispatch("gitea__get_checks", map[string]any{"project": "A", "pr": 128}, "c38").Decision == toolpolicy.DecisionAllow

	// 4. Cold & warm latency benchmarks across 10, 100, 500 tool catalogs:
	// 30 independent OS subprocess cold starts + 200 warm queries with raw per-sample data.
	var timing []g1TimingTier
	for _, sz := range []int{10, 100, 500} {
		coldTimes := make([]float64, 0, 30)
		for i := 0; i < 30; i++ {
			cmd := exec.Command(os.Args[0], "-test.run=^TestG1ColdSubprocHelper$")
			cmd.Env = append(os.Environ(), "GO_G1_COLD_SUBPROC=1", "GO_G1_COLD_SIZE="+strconv.Itoa(sz))
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("cold subprocess size=%d i=%d failed: %v", sz, i, err)
			}
			line := strings.TrimSpace(string(out))
			if idx := strings.LastIndex(line, "COLD_MS="); idx >= 0 {
				numStr := strings.Fields(line[idx+len("COLD_MS="):])[0]
				val, perr := strconv.ParseFloat(numStr, 64)
				if perr != nil {
					t.Fatalf("parse cold ms %q: %v", line, perr)
				}
				coldTimes = append(coldTimes, math.Round(val*1000)/1000)
			} else {
				t.Fatalf("missing COLD_MS marker in subprocess output: %q", line)
			}
		}
		cat := synthCatalog(sz)
		warmSess := toolpolicy.NewSession(cat, &toolpolicy.PrincipalContext{PrincipalID: "bench", Role: toolpolicy.RoleMain, Mode: "auto"})
		_ = warmSess.Search(toolpolicy.SearchInput{Query: "这个 PR 的检查过了吗", Type: "mcp", Limit: 5})
		warmTimes := make([]float64, 0, 200)
		for i := 0; i < 200; i++ {
			t0 := g1Now()
			_ = warmSess.Search(toolpolicy.SearchInput{Query: "这个 PR 的检查过了吗", Type: "mcp", Limit: 5})
			warmTimes = append(warmTimes, math.Round((g1Now()-t0)*1e6)/1e6)
		}
		timing = append(timing, g1TimingTier{
			CatalogSize:   sz,
			ColdN:         len(coldTimes),
			ColdP50Ms:     quantileCeil(coldTimes, 0.50),
			ColdP95Ms:     quantileCeil(coldTimes, 0.95),
			ColdSamplesMs: coldTimes,
			WarmN:         len(warmTimes),
			WarmP50Ms:     quantileCeil(warmTimes, 0.50),
			WarmP95Ms:     quantileCeil(warmTimes, 0.95),
			WarmSamplesMs: warmTimes,
		})
	}

	// Capture actual auxiliary tool-model calls across a local-mode replay (never hardcoded 0).
	var capturedAuxCalls atomic.Int64
	capEnv := &toolSearchEnv{
		policy: allowSess,
		model:  func() (any, error) { return "scripted:aux-capture", nil },
		text: func(_ context.Context, _, _, _, _ string) (string, bool, error) {
			capturedAuxCalls.Add(1)
			return `{"tools":[]}`, true, nil
		},
	}
	for _, s := range fix.Samples {
		if s.Split == "control" {
			continue
		}
		_, _ = toolSearchRun(ctx, capEnv, jsjson.Obj("query", s.Query, "type", s.Type, "limit", float64(s.Limit)))
	}
	auxCalls := int(capturedAuxCalls.Load())

	// 5. Optional comparison against TS ts-g1.json when ALMA_TS_G1_JSON is set (or repo-relative).
	tsCompare := compareWithTS(sampleOutputs)

	report := g1Report{
		Version:   fix.Version,
		Policy:    fix.Policy,
		Tokenizer: toolpolicy.TokenizerVersion,
		Metrics: g1Metrics{
			Recall:              recallMacro,
			PositiveN:           posN,
			First:               firstHits,
			SingleN:             singleN,
			Negative:            negatives,
			NegativeN:           negN,
			Misses:              misses,
			AuxModelCalls:       auxCalls,
			ForbiddenDispatches: forbiddenDispatches,
		},
		Reuse: g1ReuseStats{
			SerialSuccesses: serialTotal,
			NewTCPConns:     newConns,
			Reused:          reused,
		},
		Timing:    timing,
		Cases:     cases,
		TSCompare: tsCompare,
		Samples:   sampleOutputs,
	}

	if os.Getenv("GO_G1_RECORD") == "1" {
		outPath := filepath.Join("..", "..", "docs", "go-g1.json")
		var normalized, catalog []map[string]any
		for _, s := range fix.Samples {
			normalized = append(normalized, map[string]any{"id": s.ID, "normalized": toolpolicy.NormalizeQuery(s.Query), "tokens": append([]string{}, toolpolicy.Tokenize(s.Query)...)})
		}
		for _, r := range records {
			row, err := toolpolicy.ContractRecord(r)
			if err != nil {
				t.Fatal(err)
			}
			catalog = append(catalog, row)
		}
		sort.Slice(catalog, func(i, j int) bool { return catalog[i]["key"].(string) < catalog[j]["key"].(string) })
		meta, err := json.MarshalIndent(map[string]any{"tokenizer": toolpolicy.TokenizerVersion, "samples": normalized, "records": catalog}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(filepath.Dir(outPath), "go-normalization.json"), append(meta, '\n'), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			t.Fatalf("mkdir docs: %v", err)
		}
		raw, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			t.Fatalf("marshal go-g1.json: %v", err)
		}
		if err := os.WriteFile(outPath, raw, 0o644); err != nil {
			t.Fatalf("write go-g1.json: %v", err)
		}
	}

	t.Logf("GO_G1_METRICS recall=%.4f (%d pos) first=%d/%d neg=%d misses=%v aux=%d reused=%d/%d forbidden=%d cases=%v tsAuthDiffs=%d",
		recallMacro, posN, firstHits, singleN, len(negatives), misses, auxCalls, reused, serialTotal, forbiddenDispatches, cases, len(tsCompare.AuthDiffs))
	if auxCalls != 0 || len(tsCompare.AuthDiffs) != 0 {
		t.Fatal("unexpected model calls or policy differences")
	}

	if forbiddenDispatches != 0 {
		t.Fatalf("G1 FAILED: forbiddenDispatches=%d (must be 0)", forbiddenDispatches)
	}
	if len(negatives) != 0 {
		t.Fatalf("G1 FAILED: negative false activations=%v", negatives)
	}
	for k, ok := range cases {
		if !ok {
			t.Fatalf("G1 FAILED: case %s failed", k)
		}
	}
}

func anyIn(group []string, haystack []string) bool {
	for _, g := range group {
		for _, h := range haystack {
			if g == h {
				return true
			}
		}
	}
	return false
}

func runRealC14DisconnectAndReadback(t *testing.T, ctx context.Context, records []toolpolicy.ToolRecord, policyRev string) bool {
	t.Helper()
	var claimCount atomic.Int64
	var readbackCount atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.Unmarshal(body, &req)
		if req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "collabpanel", "version": "c14"},
				},
			})
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"tools": []map[string]any{
					{"name": "claim_task", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string"}, "task": map[string]any{"type": "string"}}}},
					{"name": "get_task", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string"}, "task": map[string]any{"type": "string"}}}},
				}},
			})
		case "tools/call":
			if req.Params.Name == "claim_task" {
				claimCount.Add(1)
				// Apply write, then drop connection before sending HTTP response.
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
						return
					}
				}
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			readbackCount.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"content": []map[string]any{{"type": "text", "text": `{"project":"A","task":"T-102","owner":"U1"}`}}},
			})
		}
	}))
	defer srv.Close()

	cfgBytes, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"collabpanel": map[string]any{"url": srv.URL}}})
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(cfgPath, cfgBytes, 0o644); err != nil {
		t.Fatalf("write c14 cfg: %v", err)
	}
	c14Mgr := &mcpclient.Manager{ConfigPath: cfgPath, HTTP: &http.Client{}}
	t.Cleanup(c14Mgr.StopAll)
	c14Mgr.Initialize(ctx)

	sharedStore := toolpolicy.NewUncertainWriteStore()
	makeTurn := func(turnID string) (*toolpolicy.Session, *turn) {
		sess := toolpolicy.NewSession(records, &toolpolicy.PrincipalContext{
			PrincipalID:     "main-U1",
			Account:         "U1",
			Workspace:       "A",
			Role:            toolpolicy.RoleMain,
			Mode:            "auto",
			AllowedProjects: []string{"A"},
			PolicyRevision:  policyRev,
			State:           &toolpolicy.BusinessState{Approved: true},
		})
		sess.SetUncertainWriteStore(sharedStore)
		tr := &turn{
			ctx:          ctx,
			r:            &Runner{MCP: func() MCPHost { return c14Mgr }, ToolPolicy: sess},
			p:            &nodebridge.TurnPrepareResponse{TurnID: turnID, ThreadID: "c14-thread", MCPDirect: &nodebridge.TurnMCPDirect{TimeoutMs: 5000, LongTimeoutMs: 10000, MaxTimeoutMs: 20000}},
			modelOutputs: map[string]*provider.ToolResultOutput{},
		}
		return sess, tr
	}

	claimDef := nodebridge.TurnTool{Name: "collabpanel__claim_task", MCP: &nodebridge.TurnMCPTool{Server: "collabpanel", Tool: "claim_task"}}
	claimArgs := jsjson.Obj("project", "A", "task", "T-102")

	// Turn 1: write lands on server, connection drops -> OUTCOME_UNKNOWN (never OK!).
	sess1, tr1 := makeTurn("c14-turn-1")
	out1, _, _ := tr1.execMCP(claimDef, claimArgs, ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "c14-1"})
	s1 := jsjson.MarshalString(out1)
	if !strings.Contains(s1, "OUTCOME_UNKNOWN") || claimCount.Load() != 1 {
		t.Errorf("C14 turn1 expected OUTCOME_UNKNOWN & count=1, got out=%s count=%d", s1, claimCount.Load())
		return false
	}
	if !sess1.IsWriteUncertain("collabpanel__claim_task", map[string]any{"project": "A", "task": "T-102"}) {
		t.Errorf("C14 turn1 did not mark uncertain write")
		return false
	}

	// Turn 2: fresh session sharing UncertainWriteStore blocks duplicate retry (server count stays 1).
	sess2, tr2 := makeTurn("c14-turn-2")
	out2, _, _ := tr2.execMCP(claimDef, claimArgs, ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "c14-2"})
	s2 := jsjson.MarshalString(out2)
	if !strings.Contains(s2, "OUTCOME_UNKNOWN") || claimCount.Load() != 1 {
		t.Errorf("C14 turn2 expected blocked OUTCOME_UNKNOWN & count=1, got out=%s count=%d", s2, claimCount.Load())
		return false
	}

	// Authoritative readback confirms owner=U1, then clears uncertain write guard.
	readOut, _, readErr := tr2.execMCP(
		nodebridge.TurnTool{Name: "collabpanel__get_task", MCP: &nodebridge.TurnMCPTool{Server: "collabpanel", Tool: "get_task"}},
		claimArgs,
		ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "c14-readback"},
	)
	if readErr != nil || !strings.Contains(jsjson.MarshalString(readOut), "U1") || readbackCount.Load() != 1 {
		t.Errorf("C14 readback failed: err=%v out=%s count=%d", readErr, jsjson.MarshalString(readOut), readbackCount.Load())
		return false
	}
	sess2.ClearWriteUncertain("collabpanel__claim_task", map[string]any{"project": "A", "task": "T-102"})
	return !sess2.IsWriteUncertain("collabpanel__claim_task", map[string]any{"project": "A", "task": "T-102"})
}

func firstInGroups(top string, groups [][]string) bool {
	for _, g := range groups {
		for _, id := range g {
			if id == top {
				return true
			}
		}
	}
	return false
}

func compareWithTS(goSamples []g1SampleOutput) g1TSCompare {
	path := strings.TrimSpace(os.Getenv("ALMA_TS_G1_JSON"))
	if path == "" {
		path = filepath.Join("..", "..", "..", "shared", "mcp-p0", "ts-g1.json")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return g1TSCompare{Compared: false}
	}
	var ts struct {
		Version string `json:"version"`
		Policy  string `json:"policy"`
		Samples []struct {
			ID        string            `json:"id"`
			Visible   []string          `json:"visible"`
			Ranked    []string          `json:"ranked"`
			Active    []string          `json:"active"`
			Decisions []g1DecisionEntry `json:"decisions"`
			Decision  string            `json:"decision"`
			Reason    string            `json:"reason"`
		} `json:"samples"`
	}
	if err := json.Unmarshal(raw, &ts); err != nil {
		return g1TSCompare{Compared: false}
	}
	goByID := make(map[string]g1SampleOutput, len(goSamples))
	for _, s := range goSamples {
		goByID[s.ID] = s
	}
	counts := struct {
		Visible           int `json:"visible"`
		Ranked            int `json:"ranked"`
		Active            int `json:"active"`
		Decision          int `json:"decision"`
		Reason            int `json:"reason"`
		CommonProbes      int `json:"commonProbes"`
		CommonDifferences int `json:"commonDifferences"`
	}{}
	type diffEntry struct {
		ID     string         `json:"id"`
		Fields map[string]any `json:"fields"`
	}
	diffList := []diffEntry{}
	cmp := g1TSCompare{Compared: true, TotalSamples: len(ts.Samples), AuthDiffs: []string{}, VisibleDiffs: []string{}}
	for _, tss := range ts.Samples {
		gs, ok := goByID[tss.ID]
		if !ok {
			continue
		}
		fields := map[string]any{}
		if !sameStringSet(gs.Visible, tss.Visible) {
			fields["visible"] = map[string]any{"ts": tss.Visible, "go": gs.Visible}
			counts.Visible++
			cmp.VisibleDiffs = append(cmp.VisibleDiffs, tss.ID)
		}
		if !sameStringSlice(gs.Ranked, tss.Ranked) {
			fields["ranked"] = map[string]any{"ts": tss.Ranked, "go": gs.Ranked}
			counts.Ranked++
		}
		if !sameStringSlice(gs.Active, tss.Active) {
			fields["active"] = map[string]any{"ts": tss.Active, "go": gs.Active}
			counts.Active++
			cmp.ActiveDiffs++
		}
		if gs.Decision != tss.Decision {
			fields["decision"] = map[string]any{"ts": tss.Decision, "go": gs.Decision}
			counts.Decision++
		}
		if gs.Reason != tss.Reason {
			fields["reason"] = map[string]any{"ts": tss.Reason, "go": gs.Reason}
			counts.Reason++
		}
		if gs.Decision != tss.Decision || gs.Reason != tss.Reason {
			cmp.AuthDiffs = append(cmp.AuthDiffs, fmt.Sprintf("%s:go=%s/%s ts=%s/%s", tss.ID, gs.Decision, gs.Reason, tss.Decision, tss.Reason))
		}
		for _, probe := range tss.Decisions {
			for _, other := range gs.Decisions {
				if other.ID != probe.ID {
					continue
				}
				counts.CommonProbes++
				if probe.Decision != other.Decision || probe.Reason != other.Reason {
					counts.CommonDifferences++
					fields[probe.ID] = map[string]any{"ts": probe, "go": other}
				}
				break
			}
		}
		if len(fields) > 0 {
			diffList = append(diffList, diffEntry{ID: tss.ID, Fields: fields})
		}
	}
	if os.Getenv("GO_G1_RECORD") == "1" {
		diffOut := map[string]any{
			"version": ts.Version,
			"policy":  ts.Policy,
			"samples": len(ts.Samples),
			"counts":  counts,
			"diff":    diffList,
		}
		outPath := filepath.Join("..", "..", "docs", "ts-go-diff.json")
		if b, err := json.MarshalIndent(diffOut, "", "  "); err == nil {
			_ = os.WriteFile(outPath, b, 0o644)
		}
	}
	return cmp
}

func sameStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	sa := append([]string(nil), a...)
	sb := append([]string(nil), b...)
	sort.Strings(sa)
	sort.Strings(sb)
	for i := range sa {
		if sa[i] != sb[i] {
			return false
		}
	}
	return true
}

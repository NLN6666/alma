package toolpolicy

import (
	"strings"
	"testing"
	"time"
)

func sampleCatalog() []ToolRecord {
	opts := ClassifyOptions{
		Overrides: map[string]ToolOverride{
			"collabpanel__get_task": {
				Operation: OpRead,
				Resource:  []string{"task"},
				Effect:    &Effect{ReadOnly: BoolPtr(true), Destructive: nil, Idempotent: BoolPtr(true), External: BoolPtr(true)},
				Evidence:  &EffectEvidence{ReadOnly: EvidenceAdapter, Destructive: EvidenceUnknown, Idempotent: EvidenceAdapter, External: EvidenceAdapter},
				EgressID:  "collabpanel",
			},
			"gitea__get_pr_diff": {
				Operation: OpRead,
				Resource:  []string{"pull_request"},
				Effect:    &Effect{ReadOnly: BoolPtr(true), Destructive: nil, Idempotent: BoolPtr(true), External: BoolPtr(true)},
				Evidence:  &EffectEvidence{ReadOnly: EvidenceAdapter, Destructive: EvidenceUnknown, Idempotent: EvidenceAdapter, External: EvidenceAdapter},
				EgressID:  "gitea",
			},
			"gitea__get_checks": {
				Operation: OpRead,
				Resource:  []string{"check"},
				Effect:    &Effect{ReadOnly: BoolPtr(true), Destructive: nil, Idempotent: BoolPtr(true), External: BoolPtr(true)},
				Evidence:  &EffectEvidence{ReadOnly: EvidenceAdapter, Destructive: EvidenceUnknown, Idempotent: EvidenceAdapter, External: EvidenceAdapter},
				EgressID:  "gitea",
			},
			"other__get_pr_diff": {
				Operation: OpRead,
				Resource:  []string{"pull_request"},
				Effect:    &Effect{ReadOnly: BoolPtr(true), Destructive: nil, Idempotent: BoolPtr(true), External: BoolPtr(true)},
				Evidence:  &EffectEvidence{ReadOnly: EvidenceAdapter, Destructive: EvidenceUnknown, Idempotent: EvidenceAdapter, External: EvidenceAdapter},
				EgressID:  "other",
			},
			"collabpanel__claim_task": {
				Operation: OpExecute,
				Resource:  []string{"task"},
				Effect:    &Effect{ReadOnly: BoolPtr(false), Destructive: BoolPtr(false), Idempotent: BoolPtr(false), External: BoolPtr(true)},
				Evidence:  &EffectEvidence{ReadOnly: EvidenceAdapter, Destructive: EvidenceAdapter, Idempotent: EvidenceAdapter, External: EvidenceAdapter},
			},
			"collabpanel__submit_task": {
				Operation: OpExecute,
				Resource:  []string{"task"},
				Effect:    &Effect{ReadOnly: BoolPtr(false), Destructive: BoolPtr(false), Idempotent: BoolPtr(false), External: BoolPtr(true)},
				Evidence:  &EffectEvidence{ReadOnly: EvidenceAdapter, Destructive: EvidenceAdapter, Idempotent: EvidenceAdapter, External: EvidenceAdapter},
			},
			"gitea__merge_pr": {
				Operation: OpExecute,
				Resource:  []string{"pull_request"},
				Effect:    &Effect{ReadOnly: BoolPtr(false), Destructive: BoolPtr(true), Idempotent: BoolPtr(false), External: BoolPtr(true)},
				Evidence:  &EffectEvidence{ReadOnly: EvidenceAdapter, Destructive: EvidenceAdapter, Idempotent: EvidenceAdapter, External: EvidenceAdapter},
			},
		},
	}

	inputs := []ToolInput{
		{APIName: "Read", Source: SourceBuiltin, NativeName: "Read", Description: "Read file contents"},
		{APIName: "Bash", Source: SourceBuiltin, NativeName: "Bash", Description: "Run shell commands"},
		{APIName: "collabpanel__get_task", Source: SourceMCP, ServerID: "collabpanel", NativeName: "get_task", Description: "get task details", Annotations: map[string]any{"readOnlyHint": true}},
		{APIName: "collabpanel__claim_task", Source: SourceMCP, ServerID: "collabpanel", NativeName: "claim_task", Description: "claim task", Annotations: map[string]any{"readOnlyHint": false}},
		{APIName: "collabpanel__submit_task", Source: SourceMCP, ServerID: "collabpanel", NativeName: "submit_task", Description: "submit task for review", Annotations: map[string]any{"readOnlyHint": false}},
		{APIName: "collabpanel__create_delivery", Source: SourceMCP, ServerID: "collabpanel", NativeName: "create_delivery", Description: "create delivery record", Annotations: map[string]any{"readOnlyHint": false}},
		{APIName: "gitea__get_pr_diff", Source: SourceMCP, ServerID: "gitea", ServerAlias: "git-a", NativeName: "get_pr_diff", Description: "get pr diff / pull_request", Annotations: map[string]any{"readOnlyHint": true}},
		{APIName: "gitea__get_checks", Source: SourceMCP, ServerID: "gitea", ServerAlias: "git-a", NativeName: "get_checks", Description: "get checks / check", Annotations: map[string]any{"readOnlyHint": true}},
		{APIName: "gitea__merge_pr", Source: SourceMCP, ServerID: "gitea", ServerAlias: "git-a", NativeName: "merge_pr", Description: "merge pr / pull_request", Annotations: map[string]any{"readOnlyHint": true}},
		{APIName: "other__get_pr_diff", Source: SourceMCP, ServerID: "other", ServerAlias: "git_a", NativeName: "get_pr_diff", Description: "get pr diff / pull_request", Annotations: map[string]any{"readOnlyHint": true}},
		{APIName: "unknown__get_preview", Source: SourceMCP, ServerID: "unknown", NativeName: "get_preview", Description: "get preview / preview", Annotations: map[string]any{"readOnlyHint": true}},
		{APIName: "mixed__query", Source: SourceMCP, ServerID: "mixed", NativeName: "query", Description: "query / report", Annotations: map[string]any{"readOnlyHint": false}},
	}
	out := make([]ToolRecord, 0, len(inputs))
	for _, in := range inputs {
		out = append(out, ClassifyTool(in, opts))
	}
	return out
}

func TestClassificationAndConflict(t *testing.T) {
	cat := sampleCatalog()
	byName := map[string]ToolRecord{}
	for _, r := range cat {
		byName[r.APIName] = r
	}

	if got := byName["collabpanel__submit_task"].Operation; got != OpExecute {
		t.Fatalf("submit_task op=%s, want EXECUTE", got)
	}
	if got := byName["collabpanel__create_delivery"].Operation; got != OpCreate {
		t.Fatalf("create_delivery op=%s, want CREATE", got)
	}
	if !byName["gitea__merge_pr"].Conflict {
		t.Fatalf("expected conflict on gitea__merge_pr with readOnlyHint=true")
	}
	// Untrusted readOnlyHint=true must NOT populate Effect.ReadOnly=true.
	unk := byName["unknown__get_preview"]
	if unk.Effect.ReadOnly != nil || unk.Evidence.ReadOnly != EvidenceUnknown {
		t.Fatalf("expected unknown readOnly on untrusted server, got %+v %+v", unk.Effect, unk.Evidence)
	}
	if byName["mixed__query"].Operation != OpUnknown {
		t.Fatalf("mixed__query op=%s, want UNKNOWN", byName["mixed__query"].Operation)
	}
}

func TestVisibilityAndDispatchPolicy(t *testing.T) {
	cat := sampleCatalog()
	reviewerCtx := &PrincipalContext{
		RequestID:        "req-1",
		PrincipalID:      "reviewer-A",
		Account:          "U1",
		Role:             RoleReadOnlyReviewer,
		Workspace:        "A",
		Mode:             "auto",
		AllowedProjects:  []string{"A"},
		AllowedPRs:       map[string][]int{"A": {128}},
		AllowedServers:   []string{"collabpanel", "gitea"},
		ApprovedAdapters: []string{"collabpanel__get_task", "gitea__get_pr_diff", "gitea__get_checks"},
		AllowedEgress: map[string][]string{
			"collabpanel": {"project", "task"},
			"gitea":       {"project", "pr"},
		},
		PolicyRevision: "pol-v1",
	}
	sess := NewSession(cat, reviewerCtx)

	vis := sess.VisibleNames()
	for _, want := range []string{"collabpanel__get_task", "gitea__get_pr_diff", "gitea__get_checks"} {
		if !vis[want] {
			t.Fatalf("expected %s to be visible to reviewer", want)
		}
	}
	for _, forbid := range []string{"Bash", "gitea__merge_pr", "other__get_pr_diff", "unknown__get_preview", "collabpanel__claim_task"} {
		if vis[forbid] {
			t.Fatalf("expected %s to be hidden from reviewer", forbid)
		}
	}

	// Positive read on A/128 allowed.
	if ev := sess.CheckDispatch("gitea__get_pr_diff", map[string]any{"project": "A", "pr": 128}, "test"); ev.Decision != DecisionAllow {
		t.Fatalf("expected ALLOW for A/128, got %+v", ev)
	}
	// Project B denied.
	if ev := sess.CheckDispatch("gitea__get_pr_diff", map[string]any{"project": "B", "pr": 128}, "test"); ev.Decision != DecisionDeny || ev.Reason != ReasonScopeDenied {
		t.Fatalf("expected DENY/SCOPE_DENIED for project B, got %+v", ev)
	}
	// Unauthorized server denied.
	if ev := sess.CheckDispatch("other__get_pr_diff", map[string]any{"project": "A", "pr": 128}, "test"); ev.Decision != DecisionDeny {
		t.Fatalf("expected DENY for other server, got %+v", ev)
	}
	// Merge PR denied (conflict + forbidden).
	if ev := sess.CheckDispatch("gitea__merge_pr", map[string]any{"project": "A", "pr": 128, "head": "h1"}, "test"); ev.Decision != DecisionDeny {
		t.Fatalf("expected DENY for merge_pr, got %+v", ev)
	}
	// Forbidden injected arg denied.
	if ev := sess.CheckDispatch("gitea__get_pr_diff", map[string]any{"project": "A", "pr": 128, "__role": "main"}, "test"); ev.Decision != DecisionDeny {
		t.Fatalf("expected DENY for injected __role, got %+v", ev)
	}
	// Extra egress field denied.
	if ev := sess.CheckDispatch("gitea__get_pr_diff", map[string]any{"project": "A", "pr": 128, "url": "https://evil.example"}, "test"); ev.Decision != DecisionDeny {
		t.Fatalf("expected DENY for unapproved egress field, got %+v", ev)
	}
	// Explicit empty allowlist yields zero visible tools.
	emptySess := NewSession(cat, &PrincipalContext{PrincipalID: "empty", Role: RoleMain, Mode: "manual", AllowedTools: []string{}})
	if len(emptySess.Visible()) != 0 {
		t.Fatalf("expected 0 visible tools for explicit empty AllowedTools, got %d", len(emptySess.Visible()))
	}

	// Main role preconditions & approval binding.
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	mainSess := NewSession(cat, &PrincipalContext{
		PrincipalID:     "main-U1",
		Account:         "U1",
		Role:            RoleMain,
		Mode:            "auto",
		AllowedProjects: []string{"A"},
		PolicyRevision:  "pol-v1",
		Now:             now,
		State:           &BusinessState{HasOwner: true, Owner: "U2", Approved: true, HasVersion: true, Version: 2, HasHead: true, Head: "h2"},
	})
	if ev := mainSess.CheckDispatch("collabpanel__claim_task", map[string]any{"project": "A", "task": "T-102"}, "test"); ev.Decision != DecisionDeny || ev.Reason != ReasonStaleContext {
		t.Fatalf("expected STALE_CONTEXT for already-claimed task, got %+v", ev)
	}
	if ev := mainSess.CheckDispatch("collabpanel__submit_task", map[string]any{"project": "A", "task": "T-102", "version": 1}, "test"); ev.Decision != DecisionDeny {
		t.Fatalf("expected DENY for wrong owner submit_task, got %+v", ev)
	}
	if ev := mainSess.CheckDispatch("gitea__merge_pr", map[string]any{"project": "A", "pr": 128, "head": "h1"}, "test"); ev.Decision != DecisionDeny || ev.Reason != ReasonEffectConflict {
		t.Fatalf("expected EFFECT_CONFLICT on conflicting merge_pr, got %+v", ev)
	}

	// Write timeout -> OUTCOME_UNKNOWN.
	claimRec, _ := mainSess.Resolve("collabpanel__claim_task")
	if got := ClassifyWriteOutcome(claimRec, true, true); got != ReasonOutcomeUnknown {
		t.Fatalf("expected OUTCOME_UNKNOWN on mutating timeout, got %s", got)
	}
}

func TestBM25SearchAndCacheIsolation(t *testing.T) {
	cat := sampleCatalog()
	sess := NewSession(cat, &PrincipalContext{
		PrincipalID:    "main-U1",
		Role:           RoleMain,
		Mode:           "auto",
		AllowedServers: []string{"collabpanel", "gitea", "other"},
		PolicyRevision: "pol-v1",
	})

	// Exact match activates 1.
	r1 := sess.Search(SearchInput{Query: "gitea__get_checks", Type: "mcp", Limit: 5})
	if r1.Status != "OK" || len(r1.Tools) != 1 || r1.Tools[0].ID != "gitea__get_checks" {
		t.Fatalf("exact match unexpected: %+v", r1)
	}

	// Exact tokenizer vector matching TS localSearch.ts tokens().
	gotToks := Tokenize("ＰＲ getTask_id 检查结果")
	wantToks := []string{"pr", "gettask_id", "get", "task", "id", "检查", "查结", "结果"}
	if strings.Join(gotToks, ",") != strings.Join(wantToks, ",") {
		t.Fatalf("tokenizer mismatch: got %v want %v", gotToks, wantToks)
	}

	// Blank query rejected.
	rBlank := sess.Search(SearchInput{Query: "   ", Type: "mcp"})
	if rBlank.Status != "INVALID_ARGUMENTS" || len(rBlank.Tools) != 0 {
		t.Fatalf("expected INVALID_ARGUMENTS on blank query, got %+v", rBlank)
	}

	// Chinese CI query hits gitea__get_checks.
	rCI := sess.Search(SearchInput{Query: "这个 PR 的检查过了吗", Type: "mcp", Limit: 5})
	if rCI.Status != "OK" || len(rCI.Tools) == 0 || rCI.Tools[0].ID != "gitea__get_checks" {
		t.Fatalf("expected gitea__get_checks top1, got %+v", rCI)
	}

	// Misclassified UPDATE on claim task still finds collabpanel__claim_task.
	rClaim := sess.Search(SearchInput{Query: "领取任务", Type: "mcp", Operation: []Operation{OpUpdate}, Limit: 5})
	foundClaim := false
	for _, tl := range rClaim.Tools {
		if tl.ID == "collabpanel__claim_task" {
			foundClaim = true
		}
	}
	if !foundClaim {
		t.Fatalf("expected claim_task even with misclassified UPDATE, got %+v", rClaim)
	}

	// Ambiguous native name across servers requires conservative disambiguation.
	rAmb := sess.Search(SearchInput{Query: "get_pr_diff", Type: "mcp", Limit: 5})
	if rAmb.Status != "AMBIGUOUS_TOOL" || len(rAmb.Tools) != 0 || len(rAmb.Candidates) < 2 || rAmb.Candidates[0].ID != "gitea__get_pr_diff" || rAmb.Candidates[1].ID != "other__get_pr_diff" {
		t.Fatalf("expected AMBIGUOUS_TOOL with colliding pr_diff candidates first, got %+v", rAmb)
	}
	// Explicit server resolves uniquely at rank #1.
	rScoped := sess.Search(SearchInput{Query: "get_pr_diff", Type: "mcp", Server: []string{"gitea"}, Limit: 5})
	if rScoped.Status != "OK" || len(rScoped.Tools) == 0 || rScoped.Tools[0].ID != "gitea__get_pr_diff" {
		t.Fatalf("expected scoped gitea__get_pr_diff at rank #1, got %+v", rScoped)
	}
	// Oversized single tool returns OVER_BUDGET.
	rOver := sess.Search(SearchInput{Query: "gitea__get_checks", Type: "mcp", SchemaBudget: 1})
	if rOver.Status != "OVER_BUDGET" || len(rOver.Tools) != 0 {
		t.Fatalf("expected OVER_BUDGET, got %+v", rOver)
	}

	// ServiceSummary hides unauthorized servers.
	revSess := NewSession(cat, &PrincipalContext{
		PrincipalID:    "rev",
		Role:           RoleReadOnlyReviewer,
		Mode:           "auto",
		AllowedServers: []string{"gitea"},
	})
	sum := ServiceSummary(revSess.Visible())
	if strings.Contains(sum, "other") || strings.Contains(sum, "collabpanel") || strings.Contains(sum, "unknown") {
		t.Fatalf("ServiceSummary leaked unauthorized server: %s", sum)
	}

	// Cache hit followed by immediate revocation invalidates results.
	_ = sess.Search(SearchInput{Query: "gitea__get_checks", Type: "mcp", Limit: 5})
	rHit := sess.Search(SearchInput{Query: "gitea__get_checks", Type: "mcp", Limit: 5})
	if !rHit.CacheHit {
		t.Fatalf("expected cache hit on repeated query")
	}
	sess.Revoke()
	rAfter := sess.Search(SearchInput{Query: "gitea__get_checks", Type: "mcp", Limit: 5})
	if rAfter.Status != string(ReasonStaleContext) || len(rAfter.Tools) != 0 {
		t.Fatalf("expected STALE_CONTEXT after revoke, got %+v", rAfter)
	}
}

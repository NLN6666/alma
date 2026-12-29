package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/nodebridge"
	"github.com/yetone/alma/server-go/internal/toolapproval"
	"github.com/yetone/alma/server-go/internal/toolpolicy"
)

func TestBuildTurnToolPolicyProductionAssembly(t *testing.T) {
	t.Setenv("ALMA_TOOL_APPROVAL","ask")
	s := &Server{}
	ctx := context.Background()

	// 1. Auto mode without s.Approvals: core read-only allowed, unknown MCP fails closed.
	autoInit := []string{"Read", "ToolSearch", "Write", "Bash"}
	pAuto := &nodebridge.TurnPrepareResponse{
		TurnID:             "turn-auto",
		ThreadID:           "thread-A",
		InitialActiveTools: &autoInit,
		Tools: []nodebridge.TurnTool{
			{Name: "Read", Description: "Read file contents", InputSchema: json.RawMessage(`{"type":"object"}`)},
			{Name: "ToolSearch", Description: "Search tools", InputSchema: json.RawMessage(`{"type":"object"}`)},
			{Name: "Write", Description: "Write file", InputSchema: json.RawMessage(`{"type":"object"}`)},
			{Name: "Bash", Description: "Run shell", InputSchema: json.RawMessage(`{"type":"object"}`)},
			{Name: "gitea__get_checks", Description: "get checks", MCP: &nodebridge.TurnMCPTool{Server: "gitea", Tool: "get_checks"}, InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
	}
	sessAuto := s.buildTurnToolPolicy(ctx, pAuto, nil)
	if sessAuto == nil || !sessAuto.LocalMode() {
		t.Fatal("expected production buildTurnToolPolicy to return non-nil local-mode session")
	}
	if ev := sessAuto.CheckDispatch("Read", map[string]any{}, "prod"); ev.Decision != toolpolicy.DecisionAllow {
		t.Fatalf("expected Read ALLOWED via trusted builtin Effect, got %+v", ev)
	}
	if ev := sessAuto.CheckDispatch("ToolSearch", map[string]any{"query": "check"}, "prod"); ev.Decision != toolpolicy.DecisionAllow {
		t.Fatalf("expected ToolSearch ALLOWED via trusted builtin Effect, got %+v", ev)
	}
	if ev := sessAuto.CheckDispatch("gitea__get_checks", map[string]any{"project": "A", "pr": 128}, "prod"); ev.Decision != toolpolicy.DecisionDeny || ev.Reason != toolpolicy.ReasonEffectUnknown {
		t.Fatalf("expected unknown MCP denied as EFFECT_UNKNOWN without Approvals, got %+v", ev)
	}
	if ev := sessAuto.CheckDispatch("gitea__get_checks", map[string]any{"project": "A", "pr": 128, "__role": "admin"}, "prod"); ev.Decision != toolpolicy.DecisionDeny {
		t.Fatalf("expected forbidden injected arg denied, got %+v", ev)
	}

	// 2. B1: With real s.Approvals wired, unknown MCP and mutating core tools return ASK
	// and execute only when real toolapproval.Dispatcher approves.
	sApproved := &Server{Approvals: &toolapproval.Dispatcher{}}
	sessApp := sApproved.buildTurnToolPolicy(ctx, pAuto, nil)
	if ev := sessApp.CheckDispatch("Write", map[string]any{"path": "a.txt"}, "prod"); ev.Decision != toolpolicy.DecisionAsk {
		t.Fatalf("expected Write -> ASK when Approvals wired, got %+v", ev)
	}
	if ev := sessApp.CheckDispatch("Bash", map[string]any{"command": "echo ok"}, "prod"); ev.Decision != toolpolicy.DecisionAsk {
		t.Fatalf("expected Bash -> ASK when Approvals wired, got %+v", ev)
	}
	if ev := sessApp.CheckDispatch("gitea__get_checks", map[string]any{"project": "A", "pr": 128}, "prod"); ev.Decision != toolpolicy.DecisionAsk {
		t.Fatalf("expected unknown MCP -> ASK when Approvals wired, got %+v", ev)
	}
	// With no listener attached to Dispatcher, Approve fails closed (denied).
	if sessApp.Approve("Write", map[string]any{"path": "a.txt"}) {
		t.Fatal("expected real Dispatcher with no listener to deny approval")
	}

	// 3. Manual allowlist & explicit empty.
	manualInit := []string{"Read"}
	pManual := &nodebridge.TurnPrepareResponse{TurnID: "turn-manual", ThreadID: "thread-M", InitialActiveTools: &manualInit, Tools: pAuto.Tools}
	sessManual := s.buildTurnToolPolicy(ctx, pManual, nil)
	if vis := sessManual.VisibleNames(); vis["gitea__get_checks"] || !vis["Read"] {
		t.Fatalf("expected manual allowlist to hide gitea__get_checks, got %+v", vis)
	}
	emptyInit := []string{}
	pEmpty := &nodebridge.TurnPrepareResponse{TurnID: "turn-empty", ThreadID: "thread-E", InitialActiveTools: &emptyInit, Tools: pAuto.Tools}
	if len(s.buildTurnToolPolicy(ctx, pEmpty, nil).Visible()) != 0 {
		t.Fatal("expected 0 visible tools for explicit empty list")
	}

	// 4. B3: Real host revocation (without calling sess.Revoke() directly!) blocks immediately even with Seq unchanged.
	sRev := &Server{}
	pRev := &nodebridge.TurnPrepareResponse{TurnID: "turn-rev", ThreadID: "thread-R1", InitialActiveTools: &autoInit, Tools: pAuto.Tools}
	pOther := &nodebridge.TurnPrepareResponse{TurnID: "turn-other", ThreadID: "thread-R2", InitialActiveTools: &autoInit, Tools: pAuto.Tools}
	sessR1 := sRev.buildTurnToolPolicy(ctx, pRev, nil)
	sessR2 := sRev.buildTurnToolPolicy(ctx, pOther, nil)
	if r := sessR1.Revalidate(); r != toolpolicy.ReasonOK {
		t.Fatalf("expected OK before host revocation, got %s", r)
	}
	sRev.RevokeTurnPolicy("thread-R1", "")
	if r := sessR1.Revalidate(); r != toolpolicy.ReasonStaleContext {
		t.Fatalf("expected STALE_CONTEXT after host revocation (even with Seq unchanged), got %s", r)
	}
	// Other thread unaffected.
	if r := sessR2.Revalidate(); r != toolpolicy.ReasonOK {
		t.Fatalf("expected thread-R2 unaffected, got %s", r)
	}

	// Expiry check.
	pctxB := *sessR2.Principal()
	pctxB.ExpiresAt = time.Now().Add(-time.Second)
	sessR2.SetPrincipal(&pctxB)
	if ev := sessR2.CheckDispatch("Read", map[string]any{}, "prod"); ev.Decision != toolpolicy.DecisionDeny || ev.Reason != toolpolicy.ReasonStaleContext {
		t.Fatalf("expected STALE_CONTEXT after expiry, got %+v", ev)
	}

	// 5. B4: Cross-turn UncertainWriteStore isolation & persistence.
	sWrite := &Server{}
	sessT1 := sWrite.buildTurnToolPolicy(ctx, &nodebridge.TurnPrepareResponse{TurnID: "t1", ThreadID: "th-1", InitialActiveTools: &autoInit, Tools: pAuto.Tools}, nil)
	sessT2 := sWrite.buildTurnToolPolicy(ctx, &nodebridge.TurnPrepareResponse{TurnID: "t2", ThreadID: "th-1", InitialActiveTools: &autoInit, Tools: pAuto.Tools}, nil)
	sessOtherPrincipal := sWrite.buildTurnToolPolicy(ctx, &nodebridge.TurnPrepareResponse{TurnID: "t3", ThreadID: "th-2", InitialActiveTools: &autoInit, Tools: pAuto.Tools}, nil)
	sessT1.MarkWriteUncertain("collabpanel__claim_task", map[string]any{"project": "A", "task": "T-102"})
	if !sessT2.IsWriteUncertain("collabpanel__claim_task", map[string]any{"project": "A", "task": "T-102"}) {
		t.Fatal("expected uncertain write to survive across turns for same principal")
	}
	if sessOtherPrincipal.IsWriteUncertain("collabpanel__claim_task", map[string]any{"project": "A", "task": "T-102"}) {
		t.Fatal("expected uncertain write to be isolated across principals")
	}
	sessT2.ClearWriteUncertain("collabpanel__claim_task", map[string]any{"project": "A", "task": "T-102"})
	if sessT2.IsWriteUncertain("collabpanel__claim_task", map[string]any{"project": "A", "task": "T-102"}) {
		t.Fatal("expected uncertain write cleared after readback")
	}

	// 6. B5: Rollback flags keep authorization active; production CheckStageGate fails closed.
	t.Setenv("ALMA_MCP_SEARCH", "legacy")
	sessLegacy := s.buildTurnToolPolicy(ctx, pManual, nil)
	if sessLegacy == nil || sessLegacy.LocalMode() {
		t.Fatal("expected ALMA_MCP_SEARCH=legacy to keep policy non-nil with LocalMode=false")
	}
	t.Setenv("ALMA_MCP_POLICY", "off")
	sessOff := s.buildTurnToolPolicy(ctx, pManual, nil)
	if sessOff == nil || sessOff.LocalMode() {
		t.Fatal("expected ALMA_MCP_POLICY=off to keep authorization active (never nil)")
	}
	if err := s.CheckStageGate("P4", filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("expected CheckStageGate(P4) to fail closed on missing G1 evidence")
	}
	badPath := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(badPath, []byte(`{"version":"wrong"}`), 0o644)
	if err := s.CheckStageGate("Advisor", badPath); err == nil {
		t.Fatal("expected CheckStageGate(Advisor) to fail closed on invalid G1 evidence")
	}
}

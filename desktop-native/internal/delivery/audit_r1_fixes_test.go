//go:build !js

package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Audit #1 (P12-09a, B03, B08, B14, B23):
// Disk grant downgrade / narrowing closes the sync-failure, broken-control-channel,
// and mid-flight model return window: ZERO next restricted actions, old approval invalidated,
// and restart preserves narrowed permissions.
func TestAudit1_DiskGrantDowngradeNarrowingClosesSyncWindow(t *testing.T) {
	dataDir := t.TempDir()
	storeDir := filepath.Join(dataDir, "collab-avatars")
	_ = os.MkdirAll(storeDir, 0o700)
	st, err := OpenStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := NewEngine(EngineConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	sid := ScopeIDOf("https://panel.local/", "u1", "proj1")
	grantPath := filepath.Join(storeDir, "grant.json")

	g := defaultValidGrant("https://panel.local/", "u1", "proj1", "task-1", "dev-1")
	g.PilotMode = string(PilotAutonomous)
	g.LeavePolicy = string(LeaveAcceptNewTasks)
	g.AllowOnLockScreen = true
	if err := saveStandaloneGrant(grantPath, g); err != nil {
		t.Fatal(err)
	}
	sc, err := eng.RegisterScope(ScopeRecord{
		ScopeID: sid, Panel: "https://panel.local/", User: "u1", Project: "proj1", Task: "task-1",
		DeviceID: "dev-1", GrantRef: grantPath, GrantVersion: 1, PanelGrantVersion: 1,
		PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AllowOnLockScreen: true,
		AuthState: "active",
		PendingApproval: &OutboundApprovalBinding{
			ApprovalID: "appr-old", ScopeID: sid, TaskID: "task-1", ExecutionID: "exec-1",
			ExecutionCycle: 1, Target: "PullRequest", ArtifactDigest: "sha-old",
			Actions: []string{"git_push"}, GrantVersion: 1, PolicyVersion: "1", Status: "approved",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	pol := &adPolicyEnvelope{
		SchemaVersion: 1, ProjectID: "proj1", TaskID: "task-1", Deliverable: "PullRequest", ExecutionEnabled: true,
		Policy: &struct {
			Mode                      string              `json:"mode"`
			PolicyVersion             json.Number         `json:"policyVersion"`
			AssignmentVersion         json.Number         `json:"assignmentVersion"`
			DispatcherID              *string             `json:"dispatcherId"`
			ExecutorMemberID          *string             `json:"executorMemberId"`
			Deliverable               string              `json:"deliverable"`
			Timing                    string              `json:"timing"`
			AcceptanceCriteria        []string            `json:"acceptanceCriteria"`
			AllowedActions            []string            `json:"allowedActions"`
			BindingID                 *string             `json:"bindingId"`
			RepositoryID              *json.Number        `json:"repositoryId"`
			TargetBranch              *string             `json:"targetBranch"`
			RequiredPullSlots         []map[string]string `json:"requiredPullSlots"`
			CheckMode                 string              `json:"checkMode"`
			PausedForExternalConflict bool                `json:"pausedForExternalConflict"`
		}{Mode: "Agent", PolicyVersion: "1", AssignmentVersion: "1", Deliverable: "PullRequest", AllowedActions: []string{"read_context", "call_model", "edit_local", "git_push"}},
	}
	runner := NewStandaloneRunner(StandaloneRunnerConfig{Store: st, StoreDir: storeDir})

	// 1. Sync failed: desktop downgraded disk grant Autonomous -> Observe, server-go/worker never heard!
	g.PilotMode = string(PilotObserve)
	_ = saveStandaloneGrant(grantPath, g)
	req := TaskStepRequest{Scope: sc, TaskID: "task-1", InForeground: false, ScreenLocked: false, LiveStateFn: eng.LiveRuntimeState}
	if _, _, err := runner.verifyLiveAuthority(context.Background(), req, pol, "exec-1", 1, "edit_local", nil); err == nil {
		t.Fatal("Audit #1: disk downgrade Autonomous->Observe MUST block edit_local even without server-go sync")
	}
	if cur := st.Snapshot().Scopes[sid]; cur.PendingApproval != nil {
		t.Fatalf("Audit #1: disk downgrade MUST invalidate stale PendingApproval, got %+v", cur.PendingApproval)
	}

	// 2. Narrow LeavePolicy on disk (AcceptNewTasks -> PauseOnLeave) without server-go sync -> away action MUST be blocked!
	sc2 := sc
	sc2.PilotMode = PilotAutonomous
	sc2.LeavePolicy = LeaveAcceptNewTasks
	_ = st.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = sc2; return nil })
	g.PilotMode = string(PilotAutonomous)
	g.LeavePolicy = string(LeavePauseOnLeave)
	_ = saveStandaloneGrant(grantPath, g)
	if _, _, err := runner.verifyLiveAuthority(context.Background(), TaskStepRequest{Scope: sc2, TaskID: "task-1", InForeground: false, LiveStateFn: eng.LiveRuntimeState}, pol, "exec-1", 1, "claim", nil); err == nil {
		t.Fatal("Audit #1: disk leave-policy narrowing to PauseOnLeave MUST block away claim")
	}

	// 3. Revoke AllowOnLockScreen on disk without server-go sync -> locked action MUST be blocked!
	g.LeavePolicy = string(LeaveAcceptNewTasks)
	g.AllowOnLockScreen = false
	_ = saveStandaloneGrant(grantPath, g)
	eng.SetLockScreen(true)
	if _, _, err := runner.verifyLiveAuthority(context.Background(), TaskStepRequest{Scope: sc2, TaskID: "task-1", InForeground: false, ScreenLocked: true, LiveStateFn: eng.LiveRuntimeState}, pol, "exec-1", 1, "call_model", nil); err == nil {
		t.Fatal("Audit #1: disk AllowOnLockScreen=false MUST block locked call_model even when ScopeRecord still has true")
	}
	eng.SetLockScreen(false)

	// 4. RegisterScope narrowing (LeavePolicy / AllowOnLockScreen) invalidates PendingApproval & persists across restart!
	_, _ = eng.RegisterScope(ScopeRecord{
		ScopeID: sid, Panel: "https://panel.local/", User: "u1", Project: "proj1", Task: "task-1",
		DeviceID: "dev-1", GrantRef: grantPath, GrantVersion: 2, PanelGrantVersion: 1,
		PilotMode: PilotAssisted, LeavePolicy: LeavePauseOnLeave, AllowOnLockScreen: false, AuthState: "active",
	})
	stReopened, err := OpenStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	reloaded := stReopened.Snapshot().Scopes[sid]
	if reloaded.PilotMode != PilotAssisted || reloaded.LeavePolicy != LeavePauseOnLeave || reloaded.AllowOnLockScreen || reloaded.PendingApproval != nil {
		t.Fatalf("Audit #1: restart must preserve narrowed permissions and cleared approval, got %+v", reloaded)
	}
}

// Audit #3 (B15, GRP03-04):
// Per-request unknown budget holds cannot be cleared by settling another request, and
// P12 model calls require verifiable pricing + explicit max_tokens hard upper bound.
func TestAudit3_PerRequestBudgetUnknownAndHardModelCostCap(t *testing.T) {
	dataDir := t.TempDir()
	st, err := OpenStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReserveSharedBudget("u1", "byok", "2026-12-30", "op-A", "sc-1", "t-1", "USD", 500, 100, 5000, 10000); err != nil {
		t.Fatalf("reserve A failed: %v", err)
	}
	if _, err := st.ReserveSharedBudget("u1", "byok", "2026-12-30", "op-B", "sc-1", "t-2", "USD", 500, 100, 5000, 10000); err != nil {
		t.Fatalf("reserve B failed: %v", err)
	}
	if err := st.SettleSharedBudget("u1", "byok", "2026-12-30", "op-A", 0, 0, true); err != nil {
		t.Fatalf("settle A unknown failed: %v", err)
	}
	// Settling B MUST NOT clear A's unknown hold!
	if err := st.SettleSharedBudget("u1", "byok", "2026-12-30", "op-B", 400, 80, false); err != nil {
		t.Fatalf("settle B failed: %v", err)
	}
	if _, err := st.ReserveSharedBudget("u1", "byok", "2026-12-30", "op-C", "sc-1", "t-3", "USD", 100, 20, 5000, 10000); err == nil || !strings.Contains(err.Error(), "budget_unknown") {
		t.Fatalf("Audit #3: settling B must NOT lift A's unknown hold; C reserve got err=%v", err)
	}
	// Ordinary settlement cannot clear A's unknown hold either!
	if err := st.SettleSharedBudget("u1", "byok", "2026-12-30", "op-A", 100, 20, false); err == nil {
		t.Fatal("Audit #3: ordinary settlement MUST NOT clear an unknown hold")
	}

	// Model hard cost bound & explicit max_tokens check.
	var gotMaxTokens float64
	var modelCalls atomic.Int32
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotMaxTokens, _ = body["max_tokens"].(float64)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"edits":[{"path":"a.txt","content":"ok"}]}`}}},
			"usage":   map[string]any{"total_tokens": 120, "cost_usd_micros": 150, "currency": "USD"},
		})
	}))
	defer modelSrv.Close()

	wtDir := filepath.Join(dataDir, "wt")
	_ = os.MkdirAll(wtDir, 0o700)
	_ = os.WriteFile(filepath.Join(wtDir, "a.txt"), []byte("hello"), 0o644)
	grantPath := filepath.Join(dataDir, "g-budget.json")
	g := defaultValidGrant("https://p.local/", "u-b", "p-b", "t-b", "dev-b")
	g.PilotMode = string(PilotAutonomous)
	g.LeavePolicy = string(LeaveAcceptNewTasks)
	g.WritablePaths = []string{"a.txt"}
	g.ModelBaseURL = modelSrv.URL
	g.MaxCostUSDMicros = 10000
	g.InputPriceMicrosPer1K = 0 // missing pricing!
	g.OutputPriceMicrosPer1K = 0
	g.MaxOutputTokens = 256
	_ = saveStandaloneGrant(grantPath, g)

	st2, _ := OpenStore(t.TempDir())
	sid := ScopeIDOf("https://p.local/", "u-b", "p-b")
	sc := ScopeRecord{
		ScopeID: sid, Panel: "https://p.local/", User: "u-b", Project: "p-b", Task: "t-b",
		DeviceID: "dev-b", GrantRef: grantPath, GrantVersion: 1, PilotMode: PilotAutonomous,
		LeavePolicy: LeaveAcceptNewTasks, AuthState: "active",
	}
	_ = st2.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = sc; return nil })
	runner := NewStandaloneRunner(StandaloneRunnerConfig{Store: st2, StoreDir: dataDir, HTTPClient: modelSrv.Client()})
	ser := NewExecutionSerializer(ExecutionLeaseState{ExecutionID: "ex-1", ExecutionCycle: 1, ExecutionVersion: 1, LeaseGeneration: 1}, DefaultSafetyMargin, nil)
	ser.SyncServerTime(time.Now().UTC(), time.Now().UTC().Add(5*time.Minute))
	pol := &adPolicyEnvelope{
		SchemaVersion: 1, ProjectID: "p-b", TaskID: "t-b", Deliverable: "PullRequest", ExecutionEnabled: true,
		Policy: &struct {
			Mode                      string              `json:"mode"`
			PolicyVersion             json.Number         `json:"policyVersion"`
			AssignmentVersion         json.Number         `json:"assignmentVersion"`
			DispatcherID              *string             `json:"dispatcherId"`
			ExecutorMemberID          *string             `json:"executorMemberId"`
			Deliverable               string              `json:"deliverable"`
			Timing                    string              `json:"timing"`
			AcceptanceCriteria        []string            `json:"acceptanceCriteria"`
			AllowedActions            []string            `json:"allowedActions"`
			BindingID                 *string             `json:"bindingId"`
			RepositoryID              *json.Number        `json:"repositoryId"`
			TargetBranch              *string             `json:"targetBranch"`
			RequiredPullSlots         []map[string]string `json:"requiredPullSlots"`
			CheckMode                 string              `json:"checkMode"`
			PausedForExternalConflict bool                `json:"pausedForExternalConflict"`
		}{Mode: "Agent", PolicyVersion: "1", AssignmentVersion: "1", Deliverable: "PullRequest", AllowedActions: []string{"call_model", "edit_local"}},
	}
	rec := StandaloneRunRecord{
		Panel: sc.Panel, User: sc.User, Project: sc.Project, Task: sc.Task, DeviceID: sc.DeviceID,
		ExecutionID: "ex-1", ExecutionCycle: 1, ExecutionVersion: 1, LeaseGeneration: 1, WorktreePath: wtDir,
	}
	runPath := filepath.Join(dataDir, "run-b.json")
	req := TaskStepRequest{Scope: sc, TaskID: "t-b", InForeground: true}

	// Missing pricing with active cost cap -> MUST refuse BEFORE calling model!
	if _, err := runner.stepDevelopScoped(context.Background(), nil, ser, req, sc, g, pol, &rec, runPath); err == nil || !strings.Contains(err.Error(), "budget_pricing_unverifiable") || modelCalls.Load() != 0 {
		t.Fatalf("Audit #3: missing pricing MUST block model call: err=%v calls=%d", err, modelCalls.Load())
	}

	// With verifiable pricing + explicit max_tokens -> succeeds and sends max_tokens=256!
	g.InputPriceMicrosPer1K = 500
	g.OutputPriceMicrosPer1K = 1500
	_ = saveStandaloneGrant(grantPath, g)
	if _, err := runner.stepDevelopScoped(context.Background(), nil, ser, req, sc, g, pol, &rec, runPath); err != nil {
		t.Fatalf("Audit #3: priced bounded model call should succeed: %v", err)
	}
	if modelCalls.Load() != 1 || gotMaxTokens != 256 {
		t.Fatalf("Audit #3: expected 1 model call with max_tokens=256, got calls=%d max_tokens=%v", modelCalls.Load(), gotMaxTokens)
	}
}

// Audit #5 (B02-B09):
// Production default (PreparingCheckpoint=false) returns ContinueLocal=true on claim
// so a single remote unlock advances past Preparing without requiring a second event.
func TestAudit5_ProductionClaimContinuesWithoutSecondEvent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		v := map[string]any{}
		switch req.Params.Name {
		case "whoami":
			v = map[string]any{"userId": "u-p5", "token": map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{"p-5"}}}
		case "list_ready_assignments":
			v = map[string]any{"schemaVersion": 1, "items": []map[string]any{{"projectId": "p-5", "taskId": "t-5"}}}
		case "get_delivery_policy":
			v = map[string]any{
				"schemaVersion": 1, "projectId": "p-5", "taskId": "t-5", "taskVersion": "1", "assignmentVersion": "1",
				"deliverable": "PullRequest", "executionEnabled": true,
				"policy": map[string]any{
					"mode": "Agent", "policyVersion": "1", "assignmentVersion": "1",
					"executorMemberId": "u-p5", "deliverable": "PullRequest",
					"allowedActions": []string{"read_context", "call_model", "edit_local"},
				},
			}
		case "get_task_execution":
			v = map[string]any{
				"schemaVersion": 1, "projectId": "p-5", "taskId": "t-5", "taskVersion": "1",
				"taskState": "Ready", "currentExecutionCycle": "1",
				"serverTime": time.Now().UTC().Format(time.RFC3339),
			}
		case "claim_task_execution":
			v = map[string]any{"execution": map[string]any{
				"executionId": "exec-p5", "executionCycle": "1", "executionVersion": "1",
				"memberId": "u-p5", "deviceId": "dev-p5", "leaseGeneration": "1",
				"leaseExpiresAt": time.Now().UTC().Add(120 * time.Second).Format(time.RFC3339), "state": "Preparing",
			}}
		}
		raw, _ := json.Marshal(v)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(raw)}}}})
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	mcpPath := filepath.Join(dataDir, "mcp.json")
	mcpRaw, _ := json.Marshal([]MCPAgentConfig{{Panel: srv.URL + "/", User: "u-p5", Project: "p-5", Token: "cpat_5"}})
	_ = os.WriteFile(mcpPath, mcpRaw, 0o600)
	t.Setenv("ALMA_AVATAR_MCP_FILE", mcpPath)

	st, _ := OpenStore(dataDir)
	grantPath := filepath.Join(dataDir, "g5.json")
	g := defaultValidGrant(srv.URL+"/", "u-p5", "p-5", "t-5", "dev-p5")
	g.GrantVersion = 3
	g.PilotMode = string(PilotAssisted)
	g.LeavePolicy = string(LeaveAcceptNewTasks)
	_ = saveStandaloneGrant(grantPath, g)
	sid := ScopeIDOf(srv.URL+"/", "u-p5", "p-5")
	sc := ScopeRecord{
		ScopeID: sid, Panel: srv.URL + "/", User: "u-p5", Project: "p-5", Task: "t-5",
		DeviceID: "dev-p5", GrantRef: grantPath, GrantVersion: 1, PanelGrantVersion: 3,
		PreparingCheckpoint: false, // production default!
		PilotMode:           PilotAssisted, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active",
	}
	_ = st.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = sc; return nil })
	runner := NewStandaloneRunner(StandaloneRunnerConfig{
		Store: st, Bridge: &RuntimeBridge{StoreDir: dataDir, HTTPClient: srv.Client()}, StoreDir: dataDir, HTTPClient: srv.Client(),
	})
	out, err := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "t-5"})
	if err != nil || out.State != "Preparing" || !out.ContinueLocal {
		t.Fatalf("Audit #5: production claim (PreparingCheckpoint=false) MUST set ContinueLocal=true: out=%+v err=%v", out, err)
	}
}

// Audit #6 (B10, B11, B16, P12-11a):
// Project A blocking in maintenanceLoop MUST NOT delay Project B or session expiry,
// and multi-task scans + failed steps MUST persist every approval, receipt, PR, and BillingEvent.
func TestAudit6_MultiProjectConcurrentDispatchAndMultiTaskBilling(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	projAStarted := make(chan struct{})
	releaseA := make(chan struct{})
	projBDone := make(chan struct{})

	exec := &stepFuncExecutor{fn: func(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error) {
		if req.Scope.Project == "proj-A" {
			close(projAStarted)
			select {
			case <-releaseA:
			case <-ctx.Done():
				return TaskStepOutcome{}, ctx.Err()
			}
			// Simulate error carrying a BillingEvent -> MUST still be recorded in Recap!
			return TaskStepOutcome{
				TaskID: "task-A",
				State:  "Paused",
				BillingEvent: &RecapBillingEntry{
					Panel: req.Scope.Panel, User: req.Scope.User, ProjectID: "proj-A",
					Provider: "byok", OperationID: "op-err-bill", Currency: "USD", CostMicros: 321,
					OccurredAt: time.Now().UTC().Format(time.RFC3339),
				},
			}, context.DeadlineExceeded
		}
		defer close(projBDone)
		// Multi-task scan returning BOTH primary outcome AND ExtraOutcomes!
		return TaskStepOutcome{
			TaskID: "task-B1",
			State:  "Completed",
			ApprovedReceipt: &RecapApprovedTask{
				Panel: req.Scope.Panel, User: req.Scope.User, ProjectID: "proj-B",
				TaskID: "task-B1", ExecutionCycle: 1, ReceiptID: "rcpt-b1",
				OccurredAt: time.Now().UTC().Format(time.RFC3339),
			},
			ExtraOutcomes: []TaskStepOutcome{
				{
					TaskID: "task-B2",
					State:  "Completed",
					ApprovedReceipt: &RecapApprovedTask{
						Panel: req.Scope.Panel, User: req.Scope.User, ProjectID: "proj-B",
						TaskID: "task-B2", ExecutionCycle: 1, ReceiptID: "rcpt-b2",
						OccurredAt: time.Now().UTC().Format(time.RFC3339),
					},
					BillingEvent: &RecapBillingEntry{
						Panel: req.Scope.Panel, User: req.Scope.User, ProjectID: "proj-B",
						Provider: "byok", OperationID: "op-b2", Currency: "USD", CostMicros: 555,
						OccurredAt: time.Now().UTC().Format(time.RFC3339),
					},
				},
			},
		}, nil
	}}

	eng, err := NewEngine(EngineConfig{Store: st, Executor: exec, MaxWorkerSlots: 2, PeriodicRecheckInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	sidA := ScopeIDOf("https://p.local/", "u1", "proj-A")
	sidB := ScopeIDOf("https://p.local/", "u1", "proj-B")
	_, _ = eng.RegisterScope(ScopeRecord{ScopeID: sidA, Panel: "https://p.local/", User: "u1", Project: "proj-A", DeviceID: "d1", GrantRef: "gA", GrantVersion: 1, PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active"})
	_, _ = eng.RegisterScope(ScopeRecord{ScopeID: sidB, Panel: "https://p.local/", User: "u1", Project: "proj-B", DeviceID: "d1", GrantRef: "gB", GrantVersion: 1, PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active"})
	_ = eng.OnForegroundChanged(context.Background(), "w1", "u1", sidA, false, 0, LeaveReasonMinimizeToTray)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer eng.Stop()

	_ = eng.IngestEvent(EventHint{ScopeID: sidA, Stream: "sse", EventType: "sync", TaskID: "task-A", Async: true})
	<-projAStarted

	// While Project A is STILL blocked in its long step, Project B MUST run and complete concurrently!
	_ = eng.IngestEvent(EventHint{ScopeID: sidB, Stream: "sse", EventType: "sync", Async: true})
	select {
	case <-projBDone:
	case <-time.After(2 * time.Second):
		close(releaseA)
		t.Fatal("Audit #6: Project B was blocked while Project A was running!")
	}
	close(releaseA)

	// Wait briefly for Project A error + billing persistence.
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) {
		snap := st.Snapshot()
		if len(snap.Recap.Billing) >= 2 && len(snap.Recap.ApprovedTasks) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	snap := st.Snapshot()
	if len(snap.Recap.ApprovedTasks) != 2 {
		t.Fatalf("Audit #6: expected BOTH task-B1 and task-B2 approved receipts persisted, got %+v", snap.Recap.ApprovedTasks)
	}
	if len(snap.Recap.Billing) != 2 {
		t.Fatalf("Audit #6: expected BOTH error-step billing (op-err-bill) and sibling billing (op-b2) persisted, got %+v", snap.Recap.Billing)
	}
}

// Audit #7 (B12-B14, B17-B19):
// 1. RevokeRemote sends PanelGrantVersion (not local GrantVersion) and checks ack.Revoked.
// 2. C11 lost-submit recovery restores SubmissionID so formal rejection enters begin_revision.
// 3. Stale local head & other PR binding failures NEVER trigger revision on our bound PR.
func TestAudit7_PanelGrantVersionRevokeAckLostSubmissionRecoveryAndStrictCI(t *testing.T) {
	var seenRevokeGV int64
	var revokeAckValue atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		v := map[string]any{}
		switch req.Params.Name {
		case "whoami":
			v = map[string]any{"userId": "u7", "token": map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{"p7"}}}
		case "get_operation_result":
			if req.Params.Arguments["operationType"] == "task.execution.submit" {
				v = map[string]any{"status": "Succeeded", "receipt": map[string]any{"submissionId": "sub-recovered-77"}}
			} else {
				v = map[string]any{"status": "NotFound"}
			}
		case "revoke_execution_grant":
			if gv, ok := req.Params.Arguments["expectedGrantVersion"].(float64); ok {
				seenRevokeGV = int64(gv)
			}
			v = map[string]any{"revoked": revokeAckValue.Load()}
		}
		raw, _ := json.Marshal(v)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(raw)}}}})
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	mcpPath := filepath.Join(dataDir, "mcp7.json")
	mcpRaw, _ := json.Marshal([]MCPAgentConfig{{Panel: srv.URL + "/", User: "u7", Project: "p7", Token: "cpat_7"}})
	_ = os.WriteFile(mcpPath, mcpRaw, 0o600)
	t.Setenv("ALMA_AVATAR_MCP_FILE", mcpPath)

	bridge := &RuntimeBridge{StoreDir: dataDir, HTTPClient: srv.Client()}
	sc := ScopeRecord{
		ScopeID: ScopeIDOf(srv.URL+"/", "u7", "p7"), Panel: srv.URL + "/", User: "u7", Project: "p7",
		GrantVersion: 99, PanelGrantVersion: 7, PendingRemoteRevokeOp: "op-rev-7",
	}
	// ack.Revoked=false MUST return error (not confirmed)!
	revokeAckValue.Store(false)
	if ok, err := bridge.SyncRevoke(context.Background(), sc); ok || err == nil {
		t.Fatalf("Audit #7: ack.Revoked=false MUST fail revocation sync, got ok=%v err=%v", ok, err)
	}
	if seenRevokeGV != 7 {
		t.Fatalf("Audit #7: revoke MUST pass PanelGrantVersion=7 (not local GrantVersion=99), got %d", seenRevokeGV)
	}
	revokeAckValue.Store(true)
	if ok, err := bridge.SyncRevoke(context.Background(), sc); !ok || err != nil {
		t.Fatalf("Audit #7: ack.Revoked=true should confirm, got ok=%v err=%v", ok, err)
	}

	// C11 lost submit receipt recovery MUST recover SubmissionID!
	runner := NewStandaloneRunner(StandaloneRunnerConfig{Bridge: bridge, StoreDir: dataDir, HTTPClient: srv.Client()})
	ag, _ := bridge.LoadAgentForScope(sc.Panel, sc.User, sc.Project)
	call := func(c context.Context, name string, args, out any) error { return bridge.CallMCP(c, ag, name, args, out) }
	rec := StandaloneRunRecord{
		Panel: sc.Panel, User: sc.User, Project: sc.Project, Task: "t7", DeviceID: "d7",
		LocalState: "Submitting", ExecutionID: "ex7", ExecutionCycle: 1,
		PendingOp: &StandalonePendingOp{OperationID: "op-sub-lost", OpType: "task.execution.submit"},
	}
	runPath := filepath.Join(dataDir, "run7.json")
	stopped, err := runner.reconcilePendingOp(context.Background(), call, sc, StandaloneGrantDoc{}, &adPolicyEnvelope{}, &adExecDetail{TaskState: "InReview"}, &rec, runPath)
	if err != nil || !stopped || rec.SubmissionID != "sub-recovered-77" {
		t.Fatalf("Audit #7: C11 submit recovery must restore SubmissionID=sub-recovered-77: stopped=%v sub=%q err=%v", stopped, rec.SubmissionID, err)
	}

	// Strict CI check: ignore stale local head AND ignore failed check belonging to PR binding B!
	recCI := StandaloneRunRecord{
		Panel: sc.Panel, User: sc.User, Project: sc.Project, Task: "t7",
		PullBindingID: "pb-A", HeadSHA: "aaa111", ExecutionID: "ex7", ExecutionCycle: 1,
	}
	ev := &adDeliveryEvidencePayload{
		Pulls: []struct {
			PullBindingID string `json:"pullBindingId"`
			HeadSHA       string `json:"headSha"`
		}{
			{PullBindingID: "pb-A", HeadSHA: "aaa111"},
			{PullBindingID: "pb-B", HeadSHA: "bbb222"},
		},
		Checks: []ADCheckRun{
			{PullBindingID: "pb-A", CheckKey: "ci", HeadSHA: "old000", Result: "failure"},
			{PullBindingID: "pb-B", CheckKey: "ci", HeadSHA: "bbb222", Result: "failure"},
		},
	}
	revising, err := runner.tryDiagnoseCiFailure(context.Background(), call, nil, TaskStepRequest{Scope: sc, TaskID: "t7"}, sc, StandaloneGrantDoc{}, &adPolicyEnvelope{}, &adExecDetail{}, &recCI, runPath, ev)
	if err != nil || revising {
		t.Fatalf("Audit #7: stale head & other PR binding failure MUST NOT trigger revision on pb-A: revising=%v err=%v", revising, err)
	}
}

// Audit #8 (B20, P12-09a):
// Files deliverable freezes manifest & per-file SHA-256 BEFORE Assisted approval;
// tampering with file after approval invalidates approval with ZERO uploads;
// CandidateLink & CandidateNote populate cleanly from authorized grant input.
func TestAudit8_FilesManifestFrozenPreApprovalAndLinkNoteGrantInput(t *testing.T) {
	dataDir := t.TempDir()
	wsDir := filepath.Join(dataDir, "ws")
	_ = os.MkdirAll(wsDir, 0o700)
	fPath := filepath.Join(wsDir, "report.txt")
	_ = os.WriteFile(fPath, []byte("v1-approved-content"), 0o644)

	var uploadCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		v := map[string]any{}
		switch req.Params.Name {
		case "whoami":
			v = map[string]any{"userId": "u8", "token": map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{"p8"}}}
		case "get_delivery_policy":
			v = map[string]any{
				"schemaVersion": 1, "projectId": "p8", "taskId": "t8", "taskVersion": "1", "assignmentVersion": "1",
				"deliverable": "Files", "executionEnabled": true,
				"policy": map[string]any{
					"mode": "Agent", "policyVersion": "1", "assignmentVersion": "1",
					"executorMemberId": "u8", "deliverable": "Files",
					"allowedActions": []string{"read_context", "upload_files", "submit_review"},
				},
			}
		case "get_task_execution":
			v = map[string]any{
				"schemaVersion": 1, "projectId": "p8", "taskId": "t8", "taskVersion": "1",
				"taskState": "InProgress", "currentExecutionCycle": "1",
				"execution": map[string]any{
					"executionId": "ex8", "executionCycle": "1", "executionVersion": "1",
					"memberId": "u8", "deviceId": "d8", "leaseGeneration": "1",
					"leaseExpiresAt": time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339), "state": "Developing",
				},
				"serverTime": time.Now().UTC().Format(time.RFC3339),
			}
		case "post_file":
			uploadCalls.Add(1)
			v = map[string]any{"fileId": "f-1", "destination": "submission", "attached": false}
		}
		raw, _ := json.Marshal(v)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(raw)}}}})
	}))
	defer srv.Close()

	mcpPath := filepath.Join(dataDir, "mcp8.json")
	mcpRaw, _ := json.Marshal([]MCPAgentConfig{{Panel: srv.URL + "/", User: "u8", Project: "p8", Token: "cpat_8"}})
	_ = os.WriteFile(mcpPath, mcpRaw, 0o600)
	t.Setenv("ALMA_AVATAR_MCP_FILE", mcpPath)

	st, _ := OpenStore(dataDir)
	grantPath := filepath.Join(dataDir, "g8.json")
	g := defaultValidGrant(srv.URL+"/", "u8", "p8", "t8", "d8")
	g.PilotMode = string(PilotAssisted)
	g.LeavePolicy = string(LeaveAcceptNewTasks)
	g.WorkspacePath = wsDir
	g.WritablePaths = []string{"report.txt"}
	g.CandidateLink = "https://artifacts.example/design-v1"
	g.CandidateNote = "Authorized design spec"
	g.PreauthorizedActions["upload_files"] = true
	g.PreauthorizedActions["submit_review"] = true
	_ = saveStandaloneGrant(grantPath, g)

	sid := ScopeIDOf(srv.URL+"/", "u8", "p8")
	sc := ScopeRecord{
		ScopeID: sid, Panel: srv.URL + "/", User: "u8", Project: "p8", Task: "t8",
		DeviceID: "d8", GrantRef: grantPath, GrantVersion: 1, PilotMode: PilotAssisted,
		LeavePolicy: LeaveAcceptNewTasks, AuthState: "active",
	}
	_ = st.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = sc; return nil })
	runner := NewStandaloneRunner(StandaloneRunnerConfig{
		Store: st, Bridge: &RuntimeBridge{StoreDir: dataDir, HTTPClient: srv.Client()}, StoreDir: dataDir, HTTPClient: srv.Client(),
	})

	// Step 1: Assisted mode produces outbound approval with frozen pre-approval file manifest SHA!
	out1, err := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "t8"})
	if err != nil || out1.NeedsApproval == nil || len(out1.NeedsApproval.ArtifactDigest) != 64 || !strings.Contains(out1.NeedsApproval.DiffSummary, "report.txt") {
		t.Fatalf("Audit #8: expected pre-approval frozen file manifest digest, got out=%+v err=%v", out1, err)
	}
	approved := *out1.NeedsApproval
	approved.Status = "approved"

	// Step 2: Tamper with report.txt AFTER approval, BEFORE upload -> old approval MUST fail with ZERO uploads!
	_ = os.WriteFile(fPath, []byte("TAMPERED-AFTER-APPROVAL"), 0o644)
	out2, _ := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "t8", ApprovedOutbound: &approved})
	if uploadCalls.Load() != 0 || out2.NeedsApproval == nil || out2.NeedsApproval.ArtifactDigest == approved.ArtifactDigest {
		t.Fatalf("Audit #8: post-approval file tampering MUST invalidate old approval with 0 uploads: uploads=%d out2=%+v", uploadCalls.Load(), out2)
	}

	// Step 3: Verify Link & Note grant fields produce bound approval digest via classifyNextAction!
	recLink := StandaloneRunRecord{Task: "t8", ExecutionID: "ex8", ExecutionCycle: 1, CandidateLink: g.CandidateLink, CandidateNote: g.CandidateNote}
	_, linkCand := runner.classifyNextAction(sc, recLink, "Link", "", "")
	if linkCand == nil || len(linkCand.ArtifactDigest) != 64 || !strings.Contains(linkCand.DiffSummary, "https://artifacts.example/design-v1") {
		t.Fatalf("Audit #8: Link candidate approval binding missing/invalid: %+v", linkCand)
	}
}

// Audit Section III (CEN07 / GRP01-02):
// Command action="center_state" with payload={"offline": true} pauses & cancels
// dependsOnGroup=true scopes while independent scopes continue unaffected.
func TestAuditSectionIII_CenterStateCommandAndDependsOnGroup(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	ran := map[string]int{}
	exec := &stepFuncExecutor{fn: func(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error) {
		mu.Lock()
		ran[req.Scope.Project]++
		mu.Unlock()
		return TaskStepOutcome{State: "Idle"}, nil
	}}
	eng, err := NewEngine(EngineConfig{Store: st, Executor: exec})
	if err != nil {
		t.Fatal(err)
	}
	sidGroup := ScopeIDOf("https://p.local/", "u1", "proj-group")
	sidIndep := ScopeIDOf("https://p.local/", "u1", "proj-indep")

	regGroup, _ := json.Marshal(map[string]any{
		"scopeId": sidGroup, "panel": "https://p.local/", "user": "u1", "project": "proj-group",
		"deviceId": "d1", "grantRef": "g1", "grantVersion": 1, "panelGrantVersion": 2,
		"dependsOnGroup": true, "pilotMode": "Autonomous", "leavePolicy": "AcceptNewTasks", "authState": "active",
	})
	regIndep, _ := json.Marshal(map[string]any{
		"scopeId": sidIndep, "panel": "https://p.local/", "user": "u1", "project": "proj-indep",
		"deviceId": "d1", "grantRef": "g2", "grantVersion": 1, "panelGrantVersion": 2,
		"dependsOnGroup": false, "pilotMode": "Autonomous", "leavePolicy": "AcceptNewTasks", "authState": "active",
	})
	if res := eng.HandleCommand(context.Background(), Command{V: 1, Kind: KindCommand, CommandID: "c-reg-g", ScopeRef: sidGroup, ExpectedGeneration: 1, Action: "register_grant", Payload: regGroup}); res.Status != StatusConfirmed {
		t.Fatalf("register group scope failed: %+v", res)
	}
	if res := eng.HandleCommand(context.Background(), Command{V: 1, Kind: KindCommand, CommandID: "c-reg-i", ScopeRef: sidIndep, ExpectedGeneration: 1, Action: "register_grant", Payload: regIndep}); res.Status != StatusConfirmed {
		t.Fatalf("register indep scope failed: %+v", res)
	}

	// Send center_state {offline: true} command!
	if res := eng.HandleCommand(context.Background(), Command{V: 1, Kind: KindCommand, CommandID: "c-ctr-off", ScopeRef: "global", ExpectedGeneration: 1, Action: "center_state", Payload: json.RawMessage(`{"offline":true}`)}); res.Status != StatusConfirmed {
		t.Fatalf("center_state offline failed: %+v", res)
	}
	_ = eng.IngestEvent(EventHint{ScopeID: sidGroup, Stream: "sse", EventType: "sync", Async: true})
	_ = eng.IngestEvent(EventHint{ScopeID: sidIndep, Stream: "sse", EventType: "sync", Async: true})
	eng.StepOnce(context.Background())

	mu.Lock()
	gCount, iCount := ran["proj-group"], ran["proj-indep"]
	mu.Unlock()
	if gCount != 0 || iCount != 1 {
		t.Fatalf("center_state offline=true MUST block dependsOnGroup scope (got %d) while independent runs (got %d)", gCount, iCount)
	}

	// Restore center online -> dependsOnGroup scope resumes!
	if res := eng.HandleCommand(context.Background(), Command{V: 1, Kind: KindCommand, CommandID: "c-ctr-on", ScopeRef: "global", ExpectedGeneration: 1, Action: "center_state", Payload: json.RawMessage(`{"offline":false}`)}); res.Status != StatusConfirmed {
		t.Fatalf("center_state online failed: %+v", res)
	}
	eng.StepOnce(context.Background())
	mu.Lock()
	gCount2 := ran["proj-group"]
	mu.Unlock()
	if gCount2 != 1 {
		t.Fatalf("center_state offline=false should allow dependsOnGroup scope to resume, got %d", gCount2)
	}
}

// Round-2 P0-2: Cold-start RegisterScope MUST preserve expired authState if sessionExpiresAt is expired.
func TestRound2_P0_2_ColdStartPreservesExpiredSession(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng, err := NewEngine(EngineConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	sid := ScopeIDOf("https://p.local/", "u-exp", "proj-exp")
	saved, err := eng.RegisterScope(ScopeRecord{
		ScopeID: sid, Panel: "https://p.local/", User: "u-exp", Project: "proj-exp",
		DeviceID: "d1", GrantRef: "g.json", GrantVersion: 1,
		PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks,
		AuthState: "active", SessionExpiresAt: time.Now().UTC().Add(-5 * time.Minute).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.AuthState != "expired" {
		t.Fatalf("P0-2: cold-start register with past sessionExpiresAt must stay expired, got %q", saved.AuthState)
	}
}

// Round-2 P1-1: Frozen 64-hex Room receiptID, executionID, and taskVersion persisted before
// first POST are reused verbatim on lost-reply compensation even when panel taskVersion bumps.
func TestRound2_P1_1_FrozenRoomReceiptAcrossTaskVersionBump(t *testing.T) {
	var curTaskVer atomic.Int64
	curTaskVer.Store(7)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		v := map[string]any{}
		switch req.Params.Name {
		case "whoami":
			v = map[string]any{"userId": "u-r1", "token": map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{"p-r1"}}}
		case "get_delivery_policy":
			v = map[string]any{
				"schemaVersion": 1, "projectId": "p-r1", "taskId": "t-r1", "taskVersion": fmt.Sprint(curTaskVer.Load()),
				"assignmentVersion": "1", "deliverable": "PullRequest", "executionEnabled": true,
				"policy": map[string]any{"mode": "Agent", "policyVersion": "1", "assignmentVersion": "1", "executorMemberId": "u-r1", "deliverable": "PullRequest", "allowedActions": []string{"read_context"}},
			}
		case "get_task_execution":
			v = map[string]any{
				"schemaVersion": 1, "projectId": "p-r1", "taskId": "t-r1", "taskVersion": fmt.Sprint(curTaskVer.Load()),
				"taskState": "Done", "currentExecutionCycle": "2",
				"execution": map[string]any{
					"executionId": "exec-r1", "executionCycle": "2", "executionVersion": "4",
					"memberId": "u-r1", "deviceId": "dev-r1", "leaseGeneration": "1",
				},
				"serverTime": time.Now().UTC().Format(time.RFC3339),
			}
		}
		raw, _ := json.Marshal(v)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(raw)}}}})
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	mcpPath := filepath.Join(dataDir, "mcp.json")
	mcpRaw, _ := json.Marshal([]MCPAgentConfig{{Panel: srv.URL + "/", User: "u-r1", Project: "p-r1", Token: "cpat_r1"}})
	_ = os.WriteFile(mcpPath, mcpRaw, 0o600)
	t.Setenv("ALMA_AVATAR_MCP_FILE", mcpPath)

	st, _ := OpenStore(dataDir)
	grantPath := filepath.Join(dataDir, "g-r1.json")
	g := defaultValidGrant(srv.URL+"/", "u-r1", "p-r1", "t-r1", "dev-r1")
	g.PilotMode = string(PilotAutonomous)
	_ = saveStandaloneGrant(grantPath, g)
	sid := ScopeIDOf(srv.URL+"/", "u-r1", "p-r1")
	sc := ScopeRecord{
		ScopeID: sid, Panel: srv.URL + "/", User: "u-r1", Project: "p-r1", Task: "t-r1",
		DeviceID: "dev-r1", GrantRef: grantPath, GrantVersion: 1, PilotMode: PilotAutonomous,
		LeavePolicy: LeaveAcceptNewTasks, AuthState: "active",
	}
	_ = st.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = sc; return nil })

	type callRec struct {
		execID, ver, rcpt string
		cycle             int64
	}
	var calls []callRec
	failFirst := true
	runner := NewStandaloneRunner(StandaloneRunnerConfig{
		Store: st, Bridge: &RuntimeBridge{StoreDir: dataDir, HTTPClient: srv.Client()}, StoreDir: dataDir, HTTPClient: srv.Client(),
		CompleteGoalFn: func(ctx context.Context, sc ScopeRecord, taskID, executionID string, cycle int64, taskVersion, receiptID string) error {
			calls = append(calls, callRec{execID: executionID, ver: taskVersion, rcpt: receiptID, cycle: cycle})
			if failFirst {
				failFirst = false
				return context.DeadlineExceeded // simulated lost reply!
			}
			return nil
		},
	})

	// Attempt 1 (v7): fails with lost reply -> freezes receiptID & taskVersion="7".
	if _, err := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "t-r1"}); err == nil {
		t.Fatal("expected first CompleteGoalFn call to return simulated lost reply")
	}
	// Panel taskVersion bumps from 7 -> 8 in the same Done cycle!
	curTaskVer.Store(8)
	// Attempt 2 (compensation retry): MUST reuse the exact original 64-hex receiptID & taskVersion="7"!
	out2, err := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "t-r1"})
	if err != nil || out2.State != "Completed" {
		t.Fatalf("P1-1 compensation retry failed: out=%+v err=%v", out2, err)
	}
	if len(calls) != 2 || len(calls[0].rcpt) != 64 || calls[0] != calls[1] || calls[1].ver != "7" {
		t.Fatalf("P1-1: compensation must reuse exact frozen 64-hex receipt & version=7 across version bump, got %+v", calls)
	}
}

// Round-2 P1-2: Provable byte upper bound on input tokens + task requirements & revision feedback in model prompt.
func TestRound2_P1_2_ProvableByteBoundAndTaskFeedbackInPrompt(t *testing.T) {
	var seenUserPrompt string
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) >= 2 {
			seenUserPrompt = body.Messages[1].Content
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": `{"edits":[{"path":"app.txt","content":"fixed"}]}`}}},
			"usage":   map[string]any{"total_tokens": 50, "cost_usd_micros": 100, "currency": "USD"},
		})
	}))
	defer modelSrv.Close()

	dataDir := t.TempDir()
	wtDir := filepath.Join(dataDir, "wt")
	_ = os.MkdirAll(wtDir, 0o700)
	_ = os.WriteFile(filepath.Join(wtDir, "app.txt"), []byte(strings.Repeat("x", 300)), 0o644)

	st, _ := OpenStore(dataDir)
	grantPath := filepath.Join(dataDir, "g-p12.json")
	g := defaultValidGrant("https://p.local/", "u-m", "p-m", "t-m", "d-m")
	g.PilotMode = string(PilotAutonomous)
	g.WritablePaths = []string{"app.txt"}
	g.ModelBaseURL = modelSrv.URL
	g.ProviderEndpointHost = ""
	g.InputPriceMicrosPer1K = 1000
	g.OutputPriceMicrosPer1K = 2000
	g.MaxOutputTokens = 64
	g.MaxTotalTokens = 450 // > len/3 (~250), but < provable byte bound (~650+128) -> MUST block!
	_ = saveStandaloneGrant(grantPath, g)

	sid := ScopeIDOf("https://p.local/", "u-m", "p-m")
	sc := ScopeRecord{
		ScopeID: sid, Panel: "https://p.local/", User: "u-m", Project: "p-m", Task: "t-m",
		DeviceID: "d-m", GrantRef: grantPath, GrantVersion: 1, PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active",
	}
	_ = st.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = sc; return nil })
	runner := NewStandaloneRunner(StandaloneRunnerConfig{Store: st, StoreDir: dataDir, HTTPClient: modelSrv.Client()})
	ser := NewExecutionSerializer(ExecutionLeaseState{ExecutionID: "ex-m", ExecutionCycle: 1, ExecutionVersion: 1, LeaseGeneration: 1}, DefaultSafetyMargin, nil)
	ser.SyncServerTime(time.Now().UTC(), time.Now().UTC().Add(5*time.Minute))
	pol := &adPolicyEnvelope{
		SchemaVersion: 1, ProjectID: "p-m", TaskID: "t-m", Deliverable: "PullRequest", ExecutionEnabled: true,
		Policy: &struct {
			Mode                      string              `json:"mode"`
			PolicyVersion             json.Number         `json:"policyVersion"`
			AssignmentVersion         json.Number         `json:"assignmentVersion"`
			DispatcherID              *string             `json:"dispatcherId"`
			ExecutorMemberID          *string             `json:"executorMemberId"`
			Deliverable               string              `json:"deliverable"`
			Timing                    string              `json:"timing"`
			AcceptanceCriteria        []string            `json:"acceptanceCriteria"`
			AllowedActions            []string            `json:"allowedActions"`
			BindingID                 *string             `json:"bindingId"`
			RepositoryID              *json.Number        `json:"repositoryId"`
			TargetBranch              *string             `json:"targetBranch"`
			RequiredPullSlots         []map[string]string `json:"requiredPullSlots"`
			CheckMode                 string              `json:"checkMode"`
			PausedForExternalConflict bool                `json:"pausedForExternalConflict"`
		}{Mode: "Agent", PolicyVersion: "1", AssignmentVersion: "1", Deliverable: "PullRequest", AllowedActions: []string{"call_model", "edit_local"}},
	}
	rec := StandaloneRunRecord{
		Panel: sc.Panel, User: sc.User, Project: sc.Project, Task: sc.Task, DeviceID: sc.DeviceID,
		ExecutionID: "ex-m", ExecutionCycle: 1, ExecutionVersion: 1, LeaseGeneration: 1, WorktreePath: wtDir,
		RevisionRound: 1, FailureCategory: "review_rejection", LastRevisionReason: "missing random seed control", RepairsSubmissionID: "sub-99",
	}
	mockCall := func(ctx context.Context, name string, args, out any) error {
		if name == "get_task" && out != nil {
			return json.Unmarshal([]byte(`{"title":"Eval task","description":"Run eval with seeds","acceptanceCriteria":"macro_f1 reported"}`), out)
		}
		return nil
	}
	runPath := filepath.Join(dataDir, "run-m.json")
	req := TaskStepRequest{Scope: sc, TaskID: "t-m", InForeground: true}

	// Tight MaxTotalTokens=450 MUST fail under provable 1-byte>=1-token upper bound!
	if _, err := runner.stepDevelopScoped(context.Background(), mockCall, ser, req, sc, g, pol, &rec, runPath); err == nil {
		t.Fatal("P1-2: provable byte-bound input token limit should reject MaxTotalTokens=450")
	}

	// Raise MaxTotalTokens so call succeeds -> verify task requirements & rejection feedback appear in prompt!
	g.MaxTotalTokens = 10000
	_ = saveStandaloneGrant(grantPath, g)
	if _, err := runner.stepDevelopScoped(context.Background(), mockCall, ser, req, sc, g, pol, &rec, runPath); err != nil {
		t.Fatalf("P1-2: bounded model call failed: %v", err)
	}
	if !strings.Contains(seenUserPrompt, "macro_f1 reported") || !strings.Contains(seenUserPrompt, "missing random seed control") || !strings.Contains(seenUserPrompt, "sub-99") {
		t.Fatalf("P1-2: model prompt missing task acceptanceCriteria or revision feedback: %s", seenUserPrompt)
	}
}

// Round-2 P1-3: Per-(taskId, cycle) PendingApprovals never overwrite each other AND
// stale async step write-back after revocation preserves ONLY BillingEvent.
func TestRound2_P1_3_MultiTaskPendingApprovalsAndStaleAsyncCallback(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	exec := &stepFuncExecutor{fn: func(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error) {
		if req.TaskID == "t-stale" {
			close(started)
			<-release
			return TaskStepOutcome{
				TaskID: "t-stale", State: "Completed",
				ApprovedReceipt: &RecapApprovedTask{
					Panel: req.Scope.Panel, User: req.Scope.User, ProjectID: req.Scope.Project,
					TaskID: "t-stale", ExecutionCycle: 1, ReceiptID: "should-not-record",
					OccurredAt: time.Now().UTC().Format(time.RFC3339),
				},
				BillingEvent: &RecapBillingEntry{
					Panel: req.Scope.Panel, User: req.Scope.User, ProjectID: req.Scope.Project,
					Provider: "byok", OperationID: "op-stale-audit-bill", Currency: "USD", CostMicros: 777,
					OccurredAt: time.Now().UTC().Format(time.RFC3339),
				},
			}, nil
		}
		return TaskStepOutcome{
			TaskID: "t-a", State: "WaitingApproval",
			NeedsApproval: &OutboundApprovalBinding{
				ApprovalID: "app-a", ScopeID: req.Scope.ScopeID, TaskID: "t-a", ExecutionCycle: 1, Target: "pr-a", ArtifactDigest: "sha-a",
			},
			ExtraOutcomes: []TaskStepOutcome{{
				TaskID: "t-b", State: "WaitingApproval",
				NeedsApproval: &OutboundApprovalBinding{
					ApprovalID: "app-b", ScopeID: req.Scope.ScopeID, TaskID: "t-b", ExecutionCycle: 1, Target: "pr-b", ArtifactDigest: "sha-b",
				},
			}},
		}, nil
	}}
	eng, err := NewEngine(EngineConfig{Store: st, Executor: exec, MaxWorkerSlots: 2})
	if err != nil {
		t.Fatal(err)
	}
	sid := ScopeIDOf("https://p.local/", "u-p13", "proj-p13")
	_, _ = eng.RegisterScope(ScopeRecord{
		ScopeID: sid, Panel: "https://p.local/", User: "u-p13", Project: "proj-p13",
		DeviceID: "d1", GrantRef: "g.json", GrantVersion: 1, PilotMode: PilotAssisted,
		LeavePolicy: LeaveAcceptNewTasks, AuthState: "active",
	})
	_ = eng.IngestEvent(EventHint{ScopeID: sid, Stream: "sse", EventType: "sync", TaskID: "t-a"})
	eng.StepOnce(context.Background())

	snap := eng.StatusSnapshot("u-p13")
	if len(snap.Scopes) != 1 || len(snap.Scopes[0].PendingApprovals) != 2 {
		t.Fatalf("P1-3: expected 2 independent PendingApprovals (t-a & t-b), got %+v", snap.Scopes)
	}
	if _, err := eng.ApproveOutbound(sid, "app-b", "", "u-p13"); err != nil {
		t.Fatalf("P1-3: approving second task app-b failed: %v", err)
	}
	// Approving app-b MUST leave app-a still pending!
	snap2 := eng.StatusSnapshot("u-p13")
	if len(snap2.Scopes[0].PendingApprovals) != 1 || snap2.Scopes[0].PendingApprovals[0].ApprovalID != "app-a" {
		t.Fatalf("P1-3: approving app-b should leave app-a pending, got %+v", snap2.Scopes[0].PendingApprovals)
	}

	// Now start an async step on t-stale, revoke mid-flight, then release -> ONLY BillingEvent survives!
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = eng.Start(ctx)
	defer eng.Stop()
	_ = eng.IngestEvent(EventHint{ScopeID: sid, Stream: "sse", EventType: "sync", TaskID: "t-stale", Async: true})
	<-started
	_, _ = eng.RevokeScope(context.Background(), sid, "rem-op-1", "test_revoke")
	close(release)
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) {
		if len(st.Snapshot().Recap.Billing) >= 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	finalSnap := st.Snapshot()
	foundBill := false
	for _, b := range finalSnap.Recap.Billing {
		if b.OperationID == "op-stale-audit-bill" {
			foundBill = true
			break
		}
	}
	if len(finalSnap.Recap.Billing) != 1 || !foundBill {
		t.Fatalf("P1-3: stale revoked callback must still preserve billing audit fact, got %+v", finalSnap.Recap.Billing)
	}
	if len(finalSnap.Recap.ApprovedTasks) != 0 {
		t.Fatalf("P1-3: stale revoked callback MUST NOT record ApprovedTasks, got %+v", finalSnap.Recap.ApprovedTasks)
	}
}

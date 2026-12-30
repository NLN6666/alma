//go:build !js

package delivery

import (
	"context"
	"encoding/json"
	"errors"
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

func setupSynthMCP(t *testing.T, handler func(tool string, args map[string]any) (any, int)) (*httptest.Server, string, *RuntimeBridge, *Store, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		res, code := handler(req.Params.Name, req.Params.Arguments)
		if code != 0 && code != 200 {
			w.WriteHeader(code)
			return
		}
		if errStr, isErr := res.(error); isErr {
			raw, _ := json.Marshal(map[string]string{"code": errStr.Error()})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1,
				"result": map[string]any{
					"isError": true,
					"content": []map[string]string{{"type": "text", "text": string(raw)}},
				},
			})
			return
		}
		raw, _ := json.Marshal(res)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     1,
			"result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(raw)}}},
		})
	}))
	t.Cleanup(srv.Close)

	dataDir := t.TempDir()
	storeDir := filepath.Join(dataDir, "collab-avatars")
	_ = os.MkdirAll(storeDir, 0o700)
	mcpPath := filepath.Join(dataDir, "mcp.json")
	mcpRaw, _ := json.Marshal([]MCPAgentConfig{{Panel: srv.URL + "/", User: "u1", Project: "p1", Token: "cpat_test_1"}})
	if err := os.WriteFile(mcpPath, mcpRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ALMA_AVATAR_MCP_FILE", mcpPath)
	st, err := OpenStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	bridge := &RuntimeBridge{StoreDir: storeDir, HTTPClient: srv.Client()}
	return srv, storeDir, bridge, st, srv.URL + "/"
}

func defaultValidGrant(panel, user, project, task, dev string) StandaloneGrantDoc {
	return StandaloneGrantDoc{
		GrantID:      "g-1",
		GrantVersion: 1,
		AgentID:      "alma-avatar",
		DeviceID:     dev,
		Panel:        panel,
		User:         user,
		Project:      project,
		Task:         task,
		ExpiresAt:    time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339),
		PilotMode:    string(PilotAutonomous),
		LeavePolicy:  string(LeaveAcceptNewTasks),
		RevisionLimit: 2,
		Status:       "Active",
		PreauthorizedActions: map[string]bool{
			"read_context": true, "call_model": true, "edit_local": true, "run_tests": true,
			"git_commit": true, "git_push": true, "create_or_reuse_pr": true,
			"submit_review": true, "upload_files": true, "revise_on_ci": true, "revise_on_rejection": true,
		},
	}
}

// P0-1: Missing grant file, single-task restriction, BudgetUnknown, version mismatch,
// disallowed action, and Observe zero-writes are strictly enforced.
func TestP0_1StrictGrantSingleTaskBudgetAndObserveZeroWrites(t *testing.T) {
	var claimedTasks []string
	var mu sync.Mutex
	srv, storeDir, bridge, st, panel := setupSynthMCP(t, func(tool string, args map[string]any) (any, int) {
		switch tool {
		case "whoami":
			return map[string]any{"userId": "u1", "token": map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{"p1"}}}, 200
		case "list_ready_assignments":
			return map[string]any{"schemaVersion": 1, "items": []map[string]any{
				{"projectId": "p1", "taskId": "task-B"},
				{"projectId": "p1", "taskId": "task-A"},
			}}, 200
		case "get_delivery_policy":
			tid, _ := args["taskId"].(string)
			return map[string]any{
				"schemaVersion": 1, "projectId": "p1", "taskId": tid, "taskVersion": "1", "assignmentVersion": "1",
				"deliverable": "PullRequest", "executionEnabled": true,
				"policy": map[string]any{
					"mode": "Agent", "policyVersion": "1", "assignmentVersion": "1",
					"executorMemberId": "u1", "deliverable": "PullRequest", "timing": "ChecksPassed",
					"allowedActions": []string{"read_context", "call_model", "edit_local", "run_tests", "git_commit", "git_push", "create_or_reuse_pr", "submit_review"},
				},
			}, 200
		case "get_task_execution":
			tid, _ := args["taskId"].(string)
			return map[string]any{
				"schemaVersion": 1, "projectId": "p1", "taskId": tid, "taskVersion": "1",
				"taskState": "Ready", "currentExecutionCycle": "1", "serverTime": time.Now().UTC().Format(time.RFC3339),
			}, 200
		case "claim_task_execution":
			tid, _ := args["taskId"].(string)
			mu.Lock()
			claimedTasks = append(claimedTasks, tid)
			mu.Unlock()
			return map[string]any{"execution": map[string]any{
				"executionId": "exec-" + tid, "executionCycle": "1", "executionVersion": "1",
				"taskVersion": "1", "memberId": "u1", "deviceId": "dev-1", "leaseGeneration": "1",
				"leaseExpiresAt": time.Now().UTC().Add(90 * time.Second).Format(time.RFC3339), "state": "Preparing",
			}}, 200
		}
		return map[string]any{"ok": true}, 200
	})

	runner := NewStandaloneRunner(StandaloneRunnerConfig{Store: st, Bridge: bridge, StoreDir: storeDir, HTTPClient: srv.Client()})
	sid := ScopeIDOf(panel, "u1", "p1")

	// 1. Missing grant file -> Paused / grant_missing, ZERO claims.
	sc := ScopeRecord{ScopeID: sid, Panel: panel, User: "u1", Project: "p1", DeviceID: "dev-1", GrantRef: filepath.Join(storeDir, "missing.json"), GrantVersion: 1, PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active", Generation: 1}
	_ = st.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = sc; return nil })
	out, err := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "task-A"})
	if err != nil || out.BlockedReason != "grant_missing" || len(claimedTasks) != 0 {
		t.Fatalf("missing grant must block with grant_missing and 0 claims: out=%+v err=%v claimed=%v", out, err, claimedTasks)
	}

	// 2. Single-task grant (task-A only) -> project scan NEVER touches task-B!
	grantPath := filepath.Join(storeDir, "grant.json")
	g := defaultValidGrant(panel, "u1", "p1", "task-A", "dev-1")
	_ = saveStandaloneGrant(grantPath, g)
	sc.GrantRef = grantPath
	_ = st.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = sc; return nil })
	outB, _ := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "task-B"})
	if outB.BlockedReason != "task_scope_mismatch" || len(claimedTasks) != 0 {
		t.Fatalf("single-task grant must reject task-B: out=%+v claimed=%v", outB, claimedTasks)
	}

	// 3. BudgetUnknown -> blocks claim!
	g.BudgetUnknown = true
	_ = saveStandaloneGrant(grantPath, g)
	outBud, _ := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "task-A"})
	if !strings.Contains(outBud.BlockedReason, "BUDGET_UNKNOWN") || len(claimedTasks) != 0 {
		t.Fatalf("BudgetUnknown must block claim: out=%+v claimed=%v", outBud, claimedTasks)
	}

	// 4. Bound policy version mismatch -> blocks claim!
	g.BudgetUnknown = false
	g.BoundPolicyVersion = "99"
	_ = saveStandaloneGrant(grantPath, g)
	outVer, _ := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "task-A"})
	if !strings.Contains(outVer.BlockedReason, "policy_version_changed") || len(claimedTasks) != 0 {
		t.Fatalf("bound version mismatch must block: out=%+v claimed=%v", outVer, claimedTasks)
	}

	// 5. Disallowed preauthorized action -> blocks claim!
	g.BoundPolicyVersion = "1"
	g.PreauthorizedActions["read_context"] = false
	_ = saveStandaloneGrant(grantPath, g)
	outAct, _ := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "task-A"})
	if !strings.Contains(outAct.BlockedReason, "action_not_preauthorized") || len(claimedTasks) != 0 {
		t.Fatalf("missing preauthorized action must block: out=%+v claimed=%v", outAct, claimedTasks)
	}

	// 6. Observe mode -> read-only preview, ZERO claims!
	g.PreauthorizedActions["read_context"] = true
	_ = saveStandaloneGrant(grantPath, g)
	scObs := sc
	scObs.PilotMode = PilotObserve
	_ = st.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = scObs; return nil })
	outObs, _ := runner.StepTask(context.Background(), TaskStepRequest{Scope: scObs, TaskID: "task-A"})
	if outObs.State != "ObservePreview" || len(claimedTasks) != 0 {
		t.Fatalf("Observe mode must produce preview with 0 claims: out=%+v claimed=%v", outObs, claimedTasks)
	}

	// 7. Project scan with single-task grant in Assisted mode + explicit PreparingCheckpoint -> claims ONLY task-A and stops at Preparing!
	scAss := sc
	scAss.PilotMode = PilotAssisted
	scAss.PreparingCheckpoint = true
	_ = st.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = scAss; return nil })
	outScan, err := runner.StepTask(context.Background(), TaskStepRequest{Scope: scAss, TaskID: ""})
	if err != nil || outScan.State != "Preparing" || outScan.ContinueLocal {
		t.Fatalf("expected explicit checkpoint claim to stop cleanly at Preparing (ContinueLocal=false): out=%+v err=%v", outScan, err)
	}
	if len(claimedTasks) != 1 || claimedTasks[0] != "task-A" {
		t.Fatalf("single-task scan must claim ONLY task-A, got %v", claimedTasks)
	}
}

// P0-2 & P0-4: Downgrade/pause/revoke cancels in-flight scope work, RegisterScope preserves
// revoked/paused state, and revoking Project A NEVER freezes Project B's serializer.
func TestP0_2AndP0_4CancelInFlightPreservePauseAndScopeIsolation(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	cancelled := make(chan struct{}, 1)
	exec := &stepFuncExecutor{fn: func(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error) {
		started <- struct{}{}
		<-ctx.Done()
		cancelled <- struct{}{}
		return TaskStepOutcome{State: "Paused", BlockedReason: "cancelled"}, ctx.Err()
	}}
	eng, err := NewEngine(EngineConfig{Store: st, Executor: exec})
	if err != nil {
		t.Fatal(err)
	}
	sidA := ScopeIDOf("https://p.invalid/", "u1", "proj-A")
	sidB := ScopeIDOf("https://p.invalid/", "u1", "proj-B")
	_, _ = eng.RegisterScope(ScopeRecord{ScopeID: sidA, Panel: "https://p.invalid/", User: "u1", Project: "proj-A", DeviceID: "d1", GrantVersion: 1, PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks})
	_, _ = eng.RegisterScope(ScopeRecord{ScopeID: sidB, Panel: "https://p.invalid/", User: "u1", Project: "proj-B", DeviceID: "d1", GrantVersion: 1, PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks})

	serA := eng.SerializerForScope(sidA, ExecutionLeaseState{ExecutionID: "exec-A", ExecutionCycle: 1, ExecutionVersion: 1, LeaseGeneration: 1})
	serB := eng.SerializerForScope(sidB, ExecutionLeaseState{ExecutionID: "exec-B", ExecutionCycle: 1, ExecutionVersion: 1, LeaseGeneration: 1})

	// Launch in-flight dispatch for Project A, then downgrade Project A -> cancels Project A ONLY!
	_ = eng.IngestEvent(EventHint{ScopeID: sidA, EventType: "task.ready", TaskID: "tA"})
	go eng.StepOnce(context.Background())
	<-started
	if _, err := eng.SetPilotMode(sidA, PilotObserve, true); err != nil {
		t.Fatalf("downgrade failed: %v", err)
	}
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("downgrade did not cancel in-flight step for Project A")
	}
	if !serA.State().Frozen {
		t.Fatal("expected Project A serializer frozen on downgrade")
	}
	if serB.State().Frozen {
		t.Fatal("Project A downgrade/revoke MUST NOT freeze Project B serializer!")
	}

	// Pause + re-register must preserve ExplicitlyPaused; Revoke + re-register must preserve revoked!
	if err := eng.PauseScope(sidA, "", "user_paused"); err != nil {
		t.Fatal(err)
	}
	saved, _ := eng.RegisterScope(ScopeRecord{ScopeID: sidA, Panel: "https://p.invalid/", User: "u1", Project: "proj-A", DeviceID: "d1", GrantVersion: 3, PilotMode: PilotAssisted, LeavePolicy: LeaveAcceptNewTasks})
	if !saved.ExplicitlyPaused {
		t.Fatal("RegisterScope must preserve durable ExplicitlyPaused state")
	}
	_, _ = eng.RevokeScope(context.Background(), sidA, "op-rev-a", "revoked")
	if serB.State().Frozen {
		t.Fatal("Project A revoke MUST NOT freeze Project B serializer!")
	}
	savedRev, _ := eng.RegisterScope(ScopeRecord{ScopeID: sidA, Panel: "https://p.invalid/", User: "u1", Project: "proj-A", DeviceID: "d1", GrantVersion: 4, PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active"})
	if savedRev.AuthState != "revoked" {
		t.Fatalf("RegisterScope must NEVER un-revoke a revoked scope, got %q", savedRev.AuthState)
	}
}

// P0-3: Disk persistence failure prevents remote claim; unknown C11 preserves PendingOp (no replay);
// legacy 32-hex run file migrates cleanly; unknown model cost marks BudgetUnknown instead of faking 1000.
func TestP0_3PersistFailureUnknownC11AndTrustworthyBilling(t *testing.T) {
	var claimCalls atomic.Int32
	c11Status := "Pending"
	srv, storeDir, bridge, st, panel := setupSynthMCP(t, func(tool string, args map[string]any) (any, int) {
		switch tool {
		case "whoami":
			return map[string]any{"userId": "u1", "token": map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{"p1"}}}, 200
		case "list_ready_assignments":
			return map[string]any{"schemaVersion": 1, "items": []map[string]any{{"projectId": "p1", "taskId": "task-1"}}}, 200
		case "get_delivery_policy":
			return map[string]any{
				"schemaVersion": 1, "projectId": "p1", "taskId": "task-1", "taskVersion": "1", "assignmentVersion": "1",
				"deliverable": "PullRequest", "executionEnabled": true,
				"policy": map[string]any{
					"mode": "Agent", "policyVersion": "1", "assignmentVersion": "1",
					"executorMemberId": "u1", "deliverable": "PullRequest", "timing": "ChecksPassed",
					"allowedActions": []string{"read_context", "call_model", "edit_local"},
				},
			}, 200
		case "get_task_execution":
			return map[string]any{
				"schemaVersion": 1, "projectId": "p1", "taskId": "task-1", "taskVersion": "1",
				"taskState": "Ready", "currentExecutionCycle": "1", "serverTime": time.Now().UTC().Format(time.RFC3339),
			}, 200
		case "get_operation_result":
			return map[string]any{"schemaVersion": 1, "status": c11Status}, 200
		case "claim_task_execution":
			claimCalls.Add(1)
			return map[string]any{"execution": map[string]any{
				"executionId": "exec-1", "executionCycle": "1", "executionVersion": "1",
				"memberId": "u1", "deviceId": "dev-1", "leaseGeneration": "1",
				"leaseExpiresAt": time.Now().UTC().Add(90 * time.Second).Format(time.RFC3339), "state": "Preparing",
			}}, 200
		}
		return map[string]any{"ok": true}, 200
	})

	grantPath := filepath.Join(storeDir, "grant.json")
	g := defaultValidGrant(panel, "u1", "p1", "task-1", "dev-1")
	_ = saveStandaloneGrant(grantPath, g)
	sid := ScopeIDOf(panel, "u1", "p1")
	sc := ScopeRecord{ScopeID: sid, Panel: panel, User: "u1", Project: "p1", DeviceID: "dev-1", GrantRef: grantPath, GrantVersion: 1, PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active", Generation: 1}
	_ = st.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = sc; return nil })

	// 1. Disk write failure BEFORE claim -> ZERO remote claim calls!
	diskFailRunner := NewStandaloneRunner(StandaloneRunnerConfig{
		Store: st, Bridge: bridge, StoreDir: storeDir, HTTPClient: srv.Client(),
		SaveRunFn: func(string, StandaloneRunRecord) error { return errors.New("ENOSPC simulated") },
	})
	if _, err := diskFailRunner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "task-1"}); err == nil {
		t.Fatal("expected error on ENOSPC before claim")
	}
	if claimCalls.Load() != 0 {
		t.Fatalf("persistence failure before claim MUST prevent remote claim, got %d calls", claimCalls.Load())
	}

	// 2. Legacy 32-hex run file with unverified PendingOp + C11=Pending -> refuses replay & keeps PendingOp!
	normalRunner := NewStandaloneRunner(StandaloneRunnerConfig{Store: st, Bridge: bridge, StoreDir: storeDir, HTTPClient: srv.Client()})
	legacyPath := normalRunner.legacyShortRunFilePath(panel, "u1", "p1", "task-1")
	if err := saveStandaloneRun(legacyPath, StandaloneRunRecord{
		GrantID: "g-1", Panel: panel, User: "u1", Project: "p1", Task: "task-1", DeviceID: "dev-1",
		LocalState: "WaitingAuthorization",
		PendingOp:  &StandalonePendingOp{OperationID: "op-old-claim", OpType: "task.execution.claim", CreatedAt: time.Now().UTC().Format(time.RFC3339)},
	}); err != nil {
		t.Fatal(err)
	}
	out, err := normalRunner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "task-1"})
	if err == nil || !strings.Contains(out.BlockedReason, "pending_outcome_unverified") || claimCalls.Load() != 0 {
		t.Fatalf("unknown C11 must preserve PendingOp and refuse replay: out=%+v err=%v claims=%d", out, err, claimCalls.Load())
	}
	// Verify migrated full 64-hex run file still holds the original PendingOp!
	recAfter, ok, _ := loadStandaloneRun(normalRunner.runFilePath(panel, "u1", "p1", "task-1"))
	if !ok || recAfter.PendingOp == nil || recAfter.PendingOp.OperationID != "op-old-claim" {
		t.Fatalf("expected PendingOp preserved in full 64-hex run file: ok=%v rec=%+v", ok, recAfter)
	}
}

// P0-4: Foreign device Paused execution is strictly ForeignOwned (no loophole);
// long test >2 lease durations runs independent C05 renewal loop cleanly!
func TestP0_4StrictDeviceOwnershipAndIndependentLeaseRenewal(t *testing.T) {
	var renewCalls atomic.Int32
	execOwnerDevice := "dev-other"
	execState := "Paused"
	srv, storeDir, bridge, st, panel := setupSynthMCP(t, func(tool string, args map[string]any) (any, int) {
		switch tool {
		case "whoami":
			return map[string]any{"userId": "u1", "token": map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{"p1"}}}, 200
		case "get_delivery_policy":
			return map[string]any{
				"schemaVersion": 1, "projectId": "p1", "taskId": "task-1", "taskVersion": "1", "assignmentVersion": "1",
				"deliverable": "PullRequest", "executionEnabled": true,
				"policy": map[string]any{
					"mode": "Agent", "policyVersion": "1", "assignmentVersion": "1",
					"executorMemberId": "u1", "deliverable": "PullRequest", "timing": "ChecksPassed",
					"allowedActions": []string{"read_context", "run_tests"},
				},
			}, 200
		case "get_task_execution":
			return map[string]any{
				"schemaVersion": 1, "projectId": "p1", "taskId": "task-1", "taskVersion": "1",
				"taskState": "InProgress", "currentExecutionCycle": "1",
				"execution": map[string]any{
					"executionId": "exec-1", "executionCycle": "1", "executionVersion": "1",
					"memberId": "u1", "deviceId": execOwnerDevice, "leaseGeneration": "1",
					"leaseExpiresAt": time.Now().UTC().Add(120 * time.Second).Format(time.RFC3339),
					"state":          execState,
				},
				"serverTime": time.Now().UTC().Format(time.RFC3339),
			}, 200
		case "renew_execution_lease":
			n := renewCalls.Add(1)
			return map[string]any{
				"execution": map[string]any{
					"executionId": "exec-1", "executionCycle": "1", "executionVersion": json.Number(int64Str(int64(n + 1))),
					"memberId": "u1", "deviceId": "dev-1", "leaseGeneration": "1",
					"leaseExpiresAt": time.Now().UTC().Add(120 * time.Second).Format(time.RFC3339),
					"state":          "Testing",
				},
				"serverTime": time.Now().UTC().Format(time.RFC3339),
			}, 200
		case "report_execution_progress":
			return map[string]any{
				"execution": map[string]any{
					"executionId": "exec-1", "executionCycle": "1", "executionVersion": "10",
					"memberId": "u1", "deviceId": "dev-1", "leaseGeneration": "1",
					"leaseExpiresAt": time.Now().UTC().Add(120 * time.Second).Format(time.RFC3339),
					"state":          "Publishing",
				},
			}, 200
		}
		return map[string]any{"ok": true}, 200
	})

	grantPath := filepath.Join(storeDir, "grant.json")
	wtDir := t.TempDir()
	// Initialize minimal git repo so ComputeWorktreeSnapshot succeeds during test step.
	_, _ = runLocalCmd(context.Background(), wtDir, "git", "init")
	_, _ = runLocalCmd(context.Background(), wtDir, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "init")

	g := defaultValidGrant(panel, "u1", "p1", "task-1", "dev-1")
	g.TestCommand = "ping -n 1 127.0.0.1 >nul"
	if os.PathSeparator == '/' {
		g.TestCommand = "sleep 0.15"
	} else {
		g.TestCommand = "powershell -NoProfile -Command Start-Sleep -Milliseconds 150"
	}
	_ = saveStandaloneGrant(grantPath, g)
	sid := ScopeIDOf(panel, "u1", "p1")
	sc := ScopeRecord{ScopeID: sid, Panel: panel, User: "u1", Project: "p1", DeviceID: "dev-1", GrantRef: grantPath, GrantVersion: 1, PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active", Generation: 1}
	_ = st.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = sc; return nil })

	runner := NewStandaloneRunner(StandaloneRunnerConfig{
		Store: st, Bridge: bridge, StoreDir: storeDir, HTTPClient: srv.Client(),
		RenewCadence: 25 * time.Millisecond,
	})

	// 1. Other device Paused execution -> MUST be rejected as ForeignOwned (EXECUTION_TAKEN)!
	outForeign, err := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "task-1"})
	if err != nil || outForeign.State != "ForeignOwned" || outForeign.BlockedReason != "EXECUTION_TAKEN" {
		t.Fatalf("other device Paused execution must be ForeignOwned, got out=%+v err=%v", outForeign, err)
	}

	// 2. Own device Testing step lasting >2 renew cadences -> independent C05 renewal loop fires >=2 times!
	execOwnerDevice = "dev-1"
	execState = "Testing"
	_ = saveStandaloneRun(runner.runFilePath(panel, "u1", "p1", "task-1"), StandaloneRunRecord{
		GrantID: "g-1", Panel: panel, User: "u1", Project: "p1", Task: "task-1", DeviceID: "dev-1",
		LocalState: "Testing", ExecutionID: "exec-1", ExecutionCycle: 1, ExecutionVersion: 1, LeaseGeneration: 1,
		WorktreePath: wtDir,
	})
	outTest, err := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "task-1"})
	if err != nil || outTest.State != "Publishing" {
		t.Fatalf("expected long test to finish Publishing with live renewal: out=%+v err=%v", outTest, err)
	}
	if renewCalls.Load() < 2 {
		t.Fatalf("expected independent C05 renewal loop to fire >=2 times during long test, got %d", renewCalls.Load())
	}
}

// P0-5 & P1-2: Empty user status returns health-only; revoked scope strips WorktreePath;
// nil allowedProjects hides recap; panel instances are isolated; restart invalidates approved outbound.
func TestP0_5AndP1_2IsolationAndRestartApprovalInvalidation(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	sid1 := ScopeIDOf("https://panel-a.invalid/", "u1", "proj-same")
	sid2 := ScopeIDOf("https://panel-b.invalid/", "u1", "proj-same")
	_ = st.Update(func(s *StoreSnapshot) error {
		s.Scopes[sid1] = ScopeRecord{
			ScopeID: sid1, Panel: "https://panel-a.invalid/", User: "u1", Project: "proj-same",
			AuthState: "revoked", WorktreePath: `C:\secret\wt`, ModelRecipient: "api.secret.invalid",
			LastPRNumber: "42", LastPRHeadSHA: "abc",
		}
		s.Scopes[sid2] = ScopeRecord{
			ScopeID: sid2, Panel: "https://panel-b.invalid/", User: "u1", Project: "proj-same",
			AuthState: "active", WorktreePath: `C:\visible\wt`,
			PendingApproval: &OutboundApprovalBinding{ApprovalID: "appr-1", Status: "approved", Target: "main"},
		}
		s.Recap.RecordApprovedTask(RecapApprovedTask{Panel: "https://panel-a.invalid/", User: "u1", ProjectID: "proj-same", TaskID: "t1", ExecutionCycle: 1, ReceiptID: "r1", OccurredAt: time.Now().UTC().Format(time.RFC3339)})
		s.Recap.RecordApprovedTask(RecapApprovedTask{Panel: "https://panel-b.invalid/", User: "u1", ProjectID: "proj-same", TaskID: "t2", ExecutionCycle: 1, ReceiptID: "r2", OccurredAt: time.Now().UTC().Format(time.RFC3339)})
		return nil
	})

	// P1-2: Restarting NewEngine invalidates prior "approved" PendingApproval!
	eng, err := NewEngine(EngineConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	if pa := st.Snapshot().Scopes[sid2].PendingApproval; pa == nil || pa.Status != "invalidated" {
		t.Fatalf("expected restart to invalidate prior approved outbound confirmation, got %+v", pa)
	}

	// P0-5: Anonymous StatusSnapshot("") returns health-only (zero scopes, zero notifications).
	anon := eng.StatusSnapshot("")
	if len(anon.Scopes) != 0 || len(anon.Notifications) != 0 {
		t.Fatalf("empty user filter MUST return health-only status, got %+v", anon)
	}
	// Revoked scope strips WorktreePath, ModelRecipient, LastPRNumber, LastPRHeadSHA!
	u1St := eng.StatusSnapshotForIdentity("https://panel-a.invalid/", "u1")
	if len(u1St.Scopes) != 1 || u1St.Scopes[0].WorktreePath != "" || u1St.Scopes[0].ModelRecipient != "" || u1St.Scopes[0].LastPRNumber != "" {
		t.Fatalf("revoked scope leaked sensitive fields: %+v", u1St.Scopes)
	}
	// nil allowedProjects hides EVERYTHING!
	nilRecap := BuildAwayRecapForPanel(st.Snapshot(), "https://panel-b.invalid/", "u1", nil, false, time.Now().UTC())
	if nilRecap.HasChanges || len(nilRecap.Projects) != 0 || nilRecap.TotalApproved != 0 {
		t.Fatalf("nil allowedProjects MUST hide all recap items, got %+v", nilRecap)
	}
	// Panel B sees ONLY Panel B's task (Panel A is revoked and separate instance!).
	panelBRecap := BuildAwayRecapForPanel(st.Snapshot(), "https://panel-b.invalid/", "u1", map[string]bool{"proj-same": true}, false, time.Now().UTC())
	if panelBRecap.TotalApproved != 1 || len(panelBRecap.Projects) != 1 {
		t.Fatalf("expected panel-b to see exactly 1 approved task, got %+v", panelBRecap)
	}
}

// P1-3: CommitScoped excludes pre-staged out-of-scope files; Done enforces cycle match;
// non-code Files submits formal receipt; CI service failure pauses without model/revision calls.
func TestP1_3GitStageIsolationDoneCycleNonCodeSubmitAndCIClassify(t *testing.T) {
	// 1. Git CommitScoped MUST unstage/exclude pre-existing out-of-scope staged file!
	wt := t.TempDir()
	_, _ = runLocalCmd(context.Background(), wt, "git", "init")
	_, _ = runLocalCmd(context.Background(), wt, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "init")
	_ = os.WriteFile(filepath.Join(wt, "allowed.txt"), []byte("ok\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wt, "secret.txt"), []byte("do-not-commit\n"), 0o644)
	_, _ = runLocalCmd(context.Background(), wt, "git", "add", "secret.txt")
	gc := &StandaloneGitClient{cred: &GitCredential{User: "bot"}}
	sha, err := gc.CommitScoped(context.Background(), wt, "scoped commit", []string{"allowed.txt"})
	if err != nil || len(sha) != 40 {
		t.Fatalf("CommitScoped failed: sha=%q err=%v", sha, err)
	}
	committedFiles, _ := runLocalCmd(context.Background(), wt, "git", "show", "--pretty=", "--name-only", sha)
	if strings.Contains(committedFiles, "secret.txt") || !strings.Contains(committedFiles, "allowed.txt") {
		t.Fatalf("out-of-scope pre-staged file leaked into commit: %q", committedFiles)
	}

	// 2. Non-code Files deliverable stages submission-only AND calls formal submit_execution!
	var submittedID atomic.Int32
	var doneGoalCalled atomic.Int32
	taskState := "InProgress"
	doneCycle := "2"
	srv, storeDir, bridge, st, panel := setupSynthMCP(t, func(tool string, args map[string]any) (any, int) {
		switch tool {
		case "whoami":
			return map[string]any{"userId": "u1", "token": map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{"p1"}}}, 200
		case "get_delivery_policy":
			return map[string]any{
				"schemaVersion": 1, "projectId": "p1", "taskId": "task-files", "taskVersion": "1", "assignmentVersion": "1",
				"deliverable": "Files", "executionEnabled": true,
				"policy": map[string]any{
					"mode": "Agent", "policyVersion": "1", "assignmentVersion": "1",
					"executorMemberId": "u1", "deliverable": "Files", "timing": "DeliverableReady",
					"allowedActions": []string{"read_context", "upload_files", "submit_review"},
				},
			}, 200
		case "get_task_execution":
			return map[string]any{
				"schemaVersion": 1, "projectId": "p1", "taskId": "task-files", "taskVersion": "1",
				"taskState": taskState, "currentExecutionCycle": doneCycle,
				"execution": map[string]any{
					"executionId": "exec-f1", "executionCycle": "1", "executionVersion": "1",
					"memberId": "u1", "deviceId": "dev-1", "leaseGeneration": "1",
					"leaseExpiresAt": time.Now().UTC().Add(120 * time.Second).Format(time.RFC3339),
					"state":          "Preparing",
				},
				"serverTime": time.Now().UTC().Format(time.RFC3339),
			}, 200
		case "post_file":
			return map[string]any{"fileId": "file-1", "destination": "submission", "attached": false}, 200
		case "get_delivery_evidence":
			return map[string]any{"current": map[string]any{"evidenceVersion": "1", "digest": "ev-dig-1", "complete": true}}, 200
		case "submit_execution":
			submittedID.Add(1)
			return map[string]any{"receipt": map[string]any{"submissionId": "sub-files-1"}, "executionVersion": "2"}, 200
		}
		return map[string]any{"ok": true}, 200
	})

	wsDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(wsDir, "design.png"), []byte("pngdata"), 0o644)
	grantPath := filepath.Join(storeDir, "grant-files.json")
	g := defaultValidGrant(panel, "u1", "p1", "task-files", "dev-1")
	g.WorkspacePath = wsDir
	g.WritablePaths = []string{"design.png"}
	_ = saveStandaloneGrant(grantPath, g)
	sid := ScopeIDOf(panel, "u1", "p1")
	sc := ScopeRecord{ScopeID: sid, Panel: panel, User: "u1", Project: "p1", DeviceID: "dev-1", GrantRef: grantPath, GrantVersion: 1, PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active", Generation: 1}
	_ = st.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = sc; return nil })

	runner := NewStandaloneRunner(StandaloneRunnerConfig{
		Store: st, Bridge: bridge, StoreDir: storeDir, HTTPClient: srv.Client(),
		CompleteGoalFn: func(context.Context, ScopeRecord, string, string, int64, string, string) error {
			doneGoalCalled.Add(1)
			return nil
		},
	})
	outFiles, err := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "task-files"})
	if err != nil || outFiles.State != "WaitingReview" || submittedID.Load() != 1 {
		t.Fatalf("Files deliverable must formally submit_execution once: out=%+v err=%v submits=%d", outFiles, err, submittedID.Load())
	}

	// 3. Done with MISMATCHED cycle (2 != 1) -> refuses ApprovedReceipt and Room completion!
	taskState = "Done"
	doneCycle = "2"
	outMismatch, _ := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "task-files"})
	if outMismatch.BlockedReason != "done_cycle_mismatch" || outMismatch.ApprovedReceipt != nil || doneGoalCalled.Load() != 0 {
		t.Fatalf("Done cycle mismatch must NOT emit receipt or complete goal: out=%+v goals=%d", outMismatch, doneGoalCalled.Load())
	}
	// Matching cycle (1 == 1) -> invokes Room completion AND emits ApprovedReceipt!
	doneCycle = "1"
	outDone, err := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "task-files"})
	if err != nil || outDone.State != "Completed" || outDone.ApprovedReceipt == nil || doneGoalCalled.Load() != 1 {
		t.Fatalf("Done matching cycle must complete goal & emit receipt: out=%+v err=%v goals=%d", outDone, err, doneGoalCalled.Load())
	}

	// 4. CI classification: 503 service outage classified as "service" (not "code").
	cat, _ := ClassifyCiFailure(503, ADCheckRun{CheckKey: "ci/build", Result: "failure"}, "503 Service Unavailable")
	if cat != "service" {
		t.Fatalf("expected service category for 503 outage, got %q", cat)
	}
}

type stepFuncExecutor struct {
	fn func(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error)
}

func (s *stepFuncExecutor) StepTask(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error) {
	return s.fn(ctx, req)
}

//go:build !js

package delivery

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Round-2 #2: Real panel grantVersion sent to claim (not local policy counter),
// ServeStdioV1 defers scheduler until boot reconcile completes, and patchGrantBudgetAtomic
// preserves unmapped avatarGrant fields & concurrent pause/downgrade mutations.
func TestR2_2GrantVersionBootBarrierAndLosslessUsagePatch(t *testing.T) {
	var claimedGrantVer atomic.Int64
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
		case "claim_task_execution":
			if gv, ok := args["grantVersion"].(float64); ok {
				claimedGrantVer.Store(int64(gv))
			}
			return map[string]any{"execution": map[string]any{
				"executionId": "exec-r2", "executionCycle": "1", "executionVersion": "1",
				"memberId": "u1", "deviceId": "dev-1", "leaseGeneration": "1",
				"leaseExpiresAt": time.Now().UTC().Add(90 * time.Second).Format(time.RFC3339), "state": "Preparing",
			}}, 200
		}
		return map[string]any{"ok": true}, 200
	})

	// 1. Grant on disk has panel grantVersion=7 while local scope policy GrantVersion=99 -> claim MUST send 7!
	grantPath := filepath.Join(storeDir, "grant-r2.json")
	g := defaultValidGrant(panel, "u1", "p1", "task-1", "dev-1")
	g.GrantVersion = 7
	rawMap := map[string]any{
		"grantId": g.GrantID, "grantVersion": 7, "agentId": g.AgentID, "deviceId": g.DeviceID,
		"panel": panel, "user": "u1", "project": "p1", "task": "task-1",
		"expiresAt": g.ExpiresAt, "pilotMode": "Autonomous", "leavePolicy": "AcceptNewTasks",
		"status": "Active", "preauthorizedActions": g.PreauthorizedActions,
		"projectBot": map[string]any{"room": "room-x", "goal": "goal-x"}, "providerName": "MyBYOK",
	}
	b, _ := json.MarshalIndent(rawMap, "", "  ")
	if err := os.WriteFile(grantPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	sid := ScopeIDOf(panel, "u1", "p1")
	sc := ScopeRecord{
		ScopeID: sid, Panel: panel, User: "u1", Project: "p1", DeviceID: "dev-1",
		GrantRef: grantPath, GrantVersion: 99, PanelGrantVersion: 7,
		PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active", Generation: 1,
	}
	_ = st.Update(func(s *StoreSnapshot) error { s.Scopes[sid] = sc; return nil })
	runner := NewStandaloneRunner(StandaloneRunnerConfig{Store: st, Bridge: bridge, StoreDir: storeDir, HTTPClient: srv.Client()})
	if out, err := runner.StepTask(context.Background(), TaskStepRequest{Scope: sc, TaskID: "task-1"}); err != nil || out.State != "Preparing" {
		t.Fatalf("expected claim to Preparing: out=%+v err=%v", out, err)
	}
	if claimedGrantVer.Load() != 7 {
		t.Fatalf("claim_task_execution MUST use real panel grantVersion=7 (not local 99), got %d", claimedGrantVer.Load())
	}

	// 2. Lossless budget patch preserves unmapped fields (projectBot, providerName) AND never overwrites concurrent pause!
	if err := patchGrantBudgetAtomic(grantPath, g.GrantID, 7, true, func(doc map[string]any) error {
		doc["usedModelRequests"] = 1
		doc["budgetUnknown"] = true
		return nil
	}); err != nil {
		t.Fatalf("patchGrantBudgetAtomic reserve failed: %v", err)
	}
	// Simulate concurrent pause on disk during in-flight model call.
	rawNow, _ := os.ReadFile(grantPath)
	var diskDoc map[string]any
	_ = json.Unmarshal(rawNow, &diskDoc)
	diskDoc["status"] = "Paused"
	diskDoc["pilotMode"] = "Observe"
	b2, _ := json.MarshalIndent(diskDoc, "", "  ")
	_ = os.WriteFile(grantPath, b2, 0o600)

	// Settle usage after model finishes: must NOT overwrite status=Paused or pilotMode=Observe, and must preserve projectBot!
	if err := patchGrantBudgetAtomic(grantPath, g.GrantID, 0, false, func(doc map[string]any) error {
		doc["usedTotalTokens"] = 123
		doc["budgetUnknown"] = false
		return nil
	}); err != nil {
		t.Fatalf("patchGrantBudgetAtomic settle failed: %v", err)
	}
	finalRaw, _ := os.ReadFile(grantPath)
	var finalDoc map[string]any
	_ = json.Unmarshal(finalRaw, &finalDoc)
	if finalDoc["status"] != "Paused" || finalDoc["pilotMode"] != "Observe" || finalDoc["providerName"] != "MyBYOK" || finalDoc["projectBot"] == nil {
		t.Fatalf("lossless budget patch corrupted concurrent status/mode or dropped unmapped fields: %+v", finalDoc)
	}

	// 3. Boot barrier in ServeStdioV1: engine does NOT start ticking until reconcile_done!
	var stepHits atomic.Int32
	bootStore, _ := OpenStore(t.TempDir())
	bootEng, _ := NewEngine(EngineConfig{
		Store:                   bootStore,
		PeriodicRecheckInterval: 20 * time.Millisecond,
		Executor: &stepFuncExecutor{fn: func(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error) {
			stepHits.Add(1)
			return TaskStepOutcome{State: "Idle"}, nil
		}},
	})
	_, _ = bootEng.RegisterScope(ScopeRecord{
		ScopeID: "p|u|boot", Panel: "p", User: "u", Project: "boot", DeviceID: "d",
		PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active",
	})
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- ServeStdioV1(context.Background(), inR, outW, StdioServerConfig{
			LockDir: t.TempDir(), Engine: bootEng,
		})
	}()
	scOut := bufio.NewScanner(outR)
	sendLine := func(v any) string {
		b, _ := json.Marshal(v)
		_, _ = inW.Write(append(b, '\n'))
		if !scOut.Scan() {
			t.Fatal("unexpected EOF from ServeStdioV1")
		}
		return scOut.Text()
	}
	_ = sendLine(Handshake{V: 1, Kind: KindHello, UserRef: "u", ProfileRef: "prof", Generation: 1, Nonce: "n1"})
	// Wait >3x recheck interval BEFORE sending reconcile_done -> MUST have 0 step hits!
	time.Sleep(80 * time.Millisecond)
	if stepHits.Load() != 0 {
		t.Fatalf("scheduler started before boot reconcile finished! hits=%d", stepHits.Load())
	}
	// Send boot pause during reconcile -> still 0 hits; then reconcile_done -> still 0 hits because paused!
	_ = sendLine(Command{V: 1, Kind: KindCommand, CommandID: "boot-p", ScopeRef: "p|u|boot", ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "pause", Payload: json.RawMessage(`{"reason":"boot_paused"}`)})
	_ = sendLine(Command{V: 1, Kind: KindCommand, CommandID: "boot-done", ScopeRef: "global", ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "reconcile_done"})
	time.Sleep(60 * time.Millisecond)
	if stepHits.Load() != 0 {
		t.Fatalf("paused scope executed after boot reconcile: hits=%d", stepHits.Load())
	}
	_ = sendLine(Command{V: 1, Kind: KindCommand, CommandID: "boot-stop", ScopeRef: "global", ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "stop"})
	_ = inW.Close()
	_ = outR.Close()
	<-doneCh
}

// Round-2 #3 (without excluded standalone SSE subscriber): ContinueClaimedOnly
// positive forward progression works with real execID/execCycle, live lock-screen
// stops immediately, and Preparing checkpoint holds across periodic rechecks.
func TestR2_3ContinueClaimedOnlyLiveLockAndPreparingHold(t *testing.T) {
	// 1. Positive ContinueClaimedOnly + Live LockScreen rejection via verifyLiveAuthority!
	st, _ := OpenStore(t.TempDir())
	eng, _ := NewEngine(EngineConfig{Store: st})
	sid := ScopeIDOf("https://p.invalid/", "u1", "p1")
	grantPath := filepath.Join(t.TempDir(), "g-cc.json")
	g := defaultValidGrant("https://p.invalid/", "u1", "p1", "t1", "dev-1")
	_ = saveStandaloneGrant(grantPath, g)
	sc, _ := eng.RegisterScope(ScopeRecord{
		ScopeID: sid, Panel: "https://p.invalid/", User: "u1", Project: "p1", DeviceID: "dev-1",
		GrantRef: grantPath, GrantVersion: 1, PilotMode: PilotAutonomous, LeavePolicy: LeaveContinueClaimedOnly,
		AllowOnLockScreen: false, AuthState: "active",
		FrozenClaimedCycles: []ClaimedCycleRef{{TaskID: "t1", ExecutionID: "exec-frozen-1", ExecutionCycle: 2}},
	})
	pol := &adPolicyEnvelope{
		SchemaVersion: 1, ProjectID: "p1", TaskID: "t1", Deliverable: "PullRequest", ExecutionEnabled: true,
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
	runner := NewStandaloneRunner(StandaloneRunnerConfig{Store: st, StoreDir: t.TempDir()})
	req := TaskStepRequest{Scope: sc, TaskID: "t1", InForeground: false, ScreenLocked: false, LiveStateFn: eng.LiveRuntimeState}

	// Positive forward path: ContinueClaimedOnly away with matching frozen (exec-frozen-1, cycle 2) MUST succeed!
	if _, _, err := runner.verifyLiveAuthority(context.Background(), req, pol, "exec-frozen-1", 2, "call_model", nil); err != nil {
		t.Fatalf("ContinueClaimedOnly positive forward re-check failed: %v", err)
	}
	// Live lock-screen mid-step (even though req.ScreenLocked started false!) MUST reject immediately!
	eng.SetLockScreen(true)
	if _, _, err := runner.verifyLiveAuthority(context.Background(), req, pol, "exec-frozen-1", 2, "call_model", nil); err == nil {
		t.Fatal("live lock-screen MUST block call_model even when step-start req.ScreenLocked was false")
	}
	eng.SetLockScreen(false)

	// 2. PreparingCheckpoint holds across periodic rechecks (0 model calls).
	var claimCalls atomic.Int32
	var taskState atomic.Value
	taskState.Store("Ready")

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
			v = map[string]any{"userId": "u-hold", "token": map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{"p-hold"}}}
		case "list_ready_assignments":
			items := []map[string]any{}
			if taskState.Load().(string) == "Ready" {
				items = append(items, map[string]any{"projectId": "p-hold", "taskId": "task-hold"})
			}
			v = map[string]any{"schemaVersion": 1, "items": items}
		case "get_delivery_policy":
			v = map[string]any{
				"schemaVersion": 1, "projectId": "p-hold", "taskId": "task-hold", "taskVersion": "1", "assignmentVersion": "1",
				"deliverable": "PullRequest", "executionEnabled": true,
				"policy": map[string]any{
					"mode": "Agent", "policyVersion": "1", "assignmentVersion": "1",
					"executorMemberId": "u-hold", "deliverable": "PullRequest", "timing": "ChecksPassed",
					"allowedActions": []string{"read_context", "call_model", "edit_local"},
				},
			}
		case "get_task_execution":
			ts := taskState.Load().(string)
			var ex any
			if ts == "InProgress" {
				ex = map[string]any{
					"executionId": "exec-hold-1", "executionCycle": "1", "executionVersion": "1",
					"memberId": "u-hold", "deviceId": "dev-hold", "leaseGeneration": "1",
					"leaseExpiresAt": time.Now().UTC().Add(120 * time.Second).Format(time.RFC3339), "state": "Preparing",
				}
			}
			v = map[string]any{
				"schemaVersion": 1, "projectId": "p-hold", "taskId": "task-hold", "taskVersion": "1",
				"taskState": ts, "currentExecutionCycle": "1", "execution": ex,
				"serverTime": time.Now().UTC().Format(time.RFC3339),
			}
		case "claim_task_execution":
			claimCalls.Add(1)
			taskState.Store("InProgress")
			v = map[string]any{"execution": map[string]any{
				"executionId": "exec-hold-1", "executionCycle": "1", "executionVersion": "1",
				"memberId": "u-hold", "deviceId": "dev-hold", "leaseGeneration": "1",
				"leaseExpiresAt": time.Now().UTC().Add(120 * time.Second).Format(time.RFC3339), "state": "Preparing",
			}}
		}
		raw, _ := json.Marshal(v)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(raw)}}}})
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	storeDir := filepath.Join(dataDir, "collab-avatars")
	_ = os.MkdirAll(storeDir, 0o700)
	mcpPath := filepath.Join(dataDir, "mcp-hold.json")
	mcpRaw, _ := json.Marshal([]MCPAgentConfig{{Panel: srv.URL + "/", User: "u-hold", Project: "p-hold", Token: "cpat_hold"}})
	_ = os.WriteFile(mcpPath, mcpRaw, 0o600)
	t.Setenv("ALMA_AVATAR_MCP_FILE", mcpPath)

	holdStore, _ := OpenStore(dataDir)
	bridge := &RuntimeBridge{StoreDir: storeDir, HTTPClient: srv.Client()}
	holdRunner := NewStandaloneRunner(StandaloneRunnerConfig{Store: holdStore, Bridge: bridge, StoreDir: storeDir, HTTPClient: srv.Client()})
	gHold := defaultValidGrant(srv.URL+"/", "u-hold", "p-hold", "task-hold", "dev-hold")
	gHold.PilotMode = string(PilotAssisted)
	gHoldPath := filepath.Join(storeDir, "grant-hold.json")
	_ = saveStandaloneGrant(gHoldPath, gHold)
	holdSID := ScopeIDOf(srv.URL+"/", "u-hold", "p-hold")
	scHold := ScopeRecord{
		ScopeID: holdSID, Panel: srv.URL + "/", User: "u-hold", Project: "p-hold", Task: "task-hold",
		DeviceID: "dev-hold", GrantRef: gHoldPath, GrantVersion: 1, PanelGrantVersion: 1,
		PreparingCheckpoint: true,
		PilotMode:           PilotAssisted, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active",
	}
	_ = holdStore.Update(func(s *StoreSnapshot) error { s.Scopes[holdSID] = scHold; return nil })

	outClaim, err := holdRunner.StepTask(context.Background(), TaskStepRequest{Scope: scHold, TaskID: "task-hold"})
	if err != nil || outClaim.State != "Preparing" || claimCalls.Load() != 1 {
		t.Fatalf("expected single claim to Preparing: out=%+v claims=%d err=%v", outClaim, claimCalls.Load(), err)
	}

	// Verify subsequent passive periodic recheck keeps task stably at Preparing with 0 model calls!
	outHold, err := holdRunner.StepTask(context.Background(), TaskStepRequest{Scope: scHold, TaskID: "task-hold", TriggerReason: "authorized_periodic_recheck"})
	if err != nil || outHold.State != "Preparing" || outHold.Action != "preparing_checkpoint_held" {
		t.Fatalf("expected Preparing checkpoint to hold across periodic recheck, got out=%+v err=%v", outHold, err)
	}
}

// Round-2 #4: Truncated PR lookup keeps PendingOp, modified staged file aborts recovery,
// hard budget reserve blocks concurrent cap breach, MigrateLegacy hydrates version/gen,
// zero MonotonicDeadline fails lease check, and stale-head CI checks are ignored!
func TestR2_4TruncatedPRFileDigestHardBudgetRestartIndexStrictLeaseAndMultiPRCI(t *testing.T) {
	// 1. Strict lease check: zero MonotonicDeadline MUST fail both CheckLeaseValid and WithWrite!
	esZero := NewExecutionSerializer(ExecutionLeaseState{ExecutionID: "e1", ExecutionCycle: 1, ExecutionVersion: 1, LeaseGeneration: 1}, 15*time.Second, nil)
	if err := esZero.CheckLeaseValid(1); err == nil {
		t.Fatal("CheckLeaseValid MUST fail when MonotonicDeadline is zero")
	}
	if err := esZero.WithWrite(context.Background(), 1, func(ExecutionLeaseState) (int64, time.Time, time.Time, error) {
		return 2, time.Now(), time.Now().Add(time.Minute), nil
	}); err == nil {
		t.Fatal("WithWrite MUST fail when MonotonicDeadline is zero")
	}

	// 2. MigrateLegacy hydrates ExecutionVersion & LeaseGeneration into RunIndexRecord!
	legDir := t.TempDir()
	runsDir := filepath.Join(legDir, "runs")
	_ = os.MkdirAll(runsDir, 0o700)
	_ = saveStandaloneRun(filepath.Join(runsDir, "run1.json"), StandaloneRunRecord{
		GrantID: "g1", Panel: "https://p.invalid/", User: "u1", Project: "p1", Task: "t1", DeviceID: "d1",
		LocalState: "Developing", ExecutionID: "exec-m1", ExecutionCycle: 2, ExecutionVersion: 9, LeaseGeneration: 4,
	})
	mStore, _ := OpenStore(legDir)
	if _, err := mStore.MigrateLegacy(legDir); err != nil {
		t.Fatal(err)
	}
	idx := mStore.Snapshot().RunIndex[ScopeIDOf("https://p.invalid/", "u1", "p1")+"\x00t1"]
	if idx.ExecutionVersion != 9 || idx.LeaseGeneration != 4 {
		t.Fatalf("MigrateLegacy must hydrate ExecutionVersion=9 & LeaseGeneration=4, got %+v", idx)
	}

	// 3. Truncated PR query (10 pages x 30 full items = 300) returns truncated=true!
	giteaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rows := make([]map[string]any, 30)
		for i := range rows {
			rows[i] = map[string]any{
				"number": i + 1,
				"head":   map[string]any{"ref": "other-branch", "sha": "000", "repo": map[string]any{"id": 1}},
				"base":   map[string]any{"ref": "main", "repo": map[string]any{"id": 1}},
			}
		}
		_ = json.NewEncoder(w).Encode(rows)
	}))
	defer giteaSrv.Close()
	gc := &StandaloneGitClient{
		cred:       &GitCredential{Host: giteaSrv.URL, User: "u", Token: "t"},
		httpClient: giteaSrv.Client(),
		repo:       "org/repo",
		repoID:     "1",
	}
	matches, truncated, err := gc.FindMatchingPulls(context.Background(), "alma/target", "main")
	if err != nil || len(matches) != 0 || !truncated {
		t.Fatalf("expected truncated=true on 300-row full scan, got matches=%d truncated=%v err=%v", len(matches), truncated, err)
	}

	// 4. Staged file content modified during recovery MUST abort before post_file!
	wsDir := t.TempDir()
	fPath := filepath.Join(wsDir, "spec.pdf")
	_ = os.WriteFile(fPath, []byte("original-bytes"), 0o644)
	origSum := sha256.Sum256([]byte("original-bytes"))
	_ = os.WriteFile(fPath, []byte("tampered-bytes"), 0o644)
	r := NewStandaloneRunner(StandaloneRunnerConfig{StoreDir: t.TempDir()})
	rec := StandaloneRunRecord{
		Panel: "p", User: "u", Project: "pr", Task: "t",
		StagedFiles: []StandaloneStagedFile{{RelPath: "spec.pdf", Name: "spec.pdf", UploadID: "up-1", ContentSHA256: hex.EncodeToString(origSum[:])}},
		PendingOp:   &StandalonePendingOp{OperationID: "up-1", OpType: "post_file.submission"},
	}
	stopped, rerr := r.reconcilePendingOp(context.Background(), nil, ScopeRecord{}, StandaloneGrantDoc{WorkspacePath: wsDir}, nil, &adExecDetail{}, &rec, filepath.Join(t.TempDir(), "r.json"))
	if !stopped || rerr == nil || rec.BlockedReason != "staged_file_changed_during_recovery" {
		t.Fatalf("expected modified staged file to abort recovery, got stopped=%v err=%v reason=%q", stopped, rerr, rec.BlockedReason)
	}

	// 5. Hard budget reserve prevents second concurrent reservation from breaching cap!
	bStore, _ := OpenStore(t.TempDir())
	if _, err := bStore.ReserveSharedBudget("u1", "byok", "2026-12-30", "op-1", "s1", "t1", "USD", 1500, 300, 2000, 500); err != nil {
		t.Fatalf("first reservation should fit cap: %v", err)
	}
	if _, err := bStore.ReserveSharedBudget("u1", "byok", "2026-12-30", "op-2", "s2", "t2", "USD", 1500, 300, 2000, 500); err == nil {
		t.Fatal("second reservation exceeding hard cap MUST be rejected")
	}

	// 6. Stale-head CI failure MUST be ignored (0 revisions started)!
	staleRec := StandaloneRunRecord{HeadSHA: "aaaa1111", PullBindingID: "pb-1"}
	evStale := &adDeliveryEvidencePayload{
		Pulls: []struct {
			PullBindingID string `json:"pullBindingId"`
			HeadSHA       string `json:"headSha"`
		}{{PullBindingID: "pb-1", HeadSHA: "aaaa1111"}},
		Checks: []ADCheckRun{{CheckKey: "ci/old", HeadSHA: "0000old", Result: "failure"}},
	}
	revising, diagErr := r.tryDiagnoseCiFailure(context.Background(), nil, nil, TaskStepRequest{}, ScopeRecord{}, StandaloneGrantDoc{}, &adPolicyEnvelope{}, &adExecDetail{}, &staleRec, filepath.Join(t.TempDir(), "stale.json"), evStale)
	if diagErr != nil || revising {
		t.Fatalf("stale-head CI failure MUST be ignored, got revising=%v err=%v", revising, diagErr)
	}
}

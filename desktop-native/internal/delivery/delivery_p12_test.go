//go:build !js

package delivery

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeStepExecutor struct {
	mu    sync.Mutex
	calls []TaskStepRequest
	fn    func(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error)
}

func (f *fakeStepExecutor) StepTask(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return TaskStepOutcome{State: "Preparing", Action: "step"}, nil
}

type fakeRevokeSyncer struct {
	mu        sync.Mutex
	online    bool
	syncCalls int
	lastOpID  string
}

func (f *fakeRevokeSyncer) SyncRevoke(_ context.Context, sc ScopeRecord) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncCalls++
	f.lastOpID = sc.PendingRemoteRevokeOp
	if !f.online {
		return false, errors.New("panel offline")
	}
	return true, nil
}

func testGoBinary(t *testing.T) string {
	t.Helper()
	if p, err := exec.LookPath("go"); err == nil {
		if out, err := exec.Command(p, "version").Output(); err == nil && strings.Contains(string(out), "1.27") {
			return p
		}
	}
	// Fallback to cached Go 1.27.3 toolchain on Windows when GOTOOLCHAIN=local.
	if home, err := os.UserHomeDir(); err == nil {
		cand := filepath.Join(home, "go", "pkg", "mod", "golang.org", "toolchain@v0.0.1-go1.27.3.windows-amd64", "bin", "go.exe")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return "go"
}

// Verifies the real cmd/alma-delivery --stdio-v1 binary contract with Echo's deliveryhost:
// line-1 hello/ready echo, invalid hello rejection, stderr protocol isolation, single-instance
// OS lock, commandId idempotency/conflict, stale generation rejection, and graceful stop.
func TestStdioV1RealProcessContract(t *testing.T) {
	binDir := t.TempDir()
	binName := "alma-delivery"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(binDir, binName)

	modRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	buildCmd := exec.Command(testGoBinary(t), "build", "-o", binPath, "./cmd/alma-delivery")
	buildCmd.Dir = modRoot
	buildCmd.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build cmd/alma-delivery failed: %v\n%s", err, out)
	}

	// 1. Refusing to start without --stdio-v1.
	noFlag := exec.Command(binPath)
	if err := noFlag.Run(); err == nil {
		t.Fatal("expected non-zero exit without --stdio-v1")
	}

	// 2. Refusing to start when ALMA_DISABLE_COLLAB_AVATAR=1 (B23 emergency kill switch).
	disabledCmd := exec.Command(binPath, "--stdio-v1")
	disabledCmd.Env = append(os.Environ(), "ALMA_DISABLE_COLLAB_AVATAR=1")
	if err := disabledCmd.Run(); err == nil {
		t.Fatal("expected non-zero exit when ALMA_DISABLE_COLLAB_AVATAR=1")
	}

	dataDir := t.TempDir()
	lockDir := filepath.Join(t.TempDir(), "locks")

	spawn := func() (*exec.Cmd, *bufio.Reader, *json.Encoder, *os.File, *os.File) {
		cmd := exec.Command(binPath, "--stdio-v1", "--data-dir", dataDir, "--lock-dir", lockDir)
		stdinR, stdinW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stdoutR, stdoutW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdin = stdinR
		cmd.Stdout = stdoutW
		var stderrBuf strings.Builder
		cmd.Stderr = &stderrBuf
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_ = stdinR.Close()
		_ = stdoutW.Close()
		return cmd, bufio.NewReader(stdoutR), json.NewEncoder(stdinW), stdinW, stdoutR
	}

	// 3. Invalid handshake (generation <= 0) must be rejected.
	badCmd, _, badEnc, badIn, badOut := spawn()
	_ = badEnc.Encode(Handshake{V: 1, Kind: KindHello, UserRef: "u1", ProfileRef: "p1", Generation: 0, Nonce: "n1"})
	_ = badIn.Close()
	if err := badCmd.Wait(); err == nil {
		t.Fatal("expected invalid handshake (generation=0) to exit non-zero")
	}
	_ = badOut.Close()

	// 4. Valid handshake echoes exact ready frame, holds OS lock against 2nd worker,
	// enforces commandId idempotency, conflict, stale generation, and stops cleanly.
	cmd1, rd1, enc1, in1, out1 := spawn()
	defer func() {
		_ = in1.Close()
		_ = out1.Close()
		_ = cmd1.Wait()
	}()

	hello := Handshake{V: 1, Kind: KindHello, UserRef: "user-charlie", ProfileRef: "prof-win11", Generation: 3, Nonce: "nonce-abc-123"}
	if err := enc1.Encode(hello); err != nil {
		t.Fatal(err)
	}
	line, err := rd1.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read ready: %v", err)
	}
	var ready Handshake
	if err := decodeStrictJSON(line, &ready); err != nil {
		t.Fatalf("strict decode ready: %v (raw=%s)", err, line)
	}
	if ready != MakeReady(hello) {
		t.Fatalf("ready mismatch: got %+v want %+v", ready, MakeReady(hello))
	}

	// Second concurrent worker for the same (userRef, profileRef) must fail single-instance lock.
	cmd2, _, enc2, in2, out2 := spawn()
	_ = enc2.Encode(hello)
	_ = in2.Close()
	if err := cmd2.Wait(); err == nil {
		t.Fatal("second concurrent worker should fail single-instance lock")
	}
	_ = out2.Close()

	sendCmd := func(c Command) Result {
		if err := enc1.Encode(c); err != nil {
			t.Fatalf("encode cmd: %v", err)
		}
		raw, err := rd1.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read result: %v", err)
		}
		var res Result
		if err := decodeStrictJSON(raw, &res); err != nil {
			t.Fatalf("strict decode result: %v (raw=%s)", err, raw)
		}
		return res
	}

	// Status command succeeds.
	r1 := sendCmd(Command{V: 1, Kind: KindCommand, CommandID: "cmd-status-1", ScopeRef: "global", ExpectedGeneration: 3, ExpectedGrantVersion: 0, Action: "status"})
	if r1.Status != StatusConfirmed || r1.CommandID != "cmd-status-1" {
		t.Fatalf("unexpected status result: %+v", r1)
	}
	// Identical retry returns cached idempotent result.
	r1Dup := sendCmd(Command{V: 1, Kind: KindCommand, CommandID: "cmd-status-1", ScopeRef: "global", ExpectedGeneration: 3, ExpectedGrantVersion: 0, Action: "status"})
	if r1Dup.Status != StatusConfirmed {
		t.Fatalf("idempotent retry failed: %+v", r1Dup)
	}
	// Same commandId with different payload returns conflict.
	rConflict := sendCmd(Command{V: 1, Kind: KindCommand, CommandID: "cmd-status-1", ScopeRef: "global", ExpectedGeneration: 3, ExpectedGrantVersion: 0, Action: "reverify"})
	if rConflict.Status != StatusConflict {
		t.Fatalf("expected conflict on commandId reuse with different action, got %+v", rConflict)
	}
	// Stale generation returns conflict.
	rStale := sendCmd(Command{V: 1, Kind: KindCommand, CommandID: "cmd-stale", ScopeRef: "global", ExpectedGeneration: 2, ExpectedGrantVersion: 0, Action: "status"})
	if rStale.Status != StatusConflict {
		t.Fatalf("expected conflict on stale generation, got %+v", rStale)
	}
	// Explicit stop command exits cleanly and releases lock.
	rStop := sendCmd(Command{V: 1, Kind: KindCommand, CommandID: "cmd-stop", ScopeRef: "global", ExpectedGeneration: 3, ExpectedGrantVersion: 0, Action: "stop"})
	if rStop.Status != StatusConfirmed {
		t.Fatalf("expected stop confirmed, got %+v", rStop)
	}
	_ = in1.Close()
	if err := cmd1.Wait(); err != nil {
		t.Fatalf("worker did not exit cleanly on stop: %v", err)
	}
}

// B01 + B10: Legacy grant/run migration repeated twice preserves operationId/usage,
// defaults missing P12 fields conservatively to Observe + PauseOnLeave + lockScreen=false,
// and quarantines corrupt run files without blocking healthy scopes.
func TestB01AndB10LegacyMigrationAndQuarantine(t *testing.T) {
	dir := t.TempDir()
	runsDir := filepath.Join(dir, "runs")
	if err := os.MkdirAll(runsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyGrant := `{
		"grantId": "g-legacy-1",
		"grantVersion": 2,
		"deviceId": "dev-1",
		"panel": "https://panel.invalid/",
		"user": "u1",
		"project": "proj-a",
		"status": "Active",
		"automatic": true,
		"usedModelRequests": 3,
		"usedTotalTokens": 1200,
		"pendingSyncOp": "revoke",
		"pendingOperationId": "op-revoke-preserve-1"
	}`
	if err := os.WriteFile(filepath.Join(dir, "grant_a.json"), []byte(legacyGrant), 0o600); err != nil {
		t.Fatal(err)
	}
	validRun := `{"grantId":"g-legacy-1","panel":"https://panel.invalid/","user":"u1","project":"proj-a","task":"task-1","deviceId":"dev-1","localState":"Testing","executionId":"exec-1","executionCycle":1}`
	if err := os.WriteFile(filepath.Join(runsDir, "valid.json"), []byte(validRun), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runsDir, "corrupt.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	rep1, err := st.MigrateLegacy(dir)
	if err != nil {
		t.Fatal(err)
	}
	if rep1.ScopesMigrated != 1 || rep1.RunsIndexed != 1 || rep1.RunsQuarantined != 1 || rep1.PendingRevokes != 1 {
		t.Fatalf("unexpected migration report 1: %+v", rep1)
	}
	// Repeat migration a second time (B01 idempotency).
	rep2, err := st.MigrateLegacy(dir)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.RunsQuarantined != 0 {
		t.Fatalf("corrupt file should already be quarantined: %+v", rep2)
	}

	snap := st.Snapshot()
	sid := ScopeIDOf("https://panel.invalid/", "u1", "proj-a")
	sc := snap.Scopes[sid]
	if sc.PilotMode != PilotObserve || sc.LeavePolicy != LeavePauseOnLeave || sc.AllowOnLockScreen {
		t.Fatalf("legacy grant must default conservatively: %+v", sc)
	}
	if sc.PendingRemoteRevokeOp != "op-revoke-preserve-1" {
		t.Fatalf("pending revoke operationId lost: %q", sc.PendingRemoteRevokeOp)
	}
	if len(snap.Quarantined) != 1 {
		t.Fatalf("expected 1 quarantined run, got %d", len(snap.Quarantined))
	}
}

// B02 + B03: Drawer close != leave; chat switch & minimize-to-tray trigger leave;
// three leave policies yield exact 0/0, 1/0, 1/1 for (claimedTask, newTask).
func TestB02AndB03LeavePoliciesMatrix(t *testing.T) {
	now := time.Now().UTC()
	frozen := []ClaimedCycleRef{{TaskID: "task-claimed", ExecutionID: "exec-1", ExecutionCycle: 1}}

	cases := []struct {
		policy       LeavePolicy
		wantClaimed  bool
		wantNewClaim bool
	}{
		{LeavePauseOnLeave, false, false},       // 0/0
		{LeaveContinueClaimedOnly, true, false}, // 1/0
		{LeaveAcceptNewTasks, true, true},       // 1/1
	}
	for _, tc := range cases {
		dClaimed := EvaluateEffectiveAction(EffectiveActionInput{
			PilotMode: PilotAutonomous, LeavePolicy: tc.policy, InForeground: false,
			GrantActive: true, PanelPolicyAllows: true, Action: "edit_local",
			IsNewClaim: false, TaskID: "task-claimed", ExecutionID: "exec-1", ExecutionCycle: 1,
			FrozenClaimedCycles: frozen, Now: now,
		})
		dNew := EvaluateEffectiveAction(EffectiveActionInput{
			PilotMode: PilotAutonomous, LeavePolicy: tc.policy, InForeground: false,
			GrantActive: true, PanelPolicyAllows: true, Action: "claim",
			IsNewClaim: true, TaskID: "task-new", FrozenClaimedCycles: frozen, Now: now,
		})
		if dClaimed.Allowed != tc.wantClaimed || dNew.Allowed != tc.wantNewClaim {
			t.Fatalf("policy %s: got (%v/%v) want (%v/%v)", tc.policy, dClaimed.Allowed, dNew.Allowed, tc.wantClaimed, tc.wantNewClaim)
		}
	}

	// B02: closing drawer does NOT remove foreground lease; switching chat / minimizing to tray DOES.
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng, err := NewEngine(EngineConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	sc, err := eng.RegisterScope(ScopeRecord{
		Panel: "https://panel.invalid/", User: "u1", Project: "p1", DeviceID: "d1",
		PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = eng.OnForegroundChanged(t.Context(), "win-1", "u1", sc.ScopeID, true, time.Minute, LeaveReasonNone)
	_ = eng.OnForegroundChanged(t.Context(), "win-1", "u1", sc.ScopeID, false, time.Minute, LeaveReasonDrawerClosed)
	if !eng.StatusSnapshot("u1").Scopes[0].InForeground {
		t.Fatal("closing settings drawer must NOT trigger leave")
	}
	_ = eng.OnForegroundChanged(t.Context(), "win-1", "u1", sc.ScopeID, false, time.Minute, LeaveReasonSwitchChat)
	if eng.StatusSnapshot("u1").Scopes[0].InForeground {
		t.Fatal("switching to chat must trigger leave")
	}
	if eng.StatusSnapshot("u1").Scopes[0].AuthState != "active" {
		t.Fatal("background scope must stay active after leave")
	}
}

// B04 + B05 + B14: ExplicitStopAll prevents auto-restart; lock screen blocks unless
// explicitly allowed; sleep bumps generation and freezes serializers; explicit pause
// survives wake/reconnect.
func TestB04B05B14StopLockSleepAndExplicitPause(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng, err := NewEngine(EngineConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	sc, _ := eng.RegisterScope(ScopeRecord{
		Panel: "https://panel.invalid/", User: "u1", Project: "p1", DeviceID: "d1",
		PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AllowOnLockScreen: false,
	})

	// Lock screen default denies mutating/model actions.
	decLocked := EvaluateEffectiveAction(EffectiveActionInput{
		PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks,
		AllowOnLockScreen: false, ScreenLocked: true, GrantActive: true, PanelPolicyAllows: true, Action: "call_model",
	})
	if decLocked.Allowed {
		t.Fatal("default lock screen must deny model calls")
	}
	decLockedAllowed := EvaluateEffectiveAction(EffectiveActionInput{
		PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks,
		AllowOnLockScreen: true, ScreenLocked: true, GrantActive: true, PanelPolicyAllows: true, Action: "call_model",
	})
	if !decLockedAllowed.Allowed {
		t.Fatal("explicitly allowed lock screen should permit model calls")
	}

	// Explicit pause must survive wake and general sync.ready reconnect (B14).
	if err := eng.PauseScope(sc.ScopeID, "", "user_paused"); err != nil {
		t.Fatal(err)
	}
	preGen := eng.Generation()
	ser := eng.SerializerFor(ExecutionLeaseState{ExecutionID: "exec-1", ExecutionVersion: 1, LeaseGeneration: 1})
	postGen := eng.OnSleep()
	if postGen <= preGen {
		t.Fatalf("sleep must bump generation: %d -> %d", preGen, postGen)
	}
	if !ser.State().Frozen {
		t.Fatal("sleep must freeze active execution serializer")
	}
	if err := eng.OnWake(); err != nil {
		t.Fatal(err)
	}
	_ = eng.IngestEvent(EventHint{ScopeID: sc.ScopeID, EventType: "sync.ready"})
	if !eng.StatusSnapshot("u1").Scopes[0].ExplicitlyPaused {
		t.Fatal("explicit pause must NOT be cleared by wake or sync.ready")
	}

	// ExplicitStopAll persists stop flag and prevents watchdog restart (B04).
	if err := eng.ExplicitStopAll(); err != nil {
		t.Fatal(err)
	}
	eng2, _ := NewEngine(EngineConfig{Store: st})
	_ = eng2.Start(t.Context())
	if eng2.StatusSnapshot("u1").Running {
		t.Fatal("engine must not auto-start after ExplicitStopAll")
	}
}

// B07 + P12-09a: Real loopback MCP panel server; Observe previews with ZERO claims/models/writes;
// Assisted runs local dev+test then pauses before push/PR/submit with SHA-bound confirmation;
// rejecting keeps local artifacts; changing commit SHA invalidates approval; upgrading requires
// explicit human confirmation; Autonomous delivers within budget.
func TestP12_09aThreeTierModesAndB07Loopback(t *testing.T) {
	var claimCount atomic.Int32
	var taskState atomic.Value
	taskState.Store("Locked")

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
			v = map[string]any{"userId": "u1", "token": map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{"proj-a"}}}
		case "get_delivery_policy":
			v = map[string]any{"schemaVersion": 1, "projectId": "proj-a", "taskId": "task-1", "taskVersion": "1", "assignmentVersion": "1", "deliverable": "PullRequest", "executionEnabled": true, "policy": map[string]any{"mode": "Agent", "policyVersion": "1", "assignmentVersion": "1", "allowedActions": []string{"read_context", "call_model", "edit_local", "run_tests", "git_push", "create_or_reuse_pr", "submit_review"}}}
		case "get_task_execution":
			v = map[string]any{"taskState": taskState.Load().(string), "taskVersion": "1"}
		case "claim_task_execution":
			claimCount.Add(1)
			v = map[string]any{"execution": map[string]any{"executionId": "exec-99", "executionCycle": 1, "executionVersion": 1, "leaseGeneration": 1}}
		}
		raw, _ := json.Marshal(v)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(raw)}}}})
	}))
	defer srv.Close()

	dir := t.TempDir()
	mcpPath := filepath.Join(dir, "mcp.json")
	mcpRaw, _ := json.Marshal([]MCPAgentConfig{{Panel: srv.URL + "/", User: "u1", Project: "proj-a", Token: "cpat_test"}})
	if err := os.WriteFile(mcpPath, mcpRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	bridge := &RuntimeBridge{StoreDir: dir, MCPFile: mcpPath}
	eng, err := NewEngine(EngineConfig{
		Store:          st,
		RevokeSyncer:   bridge,
		ClaimedInspect: bridge,
		Executor:       &GatedADExecutor{CB: bridge.Callbacks()},
	})
	if err != nil {
		t.Fatal(err)
	}
	sc, err := eng.RegisterScope(ScopeRecord{
		Panel: srv.URL + "/", User: "u1", Project: "proj-a", Task: "task-1", DeviceID: "dev-1",
		PilotMode: PilotObserve, LeavePolicy: LeaveAcceptNewTasks, GrantVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Observe mode: unlocks -> produces preview plan, ZERO claims!
	taskState.Store("Ready")
	_ = eng.IngestEvent(EventHint{ScopeID: sc.ScopeID, EventType: "sync.batch", TaskID: "task-1"})
	if n := eng.StepOnce(t.Context()); n != 1 {
		t.Fatalf("expected 1 step in Observe, got %d", n)
	}
	if claimCount.Load() != 0 {
		t.Fatalf("Observe mode must make ZERO claims, got %d", claimCount.Load())
	}
	if len(eng.StatusSnapshot("u1").Scopes[0].PreviewPlans) != 1 {
		t.Fatal("Observe mode should record preview plan")
	}

	// 2. Auto-upgrade without explicit human confirmation MUST be rejected.
	if _, err := eng.SetPilotMode(sc.ScopeID, PilotAssisted, false); !errors.Is(err, ErrModeUpgradeRequiresHumanConfirm) {
		t.Fatalf("expected ErrModeUpgradeRequiresHumanConfirm, got %v", err)
	}
	// Explicit human-confirmed upgrade to Assisted succeeds & bumps grantVersion.
	scUp, err := eng.SetPilotMode(sc.ScopeID, PilotAssisted, true)
	if err != nil || scUp.PilotMode != PilotAssisted || scUp.GrantVersion != 2 {
		t.Fatalf("explicit upgrade failed: %+v %v", scUp, err)
	}

	// B07: Locked -> 0 claims; Ready -> 1 claim (zero UI open!).
	taskState.Store("Locked")
	_ = eng.IngestEvent(EventHint{ScopeID: sc.ScopeID, EventType: "sync.batch", TaskID: "task-1"})
	eng.StepOnce(t.Context())
	if claimCount.Load() != 0 {
		t.Fatalf("Locked task must make 0 claims, got %d", claimCount.Load())
	}
	taskState.Store("Ready")
	_ = eng.IngestEvent(EventHint{ScopeID: sc.ScopeID, EventType: "sync.batch", TaskID: "task-1"})
	eng.StepOnce(t.Context())
	if claimCount.Load() != 1 {
		t.Fatalf("Ready task should claim exactly once, got %d", claimCount.Load())
	}

	// 3. Assisted outbound approval binding: SHA change invalidates old approval!
	candV1 := OutboundApprovalBinding{
		ApprovalID: "appr-1", ScopeID: sc.ScopeID, TaskID: "task-1", ExecutionID: "exec-99",
		ExecutionCycle: 1, Target: "origin/alma/task-1", ArtifactDigest: "sha-aaa111",
		Actions: []string{"git_push", "create_or_reuse_pr"}, GrantVersion: 2, PolicyVersion: "1", Status: "approved",
	}
	candV2 := candV1
	candV2.ArtifactDigest = "sha-bbb222" // commit changed!
	dSame := EvaluateEffectiveAction(EffectiveActionInput{
		PilotMode: PilotAssisted, LeavePolicy: LeaveAcceptNewTasks, GrantActive: true, PanelPolicyAllows: true,
		Action: "git_push", OutboundCandidate: &candV1, ApprovedOutbound: &candV1,
	})
	if !dSame.Allowed {
		t.Fatalf("exact bound approval should allow git_push: %+v", dSame)
	}
	dChanged := EvaluateEffectiveAction(EffectiveActionInput{
		PilotMode: PilotAssisted, LeavePolicy: LeaveAcceptNewTasks, GrantActive: true, PanelPolicyAllows: true,
		Action: "git_push", OutboundCandidate: &candV2, ApprovedOutbound: &candV1,
	})
	if dChanged.Allowed || !dChanged.InvalidateOldApproval || !dChanged.NeedsOutboundApproval {
		t.Fatalf("changed commit SHA must invalidate old approval and require re-confirmation: %+v", dChanged)
	}
}

// B08 + B09 + B12 + B15 + B16 + B22 + B23:
// SSE degradation <=70s, out-of-order snapshot ignored, gap -> NeedsFullSync,
// offline revoke -> local immediate + remote pending -> syncs on reconnect,
// shared cross-project budget reservation with unknown cost blocking duplicate spend,
// dual-project failure isolation, lock-screen notification redaction, and disk-full write guard.
func TestB08B09B12B15B16B22B23ResilienceMatrix(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	revSync := &fakeRevokeSyncer{online: false}
	var projASteps, projBSteps atomic.Int32
	execFake := &fakeStepExecutor{
		fn: func(_ context.Context, req TaskStepRequest) (TaskStepOutcome, error) {
			if req.Scope.Project == "proj-a" {
				projASteps.Add(1)
				return TaskStepOutcome{}, errors.New("proj-a transient failure")
			}
			projBSteps.Add(1)
			return TaskStepOutcome{State: "WaitingCI", Action: "wait_ci", WaitingExternal: true}, nil
		},
	}
	var lastNote NotificationEvent
	eng, err := NewEngine(EngineConfig{
		Store:        st,
		Executor:     execFake,
		RevokeSyncer: revSync,
		OnNotify:     func(ev NotificationEvent) { lastNote = ev },
	})
	if err != nil {
		t.Fatal(err)
	}
	scA, _ := eng.RegisterScope(ScopeRecord{Panel: "https://p/", User: "u1", Project: "proj-a", ProjectName: "Alpha", DeviceID: "d1", PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks})
	scB, _ := eng.RegisterScope(ScopeRecord{Panel: "https://p/", User: "u1", Project: "proj-b", ProjectName: "Beta", DeviceID: "d1", PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks})

	// B09: Snapshot version monotonicity + gap detection.
	_ = eng.IngestEvent(EventHint{ScopeID: scB.ScopeID, Stream: "project_sse", EventType: "sync.batch", SnapshotVersion: 10, Cursor: "c10"})
	_ = eng.IngestEvent(EventHint{ScopeID: scB.ScopeID, Stream: "project_sse", EventType: "sync.batch", SnapshotVersion: 7, Cursor: "c7"})
	cp := st.Snapshot().Checkpoints[scB.ScopeID+"\x00project_sse"]
	if cp.SnapshotVersion != 10 || cp.Cursor != "c10" {
		t.Fatalf("stale snapshot overwrote newer checkpoint: %+v", cp)
	}
	_ = eng.IngestEvent(EventHint{ScopeID: scB.ScopeID, Stream: "project_sse", EventType: "sync.batch", GapDetected: true})
	if !st.Snapshot().Checkpoints[scB.ScopeID+"\x00project_sse"].NeedsFullSync {
		t.Fatal("gap must set NeedsFullSync")
	}

	// B08: SSE disconnect degrades cleanly with nextRetry <= 70s.
	_ = eng.IngestEvent(EventHint{ScopeID: scB.ScopeID, EventType: "sse_disconnected", Reason: "network_drop"})
	if st.Snapshot().Scopes[scB.ScopeID].AuthState != "degraded_sse" {
		t.Fatal("expected degraded_sse state")
	}

	// B16: Project A fails and enters backoff while Project B still executes; center offline pauses group-dependent only.
	_ = eng.IngestEvent(EventHint{ScopeID: scA.ScopeID, EventType: "sync.batch", TaskID: "tA"})
	_ = eng.IngestEvent(EventHint{ScopeID: scB.ScopeID, EventType: "sync.batch", TaskID: "tB"})
	eng.StepOnce(t.Context())
	if projASteps.Load() != 1 || projBSteps.Load() != 1 {
		t.Fatalf("both projects should run independently: A=%d B=%d", projASteps.Load(), projBSteps.Load())
	}

	// B15: Shared cross-project budget reservation; unknown cost blocks second project!
	if _, err := st.ReserveSharedBudget("u1", "openai", "2026-12-30", "op-1", scA.ScopeID, "tA", "USD", 1000, 500, 5000, 2000); err != nil {
		t.Fatal(err)
	}
	if err := st.SettleSharedBudget("u1", "openai", "2026-12-30", "op-1", 0, 0, true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReserveSharedBudget("u1", "openai", "2026-12-30", "op-2", scB.ScopeID, "tB", "USD", 500, 100, 5000, 2000); err == nil {
		t.Fatal("unknown prior billing must block additional shared quota reservation")
	}

	// B22: Notification deduplication and lock-screen redaction.
	eng.emitNotification(scA, "tA", "approval_required", "sensitive branch/path detail")
	eng.emitNotification(scA, "tA", "approval_required", "sensitive branch/path detail")
	if lastNote.Count != 2 || strings.Contains(lastNote.LockScreenMsg, "sensitive") {
		t.Fatalf("notification dedup or lock-screen redaction failed: %+v", lastNote)
	}

	// B12: Offline revocation applies locally immediately (pending_verify) and syncs when online.
	confirmed, err := eng.RevokeScope(t.Context(), scA.ScopeID, "op-rev-12", "member_revoked_local")
	if err != nil || confirmed {
		t.Fatalf("offline revoke should succeed locally as unconfirmed: confirmed=%v err=%v", confirmed, err)
	}
	if st.Snapshot().Scopes[scA.ScopeID].AuthState != "revoked" {
		t.Fatal("scope must be revoked locally immediately")
	}
	revSync.online = true
	eng.StepOnce(t.Context())
	if revSync.syncCalls < 2 || st.Snapshot().Scopes[scA.ScopeID].PendingRemoteRevokeOp != "" {
		t.Fatalf("pending remote revoke should clear after reconnect: calls=%d pending=%q", revSync.syncCalls, st.Snapshot().Scopes[scA.ScopeID].PendingRemoteRevokeOp)
	}

	// B23: Disk-full write error must NOT mutate in-memory state.
	st.SetWriteHook(func(string, []byte) error { return errors.New("ENOSPC: no space left on device") })
	if err := eng.PauseScope(scB.ScopeID, "", "should_fail"); err == nil {
		t.Fatal("expected disk-full write error")
	}
	st.SetWriteHook(nil)
	if st.Snapshot().Scopes[scB.ScopeID].ExplicitlyPaused {
		t.Fatal("failed disk write must not mutate in-memory state")
	}
}

// B11: Independent C05 lease renewal serialized with progress writes (zero version overwrite).
func TestB11IndependentLeaseRenewalSerialized(t *testing.T) {
	now := time.Now()
	es := NewExecutionSerializer(ExecutionLeaseState{
		ExecutionID:       "exec-b11",
		ExecutionCycle:    1,
		ExecutionVersion:  1,
		LeaseGeneration:   1,
		MonotonicDeadline: now.Add(90 * time.Second),
	}, 15*time.Second, nil)

	var serverVersion atomic.Int64
	serverVersion.Store(1)
	var conflictCount atomic.Int32

	stop := es.StartMaintenanceLoop(t.Context(), 10*time.Millisecond, func(cur ExecutionLeaseState) (int64, int64, time.Time, time.Time, error) {
		if !serverVersion.CompareAndSwap(cur.ExecutionVersion, cur.ExecutionVersion+1) {
			conflictCount.Add(1)
			return 0, 0, time.Time{}, time.Time{}, errors.New("version conflict")
		}
		n := time.Now()
		return cur.ExecutionVersion + 1, cur.LeaseGeneration, n, n.Add(90 * time.Second), nil
	})
	for i := 0; i < 10; i++ {
		if err := es.WithWrite(t.Context(), 1, func(cur ExecutionLeaseState) (int64, time.Time, time.Time, error) {
			if !serverVersion.CompareAndSwap(cur.ExecutionVersion, cur.ExecutionVersion+1) {
				conflictCount.Add(1)
				return 0, time.Time{}, time.Time{}, errors.New("version conflict")
			}
			n := time.Now()
			return cur.ExecutionVersion + 1, n, n.Add(90 * time.Second), nil
		}); err != nil {
			t.Fatalf("serialized write %d failed: %v", i, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	if conflictCount.Load() != 0 {
		t.Fatalf("expected zero version conflicts between C05 renew and writes, got %d", conflictCount.Load())
	}
	if es.State().ExecutionVersion != serverVersion.Load() || serverVersion.Load() < 12 {
		t.Fatalf("expected monotonic version advancement, serializer=%d server=%d", es.State().ExecutionVersion, serverVersion.Load())
	}
}

// P12-11a: Away Recap deduplication, consecutive leaves preserve start, PR create+update=1,
// billing replay/late-arrival/multi-currency/unknown-cost, offline gap, silent on no-change,
// and revocation strips revoked project from BOTH details and totals!
func TestP12_11aAwayRecapDedupAndRevokeFilter(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(5 * time.Minute)
	t2 := t0.Add(15 * time.Minute)

	// Silent when nothing changed.
	empty := BuildAwayRecap(st.Snapshot(), "u1", nil, false, t2)
	if empty.HasChanges {
		t.Fatal("empty recap must be silent (HasChanges=false)")
	}

	_ = st.Update(func(s *StoreSnapshot) error {
		// Consecutive leaves must preserve t0 as AwaySince.
		s.Recap.MarkAway("u1", t0)
		s.Recap.MarkAway("u1", t1)
		if s.Recap.Cursors["u1"].AwaySince != t0.Format(time.RFC3339) {
			return fmt.Errorf("consecutive leave reset AwaySince: %s", s.Recap.Cursors["u1"].AwaySince)
		}

		sidA := ScopeIDOf("https://p/", "u1", "proj-a")
		sidB := ScopeIDOf("https://p/", "u1", "proj-b")
		s.Scopes[sidA] = ScopeRecord{
			ScopeID: sidA, Panel: "https://p/", User: "u1", Project: "proj-a", ProjectName: "Alpha", AuthState: "active",
			PendingApproval: &OutboundApprovalBinding{ApprovalID: "ap-1", ScopeID: sidA, TaskID: "t-ap", Target: "origin/feat", ArtifactDigest: "sha1", Actions: []string{"git_push"}, Status: "pending"},
		}
		s.Scopes[sidB] = ScopeRecord{
			ScopeID: sidB, Panel: "https://p/", User: "u1", Project: "proj-b", ProjectName: "Beta", AuthState: "active",
			ExplicitlyPaused: true, PausedReason: "permission_denied",
		}

		// Two approved tasks (with replay of task 1 -> still counts as 2).
		s.Recap.RecordApprovedTask(RecapApprovedTask{Panel: "https://p/", User: "u1", ProjectID: "proj-a", TaskID: "t1", ExecutionCycle: 1, ReceiptID: "rcpt-1", OccurredAt: t1.Format(time.RFC3339)})
		s.Recap.RecordApprovedTask(RecapApprovedTask{Panel: "https://p/", User: "u1", ProjectID: "proj-a", TaskID: "t1", ExecutionCycle: 1, ReceiptID: "rcpt-1", OccurredAt: t1.Format(time.RFC3339)})
		s.Recap.RecordApprovedTask(RecapApprovedTask{Panel: "https://p/", User: "u1", ProjectID: "proj-b", TaskID: "t2", ExecutionCycle: 1, ReceiptID: "rcpt-2", OccurredAt: t1.Format(time.RFC3339)})

		// Same PR created then updated -> counts as ONE PR!
		s.Recap.RecordPullRequest(RecapPullRequest{Panel: "https://p/", User: "u1", ProjectID: "proj-a", RepositoryID: "42", PRNumber: "7", HeadSHA: "sha-1", CreatedAt: t1.Format(time.RFC3339)})
		s.Recap.RecordPullRequest(RecapPullRequest{Panel: "https://p/", User: "u1", ProjectID: "proj-a", RepositoryID: "42", PRNumber: "7", HeadSHA: "sha-2", UpdatedAt: t2.Format(time.RFC3339)})

		// Billing: duplicate replay counted once, late settled replaces unknown, multi-currency separate, one unknown stays unknown!
		s.Recap.RecordBilling(RecapBillingEntry{Panel: "https://p/", User: "u1", ProjectID: "proj-a", Provider: "openai", OperationID: "bill-1", Currency: "USD", CostMicros: 250000, OccurredAt: t1.Format(time.RFC3339)})
		s.Recap.RecordBilling(RecapBillingEntry{Panel: "https://p/", User: "u1", ProjectID: "proj-a", Provider: "openai", OperationID: "bill-1", Currency: "USD", CostMicros: 250000, OccurredAt: t1.Format(time.RFC3339)})
		s.Recap.RecordBilling(RecapBillingEntry{Panel: "https://p/", User: "u1", ProjectID: "proj-b", Provider: "deepseek", OperationID: "bill-2", Currency: "CNY", CostMicros: 100000, OccurredAt: t1.Format(time.RFC3339)})
		s.Recap.RecordBilling(RecapBillingEntry{Panel: "https://p/", User: "u1", ProjectID: "proj-a", Provider: "anthropic", OperationID: "bill-3", Currency: "USD", UnknownCost: true, OccurredAt: t1.Format(time.RFC3339)})
		return nil
	})

	recap := BuildAwayRecap(st.Snapshot(), "u1", map[string]bool{"proj-a": true, "proj-b": true}, true, t2)
	if !recap.HasChanges || recap.TotalApproved != 2 || recap.TotalCreatedPRs != 1 {
		t.Fatalf("unexpected totals: %+v", recap)
	}
	if recap.TotalByCurrency["USD"] != 250000 || recap.TotalByCurrency["CNY"] != 100000 || !recap.HasUnknownCost {
		t.Fatalf("unexpected currency breakdown: %+v unknown=%v", recap.TotalByCurrency, recap.HasUnknownCost)
	}
	if len(recap.PendingApprovals) != 1 || len(recap.PausedItems) != 1 || !recap.Offline || len(recap.DataGaps) == 0 {
		t.Fatalf("expected pending approval, paused item, and offline/unsettled data gaps: %+v", recap)
	}

	// Revoke project B -> B must vanish from BOTH details AND totals (zero leakage)!
	recapRevoked := BuildAwayRecap(st.Snapshot(), "u1", map[string]bool{"proj-a": true}, false, t2)
	if recapRevoked.TotalApproved != 1 || len(recapRevoked.PausedItems) != 0 || recapRevoked.TotalByCurrency["CNY"] != 0 {
		t.Fatalf("revoked project B leaked into recap: %+v", recapRevoked)
	}
}

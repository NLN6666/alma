//go:build !js

package delivery

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestStandaloneWorkerRealBinaryEndToEnd compiles and runs the real cmd/alma-delivery
// binary over --stdio-v1 against a local isolated synthetic CollabPanel MCP loopback
// server (ZERO UI loop, ZERO App, ZERO shown=true, ZERO real accounts/network).
//
// Proves on the real production process path:
// 1. Missing credentials/session -> explicit pause (session_unavailable), 0 claims.
// 2. Observe mode (away from foreground) -> Ready discovered & previewed, 0 claims/writes.
// 3. Assisted mode (human-confirmed upgrade, AcceptNewTasks, away from foreground) ->
//    Ready claimed ONCE and persisted to Preparing in runs/*.json + delivery_state.json.
// 4. Pause & Revoke over --stdio-v1 -> stops further panel writes and syncs C06 revoke.
func TestStandaloneWorkerRealBinaryEndToEnd(t *testing.T) {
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
		t.Fatalf("build cmd/alma-delivery: %v\n%s", err, out)
	}

	// Local isolated synthetic CollabPanel MCP server.
	var mu sync.Mutex
	taskState := "Ready"
	claimCalls := 0
	revokeCalls := 0
	policyCalls := 0
	var claimedExec map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cpat_synth_only" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		mu.Lock()
		v := map[string]any{}
		switch req.Params.Name {
		case "whoami":
			v = map[string]any{
				"userId": "synth-user-1",
				"token": map[string]any{
					"scopes":     []string{"panel:read", "panel:write"},
					"projectIds": []string{"synth-proj-1"},
				},
			}
		case "get_delivery_policy":
			policyCalls++
			v = map[string]any{
				"schemaVersion":     1,
				"projectId":         "synth-proj-1",
				"taskId":            "synth-task-1",
				"taskVersion":       "1",
				"assignmentVersion": "1",
				"deliverable":       "PullRequest",
				"executionEnabled":  true,
				"policy": map[string]any{
					"mode":              "Agent",
					"policyVersion":     "1",
					"assignmentVersion": "1",
					"executorMemberId":  "synth-user-1",
					"deliverable":       "PullRequest",
					"timing":            "ChecksPassed",
					"allowedActions":    []string{"read_context", "call_model", "edit_local", "run_tests", "git_commit", "git_push", "create_or_reuse_pr", "submit_review"},
					"checkMode":         "Required",
				},
			}
		case "list_ready_assignments":
			items := []map[string]any{}
			if taskState == "Ready" {
				items = append(items, map[string]any{"projectId": "synth-proj-1", "taskId": "synth-task-1"})
			}
			v = map[string]any{"schemaVersion": 1, "items": items}
		case "get_task_execution":
			v = map[string]any{
				"schemaVersion":         1,
				"projectId":             "synth-proj-1",
				"taskId":                "synth-task-1",
				"taskVersion":           "1",
				"taskState":             taskState,
				"currentExecutionCycle": "1",
				"execution":             claimedExec,
				"serverTime":            time.Now().UTC().Format(time.RFC3339),
			}
		case "claim_task_execution":
			claimCalls++
			taskState = "InProgress"
			claimedExec = map[string]any{
				"executionId":      "exec-synth-1",
				"executionCycle":   "1",
				"executionVersion": "1",
				"taskVersion":      "1",
				"memberId":         "synth-user-1",
				"deviceId":         "synth-dev-1",
				"leaseGeneration":  "1",
				"leaseExpiresAt":   time.Now().UTC().Add(90 * time.Second).Format(time.RFC3339),
				"state":            "Preparing",
			}
			v = map[string]any{"operationId": req.Params.Arguments["operationId"], "execution": claimedExec}
		case "get_operation_result":
			v = map[string]any{"schemaVersion": 1, "status": "NotFound"}
		case "revoke_execution_grant":
			revokeCalls++
			v = map[string]any{"grantId": "grant-synth-1", "grantVersion": "3", "revoked": true}
		}
		mu.Unlock()

		raw, _ := json.Marshal(v)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 1,
			"result": map[string]any{
				"content": []map[string]string{{"type": "text", "text": string(raw)}},
			},
		})
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	lockDir := filepath.Join(t.TempDir(), "locks")
	mcpPath := filepath.Join(t.TempDir(), "mcp-synth.json")
	grantPath := filepath.Join(dataDir, "collab-avatars", "grant-synth.json")
	if err := os.MkdirAll(filepath.Dir(grantPath), 0o700); err != nil {
		t.Fatal(err)
	}
	grantRaw, _ := json.Marshal(StandaloneGrantDoc{
		GrantID:      "grant-synth-1",
		GrantVersion: 1,
		AgentID:      "alma-avatar",
		DeviceID:     "synth-dev-1",
		Panel:        srv.URL + "/",
		User:         "synth-user-1",
		Project:      "synth-proj-1",
		Task:         "synth-task-1",
		ExpiresAt:    time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339),
		PilotMode:    string(PilotObserve),
		LeavePolicy:  string(LeaveAcceptNewTasks),
		Status:       "Active",
		PreauthorizedActions: map[string]bool{
			"read_context": true, "call_model": true, "edit_local": true, "run_tests": true,
			"git_commit": true, "git_push": true, "create_or_reuse_pr": true, "submit_review": true,
		},
	})
	if err := os.WriteFile(grantPath, grantRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	// Start real alma-delivery.exe --stdio-v1 process pointing to mcpPath (initially absent to test missing session!).
	cmd := exec.Command(binPath, "--stdio-v1", "--data-dir", dataDir, "--lock-dir", lockDir)
	cmd.Env = append(os.Environ(), "ALMA_AVATAR_MCP_FILE="+mcpPath)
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
	defer func() {
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = cmd.Wait()
	}()

	enc := json.NewEncoder(stdinW)
	rd := bufio.NewReader(stdoutR)

	hello := Handshake{V: 1, Kind: KindHello, UserRef: "synth-user-1", ProfileRef: "synth-prof", Generation: 1, Nonce: "nonce-e2e-1"}
	if err := enc.Encode(hello); err != nil {
		t.Fatal(err)
	}
	readyLine, err := rd.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read ready: %v stderr=%s", err, stderrBuf.String())
	}
	var ready Handshake
	if err := decodeStrictJSON(readyLine, &ready); err != nil || ready != MakeReady(hello) {
		t.Fatalf("bad ready: %+v err=%v", ready, err)
	}

	send := func(c Command) Result {
		t.Helper()
		if err := enc.Encode(c); err != nil {
			t.Fatalf("encode %s: %v", c.Action, err)
		}
		raw, err := rd.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read result for %s: %v stderr=%s", c.Action, err, stderrBuf.String())
		}
		var res Result
		if err := decodeStrictJSON(raw, &res); err != nil {
			t.Fatalf("decode result %s: %v raw=%s", c.Action, err, raw)
		}
		return res
	}

	scopeID := ScopeIDOf(srv.URL+"/", "synth-user-1", "synth-proj-1")
	regPayload, _ := json.Marshal(ScopeRecord{
		ScopeID:      scopeID,
		Panel:        srv.URL + "/",
		User:         "synth-user-1",
		Project:      "synth-proj-1",
		Task:         "synth-task-1",
		DeviceID:     "synth-dev-1",
		GrantRef:     grantPath,
		GrantVersion: 1,
		PilotMode:    PilotObserve,
		LeavePolicy:  LeaveAcceptNewTasks,
		AuthState:    "active",
	})
	if res := send(Command{V: 1, Kind: KindCommand, CommandID: "e2e-reg", ScopeRef: scopeID, ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "register_grant", Payload: regPayload}); res.Status != StatusConfirmed {
		t.Fatalf("register_grant failed: %+v", res)
	}
	// Explicitly leave foreground (zero UI open!).
	leavePayload, _ := json.Marshal(map[string]any{"windowId": "win-1", "user": "synth-user-1", "inForeground": false, "reason": LeaveReasonMinimizeToTray})
	_ = send(Command{V: 1, Kind: KindCommand, CommandID: "e2e-leave", ScopeRef: scopeID, ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "foreground_changed", Payload: leavePayload})

	// 1. Missing session/credentials -> explicit pause (session_unavailable), 0 claims!
	hintPayload, _ := json.Marshal(EventHint{ScopeID: scopeID, Stream: "project_sse", EventType: "sync.batch", TaskID: "synth-task-1"})
	_ = send(Command{V: 1, Kind: KindCommand, CommandID: "e2e-hint-nosess", ScopeRef: scopeID, ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "event_hint", Payload: hintPayload})
	stRes := send(Command{V: 1, Kind: KindCommand, CommandID: "e2e-st-1", ScopeRef: "global", ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "status", Payload: json.RawMessage(`{"user":"synth-user-1"}`)})
	var st1 EngineStatusSnapshot
	_ = json.Unmarshal(stRes.Data, &st1)
	if len(st1.Scopes) != 1 || len(st1.Scopes[0].Runs) != 1 || st1.Scopes[0].Runs[0].BlockedReason != "session_unavailable" {
		t.Fatalf("expected explicit pause on missing session, got %+v", st1.Scopes)
	}

	// Now provision isolated synthetic MCP credential file.
	mcpRaw, _ := json.Marshal([]MCPAgentConfig{{Panel: srv.URL + "/", User: "synth-user-1", Project: "synth-proj-1", Token: "cpat_synth_only"}})
	if err := os.WriteFile(mcpPath, mcpRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Observe mode with real synthetic panel -> previews plan, ZERO claims!
	_ = send(Command{V: 1, Kind: KindCommand, CommandID: "e2e-hint-observe", ScopeRef: scopeID, ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "event_hint", Payload: hintPayload})
	stRes = send(Command{V: 1, Kind: KindCommand, CommandID: "e2e-st-2", ScopeRef: "global", ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "status", Payload: json.RawMessage(`{"user":"synth-user-1"}`)})
	var st2 EngineStatusSnapshot
	_ = json.Unmarshal(stRes.Data, &st2)
	mu.Lock()
	cObs, pObs := claimCalls, policyCalls
	mu.Unlock()
	if cObs != 0 || pObs == 0 || len(st2.Scopes[0].PreviewPlans) != 1 {
		t.Fatalf("Observe mode must read policy & preview with ZERO claims: claims=%d policyCalls=%d plans=%+v", cObs, pObs, st2.Scopes[0].PreviewPlans)
	}

	// 3. Human-confirmed upgrade to Assisted (persisting upgraded disk grant just like desktop deliverySyncGrantWithConfirm)
	// -> Ready task claimed ONCE and persisted to Preparing!
	grantUpRaw, _ := json.Marshal(StandaloneGrantDoc{
		GrantID:      "grant-synth-1",
		GrantVersion: 1,
		AgentID:      "alma-avatar",
		DeviceID:     "synth-dev-1",
		Panel:        srv.URL + "/",
		User:         "synth-user-1",
		Project:      "synth-proj-1",
		Task:         "synth-task-1",
		Status:       "Active",
		PilotMode:    string(PilotAssisted),
		LeavePolicy:  string(LeaveAcceptNewTasks),
		ExpiresAt:    time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339),
		PreauthorizedActions: map[string]bool{
			"read_context": true, "call_model": true, "edit_local": true, "run_tests": true,
			"git_commit": true, "git_push": true, "create_or_reuse_pr": true, "submit_review": true,
		},
	})
	if err := os.WriteFile(grantPath, grantUpRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	upPayload, _ := json.Marshal(map[string]any{"mode": PilotAssisted, "humanConfirmed": true})
	if res := send(Command{V: 1, Kind: KindCommand, CommandID: "e2e-upgrade", ScopeRef: scopeID, ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "set_mode", Payload: upPayload}); res.Status != StatusConfirmed {
		t.Fatalf("set_mode Assisted failed: %+v", res)
	}
	_ = send(Command{V: 1, Kind: KindCommand, CommandID: "e2e-hint-assisted", ScopeRef: scopeID, ExpectedGeneration: 1, ExpectedGrantVersion: 2, Action: "event_hint", Payload: hintPayload})
	stRes = send(Command{V: 1, Kind: KindCommand, CommandID: "e2e-st-3", ScopeRef: "global", ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "status", Payload: json.RawMessage(`{"user":"synth-user-1"}`)})
	var st3 EngineStatusSnapshot
	_ = json.Unmarshal(stRes.Data, &st3)
	mu.Lock()
	cAss := claimCalls
	mu.Unlock()
	if cAss != 1 {
		t.Fatalf("Assisted mode should claim Ready task exactly once, got %d", cAss)
	}
	if len(st3.Scopes[0].Runs) == 0 || st3.Scopes[0].Runs[0].ExecutionID != "exec-synth-1" || st3.Scopes[0].Runs[0].Cycle != 1 {
		t.Fatalf("expected persisted execution exec-synth-1 in Preparing, got %+v", st3.Scopes[0].Runs)
	}

	// Verify durable full-SHA256 (64-hex) runs/*.json file was written by the standalone worker (P0-3).
	runsDir := filepath.Join(dataDir, "collab-avatars", "runs")
	entries, err := os.ReadDir(runsDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected durable run record in %s, err=%v count=%d", runsDir, err, len(entries))
	}
	if len(strings.TrimSuffix(entries[0].Name(), ".json")) != 64 {
		t.Fatalf("expected full 64-hex SHA-256 run filename, got %s", entries[0].Name())
	}

	// 4. Pause -> subsequent event makes zero additional policy/claim calls.
	if res := send(Command{V: 1, Kind: KindCommand, CommandID: "e2e-pause", ScopeRef: scopeID, ExpectedGeneration: 1, ExpectedGrantVersion: 2, Action: "pause", Payload: json.RawMessage(`{"reason":"user_paused"}`)}); res.Status != StatusConfirmed {
		t.Fatalf("pause failed: %+v", res)
	}
	mu.Lock()
	pBeforePause := policyCalls
	mu.Unlock()
	_ = send(Command{V: 1, Kind: KindCommand, CommandID: "e2e-hint-paused", ScopeRef: scopeID, ExpectedGeneration: 1, ExpectedGrantVersion: 2, Action: "event_hint", Payload: hintPayload})
	mu.Lock()
	pAfterPause := policyCalls
	mu.Unlock()
	if pAfterPause != pBeforePause {
		t.Fatalf("paused scope should not issue new panel calls: before=%d after=%d", pBeforePause, pAfterPause)
	}

	// 5. Revoke -> local immediate + C06 remote sync confirmed on synthetic panel!
	revPayload, _ := json.Marshal(map[string]string{"remoteOperationId": "op-rev-e2e-1", "reason": "member_revoked_local"})
	revRes := send(Command{V: 1, Kind: KindCommand, CommandID: "e2e-revoke", ScopeRef: scopeID, ExpectedGeneration: 1, ExpectedGrantVersion: 2, Action: "revoke", Payload: revPayload})
	if revRes.Status != StatusConfirmed {
		t.Fatalf("expected confirmed revoke with synthetic panel online, got %+v", revRes)
	}
	mu.Lock()
	rCalls := revokeCalls
	mu.Unlock()
	if rCalls != 1 {
		t.Fatalf("expected 1 C06 revoke_execution_grant call, got %d", rCalls)
	}

	// Clean stop exits worker and verifies stderr never carried protocol frames.
	if res := send(Command{V: 1, Kind: KindCommand, CommandID: "e2e-stop", ScopeRef: "global", ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "stop"}); res.Status != StatusConfirmed {
		t.Fatalf("stop failed: %+v", res)
	}
	if strings.Contains(stderrBuf.String(), `"kind":"ready"`) || strings.Contains(stderrBuf.String(), `"kind":"result"`) {
		t.Fatalf("stderr must never carry protocol frames: %s", stderrBuf.String())
	}
}

// TestStandalonePeriodicBackgroundRecheckWithoutUIEvents proves that after leaving UI,
// the sole alma-delivery engine autonomously rechecks authorized away scopes on its
// periodic timer WITHOUT any UI event_hint: pauses explicitly on missing credentials,
// and advances Ready -> Preparing once a valid scoped credential exists.
func TestStandalonePeriodicBackgroundRecheckWithoutUIEvents(t *testing.T) {
	var mu sync.Mutex
	taskState := "Ready"
	claimCalls := 0
	var claimedExec map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cpat_auto_ok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		v := map[string]any{}
		switch req.Params.Name {
		case "whoami":
			v = map[string]any{
				"userId": "u-auto",
				"token": map[string]any{
					"scopes":     []string{"panel:read", "panel:write"},
					"projectIds": []string{"p-auto"},
				},
			}
		case "get_delivery_policy":
			v = map[string]any{
				"schemaVersion":     1,
				"projectId":         "p-auto",
				"taskId":            "task-auto-1",
				"taskVersion":       "1",
				"assignmentVersion": "1",
				"deliverable":       "PullRequest",
				"executionEnabled":  true,
				"policy": map[string]any{
					"mode":              "Agent",
					"policyVersion":     "1",
					"assignmentVersion": "1",
					"executorMemberId":  "u-auto",
					"deliverable":       "PullRequest",
					"timing":            "ChecksPassed",
					"allowedActions":    []string{"read_context", "call_model", "edit_local", "run_tests", "git_commit", "git_push", "create_or_reuse_pr", "submit_review"},
					"checkMode":         "Required",
				},
			}
		case "list_ready_assignments":
			items := []map[string]any{}
			if taskState == "Ready" {
				items = append(items, map[string]any{"projectId": "p-auto", "taskId": "task-auto-1"})
			}
			v = map[string]any{"schemaVersion": 1, "items": items}
		case "get_task_execution":
			v = map[string]any{
				"schemaVersion":         1,
				"projectId":             "p-auto",
				"taskId":                "task-auto-1",
				"taskVersion":           "1",
				"taskState":             taskState,
				"currentExecutionCycle": "1",
				"execution":             claimedExec,
				"serverTime":            time.Now().UTC().Format(time.RFC3339),
			}
		case "claim_task_execution":
			claimCalls++
			taskState = "InProgress"
			claimedExec = map[string]any{
				"executionId":      "exec-auto-1",
				"executionCycle":   "1",
				"executionVersion": "1",
				"taskVersion":      "1",
				"memberId":         "u-auto",
				"deviceId":         "dev-auto",
				"leaseGeneration":  "1",
				"leaseExpiresAt":   time.Now().UTC().Add(90 * time.Second).Format(time.RFC3339),
				"state":            "Preparing",
			}
			v = map[string]any{"operationId": req.Params.Arguments["operationId"], "execution": claimedExec}
		case "get_operation_result":
			v = map[string]any{"schemaVersion": 1, "status": "NotFound"}
		}
		mu.Unlock()
		raw, _ := json.Marshal(v)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     1,
			"result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(raw)}}},
		})
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	storeDir := filepath.Join(dataDir, "collab-avatars")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mcpPath := filepath.Join(dataDir, "mcp-missing-first.json")
	t.Setenv("ALMA_AVATAR_MCP_FILE", mcpPath)
	st, err := OpenStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	bridge := &RuntimeBridge{
		StoreDir:   storeDir,
		HTTPClient: srv.Client(),
	}
	runner := NewStandaloneRunner(StandaloneRunnerConfig{
		Store:      st,
		Bridge:     bridge,
		StoreDir:   storeDir,
		HTTPClient: srv.Client(),
	})
	eng, err := NewEngine(EngineConfig{
		Store:                   st,
		Executor:                runner,
		RevokeSyncer:            bridge,
		PeriodicRecheckInterval: 35 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	grantPath := filepath.Join(storeDir, "grant-auto.json")
	grantRaw, _ := json.Marshal(StandaloneGrantDoc{
		GrantID:      "grant-auto-1",
		GrantVersion: 1,
		AgentID:      "alma-avatar",
		DeviceID:     "dev-auto",
		Panel:        srv.URL + "/",
		User:         "u-auto",
		Project:      "p-auto",
		Task:         "task-auto-1",
		ExpiresAt:    time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339),
		PilotMode:    string(PilotAssisted),
		LeavePolicy:  string(LeaveAcceptNewTasks),
		Status:       "Active",
		PreauthorizedActions: map[string]bool{
			"read_context": true, "call_model": true, "edit_local": true, "run_tests": true,
		},
	})
	if err := os.WriteFile(grantPath, grantRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	sid := ScopeIDOf(srv.URL+"/", "u-auto", "p-auto")
	if _, err := eng.RegisterScope(ScopeRecord{
		ScopeID:      sid,
		Panel:        srv.URL + "/",
		User:         "u-auto",
		Project:      "p-auto",
		Task:         "task-auto-1",
		DeviceID:     "dev-auto",
		GrantRef:     grantPath,
		GrantVersion: 1,
		PilotMode:    PilotAssisted,
		LeavePolicy:  LeaveAcceptNewTasks,
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng.Start(ctx)
	defer eng.Stop()

	// Phase 1: ZERO UI event_hint; credentials missing -> periodic recheck explicitly records session_unavailable.
	deadline := time.Now().Add(2 * time.Second)
	pausedForSession := false
	for time.Now().Before(deadline) {
		snap := eng.StatusSnapshot("u-auto")
		if len(snap.Scopes) == 1 && len(snap.Scopes[0].Runs) == 1 && snap.Scopes[0].Runs[0].BlockedReason == "session_unavailable" {
			pausedForSession = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !pausedForSession {
		t.Fatalf("expected autonomous periodic recheck to pause explicitly on missing session, got %+v", eng.StatusSnapshot("u-auto"))
	}

	// Phase 2: Provision valid scoped credential and clear degraded reason; ZERO UI event_hint ->
	// periodic recheck autonomously claims Ready task into Preparing!
	mcpRaw, _ := json.Marshal([]MCPAgentConfig{{Panel: srv.URL + "/", User: "u-auto", Project: "p-auto", Token: "cpat_auto_ok"}})
	if err := os.WriteFile(mcpPath, mcpRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = st.Update(func(snap *StoreSnapshot) error {
		sc := snap.Scopes[sid]
		sc.DegradedReason = ""
		sc.LastVerifiedAt = ""
		snap.Scopes[sid] = sc
		return nil
	})
	deadline = time.Now().Add(2 * time.Second)
	advanced := false
	for time.Now().Before(deadline) {
		snap := eng.StatusSnapshot("u-auto")
		if len(snap.Scopes) == 1 && len(snap.Scopes[0].Runs) == 1 && snap.Scopes[0].Runs[0].ExecutionID == "exec-auto-1" {
			advanced = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	c := claimCalls
	mu.Unlock()
	if !advanced || c != 1 {
		t.Fatalf("expected autonomous periodic recheck to claim Ready task once without UI events: advanced=%v claims=%d snap=%+v", advanced, c, eng.StatusSnapshot("u-auto"))
	}
}

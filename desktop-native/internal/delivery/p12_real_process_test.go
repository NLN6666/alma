//go:build !js

package delivery

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

func buildRealAlmaDeliveryBinary(t *testing.T) string {
	t.Helper()
	binName := "alma-delivery"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	cmd := exec.Command("go", "build", "-o", binPath, "../../cmd/alma-delivery")
	cmd.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build alma-delivery failed: %v\n%s", err, string(out))
	}
	return binPath
}

type realWorkerProc struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  *bufio.Writer
	stdout *bufio.Reader
	stderr *bytes.Buffer
	mu     sync.Mutex
}

func startRealWorker(t *testing.T, binPath string, extraEnv []string, dataDir, lockDir, userRef, profileRef string, gen int64) *realWorkerProc {
	t.Helper()
	cmd := exec.Command(binPath, "--stdio-v1", "--data-dir", dataDir, "--lock-dir", lockDir)
	cmd.Env = append(os.Environ(),
		"ALMA_DATA_DIR="+dataDir,
		"ALMA_DELIVERY_USER_REF="+userRef,
		"ALMA_DELIVERY_PROFILE_REF="+profileRef,
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	inPipe, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start alma-delivery: %v", err)
	}

	p := &realWorkerProc{
		t:      t,
		cmd:    cmd,
		stdin:  bufio.NewWriter(inPipe),
		stdout: bufio.NewReader(outPipe),
		stderr: &stderrBuf,
	}
	hello := Handshake{
		V:          ProtocolVersion,
		Kind:       KindHello,
		UserRef:    userRef,
		ProfileRef: profileRef,
		Generation: gen,
		Nonce:      "nonce-p12-" + fmt.Sprint(gen),
	}
	b, _ := json.Marshal(hello)
	_, _ = p.stdin.Write(append(b, '\n'))
	_ = p.stdin.Flush()
	raw, err := p.stdout.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read ready: %v stderr=%s", err, p.stderr.String())
	}
	var ready Handshake
	if err := decodeStrictJSON(bytes.TrimSpace(raw), &ready); err != nil {
		t.Fatalf("decode ready: %v raw=%s", err, string(raw))
	}
	if ready != MakeReady(hello) {
		t.Fatalf("ready mismatch: got %+v want %+v", ready, MakeReady(hello))
	}
	t.Cleanup(func() {
		_ = inPipe.Close()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})
	return p
}

func (p *realWorkerProc) send(c Command) Result {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, _ := json.Marshal(c)
	if _, err := p.stdin.Write(append(b, '\n')); err != nil {
		p.t.Fatalf("write %s: %v stderr=%s", c.Action, err, p.stderr.String())
	}
	if err := p.stdin.Flush(); err != nil {
		p.t.Fatalf("flush %s: %v stderr=%s", c.Action, err, p.stderr.String())
	}
	raw, err := p.stdout.ReadBytes('\n')
	if err != nil {
		p.t.Fatalf("read result %s: %v stderr=%s", c.Action, err, p.stderr.String())
	}
	var res Result
	if err := decodeStrictJSON(bytes.TrimSpace(raw), &res); err != nil {
		p.t.Fatalf("decode result %s: %v raw=%s", c.Action, err, string(raw))
	}
	return res
}

// TestP12RealProcessStdioEventSessionPriorityAndTimedGate exercises the REAL
// compiled alma-delivery.exe --stdio-v1 binary aligned 1:1 with Echo's server-go
// deliveryevents.Broker & delivery_p12.go (ZERO duplicate proxy, ZERO UI, ZERO manual StepOnce):
//   - boot reconcile barrier (0 claims before reconcile_done)
//   - async event_hint pushed over stdio-v1 with durable cursor/snapshotVersion
//   - Observe (0 claims) vs Assisted (1 claim -> Preparing) vs Boot-Paused (0 calls)
//   - Main Bot set_priority (0..100 valid; out-of-range rejected)
//   - session_state expired -> stale epoch conflict -> active reconnect rescan + cursor preserved (B08)
//   - timed gate (dueAt in future -> 0 claims early, automatic wake after dueAt, B07)
//   - single-instance lock conflict + sanitizedChildEnv secret stripping.
func TestP12RealProcessStdioEventSessionPriorityAndTimedGate(t *testing.T) {
	binPath := buildRealAlmaDeliveryBinary(t)

	// Verify sanitizedChildEnv strips all sensitive control/completion tokens from child commands.
	t.Setenv("ALMA_DELIVERY_COMPLETION_TOKEN", "secret-comp-tok")
	t.Setenv("ALMA_DELIVERY_CONTROL_TOKEN", "secret-ctrl-tok")
	t.Setenv("ALMA_GO_SECRET", "secret-go-tok")
	t.Setenv("ALMA_SERVER_URL", "http://127.0.0.1:9999")
	for _, kv := range sanitizedChildEnv(true) {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "ALMA_DELIVERY_COMPLETION_TOKEN", "ALMA_DELIVERY_CONTROL_TOKEN", "ALMA_GO_SECRET", "ALMA_SERVER_URL":
			t.Fatalf("sanitizedChildEnv leaked %s into child tool environment", k)
		}
	}

	// Isolated synthetic CollabPanel MCP server tracking per-project calls.
	var mu sync.Mutex
	policyCalls := map[string]int{}
	claimCalls := map[string]int{}
	taskState := map[string]string{
		"proj-obs":   "Ready",
		"proj-ass":   "Locked",
		"proj-pause": "Ready",
		"proj-timed": "Ready",
	}

	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		proj, _ := req.Params.Arguments["projectId"].(string)
		task, _ := req.Params.Arguments["taskId"].(string)
		mu.Lock()
		defer mu.Unlock()

		var v map[string]any
		switch req.Params.Name {
		case "whoami":
			tokProj := map[string]string{
				"Bearer cpat_obs":   "proj-obs",
				"Bearer cpat_ass":   "proj-ass",
				"Bearer cpat_pause": "proj-pause",
				"Bearer cpat_timed": "proj-timed",
			}[r.Header.Get("Authorization")]
			v = map[string]any{
				"userId": "u-p12",
				"token":  map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{tokProj}},
			}
		case "list_ready_assignments":
			items := []map[string]any{}
			if taskState[proj] == "Ready" {
				items = append(items, map[string]any{"projectId": proj, "taskId": "task-" + proj})
			}
			v = map[string]any{"schemaVersion": 1, "items": items}
		case "get_delivery_policy":
			policyCalls[proj]++
			v = map[string]any{
				"schemaVersion": 1, "projectId": proj, "taskId": task, "taskVersion": "1", "assignmentVersion": "1",
				"deliverable": "PullRequest", "executionEnabled": true,
				"policy": map[string]any{
					"mode": "Agent", "policyVersion": "1", "assignmentVersion": "1", "deliverable": "PullRequest",
					"executorMemberId": "u-p12", "allowedActions": []string{"read_context", "claim", "generate_code", "run_tests"},
				},
			}
		case "get_task_execution":
			st := taskState[proj]
			var execObj any
			if st == "InProgress" {
				execObj = map[string]any{
					"executionId": "exec-" + proj, "executionCycle": "1", "executionVersion": "1",
					"memberId": "u-p12", "deviceId": "dev-p12", "leaseGeneration": "1",
					"leaseExpiresAt": time.Now().UTC().Add(2 * time.Minute).Format(time.RFC3339), "state": "Preparing",
				}
			}
			v = map[string]any{
				"schemaVersion": 1, "projectId": proj, "taskId": task, "taskVersion": "1",
				"taskState": st, "currentExecutionCycle": "1", "execution": execObj,
				"serverTime": time.Now().UTC().Format(time.RFC3339),
			}
		case "claim_task_execution":
			claimCalls[proj]++
			taskState[proj] = "InProgress"
			v = map[string]any{"execution": map[string]any{
				"executionId": "exec-" + proj, "executionCycle": "1", "executionVersion": "1",
				"memberId": "u-p12", "deviceId": "dev-p12", "leaseGeneration": "1",
				"leaseExpiresAt": time.Now().UTC().Add(2 * time.Minute).Format(time.RFC3339), "state": "Preparing",
			}}
		default:
			v = map[string]any{"ok": true}
		}
		payload, _ := json.Marshal(v)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(payload)}}}})
	}))
	defer panelSrv.Close()

	dataDir := t.TempDir()
	lockDir := filepath.Join(dataDir, "locks")
	storeDir := filepath.Join(dataDir, "collab-avatars")
	_ = os.MkdirAll(storeDir, 0o700)

	panelURL := panelSrv.URL + "/"
	writeGrant := func(proj string, mode PilotMode) string {
		g := defaultValidGrant(panelURL, "u-p12", proj, "task-"+proj, "dev-p12")
		g.PilotMode = string(mode)
		g.LeavePolicy = string(LeaveAcceptNewTasks)
		gp := filepath.Join(storeDir, "grant-"+proj+".json")
		if err := saveStandaloneGrant(gp, g); err != nil {
			t.Fatalf("save grant %s: %v", proj, err)
		}
		return gp
	}
	gpObs := writeGrant("proj-obs", PilotObserve)
	gpAss := writeGrant("proj-ass", PilotAssisted)
	gpPause := writeGrant("proj-pause", PilotAssisted)

	mcpPath := filepath.Join(dataDir, "mcp-p12.json")
	mcpRaw, _ := json.Marshal([]MCPAgentConfig{
		{Panel: panelURL, User: "u-p12", Project: "proj-obs", Token: "cpat_obs"},
		{Panel: panelURL, User: "u-p12", Project: "proj-ass", Token: "cpat_ass"},
		{Panel: panelURL, User: "u-p12", Project: "proj-pause", Token: "cpat_pause"},
		{Panel: panelURL, User: "u-p12", Project: "proj-timed", Token: "cpat_timed"},
	})
	_ = os.WriteFile(mcpPath, mcpRaw, 0o600)

	worker := startRealWorker(t, binPath, []string{
		"ALMA_AVATAR_MCP_FILE=" + mcpPath,
	}, dataDir, lockDir, "user-p12", "profile-p12", 1)

	// Single-instance lock negative check.
	dupCmd := exec.Command(binPath, "--stdio-v1", "--data-dir", dataDir, "--lock-dir", lockDir)
	dupCmd.Env = append(os.Environ(), "ALMA_DATA_DIR="+dataDir, "ALMA_DELIVERY_USER_REF=user-p12", "ALMA_DELIVERY_PROFILE_REF=profile-p12")
	helloBytes, _ := json.Marshal(Handshake{V: 1, Kind: KindHello, UserRef: "user-p12", ProfileRef: "profile-p12", Generation: 1, Nonce: "dup"})
	dupCmd.Stdin = bytes.NewReader(append(helloBytes, '\n'))
	if out, err := dupCmd.CombinedOutput(); err == nil {
		t.Fatalf("expected second worker instance to fail lock, output=%s", string(out))
	}

	regScope := func(cid, proj, grantPath string, mode PilotMode, paused bool) string {
		sid := ScopeIDOf(panelURL, "u-p12", proj)
		raw, _ := json.Marshal(ScopeRecord{
			ScopeID: sid, Panel: panelURL, User: "u-p12", Project: proj, Task: "task-" + proj,
			DeviceID: "dev-p12", GrantRef: grantPath, GrantVersion: 1, PanelGrantVersion: 1,
			PilotMode: mode, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active", ExplicitlyPaused: paused,
		})
		res := worker.send(Command{V: 1, Kind: KindCommand, CommandID: cid, ScopeRef: sid, ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "register_grant", Payload: raw})
		if res.Status != StatusConfirmed {
			t.Fatalf("register_grant %s failed: %+v", proj, res)
		}
		return sid
	}
	sidObs := regScope("boot-reg-obs", "proj-obs", gpObs, PilotObserve, false)
	sidAss := regScope("boot-reg-ass", "proj-ass", gpAss, PilotAssisted, false)
	_ = regScope("boot-reg-pause", "proj-pause", gpPause, PilotAssisted, true)

	// Boot reconcile barrier: 0 panel calls before reconcile_done!
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	preCalls := policyCalls["proj-obs"] + policyCalls["proj-ass"] + policyCalls["proj-pause"] + claimCalls["proj-ass"]
	mu.Unlock()
	if preCalls != 0 {
		t.Fatalf("boot reconcile barrier violated: %d panel calls before reconcile_done", preCalls)
	}

	recRes := worker.send(Command{V: 1, Kind: KindCommand, CommandID: "boot-reconcile-done", ScopeRef: "global", ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "reconcile_done"})
	if recRes.Status != StatusConfirmed {
		t.Fatalf("reconcile_done failed: %+v", recRes)
	}
	var recAck struct {
		Reconciled bool `json:"reconciled"`
		Running    bool `json:"running"`
	}
	_ = json.Unmarshal(recRes.Data, &recAck)
	if !recAck.Reconciled || !recAck.Running {
		t.Fatalf("expected reconciled=true running=true, got %+v", recAck)
	}

	// Main Bot set_priority contract (0..100 valid; 101 rejected).
	badPrio := worker.send(Command{V: 1, Kind: KindCommand, CommandID: "prio-bad", ScopeRef: sidAss, ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "set_priority", Payload: json.RawMessage(`{"priority":101}`)})
	if badPrio.Status != StatusRejected {
		t.Fatalf("out-of-range priority must be rejected, got %+v", badPrio)
	}
	okPrio := worker.send(Command{V: 1, Kind: KindCommand, CommandID: "prio-ok", ScopeRef: sidAss, ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "set_priority", Payload: json.RawMessage(`{"priority":80}`)})
	if okPrio.Status != StatusConfirmed {
		t.Fatalf("valid priority=80 failed: %+v", okPrio)
	}

	// Simulate Echo's deliveryevents.Broker pushing async event_hint over stdio-v1!
	mu.Lock()
	taskState["proj-ass"] = "Ready"
	mu.Unlock()
	evObs, _ := json.Marshal(EventHint{ScopeID: sidObs, Stream: "project_sse", EventType: "sync.batch", Cursor: "cur-obs-1", SnapshotVersion: 2, TaskID: "task-proj-obs", Async: true})
	evAss, _ := json.Marshal(EventHint{ScopeID: sidAss, Stream: "project_sse", EventType: "sync.batch", Cursor: "cur-ass-1", SnapshotVersion: 2, TaskID: "task-proj-ass", Async: true})
	_ = worker.send(Command{V: 1, Kind: KindCommand, CommandID: "broker-ev-obs", ScopeRef: sidObs, ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "event_hint", Payload: evObs})
	_ = worker.send(Command{V: 1, Kind: KindCommand, CommandID: "broker-ev-ass", ScopeRef: sidAss, ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "event_hint", Payload: evAss})

	waitUntil := func(timeout time.Duration, cond func() bool) bool {
		dl := time.Now().Add(timeout)
		for time.Now().Before(dl) {
			if cond() {
				return true
			}
			time.Sleep(25 * time.Millisecond)
		}
		return cond()
	}
	if !waitUntil(4*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return claimCalls["proj-ass"] == 1 && policyCalls["proj-obs"] >= 1
	}) {
		mu.Lock()
		t.Fatalf("stdio event_hint away execution did not complete: claims=%+v policy=%+v stderr=%s", claimCalls, policyCalls, worker.stderr.String())
	}
	mu.Lock()
	if claimCalls["proj-obs"] != 0 || claimCalls["proj-pause"] != 0 {
		t.Fatalf("Observe and Paused projects must have 0 claims: %+v", claimCalls)
	}
	mu.Unlock()

	// Session expiry -> stale epoch rejected -> active reconnect rescan with durable cursor (B08).
	expRes := worker.send(Command{
		V: 1, Kind: KindCommand, CommandID: "sess-exp-1", ScopeRef: sidObs,
		ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "session_state",
		Payload: json.RawMessage(`{"state":"expired","sessionEpoch":2,"cursor":"cur-obs-1","reason":"sse_auth_failed"}`),
	})
	if expRes.Status != StatusConfirmed {
		t.Fatalf("session_state expired failed: %+v", expRes)
	}
	staleRes := worker.send(Command{
		V: 1, Kind: KindCommand, CommandID: "sess-stale-1", ScopeRef: sidObs,
		ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "session_state",
		Payload: json.RawMessage(`{"state":"active","sessionEpoch":1,"reason":"stale_replay"}`),
	})
	if staleRes.Status != StatusConflict {
		t.Fatalf("stale sessionEpoch must conflict, got %+v", staleRes)
	}
	mu.Lock()
	obsBefore := policyCalls["proj-obs"]
	mu.Unlock()
	_ = worker.send(Command{
		V: 1, Kind: KindCommand, CommandID: "hint-while-expired", ScopeRef: sidObs,
		ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "event_hint",
		Payload: json.RawMessage(`{"eventType":"sync.batch","taskId":"task-proj-obs","async":true}`),
	})
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	if policyCalls["proj-obs"] != obsBefore {
		t.Fatalf("expired session must make 0 panel calls: before=%d after=%d", obsBefore, policyCalls["proj-obs"])
	}
	mu.Unlock()

	actRes := worker.send(Command{
		V: 1, Kind: KindCommand, CommandID: "sess-act-1", ScopeRef: sidObs,
		ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "session_state",
		Payload: json.RawMessage(`{"state":"active","sessionEpoch":3,"cursor":"cur-obs-2","snapshotVersion":3,"needsFullSync":true,"reason":"reauthenticated"}`),
	})
	if actRes.Status != StatusConfirmed {
		t.Fatalf("session_state active failed: %+v", actRes)
	}
	if !waitUntil(3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return policyCalls["proj-obs"] > obsBefore
	}) {
		t.Fatalf("session reconnect did not trigger automatic full rescan")
	}

	// Timed gate (B07): schedule future dueAt -> 0 claims early -> automatic wake after dueAt!
	gpTimed := writeGrant("proj-timed", PilotAssisted)
	sidTimed := regScope("reg-timed", "proj-timed", gpTimed, PilotAssisted, false)
	fgOn, _ := json.Marshal(map[string]any{"windowId": "w-timed", "user": "u-p12", "inForeground": true, "leaseSeconds": 45})
	_ = worker.send(Command{V: 1, Kind: KindCommand, CommandID: "fg-timed-on", ScopeRef: sidTimed, ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "foreground_changed", Payload: fgOn})
	fgOff, _ := json.Marshal(map[string]any{"windowId": "w-timed", "user": "u-p12", "inForeground": false, "reason": LeaveReasonSwitchChat})
	_ = worker.send(Command{V: 1, Kind: KindCommand, CommandID: "fg-timed-off", ScopeRef: sidTimed, ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "foreground_changed", Payload: fgOff})
	dueAt := time.Now().UTC().Add(1200 * time.Millisecond).Format(time.RFC3339)
	tgPayload, _ := json.Marshal(EventHint{ScopeID: sidTimed, Stream: "timer", EventType: "timed_gate", TaskID: "task-proj-timed", DueAt: dueAt, Reason: "not_before_gate"})
	tgRes := worker.send(Command{V: 1, Kind: KindCommand, CommandID: "timed-gate-1", ScopeRef: sidTimed, ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "event_hint", Payload: tgPayload})
	if tgRes.Status != StatusAccepted {
		t.Fatalf("timed_gate hint failed: %+v", tgRes)
	}
	time.Sleep(250 * time.Millisecond)
	mu.Lock()
	earlyTimedClaims := claimCalls["proj-timed"]
	mu.Unlock()
	if earlyTimedClaims != 0 {
		t.Fatalf("timed gate fired early before dueAt: claims=%d", earlyTimedClaims)
	}
	if !waitUntil(4*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return claimCalls["proj-timed"] == 1
	}) {
		mu.Lock()
		t.Fatalf("timed gate did not wake and claim after dueAt: claims=%d stderr=%s", claimCalls["proj-timed"], worker.stderr.String())
	}

	_ = worker.send(Command{V: 1, Kind: KindCommand, CommandID: "stop-all-p12", ScopeRef: "global", ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "stop"})
	if strings.Contains(worker.stderr.String(), `"kind":"ready"`) || strings.Contains(worker.stderr.String(), `"kind":"result"`) {
		t.Fatalf("stderr must never carry protocol frames: %s", worker.stderr.String())
	}
}

// TestP12RealProcessSameCycleDoneRoomWritebackAndCompensation proves B21 on the
// real alma-delivery.exe binary aligned 1:1 with Echo's /api/delivery/rooms/... route:
//   - Requires ephemeral ALMA_DELIVERY_COMPLETION_TOKEN via X-Alma-Delivery-Completion
//     (NEVER X-Alma-Delivery-Token).
//   - Sends exact body {key, receipt, goal, owner, version, cycle, panelStatus:"Done", taskId, executionId}.
//   - Attempt 1 returns 503 pending_verify (verifier unavailable) -> worker stays in CompletingGoal.
//   - Attempt 2 returns 200 with mismatched receipt -> rejected! Stays in CompletingGoal.
//   - Attempt 3 returns 200 with ok=true, status="applied", matching roomId/goalTaskId/cycle/receipt
//     -> transitions to Completed + records AwayRecap with 0 panel write replays!
//   - Mismatched execution cycle pauses with done_cycle_mismatch and 0 Room POSTs.
func TestP12RealProcessSameCycleDoneRoomWritebackAndCompensation(t *testing.T) {
	binPath := buildRealAlmaDeliveryBinary(t)
	const compToken = "ephemeral-completion-only-tok-p12"

	var roomMu sync.Mutex
	var roomAttempts int
	var receipts []string
	var panelWrites atomic.Int32
	var doneCycle atomic.Int64
	doneCycle.Store(1)

	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var v map[string]any
		switch req.Params.Name {
		case "whoami":
			v = map[string]any{"userId": "u-room", "token": map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{"proj-room"}}}
		case "get_delivery_policy":
			v = map[string]any{
				"schemaVersion": 1, "projectId": "proj-room", "taskId": "task-room-1", "taskVersion": "7", "assignmentVersion": "1",
				"deliverable": "PullRequest", "executionEnabled": true,
				"policy": map[string]any{
					"mode": "Agent", "policyVersion": "1", "assignmentVersion": "1", "deliverable": "PullRequest",
					"executorMemberId": "u-room", "allowedActions": []string{"read_context", "claim", "submit_review"},
				},
			}
		case "get_task_execution":
			v = map[string]any{
				"schemaVersion": 1, "projectId": "proj-room", "taskId": "task-room-1", "taskVersion": "7",
				"taskState": "Done", "currentExecutionCycle": fmt.Sprint(doneCycle.Load()),
				"serverTime": time.Now().UTC().Format(time.RFC3339),
			}
		default:
			panelWrites.Add(1)
			v = map[string]any{"ok": true}
		}
		payload, _ := json.Marshal(v)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(payload)}}}})
	}))
	defer panelSrv.Close()

	dataDir := t.TempDir()
	lockDir := filepath.Join(dataDir, "locks")
	storeDir := filepath.Join(dataDir, "collab-avatars")
	_ = os.MkdirAll(filepath.Join(storeDir, "runs"), 0o700)

	panelURL := panelSrv.URL + "/"
	swarmPath := filepath.Join(dataDir, "swarm_policy.json")
	swarmRaw, _ := json.Marshal([]map[string]any{{
		"panel": panelURL, "user": "u-room", "project": "proj-room", "roomId": "room-alpha",
		"goalTasks": map[string]string{"task-room-1": "gtask-1"},
	}})
	if err := os.WriteFile(swarmPath, swarmRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	digestOf := func(parts ...string) string {
		s := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
		return hex.EncodeToString(s[:])
	}
	expectedPolicyDigest := digestOf(swarmPath, string(swarmRaw))
	expectedBindingDigest := digestOf("project-task-v1", panelURL, "u-room", "proj-room", "task-room-1", "room-alpha", "gtask-1")

	var routeViolations atomic.Int32
	roomSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/delivery/rooms/room-alpha/goal/tasks/gtask-1/project-completion" {
			routeViolations.Add(1)
			http.Error(w, "wrong route: "+r.URL.Path, http.StatusNotFound)
			return
		}
		if r.Header.Get("X-Alma-Delivery-Completion") != compToken || r.Header.Get("X-Alma-Delivery-Token") != "" {
			routeViolations.Add(1)
			http.Error(w, "forbidden completion auth", http.StatusForbidden)
			return
		}
		var body struct {
			Key struct {
				InstanceID string `json:"instanceId"`
				UserID     string `json:"userId"`
				ProjectID  string `json:"projectId"`
				DeviceID   string `json:"deviceId"`
			} `json:"key"`
			Receipt     string `json:"receipt"`
			Goal        string `json:"goal"`
			Owner       string `json:"owner"`
			Version     string `json:"version"`
			Cycle       int64  `json:"cycle"`
			PanelStatus string `json:"panelStatus"`
			TaskID      string `json:"taskId"`
			ExecutionID string `json:"executionId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if body.Key.UserID != "u-room" || body.Key.ProjectID != "proj-room" || body.Key.DeviceID != "dev-room" ||
			body.PanelStatus != "Done" || body.TaskID != "task-room-1" || body.ExecutionID != "exec-room-1" || body.Cycle != 1 {
			routeViolations.Add(1)
			http.Error(w, "invalid completion body", http.StatusBadRequest)
			return
		}
		// B21 / GRP07: Verify exact 64-hex receipt AND matching 64-byte .done proof file
		// identical to server-go/internal/bots/project_tasks.go!
		if len(body.Receipt) != 64 {
			routeViolations.Add(1)
			http.Error(w, "receipt must be exact 64 hex chars", http.StatusConflict)
			return
		}
		if _, herr := hex.DecodeString(body.Receipt); herr != nil || strings.ToLower(body.Receipt) != body.Receipt {
			routeViolations.Add(1)
			http.Error(w, "receipt must be lowercase hex", http.StatusConflict)
			return
		}
		proofPath := filepath.Join(swarmPath+".usage", body.Receipt+".done")
		proofBytes, perr := os.ReadFile(proofPath)
		wantProof := digestOf("project-done-v1", body.Receipt, expectedPolicyDigest, expectedBindingDigest, body.Goal, body.Owner, body.Version)
		if perr != nil || string(proofBytes) != wantProof {
			routeViolations.Add(1)
			http.Error(w, "invalid or missing .done proof file", http.StatusConflict)
			return
		}
		roomMu.Lock()
		roomAttempts++
		attempt := roomAttempts
		receipts = append(receipts, body.Receipt)
		roomMu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch attempt {
		case 1:
			// Simulate Echo 503 when verifier is unconfigured -> worker MUST pause in CompletingGoal!
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": false, "status": "pending_verify",
				"roomId": "room-alpha", "goalTaskId": "gtask-1", "cycle": 1, "receipt": body.Receipt,
			})
		case 2:
			// Simulate spoofed/mismatched receipt in 200 -> worker MUST reject and keep compensating!
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "status": "applied",
				"roomId": "room-alpha", "goalTaskId": "gtask-1", "cycle": 1, "receipt": "rcpt_wrong",
			})
		default:
			// Authoritative applied verification matching all fields!
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "status": "applied",
				"roomId": "room-alpha", "goalTaskId": "gtask-1", "cycle": 1, "receipt": body.Receipt,
			})
		}
	}))
	defer roomSrv.Close()

	grantPath := filepath.Join(storeDir, "grant-room.json")
	grantRaw, _ := json.Marshal(map[string]any{
		"grantId": "g-room-1", "grantVersion": 1, "agentId": "ag-room", "deviceId": "dev-room",
		"panel": panelURL, "user": "u-room", "project": "proj-room", "task": "task-room-1",
		"status": "Active", "pilotMode": "Autonomous", "leavePolicy": "AcceptNewTasks",
		"expiresAt": time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339),
		"preauthorizedActions": map[string]bool{"read_context": true, "claim": true, "submit_review": true},
		"projectBot": map[string]any{
			"room": "room-alpha", "goal": "goal-1", "goalTaskId": "gtask-1", "policy": expectedPolicyDigest,
			"bot": map[string]any{"id": "bot-null"},
		},
	})
	_ = os.WriteFile(grantPath, grantRaw, 0o600)

	runSum := sha256.Sum256([]byte(strings.Join([]string{panelURL, "u-room", "proj-room", "task-room-1"}, "\x00")))
	runPath := filepath.Join(storeDir, "runs", hex.EncodeToString(runSum[:])+".json")
	seedRun := StandaloneRunRecord{
		GrantID: "g-room-1", Panel: panelURL, User: "u-room", Project: "proj-room", Task: "task-room-1",
		DeviceID: "dev-room", LocalState: "WaitingReview", ExecutionID: "exec-room-1",
		ExecutionCycle: 1, ExecutionVersion: 3, LeaseGeneration: 1, SubmissionID: "sub-1",
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	seedRaw, _ := json.Marshal(seedRun)
	_ = os.WriteFile(runPath, seedRaw, 0o600)

	mcpPath := filepath.Join(dataDir, "mcp-room.json")
	mcpRaw, _ := json.Marshal([]MCPAgentConfig{{Panel: panelURL, User: "u-room", Project: "proj-room", Token: "cpat_room"}})
	_ = os.WriteFile(mcpPath, mcpRaw, 0o600)

	worker := startRealWorker(t, binPath, []string{
		"ALMA_AVATAR_MCP_FILE=" + mcpPath,
		"ALMA_SERVER_URL=" + roomSrv.URL,
		"ALMA_DELIVERY_COMPLETION_TOKEN=" + compToken,
		"ALMA_SWARM_FILE=" + swarmPath,
	}, dataDir, lockDir, "user-room", "profile-room", 1)

	sid := ScopeIDOf(panelURL, "u-room", "proj-room")
	regRaw, _ := json.Marshal(ScopeRecord{
		ScopeID: sid, Panel: panelURL, User: "u-room", Project: "proj-room", Task: "task-room-1",
		DeviceID: "dev-room", GrantRef: grantPath, GrantVersion: 1, PanelGrantVersion: 1,
		PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active",
	})
	if res := worker.send(Command{V: 1, Kind: KindCommand, CommandID: "room-reg", ScopeRef: sid, ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "register_grant", Payload: regRaw}); res.Status != StatusConfirmed {
		t.Fatalf("register_grant failed: %+v", res)
	}
	if res := worker.send(Command{V: 1, Kind: KindCommand, CommandID: "room-reconcile", ScopeRef: "global", ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "reconcile_done"}); res.Status != StatusConfirmed {
		t.Fatalf("reconcile_done failed: %+v", res)
	}

	_ = worker.send(Command{
		V: 1, Kind: KindCommand, CommandID: "room-done-ev", ScopeRef: sid,
		ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "event_hint",
		Payload: json.RawMessage(`{"eventType":"sync.batch","taskId":"task-room-1","async":true}`),
	})

	// Attempt 1 (503) -> 1s backoff -> Attempt 2 (wrong receipt) -> 2s backoff -> Attempt 3 (applied 200)!
	dl := time.Now().Add(10 * time.Second)
	var finalRun StandaloneRunRecord
	for time.Now().Before(dl) {
		if r, ok, err := loadStandaloneRun(runPath); err == nil && ok && r.LocalState == "Completed" {
			finalRun = r
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if finalRun.LocalState != "Completed" || finalRun.PendingGoalCompletion != nil {
		cur, _, _ := loadStandaloneRun(runPath)
		t.Fatalf("expected Completed after authoritative Room compensation, got run=%+v stderr=%s", cur, worker.stderr.String())
	}
	if routeViolations.Load() != 0 {
		t.Fatalf("room completion route/header/body contract violated %d times", routeViolations.Load())
	}
	roomMu.Lock()
	attempts := roomAttempts
	gotReceipts := append([]string(nil), receipts...)
	roomMu.Unlock()
	if attempts != 3 {
		t.Fatalf("expected exactly 3 Room POSTs (503, bad-receipt, applied-200), got %d", attempts)
	}
	if gotReceipts[0] == "" || gotReceipts[0] != gotReceipts[1] || gotReceipts[1] != gotReceipts[2] {
		t.Fatalf("compensation MUST reuse exact deterministic receiptId across retries: %+v", gotReceipts)
	}
	if panelWrites.Load() != 0 {
		t.Fatalf("Room compensation must NEVER replay claim/submit/panel writes, got %d", panelWrites.Load())
	}

	// Verify AwayRecap recorded the approved task cleanly!
	recapRes := worker.send(Command{
		V: 1, Kind: KindCommand, CommandID: "room-recap", ScopeRef: "global",
		ExpectedGeneration: 1, ExpectedGrantVersion: 0, Action: "away_recap",
		Payload: json.RawMessage(`{"panel":"` + panelURL + `","user":"u-room","allowedProjects":["proj-room"]}`),
	})
	var recap AwayRecapSnapshot
	_ = json.Unmarshal(recapRes.Data, &recap)
	if !recap.HasChanges || len(recap.Projects) != 1 || recap.Projects[0].ApprovedTaskCount != 1 {
		t.Fatalf("expected AwayRecap approvedTaskCount=1 after Room completion, got %+v", recap)
	}

	// Negative check: Done on cycle 2 while local run is cycle 1 -> Paused (done_cycle_mismatch), 0 Room POSTs!
	doneCycle.Store(2)
	seedRun.LocalState = "WaitingReview"
	seedRun.ExecutionCycle = 1
	seedRaw, _ = json.Marshal(seedRun)
	_ = os.WriteFile(runPath, seedRaw, 0o600)
	_ = worker.send(Command{
		V: 1, Kind: KindCommand, CommandID: "room-done-mismatch", ScopeRef: sid,
		ExpectedGeneration: 1, ExpectedGrantVersion: 1, Action: "event_hint",
		Payload: json.RawMessage(`{"eventType":"sync.batch","taskId":"task-room-1"}`),
	})
	mismatchRun, _, _ := loadStandaloneRun(runPath)
	if mismatchRun.LocalState != "Paused" || mismatchRun.BlockedReason != "done_cycle_mismatch" {
		t.Fatalf("expected done_cycle_mismatch pause, got %+v", mismatchRun)
	}
	roomMu.Lock()
	if roomAttempts != 3 {
		t.Fatalf("cycle mismatch must NOT invoke Room POST: attempts=%d", roomAttempts)
	}
	roomMu.Unlock()
}

// TestP12MultiProjectFairnessAndCorruptIsolation verifies B10 & B16:
//   - Project A failing repeatedly backs off independently without starving Project B.
//   - WaitingExternal releases its worker slot immediately.
//   - Corrupted run files in Project A are quarantined without affecting Project B.
func TestP12MultiProjectFairnessAndCorruptIsolation(t *testing.T) {
	dir := t.TempDir()
	runsDir := filepath.Join(dir, "runs")
	_ = os.MkdirAll(runsDir, 0o700)
	_ = os.WriteFile(filepath.Join(runsDir, "corrupt-proj-a.json"), []byte("{broken json"), 0o600)

	st, err := OpenStore(dir)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	rep, err := st.MigrateLegacy(dir)
	if err != nil {
		t.Fatalf("MigrateLegacy: %v", err)
	}
	if rep.RunsQuarantined != 1 || len(st.Snapshot().Quarantined) != 1 {
		t.Fatalf("expected 1 quarantined corrupt file, got rep=%+v quarantined=%+v", rep, st.Snapshot().Quarantined)
	}

	var projBHits atomic.Int32
	var projAHits atomic.Int32
	execFake := &p12FuncExecutor{fn: func(_ context.Context, req TaskStepRequest) (TaskStepOutcome, error) {
		if req.Scope.Project == "proj-a" {
			projAHits.Add(1)
			return TaskStepOutcome{State: "Paused", BlockedReason: "transient_err"}, fmt.Errorf("proj-a transient failure")
		}
		projBHits.Add(1)
		return TaskStepOutcome{State: "WaitingCI", WaitingExternal: true, RetryAfter: 10 * time.Minute}, nil
	}}

	eng, err := NewEngine(EngineConfig{
		Store:          st,
		Executor:       execFake,
		MaxWorkerSlots: 2,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	sidA := ScopeIDOf("https://panel.local/", "u-fair", "proj-a")
	sidB := ScopeIDOf("https://panel.local/", "u-fair", "proj-b")
	_, _ = eng.RegisterScope(ScopeRecord{ScopeID: sidA, Panel: "https://panel.local/", User: "u-fair", Project: "proj-a", PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active"})
	_, _ = eng.RegisterScope(ScopeRecord{ScopeID: sidB, Panel: "https://panel.local/", User: "u-fair", Project: "proj-b", PilotMode: PilotAutonomous, LeavePolicy: LeaveAcceptNewTasks, AuthState: "active"})
	_ = eng.IngestEvent(EventHint{ScopeID: sidA, Stream: "project_sse", EventType: "sync.batch", TaskID: "t-a"})
	_ = eng.IngestEvent(EventHint{ScopeID: sidB, Stream: "project_sse", EventType: "sync.batch", TaskID: "t-b"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer eng.Stop()

	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && projBHits.Load() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if projBHits.Load() != 1 || projAHits.Load() < 1 {
		t.Fatalf("expected proj-b to proceed independently despite proj-a failure: a=%d b=%d", projAHits.Load(), projBHits.Load())
	}
	snap := eng.StatusSnapshot("u-fair")
	if snap.ActiveSlots != 0 {
		t.Fatalf("WaitingExternal must release worker slot immediately, activeSlots=%d", snap.ActiveSlots)
	}
}

type p12FuncExecutor struct {
	fn func(context.Context, TaskStepRequest) (TaskStepOutcome, error)
}

func (f *p12FuncExecutor) StepTask(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error) {
	return f.fn(ctx, req)
}

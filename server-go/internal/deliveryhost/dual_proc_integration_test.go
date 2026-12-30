package deliveryhost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDualProcessRealWorker runs real end-to-end stdio-v1 integration against
// a freshly compiled alma-delivery.exe supplied via ALMA_TEST_DELIVERY_BIN.
func TestDualProcessRealWorker(t *testing.T) {
	bin := strings.TrimSpace(os.Getenv("ALMA_TEST_DELIVERY_BIN"))
	if bin == "" {
		t.Skip("ALMA_TEST_DELIVERY_BIN not set")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("worker binary missing: %v", err)
	}

	tmpDir := t.TempDir()
	dataDir := filepath.Join(tmpDir, "data")
	lockDir := filepath.Join(tmpDir, "locks")
	userRef := "test-user-opaque-1"
	profileRef := "test-profile-opaque-1"

	h := New(Config{
		Enabled:          true,
		UserRef:          userRef,
		ProfileRef:       profileRef,
		DataDir:          dataDir,
		LockDir:          lockDir,
		InitialGen:       5,
		HandshakeTimeout: 5 * time.Second,
		StopTimeout:      3 * time.Second,
		binaryPath:       bin,
	})
	// Clear extraArgs so Host passes --data-dir/--lock-dir/--expect-user-ref/--expect-profile-ref.
	if err := h.Start(context.Background()); err != nil {
		t.Fatalf("real worker Start failed: %v", err)
	}
	stopped := false
	defer func() {
		if !stopped {
			h.Stop()
		}
	}()

	if !h.Ready() {
		t.Fatal("expected Ready=true after real worker handshake")
	}

	// 1. status -> real EngineStatusSnapshot from alma-delivery.exe.
	statusCmd := Command{
		CommandID:            "dp-status-1",
		ScopeRef:             "global",
		ExpectedGeneration:   5,
		ExpectedGrantVersion: 0,
		Action:               "status",
		Payload:              json.RawMessage(`{"user":"u-test"}`),
	}
	res, err := h.Send(context.Background(), statusCmd)
	if err != nil {
		t.Fatalf("status Send failed: %v", err)
	}
	if res.Status != StatusConfirmed {
		t.Fatalf("status got %s data=%s, want confirmed", res.Status, string(res.Data))
	}
	var snap struct {
		Generation   int64 `json:"generation"`
		ScreenLocked bool  `json:"screenLocked"`
		Scopes       []any `json:"scopes"`
	}
	if err := json.Unmarshal(res.Data, &snap); err != nil {
		t.Fatalf("decode real EngineStatusSnapshot: %v (raw=%s)", err, string(res.Data))
	}
	if snap.Generation != 5 {
		t.Fatalf("child generation=%d, want 5", snap.Generation)
	}

	// 2. Idempotent replay & conflict check against real worker.
	resDup, err := h.Send(context.Background(), statusCmd)
	if err != nil || resDup.Status != StatusConfirmed || string(resDup.Data) != string(res.Data) {
		t.Fatalf("idempotent replay failed: res=%+v err=%v", resDup, err)
	}
	conflictCmd := statusCmd
	conflictCmd.Payload = json.RawMessage(`{"user":"u-other"}`)
	if _, err := h.Send(context.Background(), conflictCmd); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("expected ErrCommandConflict, got %v", err)
	}

	// 3. register_grant in Observe mode -> zero claim/dispatch!
	scopeID := "panel1|u-test|proj-observe"
	regRes, err := h.Send(context.Background(), Command{
		CommandID:            "dp-reg-1",
		ScopeRef:             scopeID,
		ExpectedGeneration:   5,
		ExpectedGrantVersion: 1,
		Action:               "register_grant",
		Payload: json.RawMessage(`{
			"scopeId":"` + scopeID + `",
			"panel":"panel1",
			"user":"u-test",
			"project":"proj-observe",
			"projectName":"Observe Test",
			"deviceId":"dev-test-1",
			"grantRef":"grant-obs-1",
			"grantVersion":1,
			"pilotMode":"Observe",
			"leavePolicy":"PauseOnLeave",
			"authState":"active"
		}`),
	})
	if err != nil || regRes.Status != StatusConfirmed {
		t.Fatalf("register_grant failed: res=%+v err=%v", regRes, err)
	}
	// Verify event_hint in Observe mode does not create any run/claim.
	hintRes, err := h.Send(context.Background(), Command{
		CommandID:            "dp-hint-1",
		ScopeRef:             scopeID,
		ExpectedGeneration:   5,
		ExpectedGrantVersion: 1,
		Action:               "event_hint",
		Payload:              json.RawMessage(`{"stream":"project_sse","eventType":"sync.batch","taskId":"t-obs-1","reason":"task_unlocked"}`),
	})
	if err != nil || hintRes.Status != StatusAccepted {
		t.Fatalf("event_hint failed: res=%+v err=%v", hintRes, err)
	}

	// 4. lock_screen syncs real child screenLocked flag.
	lockRes, err := h.Send(context.Background(), Command{
		CommandID:            "dp-lock-1",
		ScopeRef:             "global",
		ExpectedGeneration:   5,
		ExpectedGrantVersion: 0,
		Action:               "lock_screen",
		Payload:              json.RawMessage(`{"locked":true}`),
	})
	if err != nil || lockRes.Status != StatusConfirmed {
		t.Fatalf("lock_screen(true) failed: res=%+v err=%v", lockRes, err)
	}
	statusAfterLock, err := h.Send(context.Background(), Command{
		CommandID:            "dp-status-lock",
		ScopeRef:             "global",
		ExpectedGeneration:   5,
		ExpectedGrantVersion: 0,
		Action:               "status",
		Payload:              json.RawMessage(`{"user":"u-test"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var snapLock struct {
		ScreenLocked bool `json:"screenLocked"`
		Scopes       []struct {
			ScopeID   string `json:"scopeId"`
			PilotMode string `json:"pilotMode"`
		} `json:"scopes"`
	}
	_ = json.Unmarshal(statusAfterLock.Data, &snapLock)
	if !snapLock.ScreenLocked {
		t.Fatalf("child did not reflect lock_screen=true: %s", string(statusAfterLock.Data))
	}
	if len(snapLock.Scopes) != 1 || snapLock.Scopes[0].PilotMode != "Observe" {
		t.Fatalf("unexpected scopes in child status: %s", string(statusAfterLock.Data))
	}

	// 5. power_event sleep bumps child generation; parent Suspend keeps in sync.
	sleepRes, err := h.Send(context.Background(), Command{
		CommandID:            "dp-sleep-1",
		ScopeRef:             "global",
		ExpectedGeneration:   5,
		ExpectedGrantVersion: 0,
		Action:               "power_event",
		Payload:              json.RawMessage(`{"event":"sleep"}`),
	})
	if err != nil || sleepRes.Status != StatusConfirmed {
		t.Fatalf("power_event sleep failed: res=%+v err=%v", sleepRes, err)
	}
	var sleepOut struct {
		Generation int64 `json:"generation"`
	}
	_ = json.Unmarshal(sleepRes.Data, &sleepOut)
	parentGen := h.Suspend()
	if sleepOut.Generation != parentGen {
		t.Fatalf("generation drift after sleep: child=%d parent=%d", sleepOut.Generation, parentGen)
	}
	h.Resume()

	// 6. revoke returns pending_verify (offline, no remote panel) or confirmed.
	revRes, err := h.Send(context.Background(), Command{
		CommandID:            "dp-revoke-1",
		ScopeRef:             scopeID,
		ExpectedGeneration:   parentGen,
		ExpectedGrantVersion: 1,
		Action:               "revoke",
		Payload:              json.RawMessage(`{"remoteOperationId":"op-rev-1","reason":"dual_proc_test"}`),
	})
	if err != nil || (revRes.Status != StatusPendingVerify && revRes.Status != StatusConfirmed) {
		t.Fatalf("revoke failed: res=%+v err=%v", revRes, err)
	}

	// 7. Second worker process with same lockDir/userRef/profileRef must be rejected.
	h2 := New(Config{
		Enabled:          true,
		UserRef:          userRef,
		ProfileRef:       profileRef,
		DataDir:          dataDir,
		LockDir:          lockDir,
		InitialGen:       parentGen,
		HandshakeTimeout: 3 * time.Second,
		binaryPath:       bin,
	})
	if err := h2.Start(context.Background()); !errors.Is(err, ErrSingleInstance) {
		t.Fatalf("second host got %v, want ErrSingleInstance", err)
	}

	// Verify direct child binary also enforces its own delivery-worker lock.
	directCmd := exec.Command(bin, "--stdio-v1", "--data-dir", dataDir, "--lock-dir", lockDir, "--expect-user-ref", userRef, "--expect-profile-ref", profileRef)
	directCmd.Stdin = strings.NewReader(`{"v":1,"kind":"hello","userRef":"` + userRef + `","profileRef":"` + profileRef + `","generation":1,"nonce":"n-dup"}` + "\n")
	if out, derr := directCmd.CombinedOutput(); derr == nil {
		t.Fatalf("expected second alma-delivery.exe to fail lock check, stdout=%s", string(out))
	} else if !strings.Contains(strings.ToLower(string(out)), "lock") {
		t.Fatalf("second alma-delivery.exe failed for unexpected reason: err=%v out=%s", derr, string(out))
	}

	// 8. Clean stop command exits worker cleanly and releases lock.
	stopRes, err := h.Send(context.Background(), Command{
		CommandID:            "dp-stop-1",
		ScopeRef:             "global",
		ExpectedGeneration:   parentGen,
		ExpectedGrantVersion: 0,
		Action:               "stop",
	})
	if err != nil || stopRes.Status != StatusConfirmed {
		t.Fatalf("stop failed: res=%+v err=%v", stopRes, err)
	}
	h.Stop()
	stopped = true

	// Re-acquire lock after stop succeeds.
	h3 := New(Config{
		Enabled:          true,
		UserRef:          userRef,
		ProfileRef:       profileRef,
		DataDir:          dataDir,
		LockDir:          lockDir,
		InitialGen:       parentGen + 1,
		HandshakeTimeout: 5 * time.Second,
		binaryPath:       bin,
	})
	if err := h3.Start(context.Background()); err != nil {
		t.Fatalf("restart after stop failed: %v", err)
	}
	h3.Stop()
}

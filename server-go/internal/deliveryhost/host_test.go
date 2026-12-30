package deliveryhost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

func TestMain(m *testing.M) {
	if len(os.Args) >= 3 && os.Args[1] == WorkerArg && os.Args[2] == "test-worker" {
		mode := "ok"
		if len(os.Args) >= 4 {
			mode = os.Args[3]
		}
		runTestWorker(mode)
		return
	}
	os.Exit(m.Run())
}

func runTestWorker(mode string) {
	// Always emit noisy stderr to prove stderr never carries or breaks protocol.
	fmt.Fprintln(os.Stderr, `{"v":1,"kind":"ready","evil":true}`)
	fmt.Fprintln(os.Stderr, "worker diagnostic line")

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	if !sc.Scan() {
		os.Exit(2)
	}
	var hello Handshake
	if err := json.Unmarshal(sc.Bytes(), &hello); err != nil {
		os.Exit(3)
	}
	ready := hello
	ready.Kind = KindReady
	switch mode {
	case "bad-nonce":
		ready.Nonce = "tampered-nonce"
	case "bad-user":
		ready.UserRef = "other-user"
	case "bad-gen":
		ready.Generation = 0
	case "bad-version":
		ready.V = 2
	case "garbage-ready":
		fmt.Println("not-json")
		os.Exit(0)
	}
	out, _ := json.Marshal(ready)
	fmt.Println(string(out))

	for sc.Scan() {
		var cmd Command
		if err := json.Unmarshal(sc.Bytes(), &cmd); err != nil {
			continue
		}
		status := StatusConfirmed
		if mode == "bad-cmd-id" {
			cmd.CommandID = "wrong-id"
		}
		if mode == "bad-status" {
			status = "invented"
		}
		res := Result{
			V:         ProtocolVersion,
			Kind:      KindResult,
			CommandID: cmd.CommandID,
			Status:    status,
			Data:      json.RawMessage(`{"echo":"` + cmd.Action + `"}`),
		}
		b, _ := json.Marshal(res)
		fmt.Println(string(b))
	}
}

func newTestHost(t *testing.T, mode string, lockDir string) *Host {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return New(Config{
		Enabled:          true,
		UserRef:          "user-opaque-1",
		ProfileRef:       "profile-opaque-1",
		LockDir:          lockDir,
		InitialGen:       3,
		HandshakeTimeout: 3 * time.Second,
		StopTimeout:      2 * time.Second,
		binaryPath:       exe,
		extraArgs:        []string{"test-worker", mode},
	})
}

func TestDefaultDisabled(t *testing.T) {
	t.Setenv(EnvEnable, "")
	if EnabledFromEnv() {
		t.Fatal("expected deliveryhost disabled by default")
	}
	h := New(Config{Enabled: false, UserRef: "u1", ProfileRef: "p1", LockDir: t.TempDir()})
	if err := h.Start(context.Background()); !errors.Is(err, ErrDisabled) {
		t.Fatalf("got %v, want ErrDisabled", err)
	}
}

func TestHandshakeAndCommandIdempotency(t *testing.T) {
	var stderrBuf syncBuf
	h := newTestHost(t, "ok", t.TempDir())
	h.cfg.Stderr = &stderrBuf
	if err := h.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	stopped := false
	defer func() {
		if !stopped {
			h.Stop()
		}
	}()
	if !h.Ready() {
		t.Fatal("expected Ready=true after handshake")
	}

	cmd := Command{
		CommandID:            "cmd-1",
		ScopeRef:             "scope-a",
		ExpectedGeneration:   3,
		ExpectedGrantVersion: 2,
		Action:               "reverify",
		Payload:              json.RawMessage(`{"task":"t1"}`),
	}
	res1, err := h.Send(context.Background(), cmd)
	if err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	if res1.Status != StatusConfirmed || res1.CommandID != "cmd-1" {
		t.Fatalf("unexpected result: %+v", res1)
	}

	// Identical retry returns cached result.
	res2, err := h.Send(context.Background(), cmd)
	if err != nil || res2.CommandID != res1.CommandID || string(res2.Data) != string(res1.Data) {
		t.Fatalf("idempotent retry mismatch: res=%+v err=%v", res2, err)
	}

	// Same commandId with different payload must conflict.
	conflictCmd := cmd
	conflictCmd.Payload = json.RawMessage(`{"task":"t2"}`)
	if _, err := h.Send(context.Background(), conflictCmd); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("got %v, want ErrCommandConflict", err)
	}

	// Generation mismatch fails before sending.
	stale := cmd
	stale.CommandID = "cmd-2"
	stale.ExpectedGeneration = 2
	if _, err := h.Send(context.Background(), stale); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("got %v, want ErrStaleGeneration", err)
	}

	// Lock screen blocks non-control actions but allows control actions.
	h.SetLocked(true)
	execCmd := Command{
		CommandID:            "cmd-exec",
		ScopeRef:             "scope-a",
		ExpectedGeneration:   3,
		ExpectedGrantVersion: 2,
		Action:               "run_step",
	}
	if _, err := h.Send(context.Background(), execCmd); err == nil {
		t.Fatal("expected lock screen to block run_step")
	}
	pauseCmd := execCmd
	pauseCmd.CommandID = "cmd-pause"
	pauseCmd.Action = "pause"
	if _, err := h.Send(context.Background(), pauseCmd); err != nil {
		t.Fatalf("expected pause allowed while locked: %v", err)
	}
	h.SetLocked(false)

	// Suspend bumps generation so old generation commands are rejected.
	newGen := h.Suspend()
	if newGen != 4 {
		t.Fatalf("got gen %d, want 4", newGen)
	}
	h.Resume()
	if _, err := h.Send(context.Background(), execCmd); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("got %v, want ErrStaleGeneration after suspend", err)
	}
	h.Stop()
	stopped = true
	if !bytes.Contains(stderrBuf.Bytes(), []byte("worker diagnostic line")) {
		t.Fatal("expected stderr captured separately from protocol")
	}
}

func TestHandshakeRejectsInvalidEcho(t *testing.T) {
	for _, mode := range []string{"bad-nonce", "bad-user", "bad-gen", "bad-version", "garbage-ready"} {
		t.Run(mode, func(t *testing.T) {
			h := newTestHost(t, mode, t.TempDir())
			err := h.Start(context.Background())
			if !errors.Is(err, ErrInvalidHandshake) {
				t.Fatalf("mode %s: got %v, want ErrInvalidHandshake", mode, err)
			}
			if h.Ready() {
				t.Fatalf("mode %s: host must not be Ready", mode)
			}
		})
	}
}

func TestSingleInstanceLock(t *testing.T) {
	dir := t.TempDir()
	h1 := newTestHost(t, "ok", dir)
	if err := h1.Start(context.Background()); err != nil {
		t.Fatalf("h1 Start failed: %v", err)
	}
	defer h1.Stop()

	h2 := newTestHost(t, "ok", dir)
	if err := h2.Start(context.Background()); !errors.Is(err, ErrSingleInstance) {
		t.Fatalf("h2 got %v, want ErrSingleInstance", err)
	}
}

func TestResolveTrustedSibling(t *testing.T) {
	dir := t.TempDir()
	anchor := filepath.Join(dir, "alma-server.exe")
	sibling := filepath.Join(dir, "alma-delivery.exe")
	if err := os.WriteFile(anchor, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveTrustedSiblingOf(anchor, "alma-delivery.exe"); !errors.Is(err, ErrUntrustedBinary) {
		t.Fatalf("missing sibling: got %v, want ErrUntrustedBinary", err)
	}
	if err := os.WriteFile(sibling, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveTrustedSiblingOf(anchor, "alma-delivery.exe")
	if err != nil || filepath.Base(got) != "alma-delivery.exe" {
		t.Fatalf("valid sibling failed: got=%q err=%v", got, err)
	}
	if _, err := ResolveTrustedSiblingOf(anchor, `..\alma-delivery.exe`); !errors.Is(err, ErrUntrustedBinary) {
		t.Fatalf("traversal name: got %v, want ErrUntrustedBinary", err)
	}
}

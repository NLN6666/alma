// Package deliveryhost is server-go's sole launcher and stdio-v1 supervisor
// for the optional alma-delivery worker process. It is disabled by default and
// never opens a public port or parses stderr as protocol.
package deliveryhost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// EnvEnable explicitly opts in to spawning the sibling alma-delivery worker.
	// Missing or any value other than "1"/"true" keeps the host disabled.
	EnvEnable = "ALMA_DELIVERY_HOST"

	WorkerArg = "--stdio-v1"

	maxLineBytes = 4 << 20 // 4 MiB per JSON line
)

// EnabledFromEnv reports whether the delivery worker host is explicitly enabled.
func EnabledFromEnv() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(EnvEnable)))
	return v == "1" || v == "true"
}

// Config configures a Host instance.
type Config struct {
	Enabled          bool
	UserRef          string
	ProfileRef       string
	DataDir          string
	LockDir          string
	InitialGen       int64
	HandshakeTimeout time.Duration
	StopTimeout      time.Duration
	Stderr           io.Writer
	// ExtraEnv appends explicitly scoped variables (e.g. ALMA_DELIVERY_COMPLETION_TOKEN,
	// loopback ALMA_SERVER_URL) to the child process environment. Parent global control
	// secrets are always stripped from the inherited environment.
	ExtraEnv []string

	// siblingResolver is overridden only in unit tests to exercise the real
	// stdio-v1 pipe using a helper executable. Production always resolves the
	// trusted alma-delivery[.exe] binary next to the current executable.
	binaryPath string
	extraArgs  []string
}

// WorkerBinaryName returns the expected sibling binary name for the platform.
func WorkerBinaryName() string {
	if runtime.GOOS == "windows" {
		return "alma-delivery.exe"
	}
	return "alma-delivery"
}

// ResolveTrustedSibling resolves alma-delivery[.exe] strictly in the same
// directory as the running executable (never via PATH, never escaping the dir).
func ResolveTrustedSibling() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUntrustedBinary, err)
	}
	return ResolveTrustedSiblingOf(exe, WorkerBinaryName())
}

// ResolveTrustedSiblingOf resolves name strictly inside filepath.Dir(anchorExe)
// after symlink evaluation.
func ResolveTrustedSiblingOf(anchorExe, name string) (string, error) {
	if name == "" || filepath.Base(name) != name || strings.ContainsAny(name, `/\`) {
		return "", fmt.Errorf("%w: invalid binary name %q", ErrUntrustedBinary, name)
	}
	realAnchor, err := filepath.EvalSymlinks(anchorExe)
	if err != nil {
		return "", fmt.Errorf("%w: anchor: %v", ErrUntrustedBinary, err)
	}
	dir := filepath.Dir(realAnchor)
	candidate := filepath.Join(dir, name)
	realCandidate, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("%w: sibling %s: %v", ErrUntrustedBinary, candidate, err)
	}
	if !strings.EqualFold(filepath.Dir(realCandidate), dir) {
		return "", fmt.Errorf("%w: sibling escapes directory", ErrUntrustedBinary)
	}
	st, err := os.Stat(realCandidate)
	if err != nil || !st.Mode().IsRegular() {
		return "", fmt.Errorf("%w: sibling is not a regular file", ErrUntrustedBinary)
	}
	return realCandidate, nil
}

type ledgerEntry struct {
	hash   string
	result Result
	done   bool
}

// Host owns at most one alma-delivery --stdio-v1 child process.
type Host struct {
	cfg Config

	mu         sync.Mutex
	lock       *instanceLock
	cmd        *exec.Cmd
	job        *childJob
	stdin      io.WriteCloser
	stdout     *bufio.Reader
	ready      bool
	stopped    bool
	locked     bool
	suspended  bool
	generation int64
	lastStderr string
	ledger     map[string]ledgerEntry
	waitDone   chan struct{}
}

// New constructs a Host. Call Start to acquire the single-instance lock, spawn
// the worker, and complete the v1 hello/ready handshake.
func New(cfg Config) *Host {
	if cfg.InitialGen <= 0 {
		cfg.InitialGen = 1
	}
	if cfg.HandshakeTimeout <= 0 {
		cfg.HandshakeTimeout = 5 * time.Second
	}
	if cfg.StopTimeout <= 0 {
		cfg.StopTimeout = 3 * time.Second
	}
	return &Host{
		cfg:        cfg,
		generation: cfg.InitialGen,
		ledger:     make(map[string]ledgerEntry),
	}
}

// NewWithBinaryForTest constructs a Host targeting an explicit compiled worker
// binary strictly under `go test`. Production code cannot call it.
func NewWithBinaryForTest(cfg Config, binaryPath string) *Host {
	if !testing.Testing() {
		panic("deliveryhost: NewWithBinaryForTest is restricted to go test")
	}
	cfg.binaryPath = binaryPath
	return New(cfg)
}

// Generation returns the current active generation.
func (h *Host) Generation() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.generation
}

// Ready reports whether the worker completed the v1 handshake and is running.
func (h *Host) Ready() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ready && !h.stopped
}

// Locked reports whether the OS lock screen flag is currently active.
func (h *Host) Locked() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.locked
}

// Suspended reports whether the host is frozen due to system sleep.
func (h *Host) Suspended() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.suspended
}

// SetExtraEnv updates the scoped child environment list before Start spawns the worker.
func (h *Host) SetExtraEnv(extra []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cfg.ExtraEnv = append([]string(nil), extra...)
}

// Enabled reports whether launching the worker process is opted in.
func (h *Host) Enabled() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cfg.Enabled
}

// SetLocked updates the OS lock-screen flag. While locked, high-impact commands
// are rejected locally (callers must check or allow only explicit control actions).
func (h *Host) SetLocked(locked bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.locked = locked
}

// Suspend freezes command dispatch and bumps generation so pre-sleep requests
// cannot execute after wake.
func (h *Host) Suspend() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.suspended = true
	h.generation++
	return h.generation
}

// Resume lifts the suspend freeze after callers re-verify identity/grants.
func (h *Host) Resume() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.suspended = false
	return h.generation
}

// Start acquires the per-(userRef, profileRef) lock, spawns the sibling worker
// with --stdio-v1, and performs the v1 hello/ready handshake.
func (h *Host) Start(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.cfg.Enabled {
		return ErrDisabled
	}
	if h.stopped {
		return ErrStopped
	}
	if h.ready {
		return nil
	}
	if !isValidOpaqueRef(h.cfg.UserRef) || !isValidOpaqueRef(h.cfg.ProfileRef) {
		return fmt.Errorf("%w: missing userRef or profileRef", ErrInvalidHandshake)
	}
	if h.cfg.LockDir == "" {
		return fmt.Errorf("%w: missing lockDir", ErrSingleInstance)
	}
	bin := h.cfg.binaryPath
	if bin == "" {
		var err error
		bin, err = ResolveTrustedSibling()
		if err != nil {
			return err
		}
	}
	lock, err := acquireLock(h.cfg.LockDir, h.cfg.UserRef, h.cfg.ProfileRef)
	if err != nil {
		return err
	}

	args := []string{WorkerArg}
	if len(h.cfg.extraArgs) > 0 {
		args = append(args, h.cfg.extraArgs...)
	} else {
		if h.cfg.DataDir != "" {
			args = append(args, "--data-dir", h.cfg.DataDir)
		}
		if h.cfg.LockDir != "" {
			args = append(args, "--lock-dir", h.cfg.LockDir)
		}
		if h.cfg.UserRef != "" {
			args = append(args, "--expect-user-ref", h.cfg.UserRef)
		}
		if h.cfg.ProfileRef != "" {
			args = append(args, "--expect-profile-ref", h.cfg.ProfileRef)
		}
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = buildSanitizedChildEnv(os.Environ(), h.cfg.ExtraEnv)
	configureChildProc(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		lock.Release()
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		lock.Release()
		return err
	}
	stderrSink := &boundedBuffer{limit: 8192}
	if h.cfg.Stderr != nil {
		cmd.Stderr = io.MultiWriter(stderrSink, h.cfg.Stderr)
	} else {
		cmd.Stderr = stderrSink
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		lock.Release()
		return fmt.Errorf("deliveryhost: start worker: %w", err)
	}
	job := containChild(cmd.Process.Pid)
	waitDone := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waitDone)
	}()

	reader := bufio.NewReaderSize(stdout, 64*1024)
	nonce, err := newNonce()
	if err != nil {
		h.killLocked(stdin, job, waitDone)
		lock.Release()
		return err
	}
	hello := Handshake{
		V:          ProtocolVersion,
		Kind:       KindHello,
		UserRef:    h.cfg.UserRef,
		ProfileRef: h.cfg.ProfileRef,
		Generation: h.generation,
		Nonce:      nonce,
	}
	if err := ValidateHello(hello); err != nil {
		h.killLocked(stdin, job, waitDone)
		lock.Release()
		return err
	}
	if err := writeJSONLine(stdin, hello); err != nil {
		h.killLocked(stdin, job, waitDone)
		lock.Release()
		return fmt.Errorf("%w: write hello: %v", ErrInvalidHandshake, err)
	}

	hsCtx, cancel := context.WithTimeout(ctx, h.cfg.HandshakeTimeout)
	defer cancel()
	line, err := readLineContext(hsCtx, reader)
	if err != nil {
		h.killLocked(stdin, job, waitDone)
		lock.Release()
		return fmt.Errorf("%w: read ready: %v", ErrInvalidHandshake, err)
	}
	var ready Handshake
	if err := decodeStrictJSON(line, &ready); err != nil {
		h.killLocked(stdin, job, waitDone)
		lock.Release()
		return fmt.Errorf("%w: bad ready JSON: %v", ErrInvalidHandshake, err)
	}
	if err := ValidateReady(hello, ready); err != nil {
		h.killLocked(stdin, job, waitDone)
		lock.Release()
		return err
	}

	h.lock = lock
	h.cmd = cmd
	h.job = job
	h.stdin = stdin
	h.stdout = reader
	h.ready = true
	h.waitDone = waitDone
	h.lastStderr = stderrSink.String()
	return nil
}

// Send sends a validated command over the private stdio-v1 pipe and waits for
// its matching result frame. Identical retries (same commandId + payload)
// return the recorded result; reusing a commandId with different content fails
// with ErrCommandConflict.
func (h *Host) Send(ctx context.Context, cmd Command) (Result, error) {
	if cmd.V == 0 {
		cmd.V = ProtocolVersion
	}
	if cmd.Kind == "" {
		cmd.Kind = KindCommand
	}
	if err := ValidateCommand(cmd); err != nil {
		return Result{}, err
	}
	hash := commandHash(cmd)

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		return Result{}, ErrStopped
	}
	if !h.ready {
		return Result{}, ErrNotReady
	}
	if prev, ok := h.ledger[cmd.CommandID]; ok {
		if prev.hash != hash {
			return Result{}, ErrCommandConflict
		}
		if prev.done {
			return prev.result, nil
		}
	}
	if cmd.ExpectedGeneration != h.generation {
		return Result{}, ErrStaleGeneration
	}
	if (h.locked || h.suspended) && !isControlSafeAction(cmd.Action) {
		return Result{}, errors.New("deliveryhost: paused by lock screen or sleep")
	}
	if err := writeJSONLine(h.stdin, cmd); err != nil {
		return Result{}, fmt.Errorf("deliveryhost: write command: %w", err)
	}
	line, err := readLineContext(ctx, h.stdout)
	if err != nil {
		return Result{}, fmt.Errorf("deliveryhost: read result: %w", err)
	}
	var res Result
	if err := decodeStrictJSON(line, &res); err != nil {
		return Result{}, fmt.Errorf("%w: bad result JSON: %v", ErrInvalidFrame, err)
	}
	if err := ValidateResult(cmd.CommandID, res); err != nil {
		return Result{}, err
	}
	h.ledger[cmd.CommandID] = ledgerEntry{hash: hash, result: res, done: true}
	return res, nil
}

func buildSanitizedChildEnv(base, extra []string) []string {
	blocked := map[string]bool{
		"ALMA_DELIVERY_CONTROL_TOKEN":    true,
		"ALMA_GO_SECRET":                 true,
		"ALMA_SERVER_SECRET":             true,
		"ALMA_INTERNAL_SECRET":           true,
		"ALMA_DELIVERY_COMPLETION_TOKEN": true,
		"ALMA_SERVER_URL":                true,
	}
	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(strings.TrimSpace(k))
		if blocked[upper] || strings.HasPrefix(upper, "ALMA_BYOK_") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, extra...)
}

func isControlSafeAction(action string) bool {
	switch action {
	case "status", "pause", "revoke", "stop", "reverify", "lock_screen", "power_event", "away_recap":
		return true
	}
	return false
}

// Stop terminates the worker gracefully (closes stdin, waits StopTimeout, then
// terminates the job) and releases the single-instance lock.
func (h *Host) Stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopped = true
	h.ready = false
	if h.stdin != nil {
		_ = h.stdin.Close()
		h.stdin = nil
	}
	if h.waitDone != nil {
		select {
		case <-h.waitDone:
		case <-time.After(h.cfg.StopTimeout):
			if h.job != nil {
				h.job.Terminate()
			}
			<-h.waitDone
		}
		h.waitDone = nil
	}
	if h.job != nil {
		h.job.Close()
		h.job = nil
	}
	if h.lock != nil {
		h.lock.Release()
		h.lock = nil
	}
	h.cmd = nil
	h.stdout = nil
}

func (h *Host) killLocked(stdin io.Closer, job *childJob, waitDone <-chan struct{}) {
	if stdin != nil {
		_ = stdin.Close()
	}
	if job != nil {
		job.Terminate()
	}
	select {
	case <-waitDone:
	case <-time.After(2 * time.Second):
	}
	if job != nil {
		job.Close()
	}
}

func writeJSONLine(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = w.Write(b)
	return err
}

func decodeStrictJSON(line []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

func readLineContext(ctx context.Context, r *bufio.Reader) ([]byte, error) {
	type res struct {
		line []byte
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		var buf []byte
		for {
			part, isPrefix, err := r.ReadLine()
			if err != nil {
				ch <- res{err: err}
				return
			}
			buf = append(buf, part...)
			if len(buf) > maxLineBytes {
				ch <- res{err: errors.New("frame exceeds maximum line length")}
				return
			}
			if !isPrefix {
				ch <- res{line: buf}
				return
			}
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case out := <-ch:
		return out.line, out.err
	}
}

type boundedBuffer struct {
	mu    sync.Mutex
	limit int
	buf   bytes.Buffer
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.Len() < b.limit {
		rem := b.limit - b.buf.Len()
		if len(p) > rem {
			b.buf.Write(p[:rem])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

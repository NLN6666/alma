//go:build !js

package delivery

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/user"
	"strings"
)

// StdioServerConfig configures the --stdio-v1 child worker loop.
type StdioServerConfig struct {
	LockDir            string
	ExpectedUserRef    string // optional: if set, hello.userRef must match exactly
	ExpectedProfileRef string // optional: if set, hello.profileRef must match exactly
	Engine             *Engine
	LogWriter          io.Writer // stderr diagnostics only; never carries protocol frames
}

// ServeStdioV1 implements the exact child side of the server-go <-> alma-delivery
// --stdio-v1 contract over private inherited stdin/stdout (no public ports).
//
// Line 1: reads strict hello JSON, verifies OS user/profile & acquires single-instance lock,
// then echoes exact ready JSON on stdout. Invalid handshake rejects and exits non-zero.
// Subsequent lines: reads strict command JSON frames and writes matching result JSON frames.
// EOF on stdin drains and releases the OS lock cleanly.
func ServeStdioV1(ctx context.Context, stdin io.Reader, stdout io.Writer, cfg StdioServerConfig) error {
	if cfg.Engine == nil {
		return errors.New("delivery: Engine is required")
	}
	reader := bufio.NewReaderSize(stdin, 64*1024)

	// 1. Read line-1 hello frame.
	line, err := readStrictLine(reader)
	if err != nil {
		return fmt.Errorf("%w: read hello: %v", ErrInvalidHandshake, err)
	}
	var hello Handshake
	if err := decodeStrictJSON(line, &hello); err != nil {
		return fmt.Errorf("%w: decode hello: %v", ErrInvalidHandshake, err)
	}
	if err := ValidateHello(hello); err != nil {
		return err
	}
	if cfg.ExpectedUserRef != "" && hello.UserRef != cfg.ExpectedUserRef {
		return fmt.Errorf("%w: userRef mismatch", ErrInvalidHandshake)
	}
	if cfg.ExpectedProfileRef != "" && hello.ProfileRef != cfg.ExpectedProfileRef {
		return fmt.Errorf("%w: profileRef mismatch", ErrInvalidHandshake)
	}
	if curUser, uerr := user.Current(); uerr == nil && curUser != nil && curUser.Uid == "" && curUser.Username == "" {
		return fmt.Errorf("%w: unable to verify OS user identity", ErrInvalidHandshake)
	}

	// 2. Acquire OS-level per-(userRef, profileRef) worker single-instance lock.
	lock, err := AcquireWorkerLock(cfg.LockDir, hello.UserRef, hello.ProfileRef)
	if err != nil {
		return err
	}
	defer lock.Release()

	// Align engine generation with the verified handshake generation.
	// Fail closed if the durable store cannot persist the new boot generation.
	if err := cfg.Engine.store.Update(func(st *StoreSnapshot) error {
		st.GlobalGeneration = hello.Generation
		return nil
	}); err != nil {
		return fmt.Errorf("delivery: persist boot generation: %w", err)
	}
	cfg.Engine.mu.Lock()
	cfg.Engine.generation = hello.Generation
	cfg.Engine.mu.Unlock()

	// 3. Echo exact ready frame on stdout.
	ready := MakeReady(hello)
	if err := writeJSONLine(stdout, ready); err != nil {
		return fmt.Errorf("delivery: write ready: %w", err)
	}

	// Round-2 #2: NEVER start background execution immediately after ready!
	// Wait until server-go finishes boot reconciliation (register_grant / pause / revoke)
	// before opening background scheduling on reconcile_done or the first runtime trigger.
	schedulerStarted := false
	defer cfg.Engine.Stop()

	// 4. Command loop until EOF on stdin or ctx cancelled.
	for {
		if ctx.Err() != nil {
			return nil
		}
		line, err := readStrictLine(reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("%w: read command: %v", ErrInvalidFrame, err)
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var cmd Command
		if derr := decodeStrictJSON(line, &cmd); derr != nil {
			// Protocol violation: reject immediately with deterministic frame if possible, or exit.
			return fmt.Errorf("%w: decode command: %v", ErrInvalidFrame, derr)
		}
		if !schedulerStarted && isSchedulerActivationCommand(cmd.Action) {
			if serr := cfg.Engine.Start(ctx); serr != nil {
				res := EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": serr.Error()})
				if werr := writeJSONLine(stdout, res); werr != nil {
					return fmt.Errorf("delivery: write result: %w", werr)
				}
				continue
			}
			schedulerStarted = cfg.Engine.IsRunning()
		}
		res := cfg.Engine.HandleCommand(ctx, cmd)
		if werr := writeJSONLine(stdout, res); werr != nil {
			return fmt.Errorf("delivery: write result: %w", werr)
		}
		if cmd.Action == "stop" && res.Status == StatusConfirmed {
			return nil
		}
	}
}

func isSchedulerActivationCommand(action string) bool {
	switch action {
	case "reconcile_done", "foreground_changed", "event_hint", "reverify", "resume":
		return true
	default:
		return false
	}
}

func readStrictLine(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		part, isPrefix, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		buf = append(buf, part...)
		if len(buf) > MaxLineBytes {
			return nil, fmt.Errorf("line exceeds %d bytes", MaxLineBytes)
		}
		if !isPrefix {
			return buf, nil
		}
	}
}

func decodeStrictJSON(line []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("trailing data after JSON object")
	}
	return nil
}

func writeJSONLine(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if strings.ContainsAny(string(b), "\r\n") {
		return errors.New("serialized frame contains newline")
	}
	b = append(b, '\n')
	_, err = w.Write(b)
	return err
}

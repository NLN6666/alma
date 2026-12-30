package delivery

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Wire contract constants shared with server-go/internal/deliveryhost.
// Any field or status change must stay strictly aligned with --stdio-v1.
const (
	ProtocolVersion = 1
	WorkerArg       = "--stdio-v1"

	KindHello   = "hello"
	KindReady   = "ready"
	KindCommand = "command"
	KindResult  = "result"

	StatusAccepted      = "accepted"
	StatusConfirmed     = "confirmed"
	StatusConflict      = "conflict"
	StatusPendingVerify = "pending_verify"
	StatusRejected      = "rejected"

	MaxLineBytes = 4 << 20
)

var (
	ErrInvalidHandshake = errors.New("delivery: invalid handshake")
	ErrInvalidFrame     = errors.New("delivery: invalid protocol frame")
	ErrSingleInstance   = errors.New("delivery: another worker holds the user/profile lock")
	ErrCommandConflict  = errors.New("delivery: commandId reused with different content")
	ErrStaleGeneration  = errors.New("delivery: stale expectedGeneration")
	ErrVersionMismatch  = errors.New("delivery: expectedGrantVersion mismatch")
	ErrWASMDisabled     = errors.New("delivery: background worker is disabled in web/WASM build")
)

// Handshake is line 1 on stdin (hello) and stdout (ready).
type Handshake struct {
	V          int    `json:"v"`
	Kind       string `json:"kind"`
	UserRef    string `json:"userRef"`
	ProfileRef string `json:"profileRef"`
	Generation int64  `json:"generation"`
	Nonce      string `json:"nonce"`
}

// Command is a parent->child control frame over private inherited stdin.
type Command struct {
	V                    int             `json:"v"`
	Kind                 string          `json:"kind"`
	CommandID            string          `json:"commandId"`
	ScopeRef             string          `json:"scopeRef"`
	ExpectedGeneration   int64           `json:"expectedGeneration"`
	ExpectedGrantVersion int64           `json:"expectedGrantVersion"`
	Action               string          `json:"action"`
	Payload              json.RawMessage `json:"payload,omitempty"`
}

// Result is a child->parent response frame over private inherited stdout.
type Result struct {
	V         int             `json:"v"`
	Kind      string          `json:"kind"`
	CommandID string          `json:"commandId"`
	Status    string          `json:"status"`
	Data      json.RawMessage `json:"data,omitempty"`
}

// IsValidOpaqueRef validates opaque identifiers carried over stdio-v1.
func IsValidOpaqueRef(s string) bool {
	s = strings.TrimSpace(s)
	return s != "" && len(s) <= 256 && !strings.ContainsAny(s, "\r\n\x00")
}

// ValidateHello checks an inbound hello frame from server-go.
func ValidateHello(h Handshake) error {
	if h.V != ProtocolVersion || h.Kind != KindHello {
		return fmt.Errorf("%w: want v=1 kind=hello", ErrInvalidHandshake)
	}
	if !IsValidOpaqueRef(h.UserRef) || !IsValidOpaqueRef(h.ProfileRef) {
		return fmt.Errorf("%w: invalid userRef or profileRef", ErrInvalidHandshake)
	}
	if h.Generation <= 0 {
		return fmt.Errorf("%w: generation must be positive", ErrInvalidHandshake)
	}
	if !IsValidOpaqueRef(h.Nonce) {
		return fmt.Errorf("%w: invalid nonce", ErrInvalidHandshake)
	}
	return nil
}

// MakeReady builds the exact ready echo frame required by the stdio-v1 contract.
func MakeReady(hello Handshake) Handshake {
	return Handshake{
		V:          ProtocolVersion,
		Kind:       KindReady,
		UserRef:    hello.UserRef,
		ProfileRef: hello.ProfileRef,
		Generation: hello.Generation,
		Nonce:      hello.Nonce,
	}
}

// ValidateCommand checks an inbound command frame.
func ValidateCommand(cmd Command) error {
	if cmd.V != ProtocolVersion || cmd.Kind != KindCommand {
		return fmt.Errorf("%w: want v=1 kind=command", ErrInvalidFrame)
	}
	if !IsValidOpaqueRef(cmd.CommandID) || !IsValidOpaqueRef(cmd.ScopeRef) || !IsValidOpaqueRef(cmd.Action) {
		return fmt.Errorf("%w: invalid commandId, scopeRef, or action", ErrInvalidFrame)
	}
	if cmd.ExpectedGeneration <= 0 || cmd.ExpectedGrantVersion < 0 {
		return fmt.Errorf("%w: invalid expectedGeneration or expectedGrantVersion", ErrInvalidFrame)
	}
	if len(cmd.Payload) > 0 && !json.Valid(cmd.Payload) {
		return fmt.Errorf("%w: invalid payload JSON", ErrInvalidFrame)
	}
	return nil
}

// CommandHash computes a canonical SHA-256 digest of a command's semantic fields
// so retries with the same commandId and different content are rejected as conflicts.
func CommandHash(cmd Command) string {
	canonical := struct {
		ScopeRef             string          `json:"scopeRef"`
		ExpectedGeneration   int64           `json:"expectedGeneration"`
		ExpectedGrantVersion int64           `json:"expectedGrantVersion"`
		Action               string          `json:"action"`
		Payload              json.RawMessage `json:"payload,omitempty"`
	}{
		ScopeRef:             cmd.ScopeRef,
		ExpectedGeneration:   cmd.ExpectedGeneration,
		ExpectedGrantVersion: cmd.ExpectedGrantVersion,
		Action:               cmd.Action,
		Payload:              cmd.Payload,
	}
	b, _ := json.Marshal(canonical)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// EncodeResult constructs a validated protocol Result with JSON data payload.
func EncodeResult(commandID, status string, data any) Result {
	var raw json.RawMessage
	if data != nil {
		if b, err := json.Marshal(data); err == nil {
			raw = b
		}
	}
	return Result{
		V:         ProtocolVersion,
		Kind:      KindResult,
		CommandID: commandID,
		Status:    status,
		Data:      raw,
	}
}

// ScopeIDOf builds the canonical scope identifier matching server-go's workerScopeID
// ("instanceId|userId|projectId") so /api/delivery/command and --stdio-v1 align 1:1.
func ScopeIDOf(panel, user, project string) string {
	return strings.TrimSpace(panel) + "|" + strings.TrimSpace(user) + "|" + strings.TrimSpace(project)
}

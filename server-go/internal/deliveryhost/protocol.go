package deliveryhost

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ProtocolVersion is the only accepted stdio protocol version.
const ProtocolVersion = 1

const (
	KindHello   = "hello"
	KindReady   = "ready"
	KindCommand = "command"
	KindResult  = "result"
)

// Result statuses returned by the worker process.
const (
	StatusAccepted      = "accepted"
	StatusConfirmed     = "confirmed"
	StatusConflict      = "conflict"
	StatusPendingVerify = "pending_verify"
	StatusRejected      = "rejected"
)

var (
	ErrDisabled          = errors.New("deliveryhost: disabled by default")
	ErrInvalidHandshake  = errors.New("deliveryhost: invalid handshake")
	ErrInvalidFrame      = errors.New("deliveryhost: invalid protocol frame")
	ErrCommandConflict   = errors.New("deliveryhost: commandId reused with different payload")
	ErrStaleGeneration   = errors.New("deliveryhost: expectedGeneration does not match active generation")
	ErrNotReady          = errors.New("deliveryhost: worker not ready")
	ErrStopped           = errors.New("deliveryhost: host stopped")
	ErrSingleInstance    = errors.New("deliveryhost: another delivery host already holds the user/profile lock")
	ErrUntrustedBinary   = errors.New("deliveryhost: delivery binary missing or not a trusted sibling")
	ErrUnknownStatus     = errors.New("deliveryhost: unknown result status")
	ErrCommandIDMismatch = errors.New("deliveryhost: result commandId mismatch")
)

// Handshake is the line-1 message for both hello (parent->child) and ready (child->parent).
type Handshake struct {
	V          int    `json:"v"`
	Kind       string `json:"kind"`
	UserRef    string `json:"userRef"`
	ProfileRef string `json:"profileRef"`
	Generation int64  `json:"generation"`
	Nonce      string `json:"nonce"`
}

// Command is a parent->child request frame.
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

// Result is a child->parent response frame.
type Result struct {
	V         int             `json:"v"`
	Kind      string          `json:"kind"`
	CommandID string          `json:"commandId"`
	Status    string          `json:"status"`
	Data      json.RawMessage `json:"data,omitempty"`
}

func newNonce() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func isValidOpaqueRef(s string) bool {
	s = strings.TrimSpace(s)
	return s != "" && len(s) <= 256 && !strings.ContainsAny(s, "\r\n\x00")
}

// ValidateHello checks outbound hello fields before sending.
func ValidateHello(h Handshake) error {
	if h.V != ProtocolVersion || h.Kind != KindHello {
		return fmt.Errorf("%w: want v=1 kind=hello", ErrInvalidHandshake)
	}
	if !isValidOpaqueRef(h.UserRef) || !isValidOpaqueRef(h.ProfileRef) {
		return fmt.Errorf("%w: invalid userRef or profileRef", ErrInvalidHandshake)
	}
	if h.Generation <= 0 {
		return fmt.Errorf("%w: generation must be positive", ErrInvalidHandshake)
	}
	if !isValidOpaqueRef(h.Nonce) {
		return fmt.Errorf("%w: invalid nonce", ErrInvalidHandshake)
	}
	return nil
}

// ValidateReady verifies the child's first-line ready echo matches hello exactly.
func ValidateReady(sent, got Handshake) error {
	if got.V != ProtocolVersion || got.Kind != KindReady {
		return fmt.Errorf("%w: want v=1 kind=ready", ErrInvalidHandshake)
	}
	if got.UserRef != sent.UserRef || got.ProfileRef != sent.ProfileRef || got.Generation != sent.Generation || got.Nonce != sent.Nonce {
		return fmt.Errorf("%w: ready echo mismatch", ErrInvalidHandshake)
	}
	if got.Generation <= 0 {
		return fmt.Errorf("%w: generation must be positive", ErrInvalidHandshake)
	}
	return nil
}

// ValidateCommand checks required command fields and prevents malformed frames.
func ValidateCommand(cmd Command) error {
	if cmd.V != ProtocolVersion || cmd.Kind != KindCommand {
		return fmt.Errorf("%w: want v=1 kind=command", ErrInvalidFrame)
	}
	if !isValidOpaqueRef(cmd.CommandID) || !isValidOpaqueRef(cmd.ScopeRef) || !isValidOpaqueRef(cmd.Action) {
		return fmt.Errorf("%w: invalid commandId, scopeRef, or action", ErrInvalidFrame)
	}
	if cmd.ExpectedGeneration <= 0 || cmd.ExpectedGrantVersion < 0 {
		return fmt.Errorf("%w: invalid generation or grantVersion", ErrInvalidFrame)
	}
	if len(cmd.Payload) > 0 && !json.Valid(cmd.Payload) {
		return fmt.Errorf("%w: invalid payload JSON", ErrInvalidFrame)
	}
	return nil
}

// ValidateResult checks a child response frame against the expected commandId.
func ValidateResult(expectedCommandID string, res Result) error {
	if res.V != ProtocolVersion || res.Kind != KindResult {
		return fmt.Errorf("%w: want v=1 kind=result", ErrInvalidFrame)
	}
	if res.CommandID != expectedCommandID {
		return fmt.Errorf("%w: got %q want %q", ErrCommandIDMismatch, res.CommandID, expectedCommandID)
	}
	switch res.Status {
	case StatusAccepted, StatusConfirmed, StatusConflict, StatusPendingVerify, StatusRejected:
	default:
		return fmt.Errorf("%w: %q", ErrUnknownStatus, res.Status)
	}
	if len(res.Data) > 0 && !json.Valid(res.Data) {
		return fmt.Errorf("%w: invalid data JSON", ErrInvalidFrame)
	}
	return nil
}

// commandHash computes a deterministic SHA-256 digest of a command's semantic
// fields for idempotency conflict detection.
func commandHash(cmd Command) string {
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

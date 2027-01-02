// Package deliveryevents manages independent, UI-free per-project SSE
// subscriptions inside server-go on behalf of authorized P12 scopes.
//
// Security boundaries:
//   - Rejects MCP tokens, browser cookies, and parent global secrets.
//   - Rejects non-HTTPS upstream URLs unless targeting a loopback host.
//   - Never follows HTTP redirects on upstream SSE requests.
//   - Tracks cursor, snapshotVersion, and lease expiry per scope.
//   - Revoking, expiring, or failing auth on project A never affects project B.
package deliveryevents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var (
	ErrUntrustedOrigin   = errors.New("deliveryevents: untrusted upstream panel origin")
	ErrForbiddenCredKind = errors.New("deliveryevents: credential kind not allowed for project SSE")
	ErrMissingSession    = errors.New("deliveryevents: project session token required")
	ErrInvalidScope      = errors.New("deliveryevents: instanceId, userId, projectId, and deviceId are required")
	ErrInvalidLease      = errors.New("deliveryevents: lease must be positive and bounded")
)

const (
	DefaultLease      = 1 * time.Hour
	MaxLease          = 24 * time.Hour
	DefaultMinBackoff = 200 * time.Millisecond
	DefaultMaxBackoff = 10 * time.Second
)

// State describes the live status of one project event subscription.
type State string

const (
	StateConnecting State = "connecting"
	StateConnected  State = "connected"
	StateReconn     State = "reconnecting"
	StateAuthFailed State = "auth_failed"
	StateExpired    State = "expired"
	StateRevoked    State = "revoked"
	StateStopped    State = "stopped"
)

// ScopeKey uniquely identifies a user's project subscription on a device.
type ScopeKey struct {
	InstanceID  string `json:"instanceId"`
	UserID      string `json:"userId"`
	ProjectID   string `json:"projectId"`
	DeviceID    string `json:"deviceId"`
	MemberEpoch int64  `json:"memberEpoch"`
}

func (k ScopeKey) ScopeID() string {
	return strings.TrimSpace(k.InstanceID) + "|" + strings.TrimSpace(k.UserID) + "|" + strings.TrimSpace(k.ProjectID)
}

func (k ScopeKey) Valid() error {
	if strings.TrimSpace(k.InstanceID) == "" || strings.TrimSpace(k.UserID) == "" ||
		strings.TrimSpace(k.ProjectID) == "" || strings.TrimSpace(k.DeviceID) == "" {
		return ErrInvalidScope
	}
	return nil
}

// SubscribeRequest configures or renews one project SSE stream.
// SessionToken is kept strictly in memory and never serialized in status or logs.
type SubscribeRequest struct {
	Key             ScopeKey      `json:"key"`
	PanelURL        string        `json:"panelUrl"`
	CredentialKind  string        `json:"credentialKind"`
	SessionToken    string        `json:"sessionToken"`
	LeaseDuration   time.Duration `json:"-"`
	InitialCursor   string        `json:"cursor"`
	SnapshotVersion int64         `json:"snapshotVersion"`
}

// Event is a normalized, cursor-tracked event forwarded from upstream SSE.
type Event struct {
	Key             ScopeKey `json:"key"`
	ScopeID         string   `json:"scopeId"`
	Stream          string   `json:"stream"`
	EventType       string   `json:"eventType"`
	TaskID          string   `json:"taskId,omitempty"`
	Cursor          string   `json:"cursor,omitempty"`
	SnapshotVersion int64    `json:"snapshotVersion,omitempty"`
	DueAt           string   `json:"dueAt,omitempty"`
	Reason          string   `json:"reason,omitempty"`
}

// StatusSnapshot is a sanitized, secret-free view of one subscription.
type StatusSnapshot struct {
	Key             ScopeKey  `json:"key"`
	ScopeID         string    `json:"scopeId"`
	State           State     `json:"state"`
	Cursor          string    `json:"cursor,omitempty"`
	SnapshotVersion int64     `json:"snapshotVersion,omitempty"`
	ExpiresAt       time.Time `json:"expiresAt"`
	ReconnectCount  int       `json:"reconnectCount"`
	LastErrorCode   string    `json:"lastErrorCode,omitempty"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

// Config configures a Broker instance.
type Config struct {
	HTTPClient *http.Client
	OnEvent    func(Event)
	// OnEventAck, when set, gates cursor advancement: cursor/snapshotVersion are
	// committed ONLY when OnEventAck returns true (worker accepted event_hint).
	OnEventAck func(Event) bool
	MinBackoff time.Duration
	MaxBackoff time.Duration
	Now        func() time.Time
}

type subEntry struct {
	key            ScopeKey
	scopeID        string
	panelURL       string
	endpoint       string
	token          string // strictly in-memory; wiped on stop/revoke/expire/auth failure
	state          State
	cursor         string
	snapshotVer    int64
	lastDedupKey   string
	expiresAt      time.Time
	reconnectCount int
	lastErrorCode  string
	updatedAt      time.Time
	cancel         context.CancelFunc
	gen            uint64
}

// Broker owns independent per-scope SSE goroutines.
type Broker struct {
	client     *http.Client
	onEvent    func(Event)
	onEventAck func(Event) bool
	minBackoff time.Duration
	maxBackoff time.Duration
	nowFn      func() time.Time

	mu      sync.Mutex
	baseCtx context.Context
	subs    map[string]*subEntry // scopeID -> entry
	seq     uint64
	wg      sync.WaitGroup
}

// NewBroker constructs a Broker ready for Start.
func NewBroker(cfg Config) *Broker {
	minB := cfg.MinBackoff
	if minB <= 0 {
		minB = DefaultMinBackoff
	}
	maxB := cfg.MaxBackoff
	if maxB <= 0 {
		maxB = DefaultMaxBackoff
	}
	if maxB < minB {
		maxB = minB
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{}
	}
	cloned := *hc
	cloned.Timeout = 0 // long-lived SSE; bounded by stream context & lease
	cloned.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return &Broker{
		client:     &cloned,
		onEvent:    cfg.OnEvent,
		onEventAck: cfg.OnEventAck,
		minBackoff: minB,
		maxBackoff: maxB,
		nowFn:      nowFn,
		subs:       make(map[string]*subEntry),
	}
}

// Start binds the parent lifecycle context for all managed streams.
func (b *Broker) Start(ctx context.Context) {
	b.mu.Lock()
	b.baseCtx = ctx
	b.mu.Unlock()
}

// Stop cancels every active stream, wipes in-memory tokens, and waits for exit.
func (b *Broker) Stop() {
	b.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(b.subs))
	for _, e := range b.subs {
		e.token = ""
		if e.cancel != nil {
			cancels = append(cancels, e.cancel)
			e.cancel = nil
		}
		if e.state != StateRevoked && e.state != StateExpired && e.state != StateAuthFailed {
			e.state = StateStopped
		}
		e.updatedAt = b.nowFn().UTC()
	}
	b.baseCtx = nil
	b.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	b.wg.Wait()
}

// ValidatePanelEndpoint accepts https:// origins or loopback http:// origins only.
// Rejects userinfo, fragments, query strings, and non-HTTP schemes.
func ValidatePanelEndpoint(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("%w: empty panel URL", ErrUntrustedOrigin)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%w: invalid URL", ErrUntrustedOrigin)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: userinfo, query, and fragment are forbidden", ErrUntrustedOrigin)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return "", fmt.Errorf("%w: missing host", ErrUntrustedOrigin)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		// Allowed for any valid HTTPS host.
	case "http":
		if !isLoopbackHost(host) {
			return "", fmt.Errorf("%w: plain HTTP allowed only for loopback", ErrUntrustedOrigin)
		}
	default:
		return "", fmt.Errorf("%w: unsupported scheme", ErrUntrustedOrigin)
	}
	return strings.TrimRight(u.String(), "/") + "/api/events", nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ValidateCredentialKind rejects MCP tokens, browser cookies, and parent secrets.
func ValidateCredentialKind(kind string) error {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "project_session", "event_grant":
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrForbiddenCredKind, kind)
	}
}

// Subscribe starts or renews an independent SSE subscription for one project scope.
// Renewing preserves the existing committed cursor and snapshotVersion.
func (b *Broker) Subscribe(req SubscribeRequest) (StatusSnapshot, error) {
	if err := req.Key.Valid(); err != nil {
		return StatusSnapshot{}, err
	}
	if err := ValidateCredentialKind(req.CredentialKind); err != nil {
		return StatusSnapshot{}, err
	}
	endpoint, err := ValidatePanelEndpoint(req.PanelURL)
	if err != nil {
		return StatusSnapshot{}, err
	}
	tok := strings.TrimSpace(req.SessionToken)
	if tok == "" {
		return StatusSnapshot{}, ErrMissingSession
	}
	lease := req.LeaseDuration
	if lease == 0 {
		lease = DefaultLease
	}
	if lease < 0 || lease > MaxLease {
		return StatusSnapshot{}, ErrInvalidLease
	}

	now := b.nowFn().UTC()
	sid := req.Key.ScopeID()

	b.mu.Lock()
	if b.baseCtx == nil {
		b.baseCtx = context.Background()
	}
	base := b.baseCtx

	var oldCancel context.CancelFunc
	entry, exists := b.subs[sid]
	if exists {
		oldCancel = entry.cancel
		entry.cancel = nil
		entry.key = req.Key
		entry.panelURL = strings.TrimRight(strings.TrimSpace(req.PanelURL), "/")
		entry.endpoint = endpoint
		entry.token = tok
		entry.expiresAt = now.Add(lease)
		entry.lastErrorCode = ""
		entry.state = StateConnecting
		entry.updatedAt = now
		if entry.cursor == "" && req.InitialCursor != "" {
			entry.cursor = req.InitialCursor
		}
		if req.SnapshotVersion > entry.snapshotVer {
			entry.snapshotVer = req.SnapshotVersion
		}
	} else {
		entry = &subEntry{
			key:         req.Key,
			scopeID:     sid,
			panelURL:    strings.TrimRight(strings.TrimSpace(req.PanelURL), "/"),
			endpoint:    endpoint,
			token:       tok,
			state:       StateConnecting,
			cursor:      strings.TrimSpace(req.InitialCursor),
			snapshotVer: req.SnapshotVersion,
			expiresAt:   now.Add(lease),
			updatedAt:   now,
		}
		b.subs[sid] = entry
	}
	b.seq++
	gen := b.seq
	entry.gen = gen
	streamCtx, cancel := context.WithDeadline(base, entry.expiresAt)
	entry.cancel = cancel
	snap := entry.snapshotLocked()
	b.wg.Add(1)
	b.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
	}

	go func() {
		defer b.wg.Done()
		defer cancel()
		b.runLoop(streamCtx, sid, gen)
	}()
	return snap, nil
}

// Revoke cancels one scope's stream, wipes its in-memory session token, and marks it revoked.
func (b *Broker) Revoke(key ScopeKey) bool {
	return b.stopScope(key.ScopeID(), StateRevoked, "revoked")
}

// Unsubscribe stops one scope's stream and wipes its in-memory session token.
func (b *Broker) Unsubscribe(key ScopeKey) bool {
	return b.stopScope(key.ScopeID(), StateStopped, "unsubscribed")
}

func (b *Broker) stopScope(sid string, target State, errCode string) bool {
	b.mu.Lock()
	e, ok := b.subs[sid]
	if !ok {
		b.mu.Unlock()
		return false
	}
	cancel := e.cancel
	e.cancel = nil
	e.token = ""
	e.state = target
	e.lastErrorCode = errCode
	e.updatedAt = b.nowFn().UTC()
	e.gen++
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return true
}

// StatusForIdentity returns sanitized snapshots strictly matching (instanceId, userId, deviceId).
// Revoked scopes are excluded so callers cannot leak revoked project metadata.
func (b *Broker) StatusForIdentity(instanceID, userID, deviceID string) []StatusSnapshot {
	instanceID = strings.TrimSpace(instanceID)
	userID = strings.TrimSpace(userID)
	deviceID = strings.TrimSpace(deviceID)
	out := make([]StatusSnapshot, 0)
	if instanceID == "" || userID == "" || deviceID == "" {
		return out
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.subs {
		if e.key.InstanceID != instanceID || e.key.UserID != userID || e.key.DeviceID != deviceID {
			continue
		}
		if e.state == StateRevoked {
			continue
		}
		out = append(out, e.snapshotLocked())
	}
	return out
}

func (e *subEntry) snapshotLocked() StatusSnapshot {
	return StatusSnapshot{
		Key:             e.key,
		ScopeID:         e.scopeID,
		State:           e.state,
		Cursor:          e.cursor,
		SnapshotVersion: e.snapshotVer,
		ExpiresAt:       e.expiresAt,
		ReconnectCount:  e.reconnectCount,
		LastErrorCode:   e.lastErrorCode,
		UpdatedAt:       e.updatedAt,
	}
}

func (b *Broker) runLoop(ctx context.Context, sid string, gen uint64) {
	backoff := b.minBackoff
	for {
		if ctx.Err() != nil {
			b.onContextEnd(sid, gen, ctx.Err())
			return
		}
		b.mu.Lock()
		e, ok := b.subs[sid]
		if !ok || e.gen != gen || e.token == "" {
			b.mu.Unlock()
			return
		}
		endpoint := e.endpoint
		tok := e.token
		key := e.key
		cursor := e.cursor
		b.mu.Unlock()

		authFailed, connected, statusErr := b.consumeOnce(ctx, sid, gen, endpoint, tok, key, cursor)
		if ctx.Err() != nil {
			b.onContextEnd(sid, gen, ctx.Err())
			return
		}
		if authFailed {
			b.mu.Lock()
			if e, ok := b.subs[sid]; ok && e.gen == gen {
				e.token = ""
				e.state = StateAuthFailed
				e.lastErrorCode = statusErr
				e.updatedAt = b.nowFn().UTC()
			}
			b.mu.Unlock()
			b.emit(Event{
				Key:       key,
				ScopeID:   sid,
				Stream:    "project_sse",
				EventType: "sse_auth_failed",
				Reason:    statusErr,
			})
			return
		}
		if connected {
			backoff = b.minBackoff
		}
		b.mu.Lock()
		if e, ok := b.subs[sid]; ok && e.gen == gen {
			e.state = StateReconn
			e.reconnectCount++
			e.lastErrorCode = statusErr
			e.updatedAt = b.nowFn().UTC()
		}
		b.mu.Unlock()
		b.emit(Event{
			Key:       key,
			ScopeID:   sid,
			Stream:    "project_sse",
			EventType: "sse_disconnected",
			Reason:    statusErr,
		})
		select {
		case <-ctx.Done():
			b.onContextEnd(sid, gen, ctx.Err())
			return
		case <-time.After(backoff):
			backoff *= 2
			if backoff > b.maxBackoff {
				backoff = b.maxBackoff
			}
		}
	}
}

func (b *Broker) onContextEnd(sid string, gen uint64, err error) {
	b.mu.Lock()
	e, ok := b.subs[sid]
	if !ok || e.gen != gen {
		b.mu.Unlock()
		return
	}
	e.token = ""
	var expiredKey ScopeKey
	emitExpired := false
	if errors.Is(err, context.DeadlineExceeded) {
		e.state = StateExpired
		e.lastErrorCode = "lease_expired"
		expiredKey = e.key
		emitExpired = true
	} else if e.state != StateRevoked && e.state != StateAuthFailed {
		e.state = StateStopped
	}
	e.updatedAt = b.nowFn().UTC()
	b.mu.Unlock()
	if emitExpired {
		b.emit(Event{
			Key:       expiredKey,
			ScopeID:   sid,
			Stream:    "project_sse",
			EventType: "sse_expired",
			Reason:    "lease_expired",
		})
	}
}

func (b *Broker) consumeOnce(
	ctx context.Context,
	sid string,
	gen uint64,
	endpoint string,
	token string,
	key ScopeKey,
	cursor string,
) (authFailed bool, connected bool, errCode string) {
	payload := map[string]any{"projectId": key.ProjectID}
	if cursor != "" {
		payload["cursor"] = cursor
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return false, false, "bad_request"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	if cursor != "" {
		req.Header.Set("Last-Event-ID", cursor)
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return false, false, "connect_error"
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return true, false, fmt.Sprintf("http_%d", resp.StatusCode)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return true, false, "redirect_blocked"
	}
	if resp.StatusCode != http.StatusOK {
		return false, false, fmt.Sprintf("http_%d", resp.StatusCode)
	}

	b.mu.Lock()
	if e, ok := b.subs[sid]; ok && e.gen == gen {
		e.state = StateConnected
		e.lastErrorCode = ""
		e.updatedAt = b.nowFn().UTC()
	}
	b.mu.Unlock()
	b.emit(Event{
		Key:       key,
		ScopeID:   sid,
		Stream:    "project_sse",
		EventType: "sse_connected",
		Cursor:    cursor,
		Reason:    "connected",
	})

	reader := bufio.NewReaderSize(resp.Body, 32*1024)
	var eventName, eventID string
	var dataLines []string
	flush := func() {
		if len(dataLines) == 0 && eventName == "" {
			return
		}
		raw := strings.Join(dataLines, "\n")
		var parsed struct {
			Type            string `json:"type"`
			TaskID          string `json:"taskId"`
			Cursor          string `json:"cursor"`
			SnapshotVersion int64  `json:"snapshotVersion"`
			DueAt           string `json:"dueAt"`
			Reason          string `json:"reason"`
		}
		_ = json.Unmarshal([]byte(raw), &parsed)
		evType := strings.TrimSpace(eventName)
		if evType == "" {
			evType = strings.TrimSpace(parsed.Type)
		}
		if evType == "" {
			evType = "sync.batch"
		}
		cur := strings.TrimSpace(parsed.Cursor)
		if cur == "" {
			cur = strings.TrimSpace(eventID)
		}
		eventName, eventID = "", ""
		dataLines = nil

		ev := b.filterCandidate(sid, gen, key, evType, parsed.TaskID, cur, parsed.SnapshotVersion, parsed.DueAt, parsed.Reason)
		if ev == nil {
			return
		}
		if b.emitAck(*ev) {
			b.commitCursor(sid, gen, ev.EventType, ev.TaskID, ev.Cursor, ev.SnapshotVersion)
		}
	}

	for {
		line, rerr := reader.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		switch {
		case trimmed == "":
			flush()
		case strings.HasPrefix(trimmed, "event:"):
			eventName = strings.TrimSpace(trimmed[6:])
		case strings.HasPrefix(trimmed, "id:"):
			eventID = strings.TrimSpace(trimmed[3:])
		case strings.HasPrefix(trimmed, "data:"):
			dataLines = append(dataLines, strings.TrimSpace(trimmed[5:]))
		}
		if rerr != nil {
			flush()
			return false, true, "stream_eof"
		}
	}
}

func (b *Broker) filterCandidate(
	sid string,
	gen uint64,
	key ScopeKey,
	evType string,
	taskID string,
	cursor string,
	snapVer int64,
	dueAt string,
	reason string,
) *Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.subs[sid]
	if !ok || e.gen != gen || e.state == StateRevoked {
		return nil
	}
	if snapVer > 0 && e.snapshotVer > 0 && snapVer < e.snapshotVer {
		return nil // stale event
	}
	dedupKey := fmt.Sprintf("%s|%d|%s|%s", cursor, snapVer, evType, taskID)
	if cursor != "" && dedupKey == e.lastDedupKey {
		return nil // duplicate event
	}
	if reason == "" {
		reason = "project_sse"
	}
	return &Event{
		Key:             key,
		ScopeID:         sid,
		Stream:          "project_sse",
		EventType:       evType,
		TaskID:          taskID,
		Cursor:          cursor,
		SnapshotVersion: snapVer,
		DueAt:           strings.TrimSpace(dueAt),
		Reason:          reason,
	}
}

func (b *Broker) commitCursor(sid string, gen uint64, evType, taskID, cursor string, snapVer int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.subs[sid]
	if !ok || e.gen != gen || e.state == StateRevoked {
		return
	}
	if cursor != "" {
		e.cursor = cursor
		e.lastDedupKey = fmt.Sprintf("%s|%d|%s|%s", cursor, snapVer, evType, taskID)
	}
	if snapVer > e.snapshotVer {
		e.snapshotVer = snapVer
	}
	e.updatedAt = b.nowFn().UTC()
}

func (b *Broker) emitAck(ev Event) bool {
	if b.onEventAck != nil {
		return b.onEventAck(ev)
	}
	if b.onEvent != nil {
		b.onEvent(ev)
	}
	return true
}

func (b *Broker) emit(ev Event) {
	if b.onEventAck != nil {
		_ = b.onEventAck(ev)
		return
	}
	if b.onEvent != nil {
		b.onEvent(ev)
	}
}

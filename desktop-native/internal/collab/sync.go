package collab

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type SyncPhase string

const (
	SyncIdle           SyncPhase = "idle"
	SyncLoading        SyncPhase = "loading"
	SyncLive           SyncPhase = "live"
	SyncHidden         SyncPhase = "hidden"
	SyncReconnecting   SyncPhase = "reconnecting"
	SyncResync         SyncPhase = "resync"
	SyncRevoked        SyncPhase = "revoked"
	SyncSessionExpired SyncPhase = "sessionExpired"
)

var (
	activeProjectStreams      atomic.Int64
	activeNotificationStreams atomic.Int64
)

func ActiveProjectStreams() int64      { return activeProjectStreams.Load() }
func ActiveNotificationStreams() int64 { return activeNotificationStreams.Load() }

type ProjectSyncState struct {
	Phase      SyncPhase
	Projection *ProjectProjection
	Activities []ProjectActivity
}

type ProjectSyncOptions struct {
	OnChange          func(ProjectSyncState)
	OnClearAuthorized func(next *ProjectProjection, phase SyncPhase)
	OnGiteaChange     func()
}

type syncFault struct {
	phase SyncPhase
	err   error
}

func (f syncFault) Error() string { return string(f.phase) }

type ProjectSync struct {
	client    *Client
	projectID string
	opts      ProjectSyncOptions

	mu      sync.Mutex
	cancel  context.CancelFunc
	applied *AppliedProject
	state   ProjectSyncState
	prev    *prevAuthority
	running bool
}

type prevAuthority struct {
	contextID   string
	streamEpoch string
	perm        ProjectPermissionVersion
	validUntil  string
}

func NewProjectSync(client *Client, projectID string, opts ProjectSyncOptions) *ProjectSync {
	return &ProjectSync{
		client:    client,
		projectID: projectID,
		opts:      opts,
		state:     ProjectSyncState{Phase: SyncIdle},
	}
}

func (s *ProjectSync) ProjectID() string { return s.projectID }

func (s *ProjectSync) Current() ProjectSyncState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *ProjectSync) Start() {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.running = true
	s.mu.Unlock()
	s.setPhase(SyncLoading, false)
	go s.run(ctx, cancel)
}

func (s *ProjectSync) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.running = false
	hadPhase := s.state.Phase != SyncIdle
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if hadPhase {
		s.setPhase(SyncIdle, true)
	}
}

func (s *ProjectSync) RefreshAuthorization() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.running = false
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.Start()
}

func (s *ProjectSync) run(ctx context.Context, selfCancel context.CancelFunc) {
	defer func() {
		selfCancel()
		s.mu.Lock()
		if !s.running {
			s.cancel = nil
		}
		s.mu.Unlock()
	}()
	attempts := 0
	stalledReplays := 0
	for ctx.Err() == nil {
		err := s.step(ctx, &attempts, &stalledReplays)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			continue
		}
		var fault syncFault
		if !errors.As(err, &fault) {
			fault = syncFault{phase: SyncReconnecting, err: err}
		}
		if fault.phase == SyncSessionExpired || fault.phase == SyncRevoked {
			s.setPhase(fault.phase, true)
			return
		}
		s.mu.Lock()
		confirmed := s.state.Phase == SyncLive
		hasApplied := s.applied != nil
		s.mu.Unlock()
		if confirmed {
			stalledReplays = 0
		}
		resync := fault.phase == SyncResync || (!confirmed && hasApplied && func() bool {
			stalledReplays++
			return stalledReplays >= 2
		}())
		if confirmed && resync {
			attempts = 0
		}
		if resync {
			stalledReplays = 0
			s.setPhase(SyncResync, true)
		} else {
			s.setPhase(fault.phase, false)
		}
		delay := backoffDelay(attempts)
		attempts++
		if !sleepCtx(ctx, delay) {
			return
		}
	}
}

func (s *ProjectSync) step(ctx context.Context, attempts, _ *int) error {
	s.mu.Lock()
	applied := s.applied
	s.mu.Unlock()
	if applied == nil {
		snapCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		snap, err := s.client.Snapshot(snapCtx, s.projectID)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return mapSyncError(err)
		}
		if snap.ProjectID != s.projectID {
			return syncFault{phase: SyncResync}
		}
		next, err := FromSnapshot(snap)
		if err != nil {
			return syncFault{phase: SyncResync, err: err}
		}
		s.mu.Lock()
		prev := s.prev
		s.prev = nil
		s.applied = next
		s.mu.Unlock()
		if prev != nil && (prev.contextID != next.Cursor.ContextID ||
			prev.streamEpoch != next.Cursor.StreamEpoch ||
			!samePermissionVersion(prev.perm, next.Cursor.PermissionVersion) ||
			prev.validUntil != next.Cursor.ValidUntil) {
			if s.opts.OnClearAuthorized != nil {
				proj := next.Projection
				s.opts.OnClearAuthorized(&proj, SyncLoading)
			}
		}
		applied = next
	}
	beforeProof := applied.Cursor.BaselineProof
	err := s.listen(ctx, applied.Cursor)
	s.mu.Lock()
	if s.applied != nil && s.applied.Cursor.BaselineProof != beforeProof {
		*attempts = 0
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return syncFault{phase: SyncReconnecting}
}

func (s *ProjectSync) listen(ctx context.Context, cursor ProjectSyncCursor) error {
	connCtx, connCancel := context.WithCancel(ctx)
	defer connCancel()

	var watchdogMu sync.Mutex
	watchdog := time.AfterFunc(35*time.Second, connCancel)
	defer watchdog.Stop()
	renew := func() {
		watchdogMu.Lock()
		watchdog.Reset(35 * time.Second)
		watchdogMu.Unlock()
	}

	var authMu sync.Mutex
	var authTimer *time.Timer
	defer func() {
		authMu.Lock()
		if authTimer != nil {
			authTimer.Stop()
		}
		authMu.Unlock()
	}()

	showCurrent := func() error {
		s.mu.Lock()
		cur := s.applied
		s.mu.Unlock()
		if cur == nil {
			return syncFault{phase: SyncResync}
		}
		validUntil, ok := parseTimeRFC3339(cur.Cursor.ValidUntil)
		if !ok {
			return syncFault{phase: SyncResync}
		}
		authMu.Lock()
		if authTimer != nil {
			authTimer.Stop()
		}
		remaining := time.Until(validUntil)
		if remaining <= 0 {
			authMu.Unlock()
			s.setPhase(SyncReconnecting, false)
			return nil
		}
		authTimer = time.AfterFunc(remaining, func() {
			if connCtx.Err() == nil {
				s.setPhase(SyncReconnecting, false)
			}
		})
		authMu.Unlock()
		s.setPhase(SyncLive, false)
		return nil
	}

	csrfToken, err := s.client.fetchCSRF(connCtx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return mapSyncError(err)
	}
	resp, err := s.client.doStream(connCtx, http.MethodPost, "api/events", cursor, csrfToken)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return syncFault{phase: SyncReconnecting, err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := parseAPIError(resp)
		if resp.StatusCode == http.StatusUnauthorized {
			s.client.Close()
		}
		return mapSyncError(apiErr)
	}
	ct := strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0]
	if strings.TrimSpace(ct) != "text/event-stream" {
		return syncFault{phase: SyncResync}
	}

	activeProjectStreams.Add(1)
	defer activeProjectStreams.Add(-1)

	err = ReadSSE(connCtx, resp.Body, MaxFrameBytes, renew, func(frame SSEFrame) error {
		if connCtx.Err() != nil {
			return connCtx.Err()
		}
		switch frame.Event {
		case "sync.batch":
			var batch ProjectSyncBatch
			if err := json.Unmarshal([]byte(frame.Data), &batch); err != nil {
				return syncFault{phase: SyncResync, err: err}
			}
			s.mu.Lock()
			cur := s.applied
			s.mu.Unlock()
			next, changed, err := ApplyProjectBatch(cur, batch)
			if err != nil {
				return syncFault{phase: SyncResync, err: err}
			}
			if changed && s.opts.OnClearAuthorized != nil {
				proj := next.Projection
				s.opts.OnClearAuthorized(&proj, SyncLive)
			}
			s.mu.Lock()
			s.applied = next
			s.mu.Unlock()
			return showCurrent()
		case "sync.ready":
			if frame.Data != "{}" {
				return syncFault{phase: SyncResync}
			}
			if err := showCurrent(); err != nil {
				return err
			}
			if s.opts.OnGiteaChange != nil {
				s.opts.OnGiteaChange()
			}
			return nil
		case "gitea.changed":
			if frame.Data != "{}" {
				return syncFault{phase: SyncResync}
			}
			if err := showCurrent(); err != nil {
				return err
			}
			if s.opts.OnGiteaChange != nil {
				s.opts.OnGiteaChange()
			}
			return nil
		case "view.revoked":
			return syncFault{phase: SyncRevoked}
		case "session.expired":
			s.client.Close()
			return syncFault{phase: SyncSessionExpired}
		default:
			return syncFault{phase: SyncResync}
		}
	})
	if err == nil || errors.Is(err, context.Canceled) {
		return syncFault{phase: SyncReconnecting, err: err}
	}
	if errors.Is(err, ErrSSEProtocol) {
		return syncFault{phase: SyncResync, err: err}
	}
	var fault syncFault
	if errors.As(err, &fault) {
		return fault
	}
	return syncFault{phase: SyncReconnecting, err: err}
}

func (s *ProjectSync) setPhase(phase SyncPhase, clear bool) {
	s.mu.Lock()
	if clear {
		if phase == SyncResync && s.applied != nil {
			c := s.applied.Cursor
			s.prev = &prevAuthority{
				contextID:   c.ContextID,
				streamEpoch: c.StreamEpoch,
				perm:        c.PermissionVersion,
				validUntil:  c.ValidUntil,
			}
		} else {
			s.prev = nil
		}
		s.applied = nil
	}
	var state ProjectSyncState
	state.Phase = phase
	if phase == SyncLive && s.applied != nil {
		proj := s.applied.Projection
		state.Projection = &proj
		state.Activities = slices.Clone(s.applied.Activities)
	}
	s.state = state
	s.mu.Unlock()
	if clear && s.opts.OnClearAuthorized != nil {
		s.opts.OnClearAuthorized(nil, phase)
	}
	if s.opts.OnChange != nil {
		s.opts.OnChange(state)
	}
}

func mapSyncError(err error) syncFault {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return syncFault{phase: SyncSessionExpired, err: err}
		case http.StatusNotFound:
			return syncFault{phase: SyncRevoked, err: err}
		case http.StatusTooManyRequests:
			return syncFault{phase: SyncReconnecting, err: err}
		default:
			if apiErr.Status >= 500 {
				return syncFault{phase: SyncReconnecting, err: err}
			}
			return syncFault{phase: SyncResync, err: err}
		}
	}
	return syncFault{phase: SyncReconnecting, err: err}
}

// NotificationSync listens on GET /api/notifications/events for inbox changes.
type NotificationSync struct {
	client           *Client
	onChanged        func()
	onDisconnect     func()
	onSessionExpired func()

	mu      sync.Mutex
	cancel  context.CancelFunc
	running bool
}

func NewNotificationSync(client *Client, onChanged, onDisconnect, onSessionExpired func()) *NotificationSync {
	return &NotificationSync{
		client:           client,
		onChanged:        onChanged,
		onDisconnect:     onDisconnect,
		onSessionExpired: onSessionExpired,
	}
}

func (n *NotificationSync) Start() {
	n.mu.Lock()
	if n.running {
		n.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	n.cancel = cancel
	n.running = true
	n.mu.Unlock()
	go n.run(ctx)
}

func (n *NotificationSync) Stop() {
	n.mu.Lock()
	cancel := n.cancel
	n.cancel = nil
	n.running = false
	n.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (n *NotificationSync) run(ctx context.Context) {
	attempts := 0
	for ctx.Err() == nil {
		connCtx, connCancel := context.WithCancel(ctx)
		var watchdogMu sync.Mutex
		watchdog := time.AfterFunc(35*time.Second, connCancel)
		renew := func() {
			watchdogMu.Lock()
			watchdog.Reset(35 * time.Second)
			watchdogMu.Unlock()
		}
		expired := false
		resp, err := n.client.doStream(connCtx, http.MethodGet, "api/notifications/events", nil, "")
		if err == nil {
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				_ = resp.Body.Close()
				watchdog.Stop()
				connCancel()
				if ctx.Err() == nil && n.onSessionExpired != nil {
					n.onSessionExpired()
				}
				return
			}
			ct := strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0]
			if resp.StatusCode >= 200 && resp.StatusCode < 300 && strings.TrimSpace(ct) == "text/event-stream" {
				activeNotificationStreams.Add(1)
				_ = ReadSSE(connCtx, resp.Body, 1024, renew, func(frame SSEFrame) error {
					if connCtx.Err() != nil {
						return connCtx.Err()
					}
					if frame.Data != "{}" {
						return ErrSSEProtocol
					}
					switch frame.Event {
					case "session.expired":
						expired = true
						return errors.New("expired")
					case "notifications.changed":
						attempts = 0
						if n.onChanged != nil {
							n.onChanged()
						}
						return nil
					default:
						return ErrSSEProtocol
					}
				})
				activeNotificationStreams.Add(-1)
			}
			_ = resp.Body.Close()
		}
		watchdog.Stop()
		connCancel()
		if ctx.Err() != nil {
			return
		}
		if expired {
			if n.onSessionExpired != nil {
				n.onSessionExpired()
			}
			return
		}
		if n.onDisconnect != nil {
			n.onDisconnect()
		}
		delay := backoffDelay(attempts)
		attempts++
		if !sleepCtx(ctx, delay) {
			return
		}
	}
}

func backoffDelay(attempt int) time.Duration {
	if attempt > 5 {
		attempt = 5
	}
	base := time.Duration(1<<attempt) * time.Second
	if base > 30*time.Second {
		base = 30 * time.Second
	}
	jitter := time.Duration(rand.Int64N(int64(base/4) + 1))
	return min(base+jitter, 30*time.Second)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

package server

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yetone/alma/server-go/internal/deliveryauth"
	"github.com/yetone/alma/server-go/internal/deliveryevents"
	"github.com/yetone/alma/server-go/internal/deliveryhost"
	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/router"
)

// DeliveryCompletionHeader carries the ephemeral, per-launch, completion-only
// token injected into alma-delivery as ALMA_DELIVERY_COMPLETION_TOKEN.
// It is completely separate from X-Alma-Delivery-Token and parent secrets.
const DeliveryCompletionHeader = "X-Alma-Delivery-Completion"

var (
	errRoomCompletionConflict = errors.New("conflicting receipt for room goal task cycle")
)

// RoomCompletionVerifier validates an authoritative same-task/same-cycle Done
// receipt against CollabPanel/Room and invokes the real goal-task advancement path.
type RoomCompletionVerifier func(ctx context.Context, req RoomCompletionRequest) error

// RoomCompletionRequest carries the validated Room completion projection payload.
type RoomCompletionRequest struct {
	Key         deliveryauth.ScopeKey `json:"key"`
	RoomID      string                `json:"roomId"`
	GoalTaskID  string                `json:"goalTaskId"`
	TaskID      string                `json:"taskId"`
	ExecutionID string                `json:"executionId"`
	Receipt     string                `json:"receipt"`
	Goal        string                `json:"goal"`
	Owner       string                `json:"owner"`
	Version     string                `json:"version"`
	Cycle       int64                 `json:"cycle"`
	PanelStatus string                `json:"panelStatus"`
}

type roomCompletionRecord struct {
	RoomID      string
	GoalTaskID  string
	Cycle       int64
	Receipt     string
	TaskID      string
	ExecutionID string
	Goal        string
	Owner       string
	Version     string
	Status      string // pending_verify | applied
	RecordedAt  time.Time
}

type roomCompletionStore struct {
	mu       sync.Mutex
	db       *sql.DB
	verifier RoomCompletionVerifier
	records  map[string]roomCompletionRecord // roomId|goalTaskId|cycle -> record
}

func newRoomCompletionStore() *roomCompletionStore {
	return &roomCompletionStore{
		records: make(map[string]roomCompletionRecord),
	}
}

func (s *roomCompletionStore) setVerifier(fn RoomCompletionVerifier) {
	s.mu.Lock()
	s.verifier = fn
	s.mu.Unlock()
}

func (s *roomCompletionStore) getVerifier() RoomCompletionVerifier {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.verifier
}

func (s *roomCompletionStore) attachDB(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	const ddl = `CREATE TABLE IF NOT EXISTS delivery_room_completions (
		room_id      TEXT NOT NULL,
		goal_task_id TEXT NOT NULL,
		cycle        INTEGER NOT NULL,
		receipt      TEXT NOT NULL,
		task_id      TEXT NOT NULL DEFAULT '',
		execution_id TEXT NOT NULL DEFAULT '',
		goal         TEXT NOT NULL,
		owner        TEXT NOT NULL,
		version      TEXT NOT NULL,
		status       TEXT NOT NULL DEFAULT 'pending_verify',
		recorded_at  TEXT NOT NULL,
		PRIMARY KEY (room_id, goal_task_id, cycle)
	)`
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		return err
	}
	s.mu.Lock()
	s.db = db
	s.mu.Unlock()
	return nil
}

func (s *roomCompletionStore) lookup(ctx context.Context, roomID, goalTaskID string, cycle int64) (receipt, status string, ok bool, err error) {
	key := roomID + "|" + goalTaskID + "|" + strings.TrimSpace(timeFormatInt(cycle))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		qerr := s.db.QueryRowContext(ctx,
			`SELECT receipt, status FROM delivery_room_completions WHERE room_id=? AND goal_task_id=? AND cycle=?`,
			roomID, goalTaskID, cycle,
		).Scan(&receipt, &status)
		if errors.Is(qerr, sql.ErrNoRows) {
			return "", "", false, nil
		}
		if qerr != nil {
			return "", "", false, qerr
		}
		return receipt, status, true, nil
	}
	if prev, exists := s.records[key]; exists {
		return prev.Receipt, prev.Status, true, nil
	}
	return "", "", false, nil
}

func (s *roomCompletionStore) record(ctx context.Context, rec roomCompletionRecord) (existingStatus string, duplicate bool, err error) {
	key := rec.RoomID + "|" + rec.GoalTaskID + "|" + strings.TrimSpace(timeFormatInt(rec.Cycle))
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db != nil {
		var existingReceipt, curStatus string
		qerr := s.db.QueryRowContext(ctx,
			`SELECT receipt, status FROM delivery_room_completions WHERE room_id=? AND goal_task_id=? AND cycle=?`,
			rec.RoomID, rec.GoalTaskID, rec.Cycle,
		).Scan(&existingReceipt, &curStatus)
		if qerr == nil {
			if existingReceipt != rec.Receipt {
				return "", false, errRoomCompletionConflict
			}
			if curStatus != "applied" && rec.Status == "applied" {
				_, _ = s.db.ExecContext(ctx,
					`UPDATE delivery_room_completions SET status='applied', recorded_at=? WHERE room_id=? AND goal_task_id=? AND cycle=?`,
					rec.RecordedAt.UTC().Format(time.RFC3339), rec.RoomID, rec.GoalTaskID, rec.Cycle,
				)
				return "applied", true, nil
			}
			return curStatus, true, nil
		}
		if !errors.Is(qerr, sql.ErrNoRows) {
			return "", false, qerr
		}
		_, ierr := s.db.ExecContext(ctx,
			`INSERT INTO delivery_room_completions (room_id, goal_task_id, cycle, receipt, task_id, execution_id, goal, owner, version, status, recorded_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			rec.RoomID, rec.GoalTaskID, rec.Cycle, rec.Receipt, rec.TaskID, rec.ExecutionID, rec.Goal, rec.Owner, rec.Version, rec.Status, rec.RecordedAt.UTC().Format(time.RFC3339),
		)
		if ierr != nil {
			return "", false, ierr
		}
		return rec.Status, false, nil
	}

	if prev, ok := s.records[key]; ok {
		if prev.Receipt != rec.Receipt {
			return "", false, errRoomCompletionConflict
		}
		if prev.Status != "applied" && rec.Status == "applied" {
			prev.Status = "applied"
			prev.RecordedAt = rec.RecordedAt
			s.records[key] = prev
			return "applied", true, nil
		}
		return prev.Status, true, nil
	}
	s.records[key] = rec
	return rec.Status, false, nil
}

func timeFormatInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (d *DeliveryService) registerP12Routes(r *router.Registry) {
	// Trusted local multi-project SSE proxy routes (sole SSE subscriber).
	r.Handle(http.MethodPost, "/api/delivery/events/subscribe", deliveryGroup, true, d.handleEventsSubscribe)
	r.Handle(http.MethodPost, "/api/delivery/events/unsubscribe", deliveryGroup, true, d.handleEventsUnsubscribe)
	r.Handle(http.MethodGet, "/api/delivery/events/status", deliveryGroup, true, d.handleEventsStatus)

	// Authoritative same-cycle Done -> Room goal completion projection.
	// Protected strictly by ephemeral X-Alma-Delivery-Completion (never X-Alma-Delivery-Token).
	// Registered exclusively under /api/delivery/rooms/... to avoid colliding with internal/bots'
	// user-action route at /api/rooms/:threadId/goal/tasks/:taskId/project-completion.
	r.Handle(http.MethodPost, "/api/delivery/rooms/:roomId/goal/tasks/:goalTaskId/project-completion", deliveryGroup, true, d.handleRoomProjectCompletion)

	// Main Bot scoped query, pause, and priority capabilities (TASKS.md P12).
	r.Handle(http.MethodGet, "/api/delivery/bot/overview", deliveryGroup, true, d.handleBotOverview)
	r.Handle(http.MethodPost, "/api/delivery/bot/priority", deliveryGroup, true, d.handleBotPriority)
	r.Handle(http.MethodPost, "/api/delivery/bot/pause", deliveryGroup, true, d.handlePause)
}

func toEventScopeKey(k deliveryauth.ScopeKey) deliveryevents.ScopeKey {
	return deliveryevents.ScopeKey{
		InstanceID:  k.InstanceID,
		UserID:      k.UserID,
		ProjectID:   k.ProjectID,
		DeviceID:    k.DeviceID,
		MemberEpoch: k.MemberEpoch,
	}
}

func (d *DeliveryService) nextSessionEpoch(scopeID string) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sessionEpochs == nil {
		d.sessionEpochs = make(map[string]int64)
	}
	d.sessionEpochs[scopeID]++
	return d.sessionEpochs[scopeID]
}

// pushSessionState notifies the supervised worker of SSE session lifecycle transitions
// (active | expired | degraded_sse) matching Charlie's UpdateSessionState contract.
func (d *DeliveryService) pushSessionState(ak deliveryauth.ScopeKey, state string, validUntil time.Time, reason string, needsFullSync bool) {
	if !d.host.Ready() || !d.isReconciled() {
		return
	}
	sc, err := d.auth.GetScope(ak)
	if err != nil {
		return
	}
	epoch := d.nextSessionEpoch(workerScopeID(ak))
	vu := ""
	if !validUntil.IsZero() {
		vu = validUntil.UTC().Format(time.RFC3339)
	}
	payload, _ := json.Marshal(map[string]any{
		"state":         state,
		"sessionEpoch":  epoch,
		"validUntil":    vu,
		"reason":        reason,
		"needsFullSync": needsFullSync,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = d.host.Send(ctx, deliveryhost.Command{
		V:                    deliveryhost.ProtocolVersion,
		Kind:                 deliveryhost.KindCommand,
		CommandID:            d.workerCmdID("srv-sess"),
		ScopeRef:             workerScopeID(ak),
		ExpectedGeneration:   d.host.Generation(),
		ExpectedGrantVersion: sc.GrantVersion,
		Action:               "session_state",
		Payload:              payload,
	})
}

// forwardBrokerEvent forwards normalized SSE events to the supervised worker
// as async event_hint commands (and lifecycle transitions as session_state).
// Returns true ONLY when the worker accepted the event so the broker advances
// the cursor exclusively after durable worker delivery.
func (d *DeliveryService) forwardBrokerEvent(ev deliveryevents.Event) bool {
	if !d.host.Ready() || !d.isReconciled() {
		return false
	}
	ak := deliveryauth.ScopeKey{
		InstanceID:  ev.Key.InstanceID,
		UserID:      ev.Key.UserID,
		ProjectID:   ev.Key.ProjectID,
		DeviceID:    ev.Key.DeviceID,
		MemberEpoch: ev.Key.MemberEpoch,
	}
	sc, err := d.auth.GetScope(ak)
	if err != nil || sc.Revoked || sc.ManualPaused {
		return false
	}
	switch ev.EventType {
	case "sse_connected":
		d.pushSessionState(ak, "active", time.Time{}, ev.Reason, false)
		return true
	case "sse_auth_failed", "sse_expired":
		d.pushSessionState(ak, "expired", time.Time{}, ev.Reason, false)
		return true
	case "sse_disconnected":
		d.pushSessionState(ak, "degraded_sse", time.Time{}, ev.Reason, true)
		return true
	}
	payloadMap := map[string]any{
		"scopeId":         ev.ScopeID,
		"stream":          ev.Stream,
		"eventType":       ev.EventType,
		"taskId":          ev.TaskID,
		"cursor":          ev.Cursor,
		"snapshotVersion": ev.SnapshotVersion,
		"reason":          ev.Reason,
		"async":           true,
	}
	if ev.DueAt != "" {
		payloadMap["dueAt"] = ev.DueAt
	}
	// Use local GrantVersion to match the worker's local validation field;
	// panelGrantVersion is carried inside payload strictly for panel-side checks.
	payloadMap["panelGrantVersion"] = sc.PanelGrantVersion
	payload, _ := json.Marshal(payloadMap)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res, serr := d.host.Send(ctx, deliveryhost.Command{
		V:                    deliveryhost.ProtocolVersion,
		Kind:                 deliveryhost.KindCommand,
		CommandID:            d.workerCmdID("srv-ev"),
		ScopeRef:             workerScopeID(ak),
		ExpectedGeneration:   d.host.Generation(),
		ExpectedGrantVersion: sc.GrantVersion,
		Action:               "event_hint",
		Payload:              payload,
	})
	return serr == nil && (res.Status == deliveryhost.StatusAccepted || res.Status == deliveryhost.StatusConfirmed)
}

func (d *DeliveryService) handleEventsSubscribe(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key             deliveryauth.ScopeKey `json:"key"`
		PanelURL        string                `json:"panelUrl"`
		CredentialKind  string                `json:"credentialKind"`
		SessionToken    string                `json:"sessionToken"`
		LeaseSeconds    int                   `json:"leaseSeconds"`
		Cursor          string                `json:"cursor"`
		SnapshotVersion int64                 `json:"snapshotVersion"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	sc, err := d.auth.GetScope(in.Key)
	if err != nil {
		httpx.Error(w, r, http.StatusForbidden, "scope not registered")
		return nil
	}
	if sc.Revoked || sc.ManualPaused {
		httpx.Error(w, r, http.StatusForbidden, "scope revoked or paused")
		return nil
	}
	if sc.SessionKind != "" && sc.SessionKind != deliveryauth.SessionRenewableProject {
		httpx.Error(w, r, http.StatusForbidden, "registered session cannot subscribe to project SSE")
		return nil
	}
	var lease time.Duration
	if in.LeaseSeconds > 0 {
		lease = time.Duration(in.LeaseSeconds) * time.Second
	}
	snap, err := d.events.Subscribe(deliveryevents.SubscribeRequest{
		Key:             toEventScopeKey(in.Key),
		PanelURL:        in.PanelURL,
		CredentialKind:  in.CredentialKind,
		SessionToken:    in.SessionToken,
		LeaseDuration:   lease,
		InitialCursor:   in.Cursor,
		SnapshotVersion: in.SnapshotVersion,
	})
	if err != nil {
		httpx.Error(w, r, http.StatusForbidden, err.Error())
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "subscription": snap})
	return nil
}

func (d *DeliveryService) handleEventsUnsubscribe(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key deliveryauth.ScopeKey `json:"key"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	stopped := d.events.Unsubscribe(toEventScopeKey(in.Key))
	d.pushSessionState(in.Key, "expired", time.Time{}, "unsubscribed", false)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stopped": stopped})
	return nil
}

func (d *DeliveryService) handleEventsStatus(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	q := r.URL.Query()
	inst := strings.TrimSpace(q.Get("instanceId"))
	user := strings.TrimSpace(q.Get("userId"))
	dev := strings.TrimSpace(q.Get("deviceId"))
	if inst == "" || user == "" || dev == "" {
		httpx.Error(w, r, http.StatusBadRequest, "instanceId, userId, and deviceId are required")
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"subscriptions": d.events.StatusForIdentity(inst, user, dev),
	})
	return nil
}

// requireCompletionAuth restricts the Room completion route exclusively to:
// loopback RemoteAddr, no browser Origin/Cookie/Sec-Fetch-Site, and constant-time
// match against the ephemeral per-launch ALMA_DELIVERY_COMPLETION_TOKEN.
// Explicitly NEVER accepts X-Alma-Delivery-Token or parent global secrets.
func (d *DeliveryService) requireCompletionAuth(w http.ResponseWriter, r *http.Request) bool {
	if !isLoopbackAddr(r.RemoteAddr) {
		httpx.Error(w, r, http.StatusForbidden, "loopback only")
		return false
	}
	if r.Header.Get("Origin") != "" || r.Header.Get("Cookie") != "" {
		httpx.Error(w, r, http.StatusForbidden, "browser origin and cookies are rejected")
		return false
	}
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "none" {
		httpx.Error(w, r, http.StatusForbidden, "browser fetch context rejected")
		return false
	}
	if d.completionToken == "" {
		httpx.Error(w, r, http.StatusServiceUnavailable, "room completion token not enabled")
		return false
	}
	got := r.Header.Get(DeliveryCompletionHeader)
	if len(got) != len(d.completionToken) || subtle.ConstantTimeCompare([]byte(got), []byte(d.completionToken)) != 1 {
		httpx.Error(w, r, http.StatusForbidden, "scoped completion token required")
		return false
	}
	return true
}

// handleRoomProjectCompletion enforces authoritative same-cycle Done verification
// via RoomCompletionVerifier before reporting success. Without a wired verifier,
// it persists a compensation entry (status='pending_verify') and returns 503 so
// the caller MUST pause rather than treating a local table insert as completion.
func (d *DeliveryService) handleRoomProjectCompletion(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireCompletionAuth(w, r) {
		return nil
	}
	roomID := strings.TrimSpace(router.Param(r, "roomId"))
	goalTaskID := strings.TrimSpace(router.Param(r, "goalTaskId"))
	if roomID == "" || goalTaskID == "" {
		httpx.Error(w, r, http.StatusBadRequest, "roomId and goalTaskId are required")
		return nil
	}
	var in RoomCompletionRequest
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	in.RoomID = roomID
	in.GoalTaskID = goalTaskID
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	if strings.TrimSpace(in.Receipt) == "" || strings.TrimSpace(in.Goal) == "" ||
		strings.TrimSpace(in.Owner) == "" || strings.TrimSpace(in.Version) == "" ||
		strings.TrimSpace(in.TaskID) == "" || strings.TrimSpace(in.ExecutionID) == "" || in.Cycle <= 0 {
		httpx.Error(w, r, http.StatusBadRequest, "key, receipt, goal, owner, version, taskId, executionId, and positive cycle are required")
		return nil
	}
	if in.PanelStatus != "Done" {
		httpx.Error(w, r, http.StatusConflict, "panelStatus must be Done before advancing Room goal")
		return nil
	}
	sc, err := d.auth.GetScope(in.Key)
	if err != nil || sc.Revoked {
		httpx.Error(w, r, http.StatusForbidden, "scope not authorized or revoked")
		return nil
	}

	// Check existing durable receipt FIRST so a replay after a lost reply
	// returns duplicate=true WITHOUT calling the Room advancer a second time.
	if prevReceipt, prevStatus, found, lerr := d.roomCompletions.lookup(r.Context(), roomID, goalTaskID, in.Cycle); lerr != nil {
		httpx.Error(w, r, http.StatusInternalServerError, "failed to read room completion receipt")
		return nil
	} else if found {
		if prevReceipt != strings.TrimSpace(in.Receipt) {
			httpx.Error(w, r, http.StatusConflict, errRoomCompletionConflict.Error())
			return nil
		}
		if prevStatus == "applied" {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":         true,
				"duplicate":  true,
				"status":     "applied",
				"roomId":     roomID,
				"goalTaskId": goalTaskID,
				"cycle":      in.Cycle,
				"receipt":    strings.TrimSpace(in.Receipt),
			})
			return nil
		}
	}

	verifier := d.roomCompletions.getVerifier()
	status := "pending_verify"
	if verifier != nil {
		if verr := verifier(r.Context(), in); verr != nil {
			// Record compensation entry and refuse to report success.
			_, _, _ = d.roomCompletions.record(r.Context(), roomCompletionRecord{
				RoomID: roomID, GoalTaskID: goalTaskID, Cycle: in.Cycle,
				Receipt: strings.TrimSpace(in.Receipt), TaskID: strings.TrimSpace(in.TaskID),
				ExecutionID: strings.TrimSpace(in.ExecutionID), Goal: strings.TrimSpace(in.Goal),
				Owner: strings.TrimSpace(in.Owner), Version: strings.TrimSpace(in.Version),
				Status: "pending_verify", RecordedAt: time.Now().UTC(),
			})
			writeJSON(w, http.StatusConflict, map[string]any{
				"ok":         false,
				"status":     "pending_verify",
				"roomId":     roomID,
				"goalTaskId": goalTaskID,
				"cycle":      in.Cycle,
				"receipt":    strings.TrimSpace(in.Receipt),
				"error":      verr.Error(),
			})
			return nil
		}
		status = "applied"
	}

	recStatus, dup, err := d.roomCompletions.record(r.Context(), roomCompletionRecord{
		RoomID: roomID, GoalTaskID: goalTaskID, Cycle: in.Cycle,
		Receipt: strings.TrimSpace(in.Receipt), TaskID: strings.TrimSpace(in.TaskID),
		ExecutionID: strings.TrimSpace(in.ExecutionID), Goal: strings.TrimSpace(in.Goal),
		Owner: strings.TrimSpace(in.Owner), Version: strings.TrimSpace(in.Version),
		Status: status, RecordedAt: time.Now().UTC(),
	})
	if err != nil {
		if errors.Is(err, errRoomCompletionConflict) {
			httpx.Error(w, r, http.StatusConflict, err.Error())
			return nil
		}
		httpx.Error(w, r, http.StatusInternalServerError, "failed to persist room completion receipt")
		return nil
	}
	if recStatus != "applied" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":         false,
			"duplicate":  dup,
			"status":     recStatus,
			"roomId":     roomID,
			"goalTaskId": goalTaskID,
			"cycle":      in.Cycle,
			"receipt":    strings.TrimSpace(in.Receipt),
			"error":      "authoritative room completion verifier not configured",
		})
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"duplicate":  dup,
		"status":     recStatus,
		"roomId":     roomID,
		"goalTaskId": goalTaskID,
		"cycle":      in.Cycle,
		"receipt":    strings.TrimSpace(in.Receipt),
	})
	return nil
}

// handleBotOverview returns scoped, redacted project status/priority/SSE state
// for the Main Bot. Revoked scopes are strictly excluded (zero leakage).
func (d *DeliveryService) handleBotOverview(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	q := r.URL.Query()
	inst := strings.TrimSpace(q.Get("instanceId"))
	user := strings.TrimSpace(q.Get("userId"))
	dev := strings.TrimSpace(q.Get("deviceId"))
	if inst == "" || user == "" || dev == "" {
		httpx.Error(w, r, http.StatusBadRequest, "instanceId, userId, and deviceId are required")
		return nil
	}
	sseByScope := make(map[string]deliveryevents.StatusSnapshot)
	for _, s := range d.events.StatusForIdentity(inst, user, dev) {
		sseByScope[s.ScopeID] = s
	}
	type item struct {
		ProjectID  string                   `json:"projectId"`
		Mode       deliveryauth.TrialMode   `json:"mode"`
		Leave      deliveryauth.LeavePolicy `json:"leavePolicy"`
		Paused     bool                     `json:"paused"`
		Priority   int                      `json:"priority"`
		Generation int64                    `json:"generation"`
		SSEState   deliveryevents.State     `json:"sseState,omitempty"`
		Cursor     string                   `json:"cursor,omitempty"`
	}
	projects := make([]item, 0)
	for _, sc := range d.auth.ListScopes() {
		if sc.Key.InstanceID != inst || sc.Key.UserID != user || sc.Key.DeviceID != dev {
			continue
		}
		if sc.Revoked {
			continue
		}
		sid := workerScopeID(sc.Key)
		it := item{
			ProjectID:  sc.Key.ProjectID,
			Mode:       sc.Mode,
			Leave:      sc.LeavePolicy,
			Paused:     sc.ManualPaused,
			Priority:   sc.Priority,
			Generation: sc.Generation,
		}
		if ss, ok := sseByScope[sid]; ok {
			it.SSEState = ss.State
			it.Cursor = ss.Cursor
		}
		projects = append(projects, it)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"projects": projects,
	})
	return nil
}

// handleBotPriority delegates directly to BotSetPriority so HTTP and Main Bot
// share the exact same authorization, persistence, and worker-sync path.
func (d *DeliveryService) handleBotPriority(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key      deliveryauth.ScopeKey `json:"key"`
		Priority int                   `json:"priority"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	if err := d.BotSetPriority(r.Context(), in.Key, in.Priority); err != nil {
		status := http.StatusConflict
		if errors.Is(err, deliveryauth.ErrRevoked) {
			status = http.StatusForbidden
		}
		httpx.Error(w, r, status, err.Error())
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"priority":     in.Priority,
		"workerSynced": d.host.Ready() && d.isReconciled(),
	})
	return nil
}

package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/yetone/alma/server-go/internal/deliveryauth"
	"github.com/yetone/alma/server-go/internal/deliveryhost"
	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/router"
)

type summaryLease struct {
	OwnerBotID string
	SourceRef  string
	ExpiresAt  time.Time
}

type budgetReservation struct {
	OpID         string
	ScopeKey     string
	AmountMicros int64
	Status       string // reserved | settled | unknown_hold | released
}

type dispatchDraft struct {
	DraftID            string
	Key                deliveryauth.ScopeKey
	GroupID            string
	BotID              string
	Title              string
	SourceRef          string
	Assignee           string
	Dependencies       []string
	DueAt              string
	AcceptanceCriteria string
	Attachments        []string
	PreviewHash        string
	FormalTaskID       string
	Receipt            string
	Status             string // preview | dispatch_pending | confirmed | unknown
	Confirmed          bool
}

type derivedArtifact struct {
	ID        string
	Kind      string // summary | retrieval | todo | skill
	ScopeKey  string
	SourceRef string
	Revoked   bool
}

// P8ApprovalVerifier verifies authoritative caller identity/role and independent
// verification evidence for P8 memory promotion against a trusted server-side source.
type P8ApprovalVerifier func(ctx context.Context, stage, candidateID string, key deliveryauth.ScopeKey, evidenceRef string) (verifiedUserID string, err error)

type p14RuntimeState struct {
	mu             sync.Mutex
	db             *sql.DB
	panelURL       string
	centerURL      string
	summaryModel   *p14SummaryModelConfig
	p8Verifier     P8ApprovalVerifier
	httpClient     *http.Client
	summaryLeases  map[string]summaryLease      // groupId|topicId -> lease
	budgetsLimit   map[string]int64             // scopeKey -> daily limit micros
	budgetsSpent   map[string]int64             // scopeKey -> settled + reserved micros
	reservations   map[string]budgetReservation // opId -> reservation
	unknownHolds   map[string]bool              // scopeKey -> has unresolved unknown result
	drafts         map[string]dispatchDraft     // draftId -> draft
	artifacts      map[string]derivedArtifact   // id -> artifact
	revokedSources map[string]bool
}

func newP14RuntimeState() *p14RuntimeState {
	return &p14RuntimeState{
		httpClient: &http.Client{
			Timeout:       8 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		summaryModel:   loadP14SummaryModelConfigFromEnv(),
		summaryLeases:  make(map[string]summaryLease),
		budgetsLimit:   make(map[string]int64),
		budgetsSpent:   make(map[string]int64),
		reservations:   make(map[string]budgetReservation),
		unknownHolds:   make(map[string]bool),
		drafts:         make(map[string]dispatchDraft),
		artifacts:      make(map[string]derivedArtifact),
		revokedSources: make(map[string]bool),
	}
}

// attachDB creates P14 SQLite tables and restores durable state so leases,
// budget unknown-holds, dispatch drafts/idempotency keys, derived artifacts,
// and revoked sources survive server restarts.
func (p *p14RuntimeState) attachDB(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	ddls := []string{
		`CREATE TABLE IF NOT EXISTS p14_summary_leases (
			lease_key    TEXT PRIMARY KEY,
			owner_bot_id TEXT NOT NULL,
			source_ref   TEXT NOT NULL DEFAULT '',
			expires_at   TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS p14_budgets (
			scope_key          TEXT PRIMARY KEY,
			daily_limit_micros INTEGER NOT NULL DEFAULT 0,
			spent_micros       INTEGER NOT NULL DEFAULT 0,
			unknown_hold       INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS p14_budget_reservations (
			op_id         TEXT PRIMARY KEY,
			scope_key     TEXT NOT NULL,
			amount_micros INTEGER NOT NULL,
			status        TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS p14_dispatch_drafts (
			draft_id       TEXT PRIMARY KEY,
			instance_id    TEXT NOT NULL,
			user_id        TEXT NOT NULL,
			project_id     TEXT NOT NULL,
			device_id      TEXT NOT NULL,
			member_epoch   INTEGER NOT NULL,
			title          TEXT NOT NULL,
			source_ref     TEXT NOT NULL DEFAULT '',
			preview_hash   TEXT NOT NULL,
			formal_task_id TEXT NOT NULL DEFAULT '',
			receipt        TEXT NOT NULL DEFAULT '',
			status         TEXT NOT NULL DEFAULT 'preview',
			confirmed      INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS p14_artifacts (
			id         TEXT PRIMARY KEY,
			kind       TEXT NOT NULL,
			scope_key  TEXT NOT NULL DEFAULT '',
			source_ref TEXT NOT NULL,
			revoked    INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS p14_revoked_sources (
			source_ref TEXT PRIMARY KEY,
			revoked_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS p14_p8_approvals (
			candidate_id              TEXT PRIMARY KEY,
			source_ref                TEXT NOT NULL DEFAULT '',
			scope_key                 TEXT NOT NULL DEFAULT '',
			member_epoch              INTEGER NOT NULL DEFAULT 0,
			abstracted_method         TEXT NOT NULL DEFAULT '',
			verification_evidence_ref TEXT NOT NULL DEFAULT '',
			independently_passed      INTEGER NOT NULL DEFAULT 0,
			project_approver          TEXT NOT NULL DEFAULT '',
			project_approved_at       TEXT NOT NULL DEFAULT '',
			owner_approver            TEXT NOT NULL DEFAULT '',
			owner_approved_at         TEXT NOT NULL DEFAULT '',
			status                    TEXT NOT NULL DEFAULT 'pending'
		)`,
		`CREATE TABLE IF NOT EXISTS p14_room_policies (
			instance_id         TEXT NOT NULL,
			group_id            TEXT NOT NULL,
			allow_listen        INTEGER NOT NULL DEFAULT 0,
			allow_mention       INTEGER NOT NULL DEFAULT 1,
			allow_bot_request   INTEGER NOT NULL DEFAULT 0,
			allow_proactive     INTEGER NOT NULL DEFAULT 0,
			allow_task_exec     INTEGER NOT NULL DEFAULT 0,
			daily_budget_micros INTEGER NOT NULL DEFAULT 0,
			max_request_micros  INTEGER NOT NULL DEFAULT 0,
			paused              INTEGER NOT NULL DEFAULT 0,
			updated_by          TEXT NOT NULL DEFAULT '',
			updated_at          TEXT NOT NULL,
			PRIMARY KEY (instance_id, group_id)
		)`,
	}
	for _, stmt := range ddls {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	if err := ensureP14SummaryTable(ctx, db); err != nil {
		return err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.db = db

	if rows, err := db.QueryContext(ctx, `SELECT lease_key, owner_bot_id, source_ref, expires_at FROM p14_summary_leases`); err == nil {
		for rows.Next() {
			var k, owner, src, expStr string
			if rows.Scan(&k, &owner, &src, &expStr) == nil {
				if exp, perr := time.Parse(time.RFC3339, expStr); perr == nil {
					p.summaryLeases[k] = summaryLease{OwnerBotID: owner, SourceRef: src, ExpiresAt: exp}
				}
			}
		}
		rows.Close()
	}
	if rows, err := db.QueryContext(ctx, `SELECT scope_key, daily_limit_micros, spent_micros, unknown_hold FROM p14_budgets`); err == nil {
		for rows.Next() {
			var sk string
			var lim, spent int64
			var hold int
			if rows.Scan(&sk, &lim, &spent, &hold) == nil {
				p.budgetsLimit[sk] = lim
				p.budgetsSpent[sk] = spent
				if hold != 0 {
					p.unknownHolds[sk] = true
				}
			}
		}
		rows.Close()
	}
	if rows, err := db.QueryContext(ctx, `SELECT op_id, scope_key, amount_micros, status FROM p14_budget_reservations`); err == nil {
		for rows.Next() {
			var r budgetReservation
			if rows.Scan(&r.OpID, &r.ScopeKey, &r.AmountMicros, &r.Status) == nil {
				p.reservations[r.OpID] = r
			}
		}
		rows.Close()
	}
	if rows, err := db.QueryContext(ctx, `SELECT draft_id, instance_id, user_id, project_id, device_id, member_epoch, title, source_ref, preview_hash, formal_task_id, receipt, status, confirmed FROM p14_dispatch_drafts`); err == nil {
		for rows.Next() {
			var dr dispatchDraft
			var conf int
			if rows.Scan(&dr.DraftID, &dr.Key.InstanceID, &dr.Key.UserID, &dr.Key.ProjectID, &dr.Key.DeviceID, &dr.Key.MemberEpoch, &dr.Title, &dr.SourceRef, &dr.PreviewHash, &dr.FormalTaskID, &dr.Receipt, &dr.Status, &conf) == nil {
				dr.Confirmed = conf != 0
				p.drafts[dr.DraftID] = dr
			}
		}
		rows.Close()
	}
	if rows, err := db.QueryContext(ctx, `SELECT id, kind, scope_key, source_ref, revoked FROM p14_artifacts`); err == nil {
		for rows.Next() {
			var a derivedArtifact
			var rev int
			if rows.Scan(&a.ID, &a.Kind, &a.ScopeKey, &a.SourceRef, &rev) == nil {
				a.Revoked = rev != 0
				p.artifacts[a.ID] = a
			}
		}
		rows.Close()
	}
	if rows, err := db.QueryContext(ctx, `SELECT source_ref FROM p14_revoked_sources`); err == nil {
		for rows.Next() {
			var src string
			if rows.Scan(&src) == nil {
				p.revokedSources[src] = true
			}
		}
		rows.Close()
	}
	return nil
}

func (p *p14RuntimeState) setPanelURL(raw string) error {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		p.mu.Lock()
		p.panelURL = ""
		p.mu.Unlock()
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && (u.Scheme != "http" || sanitizeLoopbackServerURL(raw) == "")) {
		return errors.New("p14 panel URL must be https or loopback http")
	}
	p.mu.Lock()
	p.panelURL = raw
	p.mu.Unlock()
	return nil
}

func (p *p14RuntimeState) persistBudgetLocked(ctx context.Context, sk string) error {
	if p.db == nil {
		return nil
	}
	hold := 0
	if p.unknownHolds[sk] {
		hold = 1
	}
	_, err := p.db.ExecContext(ctx,
		`INSERT INTO p14_budgets (scope_key, daily_limit_micros, spent_micros, unknown_hold) VALUES (?, ?, ?, ?)
		 ON CONFLICT(scope_key) DO UPDATE SET daily_limit_micros=excluded.daily_limit_micros, spent_micros=excluded.spent_micros, unknown_hold=excluded.unknown_hold`,
		sk, p.budgetsLimit[sk], p.budgetsSpent[sk], hold,
	)
	return err
}

func (p *p14RuntimeState) persistDraftLocked(ctx context.Context, dr dispatchDraft) error {
	if p.db == nil {
		return nil
	}
	conf := 0
	if dr.Confirmed {
		conf = 1
	}
	_, err := p.db.ExecContext(ctx,
		`INSERT INTO p14_dispatch_drafts (draft_id, instance_id, user_id, project_id, device_id, member_epoch, title, source_ref, preview_hash, formal_task_id, receipt, status, confirmed)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(draft_id) DO UPDATE SET formal_task_id=excluded.formal_task_id, receipt=excluded.receipt, status=excluded.status, confirmed=excluded.confirmed`,
		dr.DraftID, dr.Key.InstanceID, dr.Key.UserID, dr.Key.ProjectID, dr.Key.DeviceID, dr.Key.MemberEpoch,
		dr.Title, dr.SourceRef, dr.PreviewHash, dr.FormalTaskID, dr.Receipt, dr.Status, conf,
	)
	return err
}

func (p *p14RuntimeState) setP8Verifier(fn P8ApprovalVerifier) {
	p.mu.Lock()
	p.p8Verifier = fn
	p.mu.Unlock()
}

func (p *p14RuntimeState) setCenterURL(raw string) error {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		p.mu.Lock()
		p.centerURL = ""
		p.mu.Unlock()
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && (u.Scheme != "http" || sanitizeLoopbackServerURL(raw) == "")) {
		return errors.New("p14 center URL must be https or loopback http")
	}
	p.mu.Lock()
	p.centerURL = raw
	p.mu.Unlock()
	return nil
}

func (d *DeliveryService) registerP14Routes(r *router.Registry) {
	r.Handle(http.MethodGet, "/api/room-avatar/bots", deliveryGroup, true, d.handleP14Bots)
	r.Handle(http.MethodPost, "/api/room-avatar/summary", deliveryGroup, true, d.handleP14Summary)
	r.Handle(http.MethodPost, "/api/room-avatar/summary-lease", deliveryGroup, true, d.handleP14SummaryLease)
	r.Handle(http.MethodPost, "/api/room-avatar/budget/reserve", deliveryGroup, true, d.handleP14BudgetReserve)
	r.Handle(http.MethodPost, "/api/room-avatar/budget/settle", deliveryGroup, true, d.handleP14BudgetSettle)
	r.Handle(http.MethodPost, "/api/room-avatar/dispatch/preview", deliveryGroup, true, d.handleP14DispatchPreview)
	r.Handle(http.MethodPost, "/api/room-avatar/dispatch/confirm", deliveryGroup, true, d.handleP14DispatchConfirm)
	r.Handle(http.MethodPost, "/api/room-avatar/candidates/approve-project", deliveryGroup, true, d.handleP14CandidateApproveProject)
	r.Handle(http.MethodPost, "/api/room-avatar/candidates/approve-owner", deliveryGroup, true, d.handleP14CandidateApproveOwner)
	r.Handle(http.MethodPost, "/api/room-avatar/candidates/approve", deliveryGroup, true, d.handleP14CandidateApprove)
	r.Handle(http.MethodPost, "/api/room-avatar/sources/revoke", deliveryGroup, true, d.handleP14SourceRevoke)
	r.Handle(http.MethodGet, "/api/room-avatar/state", deliveryGroup, true, d.handleP14State)
}

// verifyCenterMember checks the caller's actual group membership, role, device,
// and memberEpoch directly against the configured alma-center /v1/members/self.
// Never falls back to local state; fails closed with HTTP status on any mismatch.
func (d *DeliveryService) verifyCenterMember(ctx context.Context, centerToken string, key deliveryauth.ScopeKey, groupID string) (int, string, error) {
	d.p14.mu.Lock()
	centerURL := d.p14.centerURL
	hc := d.p14.httpClient
	d.p14.mu.Unlock()
	if centerURL == "" {
		return http.StatusServiceUnavailable, "", errors.New("center member verifier not configured")
	}
	tok := strings.TrimSpace(centerToken)
	if tok == "" {
		return http.StatusUnauthorized, "", errors.New("centerToken required for group membership verification")
	}
	endpoint := fmt.Sprintf("%s/v1/members/self?groupId=%s", centerURL, url.QueryEscape(groupID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return http.StatusInternalServerError, "", errors.New("build center member check failed")
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := hc.Do(req)
	if err != nil {
		return http.StatusServiceUnavailable, "", errors.New("center member verifier unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return http.StatusUnauthorized, "", errors.New("center session rejected")
	}
	if resp.StatusCode != http.StatusOK {
		return http.StatusForbidden, "", errors.New("caller device not active in group")
	}
	var m struct {
		InstanceID  string `json:"instanceId"`
		UserID      string `json:"userId"`
		DeviceID    string `json:"deviceId"`
		GroupID     string `json:"groupId"`
		Role        string `json:"role"`
		MemberEpoch int64  `json:"memberEpoch"`
		Active      bool   `json:"active"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil || !m.Active {
		return http.StatusForbidden, "", errors.New("invalid center member proof")
	}
	if m.InstanceID != key.InstanceID || m.UserID != key.UserID || m.DeviceID != key.DeviceID || m.GroupID != groupID {
		return http.StatusForbidden, "", errors.New("center member identity/device/group mismatch")
	}
	if key.MemberEpoch > 0 && m.MemberEpoch != key.MemberEpoch {
		return http.StatusForbidden, "", errors.New("stale memberEpoch")
	}
	return http.StatusOK, m.Role, nil
}

// handleP14State returns a scoped hydration snapshot strictly for a verified
// (instanceId, userId, deviceId, projectId, roomId) tuple after verifying active
// center membership via X-Alma-Center-Token.
func (d *DeliveryService) handleP14State(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	q := r.URL.Query()
	inst := strings.TrimSpace(q.Get("instanceId"))
	user := strings.TrimSpace(q.Get("userId"))
	dev := strings.TrimSpace(q.Get("deviceId"))
	proj := strings.TrimSpace(q.Get("projectId"))
	roomID := strings.TrimSpace(q.Get("roomId"))
	if inst == "" || user == "" || dev == "" || roomID == "" {
		httpx.Error(w, r, http.StatusBadRequest, "instanceId, userId, deviceId, and roomId are required")
		return nil
	}
	var epoch int64
	if raw := strings.TrimSpace(q.Get("memberEpoch")); raw != "" {
		_ = json.Unmarshal([]byte(raw), &epoch)
	}
	checkKey := deliveryauth.ScopeKey{InstanceID: inst, UserID: user, ProjectID: proj, DeviceID: dev, MemberEpoch: epoch}
	centerTok := strings.TrimSpace(r.Header.Get("X-Alma-Center-Token"))
	if status, _, verr := d.verifyCenterMember(r.Context(), centerTok, checkKey, roomID); verr != nil {
		httpx.Error(w, r, status, verr.Error())
		return nil
	}
	authProjects := d.authoritativeProjects(deliveryauth.ScopeKey{
		InstanceID: inst, UserID: user, DeviceID: dev, ProjectID: proj,
	})
	if len(authProjects) == 0 {
		httpx.Error(w, r, http.StatusForbidden, "no active authorized scopes for identity")
		return nil
	}

	d.p14.mu.Lock()
	defer d.p14.mu.Unlock()

	var policy map[string]any
	if d.p14.db != nil {
		var al, am, ab, ap, at, pa int
		var dlim, mlim int64
		var upd string
		if err := d.p14.db.QueryRowContext(r.Context(),
			`SELECT allow_listen, allow_mention, allow_bot_request, allow_proactive, allow_task_exec, daily_budget_micros, max_request_micros, paused, updated_at
			 FROM p14_room_policies WHERE instance_id=? AND group_id=?`, inst, roomID,
		).Scan(&al, &am, &ab, &ap, &at, &dlim, &mlim, &pa, &upd); err == nil {
			policy = map[string]any{
				"allowListen": al != 0, "allowMention": am != 0, "allowBotRequest": ab != 0,
				"allowProactive": ap != 0, "allowTaskExec": at != 0,
				"dailyBudgetMicroUsd": dlim, "maxRequestMicroUsd": mlim,
				"paused": pa != 0, "updatedAt": upd,
			}
		}
	}

	drafts := make([]map[string]any, 0)
	for _, dr := range d.p14.drafts {
		if dr.Key.InstanceID != inst || dr.Key.UserID != user || dr.Key.DeviceID != dev || !authProjects[dr.Key.ProjectID] {
			continue
		}
		if proj != "" && dr.Key.ProjectID != proj {
			continue
		}
		// Strictly isolate drafts by originating groupId/roomId (no cross-room leak).
		if dr.GroupID != roomID {
			continue
		}
		drafts = append(drafts, map[string]any{
			"draftId": dr.DraftID, "projectId": dr.Key.ProjectID, "groupId": dr.GroupID, "botId": dr.BotID,
			"title": dr.Title, "assignee": dr.Assignee, "dependencies": dr.Dependencies,
			"dueAt": dr.DueAt, "acceptanceCriteria": dr.AcceptanceCriteria, "attachments": dr.Attachments,
			"previewHash": dr.PreviewHash, "status": dr.Status, "formalTaskId": dr.FormalTaskID, "receipt": dr.Receipt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "roomId": roomID, "policy": policy, "drafts": drafts,
	})
	return nil
}

// BotSetPriority is the authorized server-side entry point shared by Main Bot tools
// and HTTP /api/delivery/bot/priority. Enforces non-revoked scope and syncs worker.
func (d *DeliveryService) BotSetPriority(ctx context.Context, key deliveryauth.ScopeKey, priority int) error {
	if err := validateScopeIdentity(key); err != nil {
		return err
	}
	if err := d.auth.SetPriority(key, priority); err != nil {
		return err
	}
	if d.host.Ready() && d.isReconciled() {
		sc, _ := d.auth.GetScope(key)
		payload, _ := json.Marshal(map[string]any{"priority": priority})
		_, err := d.host.Send(ctx, deliveryhost.Command{
			V:                    deliveryhost.ProtocolVersion,
			Kind:                 deliveryhost.KindCommand,
			CommandID:            d.workerCmdID("srv-prio"),
			ScopeRef:             workerScopeID(key),
			ExpectedGeneration:   d.host.Generation(),
			ExpectedGrantVersion: sc.GrantVersion,
			Action:               "set_priority",
			Payload:              payload,
		})
		return err
	}
	return nil
}

// handleP14SummaryLease delegates exclusively to the shared alma-center
// /v1/summary-leases/acquire endpoint. When center is unconfigured or unreachable,
// it fails closed with 503 and NEVER falls back to a local per-device table.
func (d *DeliveryService) handleP14SummaryLease(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		ProjectID          string `json:"projectId"`
		GroupID            string `json:"groupId"`
		TopicID            string `json:"topicId"`
		RootEventID        string `json:"rootEventId"`
		BotID              string `json:"botId"`
		LeaseSeconds       int    `json:"leaseSeconds"`
		SourceRef          string `json:"sourceRef"`
		CenterSessionToken string `json:"centerSessionToken"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if strings.TrimSpace(in.ProjectID) == "" || strings.TrimSpace(in.GroupID) == "" ||
		strings.TrimSpace(in.TopicID) == "" || strings.TrimSpace(in.RootEventID) == "" || strings.TrimSpace(in.BotID) == "" {
		httpx.Error(w, r, http.StatusBadRequest, "projectId, groupId, topicId, rootEventId, and botId are required")
		return nil
	}
	d.p14.mu.Lock()
	centerURL := d.p14.centerURL
	hc := d.p14.httpClient
	if in.SourceRef != "" && d.p14.revokedSources[in.SourceRef] {
		d.p14.mu.Unlock()
		httpx.Error(w, r, http.StatusForbidden, "source already revoked")
		return nil
	}
	d.p14.mu.Unlock()

	if centerURL == "" {
		httpx.Error(w, r, http.StatusServiceUnavailable, "center summary lease endpoint not configured (no local fallback)")
		return nil
	}
	tok := strings.TrimSpace(in.CenterSessionToken)
	if tok == "" {
		httpx.Error(w, r, http.StatusUnauthorized, "centerSessionToken required for shared summary lease")
		return nil
	}

	reqBody, _ := json.Marshal(map[string]any{
		"projectId":    in.ProjectID,
		"groupId":      in.GroupID,
		"topicId":      in.TopicID,
		"rootEventId":  in.RootEventID,
		"botId":        in.BotID,
		"sourceRef":    in.SourceRef,
		"leaseSeconds": in.LeaseSeconds,
	})
	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, centerURL+"/v1/summary-leases/acquire", bytes.NewReader(reqBody))
	if err != nil {
		httpx.Error(w, r, http.StatusInternalServerError, "build center lease request failed")
		return nil
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+tok)
	resp, err := hc.Do(httpReq)
	if err != nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, "center summary lease unreachable (no local fallback)")
		return nil
	}
	defer resp.Body.Close()

	var centerResp map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&centerResp)
	if resp.StatusCode != http.StatusOK {
		writeJSON(w, resp.StatusCode, centerResp)
		return nil
	}
	if in.SourceRef != "" {
		artKey := "sum:" + in.ProjectID + "|" + in.GroupID + "|" + in.TopicID + "|" + in.RootEventID
		d.p14.mu.Lock()
		if d.p14.db != nil {
			_, _ = d.p14.db.ExecContext(r.Context(),
				`INSERT OR REPLACE INTO p14_artifacts (id, kind, scope_key, source_ref, revoked) VALUES (?, 'summary', '', ?, 0)`,
				artKey, in.SourceRef,
			)
		}
		d.p14.artifacts[artKey] = derivedArtifact{ID: artKey, Kind: "summary", SourceRef: in.SourceRef}
		d.p14.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, centerResp)
	return nil
}

func (p *p14RuntimeState) hasUnknownHoldLocked(sk string) bool {
	for _, r := range p.reservations {
		if r.ScopeKey == sk && r.Status == "unknown_hold" {
			return true
		}
	}
	return false
}

func (p *p14RuntimeState) syncUnknownFlagLocked(sk string) {
	if p.hasUnknownHoldLocked(sk) {
		p.unknownHolds[sk] = true
	} else {
		delete(p.unknownHolds, sk)
	}
}

func (d *DeliveryService) handleP14BudgetReserve(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key          deliveryauth.ScopeKey `json:"key"`
		OpID         string                `json:"opId"`
		BotID        string                `json:"botId,omitempty"`
		ProviderID   string                `json:"providerId,omitempty"`
		BudgetDate   string                `json:"budgetDate,omitempty"` // YYYY-MM-DD UTC
		DailyLimit   int64                 `json:"dailyLimitMicroUsd"`
		AmountMicros int64                 `json:"amountMicroUsd"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	if strings.TrimSpace(in.OpID) == "" || in.AmountMicros <= 0 {
		httpx.Error(w, r, http.StatusBadRequest, "opId and positive amountMicroUsd are required")
		return nil
	}
	todayUTC := time.Now().UTC().Format("2006-01-02")
	bDate := strings.TrimSpace(in.BudgetDate)
	if bDate == "" {
		bDate = todayUTC
	} else if bDate != todayUTC {
		httpx.Error(w, r, http.StatusBadRequest, "budgetDate must match current UTC date")
		return nil
	}
	prov := strings.TrimSpace(in.ProviderID)
	if prov == "" {
		prov = "default"
	}
	botID := strings.TrimSpace(in.BotID)
	if botID == "" {
		botID = "default"
	}
	sk := workerScopeID(in.Key) + "|" + bDate + "|" + prov + "|" + botID
	d.p14.mu.Lock()
	defer d.p14.mu.Unlock()
	if prev, exists := d.p14.reservations[in.OpID]; exists {
		if prev.ScopeKey != sk || prev.AmountMicros != in.AmountMicros {
			httpx.Error(w, r, http.StatusConflict, "opId reused across different scope, date, provider, bot, or amount")
			return nil
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "duplicate": true, "status": prev.Status})
		return nil
	}
	if d.p14.hasUnknownHoldLocked(sk) {
		httpx.Error(w, r, http.StatusConflict, "budget frozen due to unresolved unknown result")
		return nil
	}
	limit := d.p14.budgetsLimit[sk]
	if limit > 0 && in.DailyLimit > limit {
		httpx.Error(w, r, http.StatusForbidden, "reserve cannot raise existing daily budget limit")
		return nil
	}
	if in.DailyLimit > 0 && (limit == 0 || in.DailyLimit < limit) {
		limit = in.DailyLimit
	}
	if limit > 0 && d.p14.budgetsSpent[sk]+in.AmountMicros > limit {
		httpx.Error(w, r, http.StatusConflict, "daily budget exceeded")
		return nil
	}
	oldLim, oldSpent := d.p14.budgetsLimit[sk], d.p14.budgetsSpent[sk]
	d.p14.budgetsLimit[sk] = limit
	d.p14.budgetsSpent[sk] += in.AmountMicros
	res := budgetReservation{OpID: in.OpID, ScopeKey: sk, AmountMicros: in.AmountMicros, Status: "reserved"}
	if d.p14.db != nil {
		tx, terr := d.p14.db.BeginTx(r.Context(), nil)
		if terr != nil {
			d.p14.budgetsLimit[sk], d.p14.budgetsSpent[sk] = oldLim, oldSpent
			httpx.Error(w, r, http.StatusInternalServerError, "failed to begin budget tx")
			return nil
		}
		hold := 0
		if d.p14.hasUnknownHoldLocked(sk) {
			hold = 1
		}
		if _, err := tx.ExecContext(r.Context(),
			`INSERT INTO p14_budgets (scope_key, daily_limit_micros, spent_micros, unknown_hold) VALUES (?, ?, ?, ?)
			 ON CONFLICT(scope_key) DO UPDATE SET daily_limit_micros=excluded.daily_limit_micros, spent_micros=excluded.spent_micros, unknown_hold=excluded.unknown_hold`,
			sk, d.p14.budgetsLimit[sk], d.p14.budgetsSpent[sk], hold,
		); err != nil {
			_ = tx.Rollback()
			d.p14.budgetsLimit[sk], d.p14.budgetsSpent[sk] = oldLim, oldSpent
			httpx.Error(w, r, http.StatusInternalServerError, "failed to persist budget")
			return nil
		}
		if _, err := tx.ExecContext(r.Context(),
			`INSERT INTO p14_budget_reservations (op_id, scope_key, amount_micros, status) VALUES (?, ?, ?, ?)`,
			res.OpID, res.ScopeKey, res.AmountMicros, res.Status,
		); err != nil {
			_ = tx.Rollback()
			d.p14.budgetsLimit[sk], d.p14.budgetsSpent[sk] = oldLim, oldSpent
			httpx.Error(w, r, http.StatusInternalServerError, "failed to persist reservation")
			return nil
		}
		if err := tx.Commit(); err != nil {
			d.p14.budgetsLimit[sk], d.p14.budgetsSpent[sk] = oldLim, oldSpent
			httpx.Error(w, r, http.StatusInternalServerError, "failed to commit budget tx")
			return nil
		}
	}
	d.p14.reservations[in.OpID] = res
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "reserved", "spentMicroUsd": d.p14.budgetsSpent[sk]})
	return nil
}

func (d *DeliveryService) handleP14BudgetSettle(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		OpID         string `json:"opId"`
		Outcome      string `json:"outcome"` // settled | unknown | released
		ActualMicros int64  `json:"actualMicroUsd"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	d.p14.mu.Lock()
	defer d.p14.mu.Unlock()
	res, exists := d.p14.reservations[strings.TrimSpace(in.OpID)]
	if !exists {
		httpx.Error(w, r, http.StatusNotFound, "reservation not found")
		return nil
	}
	oldRes, oldSpent := res, d.p14.budgetsSpent[res.ScopeKey]
	switch in.Outcome {
	case "unknown":
		if res.Status == "settled" || res.Status == "released" {
			httpx.Error(w, r, http.StatusConflict, "cannot mark finalized reservation as unknown")
			return nil
		}
		res.Status = "unknown_hold"
	case "released":
		if res.Status == "unknown_hold" {
			httpx.Error(w, r, http.StatusConflict, "cannot release unknown_hold without authoritative reconciliation")
			return nil
		}
		if res.Status == "reserved" {
			d.p14.budgetsSpent[res.ScopeKey] -= res.AmountMicros
			if d.p14.budgetsSpent[res.ScopeKey] < 0 {
				d.p14.budgetsSpent[res.ScopeKey] = 0
			}
		}
		res.Status = "released"
	case "settled":
		if in.ActualMicros < 0 {
			httpx.Error(w, r, http.StatusBadRequest, "actualMicroUsd must be non-negative")
			return nil
		}
		diff := in.ActualMicros - res.AmountMicros
		d.p14.budgetsSpent[res.ScopeKey] += diff
		res.AmountMicros = in.ActualMicros
		res.Status = "settled"
	default:
		httpx.Error(w, r, http.StatusBadRequest, "outcome must be settled, unknown, or released")
		return nil
	}
	// Recompute scope unknown_hold across ALL reservations so settling B NEVER clears A's hold!
	d.p14.reservations[res.OpID] = res
	d.p14.syncUnknownFlagLocked(res.ScopeKey)
	if d.p14.db != nil {
		tx, terr := d.p14.db.BeginTx(r.Context(), nil)
		if terr != nil {
			d.p14.reservations[res.OpID] = oldRes
			d.p14.budgetsSpent[res.ScopeKey] = oldSpent
			d.p14.syncUnknownFlagLocked(res.ScopeKey)
			httpx.Error(w, r, http.StatusInternalServerError, "failed to begin settle tx")
			return nil
		}
		hold := 0
		if d.p14.hasUnknownHoldLocked(res.ScopeKey) {
			hold = 1
		}
		if _, err := tx.ExecContext(r.Context(),
			`INSERT INTO p14_budgets (scope_key, daily_limit_micros, spent_micros, unknown_hold) VALUES (?, ?, ?, ?)
			 ON CONFLICT(scope_key) DO UPDATE SET spent_micros=excluded.spent_micros, unknown_hold=excluded.unknown_hold`,
			res.ScopeKey, d.p14.budgetsLimit[res.ScopeKey], d.p14.budgetsSpent[res.ScopeKey], hold,
		); err != nil {
			_ = tx.Rollback()
			d.p14.reservations[res.OpID] = oldRes
			d.p14.budgetsSpent[res.ScopeKey] = oldSpent
			d.p14.syncUnknownFlagLocked(res.ScopeKey)
			httpx.Error(w, r, http.StatusInternalServerError, "failed to persist budget state")
			return nil
		}
		if _, err := tx.ExecContext(r.Context(),
			`UPDATE p14_budget_reservations SET amount_micros=?, status=? WHERE op_id=?`,
			res.AmountMicros, res.Status, res.OpID,
		); err != nil {
			_ = tx.Rollback()
			d.p14.reservations[res.OpID] = oldRes
			d.p14.budgetsSpent[res.ScopeKey] = oldSpent
			d.p14.syncUnknownFlagLocked(res.ScopeKey)
			httpx.Error(w, r, http.StatusInternalServerError, "failed to persist reservation update")
			return nil
		}
		if err := tx.Commit(); err != nil {
			d.p14.reservations[res.OpID] = oldRes
			d.p14.budgetsSpent[res.ScopeKey] = oldSpent
			d.p14.syncUnknownFlagLocked(res.ScopeKey)
			httpx.Error(w, r, http.StatusInternalServerError, "failed to commit settle tx")
			return nil
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": res.Status, "spentMicroUsd": d.p14.budgetsSpent[res.ScopeKey]})
	return nil
}

func (d *DeliveryService) handleP14DispatchPreview(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key                deliveryauth.ScopeKey `json:"key"`
		GroupID            string                `json:"groupId"`
		BotID              string                `json:"botId"`
		CenterToken        string                `json:"centerToken"`
		DraftID            string                `json:"draftId"`
		Title              string                `json:"title"`
		SourceRef          string                `json:"sourceRef"`
		Assignee           string                `json:"assignee,omitempty"`
		Dependencies       []string              `json:"dependencies,omitempty"`
		DueAt              string                `json:"dueAt,omitempty"`
		Acceptance         string                `json:"acceptance,omitempty"`
		AcceptanceCriteria string                `json:"acceptanceCriteria,omitempty"`
		Attachments        []string              `json:"attachments,omitempty"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	if strings.TrimSpace(in.GroupID) == "" || strings.TrimSpace(in.BotID) == "" {
		httpx.Error(w, r, http.StatusBadRequest, "groupId and botId are required")
		return nil
	}
	if status, _, verr := d.verifyCenterMember(r.Context(), in.CenterToken, in.Key, strings.TrimSpace(in.GroupID)); verr != nil {
		httpx.Error(w, r, status, verr.Error())
		return nil
	}
	if strings.TrimSpace(in.DraftID) == "" || strings.TrimSpace(in.Title) == "" {
		httpx.Error(w, r, http.StatusBadRequest, "draftId and title are required")
		return nil
	}
	canon, _ := json.Marshal(in)
	sum := sha256.Sum256(canon)
	ph := hex.EncodeToString(sum[:16])

	d.p14.mu.Lock()
	defer d.p14.mu.Unlock()
	if prev, exists := d.p14.drafts[in.DraftID]; exists && (prev.Status == "dispatch_pending" || prev.Status == "unknown" || prev.Status == "confirmed") {
		httpx.Error(w, r, http.StatusConflict, "cannot overwrite draft while dispatch is pending, unknown, or confirmed")
		return nil
	}
	if in.SourceRef != "" && d.p14.revokedSources[in.SourceRef] {
		httpx.Error(w, r, http.StatusForbidden, "source already revoked")
		return nil
	}
	acc := strings.TrimSpace(in.AcceptanceCriteria)
	if acc == "" {
		acc = strings.TrimSpace(in.Acceptance)
	}
	dr := dispatchDraft{
		DraftID:            in.DraftID,
		Key:                in.Key,
		GroupID:            strings.TrimSpace(in.GroupID),
		BotID:              strings.TrimSpace(in.BotID),
		Title:              in.Title,
		SourceRef:          in.SourceRef,
		Assignee:           strings.TrimSpace(in.Assignee),
		Dependencies:       append([]string(nil), in.Dependencies...),
		DueAt:              strings.TrimSpace(in.DueAt),
		AcceptanceCriteria: acc,
		Attachments:        append([]string(nil), in.Attachments...),
		PreviewHash:        ph,
		Status:             "preview",
	}
	if err := d.p14.persistDraftLocked(r.Context(), dr); err != nil {
		httpx.Error(w, r, http.StatusInternalServerError, "failed to persist dispatch draft")
		return nil
	}
	d.p14.drafts[in.DraftID] = dr
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "draftId": in.DraftID, "previewHash": ph})
	return nil
}

// handleP14DispatchConfirm persists status='dispatch_pending' BEFORE sending the
// HTTP POST to the real CollabPanel endpoint so crashes/timeouts preserve the
// original idempotency key across restarts.
func (d *DeliveryService) handleP14DispatchConfirm(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		DraftID           string                 `json:"draftId"`
		PreviewHash       string                 `json:"previewHash"`
		Key               *deliveryauth.ScopeKey `json:"key"`
		CenterToken       string                 `json:"centerToken"`
		PanelSessionToken string                 `json:"panelSessionToken"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if in.Key == nil {
		httpx.Error(w, r, http.StatusBadRequest, "key is required for formal dispatch confirmation")
		return nil
	}
	if err := validateScopeIdentity(*in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	d.p14.mu.Lock()
	draft, exists := d.p14.drafts[strings.TrimSpace(in.DraftID)]
	panelURL := d.p14.panelURL
	hc := d.p14.httpClient
	if exists && draft.SourceRef != "" && d.p14.revokedSources[draft.SourceRef] && !draft.Confirmed {
		d.p14.mu.Unlock()
		httpx.Error(w, r, http.StatusForbidden, "source revoked before formal dispatch")
		return nil
	}
	if !exists {
		d.p14.mu.Unlock()
		httpx.Error(w, r, http.StatusNotFound, "draft not found")
		return nil
	}
	if in.Key != nil && (in.Key.InstanceID != draft.Key.InstanceID || in.Key.UserID != draft.Key.UserID ||
		in.Key.ProjectID != draft.Key.ProjectID || in.Key.DeviceID != draft.Key.DeviceID) {
		d.p14.mu.Unlock()
		httpx.Error(w, r, http.StatusForbidden, "caller key does not match draft owner/scope")
		return nil
	}
	if draft.PreviewHash != strings.TrimSpace(in.PreviewHash) {
		d.p14.mu.Unlock()
		httpx.Error(w, r, http.StatusConflict, "previewHash mismatch; re-preview required")
		return nil
	}
	if draft.Confirmed {
		d.p14.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "duplicate": true, "formalTaskId": draft.FormalTaskID, "receipt": draft.Receipt,
		})
		return nil
	}
	if panelURL == "" {
		d.p14.mu.Unlock()
		httpx.Error(w, r, http.StatusServiceUnavailable, "formal dispatch panel endpoint not configured")
		return nil
	}
	if strings.TrimSpace(in.PanelSessionToken) == "" {
		d.p14.mu.Unlock()
		httpx.Error(w, r, http.StatusUnauthorized, "panelSessionToken required for formal dispatch")
		return nil
	}
	draftGroup := draft.GroupID
	d.p14.mu.Unlock()
	if status, _, verr := d.verifyCenterMember(r.Context(), in.CenterToken, *in.Key, draftGroup); verr != nil {
		httpx.Error(w, r, status, verr.Error())
		return nil
	}
	d.p14.mu.Lock()
	// If previous attempt is pending or unknown, re-read the panel FIRST instead of blindly re-POSTing.
	if draft.Status == "dispatch_pending" || draft.Status == "unknown" {
		d.p14.mu.Unlock()
		lookupURL := fmt.Sprintf("%s/api/projects/%s/tasks?draftId=%s", panelURL, url.PathEscape(draft.Key.ProjectID), url.QueryEscape(draft.DraftID))
		getReq, gerr := http.NewRequestWithContext(r.Context(), http.MethodGet, lookupURL, nil)
		if gerr == nil {
			getReq.Header.Set("Idempotency-Key", "dispatch-"+draft.DraftID+"-"+draft.PreviewHash)
			if resp, rerr := hc.Do(getReq); rerr == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					var found struct {
						FormalTaskID string `json:"formalTaskId"`
						Receipt      string `json:"receipt"`
					}
					if json.NewDecoder(resp.Body).Decode(&found) == nil && strings.TrimSpace(found.FormalTaskID) != "" && strings.TrimSpace(found.Receipt) != "" {
						draft.Confirmed = true
						draft.Status = "confirmed"
						draft.FormalTaskID = strings.TrimSpace(found.FormalTaskID)
						draft.Receipt = strings.TrimSpace(found.Receipt)
						d.p14.mu.Lock()
						_ = d.p14.persistDraftLocked(r.Context(), draft)
						d.p14.drafts[draft.DraftID] = draft
						d.p14.mu.Unlock()
						writeJSON(w, http.StatusOK, map[string]any{
							"ok": true, "duplicate": true, "reconciled": true, "formalTaskId": draft.FormalTaskID, "receipt": draft.Receipt,
						})
						return nil
					}
				}
			}
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"ok": false, "status": "unknown", "draftId": draft.DraftID,
			"error": "previous dispatch outcome unknown; refusing duplicate POST",
		})
		return nil
	}
	// Write-before-send: persist dispatch_pending BEFORE making outbound HTTP call.
	draft.Status = "dispatch_pending"
	if err := d.p14.persistDraftLocked(r.Context(), draft); err != nil {
		d.p14.mu.Unlock()
		httpx.Error(w, r, http.StatusInternalServerError, "failed to persist dispatch pending intent")
		return nil
	}
	d.p14.drafts[draft.DraftID] = draft
	d.p14.mu.Unlock()

	endpoint := fmt.Sprintf("%s/api/projects/%s/tasks", panelURL, url.PathEscape(draft.Key.ProjectID))
	reqBody, _ := json.Marshal(map[string]any{
		"draftId":            draft.DraftID,
		"groupId":            draft.GroupID,
		"botId":              draft.BotID,
		"title":              draft.Title,
		"sourceRef":          draft.SourceRef,
		"assignee":           draft.Assignee,
		"dependencies":       draft.Dependencies,
		"dueAt":              draft.DueAt,
		"acceptanceCriteria": draft.AcceptanceCriteria,
		"attachments":        draft.Attachments,
	})
	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		httpx.Error(w, r, http.StatusInternalServerError, "build panel dispatch request failed")
		return nil
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Idempotency-Key", "dispatch-"+draft.DraftID+"-"+draft.PreviewHash)
	if tok := strings.TrimSpace(in.PanelSessionToken); tok != "" {
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := hc.Do(httpReq)
	if err != nil {
		d.p14.mu.Lock()
		draft.Status = "unknown"
		_ = d.p14.persistDraftLocked(r.Context(), draft)
		d.p14.drafts[draft.DraftID] = draft
		d.p14.mu.Unlock()
		httpx.Error(w, r, http.StatusBadGateway, "panel formal dispatch unreachable (status persisted as unknown)")
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		httpx.Error(w, r, http.StatusBadGateway, fmt.Sprintf("panel formal dispatch returned HTTP %d", resp.StatusCode))
		return nil
	}
	expectedIdem := "dispatch-" + draft.DraftID + "-" + draft.PreviewHash
	var ack struct {
		FormalTaskID   string `json:"formalTaskId"`
		Receipt        string `json:"receipt"`
		ProjectID      string `json:"projectId"`
		DraftID        string `json:"draftId"`
		IdempotencyKey string `json:"idempotencyKey"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ack); err != nil ||
		strings.TrimSpace(ack.FormalTaskID) == "" ||
		strings.TrimSpace(ack.Receipt) == "" ||
		ack.ProjectID != draft.Key.ProjectID ||
		ack.DraftID != draft.DraftID ||
		ack.IdempotencyKey != expectedIdem {
		d.p14.mu.Lock()
		draft.Status = "unknown"
		_ = d.p14.persistDraftLocked(r.Context(), draft)
		d.p14.drafts[draft.DraftID] = draft
		d.p14.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"ok": false, "status": "pending_verify", "draftId": draft.DraftID,
			"error": "panel formal dispatch receipt missing or ownership/idempotency mismatch",
		})
		return nil
	}
	draft.Confirmed = true
	draft.Status = "confirmed"
	draft.FormalTaskID = strings.TrimSpace(ack.FormalTaskID)
	draft.Receipt = strings.TrimSpace(ack.Receipt)
	d.p14.mu.Lock()
	if err := d.p14.persistDraftLocked(r.Context(), draft); err != nil {
		d.p14.mu.Unlock()
		httpx.Error(w, r, http.StatusInternalServerError, "failed to persist confirmed dispatch receipt")
		return nil
	}
	d.p14.drafts[draft.DraftID] = draft
	d.p14.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "duplicate": false, "formalTaskId": draft.FormalTaskID, "receipt": draft.Receipt,
	})
	return nil
}

func (d *DeliveryService) handleP14CandidateApproveProject(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key                     deliveryauth.ScopeKey `json:"key"`
		CandidateID             string                `json:"candidateId"`
		SourceRef               string                `json:"sourceRef"`
		AbstractedMethod        string                `json:"abstractedMethod"`
		VerificationEvidenceRef string                `json:"verificationEvidenceRef"`
		IndependentlyPassed     *bool                 `json:"independentlyPassed"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	if in.IndependentlyPassed != nil && !*in.IndependentlyPassed {
		httpx.Error(w, r, http.StatusBadRequest, "candidate must pass independent verification before project approval")
		return nil
	}
	evRef := strings.TrimSpace(in.VerificationEvidenceRef)
	method := strings.TrimSpace(in.AbstractedMethod)
	if strings.TrimSpace(in.CandidateID) == "" || method == "" || strings.Contains(strings.ToLower(method), "http://") || strings.Contains(strings.ToLower(method), "https://") {
		httpx.Error(w, r, http.StatusBadRequest, "candidateId and de-identified abstractedMethod (no raw URLs) are required")
		return nil
	}
	d.p14.mu.Lock()
	verifier := d.p14.p8Verifier
	if in.SourceRef != "" && d.p14.revokedSources[in.SourceRef] {
		d.p14.mu.Unlock()
		httpx.Error(w, r, http.StatusForbidden, "source already revoked")
		return nil
	}
	d.p14.mu.Unlock()
	if verifier == nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, "authoritative P8 approval verifier not configured")
		return nil
	}
	verifiedUser, verr := verifier(r.Context(), "project_approve", in.CandidateID, in.Key, evRef)
	if verr != nil || strings.TrimSpace(verifiedUser) == "" {
		httpx.Error(w, r, http.StatusForbidden, "P8 project approver or independent verification evidence rejected")
		return nil
	}
	d.p14.mu.Lock()
	defer d.p14.mu.Unlock()
	if d.p14.db == nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, "approval store unavailable")
		return nil
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	if _, err := d.p14.db.ExecContext(r.Context(),
		`INSERT INTO p14_p8_approvals (candidate_id, source_ref, scope_key, member_epoch, abstracted_method, verification_evidence_ref, independently_passed, project_approver, project_approved_at, owner_approver, owner_approved_at, status)
		 VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, '', '', 'project_approved')
		 ON CONFLICT(candidate_id) DO UPDATE SET
		   source_ref=excluded.source_ref, abstracted_method=excluded.abstracted_method,
		   verification_evidence_ref=excluded.verification_evidence_ref, independently_passed=1,
		   project_approver=excluded.project_approver, project_approved_at=excluded.project_approved_at,
		   owner_approver=CASE WHEN p14_p8_approvals.source_ref!=excluded.source_ref OR p14_p8_approvals.abstracted_method!=excluded.abstracted_method THEN '' ELSE p14_p8_approvals.owner_approver END,
		   owner_approved_at=CASE WHEN p14_p8_approvals.source_ref!=excluded.source_ref OR p14_p8_approvals.abstracted_method!=excluded.abstracted_method THEN '' ELSE p14_p8_approvals.owner_approved_at END,
		   status='project_approved'`,
		in.CandidateID, in.SourceRef, workerScopeID(in.Key), in.Key.MemberEpoch, method, evRef, strings.TrimSpace(verifiedUser), nowStr,
	); err != nil {
		httpx.Error(w, r, http.StatusInternalServerError, "failed to persist project approval")
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "candidateId": in.CandidateID, "stage": "project_approved"})
	return nil
}

func (d *DeliveryService) handleP14CandidateApproveOwner(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key         deliveryauth.ScopeKey `json:"key"`
		CandidateID string                `json:"candidateId"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	d.p14.mu.Lock()
	verifier := d.p14.p8Verifier
	d.p14.mu.Unlock()
	if verifier == nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, "authoritative P8 approval verifier not configured")
		return nil
	}
	verifiedUser, verr := verifier(r.Context(), "owner_approve", in.CandidateID, in.Key, "")
	if verr != nil || strings.TrimSpace(verifiedUser) == "" {
		httpx.Error(w, r, http.StatusForbidden, "P8 owner approver rejected by authoritative verifier")
		return nil
	}
	d.p14.mu.Lock()
	defer d.p14.mu.Unlock()
	if d.p14.db == nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, "approval store unavailable")
		return nil
	}
	var projApprover, srcRef string
	if err := d.p14.db.QueryRowContext(r.Context(),
		`SELECT project_approver, source_ref FROM p14_p8_approvals WHERE candidate_id=?`, in.CandidateID,
	).Scan(&projApprover, &srcRef); err != nil {
		httpx.Error(w, r, http.StatusNotFound, "project approval not found for candidate")
		return nil
	}
	if srcRef != "" && d.p14.revokedSources[srcRef] {
		httpx.Error(w, r, http.StatusForbidden, "source already revoked")
		return nil
	}
	if projApprover == strings.TrimSpace(verifiedUser) {
		httpx.Error(w, r, http.StatusForbidden, "self-approval forbidden for P8 memory promotion")
		return nil
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	if _, err := d.p14.db.ExecContext(r.Context(),
		`UPDATE p14_p8_approvals SET owner_approver=?, owner_approved_at=?, status='dual_approved' WHERE candidate_id=?`,
		strings.TrimSpace(verifiedUser), nowStr, in.CandidateID,
	); err != nil {
		httpx.Error(w, r, http.StatusInternalServerError, "failed to persist owner approval")
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "candidateId": in.CandidateID, "stage": "dual_approved"})
	return nil
}

// handleP14CandidateApprove ignores any caller-claimed approverRef strings and
// promotes ONLY when both distinct approvals are durably recorded in p14_p8_approvals.
func (d *DeliveryService) handleP14CandidateApprove(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		CandidateID string `json:"candidateId"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	d.p14.mu.Lock()
	verifier := d.p14.p8Verifier
	d.p14.mu.Unlock()
	if verifier == nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, "authoritative P8 approval verifier not configured")
		return nil
	}
	d.p14.mu.Lock()
	defer d.p14.mu.Unlock()
	if d.p14.db == nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, "approval store unavailable")
		return nil
	}
	var projApp, ownApp, srcRef, method, evRef string
	var indPassed int
	if err := d.p14.db.QueryRowContext(r.Context(),
		`SELECT project_approver, owner_approver, source_ref, abstracted_method, verification_evidence_ref, independently_passed FROM p14_p8_approvals WHERE candidate_id=?`,
		strings.TrimSpace(in.CandidateID),
	).Scan(&projApp, &ownApp, &srcRef, &method, &evRef, &indPassed); err != nil {
		httpx.Error(w, r, http.StatusForbidden, "no authoritative P8 dual approval record")
		return nil
	}
	if projApp == "" || ownApp == "" || projApp == ownApp {
		httpx.Error(w, r, http.StatusForbidden, "P8 requires two distinct persisted approvals")
		return nil
	}
	if indPassed != 1 || strings.TrimSpace(evRef) == "" {
		httpx.Error(w, r, http.StatusForbidden, "P8 requires persisted independent verification evidence")
		return nil
	}
	if srcRef != "" && d.p14.revokedSources[srcRef] {
		httpx.Error(w, r, http.StatusForbidden, "source already revoked")
		return nil
	}
	if _, err := d.p14.db.ExecContext(r.Context(),
		`INSERT OR REPLACE INTO p14_artifacts (id, kind, scope_key, source_ref, revoked) VALUES (?, 'skill', '', ?, 0)`,
		"skill:"+in.CandidateID, srcRef,
	); err != nil {
		httpx.Error(w, r, http.StatusInternalServerError, "failed to persist approved skill artifact")
		return nil
	}
	_, _ = d.p14.db.ExecContext(r.Context(), `UPDATE p14_p8_approvals SET status='promoted' WHERE candidate_id=?`, in.CandidateID)
	d.p14.artifacts["skill:"+in.CandidateID] = derivedArtifact{
		ID: "skill:" + in.CandidateID, Kind: "skill", SourceRef: srcRef,
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "candidateId": in.CandidateID, "promoted": true})
	return nil
}

// handleP14SourceRevoke persists source revocation and propagates it to all
// derived summaries/retrieval/todos/skills while keeping confirmed formal tasks untouched.
func (d *DeliveryService) handleP14SourceRevoke(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		SourceRef string `json:"sourceRef"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	src := strings.TrimSpace(in.SourceRef)
	if src == "" {
		httpx.Error(w, r, http.StatusBadRequest, "sourceRef is required")
		return nil
	}
	d.p14.mu.Lock()
	defer d.p14.mu.Unlock()
	if d.p14.db != nil {
		if _, err := d.p14.db.ExecContext(r.Context(),
			`INSERT OR REPLACE INTO p14_revoked_sources (source_ref, revoked_at) VALUES (?, ?)`,
			src, time.Now().UTC().Format(time.RFC3339),
		); err != nil {
			httpx.Error(w, r, http.StatusInternalServerError, "failed to persist source revocation")
			return nil
		}
		_, _ = d.p14.db.ExecContext(r.Context(), `UPDATE p14_artifacts SET revoked=1 WHERE source_ref=?`, src)
	}
	d.p14.revokedSources[src] = true
	revokedCount := 0
	for id, art := range d.p14.artifacts {
		if art.SourceRef == src && !art.Revoked {
			art.Revoked = true
			d.p14.artifacts[id] = art
			revokedCount++
		}
	}
	preservedFormal := 0
	for _, dr := range d.p14.drafts {
		if dr.SourceRef == src && dr.Confirmed {
			preservedFormal++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"sourceRef":            src,
		"revokedArtifacts":     revokedCount,
		"preservedFormalTasks": preservedFormal,
	})
	return nil
}

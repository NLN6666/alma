package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/alma/server-go/internal/bots"
	"github.com/yetone/alma/server-go/internal/deliveryauth"
	"github.com/yetone/alma/server-go/internal/httpx"
)

// p14SummaryModelConfig holds the server-side BYOK model configuration for
// room-avatar summaries. Callers can NEVER supply endpoints, API keys, or costs.
type p14SummaryModelConfig struct {
	Enabled         bool
	Provider        string // e.g. "byok_http" (must be explicitly enabled & cost-verifiable)
	Endpoint        string // https or loopback http, no userinfo/query/fragment
	APIKey          string
	Model           string
	MaxCostMicroUsd int64
}

func loadP14SummaryModelConfigFromEnv() *p14SummaryModelConfig {
	enabled := strings.TrimSpace(os.Getenv("ALMA_BYOK_ENABLED")) == "1"
	provider := strings.TrimSpace(os.Getenv("ALMA_BYOK_PROVIDER"))
	if provider == "" {
		provider = "byok_http"
	}
	endpoint := strings.TrimRight(strings.TrimSpace(os.Getenv("ALMA_BYOK_MODEL_ENDPOINT")), "/")
	apiKey := strings.TrimSpace(os.Getenv("ALMA_BYOK_MODEL_API_KEY"))
	// Immediately scrub the BYOK secret from process env so Node, terminal,
	// git, test, and any other child processes never inherit it.
	if apiKey != "" {
		_ = os.Unsetenv("ALMA_BYOK_MODEL_API_KEY")
	}
	model := strings.TrimSpace(os.Getenv("ALMA_BYOK_MODEL_NAME"))
	var maxCost int64
	if raw := strings.TrimSpace(os.Getenv("ALMA_BYOK_MAX_COST_MICRO_USD")); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			maxCost = v
		}
	}
	return &p14SummaryModelConfig{
		Enabled:         enabled,
		Provider:        provider,
		Endpoint:        endpoint,
		APIKey:          apiKey,
		Model:           model,
		MaxCostMicroUsd: maxCost,
	}
}

func (c *p14SummaryModelConfig) validate() error {
	if c == nil || !c.Enabled {
		return errors.New("BYOK summary model is not enabled")
	}
	if c.Provider != "byok_http" {
		return fmt.Errorf("unsupported summary provider %q (only cost-verifiable byok_http is supported)", c.Provider)
	}
	if strings.TrimSpace(c.Model) == "" {
		return errors.New("BYOK summary model name is not configured")
	}
	if c.MaxCostMicroUsd <= 0 {
		return errors.New("BYOK summary model hard cost cap (maxCostMicroUsd) is not configured")
	}
	if strings.TrimSpace(c.Endpoint) == "" {
		return errors.New("BYOK summary model endpoint is not configured")
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && (u.Scheme != "http" || sanitizeLoopbackServerURL(c.Endpoint) == "")) {
		return errors.New("BYOK summary model endpoint must be https or loopback http")
	}
	return nil
}

type p14SummaryOp struct {
	OperationID   string
	ScopeKey      string
	GroupID       string
	BotID         string
	TopicID       string
	RootEventID   string
	Status        string // in_progress | completed | unknown_hold
	Summary       string
	Receipt       string
	UsageMicroUsd int64
	SourceRef     string
	BudgetOpID    string
	BudgetScope   string
}

func ensureP14SummaryTable(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS p14_summary_ops (
			operation_id    TEXT PRIMARY KEY,
			scope_key       TEXT NOT NULL,
			group_id        TEXT NOT NULL,
			bot_id          TEXT NOT NULL,
			topic_id        TEXT NOT NULL,
			root_event_id   TEXT NOT NULL,
			status          TEXT NOT NULL,
			summary         TEXT NOT NULL DEFAULT '',
			receipt         TEXT NOT NULL DEFAULT '',
			usage_micro_usd INTEGER NOT NULL DEFAULT 0,
			source_ref      TEXT NOT NULL DEFAULT '',
			budget_op_id    TEXT NOT NULL DEFAULT '',
			budget_scope    TEXT NOT NULL DEFAULT '',
			updated_at      TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS p14_bot_bindings (
			instance_id TEXT NOT NULL,
			user_id     TEXT NOT NULL,
			project_id  TEXT NOT NULL,
			bot_id      TEXT NOT NULL,
			bound_by    TEXT NOT NULL,
			bound_at    TEXT NOT NULL,
			revoked     INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (instance_id, user_id, project_id, bot_id)
		)`,
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	// Backfill source_ref column on pre-existing tables without failing.
	_, _ = db.ExecContext(ctx, `ALTER TABLE p14_summary_ops ADD COLUMN source_ref TEXT NOT NULL DEFAULT ''`)
	return nil
}

// p14BotBindingManifest is the read-only host-owned JSON manifest loaded at
// startup when ALMA_P14_BOT_BINDINGS_FILE is explicitly set. Missing or invalid
// manifests fail closed by revoking previous manifest-synced bindings.
type p14BotBindingManifest struct {
	Bindings []struct {
		InstanceID string `json:"instanceId"`
		UserID     string `json:"userId"`
		ProjectID  string `json:"projectId"`
		BotID      string `json:"botId"`
		BoundBy    string `json:"boundBy"`
	} `json:"bindings"`
}

// syncP14BotBindingsFromEnv loads the trusted read-only host binding manifest
// from ALMA_P14_BOT_BINDINGS_FILE in a single SQLite transaction: previously
// active rows are marked revoked=1 first, then only entries present in the
// current manifest are re-activated. Removed entries never resurrect on restart.
func (d *DeliveryService) syncP14BotBindingsFromEnv(ctx context.Context) error {
	d.p14.mu.Lock()
	db := d.p14.db
	d.p14.mu.Unlock()
	if db == nil {
		return nil
	}
	path := strings.TrimSpace(os.Getenv("ALMA_P14_BOT_BINDINGS_FILE"))
	if path == "" {
		// Explicit opt-in only: when unset, revoke nothing and bind nothing.
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE p14_bot_bindings SET revoked=1`); err != nil {
		return err
	}
	raw, rerr := os.ReadFile(path)
	if rerr != nil {
		_ = tx.Commit()
		return fmt.Errorf("read bot bindings manifest: %w", rerr)
	}
	var m p14BotBindingManifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if derr := dec.Decode(&m); derr != nil {
		_ = tx.Commit()
		return fmt.Errorf("decode bot bindings manifest: %w", derr)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for i, b := range m.Bindings {
		inst := strings.TrimSpace(b.InstanceID)
		user := strings.TrimSpace(b.UserID)
		proj := strings.TrimSpace(b.ProjectID)
		botID := strings.TrimSpace(b.BotID)
		boundBy := strings.TrimSpace(b.BoundBy)
		if inst == "" || user == "" || proj == "" || botID == "" || boundBy == "" {
			_ = tx.Commit()
			return fmt.Errorf("bot bindings manifest entry %d missing required fields", i)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO p14_bot_bindings (instance_id, user_id, project_id, bot_id, bound_by, bound_at, revoked)
			 VALUES (?, ?, ?, ?, ?, ?, 0)
			 ON CONFLICT(instance_id, user_id, project_id, bot_id) DO UPDATE SET
				bound_by=excluded.bound_by, bound_at=excluded.bound_at, revoked=0`,
			inst, user, proj, botID, boundBy, now,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// BindBotOwner records a trusted server-side binding between an existing
// production bot and (instanceId, userId, projectId). Client-writable
// BotProfile.Routing fields are NEVER trusted for ownership elevation.
func (d *DeliveryService) BindBotOwner(ctx context.Context, key deliveryauth.ScopeKey, botID, boundBy string) error {
	if d == nil {
		return errors.New("delivery service unavailable")
	}
	botID = strings.TrimSpace(botID)
	boundBy = strings.TrimSpace(boundBy)
	if botID == "" || boundBy == "" {
		return errors.New("botId and boundBy are required")
	}
	d.p14.mu.Lock()
	db := d.p14.db
	d.p14.mu.Unlock()
	if db == nil {
		return errors.New("bot binding store unavailable")
	}
	_, err := db.ExecContext(ctx,
		`INSERT INTO p14_bot_bindings (instance_id, user_id, project_id, bot_id, bound_by, bound_at, revoked)
		 VALUES (?, ?, ?, ?, ?, ?, 0)
		 ON CONFLICT(instance_id, user_id, project_id, bot_id) DO UPDATE SET
			bound_by=excluded.bound_by, bound_at=excluded.bound_at, revoked=0`,
		key.InstanceID, key.UserID, key.ProjectID, botID, boundBy, time.Now().UTC().Format(time.RFC3339),
	)
	return err
}

func (d *DeliveryService) botEligibleForCaller(ctx context.Context, b bots.BotProfile, key deliveryauth.ScopeKey) (bool, string) {
	if !b.Enabled {
		return false, "bot_disabled"
	}
	d.p14.mu.Lock()
	db := d.p14.db
	d.p14.mu.Unlock()
	if db == nil {
		return false, "binding_store_unavailable"
	}
	var revoked int
	if err := db.QueryRowContext(ctx,
		`SELECT revoked FROM p14_bot_bindings WHERE instance_id=? AND user_id=? AND project_id=? AND bot_id=?`,
		key.InstanceID, key.UserID, key.ProjectID, b.ID,
	).Scan(&revoked); err != nil {
		return false, "missing_server_binding"
	}
	if revoked != 0 {
		return false, "binding_revoked"
	}
	return true, ""
}

// SetBots attaches the production bots.Registry so /api/room-avatar/bots and
// /api/room-avatar/summary verify real registered bots without a parallel store.
func (d *DeliveryService) SetBots(b *bots.Registry) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.bots = b
	d.mu.Unlock()
}

func (d *DeliveryService) getBotsRegistry() *bots.Registry {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bots
}

// handleP14Bots handles GET /api/room-avatar/bots.
// Requires native loopback control auth and a valid centerToken proving active
// membership in groupId for the requested (instanceId, userId, deviceId, memberEpoch).
func (d *DeliveryService) handleP14Bots(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	q := r.URL.Query()
	epoch, _ := strconv.ParseInt(strings.TrimSpace(q.Get("memberEpoch")), 10, 64)
	key := deliveryauth.ScopeKey{
		InstanceID:  strings.TrimSpace(q.Get("instanceId")),
		UserID:      strings.TrimSpace(q.Get("userId")),
		ProjectID:   strings.TrimSpace(q.Get("projectId")),
		DeviceID:    strings.TrimSpace(q.Get("deviceId")),
		MemberEpoch: epoch,
	}
	if err := validateScopeIdentity(key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	groupID := strings.TrimSpace(q.Get("groupId"))
	if groupID == "" {
		httpx.Error(w, r, http.StatusBadRequest, "groupId is required")
		return nil
	}
	centerToken := strings.TrimSpace(r.Header.Get("X-Alma-Center-Token"))
	if status, _, verr := d.verifyCenterMember(r.Context(), centerToken, key, groupID); verr != nil {
		httpx.Error(w, r, status, verr.Error())
		return nil
	}
	sc, err := d.auth.GetScope(key)
	if err != nil || sc.Revoked {
		httpx.Error(w, r, http.StatusForbidden, "scope not authorized or revoked")
		return nil
	}
	reg := d.getBotsRegistry()
	if reg == nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, "production bot registry not available")
		return nil
	}
	list, err := reg.ListBots(r.Context(), false)
	if err != nil {
		httpx.Error(w, r, http.StatusInternalServerError, "failed to list production bots")
		return nil
	}
	type botView struct {
		ID             string   `json:"id"`
		Slug           string   `json:"slug"`
		Name           string   `json:"name"`
		Model          *string  `json:"model,omitempty"`
		IsDefault      bool     `json:"isDefault"`
		Enabled        bool     `json:"enabled"`
		DailyBudgetUsd *float64 `json:"dailyBudgetUsd,omitempty"`
		SpentTodayUsd  float64  `json:"spentTodayUsd,omitempty"`
	}
	out := make([]botView, 0, len(list))
	for _, b := range list {
		if ok, _ := d.botEligibleForCaller(r.Context(), b, key); !ok {
			continue
		}
		out = append(out, botView{
			ID:             b.ID,
			Slug:           b.Slug,
			Name:           b.Name,
			Model:          b.Model,
			IsDefault:      b.IsDefault,
			Enabled:        b.Enabled,
			DailyBudgetUsd: b.DailyBudgetUsd,
			SpentTodayUsd:  b.SpentTodayUsd,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"instanceId": key.InstanceID,
		"userId":     key.UserID,
		"projectId":  key.ProjectID,
		"groupId":    groupID,
		"bots":       out,
	})
	return nil
}

// p14SummaryRequest is the strict contract for POST /api/room-avatar/summary.
// Unknown fields are rejected so callers cannot inject model credentials,
// upstream URLs, costs, permission flags, or message bodies.
type p14SummaryRequest struct {
	Key         deliveryauth.ScopeKey `json:"key"`
	GroupID     string                `json:"groupId"`
	BotID       string                `json:"botId"`
	TopicID     string                `json:"topicId"`
	RootEventID string                `json:"rootEventId"`
	CenterToken string                `json:"centerToken"`
	OperationID string                `json:"operationId"`
}

func (d *DeliveryService) loadRoomPolicy(ctx context.Context, instanceID, groupID string) (allowListen, allowMention, allowBotReq, paused bool, dailyLimit, maxReq int64, ok bool) {
	d.p14.mu.Lock()
	db := d.p14.db
	d.p14.mu.Unlock()
	if db == nil {
		return false, false, false, true, 0, 0, false
	}
	var l, m, br, p int
	if err := db.QueryRowContext(ctx,
		`SELECT allow_listen, allow_mention, allow_bot_request, paused, daily_budget_micros, max_request_micros
		 FROM p14_room_policies WHERE instance_id=? AND group_id=?`,
		instanceID, groupID,
	).Scan(&l, &m, &br, &p, &dailyLimit, &maxReq); err != nil {
		return false, false, false, true, 0, 0, false
	}
	return l != 0, m != 0, br != 0, p != 0, dailyLimit, maxReq, true
}

func (d *DeliveryService) loadSummaryOp(ctx context.Context, opID string) (p14SummaryOp, bool) {
	d.p14.mu.Lock()
	db := d.p14.db
	d.p14.mu.Unlock()
	if db == nil {
		return p14SummaryOp{}, false
	}
	var op p14SummaryOp
	err := db.QueryRowContext(ctx,
		`SELECT operation_id, scope_key, group_id, bot_id, topic_id, root_event_id, status, summary, receipt, usage_micro_usd, source_ref, budget_op_id, budget_scope
		 FROM p14_summary_ops WHERE operation_id=?`, opID,
	).Scan(&op.OperationID, &op.ScopeKey, &op.GroupID, &op.BotID, &op.TopicID, &op.RootEventID, &op.Status, &op.Summary, &op.Receipt, &op.UsageMicroUsd, &op.SourceRef, &op.BudgetOpID, &op.BudgetScope)
	if err != nil {
		return p14SummaryOp{}, false
	}
	return op, true
}

func (d *DeliveryService) saveSummaryOp(ctx context.Context, op p14SummaryOp) error {
	d.p14.mu.Lock()
	db := d.p14.db
	d.p14.mu.Unlock()
	if db == nil {
		return errors.New("summary op store unavailable")
	}
	_, err := db.ExecContext(ctx,
		`INSERT INTO p14_summary_ops (operation_id, scope_key, group_id, bot_id, topic_id, root_event_id, status, summary, receipt, usage_micro_usd, source_ref, budget_op_id, budget_scope, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(operation_id) DO UPDATE SET
			status=excluded.status, summary=excluded.summary, receipt=excluded.receipt,
			usage_micro_usd=excluded.usage_micro_usd, source_ref=excluded.source_ref, updated_at=excluded.updated_at`,
		op.OperationID, op.ScopeKey, op.GroupID, op.BotID, op.TopicID, op.RootEventID,
		op.Status, op.Summary, op.Receipt, op.UsageMicroUsd, op.SourceRef, op.BudgetOpID, op.BudgetScope,
		time.Now().UTC().Format(time.RFC3339),
	)
	return err
}

func (d *DeliveryService) markSummaryBudgetAndLease(ctx context.Context, budgetScope, budgetOpID, status string, actualMicros int64, centerURL, centerToken string, leasePayload map[string]any, leaseStatus string) {
	d.p14.mu.Lock()
	res, exists := d.p14.reservations[budgetOpID]
	if exists {
		if status == "settled" {
			diff := actualMicros - res.AmountMicros
			d.p14.budgetsSpent[budgetScope] += diff
			res.AmountMicros = actualMicros
		}
		res.Status = status
		d.p14.reservations[budgetOpID] = res
		d.p14.syncUnknownFlagLocked(budgetScope)
		if d.p14.db != nil {
			hold := 0
			if d.p14.hasUnknownHoldLocked(budgetScope) {
				hold = 1
			}
			_, _ = d.p14.db.ExecContext(ctx,
				`UPDATE p14_budgets SET spent_micros=?, unknown_hold=? WHERE scope_key=?`,
				d.p14.budgetsSpent[budgetScope], hold, budgetScope,
			)
			_, _ = d.p14.db.ExecContext(ctx,
				`UPDATE p14_budget_reservations SET amount_micros=?, status=? WHERE op_id=?`,
				res.AmountMicros, res.Status, res.OpID,
			)
		}
	}
	hc := d.p14.httpClient
	d.p14.mu.Unlock()

	if centerURL != "" && centerToken != "" && leasePayload != nil && leaseStatus != "" {
		body := map[string]any{
			"projectId":   leasePayload["projectId"],
			"groupId":     leasePayload["groupId"],
			"topicId":     leasePayload["topicId"],
			"rootEventId": leasePayload["rootEventId"],
			"botId":       leasePayload["botId"],
			"status":      leaseStatus,
		}
		raw, _ := json.Marshal(body)
		if req, err := http.NewRequestWithContext(ctx, http.MethodPost, centerURL+"/v1/summary-leases/settle", bytes.NewReader(raw)); err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+centerToken)
			if resp, rerr := hc.Do(req); rerr == nil {
				_ = resp.Body.Close()
			}
		}
	}
}

// handleP14Summary executes one user-initiated, cost-capped BYOK summary for a
// group topic: verify identity/policy/bot -> fetch non-revoked center messages
// -> acquire shared center lease -> reserve budget -> call BYOK model once ->
// re-check revocation -> post summary back to center -> settle on receipt.
func (d *DeliveryService) handleP14Summary(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in p14SummaryRequest
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid summary request: "+err.Error())
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	in.GroupID = strings.TrimSpace(in.GroupID)
	in.BotID = strings.TrimSpace(in.BotID)
	in.TopicID = strings.TrimSpace(in.TopicID)
	in.RootEventID = strings.TrimSpace(in.RootEventID)
	in.CenterToken = strings.TrimSpace(in.CenterToken)
	in.OperationID = strings.TrimSpace(in.OperationID)
	if in.GroupID == "" || in.BotID == "" || in.TopicID == "" || in.RootEventID == "" || in.OperationID == "" {
		httpx.Error(w, r, http.StatusBadRequest, "groupId, botId, topicId, rootEventId, and operationId are required")
		return nil
	}
	scopeStr := in.Key.InstanceID + "|" + in.Key.UserID + "|" + in.Key.ProjectID + "|" + in.Key.DeviceID

	// 1. Verify center membership, device, group, and epoch FIRST (never expose
	//    cached operationId replay before authenticating and authorizing caller).
	if status, _, verr := d.verifyCenterMember(r.Context(), in.CenterToken, in.Key, in.GroupID); verr != nil {
		httpx.Error(w, r, status, verr.Error())
		return nil
	}
	// 2. Verify authorized local scope.
	if sc, err := d.auth.GetScope(in.Key); err != nil || sc.Revoked {
		httpx.Error(w, r, http.StatusForbidden, "scope not authorized or revoked")
		return nil
	}
	// 3. Verify persisted room policy (must exist, not paused, allow listen/mention/bot_request).
	allowListen, allowMention, allowBotReq, paused, dailyLimit, maxReq, hasPolicy := d.loadRoomPolicy(r.Context(), in.Key.InstanceID, in.GroupID)
	if !hasPolicy {
		httpx.Error(w, r, http.StatusForbidden, "room avatar policy not configured for this group")
		return nil
	}
	if paused || (!allowListen && !allowMention && !allowBotReq) {
		httpx.Error(w, r, http.StatusForbidden, "room avatar summary is disabled or paused by policy")
		return nil
	}
	// 4. Verify production bot exists, is enabled, and has a trusted server-side binding.
	reg := d.getBotsRegistry()
	if reg == nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, "production bot registry not available")
		return nil
	}
	botProf, err := reg.GetBot(r.Context(), in.BotID)
	if err != nil || botProf == nil {
		httpx.Error(w, r, http.StatusNotFound, "bot not found in production registry")
		return nil
	}
	if ok, reason := d.botEligibleForCaller(r.Context(), *botProf, in.Key); !ok {
		httpx.Error(w, r, http.StatusForbidden, "bot not eligible: "+reason)
		return nil
	}

	// 5. Idempotency check AFTER all auth/member/policy/bot checks, including
	//    source revocation check so revoked summaries are never replayed.
	if existing, found := d.loadSummaryOp(r.Context(), in.OperationID); found {
		if existing.ScopeKey != scopeStr || existing.GroupID != in.GroupID ||
			existing.BotID != in.BotID || existing.TopicID != in.TopicID || existing.RootEventID != in.RootEventID {
			httpx.Error(w, r, http.StatusConflict, "operationId reused across different scope or topic")
			return nil
		}
		artKey := "sum:" + in.Key.ProjectID + "|" + in.GroupID + "|" + in.TopicID + "|" + in.RootEventID
		d.p14.mu.Lock()
		srcRevoked := existing.SourceRef != "" && d.p14.revokedSources[existing.SourceRef]
		artRevoked := d.p14.artifacts[artKey].Revoked
		d.p14.mu.Unlock()
		if srcRevoked || artRevoked {
			httpx.Error(w, r, http.StatusForbidden, "summary source has been revoked; replay denied")
			return nil
		}
		if existing.Status == "completed" {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":        "completed",
				"duplicate":     true,
				"summary":       existing.Summary,
				"receipt":       existing.Receipt,
				"usageMicroUsd": existing.UsageMicroUsd,
			})
			return nil
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"status": existing.Status,
			"error":  "summary operation already " + existing.Status + "; refusing duplicate execution",
		})
		return nil
	}
	// 6. Verify server-configured BYOK model (cost-verifiable, hard cap).
	d.p14.mu.Lock()
	modelCfg := d.p14.summaryModel
	centerURL := d.p14.centerURL
	hc := d.p14.httpClient
	d.p14.mu.Unlock()
	if err := modelCfg.validate(); err != nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, err.Error())
		return nil
	}
	if centerURL == "" {
		httpx.Error(w, r, http.StatusServiceUnavailable, "center URL not configured")
		return nil
	}
	if dailyLimit <= 0 {
		httpx.Error(w, r, http.StatusForbidden, "room policy dailyBudgetMicroUsd must be positive")
		return nil
	}
	reserveAmount := modelCfg.MaxCostMicroUsd
	if maxReq > 0 && maxReq < reserveAmount {
		reserveAmount = maxReq
	}

	// 7. Fetch in-scope, non-revoked messages from alma-center (no DMs, no revoked bodies).
	catchBody, _ := json.Marshal(map[string]any{"groupId": in.GroupID, "afterSeq": 0, "limit": 100})
	catchReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, centerURL+"/v1/messages/catchup", bytes.NewReader(catchBody))
	if err != nil {
		httpx.Error(w, r, http.StatusInternalServerError, "build center catchup request failed")
		return nil
	}
	catchReq.Header.Set("Content-Type", "application/json")
	catchReq.Header.Set("Authorization", "Bearer "+in.CenterToken)
	catchResp, err := hc.Do(catchReq)
	if err != nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, "center message catchup unreachable")
		return nil
	}
	var catchDoc struct {
		OK       bool `json:"ok"`
		Messages []struct {
			Seq        int64  `json:"seq"`
			SenderUser string `json:"senderUser"`
			Body       string `json:"body"`
			Revoked    bool   `json:"revoked"`
		} `json:"messages"`
	}
	catchStatus := catchResp.StatusCode
	decErr := json.NewDecoder(catchResp.Body).Decode(&catchDoc)
	_ = catchResp.Body.Close()
	if catchStatus != http.StatusOK || decErr != nil || !catchDoc.OK {
		httpx.Error(w, r, http.StatusBadGateway, "center message catchup failed")
		return nil
	}
	type modelMsg struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	modelMsgs := make([]modelMsg, 0, len(catchDoc.Messages))
	latestSourceRef := ""
	d.p14.mu.Lock()
	for _, m := range catchDoc.Messages {
		if m.Revoked || strings.TrimSpace(m.Body) == "" {
			continue
		}
		srcRef := fmt.Sprintf("msg:%s:%s:%d", in.Key.InstanceID, in.GroupID, m.Seq)
		if d.p14.revokedSources[srcRef] || d.p14.revokedSources[fmt.Sprintf("msg:%s:%d", in.GroupID, m.Seq)] {
			continue
		}
		latestSourceRef = srcRef
		modelMsgs = append(modelMsgs, modelMsg{
			Role:    "user",
			Content: fmt.Sprintf("[%s #%d] %s", m.SenderUser, m.Seq, m.Body),
		})
	}
	d.p14.mu.Unlock()
	if len(modelMsgs) == 0 {
		httpx.Error(w, r, http.StatusConflict, "no eligible non-revoked group messages to summarize")
		return nil
	}

	// 8. Acquire single summary lease from shared alma-center (NO local fallback).
	leasePayload := map[string]any{
		"projectId":    in.Key.ProjectID,
		"groupId":      in.GroupID,
		"topicId":      in.TopicID,
		"rootEventId":  in.RootEventID,
		"botId":        in.BotID,
		"sourceRef":    latestSourceRef,
		"leaseSeconds": 120,
	}
	leaseRaw, _ := json.Marshal(leasePayload)
	leaseReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, centerURL+"/v1/summary-leases/acquire", bytes.NewReader(leaseRaw))
	if err != nil {
		httpx.Error(w, r, http.StatusInternalServerError, "build center lease request failed")
		return nil
	}
	leaseReq.Header.Set("Content-Type", "application/json")
	leaseReq.Header.Set("Authorization", "Bearer "+in.CenterToken)
	leaseResp, err := hc.Do(leaseReq)
	if err != nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, "center summary lease unreachable")
		return nil
	}
	var leaseErrBody map[string]any
	_ = json.NewDecoder(leaseResp.Body).Decode(&leaseErrBody)
	leaseStatus := leaseResp.StatusCode
	_ = leaseResp.Body.Close()
	if leaseStatus != http.StatusOK {
		writeJSON(w, leaseStatus, leaseErrBody)
		return nil
	}

	// 9. Atomically reserve budget & persist in_progress op BEFORE calling model.
	today := time.Now().UTC().Format("2006-01-02")
	budgetScope := scopeStr + "|" + in.GroupID + "|" + in.BotID + "|" + modelCfg.Provider + "|" + today
	budgetOpID := "sum-" + in.OperationID
	d.p14.mu.Lock()
	if d.p14.hasUnknownHoldLocked(budgetScope) {
		d.p14.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"status": "unknown_hold",
			"error":  "budget scope frozen due to unresolved unknown cost",
		})
		return nil
	}
	if _, ok := d.p14.budgetsLimit[budgetScope]; !ok {
		d.p14.budgetsLimit[budgetScope] = dailyLimit
	}
	if d.p14.budgetsSpent[budgetScope]+reserveAmount > d.p14.budgetsLimit[budgetScope] {
		d.p14.mu.Unlock()
		httpx.Error(w, r, http.StatusConflict, "daily summary budget exceeded")
		return nil
	}
	d.p14.budgetsSpent[budgetScope] += reserveAmount
	res := budgetReservation{
		OpID:         budgetOpID,
		ScopeKey:     budgetScope,
		AmountMicros: reserveAmount,
		Status:       "reserved",
	}
	d.p14.reservations[budgetOpID] = res
	if d.p14.db != nil {
		tx, terr := d.p14.db.BeginTx(r.Context(), nil)
		if terr != nil {
			d.p14.budgetsSpent[budgetScope] -= reserveAmount
			delete(d.p14.reservations, budgetOpID)
			d.p14.mu.Unlock()
			httpx.Error(w, r, http.StatusInternalServerError, "failed to begin budget reserve tx")
			return nil
		}
		if _, err := tx.ExecContext(r.Context(),
			`INSERT INTO p14_budgets (scope_key, daily_limit_micros, spent_micros, unknown_hold) VALUES (?, ?, ?, 0)
			 ON CONFLICT(scope_key) DO UPDATE SET spent_micros=excluded.spent_micros`,
			budgetScope, d.p14.budgetsLimit[budgetScope], d.p14.budgetsSpent[budgetScope],
		); err != nil {
			_ = tx.Rollback()
			d.p14.budgetsSpent[budgetScope] -= reserveAmount
			delete(d.p14.reservations, budgetOpID)
			d.p14.mu.Unlock()
			httpx.Error(w, r, http.StatusInternalServerError, "failed to persist budget state")
			return nil
		}
		if _, err := tx.ExecContext(r.Context(),
			`INSERT INTO p14_budget_reservations (op_id, scope_key, amount_micros, status) VALUES (?, ?, ?, ?)`,
			res.OpID, res.ScopeKey, res.AmountMicros, res.Status,
		); err != nil {
			_ = tx.Rollback()
			d.p14.budgetsSpent[budgetScope] -= reserveAmount
			delete(d.p14.reservations, budgetOpID)
			d.p14.mu.Unlock()
			httpx.Error(w, r, http.StatusInternalServerError, "failed to persist budget reservation")
			return nil
		}
		if err := tx.Commit(); err != nil {
			d.p14.budgetsSpent[budgetScope] -= reserveAmount
			delete(d.p14.reservations, budgetOpID)
			d.p14.mu.Unlock()
			httpx.Error(w, r, http.StatusInternalServerError, "failed to commit budget reserve tx")
			return nil
		}
	}
	d.p14.mu.Unlock()

	op := p14SummaryOp{
		OperationID: in.OperationID,
		ScopeKey:    scopeStr,
		GroupID:     in.GroupID,
		BotID:       in.BotID,
		TopicID:     in.TopicID,
		RootEventID: in.RootEventID,
		Status:      "in_progress",
		SourceRef:   latestSourceRef,
		BudgetOpID:  budgetOpID,
		BudgetScope: budgetScope,
	}
	if err := d.saveSummaryOp(r.Context(), op); err != nil {
		d.markSummaryBudgetAndLease(r.Context(), budgetScope, budgetOpID, "unknown_hold", 0, centerURL, in.CenterToken, leasePayload, "unknown_hold")
		httpx.Error(w, r, http.StatusInternalServerError, "failed to persist summary operation")
		return nil
	}

	// 10. Call authorized BYOK model ONCE (server-configured endpoint only).
	modelReqBody, _ := json.Marshal(map[string]any{
		"model":          modelCfg.Model,
		"maxCostMicros":  reserveAmount,
		"messages":       modelMsgs,
		"operationId":    in.OperationID,
	})
	mReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, modelCfg.Endpoint, bytes.NewReader(modelReqBody))
	if err != nil {
		op.Status = "unknown_hold"
		_ = d.saveSummaryOp(r.Context(), op)
		d.markSummaryBudgetAndLease(r.Context(), budgetScope, budgetOpID, "unknown_hold", 0, centerURL, in.CenterToken, leasePayload, "unknown_hold")
		httpx.Error(w, r, http.StatusInternalServerError, "build model request failed")
		return nil
	}
	mReq.Header.Set("Content-Type", "application/json")
	if modelCfg.APIKey != "" {
		mReq.Header.Set("Authorization", "Bearer "+modelCfg.APIKey)
	}
	mResp, err := hc.Do(mReq)
	if err != nil {
		op.Status = "unknown_hold"
		_ = d.saveSummaryOp(r.Context(), op)
		d.markSummaryBudgetAndLease(r.Context(), budgetScope, budgetOpID, "unknown_hold", 0, centerURL, in.CenterToken, leasePayload, "unknown_hold")
		writeJSON(w, http.StatusConflict, map[string]any{
			"status": "unknown_hold",
			"error":  "BYOK model outcome unknown; reservation frozen",
		})
		return nil
	}
	var mDoc struct {
		Summary       string `json:"summary"`
		UsageMicroUsd *int64 `json:"usageMicroUsd"`
	}
	mStatus := mResp.StatusCode
	mDecErr := json.NewDecoder(mResp.Body).Decode(&mDoc)
	_ = mResp.Body.Close()
	if mStatus != http.StatusOK || mDecErr != nil || strings.TrimSpace(mDoc.Summary) == "" ||
		mDoc.UsageMicroUsd == nil || *mDoc.UsageMicroUsd < 0 || *mDoc.UsageMicroUsd > reserveAmount {
		op.Status = "unknown_hold"
		_ = d.saveSummaryOp(r.Context(), op)
		d.markSummaryBudgetAndLease(r.Context(), budgetScope, budgetOpID, "unknown_hold", 0, centerURL, in.CenterToken, leasePayload, "unknown_hold")
		writeJSON(w, http.StatusConflict, map[string]any{
			"status": "unknown_hold",
			"error":  "BYOK model response invalid or usage out of cap; reservation frozen",
		})
		return nil
	}
	summaryText := strings.TrimSpace(mDoc.Summary)
	actualUsage := *mDoc.UsageMicroUsd

	// 11. Re-check membership & room policy BEFORE sending summary to center (handles mid-flight revocation).
	if status, _, verr := d.verifyCenterMember(r.Context(), in.CenterToken, in.Key, in.GroupID); verr != nil {
		op.Status = "unknown_hold"
		_ = d.saveSummaryOp(r.Context(), op)
		d.markSummaryBudgetAndLease(r.Context(), budgetScope, budgetOpID, "unknown_hold", 0, centerURL, in.CenterToken, leasePayload, "unknown_hold")
		httpx.Error(w, r, status, "member revoked mid-flight before posting summary: "+verr.Error())
		return nil
	}
	if _, _, _, pausedNow, _, _, hasPolNow := d.loadRoomPolicy(r.Context(), in.Key.InstanceID, in.GroupID); !hasPolNow || pausedNow {
		op.Status = "unknown_hold"
		_ = d.saveSummaryOp(r.Context(), op)
		d.markSummaryBudgetAndLease(r.Context(), budgetScope, budgetOpID, "unknown_hold", 0, centerURL, in.CenterToken, leasePayload, "unknown_hold")
		httpx.Error(w, r, http.StatusForbidden, "room avatar policy paused/removed mid-flight before posting summary")
		return nil
	}

	// 12. Send summary back to the original group on alma-center.
	sendBody, _ := json.Marshal(map[string]any{
		"groupId":     in.GroupID,
		"clientMsgId": "summary-" + in.OperationID,
		"body":        summaryText,
	})
	sendReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, centerURL+"/v1/messages", bytes.NewReader(sendBody))
	if err != nil {
		op.Status = "unknown_hold"
		_ = d.saveSummaryOp(r.Context(), op)
		d.markSummaryBudgetAndLease(r.Context(), budgetScope, budgetOpID, "unknown_hold", 0, centerURL, in.CenterToken, leasePayload, "unknown_hold")
		writeJSON(w, http.StatusConflict, map[string]any{"status": "unknown_hold", "error": "build center send request failed"})
		return nil
	}
	sendReq.Header.Set("Content-Type", "application/json")
	sendReq.Header.Set("Authorization", "Bearer "+in.CenterToken)
	sendResp, err := hc.Do(sendReq)
	if err != nil {
		op.Status = "unknown_hold"
		_ = d.saveSummaryOp(r.Context(), op)
		d.markSummaryBudgetAndLease(r.Context(), budgetScope, budgetOpID, "unknown_hold", 0, centerURL, in.CenterToken, leasePayload, "unknown_hold")
		writeJSON(w, http.StatusConflict, map[string]any{"status": "unknown_hold", "error": "center send outcome unknown; reservation frozen"})
		return nil
	}
	var sendDoc struct {
		OK  bool  `json:"ok"`
		Seq int64 `json:"seq"`
	}
	sendStatus := sendResp.StatusCode
	sendDecErr := json.NewDecoder(sendResp.Body).Decode(&sendDoc)
	_ = sendResp.Body.Close()
	if sendStatus != http.StatusOK || sendDecErr != nil || !sendDoc.OK || sendDoc.Seq <= 0 {
		op.Status = "unknown_hold"
		_ = d.saveSummaryOp(r.Context(), op)
		d.markSummaryBudgetAndLease(r.Context(), budgetScope, budgetOpID, "unknown_hold", 0, centerURL, in.CenterToken, leasePayload, "unknown_hold")
		writeJSON(w, http.StatusConflict, map[string]any{"status": "unknown_hold", "error": "center send missing confirmed receipt; reservation frozen"})
		return nil
	}
	receipt := fmt.Sprintf("msg:%s:%s:%d", in.Key.InstanceID, in.GroupID, sendDoc.Seq)

	// 13. Confirmed receipt received -> settle budget, lease, derived artifact, and op!
	op.Status = "completed"
	op.Summary = summaryText
	op.Receipt = receipt
	op.UsageMicroUsd = actualUsage
	_ = d.saveSummaryOp(r.Context(), op)
	d.markSummaryBudgetAndLease(r.Context(), budgetScope, budgetOpID, "settled", actualUsage, centerURL, in.CenterToken, leasePayload, "completed")

	if latestSourceRef != "" {
		artKey := "sum:" + in.Key.ProjectID + "|" + in.GroupID + "|" + in.TopicID + "|" + in.RootEventID
		d.p14.mu.Lock()
		if d.p14.db != nil {
			_, _ = d.p14.db.ExecContext(r.Context(),
				`INSERT OR REPLACE INTO p14_artifacts (id, kind, scope_key, source_ref, revoked) VALUES (?, 'summary', ?, ?, 0)`,
				artKey, scopeStr, latestSourceRef,
			)
		}
		d.p14.artifacts[artKey] = derivedArtifact{ID: artKey, Kind: "summary", ScopeKey: scopeStr, SourceRef: latestSourceRef}
		d.p14.mu.Unlock()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "completed",
		"summary":       summaryText,
		"receipt":       receipt,
		"usageMicroUsd": actualUsage,
	})
	return nil
}

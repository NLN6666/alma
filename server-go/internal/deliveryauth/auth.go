// Package deliveryauth implements P12-04/05 single-owner scope authorization,
// independent renewable project sessions (never copying cookies or assuming
// MCP tokens can open project SSE), durable offline-first local revocation,
// and budget reservation accounting.
package deliveryauth

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// TrialMode is the per-project three-tier execution mode (P12 supplement).
type TrialMode string

const (
	ModeObserve TrialMode = "observe"
	ModeAssist  TrialMode = "assist"
	ModeAuto    TrialMode = "auto"
)

// LeavePolicy determines behavior after all foreground windows leave a scope.
type LeavePolicy string

const (
	LeavePause           LeavePolicy = "pause"
	LeaveContinueClaimed LeavePolicy = "continue_claimed"
	LeaveAcceptNew       LeavePolicy = "accept_new"
)

// SessionKind identifies how a project session was authenticated.
type SessionKind string

const (
	SessionRenewableProject SessionKind = "renewable_project"
	SessionMCPTokenOnly     SessionKind = "mcp_token_only"
	SessionCookieRef        SessionKind = "cookie_ref" // disallowed for background SSE
)

// StreamMode indicates the effective event intake mode.
type StreamMode string

const (
	StreamNone            StreamMode = "none"
	StreamSSE             StreamMode = "sse"
	StreamDegradedPolling StreamMode = "degraded_polling"
)

// MaxDegradedPollInterval matches ARC 2.4 degraded polling upper bound.
const MaxDegradedPollInterval = 70 * time.Second

var (
	ErrUnknownScope      = errors.New("deliveryauth: unknown scope")
	ErrSessionInvalid    = errors.New("deliveryauth: session expired, revoked, or missing")
	ErrSSEUnauthorized   = errors.New("deliveryauth: session cannot subscribe to project SSE")
	ErrModeUpgradeDenied = errors.New("deliveryauth: mode upgrade requires explicit user confirmation")
	ErrRevoked           = errors.New("deliveryauth: scope is revoked")
	ErrPaused            = errors.New("deliveryauth: scope is paused")
	ErrBudgetExhausted   = errors.New("deliveryauth: budget exhausted or reserved by unknown cost")
	ErrDuplicateOp       = errors.New("deliveryauth: operationId already reserved")
	ErrStaleGeneration   = errors.New("deliveryauth: stale generation")
)

// ScopeKey uniquely identifies an execution scope. Never address by name alone.
type ScopeKey struct {
	InstanceID  string `json:"instanceId"`
	UserID      string `json:"userId"`
	ProjectID   string `json:"projectId"`
	DeviceID    string `json:"deviceId"`
	MemberEpoch int64  `json:"memberEpoch"`
}

// ID returns an opaque canonical string key for ScopeKey.
func (k ScopeKey) ID() string {
	return k.InstanceID + "|" + k.UserID + "|" + k.ProjectID + "|" + k.DeviceID + "|" + itoa64(k.MemberEpoch)
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// ProjectSession holds an opaque reference to an independent session.
// It never stores raw cookies, passwords, or provider secrets.
type ProjectSession struct {
	SessionRef    string      `json:"sessionRef"`
	Kind          SessionKind `json:"kind"`
	Scope         ScopeKey    `json:"scope"`
	AllowSSE      bool        `json:"allowSse"`
	AllowRead     bool        `json:"allowRead"`
	AllowWrite    bool        `json:"allowWrite"`
	Renewable     bool        `json:"renewable"`
	ExpiresAt     time.Time   `json:"expiresAt"`
	Revoked       bool        `json:"revoked"`
	SessionEpoch  int64       `json:"sessionEpoch"`
}

// CanAccessSSE strictly rejects MCP-only tokens, cookie copies, expired or
// revoked sessions.
func (s ProjectSession) CanAccessSSE(now time.Time) bool {
	if s.Revoked || !now.Before(s.ExpiresAt) || s.SessionRef == "" {
		return false
	}
	if s.Kind != SessionRenewableProject {
		return false
	}
	return s.AllowSSE
}

// CanPollDegraded reports whether independent read auth permits degraded
// polling when SSE is unavailable.
func (s ProjectSession) CanPollDegraded(now time.Time) bool {
	if s.Revoked || !now.Before(s.ExpiresAt) || s.SessionRef == "" {
		return false
	}
	if s.Kind == SessionCookieRef {
		return false
	}
	return s.AllowRead
}

// DecideStreamMode returns the permitted event intake mode for a session.
func DecideStreamMode(s ProjectSession, sseHealthy bool, now time.Time) (StreamMode, time.Duration) {
	if s.CanAccessSSE(now) && sseHealthy {
		return StreamSSE, 0
	}
	if s.CanPollDegraded(now) {
		return StreamDegradedPolling, MaxDegradedPollInterval
	}
	return StreamNone, 0
}

// ScopeState tracks policy, generation, foreground windows, claimed set, and
// revocation state for a single ScopeKey.
type ScopeState struct {
	Key               ScopeKey        `json:"key"`
	TaskID            string          `json:"taskId,omitempty"`
	GrantRef            string          `json:"grantRef"`
	GrantVersion        int64           `json:"grantVersion"`
	PanelGrantVersion   int64           `json:"panelGrantVersion,omitempty"`
	DependsOnGroup      bool            `json:"dependsOnGroup,omitempty"`
	PreparingCheckpoint bool            `json:"preparingCheckpoint,omitempty"`
	PolicyGen           int64           `json:"policyGen"`
	Generation        int64           `json:"generation"`
	Mode              TrialMode       `json:"mode"`
	LeavePolicy       LeavePolicy     `json:"leavePolicy"`
	LockScreenAllow   bool            `json:"lockScreenAllow"`
	ManualPaused      bool            `json:"manualPaused"`
	Priority          int             `json:"priority,omitempty"`
	Revoked           bool            `json:"revoked"`
	RemotePending     bool            `json:"remotePending"`
	RevokeReason      string          `json:"revokeReason,omitempty"`
	ClaimedFrozen     map[string]bool `json:"claimedFrozen,omitempty"`
	ForegroundRefs    map[string]bool `json:"foregroundRefs,omitempty"`
	Session           ProjectSession  `json:"session"`
	UpdatedAt         time.Time       `json:"updatedAt"`
}

// EffectiveMode normalizes missing/unknown fields to safe defaults
// (observe + leave pause) per PRD/ARC P12 supplement.
// Accepts both snake/lower names and Charlie's PascalCase names.
func NormalizeMode(m TrialMode) TrialMode {
	switch m {
	case ModeObserve, "Observe":
		return ModeObserve
	case ModeAssist, "Assisted":
		return ModeAssist
	case ModeAuto, "Autonomous":
		return ModeAuto
	default:
		return ModeObserve
	}
}

// NormalizeLeavePolicy defaults missing/unknown leave policies to pause.
// Accepts both snake/lower names and Charlie's PascalCase names.
func NormalizeLeavePolicy(p LeavePolicy) LeavePolicy {
	switch p {
	case LeavePause, "PauseOnLeave":
		return LeavePause
	case LeaveContinueClaimed, "ContinueClaimedOnly":
		return LeaveContinueClaimed
	case LeaveAcceptNew, "AcceptNewTasks":
		return LeaveAcceptNew
	default:
		return LeavePause
	}
}

// ScopeSummary is a redacted view of a scope (never includes secrets/tokens).
type ScopeSummary struct {
	Key               ScopeKey    `json:"key"`
	TaskID            string      `json:"taskId,omitempty"`
	GrantRef            string      `json:"grantRef"`
	GrantVersion        int64       `json:"grantVersion"`
	PanelGrantVersion   int64       `json:"panelGrantVersion,omitempty"`
	DependsOnGroup      bool        `json:"dependsOnGroup,omitempty"`
	PreparingCheckpoint bool        `json:"preparingCheckpoint,omitempty"`
	PolicyGen           int64       `json:"policyGen"`
	Generation        int64       `json:"generation"`
	Mode              TrialMode   `json:"mode"`
	LeavePolicy       LeavePolicy `json:"leavePolicy"`
	LockScreenAllow   bool        `json:"lockScreenAllow"`
	ManualPaused      bool        `json:"manualPaused"`
	Priority          int         `json:"priority"`
	Revoked           bool        `json:"revoked"`
	RemotePending     bool        `json:"remotePending"`
	RevokeReason      string      `json:"revokeReason,omitempty"`
	ForegroundCount   int         `json:"foregroundCount"`
	SessionKind       SessionKind `json:"sessionKind,omitempty"`
	SessionExpired    bool        `json:"sessionExpired"`
	UpdatedAt         time.Time   `json:"updatedAt"`
}

func normalizePriority(p int) int {
	if p <= 0 {
		return 50
	}
	if p > 100 {
		return 100
	}
	return p
}

func summarizeScope(st *ScopeState, now time.Time) ScopeSummary {
	return ScopeSummary{
		Key:               st.Key,
		TaskID:            st.TaskID,
		GrantRef:            st.GrantRef,
		GrantVersion:        st.GrantVersion,
		PanelGrantVersion:   st.PanelGrantVersion,
		DependsOnGroup:      st.DependsOnGroup,
		PreparingCheckpoint: st.PreparingCheckpoint,
		PolicyGen:           st.PolicyGen,
		Generation:        st.Generation,
		Mode:              st.Mode,
		LeavePolicy:       st.LeavePolicy,
		LockScreenAllow:   st.LockScreenAllow,
		ManualPaused:      st.ManualPaused,
		Priority:          normalizePriority(st.Priority),
		Revoked:           st.Revoked,
		RemotePending:     st.RemotePending,
		RevokeReason:      st.RevokeReason,
		ForegroundCount:   len(st.ForegroundRefs),
		SessionKind:       st.Session.Kind,
		SessionExpired:    st.Session.SessionRef == "" || st.Session.Revoked || !now.Before(st.Session.ExpiresAt),
		UpdatedAt:         st.UpdatedAt,
	}
}

// ListScopes returns redacted summaries for all registered scopes.
func (c *Controller) ListScopes() []ScopeSummary {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	out := make([]ScopeSummary, 0, len(c.scopes))
	for _, st := range c.scopes {
		out = append(out, summarizeScope(st, now))
	}
	return out
}

// GetScope returns a redacted copy of a single scope's state.
func (c *Controller) GetScope(key ScopeKey) (ScopeSummary, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.scopes[key.ID()]
	if !ok {
		return ScopeSummary{}, ErrUnknownScope
	}
	return summarizeScope(st, c.now()), nil
}

// SetScopeMeta updates the optional single-task restriction and authoritative
// panel grantVersion without conflating it with the local PolicyGen counter.
func (c *Controller) SetScopeMeta(key ScopeKey, taskID string, panelGrantVersion int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.scopes[key.ID()]
	if !ok {
		return ErrUnknownScope
	}
	st.TaskID = taskID
	if panelGrantVersion > 0 {
		st.PanelGrantVersion = panelGrantVersion
	}
	return c.saveLocked()
}

// SetScopeDependsOnGroup persists whether the scope depends on center group authority.
func (c *Controller) SetScopeDependsOnGroup(key ScopeKey, depends bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.scopes[key.ID()]
	if !ok {
		return ErrUnknownScope
	}
	st.DependsOnGroup = depends
	st.UpdatedAt = c.now()
	return c.saveLocked()
}

// ModeRank returns the privilege rank for downgrade/upgrade checks:
// observe=0, assist=1, auto=2.
func ModeRank(m TrialMode) int { return modeRank(NormalizeMode(m)) }

func modeRank(m TrialMode) int {
	switch m {
	case ModeObserve:
		return 0
	case ModeAssist:
		return 1
	case ModeAuto:
		return 2
	default:
		return -1
	}
}

// BudgetReservation tracks one reserved operation against a shared budget.
type BudgetReservation struct {
	OperationID string `json:"operationId"`
	Owner       string `json:"owner"`
	Provider    string `json:"provider"`
	Period      string `json:"period"`
	Reserved    int64  `json:"reserved"`
	Settled     int64  `json:"settled"`
	UnknownCost bool   `json:"unknownCost"`
	State       string `json:"state"` // reserved | settled | unknown_held | released
}

type persistedState struct {
	Scopes       map[string]*ScopeState          `json:"scopes"`
	Budgets      map[string]int64                `json:"budgets"`
	Reservations map[string]*BudgetReservation   `json:"reservations"`
}

// Controller is the single-owner authorization, session, revocation, and
// budget ledger persisted atomically to a JSON file in the profile directory.
type Controller struct {
	mu           sync.Mutex
	persistPath  string
	now          func() time.Time
	scopes       map[string]*ScopeState
	budgets      map[string]int64 // owner|provider|period -> limit
	reservations map[string]*BudgetReservation
}

// OpenController loads persisted state if present (preserving pauses and
// local revocations across restarts).
func OpenController(persistPath string, now func() time.Time) (*Controller, error) {
	if now == nil {
		now = time.Now
	}
	c := &Controller{
		persistPath:  persistPath,
		now:          now,
		scopes:       make(map[string]*ScopeState),
		budgets:      make(map[string]int64),
		reservations: make(map[string]*BudgetReservation),
	}
	if persistPath != "" {
		raw, err := os.ReadFile(persistPath)
		if err == nil {
			var ps persistedState
			if err := json.Unmarshal(raw, &ps); err != nil {
				return nil, err
			}
			if ps.Scopes != nil {
				c.scopes = ps.Scopes
			}
			if ps.Budgets != nil {
				c.budgets = ps.Budgets
			}
			if ps.Reservations != nil {
				c.reservations = ps.Reservations
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	return c, nil
}

func (c *Controller) saveLocked() error {
	if c.persistPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(c.persistPath), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(persistedState{
		Scopes:       c.scopes,
		Budgets:      c.budgets,
		Reservations: c.reservations,
	}, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.persistPath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.persistPath)
}

// RegisterScope registers or replaces a scope grant. Mode downgrades take
// effect immediately; mode upgrades fail unless userConfirmed is true.
func (c *Controller) RegisterScope(key ScopeKey, grantRef string, mode TrialMode, leave LeavePolicy, lockScreenAllow bool, userConfirmed bool) (*ScopeState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	mode = NormalizeMode(mode)
	leave = NormalizeLeavePolicy(leave)
	id := key.ID()
	existing := c.scopes[id]
	if existing != nil {
		if existing.Revoked {
			return nil, ErrRevoked
		}
		if modeRank(mode) > modeRank(existing.Mode) && !userConfirmed {
			return nil, ErrModeUpgradeDenied
		}
		existing.GrantRef = grantRef
		existing.GrantVersion++
		existing.PolicyGen++
		existing.Generation++
		existing.Mode = mode
		existing.LeavePolicy = leave
		existing.LockScreenAllow = lockScreenAllow
		existing.UpdatedAt = c.now()
		if err := c.saveLocked(); err != nil {
			return nil, err
		}
		cp := *existing
		return &cp, nil
	}
	if existing == nil && modeRank(mode) > modeRank(ModeObserve) && !userConfirmed {
		return nil, ErrModeUpgradeDenied
	}
	st := &ScopeState{
		Key:             key,
		GrantRef:        grantRef,
		GrantVersion:    1,
		PolicyGen:       1,
		Generation:      1,
		Mode:            mode,
		LeavePolicy:     leave,
		LockScreenAllow: lockScreenAllow,
		ClaimedFrozen:   make(map[string]bool),
		ForegroundRefs:  make(map[string]bool),
		UpdatedAt:       c.now(),
	}
	c.scopes[id] = st
	if err := c.saveLocked(); err != nil {
		return nil, err
	}
	cp := *st
	return &cp, nil
}

// BindSession attaches an independent session to an existing scope and bumps
// generation.
func (c *Controller) BindSession(key ScopeKey, session ProjectSession) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.scopes[key.ID()]
	if !ok {
		return 0, ErrUnknownScope
	}
	if st.Revoked {
		return 0, ErrRevoked
	}
	session.Scope = key
	st.Session = session
	st.Generation++
	st.UpdatedAt = c.now()
	if err := c.saveLocked(); err != nil {
		return 0, err
	}
	return st.Generation, nil
}

// RenewSession rotates an existing renewable project session without copying
// cookies or accepting MCP-only tokens as SSE sessions.
func (c *Controller) RenewSession(key ScopeKey, newExpiresAt time.Time) (ProjectSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.scopes[key.ID()]
	if !ok {
		return ProjectSession{}, ErrUnknownScope
	}
	if st.Revoked {
		return ProjectSession{}, ErrRevoked
	}
	if st.Session.Revoked || !st.Session.Renewable || st.Session.Kind != SessionRenewableProject {
		return ProjectSession{}, ErrSessionInvalid
	}
	var b [12]byte
	_, _ = rand.Read(b[:])
	st.Session.SessionRef = "sess_" + hex.EncodeToString(b[:])
	st.Session.SessionEpoch++
	st.Session.ExpiresAt = newExpiresAt
	st.Generation++
	st.UpdatedAt = c.now()
	if err := c.saveLocked(); err != nil {
		return ProjectSession{}, err
	}
	return st.Session, nil
}

// UpdateForeground tracks active UI windows holding a scope. Closing a drawer
// is NOT a Leave call; only workspace exit/tray minimize removes windowRef.
func (c *Controller) UpdateForeground(key ScopeKey, windowRef string, active bool, claimedNow []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.scopes[key.ID()]
	if !ok {
		return ErrUnknownScope
	}
	if st.ForegroundRefs == nil {
		st.ForegroundRefs = make(map[string]bool)
	}
	wasForeground := len(st.ForegroundRefs) > 0
	if active {
		st.ForegroundRefs[windowRef] = true
		st.ClaimedFrozen = make(map[string]bool)
	} else {
		delete(st.ForegroundRefs, windowRef)
		if wasForeground && len(st.ForegroundRefs) == 0 && st.LeavePolicy == LeaveContinueClaimed {
			st.ClaimedFrozen = make(map[string]bool, len(claimedNow))
			for _, id := range claimedNow {
				st.ClaimedFrozen[id] = true
			}
		}
	}
	st.UpdatedAt = c.now()
	return c.saveLocked()
}

// RevokeLocal performs offline-first local revocation: immediately marks
// revoked, increments generation, sets RemotePending=true, and persists.
func (c *Controller) RevokeLocal(key ScopeKey, reason string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.scopes[key.ID()]
	if !ok {
		return ErrUnknownScope
	}
	st.Revoked = true
	st.ManualPaused = true
	st.RemotePending = true
	st.RevokeReason = reason
	st.Session.Revoked = true
	st.Generation++
	st.UpdatedAt = c.now()
	return c.saveLocked()
}

// SetPaused updates the durable manual pause flag.
func (c *Controller) SetPaused(key ScopeKey, paused bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.scopes[key.ID()]
	if !ok {
		return ErrUnknownScope
	}
	if st.Revoked && !paused {
		return ErrRevoked
	}
	st.ManualPaused = paused
	st.Generation++
	st.UpdatedAt = c.now()
	return c.saveLocked()
}

// SetPriority updates a scope's scheduling priority (0..100, default 50).
// Revoked scopes cannot be reprioritized.
func (c *Controller) SetPriority(key ScopeKey, priority int) error {
	if priority < 0 || priority > 100 {
		return errors.New("deliveryauth: priority must be between 0 and 100")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.scopes[key.ID()]
	if !ok {
		return ErrUnknownScope
	}
	if st.Revoked {
		return ErrRevoked
	}
	st.Priority = priority
	st.UpdatedAt = c.now()
	return c.saveLocked()
}

// AuthorizeAction evaluates mode, leave policy, lock-screen policy, session,
// pause, revocation, and generation fencing before any claim/model/write.
// action: "preview" | "claim" | "continue_claimed" | "model" | "local_write" | "external_delivery"
func (c *Controller) AuthorizeAction(key ScopeKey, expectedGen int64, action, taskID string, locked bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.scopes[key.ID()]
	if !ok {
		return ErrUnknownScope
	}
	if st.Revoked {
		return ErrRevoked
	}
	if st.Generation != expectedGen {
		return ErrStaleGeneration
	}
	if action == "preview" {
		return nil
	}
	if st.ManualPaused {
		return ErrPaused
	}
	if locked && !st.LockScreenAllow {
		return ErrPaused
	}
	if st.Mode == ModeObserve {
		return errors.New("deliveryauth: observe mode forbids execution")
	}
	if action == "external_delivery" && st.Mode == ModeAssist {
		return errors.New("deliveryauth: assist mode requires explicit user approval before external delivery")
	}
	if !st.Session.CanPollDegraded(c.now()) {
		return ErrSessionInvalid
	}
	foreground := len(st.ForegroundRefs) > 0
	if !foreground {
		switch st.LeavePolicy {
		case LeavePause:
			return ErrPaused
		case LeaveContinueClaimed:
			if action == "claim" {
				return ErrPaused
			}
			if taskID != "" && !st.ClaimedFrozen[taskID] {
				return ErrPaused
			}
		case LeaveAcceptNew:
		}
	}
	return nil
}

// SetBudget sets the hard limit for (owner, provider, period).
func (c *Controller) SetBudget(owner, provider, period string, limit int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.budgets[budgetKey(owner, provider, period)] = limit
	return c.saveLocked()
}

func budgetKey(owner, provider, period string) string {
	return owner + "|" + provider + "|" + period
}

// Reserve reserves budget for an operationId. Reservations in unknown_held
// state continue counting against the limit so no second charge can race in.
func (c *Controller) Reserve(opID, owner, provider, period string, amount int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.reservations[opID]; exists {
		return ErrDuplicateOp
	}
	bk := budgetKey(owner, provider, period)
	limit, hasLimit := c.budgets[bk]
	used := int64(0)
	for _, r := range c.reservations {
		if r.Owner != owner || r.Provider != provider || r.Period != period {
			continue
		}
		switch r.State {
		case "settled":
			used += r.Settled
		case "reserved", "unknown_held":
			used += r.Reserved
		}
	}
	if hasLimit && used+amount > limit {
		return ErrBudgetExhausted
	}
	c.reservations[opID] = &BudgetReservation{
		OperationID: opID,
		Owner:       owner,
		Provider:    provider,
		Period:      period,
		Reserved:    amount,
		State:       "reserved",
	}
	return c.saveLocked()
}

// MarkCostUnknown keeps the reservation held when the provider result is unknown.
func (c *Controller) MarkCostUnknown(opID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.reservations[opID]
	if !ok {
		return errors.New("deliveryauth: unknown reservation")
	}
	r.UnknownCost = true
	r.State = "unknown_held"
	return c.saveLocked()
}

// Settle commits the verified actual cost for a reservation.
func (c *Controller) Settle(opID string, actual int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.reservations[opID]
	if !ok {
		return errors.New("deliveryauth: unknown reservation")
	}
	r.Settled = actual
	r.UnknownCost = false
	r.State = "settled"
	return c.saveLocked()
}

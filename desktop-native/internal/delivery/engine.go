//go:build !js

package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// ARC 2.1: initial max 2 business worker slots per device, intersected with
	// per-grant serial lock and per-project limits.
	DefaultMaxWorkerSlots   = 2
	DefaultWaitRecheck      = 60 * time.Second
	DefaultWaitJitter       = 10 * time.Second
	DefaultIdleRescan       = 5 * time.Minute
	DefaultDegradedFallback = 65 * time.Second // <= 70s requirement (B08 / TASKS quantitative)
	MinBackoff              = 1 * time.Second
	MaxBackoff              = 60 * time.Second
	MaxConsecutiveFailures  = 5
)

// TaskStepRequest passes validated scope/mode/policy context to the pluggable AD2-AD6 executor.
type TaskStepRequest struct {
	Scope            ScopeRecord
	TaskID           string
	DirtyVersion     int64
	InForeground     bool
	ScreenLocked     bool
	SystemSuspended  bool
	TriggerReason    string
	ApprovedOutbound *OutboundApprovalBinding
	Serializer       *ExecutionSerializer
	// LiveStateFn returns live (inForeground, screenLocked, systemSuspended) on every
	// mid-step re-check so stale step-start snapshots can never bypass lock-screen or leave rules (Round-2 #3).
	LiveStateFn func(scopeID string) (inForeground, screenLocked, systemSuspended bool)
}

// TaskStepOutcome reports what one deterministic executor tick observed or produced.
type TaskStepOutcome struct {
	TaskID           string
	State            string
	Action           string
	BlockedReason    string
	WaitingExternal  bool // true for WaitingCI / WaitingMerge / WaitingDeployment / WaitingReview -> releases worker slot immediately
	ContinueLocal    bool // true when next local step can be re-queued immediately
	ExecutionID      string
	ExecutionCycle   int64
	ExecutionVersion int64
	LeaseGeneration  int64
	PendingOpType    string
	ObservePlan      *ObservePlan
	NeedsApproval    *OutboundApprovalBinding
	ApprovedReceipt  *RecapApprovedTask
	PullRequestEvent *RecapPullRequest
	BillingEvent     *RecapBillingEntry
	RetryAfter       time.Duration
	// ExtraOutcomes preserves every additional task outcome produced during a
	// multi-task project scan so approvals, receipts, PRs, and billing are never dropped (B10/P12-11a).
	ExtraOutcomes []TaskStepOutcome
}

// TaskExecutor is implemented by the extracted AD2-AD6 runner adapter (or loopback fake in tests).
type TaskExecutor interface {
	StepTask(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error)
}

// RevokeSyncer reconciles offline local revocations against the remote CollabPanel (C06).
type RevokeSyncer interface {
	SyncRevoke(ctx context.Context, scope ScopeRecord) (confirmed bool, err error)
}

// ClaimedInspector queries confirmed pre-leave claimed executions (C11/C04) so
// ContinueClaimedOnly only freezes confirmed pre-leave cycles (ARC 2.2).
type ClaimedInspector interface {
	ConfirmedClaimedCycles(ctx context.Context, scope ScopeRecord) ([]ClaimedCycleRef, error)
}

// ForegroundLease tracks one UI window holding foreground over a scope.
type ForegroundLease struct {
	WindowID  string
	ScopeID   string
	User      string
	ExpiresAt time.Time
}

// NotificationEvent is emitted only on actionable events (deduplicated per task+reason).
// Lock-screen notifications redact details to project event counts only (BG03).
type NotificationEvent struct {
	Key           string `json:"key"`
	ScopeID       string `json:"scopeId"`
	ProjectID     string `json:"projectId"`
	TaskID        string `json:"taskId,omitempty"`
	Kind          string `json:"kind"` // approval_required | grant_expiring | persistent_failure | unknown_outcome | budget_exhausted | delivered
	Summary       string `json:"summary"`
	LockScreenMsg string `json:"lockScreenMsg"`
	Count         int    `json:"count"`
	At            string `json:"at"`
}

// ScopeStatusView is the single unified status snapshot shared by Tray, Personal Sidebar,
// and Project Avatar Settings (BG03).
type ScopeStatusView struct {
	ScopeID           string                   `json:"scopeId"`
	Panel             string                   `json:"panel"`
	User              string                   `json:"user"`
	Project           string                   `json:"project"`
	ProjectName       string                   `json:"projectName"`
	DeviceID          string                   `json:"deviceId"`
	PilotMode         PilotMode                `json:"pilotMode"`
	LeavePolicy       LeavePolicy              `json:"leavePolicy"`
	AllowOnLockScreen bool                     `json:"allowOnLockScreen"`
	AuthState         string                   `json:"authState"`
	Generation        int64                    `json:"generation"`
	GrantVersion      int64                    `json:"grantVersion"`
	ExplicitlyPaused  bool                     `json:"explicitlyPaused"`
	PausedReason      string                   `json:"pausedReason,omitempty"`
	InForeground      bool                     `json:"inForeground"`
	ActiveTasks       int                      `json:"activeTasks"`
	PendingCount      int                      `json:"pendingCount"`
	DegradedReason    string                   `json:"degradedReason,omitempty"`
	LastVerifiedAt    string                   `json:"lastVerifiedAt,omitempty"`
	NextRetryAt       string                   `json:"nextRetryAt,omitempty"`
	GrantExpiresAt    string                   `json:"grantExpiresAt,omitempty"`
	ModelRecipient    string                   `json:"modelRecipient,omitempty"`
	WorktreePath      string                   `json:"worktreePath,omitempty"`
	LastPRNumber      string                   `json:"lastPrNumber,omitempty"`
	LastPRHeadSHA     string                    `json:"lastPrHeadSha,omitempty"`
	PendingApproval   *OutboundApprovalBinding  `json:"pendingApproval,omitempty"`
	PendingApprovals  []OutboundApprovalBinding `json:"pendingApprovals,omitempty"`
	PreviewPlans      []ObservePlan             `json:"previewPlans,omitempty"`
	Runs              []RunIndexRecord         `json:"runs,omitempty"`
	PendingRevokeSync bool                     `json:"pendingRevokeSync"`
}

// EngineStatusSnapshot summarizes the full worker state for BG03 surfaces.
type EngineStatusSnapshot struct {
	Running         bool                `json:"running"`
	ExplicitStopAll bool                `json:"explicitStopAll"`
	Generation      int64               `json:"generation"`
	ScreenLocked    bool                `json:"screenLocked"`
	SystemSuspended bool                `json:"systemSuspended"`
	CenterOffline   bool                `json:"centerOffline"`
	ActiveSlots     int                 `json:"activeSlots"`
	MaxSlots        int                 `json:"maxSlots"`
	Scopes          []ScopeStatusView   `json:"scopes"`
	Notifications   []NotificationEvent `json:"notifications,omitempty"`
}

// EngineConfig configures the decoupled background delivery engine.
type EngineConfig struct {
	Store                   *Store
	Executor                TaskExecutor
	RevokeSyncer            RevokeSyncer
	ClaimedInspect          ClaimedInspector
	MaxWorkerSlots          int
	PeriodicRecheckInterval time.Duration // authorized background recheck cadence when away without UI events
	NowFn                   func() time.Time
	OnNotify                func(NotificationEvent)
}

// Engine implements the P12 background delivery engine with three decoupled lanes
// (maintenance, event ingestion, fair multi-project execution) and zero UI dependencies.
// Project SSE subscriptions are owned solely by server-go's deliveryevents.Broker and
// delivered into this engine via --stdio-v1 event_hint and session_state commands.
type Engine struct {
	store           *Store
	executor        TaskExecutor
	revokeSyncer    RevokeSyncer
	claimedInspect  ClaimedInspector
	maxSlots        int
	recheckInterval time.Duration
	nowFn           func() time.Time
	onNotify        func(NotificationEvent)

	mu              sync.Mutex
	generation      int64
	screenLocked    bool
	systemSuspended bool
	centerOffline   bool
	running         bool
	lastStoreErr    string
	foreground      map[string]ForegroundLease // windowID -> lease
	grantBusy       map[string]bool            // grantRef -> serial lock
	activeSlots     int
	rrCursor        int
	serializers     map[string]*ExecutionSerializer // executionId -> C05 serializer
	serializerScope map[string]string               // executionId -> scopeId (P0-4 per-scope isolation)
	scopeCancels    map[string]map[uint64]context.CancelFunc
	cancelSeq       uint64
	notifications   map[string]NotificationEvent    // dedup key -> merged event
	wakeCh          chan struct{}                   // immediate event-driven wake (not merely storing event_hint)
	cancelRun       context.CancelFunc
	wg              sync.WaitGroup
}

// NewEngine constructs a delivery Engine backed by Store.
func NewEngine(cfg EngineConfig) (*Engine, error) {
	if cfg.Store == nil {
		return nil, errors.New("delivery: Store is required")
	}
	maxSlots := cfg.MaxWorkerSlots
	if maxSlots <= 0 {
		maxSlots = DefaultMaxWorkerSlots
	}
	recheck := cfg.PeriodicRecheckInterval
	if recheck <= 0 {
		recheck = DefaultWaitRecheck
	}
	nowFn := cfg.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	// P1-2: Restart NEVER carries over a previously approved one-time outbound confirmation.
	if err := cfg.Store.Update(func(st *StoreSnapshot) error {
		for sid, sc := range st.Scopes {
			if sc.PendingApproval != nil && sc.PendingApproval.Status == "approved" {
				sc.PendingApproval.Status = "invalidated"
				st.Scopes[sid] = sc
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("delivery: invalidate pre-restart approvals: %w", err)
	}
	snap := cfg.Store.Snapshot()
	return &Engine{
		store:           cfg.Store,
		executor:        cfg.Executor,
		revokeSyncer:    cfg.RevokeSyncer,
		claimedInspect:  cfg.ClaimedInspect,
		maxSlots:        maxSlots,
		recheckInterval: recheck,
		nowFn:           nowFn,
		onNotify:        cfg.OnNotify,
		generation:      max(snap.GlobalGeneration, 1),
		foreground:      make(map[string]ForegroundLease),
		grantBusy:       make(map[string]bool),
		serializers:     make(map[string]*ExecutionSerializer),
		serializerScope: make(map[string]string),
		scopeCancels:    make(map[string]map[uint64]context.CancelFunc),
		notifications:   make(map[string]NotificationEvent),
		wakeCh:          make(chan struct{}, 1),
	}, nil
}

func (e *Engine) notifyWake() {
	if e.wakeCh == nil {
		return
	}
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
}

func (e *Engine) now() time.Time { return e.nowFn().UTC() }

// Generation returns the active global generation.
func (e *Engine) Generation() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.generation
}

// IsRunning reports whether the background scheduler loop is currently active.
func (e *Engine) IsRunning() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running
}

// LastStoreError returns the most recent background store persistence error, if any.
func (e *Engine) LastStoreError() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastStoreErr
}

// LiveRuntimeState returns live (inForeground, screenLocked, systemSuspended) for scopeID.
func (e *Engine) LiveRuntimeState(scopeID string) (inForeground, screenLocked, systemSuspended bool) {
	now := e.now()
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.isScopeInForegroundLocked(scopeID, now), e.screenLocked, e.systemSuspended
}

// Store returns the backing transactional store.
func (e *Engine) Store() *Store { return e.store }

// SerializerFor returns or creates the per-execution C05 version serializer.
func (e *Engine) SerializerFor(init ExecutionLeaseState) *ExecutionSerializer {
	return e.SerializerForScope("", init)
}

// SerializerForScope binds the C05 version serializer to its owning scopeID so
// revoking/pausing project A NEVER freezes project B's serializers (P0-4).
func (e *Engine) SerializerForScope(scopeID string, init ExecutionLeaseState) *ExecutionSerializer {
	e.mu.Lock()
	defer e.mu.Unlock()
	if es, ok := e.serializers[init.ExecutionID]; ok {
		if scopeID != "" && e.serializerScope[init.ExecutionID] == "" {
			e.serializerScope[init.ExecutionID] = scopeID
		}
		return es
	}
	es := NewExecutionSerializer(init, DefaultSafetyMargin, e.nowFn)
	e.serializers[init.ExecutionID] = es
	if scopeID != "" {
		e.serializerScope[init.ExecutionID] = scopeID
	}
	return es
}

// cancelScopeInFlight cancels all active in-flight steps for scopeID and freezes
// ONLY serializers belonging to scopeID (never affecting other projects, P0-2/P0-4).
func (e *Engine) cancelScopeInFlight(scopeID string) {
	e.mu.Lock()
	var cancels []context.CancelFunc
	if m, ok := e.scopeCancels[scopeID]; ok {
		for _, fn := range m {
			cancels = append(cancels, fn)
		}
		delete(e.scopeCancels, scopeID)
	}
	var toFreeze []*ExecutionSerializer
	for execID, es := range e.serializers {
		if scopeID == "" || e.serializerScope[execID] == scopeID {
			toFreeze = append(toFreeze, es)
		}
	}
	e.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	for _, es := range toFreeze {
		es.Freeze()
	}
}

// Start launches the maintenance and scheduler loops unless ExplicitStopAll is persisted (B04).
func (e *Engine) Start(ctx context.Context) error {
	snap := e.store.Snapshot()
	if snap.ExplicitStopAll {
		return nil // User explicitly stopped background; watchdog must NOT restart it.
	}
	e.mu.Lock()
	if e.running {
		e.mu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	e.cancelRun = cancel
	e.running = true
	e.mu.Unlock()

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		e.maintenanceLoop(runCtx)
	}()
	return nil
}

// Stop gracefully drains in-flight work and stops loops.
func (e *Engine) Stop() {
	e.mu.Lock()
	cancel := e.cancelRun
	e.cancelRun = nil
	e.running = false
	for _, es := range e.serializers {
		es.Freeze()
	}
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	e.wg.Wait()
}

// ExplicitStopAll persists the durable stop flag (B04) and shuts down execution.
func (e *Engine) ExplicitStopAll() error {
	if err := e.store.Update(func(st *StoreSnapshot) error {
		st.ExplicitStopAll = true
		st.ExplicitStopAt = e.now().Format(time.RFC3339)
		st.GlobalGeneration++
		return nil
	}); err != nil {
		return err
	}
	e.mu.Lock()
	e.generation++
	e.mu.Unlock()
	e.Stop()
	return nil
}

// ClearExplicitStop re-enables background startup only on explicit user action.
func (e *Engine) ClearExplicitStop() error {
	return e.store.Update(func(st *StoreSnapshot) error {
		st.ExplicitStopAll = false
		st.ExplicitStopAt = ""
		return nil
	})
}

// RegisterScope registers or updates a project scope conservatively.
// Missing PilotMode/LeavePolicy default to Observe / PauseOnLeave.
func (e *Engine) RegisterScope(sc ScopeRecord) (ScopeRecord, error) {
	if sc.Panel == "" || sc.User == "" || sc.Project == "" {
		return ScopeRecord{}, errors.New("delivery: panel, user, and project are required")
	}
	if sc.ScopeID == "" {
		sc.ScopeID = ScopeIDOf(sc.Panel, sc.User, sc.Project)
	}
	sc.PilotMode = NormalizePilotMode(string(sc.PilotMode))
	sc.LeavePolicy = NormalizeLeavePolicy(string(sc.LeavePolicy))
	if sc.AuthState == "" {
		sc.AuthState = "active"
	}
	if sc.MemberEpoch <= 0 {
		sc.MemberEpoch = 1
	}
	var saved ScopeRecord
	cancelInFlight := false
	err := e.store.Update(func(st *StoreSnapshot) error {
		nowStr := e.now().Format(time.RFC3339)
		if prev, ok := st.Scopes[sc.ScopeID]; ok {
			// P0-2: preserve expired session state across cold-start re-registration unless a fresh
			// non-expired SessionExpiresAt is supplied.
			if prev.AuthState == "expired" && sc.AuthState == "active" && sc.SessionExpiresAt == "" {
				sc.AuthState = "expired"
			}
			if sc.SessionExpiresAt == "" && prev.SessionExpiresAt != "" {
				sc.SessionExpiresAt = prev.SessionExpiresAt
			}
		}
		if sc.AuthState != "revoked" && sc.SessionExpiresAt != "" {
			if exp, perr := time.Parse(time.RFC3339, sc.SessionExpiresAt); perr == nil && !e.now().Before(exp) {
				sc.AuthState = "expired"
			}
		}
	if prev, ok := st.Scopes[sc.ScopeID]; ok {
			// P0-2: preserve durable stop/pause/revoke intent across re-registrations.
			if prev.AuthState == "revoked" {
				sc.AuthState = "revoked"
				sc.ExplicitlyPaused = true
				sc.PausedReason = firstNonEmpty(sc.PausedReason, prev.PausedReason)
				sc.PendingRemoteRevokeOp = firstNonEmpty(sc.PendingRemoteRevokeOp, prev.PendingRemoteRevokeOp)
				cancelInFlight = true
			}
			if prev.ExplicitlyPaused && !sc.ExplicitlyPaused {
				sc.ExplicitlyPaused = true
				sc.PausedReason = firstNonEmpty(sc.PausedReason, prev.PausedReason)
			}
			narrowed := PilotModeRank(sc.PilotMode) < PilotModeRank(prev.PilotMode) ||
				LeavePolicyRank(sc.LeavePolicy) < LeavePolicyRank(prev.LeavePolicy) ||
				(prev.AllowOnLockScreen && !sc.AllowOnLockScreen) ||
				(sc.Task != "" && sc.Task != prev.Task)
			if narrowed || sc.GrantVersion != prev.GrantVersion || (sc.PanelGrantVersion > 0 && prev.PanelGrantVersion > 0 && sc.PanelGrantVersion != prev.PanelGrantVersion) || sc.ExplicitlyPaused {
				cancelInFlight = true
			}
			if sc.Generation <= prev.Generation {
				sc.Generation = prev.Generation + 1
			}
			if sc.PanelGrantVersion <= 0 {
				sc.PanelGrantVersion = prev.PanelGrantVersion
			}
			if sc.PausedTasks == nil {
				sc.PausedTasks = prev.PausedTasks
			}
			if sc.PreviewPlans == nil {
				sc.PreviewPlans = prev.PreviewPlans
			}
			// Grant version bump, panel grant version change, or ANY downgrade/narrowing
			// immediately invalidates ALL prior outbound approvals across every task/cycle (P12-09a / P1-3).
			if sc.GrantVersion != prev.GrantVersion || (sc.PanelGrantVersion > 0 && prev.PanelGrantVersion > 0 && sc.PanelGrantVersion != prev.PanelGrantVersion) || narrowed {
				sc.PendingApproval = nil
				sc.PendingApprovals = nil
			} else {
				if sc.PendingApproval == nil {
					sc.PendingApproval = prev.PendingApproval
				}
				if sc.PendingApprovals == nil && len(prev.PendingApprovals) > 0 {
					sc.PendingApprovals = make(map[string]OutboundApprovalBinding, len(prev.PendingApprovals))
					for k, v := range prev.PendingApprovals {
						sc.PendingApprovals[k] = v
					}
				}
			}
		} else if sc.Generation <= 0 {
			sc.Generation = st.GlobalGeneration
		}
		sc.UpdatedAt = nowStr
		st.Scopes[sc.ScopeID] = sc
		saved = sc
		return nil
	})
	if err == nil && cancelInFlight {
		e.cancelScopeInFlight(sc.ScopeID)
	}
	return saved, err
}

// SetScopePriority updates a scope's scheduling priority (0..100) for Main Bot control.
func (e *Engine) SetScopePriority(scopeID string, priority int) (ScopeRecord, error) {
	if priority < 0 || priority > 100 {
		return ScopeRecord{}, errors.New("delivery: priority must be within 0..100")
	}
	var updated ScopeRecord
	err := e.store.Update(func(st *StoreSnapshot) error {
		sc, ok := st.Scopes[scopeID]
		if !ok {
			return errors.New("delivery: scope not found")
		}
		if sc.AuthState == "revoked" {
			return errors.New("delivery: revoked scope cannot change priority")
		}
		sc.Priority = priority
		sc.UpdatedAt = e.now().Format(time.RFC3339)
		st.Scopes[scopeID] = sc
		updated = sc
		return nil
	})
	return updated, err
}

// SetPilotMode updates a scope's trial tier, enforcing explicit human confirmation
// for upgrades and immediate invalidation of stale approvals & in-flight work on downgrade (P12-09a / P0-2).
func (e *Engine) SetPilotMode(scopeID string, target PilotMode, humanConfirmed bool) (ScopeRecord, error) {
	var updated ScopeRecord
	downgraded := false
	err := e.store.Update(func(st *StoreSnapshot) error {
		sc, ok := st.Scopes[scopeID]
		if !ok {
			return errors.New("delivery: scope not found")
		}
		next, isDowngrade, err := ValidateModeChange(sc.PilotMode, target, humanConfirmed)
		if err != nil {
			return err
		}
		if next == sc.PilotMode {
			updated = sc
			return nil
		}
		sc.PilotMode = next
		sc.GrantVersion++
		sc.Generation++
		if isDowngrade {
			downgraded = true
			if sc.PendingApproval != nil {
				sc.PendingApproval.Status = "invalidated"
			}
			for k, pa := range sc.PendingApprovals {
				if pa.Status == "pending" || pa.Status == "approved" {
					pa.Status = "invalidated"
					sc.PendingApprovals[k] = pa
				}
			}
		}
		sc.UpdatedAt = e.now().Format(time.RFC3339)
		st.Scopes[scopeID] = sc
		updated = sc
		return nil
	})
	if err == nil && downgraded {
		e.cancelScopeInFlight(scopeID)
	}
	return updated, err
}

// OnForegroundChanged handles multi-window foreground tracking and BG01 leave transitions.
// Closing a settings drawer (LeaveReasonDrawerClosed) never triggers leave policy (BG01).
func (e *Engine) OnForegroundChanged(ctx context.Context, windowID, user, scopeID string, inForeground bool, leaseTTL time.Duration, reason LeaveReason) error {
	if reason == LeaveReasonDrawerClosed {
		return nil
	}
	if leaseTTL <= 0 {
		leaseTTL = 45 * time.Second
	}
	now := e.now()
	e.mu.Lock()
	if inForeground {
		e.foreground[windowID] = ForegroundLease{
			WindowID:  windowID,
			ScopeID:   scopeID,
			User:      user,
			ExpiresAt: now.Add(leaseTTL),
		}
	} else {
		delete(e.foreground, windowID)
	}
	stillForeground := e.isScopeInForegroundLocked(scopeID, now)
	anyUserForeground := e.isUserInForegroundLocked(user, now)
	e.mu.Unlock()

	if inForeground {
		return e.store.Update(func(st *StoreSnapshot) error {
			st.Recap.MarkReturned(user, now)
			return nil
		})
	}

	// If no window remains in foreground for this user, mark away start (without resetting if already away).
	if !anyUserForeground && user != "" {
		if err := e.store.Update(func(st *StoreSnapshot) error {
			st.Recap.MarkAway(user, now)
			return nil
		}); err != nil {
			return fmt.Errorf("delivery: persist away start: %w", err)
		}
	}

	// Freeze confirmed claimed cycles for ContinueClaimedOnly scopes upon leaving foreground (ARC 2.2).
	if !stillForeground && scopeID != "" {
		snap := e.store.Snapshot()
		sc, ok := snap.Scopes[scopeID]
		if ok && sc.LeavePolicy == LeaveContinueClaimedOnly {
			var confirmed []ClaimedCycleRef
			if e.claimedInspect != nil {
				if list, err := e.claimedInspect.ConfirmedClaimedCycles(ctx, sc); err == nil {
					confirmed = list
				}
			} else {
				// Fallback to locally verified RunIndex entries with confirmed executionId & cycle > 0.
				for _, r := range snap.RunIndex {
					if r.ScopeID == scopeID && r.ExecutionID != "" && r.Cycle > 0 && r.LocalState != "Completed" && r.PendingOpType != "task.execution.claim" {
						confirmed = append(confirmed, ClaimedCycleRef{
							TaskID:         r.TaskID,
							ExecutionID:    r.ExecutionID,
							ExecutionCycle: r.Cycle,
						})
					}
				}
			}
			if err := e.store.Update(func(st *StoreSnapshot) error {
				cur, exists := st.Scopes[scopeID]
				if !exists {
					return nil
				}
				cur.FrozenClaimedCycles = confirmed
				cur.UpdatedAt = now.Format(time.RFC3339)
				st.Scopes[scopeID] = cur
				return nil
			}); err != nil {
				return fmt.Errorf("delivery: persist frozen claimed cycles: %w", err)
			}
		}
	}
	return nil
}

// isScopeInForegroundLocked checks active, non-expired foreground leases across all windows.
func (e *Engine) isScopeInForegroundLocked(scopeID string, now time.Time) bool {
	if scopeID == "" {
		return false
	}
	for wid, fl := range e.foreground {
		if now.After(fl.ExpiresAt) {
			delete(e.foreground, wid)
			continue
		}
		if fl.ScopeID == scopeID {
			return true
		}
	}
	return false
}

func (e *Engine) isUserInForegroundLocked(user string, now time.Time) bool {
	if user == "" {
		return false
	}
	for wid, fl := range e.foreground {
		if now.After(fl.ExpiresAt) {
			delete(e.foreground, wid)
			continue
		}
		if fl.User == user {
			return true
		}
	}
	return false
}

// SetLockScreen updates the OS lock-screen state (B05).
func (e *Engine) SetLockScreen(locked bool) {
	e.mu.Lock()
	e.screenLocked = locked
	e.mu.Unlock()
}

// SetCenterOffline updates whether the Alma center cluster is reachable (B16 / CEN07 / P0-2).
// Group-dependent scopes pause & cancel immediately when offline; recovering to online
// enqueues fresh re-verification on group-dependent scopes before resuming execution.
func (e *Engine) SetCenterOffline(offline bool) {
	e.mu.Lock()
	wasOffline := e.centerOffline
	e.centerOffline = offline
	e.mu.Unlock()
	if offline {
		snap := e.store.Snapshot()
		for sid, sc := range snap.Scopes {
			if sc.DependsOnGroup {
				e.cancelScopeInFlight(sid)
			}
		}
		return
	}
	if wasOffline {
		nowStr := e.now().Format(time.RFC3339)
		_ = e.store.Update(func(st *StoreSnapshot) error {
			for sid, sc := range st.Scopes {
				if !sc.DependsOnGroup || sc.AuthState == "revoked" || sc.AuthState == "expired" || sc.ExplicitlyPaused {
					continue
				}
				pKey := PendingKey(sid, "project", sc.Project)
				prev := st.Pending[pKey]
				st.Pending[pKey] = PendingItem{
					Key:          pKey,
					ScopeID:      sid,
					ObjectType:   "project",
					ObjectID:     sc.Project,
					DirtyVersion: prev.DirtyVersion + 1,
					DueAt:        nowStr,
					Reason:       "center_recovered_reverify",
				}
			}
			return nil
		})
	}
	e.notifyWake()
}

// OnSleep freezes all active executions and bumps generation so pre-sleep callbacks
// cannot write after wake (B05).
func (e *Engine) OnSleep() int64 {
	gen, _ := e.OnSleepErr()
	return gen
}

// OnSleepErr freezes all active executions, bumps generation, and returns any store write error.
func (e *Engine) OnSleepErr() (int64, error) {
	e.mu.Lock()
	e.systemSuspended = true
	e.generation++
	gen := e.generation
	for _, es := range e.serializers {
		es.Freeze()
	}
	e.mu.Unlock()
	err := e.store.Update(func(st *StoreSnapshot) error {
		st.GlobalGeneration = gen
		for sid, sc := range st.Scopes {
			sc.Generation = gen
			st.Scopes[sid] = sc
		}
		return nil
	})
	if err != nil {
		e.mu.Lock()
		e.lastStoreErr = err.Error()
		e.mu.Unlock()
	}
	return gen, err
}

// OnWake lifts the suspend freeze and schedules re-verification on all active scopes
// (never auto-resuming explicitly paused scopes, B05 / B14).
func (e *Engine) OnWake() error {
	nowStr := e.now().Format(time.RFC3339)
	e.mu.Lock()
	e.systemSuspended = false
	e.mu.Unlock()
	err := e.store.Update(func(st *StoreSnapshot) error {
		for sid, sc := range st.Scopes {
			if sc.AuthState == "revoked" || sc.AuthState == "expired" || sc.ExplicitlyPaused {
				continue
			}
			pKey := PendingKey(sid, "project", sc.Project)
			prev := st.Pending[pKey]
			st.Pending[pKey] = PendingItem{
				Key:          pKey,
				ScopeID:      sid,
				ObjectType:   "project",
				ObjectID:     sc.Project,
				DirtyVersion: prev.DirtyVersion + 1,
				DueAt:        nowStr,
				Reason:       "wake_reverify",
			}
		}
		return nil
	})
	if err == nil {
		e.notifyWake()
	}
	return err
}

// UpdateSessionState applies an authoritative session lifecycle transition pushed
// by server-go over --stdio-v1 or the trusted loopback proxy (ARC 2.2 / B08).
// - expired: stops new writes, cancels in-flight work for this scope, drops stream.
// - active: lifts expired/degraded_sse (NEVER revoked!), records epoch/validUntil,
//   restarts stream, and enqueues immediate full snapshot + unfinished-runs rescan.
// - degraded_sse: marks degraded fallback polling (<= 70s) without dropping auth.
func (e *Engine) UpdateSessionState(scopeID, state string, sessionEpoch int64, validUntil, reason string, needsFullSync bool) (ScopeRecord, error) {
	state = strings.TrimSpace(state)
	now := e.now()
	nowStr := now.Format(time.RFC3339)
	var updated ScopeRecord
	cancelWork := false
	shouldWake := false

	err := e.store.Update(func(st *StoreSnapshot) error {
		sc, ok := st.Scopes[scopeID]
		if !ok {
			return errors.New("delivery: scope not found")
		}
		if sc.AuthState == "revoked" {
			return errors.New("delivery: revoked scope cannot change session state")
		}
		if sessionEpoch > 0 && sc.SessionEpoch > 0 && sessionEpoch < sc.SessionEpoch {
			return ErrVersionMismatch
		}
		if sessionEpoch > sc.SessionEpoch {
			sc.SessionEpoch = sessionEpoch
		}
		switch state {
		case "expired":
			sc.AuthState = "expired"
			sc.Generation++
			sc.DegradedReason = firstNonEmpty(reason, "session_expired")
			if validUntil != "" {
				sc.SessionExpiresAt = validUntil
			}
			cancelWork = true
		case "degraded_sse":
			if sc.AuthState == "active" {
				sc.AuthState = "degraded_sse"
				sc.DegradedReason = firstNonEmpty(reason, "sse_disconnected_fallback_poll")
				sc.NextRetryAt = now.Add(DefaultDegradedFallback).Format(time.RFC3339)
			}
		case "active":
			sc.AuthState = "active"
			sc.DegradedReason = ""
			if validUntil != "" {
				sc.SessionExpiresAt = validUntil
			}
			cpKey := scopeID + "\x00project_sse"
			cp := st.Checkpoints[cpKey]
			cp.ScopeID = scopeID
			cp.Stream = "project_sse"
			if validUntil != "" {
				cp.ValidUntil = validUntil
			}
			if needsFullSync {
				cp.NeedsFullSync = true
			}
			cp.LastEventAt = nowStr
			st.Checkpoints[cpKey] = cp
			if !sc.ExplicitlyPaused {
				pKey := PendingKey(scopeID, "project", sc.Project)
				prev := st.Pending[pKey]
				st.Pending[pKey] = PendingItem{
					Key:          pKey,
					ScopeID:      scopeID,
					ObjectType:   "project",
					ObjectID:     sc.Project,
					DirtyVersion: prev.DirtyVersion + 1,
					DueAt:        nowStr,
					Reason:       firstNonEmpty(reason, "session_reconnected_full_rescan"),
				}
				shouldWake = true
			}
		default:
			return fmt.Errorf("delivery: unknown session state %q", state)
		}
		sc.UpdatedAt = nowStr
		st.Scopes[scopeID] = sc
		updated = sc
		return nil
	})
	if err != nil {
		return ScopeRecord{}, err
	}
	if cancelWork {
		e.cancelScopeInFlight(scopeID)
	}
	if shouldWake {
		e.notifyWake()
	}
	return updated, nil
}

// PauseScope or PauseTask persists an explicit pause that general reconnects cannot clear (B14).
func (e *Engine) PauseScope(scopeID, taskID, reason string) error {
	if reason == "" {
		reason = "user_paused"
	}
	err := e.store.Update(func(st *StoreSnapshot) error {
		sc, ok := st.Scopes[scopeID]
		if !ok {
			return errors.New("delivery: scope not found")
		}
		if taskID == "" {
			sc.ExplicitlyPaused = true
			sc.PausedReason = reason
			sc.Generation++
		} else {
			if sc.PausedTasks == nil {
				sc.PausedTasks = make(map[string]string)
			}
			sc.PausedTasks[taskID] = reason
		}
		sc.UpdatedAt = e.now().Format(time.RFC3339)
		st.Scopes[scopeID] = sc
		return nil
	})
	if err == nil && taskID == "" {
		e.cancelScopeInFlight(scopeID)
	}
	return err
}

// ResumeScope explicitly lifts a user pause after re-verification (never auto-resumes revoked scopes).
func (e *Engine) ResumeScope(scopeID, taskID string) error {
	nowStr := e.now().Format(time.RFC3339)
	err := e.store.Update(func(st *StoreSnapshot) error {
		sc, ok := st.Scopes[scopeID]
		if !ok {
			return errors.New("delivery: scope not found")
		}
		if sc.AuthState == "revoked" {
			return errors.New("delivery: revoked scope cannot be resumed")
		}
		if taskID == "" {
			sc.ExplicitlyPaused = false
			sc.PausedReason = ""
		} else if sc.PausedTasks != nil {
			delete(sc.PausedTasks, taskID)
		}
		sc.UpdatedAt = nowStr
		st.Scopes[scopeID] = sc
		pKey := PendingKey(scopeID, "project", sc.Project)
		prev := st.Pending[pKey]
		st.Pending[pKey] = PendingItem{
			Key:          pKey,
			ScopeID:      scopeID,
			ObjectType:   "project",
			ObjectID:     sc.Project,
			DirtyVersion: prev.DirtyVersion + 1,
			DueAt:        nowStr,
			Reason:       "explicit_resume_reverify",
		}
		return nil
	})
	if err == nil {
		e.notifyWake()
	}
	return err
}

// RevokeScope persists local revocation IMMEDIATELY (offline-safe, B12/BG03),
// invalidates generation, freezes in-flight serializers, and queues remote C06 sync.
func (e *Engine) RevokeScope(ctx context.Context, scopeID, remoteOpID, reason string) (remoteConfirmed bool, err error) {
	nowStr := e.now().Format(time.RFC3339)
	if reason == "" {
		reason = "member_revoked_local"
	}
	var updated ScopeRecord
	if err := e.store.Update(func(st *StoreSnapshot) error {
		sc, ok := st.Scopes[scopeID]
		if !ok {
			return errors.New("delivery: scope not found")
		}
		sc.AuthState = "revoked"
		sc.ExplicitlyPaused = true
		sc.PausedReason = reason
		sc.Generation++
		sc.PendingApproval = nil
		sc.PreviewPlans = nil
		sc.PendingApproval = nil
		sc.PendingApprovals = nil
		if remoteOpID != "" && sc.PendingRemoteRevokeOp == "" {
			sc.PendingRemoteRevokeOp = remoteOpID
		}
		sc.UpdatedAt = nowStr
		st.Scopes[scopeID] = sc
		updated = sc
		// Remove pending normal tasks; add high-priority revoke item.
		for k, item := range st.Pending {
			if item.ScopeID == scopeID && item.ObjectType != "revoke" {
				delete(st.Pending, k)
			}
		}
		if sc.PendingRemoteRevokeOp != "" {
			pKey := PendingKey(scopeID, "revoke", sc.ScopeID)
			prev := st.Pending[pKey]
			st.Pending[pKey] = PendingItem{
				Key:          pKey,
				ScopeID:      scopeID,
				ObjectType:   "revoke",
				ObjectID:     sc.ScopeID,
				DirtyVersion: prev.DirtyVersion + 1,
				DueAt:        nowStr,
				Reason:       "remote_revoke_sync:" + sc.PendingRemoteRevokeOp,
			}
		}
		return nil
	}); err != nil {
		return false, err
	}

	// P0-4: Freeze ONLY serializers and in-flight work belonging to this revoked scope (never project B!).
	e.cancelScopeInFlight(scopeID)

	if e.revokeSyncer != nil && updated.PendingRemoteRevokeOp != "" {
		ok, serr := e.revokeSyncer.SyncRevoke(ctx, updated)
		if serr == nil && ok {
			_ = e.store.Update(func(st *StoreSnapshot) error {
				if sc, exists := st.Scopes[scopeID]; exists {
					sc.PendingRemoteRevokeOp = ""
					st.Scopes[scopeID] = sc
				}
				delete(st.Pending, PendingKey(scopeID, "revoke", scopeID))
				return nil
			})
			return true, nil
		}
		return false, nil // Local revoke succeeded; remote remains pending_verify!
	}
	return updated.PendingRemoteRevokeOp == "", nil
}

// ApprovalSlotKey returns the unique per-(taskId, executionCycle) map key (P1-3).
func ApprovalSlotKey(taskID string, cycle int64) string {
	return strings.TrimSpace(taskID) + "\x00" + fmt.Sprint(cycle)
}

func syncPrimaryPendingApproval(sc *ScopeRecord) {
	if sc == nil {
		return
	}
	if len(sc.PendingApprovals) == 0 {
		return
	}
	keys := make([]string, 0, len(sc.PendingApprovals))
	for k := range sc.PendingApprovals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		pa := sc.PendingApprovals[k]
		if pa.Status == "pending" {
			cp := pa
			sc.PendingApproval = &cp
			return
		}
	}
	// If none are pending, keep the last deterministically sorted slot for compatibility.
	last := sc.PendingApprovals[keys[len(keys)-1]]
	cp := last
	sc.PendingApproval = &cp
}

// ApproveOutbound records explicit human confirmation bound to the matching PendingApproval fingerprint (P12-09a / P1-3).
func (e *Engine) ApproveOutbound(scopeID, approvalID, expectedFingerprint, actor string) (OutboundApprovalBinding, error) {
	nowStr := e.now().Format(time.RFC3339)
	var out OutboundApprovalBinding
	err := e.store.Update(func(st *StoreSnapshot) error {
		sc, ok := st.Scopes[scopeID]
		if !ok {
			return errors.New("delivery: no pending outbound approval")
		}
		if sc.AuthState == "revoked" {
			return errors.New("delivery: scope revoked")
		}
		var slotKey string
		var pa OutboundApprovalBinding
		found := false
		for k, cand := range sc.PendingApprovals {
			if cand.ApprovalID == approvalID {
				slotKey = k
				pa = cand
				found = true
				break
			}
		}
		if !found && sc.PendingApproval != nil && sc.PendingApproval.ApprovalID == approvalID {
			pa = *sc.PendingApproval
			slotKey = ApprovalSlotKey(pa.TaskID, pa.ExecutionCycle)
			found = true
		}
		if !found || pa.Status != "pending" {
			return errors.New("delivery: approval id mismatch or no longer pending")
		}
		if sc.PendingApprovals == nil {
			sc.PendingApprovals = make(map[string]OutboundApprovalBinding)
		}
		if expectedFingerprint != "" && pa.Fingerprint() != expectedFingerprint {
			pa.Status = "invalidated"
			sc.PendingApprovals[slotKey] = pa
			syncPrimaryPendingApproval(&sc)
			st.Scopes[scopeID] = sc
			return errors.New("delivery: outbound binding changed, re-confirmation required")
		}
		pa.Status = "approved"
		pa.DecidedAt = nowStr
		pa.DecidedBy = actor
		sc.PendingApprovals[slotKey] = pa
		syncPrimaryPendingApproval(&sc)
		sc.UpdatedAt = nowStr
		st.Scopes[scopeID] = sc
		out = pa
		// Enqueue task immediately to execute the confirmed outbound step.
		pKey := PendingKey(scopeID, "task", pa.TaskID)
		prev := st.Pending[pKey]
		st.Pending[pKey] = PendingItem{
			Key:          pKey,
			ScopeID:      scopeID,
			ObjectType:   "task",
			ObjectID:     pa.TaskID,
			DirtyVersion: prev.DirtyVersion + 1,
			DueAt:        nowStr,
			Reason:       "outbound_approved",
		}
		return nil
	})
	if err == nil {
		e.notifyWake()
	}
	return out, err
}

// RejectOutbound rejects the matching pending outbound step while preserving all local worktree artifacts (P12-09a / P1-3).
func (e *Engine) RejectOutbound(scopeID, approvalID, actor string) (OutboundApprovalBinding, error) {
	nowStr := e.now().Format(time.RFC3339)
	var out OutboundApprovalBinding
	err := e.store.Update(func(st *StoreSnapshot) error {
		sc, ok := st.Scopes[scopeID]
		if !ok {
			return errors.New("delivery: no pending outbound approval")
		}
		var slotKey string
		var pa OutboundApprovalBinding
		found := false
		for k, cand := range sc.PendingApprovals {
			if cand.ApprovalID == approvalID {
				slotKey = k
				pa = cand
				found = true
				break
			}
		}
		if !found && sc.PendingApproval != nil && sc.PendingApproval.ApprovalID == approvalID {
			pa = *sc.PendingApproval
			slotKey = ApprovalSlotKey(pa.TaskID, pa.ExecutionCycle)
			found = true
		}
		if !found {
			return errors.New("delivery: approval id mismatch")
		}
		if sc.PendingApprovals == nil {
			sc.PendingApprovals = make(map[string]OutboundApprovalBinding)
		}
		pa.Status = "rejected"
		pa.DecidedAt = nowStr
		pa.DecidedBy = actor
		sc.PendingApprovals[slotKey] = pa
		syncPrimaryPendingApproval(&sc)
		if sc.PausedTasks == nil {
			sc.PausedTasks = make(map[string]string)
		}
		sc.PausedTasks[pa.TaskID] = "outbound_rejected_local_kept"
		sc.UpdatedAt = nowStr
		st.Scopes[scopeID] = sc
		out = pa
		return nil
	})
	return out, err
}

// EventHint represents a normalized external event entering the Event Lane (ARC 2.3).
type EventHint struct {
	ScopeID         string `json:"scopeId"`
	Stream          string `json:"stream"`    // project_sse | gitea | manual | timer
	EventType       string `json:"eventType"` // sync.ready | sync.batch | gitea.changed | timed_gate | view.revoked | session.expired | takeover | sse_disconnected | reverify
	Cursor          string `json:"cursor,omitempty"`
	SnapshotVersion int64  `json:"snapshotVersion,omitempty"`
	TaskID          string `json:"taskId,omitempty"`
	GapDetected     bool   `json:"gapDetected,omitempty"`
	ValidUntil      string `json:"validUntil,omitempty"`
	DueAt           string `json:"dueAt,omitempty"` // optional RFC3339 timed gate threshold (B07)
	Async           bool   `json:"async,omitempty"` // when true, wake scheduler without blocking command stdin
	Reason          string `json:"reason,omitempty"`
}

// IngestEvent processes an event hint atomically (updating checkpoint + pending in one transaction, B09).
// Revocation/expiration/takeover preempts normal coalescing; empty gitea.changed increments dirtyVersion.
func (e *Engine) IngestEvent(hint EventHint) error {
	now := e.now()
	nowStr := now.Format(time.RFC3339)
	cancelWork := false
	shouldWake := false

	err := e.store.Update(func(st *StoreSnapshot) error {
		sc, ok := st.Scopes[hint.ScopeID]
		if !ok {
			return errors.New("delivery: unknown scope")
		}
		// Revocation / expiration / takeover takes immediate priority (B08 / B14).
		switch hint.EventType {
		case "view.revoked":
			sc.AuthState = "revoked"
			sc.Generation++
			sc.PendingApproval = nil
			sc.PreviewPlans = nil
		sc.PendingApproval = nil
		sc.PendingApprovals = nil
			sc.UpdatedAt = nowStr
			st.Scopes[hint.ScopeID] = sc
			for k, item := range st.Pending {
				if item.ScopeID == hint.ScopeID && item.ObjectType != "revoke" {
					delete(st.Pending, k)
				}
			}
			cancelWork = true
			return nil
		case "session.expired":
			sc.AuthState = "expired"
			sc.Generation++
			sc.DegradedReason = firstNonEmpty(hint.Reason, "session_expired")
			sc.UpdatedAt = nowStr
			st.Scopes[hint.ScopeID] = sc
			cancelWork = true
			return nil
		case "takeover":
			sc.Generation++
			if hint.TaskID != "" {
				if sc.PausedTasks == nil {
					sc.PausedTasks = make(map[string]string)
				}
				sc.PausedTasks[hint.TaskID] = "human_takeover"
			}
			sc.UpdatedAt = nowStr
			st.Scopes[hint.ScopeID] = sc
			cancelWork = true
			return nil
		case "sse_disconnected":
			// Degrade ONLY when independent auth remains active (B08).
			if sc.AuthState == "active" {
				sc.AuthState = "degraded_sse"
				sc.DegradedReason = firstNonEmpty(hint.Reason, "sse_disconnected_fallback_poll")
				sc.NextRetryAt = now.Add(DefaultDegradedFallback).Format(time.RFC3339)
				sc.UpdatedAt = nowStr
				st.Scopes[hint.ScopeID] = sc
			}
			return nil
		}

		if sc.AuthState == "revoked" || sc.AuthState == "expired" {
			return nil // Stale event after revoke/expiry must never re-activate scope.
		}

		// Atomic checkpoint + pending update (B09).
		cpKey := hint.ScopeID + "\x00" + firstNonEmpty(hint.Stream, "project_sse")
		cp := st.Checkpoints[cpKey]
		cp.ScopeID = hint.ScopeID
		cp.Stream = firstNonEmpty(hint.Stream, "project_sse")
		cp.LastEventAt = nowStr
		if hint.ValidUntil != "" {
			cp.ValidUntil = hint.ValidUntil
			sc.SessionExpiresAt = hint.ValidUntil
		}
		if hint.GapDetected {
			cp.NeedsFullSync = true
		} else if hint.SnapshotVersion > 0 {
			if hint.SnapshotVersion < cp.SnapshotVersion {
				// Out-of-order / stale snapshot never overwrites newer state (B09).
				return nil
			}
			cp.SnapshotVersion = hint.SnapshotVersion
			if hint.Cursor != "" {
				cp.Cursor = hint.Cursor
			}
			cp.NeedsFullSync = false
		}
		if hint.EventType == "sync.ready" && sc.AuthState == "degraded_sse" {
			sc.AuthState = "active"
			sc.DegradedReason = ""
			sc.NextRetryAt = ""
		}
		st.Checkpoints[cpKey] = cp

		dueAtStr := nowStr
		futureDue := false
		if strings.TrimSpace(hint.DueAt) != "" {
			if parsed, perr := time.Parse(time.RFC3339, strings.TrimSpace(hint.DueAt)); perr == nil && parsed.After(now) {
				dueAtStr = parsed.UTC().Format(time.RFC3339)
				futureDue = true
				sc.NextRetryAt = dueAtStr
			}
		}
		st.Scopes[hint.ScopeID] = sc

		objType, objID := "project", sc.Project
		if hint.TaskID != "" {
			objType, objID = "task", hint.TaskID
		}
		pKey := PendingKey(hint.ScopeID, objType, objID)
		prev := st.Pending[pKey]
		st.Pending[pKey] = PendingItem{
			Key:          pKey,
			ScopeID:      hint.ScopeID,
			ObjectType:   objType,
			ObjectID:     objID,
			DirtyVersion: prev.DirtyVersion + 1,
			DueAt:        dueAtStr,
			Attempt:      prev.Attempt,
			Reason:       firstNonEmpty(hint.Reason, hint.EventType),
		}
		shouldWake = !futureDue
		return nil
	})
	if err == nil {
		if cancelWork {
			e.cancelScopeInFlight(hint.ScopeID)
		}
		if shouldWake {
			e.notifyWake()
		}
	}
	return err
}

// ReverifyScope marks a scope or task dirty without passing arbitrary prompts, commands, or file paths (ARC 2.6).
func (e *Engine) ReverifyScope(scopeID, taskID, reason string) error {
	return e.IngestEvent(EventHint{
		ScopeID:   scopeID,
		Stream:    "manual",
		EventType: "reverify",
		TaskID:    taskID,
		Reason:    firstNonEmpty(reason, "manual_reverify"),
	})
}

// StepOnce runs one deterministic fair scheduling round across pending items
// (prioritizing pending revocations first, then round-robin across projects, B09/B10/B16).
// Returns the number of items processed.
func (e *Engine) StepOnce(ctx context.Context) int {
	snap := e.store.Snapshot()
	if snap.ExplicitStopAll {
		return 0
	}
	now := e.now()

	// 1. Process pending remote revocations FIRST before any normal work (B08 / ARC 2.4).
	processed := 0
	for _, item := range snap.Pending {
		if item.ObjectType != "revoke" {
			continue
		}
		sc, ok := snap.Scopes[item.ScopeID]
		if !ok || e.revokeSyncer == nil || sc.PendingRemoteRevokeOp == "" {
			continue
		}
		if confirmed, err := e.revokeSyncer.SyncRevoke(ctx, sc); err == nil && confirmed {
			_ = e.store.Update(func(st *StoreSnapshot) error {
				if cur, exists := st.Scopes[item.ScopeID]; exists {
					cur.PendingRemoteRevokeOp = ""
					st.Scopes[item.ScopeID] = cur
				}
				if curP, exists := st.Pending[item.Key]; exists && curP.DirtyVersion == item.DirtyVersion {
					delete(st.Pending, item.Key)
				}
				return nil
			})
			processed++
		}
	}

	if e.executor == nil {
		return processed
	}

	// 2. Collect eligible non-revoke pending items grouped by scope for fair round-robin.
	byScope := make(map[string][]PendingItem)
	var scopeIDs []string
	for _, item := range snap.Pending {
		if item.ObjectType == "revoke" {
			continue
		}
		if item.BackoffUntil != "" {
			if bo, err := time.Parse(time.RFC3339, item.BackoffUntil); err == nil && bo.After(now) {
				continue
			}
		}
		if item.DueAt != "" {
			if due, err := time.Parse(time.RFC3339, item.DueAt); err == nil && due.After(now) {
				continue
			}
		}
		sc, ok := snap.Scopes[item.ScopeID]
		if !ok || sc.AuthState == "revoked" || sc.AuthState == "expired" || sc.ExplicitlyPaused {
			continue
		}
		if item.ObjectType == "task" && sc.PausedTasks[item.ObjectID] != "" {
			continue
		}
		if _, seen := byScope[item.ScopeID]; !seen {
			scopeIDs = append(scopeIDs, item.ScopeID)
		}
		byScope[item.ScopeID] = append(byScope[item.ScopeID], item)
	}
	sort.Slice(scopeIDs, func(i, j int) bool {
		pi := snap.Scopes[scopeIDs[i]].Priority
		pj := snap.Scopes[scopeIDs[j]].Priority
		if pi != pj {
			return pi > pj // Higher priority first, then fair round-robin
		}
		return scopeIDs[i] < scopeIDs[j]
	})
	if len(scopeIDs) == 0 {
		return processed
	}

	// Rotate start index for round-robin fairness across equal-priority projects (B16).
	e.mu.Lock()
	startIdx := e.rrCursor % len(scopeIDs)
	e.rrCursor = (e.rrCursor + 1) % len(scopeIDs)
	e.mu.Unlock()

	for offset := 0; offset < len(scopeIDs); offset++ {
		sid := scopeIDs[(startIdx+offset)%len(scopeIDs)]
		items := byScope[sid]
		sort.Slice(items, func(i, j int) bool { return items[i].Key < items[j].Key })
		for _, item := range items {
			if e.dispatchPendingItem(ctx, snap.Scopes[sid], item, false) {
				processed++
				break // At most one item per scope per round to preserve fairness.
			}
		}
	}
	return processed
}

// stepOnceAsync launches ready items concurrently across independent projects (up to maxSlots)
// so a long test or model call in Project A NEVER blocks Project B or session expiry timers (B10/B16).
func (e *Engine) stepOnceAsync(ctx context.Context) int {
	if e.executor == nil {
		return 0
	}
	now := e.now()
	snap := e.store.Snapshot()
	if snap.ExplicitStopAll {
		return 0
	}
	byScope := make(map[string][]PendingItem)
	var scopeIDs []string
	for _, item := range snap.Pending {
		if item.DueAt != "" {
			if due, err := time.Parse(time.RFC3339, item.DueAt); err == nil && due.After(now) {
				continue
			}
		}
		if item.BackoffUntil != "" {
			if bo, err := time.Parse(time.RFC3339, item.BackoffUntil); err == nil && bo.After(now) {
				continue
			}
		}
		sc, ok := snap.Scopes[item.ScopeID]
		if !ok || sc.AuthState == "revoked" || sc.AuthState == "expired" || sc.ExplicitlyPaused {
			continue
		}
		if item.ObjectType == "task" && sc.PausedTasks[item.ObjectID] != "" {
			continue
		}
		if _, seen := byScope[item.ScopeID]; !seen {
			scopeIDs = append(scopeIDs, item.ScopeID)
		}
		byScope[item.ScopeID] = append(byScope[item.ScopeID], item)
	}
	sort.Slice(scopeIDs, func(i, j int) bool {
		pi := snap.Scopes[scopeIDs[i]].Priority
		pj := snap.Scopes[scopeIDs[j]].Priority
		if pi != pj {
			return pi > pj
		}
		return scopeIDs[i] < scopeIDs[j]
	})
	if len(scopeIDs) == 0 {
		return 0
	}
	e.mu.Lock()
	startIdx := e.rrCursor % len(scopeIDs)
	e.rrCursor = (e.rrCursor + 1) % len(scopeIDs)
	e.mu.Unlock()

	dispatched := 0
	for offset := 0; offset < len(scopeIDs); offset++ {
		sid := scopeIDs[(startIdx+offset)%len(scopeIDs)]
		items := byScope[sid]
		sort.Slice(items, func(i, j int) bool { return items[i].Key < items[j].Key })
		for _, item := range items {
			if e.dispatchPendingItem(ctx, snap.Scopes[sid], item, true) {
				dispatched++
				break
			}
		}
	}
	return dispatched
}

func (e *Engine) dispatchPendingItem(ctx context.Context, sc ScopeRecord, item PendingItem, async bool) bool {
	e.mu.Lock()
	if e.systemSuspended || (e.centerOffline && sc.DependsOnGroup) {
		e.mu.Unlock()
		return false
	}
	if e.activeSlots >= e.maxSlots {
		e.mu.Unlock()
		return false
	}
	grantKey := firstNonEmpty(sc.GrantRef, sc.ScopeID)
	if e.grantBusy[grantKey] {
		e.mu.Unlock()
		return false
	}
	inFg := e.isScopeInForegroundLocked(sc.ScopeID, e.now())
	locked := e.screenLocked
	e.activeSlots++
	e.grantBusy[grantKey] = true
	stepCtx, stepCancel := context.WithCancel(ctx)
	e.cancelSeq++
	cid := e.cancelSeq
	if e.scopeCancels[sc.ScopeID] == nil {
		e.scopeCancels[sc.ScopeID] = make(map[uint64]context.CancelFunc)
	}
	e.scopeCancels[sc.ScopeID][cid] = stepCancel
	e.mu.Unlock()

	run := func() {
		defer func() {
			stepCancel()
			e.mu.Lock()
			if m, ok := e.scopeCancels[sc.ScopeID]; ok {
				delete(m, cid)
				if len(m) == 0 {
					delete(e.scopeCancels, sc.ScopeID)
				}
			}
			e.activeSlots--
			delete(e.grantBusy, grantKey)
			e.mu.Unlock()
			if async {
				e.notifyWake()
			}
		}()
		e.executePendingItem(stepCtx, sc, item, inFg, locked)
	}
	if async {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			run()
		}()
		return true
	}
	run()
	return true
}

func (e *Engine) applyOutcomeToStoreLocked(st *StoreSnapshot, curScope *ScopeRecord, defaultTaskID string, outcome TaskStepOutcome, nowStr string) {
	tid := firstNonEmpty(outcome.TaskID, defaultTaskID)
	if outcome.ObservePlan != nil {
		if curScope.PreviewPlans == nil {
			curScope.PreviewPlans = make(map[string]ObservePlan)
		}
		curScope.PreviewPlans[outcome.ObservePlan.TaskID] = *outcome.ObservePlan
	}
	if outcome.NeedsApproval != nil {
		pa := *outcome.NeedsApproval
		pa.Status = "pending"
		if curScope.PendingApprovals == nil {
			curScope.PendingApprovals = make(map[string]OutboundApprovalBinding)
		}
		curScope.PendingApprovals[ApprovalSlotKey(pa.TaskID, pa.ExecutionCycle)] = pa
		syncPrimaryPendingApproval(curScope)
		e.emitNotification(*curScope, pa.TaskID, "approval_required", "需要确认对外交付："+pa.Target)
	}
	if outcome.ApprovedReceipt != nil {
		st.Recap.RecordApprovedTask(*outcome.ApprovedReceipt)
		e.emitNotification(*curScope, outcome.ApprovedReceipt.TaskID, "delivered", "任务已完成验收")
	}
	if outcome.PullRequestEvent != nil {
		st.Recap.RecordPullRequest(*outcome.PullRequestEvent)
		curScope.LastPRNumber = outcome.PullRequestEvent.PRNumber
		curScope.LastPRHeadSHA = outcome.PullRequestEvent.HeadSHA
	}
	if outcome.BillingEvent != nil {
		st.Recap.RecordBilling(*outcome.BillingEvent)
	}
	if outcome.State == "Paused" && (outcome.BlockedReason == "session_unavailable" || outcome.BlockedReason == "token_invalid") {
		curScope.DegradedReason = outcome.BlockedReason
	}
	if tid != "" && outcome.State != "" {
		st.RunIndex[curScope.ScopeID+"\x00"+tid] = RunIndexRecord{
			ScopeID:          curScope.ScopeID,
			TaskID:           tid,
			Cycle:            outcome.ExecutionCycle,
			ExecutionID:      outcome.ExecutionID,
			ExecutionVersion: outcome.ExecutionVersion,
			LeaseGeneration:  outcome.LeaseGeneration,
			DeviceID:         curScope.DeviceID,
			LocalState:       outcome.State,
			BlockedReason:    outcome.BlockedReason,
			PendingOpType:    outcome.PendingOpType,
			LastVerifiedAt:   nowStr,
		}
	}
}

func (e *Engine) executePendingItem(stepCtx context.Context, sc ScopeRecord, item PendingItem, inFg, locked bool) {
	taskID := sc.Task
	if item.ObjectType == "task" {
		taskID = item.ObjectID
	}
	var approved *OutboundApprovalBinding
	for _, cand := range sc.PendingApprovals {
		if (cand.Status == "approved" || cand.Status == "rejected") && (taskID == "" || cand.TaskID == taskID) {
			cp := cand
			approved = &cp
			break
		}
	}
	if approved == nil && sc.PendingApproval != nil && (sc.PendingApproval.Status == "approved" || sc.PendingApproval.Status == "rejected") && (taskID == "" || sc.PendingApproval.TaskID == "" || sc.PendingApproval.TaskID == taskID) {
		cp := *sc.PendingApproval
		approved = &cp
	}

	var ser *ExecutionSerializer
	if idx, ok := e.store.Snapshot().RunIndex[sc.ScopeID+"\x00"+taskID]; ok && idx.ExecutionID != "" {
		ser = e.SerializerForScope(sc.ScopeID, ExecutionLeaseState{
			ExecutionID:      idx.ExecutionID,
			ExecutionCycle:   idx.Cycle,
			ExecutionVersion: idx.ExecutionVersion,
			LeaseGeneration:  idx.LeaseGeneration,
		})
	}

	outcome, err := e.executor.StepTask(stepCtx, TaskStepRequest{
		Scope:            sc,
		TaskID:           taskID,
		DirtyVersion:     item.DirtyVersion,
		InForeground:     inFg,
		ScreenLocked:     locked,
		SystemSuspended:  false,
		TriggerReason:    item.Reason,
		ApprovedOutbound: approved,
		Serializer:       ser,
		LiveStateFn:      e.LiveRuntimeState,
	})
	now := e.now()
	nowStr := now.Format(time.RFC3339)

	uerr := e.store.Update(func(st *StoreSnapshot) error {
		curScope, exists := st.Scopes[sc.ScopeID]
		if !exists {
			return nil
		}
		// P1-3: Re-verify generation, grantVersion, revocation, and pause BEFORE writing back
		// async step outcomes. Stale/revoked callbacks preserve ONLY durable billing/audit facts
		// and NEVER overwrite business state, approvals, PRs, or re-queue work!
		if curScope.Generation != sc.Generation || curScope.GrantVersion != sc.GrantVersion ||
			curScope.AuthState == "revoked" || curScope.ExplicitlyPaused {
			if outcome.BillingEvent != nil {
				st.Recap.RecordBilling(*outcome.BillingEvent)
			}
			for _, extra := range outcome.ExtraOutcomes {
				if extra.BillingEvent != nil {
					st.Recap.RecordBilling(*extra.BillingEvent)
				}
			}
			if curScope.AuthState == "revoked" {
				delete(st.Pending, item.Key)
			}
			return nil
		}
		curScope.LastVerifiedAt = nowStr

		// ALWAYS persist billing & sibling task outcomes even when a step errors (B10/B15/P12-11a).
		for _, extra := range outcome.ExtraOutcomes {
			e.applyOutcomeToStoreLocked(st, &curScope, extra.TaskID, extra, nowStr)
		}
		if err != nil {
			if outcome.BillingEvent != nil {
				st.Recap.RecordBilling(*outcome.BillingEvent)
			}
			// Per-task exponential backoff: project A failing never blocks project B (B16).
			curP, pExists := st.Pending[item.Key]
			if !pExists {
				curP = item
			}
			curP.Attempt++
			curP.LastError = err.Error()
			backoff := computeBackoff(curP.Attempt)
			curP.BackoffUntil = now.Add(backoff).Format(time.RFC3339)
			curScope.NextRetryAt = curP.BackoffUntil
			if curP.Attempt >= MaxConsecutiveFailures {
				if curScope.PausedTasks == nil {
					curScope.PausedTasks = make(map[string]string)
				}
				curScope.PausedTasks[firstNonEmpty(taskID, item.ObjectID)] = "consecutive_failures:" + err.Error()
				delete(st.Pending, item.Key)
				e.emitNotification(curScope, taskID, "persistent_failure", "连续失败已暂停："+err.Error())
			} else {
				st.Pending[item.Key] = curP
			}
			st.Scopes[sc.ScopeID] = curScope
			return nil
		}

		e.applyOutcomeToStoreLocked(st, &curScope, taskID, outcome, nowStr)

		// Clear pending ONLY if dirtyVersion did NOT change while we ran (ARC 2.4 step 5 / B09).
		curP, pExists := st.Pending[item.Key]
		if pExists && curP.DirtyVersion == item.DirtyVersion {
			if outcome.ContinueLocal {
				curP.Attempt = 0
				curP.BackoffUntil = ""
				curP.DueAt = nowStr
				curP.Reason = "continue_local"
				st.Pending[item.Key] = curP
				e.notifyWake()
			} else if outcome.WaitingExternal {
				// Release worker slot; re-check on event or bounded wait timer (60s + jitter).
				wait := outcome.RetryAfter
				if wait <= 0 {
					wait = DefaultWaitRecheck + time.Duration(rand.Int64N(int64(DefaultWaitJitter)))
				}
				curP.Attempt = 0
				curP.BackoffUntil = ""
				curP.DueAt = now.Add(wait).Format(time.RFC3339)
				curP.Reason = "external_wait_recheck"
				curScope.NextRetryAt = curP.DueAt
				st.Pending[item.Key] = curP
			} else {
				delete(st.Pending, item.Key)
			}
		}
		st.Scopes[sc.ScopeID] = curScope
		return nil
	})
	if uerr != nil {
		e.mu.Lock()
		e.lastStoreErr = uerr.Error()
		e.mu.Unlock()
	}
}

func computeBackoff(attempt int) time.Duration {
	if attempt <= 1 {
		return MinBackoff
	}
	d := MinBackoff << min(attempt-1, 6)
	if d > MaxBackoff {
		d = MaxBackoff
	}
	return d
}

func (e *Engine) emitNotification(sc ScopeRecord, taskID, kind, summary string) {
	key := sc.ScopeID + "\x00" + taskID + "\x00" + kind
	e.mu.Lock()
	ev := e.notifications[key]
	ev.Key = key
	ev.ScopeID = sc.ScopeID
	ev.ProjectID = sc.Project
	ev.TaskID = taskID
	ev.Kind = kind
	ev.Summary = summary
	ev.Count++
	ev.At = e.now().Format(time.RFC3339)
	// BG03: lock screen notification reveals ONLY project event count, never sensitive titles or paths.
	ev.LockScreenMsg = fmt.Sprintf("项目 %s 有 %d 条待处理事件", displayProjectName(sc.ProjectName, sc.Project), ev.Count)
	e.notifications[key] = ev
	cb := e.onNotify
	e.mu.Unlock()
	if cb != nil {
		cb(ev)
	}
}

func (e *Engine) maintenanceLoop(ctx context.Context) {
	tickPeriod := min(time.Second, e.recheckInterval)
	if tickPeriod <= 0 {
		tickPeriod = time.Second
	}
	ticker := time.NewTicker(tickPeriod)
	defer ticker.Stop()
	drain := func() {
		// Launch ready independent projects concurrently (up to maxSlots) without
		// blocking the maintenance loop on any single project's model/test call (B10/B16).
		if ctx.Err() != nil {
			return
		}
		_ = e.stepOnceAsync(ctx)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.wakeCh:
			drain()
		case <-ticker.C:
			// Enforce session expiry, degraded fallback polling <= 70s (B08), timed gates (B07),
			// and authorized away periodic background rechecks without UI events.
			now := e.now()
			snap := e.store.Snapshot()
			for sid, sc := range snap.Scopes {
				if sc.AuthState == "revoked" || sc.AuthState == "expired" || sc.ExplicitlyPaused {
					continue
				}
				if sc.SessionExpiresAt != "" {
					if exp, err := time.Parse(time.RFC3339, sc.SessionExpiresAt); err == nil && !now.Before(exp) {
						_, _ = e.UpdateSessionState(sid, "expired", sc.SessionEpoch+1, sc.SessionExpiresAt, "session_ttl_expired", false)
						continue
					}
				}
				if sc.AuthState == "degraded_sse" && sc.NextRetryAt != "" {
					if due, err := time.Parse(time.RFC3339, sc.NextRetryAt); err == nil && !now.Before(due) {
						if err := e.IngestEvent(EventHint{
							ScopeID:   sid,
							Stream:    "fallback_poll",
							EventType: "reverify",
							Reason:    "degraded_sse_fallback_poll",
							Async:     true,
						}); err == nil {
							if uerr := e.store.Update(func(st *StoreSnapshot) error {
								if cur, ok := st.Scopes[sid]; ok {
									cur.NextRetryAt = now.Add(DefaultDegradedFallback).Format(time.RFC3339)
									st.Scopes[sid] = cur
								}
								return nil
							}); uerr != nil {
								e.mu.Lock()
								e.lastStoreErr = uerr.Error()
								e.mu.Unlock()
							}
						}
					}
					continue
				}
				// Autonomous periodic background recheck for authorized scopes even when UI is gone.
				if sc.AuthState == "active" && sc.LeavePolicy != LeavePauseOnLeave && sc.DegradedReason != "session_unavailable" && sc.DegradedReason != "token_invalid" {
					e.mu.Lock()
					inFg := e.isScopeInForegroundLocked(sid, now)
					e.mu.Unlock()
					if !inFg {
						due := sc.LastVerifiedAt == ""
						if !due {
							if last, err := time.Parse(time.RFC3339, sc.LastVerifiedAt); err == nil && now.Sub(last) >= e.recheckInterval {
								due = true
							}
						}
						if due {
							hasPending := false
							for _, p := range snap.Pending {
								if p.ScopeID == sid {
									hasPending = true
									break
								}
							}
							if !hasPending {
								_ = e.IngestEvent(EventHint{
									ScopeID:   sid,
									Stream:    "background_recheck",
									EventType: "reverify",
									TaskID:    sc.Task,
									Reason:    "authorized_periodic_recheck",
									Async:     true,
								})
							}
						}
					}
				}
			}
			drain()
		}
	}
}

// StatusSnapshot returns the single consistent BG03 status snapshot for userFilter.
// P0-5: empty userFilter returns health-only host status (ZERO cross-account scope/notification leak).
func (e *Engine) StatusSnapshot(userFilter string) EngineStatusSnapshot {
	return e.StatusSnapshotForIdentity("", userFilter)
}

// StatusSnapshotForIdentity filters scopes and notifications strictly by panel (if provided) and user.
// Empty userFilter returns health-only status; revoked scopes strip worktree/model/PR details.
func (e *Engine) StatusSnapshotForIdentity(panelFilter, userFilter string) EngineStatusSnapshot {
	snap := e.store.Snapshot()
	now := e.now()
	panelFilter = strings.TrimSpace(panelFilter)
	userFilter = strings.TrimSpace(userFilter)
	e.mu.Lock()
	out := EngineStatusSnapshot{
		Running:         e.running,
		ExplicitStopAll: snap.ExplicitStopAll,
		Generation:      e.generation,
		ScreenLocked:    e.screenLocked,
		SystemSuspended: e.systemSuspended,
		CenterOffline:   e.centerOffline,
		ActiveSlots:     e.activeSlots,
		MaxSlots:        e.maxSlots,
	}
	if userFilter == "" {
		e.mu.Unlock()
		return out
	}
	fgSnapshot := make(map[string]bool)
	for sid := range snap.Scopes {
		fgSnapshot[sid] = e.isScopeInForegroundLocked(sid, now)
	}
	for _, ev := range e.notifications {
		if sc, ok := snap.Scopes[ev.ScopeID]; ok && sc.User == userFilter && (panelFilter == "" || sc.Panel == panelFilter) && sc.AuthState != "revoked" {
			out.Notifications = append(out.Notifications, ev)
		}
	}
	e.mu.Unlock()

	for _, sc := range snap.Scopes {
		if sc.User != userFilter || (panelFilter != "" && sc.Panel != panelFilter) {
			continue
		}
		v := ScopeStatusView{
			ScopeID:           sc.ScopeID,
			Panel:             sc.Panel,
			User:              sc.User,
			Project:           sc.Project,
			ProjectName:       displayProjectName(sc.ProjectName, sc.Project),
			DeviceID:          sc.DeviceID,
			PilotMode:         sc.PilotMode,
			LeavePolicy:       sc.LeavePolicy,
			AllowOnLockScreen: sc.AllowOnLockScreen,
			AuthState:         sc.AuthState,
			Generation:        sc.Generation,
			GrantVersion:      sc.GrantVersion,
			ExplicitlyPaused:  sc.ExplicitlyPaused,
			PausedReason:      sc.PausedReason,
			InForeground:      fgSnapshot[sc.ScopeID],
			DegradedReason:    sc.DegradedReason,
			LastVerifiedAt:    sc.LastVerifiedAt,
			NextRetryAt:       sc.NextRetryAt,
			GrantExpiresAt:    sc.GrantExpiresAt,
			PendingRevokeSync: sc.PendingRemoteRevokeOp != "",
		}
		// BG03 & P0-5: hide ALL sensitive fields (worktree, model recipient, PR, runs, approvals) after revocation.
		if sc.AuthState != "revoked" {
			v.ModelRecipient = sc.ModelRecipient
			v.WorktreePath = sc.WorktreePath
			v.LastPRNumber = sc.LastPRNumber
			v.LastPRHeadSHA = sc.LastPRHeadSHA
			if len(sc.PendingApprovals) > 0 {
				keys := make([]string, 0, len(sc.PendingApprovals))
				for k := range sc.PendingApprovals {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					pa := sc.PendingApprovals[k]
					if pa.Status == "pending" {
						v.PendingApprovals = append(v.PendingApprovals, pa)
					}
				}
				if len(v.PendingApprovals) > 0 {
					cp := v.PendingApprovals[0]
					v.PendingApproval = &cp
				}
			} else if sc.PendingApproval != nil && sc.PendingApproval.Status == "pending" {
				pa := *sc.PendingApproval
				v.PendingApproval = &pa
				v.PendingApprovals = []OutboundApprovalBinding{pa}
			}
			for _, plan := range sc.PreviewPlans {
				v.PreviewPlans = append(v.PreviewPlans, plan)
			}
			sort.Slice(v.PreviewPlans, func(i, j int) bool { return v.PreviewPlans[i].TaskID < v.PreviewPlans[j].TaskID })
			for _, run := range snap.RunIndex {
				if run.ScopeID == sc.ScopeID {
					v.Runs = append(v.Runs, run)
					if run.LocalState != "Completed" && run.LocalState != "Paused" {
						v.ActiveTasks++
					}
				}
			}
		}
		for _, p := range snap.Pending {
			if p.ScopeID == sc.ScopeID {
				v.PendingCount++
			}
		}
		out.Scopes = append(out.Scopes, v)
	}
	sort.Slice(out.Scopes, func(i, j int) bool { return out.Scopes[i].ScopeID < out.Scopes[j].ScopeID })
	sort.Slice(out.Notifications, func(i, j int) bool { return out.Notifications[i].Key < out.Notifications[j].Key })
	return out
}

// HandleCommand processes an ARC 2.6 / stdio-v1 control command with strict idempotency,
// generation & grantVersion validation, and exact 5-status protocol semantics.
func (e *Engine) HandleCommand(ctx context.Context, cmd Command) Result {
	if err := ValidateCommand(cmd); err != nil {
		return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
	}
	hash := CommandHash(cmd)

	// 1. Check durable commandId idempotency ledger (ARC 2.6).
	snap := e.store.Snapshot()
	if prev, exists := snap.Controls[cmd.CommandID]; exists {
		if prev.PayloadHash != hash {
			return EncodeResult(cmd.CommandID, StatusConflict, map[string]string{"error": ErrCommandConflict.Error()})
		}
		if prev.Result != nil {
			return *prev.Result
		}
	}

	// 2. Enforce active generation (except explicit stop/status if needed — Echo checks exact match).
	activeGen := e.Generation()
	if cmd.ExpectedGeneration != activeGen {
		return EncodeResult(cmd.CommandID, StatusConflict, map[string]any{
			"error":            ErrStaleGeneration.Error(),
			"activeGeneration": activeGen,
		})
	}

	// 3. For scope-bound mutating commands, check expectedGrantVersion when scope exists.
	if sc, ok := snap.Scopes[cmd.ScopeRef]; ok && cmd.ExpectedGrantVersion > 0 && sc.GrantVersion != cmd.ExpectedGrantVersion {
		switch cmd.Action {
		case "pause", "revoke", "resume", "set_mode", "approve_outbound", "reject_outbound":
			return EncodeResult(cmd.CommandID, StatusConflict, map[string]any{
				"error":               ErrVersionMismatch.Error(),
				"currentGrantVersion": sc.GrantVersion,
			})
		}
	}

	res := e.dispatchAction(ctx, cmd)

	// Persist command result into durable Controls ledger for idempotent replay.
	if uerr := e.store.Update(func(st *StoreSnapshot) error {
		nowStr := e.now().Format(time.RFC3339)
		cpRes := res
		st.Controls[cmd.CommandID] = ControlRecord{
			CommandID:    cmd.CommandID,
			ScopeID:      cmd.ScopeRef,
			GrantVersion: cmd.ExpectedGrantVersion,
			Intent:       cmd.Action,
			Status:       res.Status,
			PayloadHash:  hash,
			Result:       &cpRes,
			CreatedAt:    nowStr,
			UpdatedAt:    nowStr,
		}
		return nil
	}); uerr != nil {
		e.mu.Lock()
		e.lastStoreErr = uerr.Error()
		e.mu.Unlock()
		if cmd.Action != "status" && cmd.Action != "away_recap" {
			return EncodeResult(cmd.CommandID, StatusPendingVerify, map[string]any{
				"error": "control_ledger_persist_failed: " + uerr.Error(),
			})
		}
	}
	return res
}

func (e *Engine) dispatchAction(ctx context.Context, cmd Command) Result {
	switch cmd.Action {
	case "reconcile_done":
		snap := e.store.Snapshot()
		running := e.IsRunning()
		if running {
			e.notifyWake()
		}
		return EncodeResult(cmd.CommandID, StatusConfirmed, map[string]any{
			"reconciled":      true,
			"running":         running,
			"explicitStopAll": snap.ExplicitStopAll,
		})

	case "status":
		var req struct {
			Panel string `json:"panel"`
			User  string `json:"user"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		return EncodeResult(cmd.CommandID, StatusConfirmed, e.StatusSnapshotForIdentity(req.Panel, req.User))

	case "register_grant":
		var sc ScopeRecord
		if err := json.Unmarshal(cmd.Payload, &sc); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		if sc.ScopeID == "" && cmd.ScopeRef != "global" {
			sc.ScopeID = cmd.ScopeRef
		}
		saved, err := e.RegisterScope(sc)
		if err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		return EncodeResult(cmd.CommandID, StatusConfirmed, saved)

	case "set_mode":
		var req struct {
			Mode           PilotMode `json:"mode"`
			HumanConfirmed bool      `json:"humanConfirmed"`
		}
		if err := json.Unmarshal(cmd.Payload, &req); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		updated, err := e.SetPilotMode(cmd.ScopeRef, req.Mode, req.HumanConfirmed)
		if err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		return EncodeResult(cmd.CommandID, StatusConfirmed, updated)

	case "foreground_changed":
		var req struct {
			WindowID     string      `json:"windowId"`
			User         string      `json:"user"`
			InForeground bool        `json:"inForeground"`
			LeaseSeconds int         `json:"leaseSeconds"`
			Reason       LeaveReason `json:"reason"`
		}
		if err := json.Unmarshal(cmd.Payload, &req); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		if err := e.OnForegroundChanged(ctx, req.WindowID, req.User, cmd.ScopeRef, req.InForeground, time.Duration(req.LeaseSeconds)*time.Second, req.Reason); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		return EncodeResult(cmd.CommandID, StatusAccepted, map[string]any{"inForeground": req.InForeground})

	case "pause":
		var req struct {
			TaskID string `json:"taskId"`
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		if err := e.PauseScope(cmd.ScopeRef, req.TaskID, req.Reason); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		return EncodeResult(cmd.CommandID, StatusConfirmed, map[string]any{"paused": true})

	case "resume":
		var req struct {
			TaskID string `json:"taskId"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		if err := e.ResumeScope(cmd.ScopeRef, req.TaskID); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		return EncodeResult(cmd.CommandID, StatusAccepted, map[string]any{"resumed": true})

	case "revoke":
		var req struct {
			RemoteOperationID string `json:"remoteOperationId"`
			Reason            string `json:"reason"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		confirmed, err := e.RevokeScope(ctx, cmd.ScopeRef, req.RemoteOperationID, req.Reason)
		if err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		if confirmed {
			return EncodeResult(cmd.CommandID, StatusConfirmed, map[string]any{"revoked": true, "remoteConfirmed": true})
		}
		return EncodeResult(cmd.CommandID, StatusPendingVerify, map[string]any{"revoked": true, "remoteConfirmed": false})

	case "reverify":
		var req struct {
			TaskID string `json:"taskId"`
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		if err := e.ReverifyScope(cmd.ScopeRef, req.TaskID, req.Reason); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		processed := e.StepOnce(ctx)
		return EncodeResult(cmd.CommandID, StatusAccepted, map[string]any{"queued": true, "processed": processed})

	case "approve_outbound":
		var req struct {
			ApprovalID          string `json:"approvalId"`
			ExpectedFingerprint string `json:"expectedFingerprint"`
			Actor               string `json:"actor"`
		}
		if err := json.Unmarshal(cmd.Payload, &req); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		pa, err := e.ApproveOutbound(cmd.ScopeRef, req.ApprovalID, req.ExpectedFingerprint, req.Actor)
		if err != nil {
			return EncodeResult(cmd.CommandID, StatusConflict, map[string]string{"error": err.Error()})
		}
		return EncodeResult(cmd.CommandID, StatusConfirmed, pa)

	case "reject_outbound":
		var req struct {
			ApprovalID string `json:"approvalId"`
			Actor      string `json:"actor"`
		}
		if err := json.Unmarshal(cmd.Payload, &req); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		pa, err := e.RejectOutbound(cmd.ScopeRef, req.ApprovalID, req.Actor)
		if err != nil {
			return EncodeResult(cmd.CommandID, StatusConflict, map[string]string{"error": err.Error()})
		}
		return EncodeResult(cmd.CommandID, StatusConfirmed, pa)

	case "lock_screen":
		var req struct {
			Locked bool `json:"locked"`
		}
		if err := json.Unmarshal(cmd.Payload, &req); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		e.SetLockScreen(req.Locked)
		return EncodeResult(cmd.CommandID, StatusConfirmed, map[string]any{"locked": req.Locked})

	case "center_state":
		var req struct {
			Offline bool `json:"offline"`
		}
		if err := json.Unmarshal(cmd.Payload, &req); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		e.SetCenterOffline(req.Offline)
		return EncodeResult(cmd.CommandID, StatusConfirmed, map[string]any{"offline": req.Offline})

	case "power_event":
		var req struct {
			Event string `json:"event"` // sleep | wake
		}
		if err := json.Unmarshal(cmd.Payload, &req); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		switch req.Event {
		case "sleep":
			gen, serr := e.OnSleepErr()
			if serr != nil {
				return EncodeResult(cmd.CommandID, StatusPendingVerify, map[string]any{"generation": gen, "error": serr.Error()})
			}
			return EncodeResult(cmd.CommandID, StatusConfirmed, map[string]any{"generation": gen})
		case "wake":
			if err := e.OnWake(); err != nil {
				return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
			}
			return EncodeResult(cmd.CommandID, StatusAccepted, map[string]any{"woke": true})
		default:
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": "unknown power event"})
		}

	case "set_priority":
		var req struct {
			Priority int `json:"priority"`
		}
		if err := json.Unmarshal(cmd.Payload, &req); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		updated, err := e.SetScopePriority(cmd.ScopeRef, req.Priority)
		if err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		return EncodeResult(cmd.CommandID, StatusConfirmed, map[string]any{
			"scopeId":  updated.ScopeID,
			"priority": updated.Priority,
		})

	case "session_state":
		var req struct {
			State           string `json:"state"` // active | expired | degraded_sse
			SessionEpoch    int64  `json:"sessionEpoch"`
			ValidUntil      string `json:"validUntil"`
			Cursor          string `json:"cursor,omitempty"`
			SnapshotVersion int64  `json:"snapshotVersion,omitempty"`
			Reason          string `json:"reason"`
			NeedsFullSync   bool   `json:"needsFullSync"`
		}
		if err := json.Unmarshal(cmd.Payload, &req); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		updated, err := e.UpdateSessionState(cmd.ScopeRef, req.State, req.SessionEpoch, req.ValidUntil, req.Reason, req.NeedsFullSync)
		if err != nil {
			st := StatusRejected
			if errors.Is(err, ErrVersionMismatch) {
				st = StatusConflict
			}
			return EncodeResult(cmd.CommandID, st, map[string]string{"error": err.Error()})
		}
		if req.Cursor != "" || req.SnapshotVersion > 0 {
			_ = e.store.Update(func(st *StoreSnapshot) error {
				cpKey := cmd.ScopeRef + "\x00project_sse"
				cp := st.Checkpoints[cpKey]
				cp.ScopeID = cmd.ScopeRef
				cp.Stream = "project_sse"
				if req.Cursor != "" {
					cp.Cursor = req.Cursor
				}
				if req.SnapshotVersion > cp.SnapshotVersion {
					cp.SnapshotVersion = req.SnapshotVersion
				}
				st.Checkpoints[cpKey] = cp
				return nil
			})
		}
		return EncodeResult(cmd.CommandID, StatusConfirmed, map[string]any{
			"scopeId":          updated.ScopeID,
			"authState":        updated.AuthState,
			"sessionEpoch":     updated.SessionEpoch,
			"sessionExpiresAt": updated.SessionExpiresAt,
		})

	case "event_hint":
		var hint EventHint
		if err := json.Unmarshal(cmd.Payload, &hint); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		if hint.ScopeID == "" {
			hint.ScopeID = cmd.ScopeRef
		}
		if err := e.IngestEvent(hint); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		// If caller requested non-blocking async delivery (e.g. server-go SSE bridge)
		// or event carries a future timed gate (DueAt), let maintenanceLoop dispatch
		// so stdin remains immediately responsive to pause/revoke/lock_screen.
		if hint.Async {
			return EncodeResult(cmd.CommandID, StatusAccepted, map[string]any{"ingested": true, "async": true})
		}
		if strings.TrimSpace(hint.DueAt) != "" {
			if due, perr := time.Parse(time.RFC3339, strings.TrimSpace(hint.DueAt)); perr == nil && due.After(e.now()) {
				return EncodeResult(cmd.CommandID, StatusAccepted, map[string]any{"ingested": true, "scheduledAt": due.UTC().Format(time.RFC3339)})
			}
		}
		processed := e.StepOnce(ctx)
		return EncodeResult(cmd.CommandID, StatusAccepted, map[string]any{"ingested": true, "processed": processed})

	case "away_recap":
		var req struct {
			Panel           string   `json:"panel"`
			User            string   `json:"user"`
			AllowedProjects []string `json:"allowedProjects,omitempty"`
			Offline         bool     `json:"offline"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		var allowed map[string]bool
		if req.AllowedProjects != nil {
			allowed = make(map[string]bool, len(req.AllowedProjects))
			for _, pid := range req.AllowedProjects {
				allowed[pid] = true
			}
		}
		recap := BuildAwayRecapForPanel(e.store.Snapshot(), req.Panel, req.User, allowed, req.Offline, e.now())
		return EncodeResult(cmd.CommandID, StatusConfirmed, recap)

	case "away_mark_read":
		var req struct {
			User string `json:"user"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		if err := e.store.Update(func(st *StoreSnapshot) error {
			st.Recap.MarkRead(req.User, e.now())
			return nil
		}); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		return EncodeResult(cmd.CommandID, StatusConfirmed, map[string]any{"markedRead": true})

	case "stop":
		if err := e.ExplicitStopAll(); err != nil {
			return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": err.Error()})
		}
		return EncodeResult(cmd.CommandID, StatusConfirmed, map[string]any{"stopped": true})

	default:
		return EncodeResult(cmd.CommandID, StatusRejected, map[string]string{"error": "unknown action: " + cmd.Action})
	}
}

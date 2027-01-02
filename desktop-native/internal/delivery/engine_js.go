//go:build js

package delivery

import (
	"context"
)

// Store is unavailable in WASM builds; background delivery is strictly disabled.
type Store struct{}

// OpenStore always returns ErrWASMDisabled in web/WASM builds.
func OpenStore(_ string) (*Store, error) { return nil, ErrWASMDisabled }

// Engine is unavailable in WASM builds.
type Engine struct{}

// ScopeRecord minimal stub for shared UI types in WASM builds.
type ScopeRecord struct {
	ScopeID           string                   `json:"scopeId"`
	Panel             string                   `json:"panel"`
	User              string                   `json:"user"`
	Project           string                   `json:"project"`
	ProjectName       string                   `json:"projectName,omitempty"`
	Task              string                   `json:"task,omitempty"`
	DeviceID          string                   `json:"deviceId"`
	GrantRef          string                   `json:"grantRef"`
	GrantVersion      int64                    `json:"grantVersion"`
	PilotMode         PilotMode                `json:"pilotMode"`
	LeavePolicy       LeavePolicy              `json:"leavePolicy"`
	AllowOnLockScreen bool                     `json:"allowOnLockScreen"`
	AuthState         string                   `json:"authState"`
	Generation        int64                    `json:"generation"`
	ExplicitlyPaused  bool                     `json:"explicitlyPaused"`
	PausedReason      string                   `json:"pausedReason,omitempty"`
	PausedTasks       map[string]string        `json:"pausedTasks,omitempty"`
	DegradedReason    string                             `json:"degradedReason,omitempty"`
	PendingApproval   *OutboundApprovalBinding           `json:"pendingApproval,omitempty"`
	PendingApprovals  map[string]OutboundApprovalBinding `json:"pendingApprovals,omitempty"`
}

// ObservePlan mirrors the native read-only preview structure for WASM compilation.
type ObservePlan struct {
	TaskID         string   `json:"taskId"`
	TaskVersion    string   `json:"taskVersion,omitempty"`
	PlannedSteps   []string `json:"plannedSteps"`
	BlockedReasons []string `json:"blockedReasons,omitempty"`
	ObservedAt     string   `json:"observedAt"`
}

// RunIndexRecord minimal stub for WASM compilation.
type RunIndexRecord struct {
	ScopeID        string `json:"scopeId"`
	TaskID         string `json:"taskId"`
	Cycle          int64  `json:"cycle"`
	ExecutionID    string `json:"executionId"`
	DeviceID       string `json:"deviceId"`
	LocalState     string `json:"localState"`
	BlockedReason  string `json:"blockedReason,omitempty"`
	LastVerifiedAt string `json:"lastVerifiedAt"`
}

// NotificationEvent minimal stub for WASM compilation.
type NotificationEvent struct {
	Key           string `json:"key"`
	ScopeID       string `json:"scopeId"`
	ProjectID     string `json:"projectId"`
	TaskID        string `json:"taskId,omitempty"`
	Kind          string `json:"kind"`
	Summary       string `json:"summary"`
	LockScreenMsg string `json:"lockScreenMsg"`
	Count         int    `json:"count"`
	At            string `json:"at"`
}

// ScopeStatusView mirrors the native status view for WASM compilation.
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
	PreviewPlans      []ObservePlan            `json:"previewPlans,omitempty"`
	Runs              []RunIndexRecord         `json:"runs,omitempty"`
	PendingRevokeSync bool                     `json:"pendingRevokeSync"`
}

// EngineStatusSnapshot mirrors the native snapshot for WASM compilation.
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

// StoreSnapshot minimal stub for WASM compilation.
type StoreSnapshot struct {
	Scopes            map[string]ScopeRecord            `json:"scopes"`
	UsageReservations map[string]UsageReservationRecord `json:"usageReservations"`
	Recap             RecapLedger                       `json:"recap"`
}

func normalizeStoreSnapshot(st *StoreSnapshot) {
	if st.Scopes == nil {
		st.Scopes = make(map[string]ScopeRecord)
	}
	if st.UsageReservations == nil {
		st.UsageReservations = make(map[string]UsageReservationRecord)
	}
	normalizeRecapLedger(&st.Recap)
}

// UsageReservationRecord stub for WASM compilation.
type UsageReservationRecord struct {
	Owner   string
	ScopeID string
	State   string
}

// Start is disabled in WASM builds.
func (e *Engine) Start(_ context.Context) error { return ErrWASMDisabled }

// Stop is a no-op in WASM builds.
func (e *Engine) Stop() {}

// StatusSnapshot returns an empty disabled snapshot in WASM builds.
func (e *Engine) StatusSnapshot(_ string) EngineStatusSnapshot { return EngineStatusSnapshot{} }

// SetPilotMode is disabled in WASM builds.
func (e *Engine) SetPilotMode(_ string, _ PilotMode, _ bool) (ScopeRecord, error) {
	return ScopeRecord{}, ErrWASMDisabled
}

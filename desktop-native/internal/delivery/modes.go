package delivery

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// PilotMode implements the 2026-12-30 three-tier trial model (P12-09a).
// Default is ALWAYS Observe; upgrades require explicit human confirmation and
// can NEVER happen automatically by duration or success count.
type PilotMode string

const (
	PilotObserve    PilotMode = "Observe"
	PilotAssisted   PilotMode = "Assisted"
	PilotAutonomous PilotMode = "Autonomous"
)

// LeavePolicy implements BG01 behavior when the user leaves the project page
// (switches to personal chat, switches project, or minimizes/closes to tray).
type LeavePolicy string

const (
	LeavePauseOnLeave        LeavePolicy = "PauseOnLeave"
	LeaveContinueClaimedOnly LeavePolicy = "ContinueClaimedOnly"
	LeaveAcceptNewTasks      LeavePolicy = "AcceptNewTasks"
)

// LeaveReason names the distinct lifecycle transitions per ARC 2.2.
// Closing a settings drawer is explicitly NOT a leave transition.
type LeaveReason string

const (
	LeaveReasonNone             LeaveReason = ""
	LeaveReasonDrawerClosed     LeaveReason = "drawer_closed" // never triggers leave policy
	LeaveReasonSwitchChat       LeaveReason = "switch_chat"
	LeaveReasonSwitchProject    LeaveReason = "switch_project"
	LeaveReasonMinimizeToTray   LeaveReason = "minimize_to_tray"
	LeaveReasonCloseWindow      LeaveReason = "close_window"
	LeaveReasonWindowDisconnect LeaveReason = "window_disconnect"
	LeaveReasonLockScreen       LeaveReason = "lock_screen"
	LeaveReasonSleep            LeaveReason = "sleep"
	LeaveReasonExplicitQuit     LeaveReason = "explicit_quit"
)

// NormalizePilotMode converts legacy/missing/unknown values conservatively to Observe.
// Accepts both PascalCase and server-go's lowercase names ("observe"|"assist"|"auto").
func NormalizePilotMode(raw string) PilotMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "observe":
		return PilotObserve
	case "assisted", "assist":
		return PilotAssisted
	case "autonomous", "auto":
		return PilotAutonomous
	default:
		return PilotObserve
	}
}

// NormalizeLeavePolicy converts legacy/missing/unknown values conservatively to PauseOnLeave.
// Accepts both PascalCase and server-go's lowercase names ("pause"|"continue_claimed"|"accept_new").
func NormalizeLeavePolicy(raw string) LeavePolicy {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "pauseonleave", "pause":
		return LeavePauseOnLeave
	case "continueclaimedonly", "continue_claimed":
		return LeaveContinueClaimedOnly
	case "acceptnewtasks", "accept_new":
		return LeaveAcceptNewTasks
	default:
		return LeavePauseOnLeave
	}
}

// PilotModeRank orders modes for upgrade vs downgrade detection.
func PilotModeRank(m PilotMode) int {
	switch NormalizePilotMode(string(m)) {
	case PilotAssisted:
		return 1
	case PilotAutonomous:
		return 2
	default:
		return 0
	}
}

// LeavePolicyRank orders leave policies from most restrictive (PauseOnLeave=0)
// to least restrictive (AcceptNewTasks=2) for narrowing detection and intersection.
func LeavePolicyRank(p LeavePolicy) int {
	switch NormalizeLeavePolicy(string(p)) {
	case LeaveContinueClaimedOnly:
		return 1
	case LeaveAcceptNewTasks:
		return 2
	default:
		return 0
	}
}

// MinPilotMode returns the stricter (lower-rank) of two pilot modes.
func MinPilotMode(a, b PilotMode) PilotMode {
	na := NormalizePilotMode(string(a))
	nb := NormalizePilotMode(string(b))
	if PilotModeRank(nb) < PilotModeRank(na) {
		return nb
	}
	return na
}

// MinLeavePolicy returns the stricter (lower-rank) of two leave policies.
func MinLeavePolicy(a, b LeavePolicy) LeavePolicy {
	na := NormalizeLeavePolicy(string(a))
	nb := NormalizeLeavePolicy(string(b))
	if LeavePolicyRank(nb) < LeavePolicyRank(na) {
		return nb
	}
	return na
}

// IsOutboundDeliveryAction reports actions that push code, create/update PRs,
// upload submission artifacts, or submit external reviews. In Assisted mode,
// every outbound action requires an active bound human confirmation.
func IsOutboundDeliveryAction(action string) bool {
	switch action {
	case "git_push", "create_or_reuse_pr", "upload_files", "submit_review":
		return true
	default:
		return false
	}
}

// IsMutatingOrModelAction reports actions forbidden in Observe mode or during
// unauthorized lock-screen states.
func IsMutatingOrModelAction(action string) bool {
	switch action {
	case "claim", "call_model", "edit_local", "run_tests", "git_commit",
		"git_push", "create_or_reuse_pr", "upload_files", "submit_review",
		"revise_on_ci", "revise_on_rejection":
		return true
	default:
		return false
	}
}

// OutboundApprovalBinding pins an Assisted-mode outbound approval to exact
// execution identity, artifact/commit digest, target, actions, and policy versions.
// Any mutation to any field invalidates the approval immediately.
type OutboundApprovalBinding struct {
	ApprovalID     string   `json:"approvalId"`
	ScopeID        string   `json:"scopeId"`
	TaskID         string   `json:"taskId"`
	ExecutionID    string   `json:"executionId"`
	ExecutionCycle int64    `json:"executionCycle"`
	Target         string   `json:"target"`         // repo/branch or deliverable target
	ArtifactDigest string   `json:"artifactDigest"` // commit SHA or staged artifact digest
	Actions        []string `json:"actions"`        // e.g. ["git_push","create_or_reuse_pr","submit_review"]
	GrantVersion   int64    `json:"grantVersion"`
	PolicyVersion  string   `json:"policyVersion"`
	Status         string   `json:"status"` // pending | approved | rejected | invalidated
	CreatedAt      string   `json:"createdAt"`
	DecidedAt      string   `json:"decidedAt,omitempty"`
	DecidedBy      string   `json:"decidedBy,omitempty"`
	DiffSummary    string   `json:"diffSummary,omitempty"`
	TestSummary    string   `json:"testSummary,omitempty"`
}

// Fingerprint computes a deterministic digest of all bound fields so any drift
// is detected cleanly even across restarts.
func (b OutboundApprovalBinding) Fingerprint() string {
	sortedActions := slices.Clone(b.Actions)
	slices.Sort(sortedActions)
	payload, _ := json.Marshal(struct {
		ScopeID        string   `json:"scopeId"`
		TaskID         string   `json:"taskId"`
		ExecutionID    string   `json:"executionId"`
		ExecutionCycle int64    `json:"executionCycle"`
		Target         string   `json:"target"`
		ArtifactDigest string   `json:"artifactDigest"`
		Actions        []string `json:"actions"`
		GrantVersion   int64    `json:"grantVersion"`
		PolicyVersion  string   `json:"policyVersion"`
	}{
		ScopeID:        b.ScopeID,
		TaskID:         b.TaskID,
		ExecutionID:    b.ExecutionID,
		ExecutionCycle: b.ExecutionCycle,
		Target:         b.Target,
		ArtifactDigest: b.ArtifactDigest,
		Actions:        sortedActions,
		GrantVersion:   b.GrantVersion,
		PolicyVersion:  b.PolicyVersion,
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// Matches verifies that an approved binding still matches the live candidate
// and authorizes the requested action.
func (b *OutboundApprovalBinding) Matches(cand OutboundApprovalBinding, action string) bool {
	if b == nil || b.Status != "approved" {
		return false
	}
	if b.ScopeID != cand.ScopeID || b.TaskID != cand.TaskID ||
		b.ExecutionID != cand.ExecutionID || b.ExecutionCycle != cand.ExecutionCycle ||
		b.Target != cand.Target || b.ArtifactDigest == "" || b.ArtifactDigest != cand.ArtifactDigest ||
		b.GrantVersion != cand.GrantVersion || b.PolicyVersion != cand.PolicyVersion {
		return false
	}
	return slices.Contains(b.Actions, action)
}

// ClaimedCycleRef identifies a confirmed execution cycle frozen at leave time
// when LeavePolicy == LeaveContinueClaimedOnly.
type ClaimedCycleRef struct {
	TaskID         string `json:"taskId"`
	ExecutionID    string `json:"executionId"`
	ExecutionCycle int64  `json:"executionCycle"`
}

// ModeTransitionError is returned when an automated or unconfirmed mode upgrade is attempted.
var ErrModeUpgradeRequiresHumanConfirm = errors.New("delivery: pilot mode upgrade requires explicit human confirmation")

// ValidateModeChange enforces that mode upgrades require explicit human
// confirmation (never automatic by duration/success count), while downgrades
// are always permitted immediately and bump grantVersion.
func ValidateModeChange(current, next PilotMode, humanConfirmed bool) (PilotMode, bool, error) {
	cur := NormalizePilotMode(string(current))
	target := NormalizePilotMode(string(next))
	if cur == target {
		return cur, false, nil
	}
	if PilotModeRank(target) > PilotModeRank(cur) && !humanConfirmed {
		return cur, false, ErrModeUpgradeRequiresHumanConfirm
	}
	isDowngrade := PilotModeRank(target) < PilotModeRank(cur)
	return target, isDowngrade, nil
}

// EffectiveActionInput captures the full intersection context checked before
// any claim, model call, local command, or external write.
type EffectiveActionInput struct {
	PilotMode           PilotMode
	LeavePolicy         LeavePolicy
	AllowOnLockScreen   bool
	InForeground        bool
	ScreenLocked        bool
	SystemSuspended     bool
	ExplicitlyPaused    bool
	Revoked             bool
	GrantActive         bool
	GrantExpired        bool
	BudgetExhausted     bool
	BudgetUnknown       bool
	PanelPolicyAllows   bool
	Action              string
	IsNewClaim          bool
	TaskID              string
	ExecutionID         string
	ExecutionCycle      int64
	FrozenClaimedCycles []ClaimedCycleRef
	OutboundCandidate   *OutboundApprovalBinding
	ApprovedOutbound    *OutboundApprovalBinding
	Now                 time.Time
}

// EffectiveActionDecision is the deterministic verdict of the mode/leave/policy intersection.
type EffectiveActionDecision struct {
	Allowed                 bool
	PreviewOnly             bool
	NeedsOutboundApproval   bool
	BlockedReasons          []string
	InvalidateOldApproval   bool
}

// EvaluateEffectiveAction computes the strict intersection of:
// PilotMode ∩ LeavePolicy ∩ LockScreen/Sleep ∩ ExplicitPause/Revoke ∩ Grant/Budget ∩ PanelPolicy.
func EvaluateEffectiveAction(in EffectiveActionInput) EffectiveActionDecision {
	mode := NormalizePilotMode(string(in.PilotMode))
	leave := NormalizeLeavePolicy(string(in.LeavePolicy))
	var reasons []string
	var previewOnly bool
	var needsApproval bool
	var invalidateApproval bool

	if in.Revoked {
		reasons = append(reasons, "grant_revoked")
	}
	if in.ExplicitlyPaused {
		reasons = append(reasons, "explicitly_paused")
	}
	if !in.GrantActive {
		reasons = append(reasons, "grant_inactive")
	}
	if in.GrantExpired {
		reasons = append(reasons, "grant_expired")
	}
	if in.SystemSuspended {
		reasons = append(reasons, "system_suspended")
	}
	if in.ScreenLocked && !in.AllowOnLockScreen && IsMutatingOrModelAction(in.Action) {
		reasons = append(reasons, "lock_screen_paused")
	}

	// PilotMode rules (P12-09a):
	// Observe: read-only discovery & plan preview; ZERO claims, model calls, commands, or writes.
	if mode == PilotObserve && IsMutatingOrModelAction(in.Action) {
		previewOnly = true
		reasons = append(reasons, "pilot_mode_observe")
	}

	// BG01 LeavePolicy intersection when not in foreground:
	if !in.InForeground && IsMutatingOrModelAction(in.Action) {
		switch leave {
		case LeavePauseOnLeave:
			reasons = append(reasons, "leave_policy_pause_on_leave")
		case LeaveContinueClaimedOnly:
			if in.IsNewClaim || in.Action == "claim" {
				reasons = append(reasons, "leave_policy_continue_claimed_only")
			} else if !hasFrozenCycle(in.FrozenClaimedCycles, in.TaskID, in.ExecutionID, in.ExecutionCycle) {
				reasons = append(reasons, "execution_not_in_frozen_claimed_set")
			}
		case LeaveAcceptNewTasks:
			// Allowed if all other intersection constraints pass.
		}
	}

	if !in.PanelPolicyAllows {
		reasons = append(reasons, "panel_policy_denied")
	}
	if in.BudgetUnknown && IsMutatingOrModelAction(in.Action) {
		reasons = append(reasons, "budget_unknown")
	}
	if in.BudgetExhausted && IsMutatingOrModelAction(in.Action) {
		reasons = append(reasons, "budget_exhausted")
	}

	// Assisted mode outbound gate (P12-09a):
	// Local dev & test are allowed; any outbound delivery action requires an exact bound confirmation.
	if mode == PilotAssisted && IsOutboundDeliveryAction(in.Action) {
		if in.OutboundCandidate == nil {
			needsApproval = true
			reasons = append(reasons, "assisted_outbound_confirmation_required")
		} else if in.ApprovedOutbound == nil {
			needsApproval = true
			reasons = append(reasons, "assisted_outbound_confirmation_required")
		} else if in.ApprovedOutbound.Status == "rejected" {
			reasons = append(reasons, "assisted_outbound_rejected")
		} else if !in.ApprovedOutbound.Matches(*in.OutboundCandidate, in.Action) {
			needsApproval = true
			invalidateApproval = true
			reasons = append(reasons, "assisted_outbound_binding_changed")
		}
	}

	return EffectiveActionDecision{
		Allowed:               len(reasons) == 0,
		PreviewOnly:           previewOnly,
		NeedsOutboundApproval: needsApproval,
		BlockedReasons:        reasons,
		InvalidateOldApproval: invalidateApproval,
	}
}

func hasFrozenCycle(set []ClaimedCycleRef, taskID, executionID string, cycle int64) bool {
	for _, ref := range set {
		if ref.TaskID == taskID && ref.ExecutionID == executionID && ref.ExecutionCycle == cycle && executionID != "" && cycle > 0 {
			return true
		}
	}
	return false
}

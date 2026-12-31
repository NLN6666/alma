//go:build !js

package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ExecutionStepCallbacks defines the narrow interface bridging internal/delivery's
// mode/leave/policy/lease scheduler to the existing AD2-AD6 runner implementation
// (zero duplicated state machine, ARC 1.2 & P12-03).
type ExecutionStepCallbacks struct {
	// ObserveTask inspects authoritative policy + task state read-only and returns
	// a planned step list without claiming, calling models, running tests, or writing.
	ObserveTask func(ctx context.Context, sc ScopeRecord, taskID string) (ObservePlan, error)

	// PrepareOutboundCandidate inspects whether the next step of taskID is an outbound
	// delivery action (git_push, create_or_reuse_pr, upload_files, submit_review) and
	// returns the bound candidate (commit SHA / artifact digest, target, actions, versions).
	PrepareOutboundCandidate func(ctx context.Context, sc ScopeRecord, taskID string) (*OutboundApprovalBinding, string, error)

	// RunOneStep invokes the single-step AD2-AD6 executor (ReconcileAndStep) with
	// serialized executionVersion management.
	RunOneStep func(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error)

	// VerifyPanelPolicy checks whether the remote policy still allows the action.
	VerifyPanelPolicy func(ctx context.Context, sc ScopeRecord, taskID, action string) (bool, error)
}

// GatedADExecutor wraps the production AD2-AD6 runner with strict P12-09a three-tier
// trial checks, BG01 leave/lock-screen intersection, Assisted outbound approval gating,
// and C05 execution version serialization.
type GatedADExecutor struct {
	CB    ExecutionStepCallbacks
	NowFn func() time.Time
}

func (g *GatedADExecutor) now() time.Time {
	if g.NowFn != nil {
		return g.NowFn().UTC()
	}
	return time.Now().UTC()
}

// StepTask enforces every P12 gate BEFORE delegating to the underlying AD2-AD6 runner.
func (g *GatedADExecutor) StepTask(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error) {
	sc := req.Scope
	mode := NormalizePilotMode(string(sc.PilotMode))
	now := g.now()

	// 1. Observe mode: strictly read-only plan preview; ZERO claims, model calls, commands, or writes.
	if mode == PilotObserve {
		if g.CB.ObserveTask == nil {
			return TaskStepOutcome{
				State:         "ObservePreview",
				Action:        "observe_preview",
				BlockedReason: "pilot_mode_observe",
				ObservePlan: &ObservePlan{
					TaskID:         req.TaskID,
					PlannedSteps:   []string{"read_policy", "inspect_dependencies"},
					BlockedReasons: []string{"pilot_mode_observe"},
					ObservedAt:     now.Format(time.RFC3339),
				},
			}, nil
		}
		plan, err := g.CB.ObserveTask(ctx, sc, req.TaskID)
		if err != nil {
			return TaskStepOutcome{}, err
		}
		if plan.ObservedAt == "" {
			plan.ObservedAt = now.Format(time.RFC3339)
		}
		return TaskStepOutcome{
			State:         "ObservePreview",
			Action:        "observe_preview",
			BlockedReason: "pilot_mode_observe",
			ObservePlan:   &plan,
		}, nil
	}

	// 2. Determine candidate action (and outbound binding if Assisted mode).
	var cand *OutboundApprovalBinding
	nextAction := "claim"
	if g.CB.PrepareOutboundCandidate != nil {
		c, act, err := g.CB.PrepareOutboundCandidate(ctx, sc, req.TaskID)
		if err != nil {
			return TaskStepOutcome{}, err
		}
		cand = c
		if act != "" {
			nextAction = act
		}
	}

	panelAllows := true
	if g.CB.VerifyPanelPolicy != nil {
		ok, err := g.CB.VerifyPanelPolicy(ctx, sc, req.TaskID, nextAction)
		if err != nil {
			return TaskStepOutcome{}, err
		}
		panelAllows = ok
	}

	grantExpired := false
	if sc.GrantExpiresAt != "" {
		if exp, err := time.Parse(time.RFC3339, sc.GrantExpiresAt); err == nil && !exp.After(now) {
			grantExpired = true
		}
	}

	execID := ""
	var execCycle int64
	if cand != nil {
		execID = cand.ExecutionID
		execCycle = cand.ExecutionCycle
	}

	decision := EvaluateEffectiveAction(EffectiveActionInput{
		PilotMode:           mode,
		LeavePolicy:         sc.LeavePolicy,
		AllowOnLockScreen:   sc.AllowOnLockScreen,
		InForeground:        req.InForeground,
		ScreenLocked:        req.ScreenLocked,
		SystemSuspended:     req.SystemSuspended,
		ExplicitlyPaused:    sc.ExplicitlyPaused || sc.PausedTasks[req.TaskID] != "",
		Revoked:             sc.AuthState == "revoked",
		GrantActive:         sc.AuthState == "active" || sc.AuthState == "degraded_sse",
		GrantExpired:        grantExpired,
		PanelPolicyAllows:   panelAllows,
		Action:              nextAction,
		IsNewClaim:          nextAction == "claim",
		TaskID:              req.TaskID,
		ExecutionID:         execID,
		ExecutionCycle:      execCycle,
		FrozenClaimedCycles: sc.FrozenClaimedCycles,
		OutboundCandidate:   cand,
		ApprovedOutbound:    req.ApprovedOutbound,
		Now:                 now,
	})

	if !decision.Allowed {
		if decision.NeedsOutboundApproval && cand != nil {
			pa := *cand
			if pa.ApprovalID == "" {
				pa.ApprovalID = fmt.Sprintf("appr_%s_%s", req.TaskID, pa.Fingerprint()[:12])
			}
			pa.CreatedAt = now.Format(time.RFC3339)
			pa.Status = "pending"
			return TaskStepOutcome{
				State:         "WaitingOutboundApproval",
				Action:        "awaiting_outbound_confirmation",
				BlockedReason: strings.Join(decision.BlockedReasons, ","),
				NeedsApproval: &pa,
			}, nil
		}
		return TaskStepOutcome{
			State:         "Paused",
			Action:        "policy_blocked",
			BlockedReason: strings.Join(decision.BlockedReasons, ","),
		}, nil
	}

	if g.CB.RunOneStep == nil {
		return TaskStepOutcome{}, errors.New("delivery: RunOneStep callback not configured")
	}
	return g.CB.RunOneStep(ctx, req)
}

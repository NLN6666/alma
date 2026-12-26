//go:build !js

package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

func hasPrefixAny(items []string, prefixes ...string) bool {
	for _, it := range items {
		for _, p := range prefixes {
			if strings.HasPrefix(it, p) {
				return true
			}
		}
	}
	return false
}

// tryBeginFormalRejectionRevision calls C12 (get_revision_request). Comments and drafts return
// REVISION_NOT_AVAILABLE and never start a revision. Only a formal Reject verdict proceeds to C13.
func (r *avatarRunner) tryBeginFormalRejectionRevision(ctx context.Context, call avatarCallFn, i linkIdentity, g avatarGrant,
	policy *deliveryPolicyEnvelope, execDetail *taskExecutionDetailPayload, rec *avatarRunRecord, runPath string, trusted bool) (bool, error) {
	var revReq revisionRequestPayload
	err := call(ctx, "get_revision_request", map[string]any{
		"projectId":    i.Project,
		"taskId":       i.Task,
		"executionId":  rec.ExecutionID,
		"submissionId": rec.SubmissionID,
	}, &revReq)
	if err != nil {
		var ref panelRefusal
		if errors.As(err, &ref) && string(ref) == "REVISION_NOT_AVAILABLE" {
			return false, nil
		}
		return false, err
	}
	if revReq.Verdict != "Reject" {
		return false, nil
	}

	vRev := evaluateAvatarAuthority(avatarAuthorityInput{
		Grant: g, Policy: policy, Now: r.now(), Action: "revise_on_rejection",
		DeviceID: r.DeviceID, WorkspaceTrust: trusted, CurrentHost: g.ProviderEndpointHost, TokenValid: true,
	})
	if !vRev.Allowed {
		rec.LocalState = "Paused"
		rec.BlockedReason = strings.Join(vRev.BlockedReasons, ",")
		_ = saveAvatarRun(runPath, *rec)
		return false, fmt.Errorf("未获正式驳回修订授权：%s", rec.BlockedReason)
	}

	opID := qwPaUUID()
	rec.PendingOp = &avatarPendingOp{
		OperationID: opID, OpType: "task.execution.revision.begin", CreatedAt: r.now().Format(time.RFC3339),
	}
	if err := saveAvatarRun(runPath, *rec); err != nil {
		return false, err
	}

	var started startedExecutionRevisionPayload
	err = call(ctx, "begin_revision", map[string]any{
		"projectId":                 i.Project,
		"taskId":                    i.Task,
		"operationId":               opID,
		"expectedVersion":           mustInt64(execDetail.TaskVersion),
		"expectedPolicyVersion":     mustInt64(policy.Policy.PolicyVersion),
		"expectedAssignmentVersion": mustInt64(policy.Policy.AssignmentVersion),
		"executionId":               rec.ExecutionID,
		"executionCycle":            rec.ExecutionCycle,
		"leaseGeneration":           rec.LeaseGeneration,
		"deviceId":                  r.DeviceID,
		"expectedExecutionVersion":  rec.ExecutionVersion,
		"expectedRevisionRound":     rec.RevisionRound,
		"triggerType":               "FormalRejection",
		"submissionId":              revReq.SubmissionID,
		"reason":                    revReq.Reason,
		"failureCategory":           "code",
	}, &started)
	if err != nil {
		rec.PendingOp = nil
		var ref panelRefusal
		if errors.As(err, &ref) && string(ref) == "REVISION_LIMIT" {
			rec.LocalState = "Paused"
			rec.BlockedReason = "REVISION_LIMIT"
			_ = saveAvatarRun(runPath, *rec)
			return false, err
		}
		return false, err
	}
	if r.InjectLostReceipt != nil && r.InjectLostReceipt("task.execution.revision.begin") {
		return false, errors.New("simulated lost begin_revision receipt")
	}

	r.adoptExecution(rec, &started.Execution)
	rec.PendingOp = nil
	rec.LocalState = "Revising"
	rec.BlockedReason = ""
	rec.FailureCategory = "code"
	rec.LastRevisionReason = revReq.Reason
	rec.LastAction = fmt.Sprintf("revision_r%d_formal_rejection", started.RevisionRound)
	rec.RepairsSubmissionID = revReq.SubmissionID
	if revReq.AnyPullAlreadyMerged {
		rec.NeedsRepairBranch = true
		rec.PullNumber = ""
		rec.PullBindingID = ""
		rec.BoundHeadSHA = ""
		rec.CommitSHA = ""
		rec.HeadSHA = ""
	} else {
		// Unmerged same-PR revision: keep PullNumber/PullBindingID/HeadSHA and commit on top of HeadSHA.
		if rec.HeadSHA != "" {
			rec.BaseSHA = rec.HeadSHA
		}
		rec.CommitSHA = ""
	}
	rec.TestPassed = false
	rec.TestedSnapshotDigest = ""
	return true, saveAvatarRun(runPath, *rec)
}

// tryDiagnoseCiFailure fetches a bounded, redacted failure log, classifies code vs infra/credential/service,
// and only consumes a revision round (and allows BYOK edits) for deterministic "code" failures.
func (r *avatarRunner) tryDiagnoseCiFailure(ctx context.Context, call avatarCallFn, i linkIdentity, g avatarGrant,
	policy *deliveryPolicyEnvelope, execDetail *taskExecutionDetailPayload, rec *avatarRunRecord, runPath string, trusted bool,
	ev *deliveryEvidencePayload) (bool, error) {
	var failedCheck *checkRunPayload
	for idx := range ev.Checks {
		if ev.Checks[idx].Result == "failure" || ev.Checks[idx].Result == "error" {
			failedCheck = &ev.Checks[idx]
			break
		}
	}
	if failedCheck == nil {
		return false, nil
	}

	gc, _ := r.newGitClient()
	if gc != nil {
		_ = gc.VerifyRepoAndBase(ctx, r.primaryDir(g), r.RemoteName, ptrStr(policy.BoundRepository),
			ptrNumStr(policy.Policy.RepositoryID), ptrStr(policy.Policy.TargetBranch))
	}
	logText, httpStatus, _ := fetchBoundedCiLog(ctx, gc, *failedCheck, r.AllowedCIHost)
	category, summary := classifyCiFailure(httpStatus, *failedCheck, logText)
	rec.FailureCategory = category
	rec.LastRevisionReason = summary

	vCi := evaluateAvatarAuthority(avatarAuthorityInput{
		Grant: g, Policy: policy, Now: r.now(), Action: "revise_on_ci",
		DeviceID: r.DeviceID, WorkspaceTrust: trusted, CurrentHost: g.ProviderEndpointHost, TokenValid: true,
	})
	if !vCi.Allowed {
		rec.LocalState = "Paused"
		rec.BlockedReason = strings.Join(vCi.BlockedReasons, ",")
		_ = saveAvatarRun(runPath, *rec)
		return false, fmt.Errorf("未获 CI 修复授权：%s", rec.BlockedReason)
	}

	var pullBindingID any
	if rec.PullBindingID != "" {
		pullBindingID = rec.PullBindingID
	}
	opID := qwPaUUID()
	rec.PendingOp = &avatarPendingOp{
		OperationID: opID, OpType: "task.execution.revision.begin", CreatedAt: r.now().Format(time.RFC3339),
	}
	if err := saveAvatarRun(runPath, *rec); err != nil {
		return false, err
	}

	var started startedExecutionRevisionPayload
	err := call(ctx, "begin_revision", map[string]any{
		"projectId":                 i.Project,
		"taskId":                    i.Task,
		"operationId":               opID,
		"expectedVersion":           mustInt64(execDetail.TaskVersion),
		"expectedPolicyVersion":     mustInt64(policy.Policy.PolicyVersion),
		"expectedAssignmentVersion": mustInt64(policy.Policy.AssignmentVersion),
		"executionId":               rec.ExecutionID,
		"executionCycle":            rec.ExecutionCycle,
		"leaseGeneration":           rec.LeaseGeneration,
		"deviceId":                  r.DeviceID,
		"expectedExecutionVersion":  rec.ExecutionVersion,
		"expectedRevisionRound":     rec.RevisionRound,
		"triggerType":               "CiFailure",
		"pullBindingId":             pullBindingID,
		"headSha":                   failedCheck.HeadSHA,
		"checkKey":                  failedCheck.CheckKey,
		"runId":                     failedCheck.RunID.String(),
		"attempt":                   failedCheck.Attempt,
		"failureCategory":           category,
		"reason":                    summary,
	}, &started)
	if err != nil {
		rec.PendingOp = nil
		var ref panelRefusal
		if errors.As(err, &ref) && string(ref) == "REVISION_LIMIT" {
			rec.LocalState = "Paused"
			rec.BlockedReason = "REVISION_LIMIT"
			_ = saveAvatarRun(runPath, *rec)
			return false, err
		}
		return false, err
	}
	if r.InjectLostReceipt != nil && r.InjectLostReceipt("task.execution.revision.begin") {
		return false, errors.New("simulated lost begin_revision receipt")
	}

	r.adoptExecution(rec, &started.Execution)
	rec.PendingOp = nil
	if category != "code" {
		rec.LocalState = "Paused"
		rec.BlockedReason = "non_code_failure:" + category
		rec.LastAction = "non_code_failure:" + category
		_ = saveAvatarRun(runPath, *rec)
		return false, nil
	}
	rec.LocalState = "Revising"
	rec.BlockedReason = ""
	rec.LastAction = fmt.Sprintf("revision_r%d_ci_failure", started.RevisionRound)
	if rec.HeadSHA != "" {
		rec.BaseSHA = rec.HeadSHA
	}
	rec.CommitSHA = ""
	rec.TestPassed = false
	rec.TestedSnapshotDigest = ""
	return true, saveAvatarRun(runPath, *rec)
}

// stepPrepareRepairBranch creates a fresh isolated worktree & branch from the latest targetBranch
// after a previously merged PR is formally rejected (AD6-02 / V06).
func (r *avatarRunner) stepPrepareRepairBranch(ctx context.Context, i linkIdentity, g avatarGrant,
	policy *deliveryPolicyEnvelope, rec *avatarRunRecord, runPath string) error {
	gc, err := r.newGitClient()
	if err != nil {
		return err
	}
	repoName := ptrStr(policy.BoundRepository)
	repoID := ptrNumStr(policy.Policy.RepositoryID)
	targetBranch := ptrStr(policy.Policy.TargetBranch)
	if err := gc.VerifyRepoAndBase(ctx, r.primaryDir(g), r.RemoteName, repoName, repoID, targetBranch); err != nil {
		return err
	}
	shortTask := i.Task
	if len(shortTask) > 8 {
		shortTask = shortTask[:8]
	}
	branch := fmt.Sprintf("alma/ad-%s-c%d-r%d", shortTask, rec.ExecutionCycle, rec.RevisionRound)
	wtDir := filepath.Join(r.StoreDir, "worktrees", linkDigest(i.Project, i.Task)+fmt.Sprintf("-c%d-r%d", rec.ExecutionCycle, rec.RevisionRound))
	if err := gc.EnsureIsolatedWorktree(ctx, r.primaryDir(g), wtDir, branch, gc.baseSHA); err != nil {
		return err
	}
	rec.WorktreePath = wtDir
	rec.BranchName = branch
	rec.BaseSHA = gc.baseSHA
	rec.CommitSHA = ""
	rec.HeadSHA = ""
	rec.PullNumber = ""
	rec.PullBindingID = ""
	rec.UpdatedAt = r.now().Format(time.RFC3339)
	return saveAvatarRun(runPath, *rec)
}

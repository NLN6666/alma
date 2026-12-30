//go:build !js

package delivery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

var standaloneGrantPatchMu sync.Mutex

const standaloneMaxNonCodeFileBytes = 10 << 20

// StandalonePendingOp is persisted to runs/<full-sha256>.json BEFORE any external Panel,
// Git push, PR create, revision, or file staging write so crashes/restarts reconcile first.
type StandalonePendingOp struct {
	OperationID    string `json:"operationId"`
	OpType         string `json:"opType"`
	RequestDigest  string `json:"requestDigest,omitempty"`
	ExpectedOldSHA string `json:"expectedOldSha,omitempty"`
	TargetHeadSHA  string `json:"targetHeadSha,omitempty"`
	BranchName     string `json:"branchName,omitempty"`
	CreatedAt      string `json:"createdAt"`
}

// StandaloneStagedFile tracks submission-only staged files for AD6 Files deliverables.
type StandaloneStagedFile struct {
	RelPath       string `json:"relPath"`
	Name          string `json:"name"`
	UploadID      string `json:"uploadId"`
	FileID        string `json:"fileId,omitempty"`
	Size          int64  `json:"size"`
	ContentSHA256 string `json:"contentSha256,omitempty"`
}

// StandalonePendingGoalCompletion persists an unconfirmed same-cycle Room/goal
// completion projection so retries execute ONLY the idempotent projection writeback
// with the exact frozen 64-hex receipt, version, and executionId (B21 / P1-1).
type StandalonePendingGoalCompletion struct {
	ReceiptID   string `json:"receiptId"`
	TaskID      string `json:"taskId"`
	ExecutionID string `json:"executionId,omitempty"`
	Cycle       int64  `json:"cycle"`
	TaskVersion string `json:"taskVersion,omitempty"`
	CreatedAt   string `json:"createdAt"`
}

func frozenRoomReceiptID(panel, user, project, taskID, executionID string, cycle int64, taskVersion string) string {
	h := sha256.New()
	for _, part := range []string{"project-receipt-v1", panel, user, project, taskID, executionID, fmt.Sprint(cycle), taskVersion} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// StandaloneRunRecord mirrors the durable collab-avatars/runs/<full-sha256>.json schema
// so standalone alma-delivery.exe and legacy tools remain 100% file-compatible.
type StandaloneRunRecord struct {
	GrantID               string                           `json:"grantId"`
	Panel                 string                           `json:"panel"`
	User                  string                           `json:"user"`
	Project               string                           `json:"project"`
	Task                  string                           `json:"task"`
	DeviceID              string                           `json:"deviceId"`
	LocalState            string                           `json:"localState"`
	ExecutionID           string                           `json:"executionId,omitempty"`
	ExecutionCycle        int64                            `json:"executionCycle"`
	ExecutionVersion      int64                            `json:"executionVersion"`
	LeaseGeneration       int64                            `json:"leaseGeneration"`
	LeaseExpiresAt        string                           `json:"leaseExpiresAt,omitempty"`
	RevisionRound         int                              `json:"revisionRound"`
	WorktreePath          string                           `json:"worktreePath,omitempty"`
	BranchName            string                           `json:"branchName,omitempty"`
	BaseSHA               string                           `json:"baseSha,omitempty"`
	CommitSHA             string                           `json:"commitSha,omitempty"`
	HeadSHA               string                           `json:"headSha,omitempty"`
	TestedSnapshotDigest  string                           `json:"testedSnapshotDigest,omitempty"`
	TestPassed            bool                             `json:"testPassed"`
	TestOutput            string                           `json:"testOutput,omitempty"`
	PullBindingID         string                           `json:"pullBindingId,omitempty"`
	PullNumber            string                           `json:"pullNumber,omitempty"`
	BoundHeadSHA          string                           `json:"boundHeadSha,omitempty"`
	SubmissionID          string                           `json:"submissionId,omitempty"`
	PolicyVersion         string                           `json:"policyVersion,omitempty"`
	StagedFiles           []StandaloneStagedFile           `json:"stagedFiles,omitempty"`
	CandidateLink         string                           `json:"candidateLink,omitempty"`
	CandidateNote         string                           `json:"candidateNote,omitempty"`
	FailureCategory       string                           `json:"failureCategory,omitempty"`
	LastRevisionReason    string                           `json:"lastRevisionReason,omitempty"`
	RepairsSubmissionID   string                           `json:"repairsSubmissionId,omitempty"`
	NeedsRepairBranch     bool                             `json:"needsRepairBranch,omitempty"`
	UsedModelRequests     int                              `json:"usedModelRequests"`
	UsedTotalTokens       int64                            `json:"usedTotalTokens"`
	UsedCostUSDMicros     int64                            `json:"usedCostUsdMicros"`
	PendingModelOpID      string                           `json:"pendingModelOpId,omitempty"`
	PendingModelDigest    string                           `json:"pendingModelDigest,omitempty"`
	PreparingCheckpoint   bool                             `json:"preparingCheckpoint,omitempty"`
	LastAction            string                           `json:"lastAction,omitempty"`
	BlockedReason         string                           `json:"blockedReason,omitempty"`
	PendingOp             *StandalonePendingOp             `json:"pendingOp,omitempty"`
	PendingGoalCompletion *StandalonePendingGoalCompletion `json:"pendingGoalCompletion,omitempty"`
	UpdatedAt             string                           `json:"updatedAt"`
}

// StandaloneGrantDoc mirrors avatarGrant JSON on disk so the standalone worker can
// re-read fresh local grant boundaries without importing internal/app.
type StandaloneGrantDoc struct {
	GrantID                 string          `json:"grantId"`
	GrantVersion            int64           `json:"grantVersion"`
	PolicyGeneration        int64           `json:"policyGeneration,omitempty"`
	AgentID                 string          `json:"agentId"`
	DeviceID                string          `json:"deviceId"`
	Panel                   string          `json:"panel"`
	User                    string          `json:"user"`
	Project                 string          `json:"project"`
	Task                    string          `json:"task,omitempty"`
	AllowedDispatchers      []string        `json:"allowedDispatchers,omitempty"`
	WorkspaceRootPath       string          `json:"workspaceRootPath,omitempty"`
	WorkspacePath           string          `json:"workspacePath,omitempty"`
	ReadableRefs            map[string]bool `json:"readableRefs"`
	WritablePaths           []string        `json:"writablePaths,omitempty"`
	TestCommand             string          `json:"testCommand,omitempty"`
	ModelKey                string          `json:"modelKey,omitempty"`
	ProviderID              string          `json:"providerId,omitempty"`
	ProviderEndpointHost    string          `json:"providerEndpointHost,omitempty"`
	ModelBaseURL            string          `json:"modelBaseUrl,omitempty"`
	MaxModelRequests        int             `json:"maxModelRequests"`
	MaxTotalTokens          int64           `json:"maxTotalTokens"`
	MaxCostUSDMicros        int64           `json:"maxCostUsdMicros"`
	PerRequestMaxCostMicros int64           `json:"perRequestMaxCostMicros,omitempty"`
	InputPriceMicrosPer1K   int64           `json:"inputPriceMicrosPer1k,omitempty"`
	OutputPriceMicrosPer1K  int64           `json:"outputPriceMicrosPer1k,omitempty"`
	MaxOutputTokens         int             `json:"maxOutputTokens,omitempty"`
	UsedModelRequests       int             `json:"usedModelRequests"`
	UsedTotalTokens         int64           `json:"usedTotalTokens"`
	UsedCostUSDMicros       int64           `json:"usedCostUsdMicros"`
	BudgetUnknown           bool            `json:"budgetUnknown"`
	ExpiresAt               string          `json:"expiresAt"`
	RevisionLimit           int             `json:"revisionLimit"`
	PilotMode               string          `json:"pilotMode,omitempty"`
	LeavePolicy             string          `json:"leavePolicy,omitempty"`
	AllowOnLockScreen       bool            `json:"allowOnLockScreen,omitempty"`
	CandidateLink           string          `json:"candidateLink,omitempty"`
	CandidateNote           string          `json:"candidateNote,omitempty"`
	PreauthorizedActions    map[string]bool `json:"preauthorizedActions"`
	BoundPolicyVersion     string          `json:"boundPolicyVersion,omitempty"`
	BoundAssignmentVersion string          `json:"boundAssignmentVersion,omitempty"`
	BoundExecutionCycle    string          `json:"boundExecutionCycle,omitempty"`
	BoundDeliverable       string          `json:"boundDeliverable,omitempty"`
	BoundBindingID         string          `json:"boundBindingId,omitempty"`
	BoundRepositoryID      string          `json:"boundRepositoryId,omitempty"`
	BoundTargetBranch      string          `json:"boundTargetBranch,omitempty"`
	Status                 string          `json:"status"`
	PendingSyncOp          string          `json:"pendingSyncOp,omitempty"`
	PendingOperationID     string          `json:"pendingOperationId,omitempty"`
}

// StandaloneRunnerConfig configures the UI-free AD2-AD6 production worker runner
// assembled directly inside cmd/alma-delivery/main.go.
type StandaloneRunnerConfig struct {
	Store         *Store
	Bridge        *RuntimeBridge
	StoreDir      string
	GitCredFile   string
	RemoteName    string
	AllowedCIHost string
	RenewCadence  time.Duration // C05 independent maintenance renewal cadence (default 30s)
	HTTPClient    *http.Client
	NowFn         func() time.Time
	// Optional local model credential lookup (never logs keys or writes keys to grant files).
	ModelAPIKeyFn func(providerID string) (baseURL, apiKey string, ok bool)
	// Optional Room completion projection callback invoked ONLY after verified same-cycle Done,
	// receiving the exact frozen 64-hex receiptID, executionID, cycle, and taskVersion persisted before first POST (P1-1).
	CompleteGoalFn func(ctx context.Context, sc ScopeRecord, taskID, executionID string, cycle int64, taskVersion, receiptID string) error
	// Optional test-only persistence injector to prove disk failures stop external side effects.
	SaveRunFn func(path string, rec StandaloneRunRecord) error
}

// StandaloneRunner implements TaskExecutor (the sole AD2-AD6 writer inside alma-delivery.exe).
// It NEVER depends on App, MyGo UI loop, or shown=true.
type StandaloneRunner struct {
	cfg StandaloneRunnerConfig
}

// NewStandaloneRunner constructs the standalone AD2-AD6 runner.
func NewStandaloneRunner(cfg StandaloneRunnerConfig) *StandaloneRunner {
	if cfg.RemoteName == "" {
		cfg.RemoteName = "origin"
	}
	if cfg.RenewCadence <= 0 {
		cfg.RenewCadence = DefaultRenewCadence
	}
	return &StandaloneRunner{cfg: cfg}
}

func (r *StandaloneRunner) now() time.Time {
	if r.cfg.NowFn != nil {
		return r.cfg.NowFn().UTC()
	}
	return time.Now().UTC()
}

// P0-3: Unified full 64-hex SHA-256 run filename matching collab_avatar_runner.go / linkDigest.
func (r *StandaloneRunner) runFilePath(panel, user, project, task string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{panel, user, project, task}, "\x00")))
	return filepath.Join(r.cfg.StoreDir, "runs", hex.EncodeToString(sum[:])+".json")
}

func (r *StandaloneRunner) legacyShortRunFilePath(panel, user, project, task string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{panel, user, project, task}, "\x00")))
	return filepath.Join(r.cfg.StoreDir, "runs", hex.EncodeToString(sum[:16])+".json")
}

func loadStandaloneRun(path string) (StandaloneRunRecord, bool, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return StandaloneRunRecord{}, false, nil
	}
	if err != nil {
		return StandaloneRunRecord{}, false, err
	}
	var rec StandaloneRunRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return StandaloneRunRecord{}, false, err
	}
	return rec, true, nil
}

func (r *StandaloneRunner) loadRunWithMigration(panel, user, project, task string) (StandaloneRunRecord, bool, string, error) {
	fullPath := r.runFilePath(panel, user, project, task)
	rec, exists, err := loadStandaloneRun(fullPath)
	if err != nil || exists {
		return rec, exists, fullPath, err
	}
	shortPath := r.legacyShortRunFilePath(panel, user, project, task)
	if shortPath != fullPath {
		if leg, ok, lerr := loadStandaloneRun(shortPath); lerr == nil && ok {
			return leg, true, fullPath, nil
		}
	}
	return StandaloneRunRecord{}, false, fullPath, nil
}

func (r *StandaloneRunner) persistRun(path string, rec StandaloneRunRecord) error {
	if r.cfg.SaveRunFn != nil {
		return r.cfg.SaveRunFn(path, rec)
	}
	return saveStandaloneRun(path, rec)
}

func saveStandaloneRun(path string, rec StandaloneRunRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFileFsync(path, b)
}

func saveStandaloneGrant(path string, g StandaloneGrantDoc) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("delivery: grant path missing")
	}
	b, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFileFsync(path, b)
}

// patchGrantBudgetAtomic updates ONLY budget usage fields inside the live grant JSON
// on disk without dropping unmapped avatarGrant fields (projectBot, automatic, providerName,
// etc.) and without overwriting concurrent mid-flight downgrade/pause/revoke mutations (Round-2 #2).
func patchGrantBudgetAtomic(path, expectedGrantID string, expectedGrantVersion int64, requireActive bool, mutate func(raw map[string]any) error) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("delivery: grant path missing")
	}
	standaloneGrantPatchMu.Lock()
	defer standaloneGrantPatchMu.Unlock()

	rawBytes, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(rawBytes, &doc); err != nil {
		return err
	}
	if expectedGrantID != "" {
		if gid, _ := doc["grantId"].(string); gid != expectedGrantID {
			return errors.New("delivery: grantId changed on disk")
		}
	}
	if expectedGrantVersion > 0 {
		if gv, ok := jsonNumInt64(doc["grantVersion"]); ok && gv != expectedGrantVersion {
			return errors.New("delivery: grantVersion changed on disk")
		}
	}
	if requireActive {
		if st, _ := doc["status"].(string); st != "Active" {
			return errors.New("delivery: grant no longer active on disk")
		}
		if ps, _ := doc["pendingSyncOp"].(string); ps != "" {
			return errors.New("delivery: grant has pending sync op on disk")
		}
		if pm, _ := doc["pilotMode"].(string); NormalizePilotMode(pm) == PilotObserve {
			return errors.New("delivery: grant downgraded to Observe on disk")
		}
	}
	if err := mutate(doc); err != nil {
		return err
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFileFsync(path, out)
}

func jsonNumInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		x, err := n.Int64()
		return x, err == nil
	default:
		return 0, false
	}
}

func loadFreshGrant(path string) (StandaloneGrantDoc, bool, error) {
	if strings.TrimSpace(path) == "" {
		return StandaloneGrantDoc{}, false, nil
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return StandaloneGrantDoc{}, false, nil
	}
	if err != nil {
		return StandaloneGrantDoc{}, false, err
	}
	var g StandaloneGrantDoc
	if err := json.Unmarshal(raw, &g); err != nil {
		return StandaloneGrantDoc{}, false, err
	}
	if g.ReadableRefs == nil {
		g.ReadableRefs = map[string]bool{}
	}
	if g.PreauthorizedActions == nil {
		g.PreauthorizedActions = map[string]bool{}
	}
	return g, true, nil
}

func opRequestDigest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// validateGrantForScope enforces strict P0-1 grant existence, identity, task narrowing,
// expiry, status, and budget checks on a freshly read grant file.
func (r *StandaloneRunner) validateGrantForScope(sc ScopeRecord, taskID string, grant StandaloneGrantDoc, hasGrantFile bool) (string, bool) {
	if !hasGrantFile {
		return "grant_missing", false
	}
	if grant.Status != "Active" || grant.PendingSyncOp != "" {
		return "grant_status_" + strings.ToLower(firstNonEmpty(grant.Status, "inactive")), false
	}
	if grant.Panel != sc.Panel || grant.User != sc.User || grant.Project != sc.Project {
		return "grant_scope_mismatch", false
	}
	if sc.DeviceID != "" && grant.DeviceID != "" && grant.DeviceID != sc.DeviceID {
		return "device_mismatch", false
	}
	// P0-1: Strict single-task restriction — if grant narrows to Task A, Task B is ALWAYS refused!
	if grant.Task != "" && taskID != "" && grant.Task != taskID {
		return "task_scope_mismatch", false
	}
	if grant.ExpiresAt != "" {
		if exp, perr := time.Parse(time.RFC3339, grant.ExpiresAt); perr != nil || !exp.After(r.now()) {
			return "grant_expired", false
		}
	}
	return "", true
}

// validateGrantAndPolicyAction enforces the full four-way intersection (P0-1):
// grant bounds + budget + bound policy/assignment/deliverable/repo/branch versions +
// project policy allowedActions + member preauthorizedActions.
func validateGrantAndPolicyAction(sc ScopeRecord, grant StandaloneGrantDoc, pol *adPolicyEnvelope, execCycle string, action string) (bool, []string) {
	var reasons []string
	if grant.BudgetUnknown {
		reasons = append(reasons, "BUDGET_UNKNOWN")
	} else if (grant.MaxModelRequests > 0 && grant.UsedModelRequests >= grant.MaxModelRequests) ||
		(grant.MaxTotalTokens > 0 && grant.UsedTotalTokens >= grant.MaxTotalTokens) ||
		(grant.MaxCostUSDMicros > 0 && grant.UsedCostUSDMicros >= grant.MaxCostUSDMicros) {
		reasons = append(reasons, "BUDGET_EXHAUSTED")
	}
	if pol == nil || pol.Policy == nil || pol.SchemaVersion != 1 {
		reasons = append(reasons, "policy_unverified")
		return false, reasons
	}
	if !pol.ExecutionEnabled {
		reasons = append(reasons, "EXECUTION_DISABLED")
	}
	p := pol.Policy
	if p.Mode != "Agent" {
		reasons = append(reasons, "policy_mode_manual")
	}
	if p.PausedForExternalConflict {
		reasons = append(reasons, "POLICY_CONFLICT")
	}
	if ptrStrLocal(p.ExecutorMemberID) != "" && ptrStrLocal(p.ExecutorMemberID) != sc.User {
		reasons = append(reasons, "executor_mismatch")
	}
	if len(grant.AllowedDispatchers) > 0 && ptrStrLocal(p.DispatcherID) != "" && !slices.Contains(grant.AllowedDispatchers, ptrStrLocal(p.DispatcherID)) {
		reasons = append(reasons, "dispatcher_not_allowed")
	}
	if grant.BoundPolicyVersion != "" && grant.BoundPolicyVersion != p.PolicyVersion.String() {
		reasons = append(reasons, "policy_version_changed")
	}
	if grant.BoundAssignmentVersion != "" && grant.BoundAssignmentVersion != p.AssignmentVersion.String() {
		reasons = append(reasons, "assignment_version_changed")
	}
	if grant.BoundExecutionCycle != "" && execCycle != "" && grant.BoundExecutionCycle != execCycle {
		reasons = append(reasons, "execution_cycle_changed")
	}
	if grant.BoundDeliverable != "" && grant.BoundDeliverable != p.Deliverable {
		reasons = append(reasons, "deliverable_changed")
	}
	if grant.BoundBindingID != "" && grant.BoundBindingID != ptrStrLocal(p.BindingID) {
		reasons = append(reasons, "repository_binding_changed")
	}
	if grant.BoundRepositoryID != "" && grant.BoundRepositoryID != ptrNumStrLocal(p.RepositoryID) {
		reasons = append(reasons, "repository_id_changed")
	}
	if grant.BoundTargetBranch != "" && grant.BoundTargetBranch != ptrStrLocal(p.TargetBranch) {
		reasons = append(reasons, "target_branch_changed")
	}
	if action != "" {
		checkAct := action
		if checkAct == "claim" {
			checkAct = "read_context"
		}
		if !slices.Contains(p.AllowedActions, checkAct) {
			reasons = append(reasons, "action_not_allowed_by_policy:"+checkAct)
		}
		if !grant.PreauthorizedActions[checkAct] {
			reasons = append(reasons, "action_not_preauthorized:"+checkAct)
		}
	}
	return len(reasons) == 0, reasons
}

// intersectScopeWithDiskGrant takes the strict minimum-privilege intersection between
// the worker's in-memory/store ScopeRecord and the freshly read on-disk grant file.
// If desktop saved a downgrade or narrowing locally while server-go sync failed or a model
// call was in flight, this closes the failure window immediately and invalidates old approvals (P12-09a / B03 / B08 / B14).
func intersectScopeWithDiskGrant(sc ScopeRecord, grant StandaloneGrantDoc) (ScopeRecord, bool) {
	eff := sc
	narrowed := false

	diskMode := NormalizePilotMode(grant.PilotMode)
	scMode := NormalizePilotMode(string(sc.PilotMode))
	if PilotModeRank(diskMode) < PilotModeRank(scMode) {
		eff.PilotMode = diskMode
		narrowed = true
	} else {
		eff.PilotMode = scMode
	}

	diskLeave := NormalizeLeavePolicy(grant.LeavePolicy)
	scLeave := NormalizeLeavePolicy(string(sc.LeavePolicy))
	if LeavePolicyRank(diskLeave) < LeavePolicyRank(scLeave) {
		eff.LeavePolicy = diskLeave
		narrowed = true
	} else {
		eff.LeavePolicy = scLeave
	}

	if sc.AllowOnLockScreen && !grant.AllowOnLockScreen {
		eff.AllowOnLockScreen = false
		narrowed = true
	} else {
		eff.AllowOnLockScreen = sc.AllowOnLockScreen && grant.AllowOnLockScreen
	}

	if grant.Task != "" && sc.Task != grant.Task {
		eff.Task = grant.Task
		narrowed = true
	}

	if narrowed {
		eff.PendingApproval = nil
	}
	return eff, narrowed
}

// verifyLiveAuthority re-reads the live Store scope, LIVE runtime foreground/lock/suspend
// state, and disk grant RIGHT BEFORE every high-impact side effect so mid-flight downgrade,
// pause, revoke, lock-screen, leave, or version bump immediately aborts the action (P0-2 / Round-2 #3).
func (r *StandaloneRunner) verifyLiveAuthority(
	ctx context.Context,
	req TaskStepRequest,
	pol *adPolicyEnvelope,
	execID string,
	execCycle int64,
	action string,
	outboundCand *OutboundApprovalBinding,
) (ScopeRecord, StandaloneGrantDoc, error) {
	if err := ctx.Err(); err != nil {
		return ScopeRecord{}, StandaloneGrantDoc{}, err
	}
	liveScope := req.Scope
	if r.cfg.Store != nil {
		snap := r.cfg.Store.Snapshot()
		cur, ok := snap.Scopes[req.Scope.ScopeID]
		if !ok {
			return ScopeRecord{}, StandaloneGrantDoc{}, errors.New("delivery: scope removed mid-flight")
		}
		if cur.Generation != req.Scope.Generation || cur.GrantVersion != req.Scope.GrantVersion {
			return ScopeRecord{}, StandaloneGrantDoc{}, errors.New("delivery: scope generation or grantVersion changed mid-flight")
		}
		liveScope = cur
	}
	if liveScope.AuthState == "revoked" || liveScope.AuthState == "expired" || liveScope.ExplicitlyPaused || liveScope.PausedTasks[req.TaskID] != "" {
		return ScopeRecord{}, StandaloneGrantDoc{}, errors.New("delivery: scope paused or revoked mid-flight")
	}
	grant, hasGrant, gerr := loadFreshGrant(liveScope.GrantRef)
	if gerr != nil {
		return ScopeRecord{}, StandaloneGrantDoc{}, fmt.Errorf("delivery: grant unreadable: %w", gerr)
	}
	if reason, ok := r.validateGrantForScope(liveScope, req.TaskID, grant, hasGrant); !ok {
		return ScopeRecord{}, StandaloneGrantDoc{}, errors.New("delivery: " + reason)
	}
	effScope, diskNarrowed := intersectScopeWithDiskGrant(liveScope, grant)
	if diskNarrowed && r.cfg.Store != nil {
		// Invalidate stale outbound approvals persisted in Store when disk grant was narrowed out-of-band.
		_ = r.cfg.Store.Update(func(st *StoreSnapshot) error {
			if cur, ok := st.Scopes[liveScope.ScopeID]; ok {
				cur.PilotMode = effScope.PilotMode
				cur.LeavePolicy = effScope.LeavePolicy
				cur.AllowOnLockScreen = effScope.AllowOnLockScreen
				if effScope.Task != "" {
					cur.Task = effScope.Task
				}
				cur.PendingApproval = nil
				st.Scopes[liveScope.ScopeID] = cur
			}
			return nil
		})
	}
	liveScope = effScope
	cycleStr := ""
	if execCycle > 0 {
		cycleStr = fmt.Sprint(execCycle)
	}
	panelOK, polReasons := validateGrantAndPolicyAction(liveScope, grant, pol, cycleStr, action)
	if !panelOK {
		return ScopeRecord{}, StandaloneGrantDoc{}, errors.New("delivery: " + strings.Join(polReasons, ","))
	}
	var liveApproved *OutboundApprovalBinding
	if !diskNarrowed {
		if liveScope.PendingApproval != nil && (liveScope.PendingApproval.Status == "approved" || liveScope.PendingApproval.Status == "rejected") {
			cp := *liveScope.PendingApproval
			liveApproved = &cp
		} else if req.ApprovedOutbound != nil {
			liveApproved = req.ApprovedOutbound
		}
	}
	liveInFg, liveLocked, liveSuspended := req.InForeground, req.ScreenLocked, req.SystemSuspended
	if req.LiveStateFn != nil {
		liveInFg, liveLocked, liveSuspended = req.LiveStateFn(liveScope.ScopeID)
	}
	dec := EvaluateEffectiveAction(EffectiveActionInput{
		PilotMode:           NormalizePilotMode(string(liveScope.PilotMode)),
		LeavePolicy:         liveScope.LeavePolicy,
		AllowOnLockScreen:   liveScope.AllowOnLockScreen,
		InForeground:        liveInFg,
		ScreenLocked:        liveLocked,
		SystemSuspended:     liveSuspended,
		ExplicitlyPaused:    liveScope.ExplicitlyPaused || liveScope.PausedTasks[req.TaskID] != "",
		Revoked:             liveScope.AuthState == "revoked",
		GrantActive:         liveScope.AuthState == "active" || liveScope.AuthState == "degraded_sse",
		PanelPolicyAllows:   panelOK,
		Action:              action,
		IsNewClaim:          action == "claim",
		TaskID:              req.TaskID,
		ExecutionID:         execID,
		ExecutionCycle:      execCycle,
		FrozenClaimedCycles: liveScope.FrozenClaimedCycles,
		OutboundCandidate:   outboundCand,
		ApprovedOutbound:    liveApproved,
		Now:                 r.now(),
	})
	if !dec.Allowed {
		return ScopeRecord{}, StandaloneGrantDoc{}, errors.New("delivery: " + strings.Join(dec.BlockedReasons, ","))
	}
	return liveScope, grant, nil
}

// StepTask runs one deterministic, fresh-re-read, mode-and-leave-gated AD2-AD6 tick
// for either a specific task or a project-wide scan (unfinished runs first, then paginated C02).
func (r *StandaloneRunner) StepTask(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error) {
	sc := req.Scope
	if os.Getenv("ALMA_DISABLE_COLLAB_AVATAR") == "1" || os.Getenv("ALMA_DISABLE_COLLAB_AVATAR_EXEC") == "1" {
		return TaskStepOutcome{State: "Paused", Action: "kill_switch", BlockedReason: "EXECUTION_DISABLED"}, nil
	}
	if sc.AuthState == "revoked" || sc.AuthState == "expired" || sc.ExplicitlyPaused {
		return TaskStepOutcome{State: "Paused", Action: "scope_inactive", BlockedReason: firstNonEmpty(sc.PausedReason, sc.AuthState)}, nil
	}

	// 1. P0-1: Grant file MUST exist, be readable, Active, unexpired, and scope-matched!
	grant, hasGrantFile, gerr := loadFreshGrant(sc.GrantRef)
	if gerr != nil {
		return TaskStepOutcome{State: "Paused", Action: "grant_read_failed", BlockedReason: "grant_unreadable"}, nil
	}
	if reason, ok := r.validateGrantForScope(sc, req.TaskID, grant, hasGrantFile); !ok {
		return TaskStepOutcome{State: "Paused", Action: "grant_invalid", BlockedReason: reason}, nil
	}
	// Apply strict disk-grant intersection immediately so out-of-band downgrades/narrowings
	// take effect on the very next step even when server-go sync failed (P12-09a / B03 / B08 / B14).
	effSc, diskNarrowed := intersectScopeWithDiskGrant(sc, grant)
	sc = effSc
	req.Scope = effSc
	if diskNarrowed {
		req.ApprovedOutbound = nil
		if r.cfg.Store != nil {
			_ = r.cfg.Store.Update(func(st *StoreSnapshot) error {
				if cur, ok := st.Scopes[sc.ScopeID]; ok {
					cur.PilotMode = sc.PilotMode
					cur.LeavePolicy = sc.LeavePolicy
					cur.AllowOnLockScreen = sc.AllowOnLockScreen
					if sc.Task != "" {
						cur.Task = sc.Task
					}
					cur.PendingApproval = nil
					st.Scopes[sc.ScopeID] = cur
				}
				return nil
			})
		}
	}

	// 2. Acquire real single-project non-manage MCP credential & verify whoami.
	ag, err := r.cfg.Bridge.LoadAgentForScope(sc.Panel, sc.User, sc.Project)
	if err != nil {
		return TaskStepOutcome{State: "Paused", Action: "session_unavailable", BlockedReason: "session_unavailable"}, nil
	}
	call := func(c context.Context, name string, args, out any) error {
		return r.cfg.Bridge.CallMCP(c, ag, name, args, out)
	}
	if err := r.cfg.Bridge.VerifyToken(ctx, call, sc.User, sc.Project); err != nil {
		return TaskStepOutcome{State: "Paused", Action: "token_invalid", BlockedReason: "token_invalid"}, nil
	}

	// 3. Project-wide scan when TaskID == "": scan unfinished local runs FIRST, then paginated C02.
	// P0-1: If grant narrows to single task, ONLY that task may be scanned!
	// P1-1 & B10/P12-11a: Never abort task B because task A failed AND preserve EVERY task outcome
	// (including billing on failure) via ExtraOutcomes so zero approvals/receipts/PRs/costs are dropped!
	taskID := req.TaskID
	if taskID == "" {
		var candidates []string
		if grant.Task != "" {
			candidates = []string{grant.Task}
		} else {
			var derr error
			candidates, derr = r.discoverProjectCandidates(ctx, call, sc)
			if derr != nil {
				return TaskStepOutcome{State: "Paused", Action: "discover_failed", BlockedReason: "discover_failed"}, derr
			}
		}
		if len(candidates) == 0 {
			return TaskStepOutcome{State: "Idle", Action: "no_candidates"}, nil
		}
		var allOutcomes []TaskStepOutcome
		var bestIdx = -1
		var firstErr error
		anySucceeded := false
		for _, tid := range candidates {
			if sc.PausedTasks[tid] != "" {
				continue
			}
			if grant.Task != "" && grant.Task != tid {
				continue
			}
			subReq := req
			subReq.TaskID = tid
			out, serr := r.stepSingleTask(ctx, call, subReq, grant)
			out.TaskID = tid
			if serr != nil {
				if firstErr == nil {
					firstErr = serr
				}
				if out.BillingEvent != nil || out.NeedsApproval != nil || out.ApprovedReceipt != nil || out.PullRequestEvent != nil {
					allOutcomes = append(allOutcomes, out)
				}
				continue
			}
			anySucceeded = true
			allOutcomes = append(allOutcomes, out)
			idx := len(allOutcomes) - 1
			if bestIdx < 0 || out.ApprovedReceipt != nil || out.NeedsApproval != nil || out.ObservePlan != nil || out.ExecutionID != "" {
				bestIdx = idx
			}
		}
		if len(allOutcomes) == 0 {
			if firstErr != nil {
				return TaskStepOutcome{}, firstErr
			}
			return TaskStepOutcome{State: "Idle", Action: "no_candidates"}, nil
		}
		if bestIdx < 0 {
			bestIdx = 0
		}
		best := allOutcomes[bestIdx]
		for i, o := range allOutcomes {
			if i == bestIdx {
				continue
			}
			best.ExtraOutcomes = append(best.ExtraOutcomes, o)
		}
		if !anySucceeded && firstErr != nil {
			return best, firstErr
		}
		return best, nil
	}

	out, serr := r.stepSingleTask(ctx, call, req, grant)
	out.TaskID = taskID
	return out, serr
}

func (r *StandaloneRunner) discoverProjectCandidates(ctx context.Context, call MCPCallFn, sc ScopeRecord) ([]string, error) {
	var tasks []string
	seen := map[string]bool{}
	runsDir := filepath.Join(r.cfg.StoreDir, "runs")
	if entries, err := os.ReadDir(runsDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
				continue
			}
			rec, ok, rerr := loadStandaloneRun(filepath.Join(runsDir, e.Name()))
			if rerr != nil || !ok {
				continue
			}
			if rec.Panel == sc.Panel && rec.User == sc.User && rec.Project == sc.Project &&
				(sc.DeviceID == "" || rec.DeviceID == sc.DeviceID) && rec.LocalState != "Completed" && rec.Task != "" {
				if !seen[rec.Task] {
					tasks = append(tasks, rec.Task)
					seen[rec.Task] = true
				}
			}
		}
	}
	args := map[string]any{"projectId": sc.Project, "limit": 50}
	for {
		var page struct {
			Items []struct {
				ProjectID string `json:"projectId"`
				TaskID    string `json:"taskId"`
			} `json:"items"`
			NextCursor *string `json:"nextCursor"`
		}
		if err := call(ctx, "list_ready_assignments", args, &page); err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			if item.ProjectID == sc.Project && item.TaskID != "" && !seen[item.TaskID] {
				tasks = append(tasks, item.TaskID)
				seen[item.TaskID] = true
			}
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			break
		}
		args["cursor"] = *page.NextCursor
	}
	return tasks, nil
}

type adPolicyEnvelope struct {
	SchemaVersion     int         `json:"schemaVersion"`
	ProjectID         string      `json:"projectId"`
	TaskID            string      `json:"taskId"`
	TaskVersion       json.Number `json:"taskVersion"`
	AssignmentVersion json.Number `json:"assignmentVersion"`
	Deliverable       string      `json:"deliverable"`
	ExecutionEnabled  bool        `json:"executionEnabled"`
	BoundRepository   *string     `json:"boundRepository"`
	Policy            *struct {
		Mode                      string              `json:"mode"`
		PolicyVersion             json.Number         `json:"policyVersion"`
		AssignmentVersion         json.Number         `json:"assignmentVersion"`
		DispatcherID              *string             `json:"dispatcherId"`
		ExecutorMemberID          *string             `json:"executorMemberId"`
		Deliverable               string              `json:"deliverable"`
		Timing                    string              `json:"timing"`
		AcceptanceCriteria        []string            `json:"acceptanceCriteria"`
		AllowedActions            []string            `json:"allowedActions"`
		BindingID                 *string             `json:"bindingId"`
		RepositoryID              *json.Number        `json:"repositoryId"`
		TargetBranch              *string             `json:"targetBranch"`
		RequiredPullSlots         []map[string]string `json:"requiredPullSlots"`
		CheckMode                 string              `json:"checkMode"`
		PausedForExternalConflict bool                `json:"pausedForExternalConflict"`
	} `json:"policy"`
}

type adExecView struct {
	ExecutionID      string      `json:"executionId"`
	ExecutionCycle   json.Number `json:"executionCycle"`
	ExecutionVersion json.Number `json:"executionVersion"`
	TaskVersion      json.Number `json:"taskVersion"`
	MemberID         string      `json:"memberId"`
	DeviceID         string      `json:"deviceId"`
	LeaseGeneration  json.Number `json:"leaseGeneration"`
	LeaseExpiresAt   string      `json:"leaseExpiresAt"`
	State            string      `json:"state"`
	RevisionRound    int         `json:"revisionRound"`
	BlockedReasons   []string    `json:"blockedReasons"`
	HumanTakenOver   bool        `json:"humanTakenOver"`
}

type adExecDetail struct {
	SchemaVersion         int         `json:"schemaVersion"`
	ProjectID             string      `json:"projectId"`
	TaskID                string      `json:"taskId"`
	TaskVersion           json.Number `json:"taskVersion"`
	TaskState             string      `json:"taskState"`
	CurrentExecutionCycle json.Number `json:"currentExecutionCycle"`
	SubmissionID          string      `json:"submissionId,omitempty"`
	LatestSubmissionID    string      `json:"latestSubmissionId,omitempty"`
	Submissions           []struct {
		SubmissionID string `json:"submissionId"`
		ID           string `json:"id"`
	} `json:"submissions,omitempty"`
	Execution *adExecView `json:"execution"`
	Pulls     []struct {
		PullBindingID string      `json:"pullBindingId"`
		Number        json.Number `json:"number"`
		SourceBranch  string      `json:"sourceBranch"`
		TargetBranch  string      `json:"targetBranch"`
		HeadSHA       string      `json:"headSha"`
	} `json:"pulls"`
	ServerTime string `json:"serverTime"`
}

func resolveDetailSubmissionID(d *adExecDetail) string {
	if d == nil {
		return ""
	}
	if s := strings.TrimSpace(d.LatestSubmissionID); s != "" {
		return s
	}
	if s := strings.TrimSpace(d.SubmissionID); s != "" {
		return s
	}
	for i := len(d.Submissions) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(d.Submissions[i].SubmissionID); s != "" {
			return s
		}
		if s := strings.TrimSpace(d.Submissions[i].ID); s != "" {
			return s
		}
	}
	return ""
}

type adDeliveryEvidencePayload struct {
	EvidenceVersion json.Number `json:"evidenceVersion"`
	Digest          string      `json:"digest"`
	Complete        bool        `json:"complete"`
	BlockedReasons  []string    `json:"blockedReasons"`
	Pulls           []struct {
		PullBindingID string `json:"pullBindingId"`
		HeadSHA       string `json:"headSha"`
	} `json:"pulls"`
	Checks []ADCheckRun `json:"checks"`
}

type adDeliveryEvidenceResp struct {
	Current *adDeliveryEvidencePayload `json:"current"`
}

func (r *StandaloneRunner) stepSingleTask(ctx context.Context, call MCPCallFn, req TaskStepRequest, grant StandaloneGrantDoc) (TaskStepOutcome, error) {
	sc := req.Scope
	taskID := req.TaskID
	mode := NormalizePilotMode(string(sc.PilotMode))
	now := r.now()

	if grant.Task != "" && grant.Task != taskID {
		return TaskStepOutcome{State: "Paused", Action: "task_scope_mismatch", BlockedReason: "task_scope_mismatch"}, nil
	}

	// 1. Authoritative C01 policy & C04 execution state re-read.
	var pol adPolicyEnvelope
	if err := call(ctx, "get_delivery_policy", map[string]any{"projectId": sc.Project, "taskId": taskID}, &pol); err != nil {
		return TaskStepOutcome{State: "Paused", Action: "policy_read_failed", BlockedReason: "policy_unverified"}, err
	}
	if pol.SchemaVersion != 1 || !pol.ExecutionEnabled || pol.Policy == nil || pol.Policy.Mode != "Agent" || pol.Policy.PausedForExternalConflict {
		reason := "EXECUTION_DISABLED"
		if pol.SchemaVersion != 1 {
			reason = "unsupported_schema_version"
		} else if pol.Policy != nil && pol.Policy.Mode != "Agent" {
			reason = "policy_mode_manual"
		} else if pol.Policy != nil && pol.Policy.PausedForExternalConflict {
			reason = "POLICY_CONFLICT"
		}
		return TaskStepOutcome{State: "WaitingAuthorization", Action: "policy_blocked", BlockedReason: reason}, nil
	}
	if pol.Policy.ExecutorMemberID != nil && *pol.Policy.ExecutorMemberID != "" && *pol.Policy.ExecutorMemberID != sc.User {
		return TaskStepOutcome{State: "Paused", Action: "executor_mismatch", BlockedReason: "executor_mismatch"}, nil
	}
	if len(grant.AllowedDispatchers) > 0 && pol.Policy.DispatcherID != nil && *pol.Policy.DispatcherID != "" &&
		!slices.Contains(grant.AllowedDispatchers, *pol.Policy.DispatcherID) {
		return TaskStepOutcome{State: "Paused", Action: "dispatcher_denied", BlockedReason: "dispatcher_not_allowed"}, nil
	}

	var detail adExecDetail
	if err := call(ctx, "get_task_execution", map[string]any{"projectId": sc.Project, "taskId": taskID}, &detail); err != nil {
		return TaskStepOutcome{State: "Paused", Action: "execution_read_failed", BlockedReason: "execution_unverified"}, err
	}

	// 2. Observe mode: strictly read-only preview — ZERO claims, ZERO model calls, ZERO commands, ZERO writes!
	if mode == PilotObserve {
		blocked := []string{"pilot_mode_observe"}
		if detail.TaskState == "Locked" {
			blocked = append(blocked, "task_locked")
		}
		plan := ObservePlan{
			TaskID:         taskID,
			TaskVersion:    pol.TaskVersion.String(),
			PlannedSteps:   append([]string{"read_policy", "inspect_execution"}, pol.Policy.AllowedActions...),
			BlockedReasons: blocked,
			ObservedAt:     now.Format(time.RFC3339),
		}
		return TaskStepOutcome{
			State:         "ObservePreview",
			Action:        "observe_preview",
			BlockedReason: "pilot_mode_observe",
			ObservePlan:   &plan,
		}, nil
	}

	// 3. Load durable run record (full 64-hex SHA-256 with legacy 32-hex migration) & reconcile PendingOp FIRST (B04/B13).
	rec, exists, runPath, err := r.loadRunWithMigration(sc.Panel, sc.User, sc.Project, taskID)
	if err != nil {
		return TaskStepOutcome{State: "Paused", Action: "run_corrupt", BlockedReason: "run_corrupt"}, err
	}
	if !exists {
		rec = StandaloneRunRecord{
			GrantID:    firstNonEmpty(grant.GrantID, sc.ScopeID),
			Panel:      sc.Panel,
			User:       sc.User,
			Project:    sc.Project,
			Task:       taskID,
			DeviceID:   sc.DeviceID,
			LocalState: "WaitingAuthorization",
			UpdatedAt:  now.Format(time.RFC3339),
		}
	}
	rec.PolicyVersion = pol.Policy.PolicyVersion.String()
	saveRun := func(state, action, blocked string) error {
		rec.LocalState = state
		if action != "" {
			rec.LastAction = action
		}
		rec.BlockedReason = blocked
		rec.UpdatedAt = r.now().Format(time.RFC3339)
		return r.persistRun(runPath, rec)
	}

	if rec.PendingOp != nil {
		stopped, rerr := r.reconcilePendingOp(ctx, call, sc, grant, &pol, &detail, &rec, runPath)
		if rerr != nil || stopped {
			return TaskStepOutcome{
				State:          rec.LocalState,
				Action:         rec.LastAction,
				BlockedReason:  rec.BlockedReason,
				ExecutionID:    rec.ExecutionID,
				ExecutionCycle: rec.ExecutionCycle,
				PendingOpType:  pendingOpTypeOf(rec.PendingOp),
			}, rerr
		}
		detail = adExecDetail{}
		if err := call(ctx, "get_task_execution", map[string]any{"projectId": sc.Project, "taskId": taskID}, &detail); err != nil {
			return TaskStepOutcome{State: "Paused", BlockedReason: "execution_unverified"}, err
		}
	}

	// 4. Handle terminal / external waiting task states.
	switch detail.TaskState {
	case "Locked":
		_ = saveRun("WaitingAuthorization", "task_locked", "task_locked")
		return TaskStepOutcome{State: "WaitingAuthorization", Action: "task_locked", BlockedReason: "task_locked", WaitingExternal: true}, nil
	case "Done":
		// P1-3 / B21: Verify Done belongs to the SAME project, task, valid version, valid execution,
		// and SAME execution cycle before emitting receipt or Room projection!
		cyc, _ := detail.CurrentExecutionCycle.Int64()
		tvStr := strings.TrimSpace(detail.TaskVersion.String())
		if detail.ProjectID != sc.Project || detail.TaskID != taskID || tvStr == "" || cyc <= 0 {
			_ = saveRun("Paused", "done_metadata_mismatch", "done_metadata_mismatch")
			return TaskStepOutcome{State: "Paused", Action: "done_metadata_mismatch", BlockedReason: "done_metadata_mismatch"}, nil
		}
		if rec.ExecutionCycle > 0 && cyc != rec.ExecutionCycle {
			if perr := saveRun("Paused", "done_cycle_mismatch", "done_cycle_mismatch"); perr != nil {
				return TaskStepOutcome{State: "Paused", Action: "done_cycle_mismatch", BlockedReason: "persist_failed"}, perr
			}
			return TaskStepOutcome{State: "Paused", Action: "done_cycle_mismatch", BlockedReason: "done_cycle_mismatch"}, nil
		}
		if rec.ExecutionID == "" && detail.Execution != nil && detail.Execution.MemberID == sc.User && detail.Execution.DeviceID == sc.DeviceID {
			rec.ExecutionID = detail.Execution.ExecutionID
		}
		if r.cfg.CompleteGoalFn != nil {
			if strings.TrimSpace(rec.ExecutionID) == "" {
				_ = saveRun("Paused", "done_execution_missing", "done_execution_missing")
				return TaskStepOutcome{State: "Paused", Action: "done_execution_missing", BlockedReason: "done_execution_missing"}, nil
			}
			// P1-1 / B21: Freeze exact 64-hex receipt, executionId, cycle, and taskVersion BEFORE
			// the first outbound Room POST so lost-reply compensation reuses the exact original values
			// even if the panel's TaskVersion changes within the same Done cycle (preventing 409).
			if rec.PendingGoalCompletion == nil || rec.PendingGoalCompletion.TaskID != taskID || rec.PendingGoalCompletion.Cycle != cyc {
				rec.PendingGoalCompletion = &StandalonePendingGoalCompletion{
					ReceiptID:   frozenRoomReceiptID(sc.Panel, sc.User, sc.Project, taskID, rec.ExecutionID, cyc, tvStr),
					TaskID:      taskID,
					ExecutionID: rec.ExecutionID,
					Cycle:       cyc,
					TaskVersion: tvStr,
					CreatedAt:   now.Format(time.RFC3339),
				}
			}
			pg := *rec.PendingGoalCompletion
			if strings.TrimSpace(pg.ExecutionID) == "" {
				pg.ExecutionID = rec.ExecutionID
			}
			if strings.TrimSpace(pg.TaskVersion) == "" {
				pg.TaskVersion = tvStr
			}
			if len(pg.ReceiptID) != 64 {
				pg.ReceiptID = frozenRoomReceiptID(sc.Panel, sc.User, sc.Project, pg.TaskID, pg.ExecutionID, pg.Cycle, pg.TaskVersion)
			}
			rec.PendingGoalCompletion = &pg
			if perr := saveRun("CompletingGoal", "room_sync_pending", "room_sync_pending"); perr != nil {
				return TaskStepOutcome{State: "Paused", Action: "room_sync_persist_failed", BlockedReason: "persist_failed"}, perr
			}
			if cerr := r.cfg.CompleteGoalFn(ctx, sc, pg.TaskID, pg.ExecutionID, pg.Cycle, pg.TaskVersion, pg.ReceiptID); cerr != nil {
				return TaskStepOutcome{
					State:          "CompletingGoal",
					Action:         "room_sync_pending",
					BlockedReason:  "room_sync_pending",
					ExecutionID:    pg.ExecutionID,
					ExecutionCycle: pg.Cycle,
					PendingOpType:  "room.goal.complete",
				}, cerr
			}
			rec.PendingGoalCompletion = nil
		}
		doneReceipt := fmt.Sprintf("done_%s_%d", taskID, cyc)
		if perr := saveRun("Completed", "task_done", ""); perr != nil {
			return TaskStepOutcome{State: "CompletingGoal", Action: "completed_persist_failed", BlockedReason: "persist_failed"}, perr
		}
		return TaskStepOutcome{
			State:          "Completed",
			Action:         "task_done",
			ExecutionID:    rec.ExecutionID,
			ExecutionCycle: cyc,
			ApprovedReceipt: &RecapApprovedTask{
				Panel:          sc.Panel,
				User:           sc.User,
				ProjectID:      sc.Project,
				ProjectName:    sc.ProjectName,
				TaskID:         taskID,
				ExecutionCycle: cyc,
				ReceiptID:      doneReceipt,
				AvatarName:     sc.AvatarName,
				OccurredAt:     now.Format(time.RFC3339),
			},
		}, nil
	case "InReview":
		if detail.Execution != nil {
			adoptStandaloneExec(&rec, detail.Execution)
		}
		if rec.SubmissionID == "" {
			if sid := resolveDetailSubmissionID(&detail); sid != "" {
				rec.SubmissionID = sid
			}
		}
		_ = saveRun("WaitingReview", "awaiting_human_review", "")
		return TaskStepOutcome{
			State:           "WaitingReview",
			Action:          "awaiting_human_review",
			WaitingExternal: true,
			ExecutionID:     rec.ExecutionID,
			ExecutionCycle:  rec.ExecutionCycle,
		}, nil
	}

	// 5. Ready -> evaluate full P0-1 grant/policy intersection + mode/leave/lockScreen, verify C02, persist PendingOp, claim (C03).
	if detail.TaskState == "Ready" {
		panelOK, polReasons := validateGrantAndPolicyAction(sc, grant, &pol, detail.CurrentExecutionCycle.String(), "claim")
		if !panelOK {
			reason := strings.Join(polReasons, ",")
			_ = saveRun("Paused", "claim_authority_blocked", reason)
			return TaskStepOutcome{State: "Paused", Action: "claim_authority_blocked", BlockedReason: reason}, nil
		}
		dec := EvaluateEffectiveAction(EffectiveActionInput{
			PilotMode:           mode,
			LeavePolicy:         sc.LeavePolicy,
			AllowOnLockScreen:   sc.AllowOnLockScreen,
			InForeground:        req.InForeground,
			ScreenLocked:        req.ScreenLocked,
			SystemSuspended:     req.SystemSuspended,
			ExplicitlyPaused:    sc.ExplicitlyPaused || sc.PausedTasks[taskID] != "",
			Revoked:             sc.AuthState == "revoked",
			GrantActive:         sc.AuthState == "active" || sc.AuthState == "degraded_sse",
			PanelPolicyAllows:   panelOK,
			Action:              "claim",
			IsNewClaim:          true,
			TaskID:              taskID,
			FrozenClaimedCycles: sc.FrozenClaimedCycles,
			Now:                 now,
		})
		if !dec.Allowed {
			reason := strings.Join(dec.BlockedReasons, ",")
			_ = saveRun("Paused", "claim_policy_blocked", reason)
			return TaskStepOutcome{State: "Paused", Action: "claim_policy_blocked", BlockedReason: reason}, nil
		}
		found := false
		c02Args := map[string]any{"projectId": sc.Project, "limit": 50}
		for {
			var page struct {
				Items      []struct{ ProjectID, TaskID string } `json:"items"`
				NextCursor *string                              `json:"nextCursor"`
			}
			if err := call(ctx, "list_ready_assignments", c02Args, &page); err != nil {
				return TaskStepOutcome{State: rec.LocalState, BlockedReason: "c02_failed"}, err
			}
			for _, it := range page.Items {
				if it.ProjectID == sc.Project && it.TaskID == taskID {
					found = true
					break
				}
			}
			if found || page.NextCursor == nil || *page.NextCursor == "" {
				break
			}
			c02Args["cursor"] = *page.NextCursor
		}
		if !found {
			_ = saveRun("WaitingAuthorization", "not_in_ready_list", "not_ready_candidate")
			return TaskStepOutcome{State: "WaitingAuthorization", Action: "not_in_ready_list", BlockedReason: "not_ready_candidate"}, nil
		}

		// P0-2 / Round-2 #2: Verify real panel grantVersion (distinct from local policy version) & re-check live authority.
		if grant.GrantVersion <= 0 {
			_ = saveRun("Paused", "grant_version_invalid", "grant_version_invalid")
			return TaskStepOutcome{State: "Paused", Action: "grant_version_invalid", BlockedReason: "grant_version_invalid"}, nil
		}
		if sc.PanelGrantVersion > 0 && grant.GrantVersion != sc.PanelGrantVersion {
			_ = saveRun("Paused", "panel_grant_version_mismatch", "panel_grant_version_mismatch")
			return TaskStepOutcome{State: "Paused", Action: "panel_grant_version_mismatch", BlockedReason: "panel_grant_version_mismatch"}, nil
		}
		if _, _, verr := r.verifyLiveAuthority(ctx, req, &pol, "", mustInt64Num(detail.CurrentExecutionCycle), "claim", nil); verr != nil {
			_ = saveRun("Paused", "authority_changed_before_claim", verr.Error())
			return TaskStepOutcome{State: "Paused", Action: "authority_changed_before_claim", BlockedReason: verr.Error()}, nil
		}

		opID := newOpUUID()
		rec.PendingOp = &StandalonePendingOp{
			OperationID:   opID,
			OpType:        "task.execution.claim",
			RequestDigest: opRequestDigest(sc.Project, taskID, detail.TaskVersion.String(), pol.Policy.PolicyVersion.String()),
			CreatedAt:     now.Format(time.RFC3339),
		}
		// P0-3: Any persistence failure aborts BEFORE calling remote claim!
		if err := saveRun("WaitingAuthorization", "claiming", ""); err != nil {
			return TaskStepOutcome{State: "Paused", BlockedReason: "persist_failed"}, err
		}
		tv, _ := detail.TaskVersion.Int64()
		pv, _ := pol.Policy.PolicyVersion.Int64()
		av, _ := pol.Policy.AssignmentVersion.Int64()
		var claimed struct {
			Execution adExecView `json:"execution"`
		}
		panelGV := sc.PanelGrantVersion
		if panelGV <= 0 {
			panelGV = grant.GrantVersion
		}
		if err := call(ctx, "claim_task_execution", map[string]any{
			"projectId":                 sc.Project,
			"taskId":                    taskID,
			"operationId":               opID,
			"expectedVersion":           tv,
			"expectedPolicyVersion":     pv,
			"expectedAssignmentVersion": av,
			"grantId":                   firstNonEmpty(grant.GrantID, sc.ScopeID),
			"grantVersion":              panelGV,
			"agentId":                   firstNonEmpty(grant.AgentID, "alma-avatar"),
			"deviceId":                  sc.DeviceID,
			"expiresAt":                 firstNonEmpty(grant.ExpiresAt, sc.GrantExpiresAt),
		}, &claimed); err != nil {
			if strings.Contains(err.Error(), "EXECUTION_TAKEN") {
				rec.PendingOp = nil
				_ = saveRun("ForeignOwned", "claim_lost", "EXECUTION_TAKEN")
				return TaskStepOutcome{State: "ForeignOwned", Action: "claim_lost", BlockedReason: "EXECUTION_TAKEN"}, nil
			}
			// Keep PendingOp persisted for strict C11 reconciliation on next tick!
			return TaskStepOutcome{State: "WaitingAuthorization", Action: "claim_pending_reconcile", BlockedReason: err.Error(), PendingOpType: "task.execution.claim"}, err
		}
		rec.PendingOp = nil
		adoptStandaloneExec(&rec, &claimed.Execution)
		// Dual-side contract (#5 B02-B09): ONLY hold at Preparing checkpoint when explicitly
		// requested via sc.PreparingCheckpoint == true; production default continues automatically
		// into authorized local development without requiring a second event or manual nudge.
		holdPreparing := sc.PreparingCheckpoint
		rec.PreparingCheckpoint = holdPreparing
		if err := saveRun("Preparing", "claimed", ""); err != nil {
			return TaskStepOutcome{State: "Paused", BlockedReason: "persist_failed"}, err
		}
		return TaskStepOutcome{
			State:            "Preparing",
			Action:           "claimed",
			ContinueLocal:    !holdPreparing,
			ExecutionID:      rec.ExecutionID,
			ExecutionCycle:   rec.ExecutionCycle,
			ExecutionVersion: rec.ExecutionVersion,
			LeaseGeneration:  rec.LeaseGeneration,
		}, nil
	}

	// 6. InProgress: P0-4 strict ownership (Member + Device match; NO Paused loophole!).
	if detail.Execution == nil {
		_ = saveRun("WaitingAuthorization", "missing_execution", "execution_missing")
		return TaskStepOutcome{State: "WaitingAuthorization", BlockedReason: "execution_missing"}, nil
	}
	if detail.Execution.MemberID != sc.User || detail.Execution.DeviceID != sc.DeviceID {
		_ = saveRun("ForeignOwned", "foreign_executor", "EXECUTION_TAKEN")
		return TaskStepOutcome{State: "ForeignOwned", BlockedReason: "EXECUTION_TAKEN"}, nil
	}
	if detail.Execution.HumanTakenOver {
		_ = saveRun("Paused", "human_takeover", "human_takeover")
		return TaskStepOutcome{State: "Paused", BlockedReason: "human_takeover"}, nil
	}
	adoptStandaloneExec(&rec, detail.Execution)

	// Adopt already-bound PR if server has one and verify head consistency.
	if rec.PullNumber == "" && len(detail.Pulls) > 0 {
		rec.PullBindingID = detail.Pulls[0].PullBindingID
		rec.PullNumber = detail.Pulls[0].Number.String()
		rec.HeadSHA = detail.Pulls[0].HeadSHA
		rec.BoundHeadSHA = detail.Pulls[0].HeadSHA
		rec.BranchName = detail.Pulls[0].SourceBranch
	}

	// Setup or sync per-execution C05 serializer with full executionVersion & leaseGeneration (P0-4).
	ser := req.Serializer
	if ser == nil {
		ser = NewExecutionSerializer(ExecutionLeaseState{
			ExecutionID:      rec.ExecutionID,
			ExecutionCycle:   rec.ExecutionCycle,
			ExecutionVersion: rec.ExecutionVersion,
			LeaseGeneration:  rec.LeaseGeneration,
		}, DefaultSafetyMargin, r.cfg.NowFn)
	}
	if srvTime, err1 := time.Parse(time.RFC3339, detail.ServerTime); err1 == nil {
		if expTime, err2 := time.Parse(time.RFC3339, detail.Execution.LeaseExpiresAt); err2 == nil {
			ser.SyncServerTime(srvTime, expTime)
		}
	}

	renewFn := func(cur ExecutionLeaseState) (int64, int64, time.Time, time.Time, error) {
		var renewed struct {
			Execution  adExecView `json:"execution"`
			ServerTime string     `json:"serverTime"`
		}
		rerr := call(ctx, "renew_execution_lease", map[string]any{
			"projectId":                sc.Project,
			"taskId":                   taskID,
			"operationId":              newOpUUID(),
			"executionId":              cur.ExecutionID,
			"executionCycle":           cur.ExecutionCycle,
			"leaseGeneration":          cur.LeaseGeneration,
			"deviceId":                 sc.DeviceID,
			"expectedExecutionVersion": cur.ExecutionVersion,
		}, &renewed)
		if rerr != nil {
			return 0, 0, time.Time{}, time.Time{}, rerr
		}
		adoptStandaloneExec(&rec, &renewed.Execution)
		st, _ := time.Parse(time.RFC3339, renewed.ServerTime)
		ex, _ := time.Parse(time.RFC3339, renewed.Execution.LeaseExpiresAt)
		return rec.ExecutionVersion, rec.LeaseGeneration, st, ex, nil
	}

	// P0-4: Renew lease via C05 when approaching expiry AND NEVER ignore renewal failures!
	if rem := ser.Remaining(); rem > 0 && rem < 60*time.Second {
		if rerr := ser.Renew(ctx, renewFn); rerr != nil {
			_ = saveRun("Paused", "lease_renew_failed", "lease_lost:"+rerr.Error())
			return TaskStepOutcome{State: "Paused", Action: "lease_renew_failed", BlockedReason: "lease_lost"}, rerr
		}
	}

	// Check formal rejection when returning from WaitingReview to InProgress (P1-3 / AD5).
	if rec.LocalState == "WaitingReview" && detail.TaskState == "InProgress" && rec.SubmissionID != "" {
		revStarted, revErr := r.tryBeginFormalRejectionRevision(ctx, call, ser, req, sc, grant, &pol, &detail, &rec, runPath)
		if revErr != nil {
			return TaskStepOutcome{State: rec.LocalState, Action: rec.LastAction, BlockedReason: rec.BlockedReason, ExecutionID: rec.ExecutionID, ExecutionCycle: rec.ExecutionCycle}, revErr
		}
		if revStarted {
			return TaskStepOutcome{State: "Revising", Action: rec.LastAction, ContinueLocal: true, ExecutionID: rec.ExecutionID, ExecutionCycle: rec.ExecutionCycle, ExecutionVersion: rec.ExecutionVersion, LeaseGeneration: rec.LeaseGeneration}, nil
		}
	}

	// Populate Link / Text candidate fields from authorized grant input if provided (B20).
	if rec.CandidateLink == "" && strings.TrimSpace(grant.CandidateLink) != "" {
		rec.CandidateLink = strings.TrimSpace(grant.CandidateLink)
	}
	if rec.CandidateNote == "" && strings.TrimSpace(grant.CandidateNote) != "" {
		rec.CandidateNote = strings.TrimSpace(grant.CandidateNote)
	}

	// B20 / P12-09a: For Files deliverable, freeze attachment manifest + per-file SHA-256
	// BEFORE requesting Assisted outbound approval so any post-approval file tampering
	// immediately invalidates the old approval.
	var filesManifestDigest, filesManifestSummary string
	if pol.Deliverable == "Files" {
		mDigest, mSummary, mErr := r.freezeFilesManifest(grant, &rec, runPath)
		if mErr != nil {
			_ = saveRun("Paused", "files_manifest_failed", mErr.Error())
			return TaskStepOutcome{State: "Paused", Action: "files_manifest_failed", BlockedReason: mErr.Error()}, mErr
		}
		filesManifestDigest = mDigest
		filesManifestSummary = mSummary
	}

	// Determine next action and enforce full P0-1 grant/policy intersection + PilotMode/LeavePolicy/LockScreen/Assisted Outbound Binding.
	nextAction, outboundCand := r.classifyNextAction(sc, rec, pol.Deliverable, filesManifestDigest, filesManifestSummary)
	panelOK, polReasons := validateGrantAndPolicyAction(sc, grant, &pol, fmt.Sprint(rec.ExecutionCycle), nextAction)
	if !panelOK {
		reason := strings.Join(polReasons, ",")
		_ = saveRun("Paused", "authority_blocked", reason)
		return TaskStepOutcome{State: "Paused", Action: "authority_blocked", BlockedReason: reason}, nil
	}
	dec := EvaluateEffectiveAction(EffectiveActionInput{
		PilotMode:           mode,
		LeavePolicy:         sc.LeavePolicy,
		AllowOnLockScreen:   sc.AllowOnLockScreen,
		InForeground:        req.InForeground,
		ScreenLocked:        req.ScreenLocked,
		SystemSuspended:     req.SystemSuspended,
		ExplicitlyPaused:    sc.ExplicitlyPaused || sc.PausedTasks[taskID] != "",
		Revoked:             sc.AuthState == "revoked",
		GrantActive:         sc.AuthState == "active" || sc.AuthState == "degraded_sse",
		PanelPolicyAllows:   panelOK,
		Action:              nextAction,
		IsNewClaim:          false,
		TaskID:              taskID,
		ExecutionID:         rec.ExecutionID,
		ExecutionCycle:      rec.ExecutionCycle,
		FrozenClaimedCycles: sc.FrozenClaimedCycles,
		OutboundCandidate:   outboundCand,
		ApprovedOutbound:    req.ApprovedOutbound,
		Now:                 now,
	})
	if !dec.Allowed {
		if dec.NeedsOutboundApproval && outboundCand != nil {
			pa := *outboundCand
			pa.ApprovalID = fmt.Sprintf("appr_%s_%s", taskID, pa.Fingerprint()[:12])
			pa.CreatedAt = now.Format(time.RFC3339)
			pa.Status = "pending"
			_ = saveRun(rec.LocalState, "awaiting_outbound_confirmation", strings.Join(dec.BlockedReasons, ","))
			return TaskStepOutcome{
				State:          "WaitingOutboundApproval",
				Action:         "awaiting_outbound_confirmation",
				BlockedReason:  strings.Join(dec.BlockedReasons, ","),
				NeedsApproval:  &pa,
				ExecutionID:    rec.ExecutionID,
				ExecutionCycle: rec.ExecutionCycle,
			}, nil
		}
		reason := strings.Join(dec.BlockedReasons, ",")
		_ = saveRun("Paused", "policy_blocked", reason)
		return TaskStepOutcome{State: "Paused", Action: "policy_blocked", BlockedReason: reason}, nil
	}

	// Non-code deliverable path (AD6: Files/Link/Text -> formal evidence + C05 submit_execution, ZERO Git).
	if pol.Deliverable == "Files" || pol.Deliverable == "Link" || pol.Deliverable == "Text" {
		return r.stepNonCode(ctx, call, ser, req, sc, grant, &pol, &detail, &rec, runPath, outboundCand)
	}

	// Code deliverable state machine (AD3-AD5).
	switch rec.LocalState {
	case "WaitingAuthorization", "Claimed", "Preparing":
		// Round-2 #3: Hold Preparing checkpoint across passive periodic rechecks with ZERO model calls.
		if rec.LocalState == "Preparing" && rec.PreparingCheckpoint && isPeriodicRecheckReason(req.TriggerReason) {
			return TaskStepOutcome{
				State:            "Preparing",
				Action:           "preparing_checkpoint_held",
				ContinueLocal:    false,
				ExecutionID:      rec.ExecutionID,
				ExecutionCycle:   rec.ExecutionCycle,
				ExecutionVersion: rec.ExecutionVersion,
				LeaseGeneration:  rec.LeaseGeneration,
			}, nil
		}
		rec.PreparingCheckpoint = false
		if err := r.stepPrepareWorktree(ctx, sc, grant, &pol, &rec, runPath); err != nil {
			_ = saveRun("Paused", "prepare_failed", err.Error())
			return TaskStepOutcome{State: "Paused", Action: "prepare_failed", BlockedReason: err.Error()}, err
		}
		_ = saveRun("Developing", "worktree_ready", "")
		_ = r.reportProgressSerialized(ctx, call, ser, sc, taskID, &rec, "Developing", "worktree_ready", nil)
		return TaskStepOutcome{State: "Developing", Action: "worktree_ready", ContinueLocal: true, ExecutionID: rec.ExecutionID, ExecutionCycle: rec.ExecutionCycle, ExecutionVersion: rec.ExecutionVersion, LeaseGeneration: rec.LeaseGeneration}, nil

	case "Developing", "Revising":
		if rec.LocalState == "Revising" && rec.NeedsRepairBranch {
			if err := r.stepPrepareRepairBranch(ctx, sc, grant, &pol, &rec, runPath); err != nil {
				_ = saveRun("Paused", "repair_prepare_failed", err.Error())
				return TaskStepOutcome{State: "Paused", Action: "repair_prepare_failed", BlockedReason: err.Error()}, err
			}
			rec.NeedsRepairBranch = false
		}
		// P0-4: Run independent C05 lease renewal maintenance loop across long model call!
		devCtx, devCancel := context.WithCancel(ctx)
		ser.SetCancel(devCancel)
		stopMaint := ser.StartMaintenanceLoop(devCtx, r.cfg.RenewCadence, renewFn)
		billingEv, err := r.stepDevelopScoped(devCtx, call, ser, req, sc, grant, &pol, &rec, runPath)
		stopMaint()
		devCancel()
		if err != nil {
			_ = saveRun("Paused", "develop_failed", err.Error())
			return TaskStepOutcome{State: "Paused", Action: "develop_failed", BlockedReason: err.Error(), BillingEvent: billingEv}, err
		}
		_ = saveRun("Testing", "edits_applied", "")
		return TaskStepOutcome{State: "Testing", Action: "edits_applied", ContinueLocal: true, ExecutionID: rec.ExecutionID, ExecutionCycle: rec.ExecutionCycle, ExecutionVersion: rec.ExecutionVersion, LeaseGeneration: rec.LeaseGeneration, BillingEvent: billingEv}, nil

	case "Testing":
		// P0-4: Run independent C05 lease renewal maintenance loop across long test execution!
		testCtx, testCancel := context.WithCancel(ctx)
		ser.SetCancel(testCancel)
		stopMaint := ser.StartMaintenanceLoop(testCtx, r.cfg.RenewCadence, renewFn)
		err := r.stepRunTests(testCtx, ser, req, grant, &pol, &rec, runPath)
		stopMaint()
		testCancel()
		if err != nil {
			_ = saveRun("Paused", "local_tests_failed", "local_tests_failed")
			_ = r.reportProgressSerialized(ctx, call, ser, sc, taskID, &rec, "Paused", "local_tests_failed", []string{"local_tests_failed"})
			return TaskStepOutcome{State: "Paused", Action: "local_tests_failed", BlockedReason: "local_tests_failed"}, err
		}
		_ = saveRun("Publishing", "tests_passed", "")
		_ = r.reportProgressSerialized(ctx, call, ser, sc, taskID, &rec, "Publishing", "tests_passed", nil)
		return TaskStepOutcome{State: "Publishing", Action: "tests_passed", ContinueLocal: true, ExecutionID: rec.ExecutionID, ExecutionCycle: rec.ExecutionCycle, ExecutionVersion: rec.ExecutionVersion, LeaseGeneration: rec.LeaseGeneration}, nil

	case "Publishing":
		if err := r.stepPublishAndBindPR(ctx, call, ser, req, sc, grant, &pol, &detail, &rec, runPath, outboundCand); err != nil {
			return TaskStepOutcome{State: rec.LocalState, Action: "publish_failed", BlockedReason: err.Error(), PendingOpType: pendingOpTypeOf(rec.PendingOp)}, err
		}
		_ = saveRun("WaitingCI", "pull_bound", "")
		return TaskStepOutcome{
			State:            "WaitingCI",
			Action:           "pull_bound",
			WaitingExternal:  true,
			ExecutionID:      rec.ExecutionID,
			ExecutionCycle:   rec.ExecutionCycle,
			ExecutionVersion: rec.ExecutionVersion,
			LeaseGeneration:  rec.LeaseGeneration,
			PullRequestEvent: &RecapPullRequest{
				Panel:        sc.Panel,
				User:         sc.User,
				ProjectID:    sc.Project,
				ProjectName:  sc.ProjectName,
				RepositoryID: ptrNumStrLocal(pol.Policy.RepositoryID),
				PRNumber:     rec.PullNumber,
				TaskID:       taskID,
				HeadSHA:      rec.HeadSHA,
				AvatarName:   sc.AvatarName,
				UpdatedAt:    r.now().Format(time.RFC3339),
			},
		}, nil

	case "WaitingCI", "WaitingMerge", "WaitingDeployment", "Submitting":
		return r.stepEvidenceAndSubmit(ctx, call, ser, req, sc, grant, &pol, &detail, &rec, runPath, outboundCand)
	}

	return TaskStepOutcome{State: rec.LocalState, Action: rec.LastAction, ExecutionID: rec.ExecutionID, ExecutionCycle: rec.ExecutionCycle, ExecutionVersion: rec.ExecutionVersion, LeaseGeneration: rec.LeaseGeneration}, nil
}

func (r *StandaloneRunner) freezeFilesManifest(grant StandaloneGrantDoc, rec *StandaloneRunRecord, runPath string) (string, string, error) {
	if len(grant.WritablePaths) == 0 && len(rec.StagedFiles) == 0 {
		return "", "", errors.New("delivery: Files deliverable requires writablePaths")
	}
	root := firstNonEmpty(grant.WorkspacePath, grant.WorkspaceRootPath)
	if root == "" {
		return "", "", errors.New("delivery: workspace directory missing for Files deliverable")
	}
	if len(rec.StagedFiles) == 0 {
		paths := append([]string(nil), grant.WritablePaths...)
		slices.Sort(paths)
		for _, rel := range paths {
			norm := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(rel, "\\", "/")))
			if strings.HasPrefix(norm, "../") || strings.HasPrefix(norm, "/") || norm == "." {
				return "", "", fmt.Errorf("delivery: out-of-scope file path: %s", rel)
			}
			full := filepath.Join(root, filepath.FromSlash(norm))
			st, err := os.Lstat(full)
			if err != nil || st.Mode()&os.ModeSymlink != 0 || st.IsDir() || st.Size() <= 0 || st.Size() > standaloneMaxNonCodeFileBytes {
				return "", "", fmt.Errorf("delivery: invalid deliverable file %s", norm)
			}
			data, err := os.ReadFile(full)
			if err != nil {
				return "", "", err
			}
			sum := sha256.Sum256(data)
			rec.StagedFiles = append(rec.StagedFiles, StandaloneStagedFile{
				RelPath:       norm,
				Name:          filepath.Base(norm),
				UploadID:      newOpUUID(),
				Size:          st.Size(),
				ContentSHA256: hex.EncodeToString(sum[:]),
			})
		}
		if err := r.persistRun(runPath, *rec); err != nil {
			return "", "", fmt.Errorf("delivery: persist frozen files manifest: %w", err)
		}
	}
	// Always compute live on-disk digest of the frozen manifest so any file edit
	// after freeze changes the digest and invalidates prior Assisted approval!
	digest, summary, err := computeLiveFilesManifestDigest(root, rec.StagedFiles)
	if err != nil {
		return "", "", err
	}
	return digest, summary, nil
}

func computeLiveFilesManifestDigest(root string, files []StandaloneStagedFile) (string, string, error) {
	sorted := append([]StandaloneStagedFile(nil), files...)
	slices.SortFunc(sorted, func(a, b StandaloneStagedFile) int {
		return strings.Compare(a.RelPath, b.RelPath)
	})
	var parts []string
	var summaryParts []string
	for _, sf := range sorted {
		full := filepath.Join(root, filepath.FromSlash(sf.RelPath))
		st, err := os.Lstat(full)
		if err != nil || st.Mode()&os.ModeSymlink != 0 || st.IsDir() || st.Size() <= 0 || st.Size() > standaloneMaxNonCodeFileBytes {
			return "", "", fmt.Errorf("delivery: invalid deliverable file %s", sf.RelPath)
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return "", "", err
		}
		sum := sha256.Sum256(data)
		actualSHA := hex.EncodeToString(sum[:])
		parts = append(parts, fmt.Sprintf("%s:%d:%s", sf.RelPath, len(data), actualSHA))
		summaryParts = append(summaryParts, fmt.Sprintf("%s(%s)", sf.Name, actualSHA[:12]))
	}
	mSum := sha256.Sum256([]byte("files-manifest-v1\x00" + strings.Join(parts, "\n")))
	return hex.EncodeToString(mSum[:]), strings.Join(summaryParts, ", "), nil
}

func (r *StandaloneRunner) classifyNextAction(sc ScopeRecord, rec StandaloneRunRecord, deliverable, filesManifestDigest, filesManifestSummary string) (string, *OutboundApprovalBinding) {
	if deliverable == "Files" || deliverable == "Link" || deliverable == "Text" {
		var digest, diffSummary string
		actions := []string{"submit_review"}
		switch deliverable {
		case "Files":
			digest = filesManifestDigest
			diffSummary = "files: " + filesManifestSummary
			actions = []string{"upload_files", "submit_review"}
		case "Link":
			sum := sha256.Sum256([]byte("link-v1\x00" + strings.TrimSpace(rec.CandidateLink) + "\x00" + strings.TrimSpace(rec.CandidateNote)))
			digest = hex.EncodeToString(sum[:])
			diffSummary = "link: " + strings.TrimSpace(rec.CandidateLink)
		case "Text":
			sum := sha256.Sum256([]byte("text-v1\x00" + strings.TrimSpace(rec.CandidateNote)))
			digest = hex.EncodeToString(sum[:])
			diffSummary = "note: " + strings.TrimSpace(rec.CandidateNote)
		}
		return "submit_review", &OutboundApprovalBinding{
			ScopeID: sc.ScopeID, TaskID: rec.Task, ExecutionID: rec.ExecutionID, ExecutionCycle: rec.ExecutionCycle,
			Target: deliverable, ArtifactDigest: digest, Actions: actions,
			GrantVersion: sc.GrantVersion, PolicyVersion: rec.PolicyVersion,
			DiffSummary: diffSummary,
		}
	}
	switch rec.LocalState {
	case "Developing", "Revising":
		return "call_model", nil
	case "Testing":
		return "run_tests", nil
	case "Publishing":
		digest := firstNonEmpty(rec.CommitSHA, rec.TestedSnapshotDigest)
		return "git_push", &OutboundApprovalBinding{
			ScopeID: sc.ScopeID, TaskID: rec.Task, ExecutionID: rec.ExecutionID, ExecutionCycle: rec.ExecutionCycle,
			Target: firstNonEmpty(rec.BranchName, sc.Project), ArtifactDigest: digest,
			Actions: []string{"git_push", "create_or_reuse_pr"}, GrantVersion: sc.GrantVersion, PolicyVersion: rec.PolicyVersion,
			TestSummary: rec.TestOutput,
		}
	case "WaitingCI", "WaitingMerge", "WaitingDeployment", "Submitting":
		digest := firstNonEmpty(rec.HeadSHA, rec.CommitSHA)
		return "submit_review", &OutboundApprovalBinding{
			ScopeID: sc.ScopeID, TaskID: rec.Task, ExecutionID: rec.ExecutionID, ExecutionCycle: rec.ExecutionCycle,
			Target: firstNonEmpty(rec.PullNumber, sc.Project), ArtifactDigest: digest,
			Actions: []string{"submit_review"}, GrantVersion: sc.GrantVersion, PolicyVersion: rec.PolicyVersion,
		}
	default:
		return "edit_local", nil
	}
}

// reconcilePendingOp enforces strict P0-3 unknown-outcome safety:
// NEVER clears PendingOp unless C11 or authoritative remote state PROVES the outcome!
// Transport errors or Pending/Unknown results keep PendingOp intact and pause cleanly.
func (r *StandaloneRunner) reconcilePendingOp(ctx context.Context, call MCPCallFn, sc ScopeRecord, grant StandaloneGrantDoc, pol *adPolicyEnvelope, detail *adExecDetail, rec *StandaloneRunRecord, runPath string) (bool, error) {
	pop := rec.PendingOp
	switch pop.OpType {
	case "task.execution.claim":
		var opRes struct {
			Status string `json:"status"`
		}
		err := call(ctx, "get_operation_result", map[string]any{"projectId": sc.Project, "operationId": pop.OperationID, "operationType": "task.execution.claim"}, &opRes)
		if err == nil && opRes.Status == "Succeeded" {
			if detail.Execution != nil {
				adoptStandaloneExec(rec, detail.Execution)
			}
			rec.PendingOp = nil
			rec.LocalState = "Preparing"
			_ = r.persistRun(runPath, *rec)
			return false, nil
		}
		if detail.Execution != nil && detail.Execution.DeviceID == sc.DeviceID && detail.Execution.MemberID == sc.User {
			adoptStandaloneExec(rec, detail.Execution)
			rec.PendingOp = nil
			rec.LocalState = "Preparing"
			_ = r.persistRun(runPath, *rec)
			return false, nil
		}
		if detail.Execution != nil && (detail.Execution.DeviceID != sc.DeviceID || detail.Execution.MemberID != sc.User) {
			rec.PendingOp = nil
			rec.LocalState = "ForeignOwned"
			rec.BlockedReason = "EXECUTION_TAKEN"
			_ = r.persistRun(runPath, *rec)
			return true, nil
		}
		// P0-3: ONLY clear when C11 explicitly proves NotFound or Failed!
		if err == nil && (opRes.Status == "NotFound" || opRes.Status == "Failed") {
			rec.PendingOp = nil
			_ = r.persistRun(runPath, *rec)
			return false, nil
		}
		rec.LocalState = "Paused"
		rec.BlockedReason = "pending_outcome_unverified:claim"
		_ = r.persistRun(runPath, *rec)
		return true, errors.New("delivery: pending claim outcome unverified; refusing replay")

	case "git.push":
		gc, err := r.newGitClient()
		if err != nil {
			return true, err
		}
		primaryDir := firstNonEmpty(grant.WorkspacePath, grant.WorkspaceRootPath)
		if err := gc.VerifyRepoAndBase(ctx, primaryDir, r.cfg.RemoteName, ptrStrLocal(pol.BoundRepository), ptrNumStrLocal(pol.Policy.RepositoryID), ptrStrLocal(pol.Policy.TargetBranch)); err != nil {
			return true, err
		}
		remoteSHA, err := gc.LsRemoteBranch(ctx, primaryDir, r.cfg.RemoteName, rec.WorktreePath, pop.BranchName)
		if err != nil {
			rec.LocalState = "Paused"
			rec.BlockedReason = "pending_outcome_unverified:git.push"
			_ = r.persistRun(runPath, *rec)
			return true, err
		}
		if remoteSHA == pop.TargetHeadSHA {
			rec.HeadSHA = remoteSHA
			rec.PendingOp = nil
			_ = r.persistRun(runPath, *rec)
			return false, nil
		}
		if remoteSHA != "" && remoteSHA != pop.ExpectedOldSHA {
			rec.LocalState = "Paused"
			rec.BlockedReason = "remote_branch_diverged"
			_ = r.persistRun(runPath, *rec)
			return true, errors.New("delivery: remote branch diverged during unknown push recovery")
		}
		rec.PendingOp = nil
		_ = r.persistRun(runPath, *rec)
		return false, nil

	case "gitea.pr.create":
		if len(detail.Pulls) == 1 && strings.EqualFold(detail.Pulls[0].HeadSHA, pop.TargetHeadSHA) {
			rec.PullBindingID = detail.Pulls[0].PullBindingID
			rec.PullNumber = detail.Pulls[0].Number.String()
			rec.HeadSHA = detail.Pulls[0].HeadSHA
			rec.PendingOp = nil
			_ = r.persistRun(runPath, *rec)
			return false, nil
		}
		gc, err := r.newGitClient()
		if err != nil {
			return true, err
		}
		primaryDir := firstNonEmpty(grant.WorkspacePath, grant.WorkspaceRootPath)
		if err := gc.VerifyRepoAndBase(ctx, primaryDir, r.cfg.RemoteName, ptrStrLocal(pol.BoundRepository), ptrNumStrLocal(pol.Policy.RepositoryID), ptrStrLocal(pol.Policy.TargetBranch)); err != nil {
			return true, err
		}
		matches, truncated, err := gc.FindMatchingPulls(ctx, pop.BranchName, ptrStrLocal(pol.Policy.TargetBranch))
		if err != nil {
			rec.LocalState = "Paused"
			rec.BlockedReason = "pending_outcome_unverified:gitea.pr.create"
			_ = r.persistRun(runPath, *rec)
			return true, err
		}
		if len(matches) > 1 {
			rec.LocalState = "Paused"
			rec.BlockedReason = "ambiguous_remote_pr_matches"
			_ = r.persistRun(runPath, *rec)
			return true, errors.New("delivery: ambiguous remote PR matches")
		}
		if len(matches) == 1 {
			if !strings.EqualFold(matches[0].Head.SHA, pop.TargetHeadSHA) {
				rec.LocalState = "Paused"
				rec.BlockedReason = "remote_pr_head_mismatch"
				_ = r.persistRun(runPath, *rec)
				return true, errors.New("delivery: remote PR head SHA mismatch")
			}
			rec.PullNumber = matches[0].Number.String()
			rec.HeadSHA = strings.ToLower(matches[0].Head.SHA)
			rec.PendingOp = nil
			_ = r.persistRun(runPath, *rec)
			return false, nil
		}
		// Round-2 #4: Truncated PR query (>300 items) CANNOT prove old PR does not exist — keep PendingOp!
		if truncated {
			rec.LocalState = "Paused"
			rec.BlockedReason = "pr_lookup_truncated"
			_ = r.persistRun(runPath, *rec)
			return true, errors.New("delivery: PR lookup truncated at page cap; refusing to clear pending gitea.pr.create")
		}
		rec.PendingOp = nil
		_ = r.persistRun(runPath, *rec)
		return false, nil

	case "task.execution.pull.bind":
		if len(detail.Pulls) > 0 && strings.EqualFold(detail.Pulls[0].HeadSHA, pop.TargetHeadSHA) {
			rec.PullBindingID = detail.Pulls[0].PullBindingID
			rec.PullNumber = detail.Pulls[0].Number.String()
			rec.BoundHeadSHA = pop.TargetHeadSHA
			rec.PendingOp = nil
			rec.LocalState = "WaitingCI"
			_ = r.persistRun(runPath, *rec)
			return false, nil
		}
		var opRes struct {
			Status string `json:"status"`
		}
		err := call(ctx, "get_operation_result", map[string]any{"projectId": sc.Project, "operationId": pop.OperationID, "operationType": "task.execution.pull.bind"}, &opRes)
		if err == nil && (opRes.Status == "NotFound" || opRes.Status == "Failed") {
			rec.PendingOp = nil
			_ = r.persistRun(runPath, *rec)
			return false, nil
		}
		rec.LocalState = "Paused"
		rec.BlockedReason = "pending_outcome_unverified:pull.bind"
		_ = r.persistRun(runPath, *rec)
		return true, errors.New("delivery: pending pull bind outcome unverified; refusing replay")

	case "task.execution.submit":
		var opRes struct {
			Status       string `json:"status"`
			SubmissionID string `json:"submissionId"`
			Receipt      *struct {
				SubmissionID string `json:"submissionId"`
			} `json:"receipt"`
			Result *struct {
				SubmissionID string `json:"submissionId"`
				Receipt      *struct {
					SubmissionID string `json:"submissionId"`
				} `json:"receipt"`
			} `json:"result"`
		}
		err := call(ctx, "get_operation_result", map[string]any{"projectId": sc.Project, "operationId": pop.OperationID, "operationType": "task.execution.submit"}, &opRes)
		recoveredSubID := strings.TrimSpace(opRes.SubmissionID)
		if recoveredSubID == "" && opRes.Receipt != nil {
			recoveredSubID = strings.TrimSpace(opRes.Receipt.SubmissionID)
		}
		if recoveredSubID == "" && opRes.Result != nil {
			recoveredSubID = strings.TrimSpace(opRes.Result.SubmissionID)
			if recoveredSubID == "" && opRes.Result.Receipt != nil {
				recoveredSubID = strings.TrimSpace(opRes.Result.Receipt.SubmissionID)
			}
		}
		if recoveredSubID == "" {
			recoveredSubID = resolveDetailSubmissionID(detail)
		}
		if err == nil && opRes.Status == "Succeeded" {
			if recoveredSubID != "" {
				rec.SubmissionID = recoveredSubID
			}
			rec.PendingOp = nil
			rec.LocalState = "WaitingReview"
			_ = r.persistRun(runPath, *rec)
			return true, nil
		}
		if detail.TaskState == "InReview" {
			if recoveredSubID != "" {
				rec.SubmissionID = recoveredSubID
			}
			rec.PendingOp = nil
			rec.LocalState = "WaitingReview"
			_ = r.persistRun(runPath, *rec)
			return true, nil
		}
		// P0-3: ONLY clear when C11 explicitly proves NotFound or Failed!
		if err == nil && (opRes.Status == "NotFound" || opRes.Status == "Failed") {
			rec.PendingOp = nil
			_ = r.persistRun(runPath, *rec)
			return false, nil
		}
		rec.LocalState = "Paused"
		rec.BlockedReason = "pending_outcome_unverified:submit"
		_ = r.persistRun(runPath, *rec)
		return true, errors.New("delivery: pending submit outcome unverified; refusing replay")

	case "task.execution.revision.begin":
		var opRes struct {
			Status string `json:"status"`
		}
		err := call(ctx, "get_operation_result", map[string]any{"projectId": sc.Project, "operationId": pop.OperationID, "operationType": "task.execution.revision.begin"}, &opRes)
		if err == nil && opRes.Status == "Succeeded" {
			if detail.Execution != nil {
				adoptStandaloneExec(rec, detail.Execution)
			}
			rec.PendingOp = nil
			rec.LocalState = "Revising"
			_ = r.persistRun(runPath, *rec)
			return false, nil
		}
		if detail.Execution != nil && detail.Execution.State == "Revising" {
			adoptStandaloneExec(rec, detail.Execution)
			rec.PendingOp = nil
			rec.LocalState = "Revising"
			_ = r.persistRun(runPath, *rec)
			return false, nil
		}
		if err == nil && (opRes.Status == "NotFound" || opRes.Status == "Failed") {
			rec.PendingOp = nil
			_ = r.persistRun(runPath, *rec)
			return false, nil
		}
		rec.LocalState = "Paused"
		rec.BlockedReason = "pending_outcome_unverified:revision.begin"
		_ = r.persistRun(runPath, *rec)
		return true, errors.New("delivery: pending revision begin unverified; refusing replay")

	case "post_file.submission":
		// Round-2 #4: Verify original staged file SHA-256 digest before allowing idempotent upload retry!
		root := firstNonEmpty(grant.WorkspacePath, grant.WorkspaceRootPath)
		for _, sf := range rec.StagedFiles {
			if sf.UploadID == pop.OperationID && sf.FileID == "" {
				if sf.ContentSHA256 == "" {
					rec.LocalState = "Paused"
					rec.BlockedReason = "staged_file_digest_missing"
					_ = r.persistRun(runPath, *rec)
					return true, errors.New("delivery: staged file missing original content digest")
				}
				data, rerr := os.ReadFile(filepath.Join(root, filepath.FromSlash(sf.RelPath)))
				if rerr != nil {
					rec.LocalState = "Paused"
					rec.BlockedReason = "staged_file_unreadable"
					_ = r.persistRun(runPath, *rec)
					return true, rerr
				}
				sum := sha256.Sum256(data)
				if hex.EncodeToString(sum[:]) != sf.ContentSHA256 {
					rec.LocalState = "Paused"
					rec.BlockedReason = "staged_file_changed_during_recovery"
					_ = r.persistRun(runPath, *rec)
					return true, errors.New("delivery: staged file content changed since original upload attempt")
				}
			}
		}
		rec.PendingOp = nil
		_ = r.persistRun(runPath, *rec)
		return false, nil
	}
	rec.LocalState = "Paused"
	rec.BlockedReason = "pending_outcome_unverified:" + pop.OpType
	_ = r.persistRun(runPath, *rec)
	return true, errors.New("delivery: unknown pending op type; refusing replay")
}

func (r *StandaloneRunner) newGitClient() (*StandaloneGitClient, error) {
	cred, err := LoadGitCredential(r.cfg.GitCredFile)
	if err != nil {
		return nil, err
	}
	if cred == nil {
		return nil, errors.New("delivery: ALMA_AVATAR_GIT_FILE not configured")
	}
	return &StandaloneGitClient{cred: cred, httpClient: r.cfg.HTTPClient}, nil
}

func (r *StandaloneRunner) stepPrepareWorktree(ctx context.Context, sc ScopeRecord, grant StandaloneGrantDoc, pol *adPolicyEnvelope, rec *StandaloneRunRecord, runPath string) error {
	gc, err := r.newGitClient()
	if err != nil {
		return err
	}
	primaryDir := firstNonEmpty(grant.WorkspacePath, firstNonEmpty(grant.WorkspaceRootPath, sc.WorktreePath))
	if primaryDir == "" {
		return errors.New("delivery: workspace directory not configured")
	}
	if err := gc.VerifyRepoAndBase(ctx, primaryDir, r.cfg.RemoteName, ptrStrLocal(pol.BoundRepository), ptrNumStrLocal(pol.Policy.RepositoryID), ptrStrLocal(pol.Policy.TargetBranch)); err != nil {
		return err
	}
	shortTask := rec.Task
	if len(shortTask) > 8 {
		shortTask = shortTask[:8]
	}
	branch := fmt.Sprintf("alma/ad-%s-c%d", shortTask, rec.ExecutionCycle)
	sum := sha256.Sum256([]byte(sc.Project + "\x00" + rec.Task))
	wtDir := filepath.Join(r.cfg.StoreDir, "worktrees", hex.EncodeToString(sum[:12])+fmt.Sprintf("-c%d", rec.ExecutionCycle))
	if err := gc.EnsureIsolatedWorktree(ctx, primaryDir, wtDir, branch, gc.baseSHA); err != nil {
		return err
	}
	rec.WorktreePath = wtDir
	rec.BranchName = branch
	rec.BaseSHA = gc.baseSHA
	return r.persistRun(runPath, *rec)
}

func (r *StandaloneRunner) stepPrepareRepairBranch(ctx context.Context, sc ScopeRecord, grant StandaloneGrantDoc, pol *adPolicyEnvelope, rec *StandaloneRunRecord, runPath string) error {
	gc, err := r.newGitClient()
	if err != nil {
		return err
	}
	primaryDir := firstNonEmpty(grant.WorkspacePath, firstNonEmpty(grant.WorkspaceRootPath, sc.WorktreePath))
	if err := gc.VerifyRepoAndBase(ctx, primaryDir, r.cfg.RemoteName, ptrStrLocal(pol.BoundRepository), ptrNumStrLocal(pol.Policy.RepositoryID), ptrStrLocal(pol.Policy.TargetBranch)); err != nil {
		return err
	}
	shortTask := rec.Task
	if len(shortTask) > 8 {
		shortTask = shortTask[:8]
	}
	branch := fmt.Sprintf("alma/ad-%s-c%d-r%d", shortTask, rec.ExecutionCycle, rec.RevisionRound)
	sum := sha256.Sum256([]byte(sc.Project + "\x00" + rec.Task))
	wtDir := filepath.Join(r.cfg.StoreDir, "worktrees", hex.EncodeToString(sum[:12])+fmt.Sprintf("-c%d-r%d", rec.ExecutionCycle, rec.RevisionRound))
	if err := gc.EnsureIsolatedWorktree(ctx, primaryDir, wtDir, branch, gc.baseSHA); err != nil {
		return err
	}
	rec.WorktreePath = wtDir
	rec.BranchName = branch
	rec.BaseSHA = gc.baseSHA
	rec.CommitSHA = ""
	rec.HeadSHA = ""
	rec.PullNumber = ""
	rec.PullBindingID = ""
	return r.persistRun(runPath, *rec)
}

func (r *StandaloneRunner) stepDevelopScoped(ctx context.Context, call MCPCallFn, ser *ExecutionSerializer, req TaskStepRequest, sc ScopeRecord, grant StandaloneGrantDoc, pol *adPolicyEnvelope, rec *StandaloneRunRecord, runPath string) (*RecapBillingEntry, error) {
	if len(grant.WritablePaths) == 0 {
		return nil, errors.New("delivery: writablePaths not configured")
	}
	// P0-3: If an earlier model invocation never settled its billing/outcome, refuse replay!
	if rec.PendingModelOpID != "" || grant.BudgetUnknown {
		return nil, errors.New("delivery: BUDGET_UNKNOWN (prior model operation unsettled; refusing replay)")
	}
	// P0-2 & P0-4 & Round-2 #3: Fresh live authority (with real execID/execCycle) + lease validation right before calling model!
	if _, _, err := r.verifyLiveAuthority(ctx, req, pol, rec.ExecutionID, rec.ExecutionCycle, "call_model", nil); err != nil {
		return nil, err
	}
	if err := ser.CheckLeaseValid(rec.LeaseGeneration); err != nil {
		return nil, err
	}

	baseURL := strings.TrimSuffix(strings.TrimSpace(grant.ModelBaseURL), "/")
	apiKey := ""
	if r.cfg.ModelAPIKeyFn != nil {
		if u, k, ok := r.cfg.ModelAPIKeyFn(grant.ProviderID); ok {
			if baseURL == "" {
				baseURL = strings.TrimSuffix(u, "/")
			}
			apiKey = k
		}
	}
	if baseURL == "" {
		return nil, errors.New("delivery: model endpoint unavailable for standalone worker")
	}
	if grant.ProviderEndpointHost != "" {
		if u, err := url.Parse(baseURL); err != nil || !strings.EqualFold(u.Hostname(), grant.ProviderEndpointHost) {
			return nil, errors.New("delivery: model endpoint host changed from authorized providerEndpointHost")
		}
	}

	root, err := os.OpenRoot(rec.WorktreePath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	filesCtx := map[string]string{}
	for _, rel := range grant.WritablePaths {
		if data, rerr := root.ReadFile(filepath.FromSlash(rel)); rerr == nil && len(data) <= 128<<10 {
			filesCtx[rel] = string(data)
		}
	}
	promptMap := map[string]any{
		"taskId":        rec.Task,
		"writablePaths": grant.WritablePaths,
		"files":         filesCtx,
	}
	if pol != nil && strings.TrimSpace(pol.Deliverable) != "" {
		promptMap["deliverable"] = pol.Deliverable
	}
	allowTitle := len(grant.ReadableRefs) == 0 || grant.ReadableRefs["title"]
	allowDesc := len(grant.ReadableRefs) == 0 || grant.ReadableRefs["description"]
	allowChecklist := len(grant.ReadableRefs) == 0 || grant.ReadableRefs["checklist"]
	if pol != nil && pol.Policy != nil && allowDesc && len(pol.Policy.AcceptanceCriteria) > 0 {
		promptMap["policyAcceptanceCriteria"] = pol.Policy.AcceptanceCriteria
	}
	// P1-2: Include authorized task requirements (title/description/acceptance/checklist)
	// within grant.ReadableRefs AND concrete formal rejection / CI revision feedback!
	if call != nil && (allowTitle || allowDesc || allowChecklist) {
		var taskDoc struct {
			Title              string `json:"title"`
			Description        string `json:"description"`
			AcceptanceCriteria string `json:"acceptanceCriteria"`
			Checklist          []any  `json:"checklist"`
		}
		if call(ctx, "get_task", map[string]any{"projectId": sc.Project, "taskId": rec.Task}, &taskDoc) == nil {
			if allowTitle && strings.TrimSpace(taskDoc.Title) != "" {
				promptMap["title"] = strings.TrimSpace(taskDoc.Title)
			}
			if allowDesc {
				if strings.TrimSpace(taskDoc.Description) != "" {
					promptMap["description"] = strings.TrimSpace(taskDoc.Description)
				}
				if strings.TrimSpace(taskDoc.AcceptanceCriteria) != "" {
					promptMap["acceptanceCriteria"] = strings.TrimSpace(taskDoc.AcceptanceCriteria)
				}
			}
			if allowChecklist && len(taskDoc.Checklist) > 0 {
				promptMap["checklist"] = taskDoc.Checklist
			}
		}
	}
	if rec.RevisionRound > 0 || rec.LastRevisionReason != "" || rec.FailureCategory != "" || rec.RepairsSubmissionID != "" {
		promptMap["revisionFeedback"] = map[string]any{
			"revisionRound":       rec.RevisionRound,
			"failureCategory":     rec.FailureCategory,
			"reason":              rec.LastRevisionReason,
			"repairsSubmissionId": rec.RepairsSubmissionID,
		}
	}
	promptPayload, _ := json.Marshal(promptMap)
	endpoint := baseURL + "/v1/chat/completions"
	if strings.HasSuffix(baseURL, "/v1") {
		endpoint = baseURL + "/chat/completions"
	}
	systemPrompt := `Respond with JSON {"edits":[{"path":"...","content":"..."}]} modifying only writablePaths.`
	// B15 / P1-2: Provable mathematical hard upper bound on input tokens: in UTF-8 BPE/cl100k/o200k
	// tokenizers, every token covers >= 1 byte, so len(bytes) + message framing is a strict upper bound!
	inputTokensUpper := int64(len(systemPrompt)+len(promptPayload)) + 128
	maxOutputTokens := grant.MaxOutputTokens
	if maxOutputTokens <= 0 {
		maxOutputTokens = 4096
	}
	if grant.MaxTotalTokens > 0 {
		remTokens := grant.MaxTotalTokens - grant.UsedTotalTokens - inputTokensUpper
		if remTokens <= 0 {
			return nil, errors.New("delivery: budget_exhausted (remaining token budget cannot cover bounded output)")
		}
		if int64(maxOutputTokens) > remTokens {
			maxOutputTokens = int(remTokens)
		}
	}
	if maxOutputTokens <= 0 {
		return nil, errors.New("delivery: budget_exhausted (max_tokens <= 0)")
	}
	estTokens := inputTokensUpper + int64(maxOutputTokens)
	var estMicros int64
	if grant.MaxCostUSDMicros > 0 || grant.PerRequestMaxCostMicros > 0 {
		if grant.InputPriceMicrosPer1K <= 0 || grant.OutputPriceMicrosPer1K <= 0 {
			return nil, errors.New("delivery: budget_pricing_unverifiable (input/output token pricing required to enforce cost cap)")
		}
		estMicros = (inputTokensUpper*grant.InputPriceMicrosPer1K+999)/1000 + (int64(maxOutputTokens)*grant.OutputPriceMicrosPer1K+999)/1000
		if estMicros <= 0 {
			return nil, errors.New("delivery: budget_pricing_unverifiable (zero cost upper bound)")
		}
		if grant.PerRequestMaxCostMicros > 0 && estMicros > grant.PerRequestMaxCostMicros {
			return nil, errors.New("delivery: budget_per_request_cap_exceeded")
		}
		if grant.MaxCostUSDMicros > 0 && grant.UsedCostUSDMicros+estMicros > grant.MaxCostUSDMicros {
			return nil, errors.New("delivery: budget_exhausted (worst-case cost exceeds maxCostUsdMicros)")
		}
	}

	reqBody, _ := json.Marshal(map[string]any{
		"model":      firstNonEmpty(grant.ModelKey, "default"),
		"max_tokens": maxOutputTokens,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": string(promptPayload)},
		},
	})

	// P0-3 & B15: Reserve worst-case hard budget BEFORE calling model!
	opID := newOpUUID()
	digest := opRequestDigest(endpoint, string(reqBody))
	period := r.now().Format(time.DateOnly)
	providerName := firstNonEmpty(grant.ProviderID, "byok")
	if r.cfg.Store != nil {
		if _, err := r.cfg.Store.ReserveSharedBudget(sc.User, providerName, period, opID, sc.ScopeID, rec.Task, "USD", estMicros, estTokens, grant.MaxCostUSDMicros, grant.MaxTotalTokens); err != nil {
			return nil, err
		}
	}
	rec.PendingModelOpID = opID
	rec.PendingModelDigest = digest
	if err := r.persistRun(runPath, *rec); err != nil {
		return nil, fmt.Errorf("delivery: failed to persist pending model op: %w", err)
	}
	// Round-2 #2: Losslessly patch ONLY budget fields in grant JSON (preserving unmapped fields & concurrent mode/status)!
	if err := patchGrantBudgetAtomic(sc.GrantRef, grant.GrantID, grant.GrantVersion, true, func(doc map[string]any) error {
		curReq, _ := jsonNumInt64(doc["usedModelRequests"])
		doc["usedModelRequests"] = curReq + 1
		doc["budgetUnknown"] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("delivery: failed to persist budget reservation: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	hc := r.cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	cloned := *hc
	cloned.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cloned.Do(httpReq)
	if err != nil {
		if r.cfg.Store != nil {
			_ = r.cfg.Store.SettleSharedBudget(sc.User, providerName, period, opID, 0, 0, true)
		}
		return &RecapBillingEntry{
			Panel: sc.Panel, User: sc.User, ProjectID: sc.Project, ProjectName: sc.ProjectName,
			Provider: providerName, OperationID: opID, UnknownCost: true, OccurredAt: r.now().Format(time.RFC3339),
		}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if r.cfg.Store != nil {
			_ = r.cfg.Store.SettleSharedBudget(sc.User, providerName, period, opID, 0, 0, true)
		}
		return &RecapBillingEntry{
			Panel: sc.Panel, User: sc.User, ProjectID: sc.Project, ProjectName: sc.ProjectName,
			Provider: providerName, OperationID: opID, UnknownCost: true, OccurredAt: r.now().Format(time.RFC3339),
		}, fmt.Errorf("delivery: model call failed HTTP %d", resp.StatusCode)
	}
	var completion struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			TotalTokens   int64  `json:"total_tokens"`
			CostUSDMicros int64  `json:"cost_usd_micros"`
			Currency      string `json:"currency"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &completion); err != nil || len(completion.Choices) == 0 {
		if r.cfg.Store != nil {
			_ = r.cfg.Store.SettleSharedBudget(sc.User, providerName, period, opID, 0, 0, true)
		}
		return nil, errors.New("delivery: invalid model completion response")
	}

	// P0-3: Trustworthy billing — NEVER invent a fixed 1000 micros cost!
	// If provider reports verified cost_usd_micros > 0 (or max cost cap is disabled/0), settle accurately;
	// if MaxCostUSDMicros > 0 and provider omitted cost, mark UnknownCost=true so cost cap cannot be bypassed.
	verifiedCost := completion.Usage.CostUSDMicros
	costUnknown := grant.MaxCostUSDMicros > 0 && verifiedCost <= 0
	if r.cfg.Store != nil {
		_ = r.cfg.Store.SettleSharedBudget(sc.User, providerName, period, opID, verifiedCost, completion.Usage.TotalTokens, costUnknown)
	}
	rec.UsedModelRequests++
	rec.UsedTotalTokens += completion.Usage.TotalTokens
	rec.UsedCostUSDMicros += verifiedCost
	rec.PendingModelOpID = ""
	rec.PendingModelDigest = ""
	// Round-2 #2: Losslessly settle ONLY usage counters on disk without overwriting concurrent pause/downgrade/revoke!
	_ = patchGrantBudgetAtomic(sc.GrantRef, grant.GrantID, 0, false, func(doc map[string]any) error {
		curTok, _ := jsonNumInt64(doc["usedTotalTokens"])
		curCost, _ := jsonNumInt64(doc["usedCostUsdMicros"])
		doc["usedTotalTokens"] = curTok + completion.Usage.TotalTokens
		doc["usedCostUsdMicros"] = curCost + verifiedCost
		doc["budgetUnknown"] = costUnknown
		return nil
	})

	billingEv := &RecapBillingEntry{
		Panel: sc.Panel, User: sc.User, ProjectID: sc.Project, ProjectName: sc.ProjectName,
		Provider: providerName, OperationID: opID, Currency: firstNonEmpty(completion.Usage.Currency, "USD"),
		CostMicros: verifiedCost, UnknownCost: costUnknown, OccurredAt: r.now().Format(time.RFC3339),
	}

	// Re-check authority (with real execID/execCycle) + lease before applying file edits!
	if _, _, err := r.verifyLiveAuthority(ctx, req, pol, rec.ExecutionID, rec.ExecutionCycle, "edit_local", nil); err != nil {
		return billingEv, err
	}
	if err := ser.CheckLeaseValid(rec.LeaseGeneration); err != nil {
		return billingEv, err
	}

	var patch struct {
		Edits []struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		} `json:"edits"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(completion.Choices[0].Message.Content)), &patch); err != nil {
		return billingEv, errors.New("delivery: model output does not match edits JSON schema")
	}
	for _, edit := range patch.Edits {
		norm := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(edit.Path, "\\", "/")))
		if !slices.Contains(grant.WritablePaths, norm) || strings.HasPrefix(norm, "../") || norm == ".git" || strings.Contains("/"+norm+"/", "/.git/") {
			return billingEv, fmt.Errorf("delivery: refused write outside writablePaths: %s", edit.Path)
		}
		target := filepath.FromSlash(norm)
		if st, serr := root.Lstat(target); serr == nil && st.Mode()&os.ModeSymlink != 0 {
			return billingEv, fmt.Errorf("delivery: refused write to symlink: %s", edit.Path)
		}
		if err := root.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return billingEv, err
		}
		if err := root.WriteFile(target, []byte(edit.Content), 0o644); err != nil {
			return billingEv, err
		}
	}
	rec.TestPassed = false
	rec.TestedSnapshotDigest = ""
	return billingEv, r.persistRun(runPath, *rec)
}

func (r *StandaloneRunner) stepRunTests(ctx context.Context, ser *ExecutionSerializer, req TaskStepRequest, grant StandaloneGrantDoc, pol *adPolicyEnvelope, rec *StandaloneRunRecord, runPath string) error {
	if strings.TrimSpace(grant.TestCommand) == "" {
		return errors.New("delivery: testCommand not configured")
	}
	if _, _, err := r.verifyLiveAuthority(ctx, req, pol, rec.ExecutionID, rec.ExecutionCycle, "run_tests", nil); err != nil {
		return err
	}
	if err := ser.CheckLeaseValid(rec.LeaseGeneration); err != nil {
		return err
	}
	snap, err := ComputeWorktreeSnapshot(ctx, rec.WorktreePath)
	if err != nil {
		return err
	}
	out, err := runShellTestCmd(ctx, rec.WorktreePath, grant.TestCommand)
	rec.TestOutput = out
	if err != nil {
		rec.TestPassed = false
		rec.TestedSnapshotDigest = ""
		_ = r.persistRun(runPath, *rec)
		return err
	}
	rec.TestPassed = true
	rec.TestedSnapshotDigest = snap.Digest
	return r.persistRun(runPath, *rec)
}

func (r *StandaloneRunner) stepPublishAndBindPR(ctx context.Context, call MCPCallFn, ser *ExecutionSerializer, req TaskStepRequest, sc ScopeRecord, grant StandaloneGrantDoc, pol *adPolicyEnvelope, detail *adExecDetail, rec *StandaloneRunRecord, runPath string, outboundCand *OutboundApprovalBinding) error {
	snap, err := ComputeWorktreeSnapshot(ctx, rec.WorktreePath)
	if err != nil {
		return err
	}
	alreadyCommitted := rec.CommitSHA != "" && rec.CommitSHA != rec.BaseSHA
	if !rec.TestPassed || rec.TestedSnapshotDigest == "" {
		rec.TestPassed = false
		rec.TestedSnapshotDigest = ""
		_ = r.persistRun(runPath, *rec)
		return errors.New("delivery: worktree changed after tests passed")
	}
	if alreadyCommitted {
		if !strings.EqualFold(strings.TrimSpace(snap.Head), rec.CommitSHA) || strings.TrimSpace(snap.Changes) != "" {
			rec.TestPassed = false
			rec.TestedSnapshotDigest = ""
			_ = r.persistRun(runPath, *rec)
			return errors.New("delivery: worktree changed after commit")
		}
	} else if snap.Digest != rec.TestedSnapshotDigest {
		rec.TestPassed = false
		rec.TestedSnapshotDigest = ""
		_ = r.persistRun(runPath, *rec)
		return errors.New("delivery: worktree changed after tests passed")
	}

	gc, err := r.newGitClient()
	if err != nil {
		return err
	}
	primaryDir := firstNonEmpty(grant.WorkspacePath, firstNonEmpty(grant.WorkspaceRootPath, sc.WorktreePath))
	targetBranch := ptrStrLocal(pol.Policy.TargetBranch)
	repoID := ptrNumStrLocal(pol.Policy.RepositoryID)
	if err := gc.VerifyRepoAndBase(ctx, primaryDir, r.cfg.RemoteName, ptrStrLocal(pol.BoundRepository), repoID, targetBranch); err != nil {
		return err
	}

	// 1. Commit (re-check live authority + lease right before commit).
	if !alreadyCommitted {
		if _, _, err := r.verifyLiveAuthority(ctx, req, pol, rec.ExecutionID, rec.ExecutionCycle, "git_commit", nil); err != nil {
			return err
		}
		if err := ser.CheckLeaseValid(rec.LeaseGeneration); err != nil {
			return err
		}
		sha, err := gc.CommitScoped(ctx, rec.WorktreePath, "feat: automated delivery for task "+rec.Task, grant.WritablePaths)
		if err != nil {
			return err
		}
		rec.CommitSHA = sha
		if err := r.persistRun(runPath, *rec); err != nil {
			return err
		}
	}

	// 2. Push (P0-2 fresh re-check, P0-3 fail-closed persist PendingOp BEFORE push, P0-4 lease check).
	remoteSHA, err := gc.LsRemoteBranch(ctx, primaryDir, r.cfg.RemoteName, rec.WorktreePath, rec.BranchName)
	if err != nil {
		return err
	}
	if remoteSHA != rec.CommitSHA {
		if _, _, err := r.verifyLiveAuthority(ctx, req, pol, rec.ExecutionID, rec.ExecutionCycle, "git_push", outboundCand); err != nil {
			return err
		}
		if err := ser.CheckLeaseValid(rec.LeaseGeneration); err != nil {
			return err
		}
		if remoteSHA != "" && remoteSHA != rec.HeadSHA {
			return errors.New("delivery: remote branch contains unrecognized commits; refusing push")
		}
		rec.PendingOp = &StandalonePendingOp{
			OperationID:    newOpUUID(),
			OpType:         "git.push",
			RequestDigest:  opRequestDigest(rec.BranchName, remoteSHA, rec.CommitSHA),
			ExpectedOldSHA: remoteSHA,
			TargetHeadSHA:  rec.CommitSHA,
			BranchName:     rec.BranchName,
			CreatedAt:      r.now().Format(time.RFC3339),
		}
		// P0-3: Persistence failure MUST abort BEFORE git push!
		if err := r.persistRun(runPath, *rec); err != nil {
			return fmt.Errorf("delivery: failed to persist pending git.push: %w", err)
		}
		if err := gc.PushBranchFastForward(ctx, primaryDir, r.cfg.RemoteName, rec.WorktreePath, rec.CommitSHA, rec.BranchName); err != nil {
			return err
		}
		rec.PendingOp = nil
	}
	rec.HeadSHA = rec.CommitSHA
	if err := r.persistRun(runPath, *rec); err != nil {
		return err
	}

	// 3. Create or reuse PR (P0-2 fresh re-check, P0-3 durable gitea.pr.create PendingOp BEFORE create, P0-4 lease check).
	if rec.PullNumber == "" {
		if _, _, err := r.verifyLiveAuthority(ctx, req, pol, rec.ExecutionID, rec.ExecutionCycle, "create_or_reuse_pr", outboundCand); err != nil {
			return err
		}
		if err := ser.CheckLeaseValid(rec.LeaseGeneration); err != nil {
			return err
		}
		matches, truncated, err := gc.FindMatchingPulls(ctx, rec.BranchName, targetBranch)
		if err != nil {
			return err
		}
		if len(matches) > 1 {
			return errors.New("delivery: ambiguous remote PR matches")
		}
		if len(matches) == 1 {
			if !strings.EqualFold(matches[0].Head.SHA, rec.HeadSHA) {
				return errors.New("delivery: existing PR head SHA mismatch")
			}
			rec.PullNumber = matches[0].Number.String()
		} else {
			if truncated {
				return errors.New("delivery: PR lookup truncated at page cap; refusing duplicate PR creation")
			}
			rec.PendingOp = &StandalonePendingOp{
				OperationID:   newOpUUID(),
				OpType:        "gitea.pr.create",
				RequestDigest: opRequestDigest(rec.BranchName, targetBranch, rec.HeadSHA),
				TargetHeadSHA: rec.HeadSHA,
				BranchName:    rec.BranchName,
				CreatedAt:     r.now().Format(time.RFC3339),
			}
			if err := r.persistRun(runPath, *rec); err != nil {
				return fmt.Errorf("delivery: failed to persist pending gitea.pr.create: %w", err)
			}
			created, err := gc.CreatePull(ctx, rec.BranchName, targetBranch, "Automated delivery: "+rec.Task, "Execution "+rec.ExecutionID)
			if err != nil {
				return err
			}
			rec.PullNumber = created.Number.String()
			rec.PendingOp = nil
		}
		if err := r.persistRun(runPath, *rec); err != nil {
			return err
		}
	}

	// 4. Bind working PR to CollabPanel (C08) inside C05 WithWrite + durable PendingOp.
	if rec.PullBindingID == "" || !strings.EqualFold(rec.BoundHeadSHA, rec.HeadSHA) {
		if _, _, err := r.verifyLiveAuthority(ctx, req, pol, rec.ExecutionID, rec.ExecutionCycle, "create_or_reuse_pr", outboundCand); err != nil {
			return err
		}
		bindOpID := newOpUUID()
		rec.PendingOp = &StandalonePendingOp{
			OperationID:   bindOpID,
			OpType:        "task.execution.pull.bind",
			RequestDigest: opRequestDigest(rec.PullNumber, rec.HeadSHA, repoID),
			TargetHeadSHA: rec.HeadSHA,
			BranchName:    rec.BranchName,
			CreatedAt:     r.now().Format(time.RFC3339),
		}
		if err := r.persistRun(runPath, *rec); err != nil {
			return fmt.Errorf("delivery: failed to persist pending pull.bind: %w", err)
		}
		slotID := "main"
		if len(pol.Policy.RequiredPullSlots) > 0 && pol.Policy.RequiredPullSlots[0]["slotId"] != "" {
			slotID = pol.Policy.RequiredPullSlots[0]["slotId"]
		}
		return ser.WithWrite(ctx, rec.LeaseGeneration, func(cur ExecutionLeaseState) (int64, time.Time, time.Time, error) {
			tv, _ := detail.TaskVersion.Int64()
			pv, _ := pol.Policy.PolicyVersion.Int64()
			av, _ := pol.Policy.AssignmentVersion.Int64()
			bindArgs := map[string]any{
				"projectId":                 sc.Project,
				"taskId":                    rec.Task,
				"operationId":               bindOpID,
				"expectedVersion":           tv,
				"expectedPolicyVersion":     pv,
				"expectedAssignmentVersion": av,
				"executionId":               cur.ExecutionID,
				"executionCycle":            cur.ExecutionCycle,
				"leaseGeneration":           cur.LeaseGeneration,
				"deviceId":                  sc.DeviceID,
				"slotId":                    slotID,
				"repositoryId":              repoID,
				"number":                    rec.PullNumber,
				"sourceBranch":              rec.BranchName,
				"targetBranch":              targetBranch,
				"headSha":                   rec.HeadSHA,
				"source":                    "gitea",
			}
			if rec.RepairsSubmissionID != "" {
				bindArgs["repairsSubmissionId"] = rec.RepairsSubmissionID
			}
			var bound struct {
				Pull             struct{ PullBindingID string `json:"pullBindingId"` } `json:"pull"`
				ExecutionVersion json.Number                                           `json:"executionVersion"`
			}
			if err := call(ctx, "bind_execution_pull", bindArgs, &bound); err != nil {
				return 0, time.Time{}, time.Time{}, err
			}
			rec.PullBindingID = bound.Pull.PullBindingID
			rec.BoundHeadSHA = rec.HeadSHA
			nextVer, _ := bound.ExecutionVersion.Int64()
			rec.ExecutionVersion = nextVer
			rec.PendingOp = nil
			_ = r.persistRun(runPath, *rec)
			return nextVer, time.Time{}, time.Time{}, nil
		})
	}
	return nil
}

func (r *StandaloneRunner) stepEvidenceAndSubmit(ctx context.Context, call MCPCallFn, ser *ExecutionSerializer, req TaskStepRequest, sc ScopeRecord, grant StandaloneGrantDoc, pol *adPolicyEnvelope, detail *adExecDetail, rec *StandaloneRunRecord, runPath string, outboundCand *OutboundApprovalBinding) (TaskStepOutcome, error) {
	var evResp adDeliveryEvidenceResp
	if err := call(ctx, "get_delivery_evidence", map[string]any{
		"projectId":   sc.Project,
		"taskId":      rec.Task,
		"executionId": rec.ExecutionID,
	}, &evResp); err != nil {
		return TaskStepOutcome{State: rec.LocalState, BlockedReason: "evidence_failed"}, err
	}
	if evResp.Current == nil || !evResp.Current.Complete {
		if evResp.Current != nil {
			reasons := evResp.Current.BlockedReasons
			rec.BlockedReason = strings.Join(reasons, ",")
			// P1-3: Diagnose CI failures (code vs service/credential/environment, shared 2-round cap)!
			if hasPrefixAnyCI(reasons, "check_failed:") {
				revising, diagErr := r.tryDiagnoseCiFailure(ctx, call, ser, req, sc, grant, pol, detail, rec, runPath, evResp.Current)
				if diagErr != nil {
					return TaskStepOutcome{State: rec.LocalState, Action: rec.LastAction, BlockedReason: rec.BlockedReason}, diagErr
				}
				if revising {
					return TaskStepOutcome{State: "Revising", Action: rec.LastAction, ContinueLocal: true, ExecutionID: rec.ExecutionID, ExecutionCycle: rec.ExecutionCycle, ExecutionVersion: rec.ExecutionVersion, LeaseGeneration: rec.LeaseGeneration}, nil
				}
				return TaskStepOutcome{State: rec.LocalState, Action: rec.LastAction, BlockedReason: rec.BlockedReason, WaitingExternal: false}, nil
			}
			if hasPrefixAnyCI(reasons, "missing_deployment:", "deployment_pending:", "wrong_deployment_environment:") {
				rec.LocalState = "WaitingDeployment"
				_ = r.reportProgressSerialized(ctx, call, ser, sc, rec.Task, rec, "WaitingDeployment", "waiting_deployment", reasons)
			} else if hasPrefixAnyCI(reasons, "pull_not_merged:") {
				rec.LocalState = "WaitingMerge"
				_ = r.reportProgressSerialized(ctx, call, ser, sc, rec.Task, rec, "WaitingMerge", "waiting_merge", reasons)
			}
			_ = r.persistRun(runPath, *rec)
			return TaskStepOutcome{State: rec.LocalState, Action: "waiting_evidence", BlockedReason: rec.BlockedReason, WaitingExternal: true}, nil
		}
		rec.BlockedReason = "evidence_unavailable"
		_ = r.persistRun(runPath, *rec)
		return TaskStepOutcome{State: "WaitingCI", Action: "waiting_evidence", BlockedReason: "evidence_unavailable", WaitingExternal: true}, nil
	}

	// P1-3 / Round-2 #4: Verify multi-PR evidence per binding ID (match our bound PR to rec.HeadSHA,
	// and verify every other PR binding matches its authoritative head in detail.Pulls).
	detailHeadByBinding := make(map[string]string, len(detail.Pulls))
	for _, dp := range detail.Pulls {
		if dp.PullBindingID != "" {
			detailHeadByBinding[dp.PullBindingID] = dp.HeadSHA
		}
	}
	pullBindingIDs := make([]string, 0, len(evResp.Current.Pulls))
	for _, p := range evResp.Current.Pulls {
		if rec.PullBindingID != "" && p.PullBindingID == rec.PullBindingID {
			if rec.HeadSHA != "" && p.HeadSHA != "" && !strings.EqualFold(p.HeadSHA, rec.HeadSHA) {
				rec.LocalState = "Paused"
				rec.BlockedReason = "pr_head_sha_mismatch"
				_ = r.persistRun(runPath, *rec)
				return TaskStepOutcome{State: "Paused", Action: "pr_head_sha_mismatch", BlockedReason: "pr_head_sha_mismatch"}, nil
			}
		} else if expectedHead, ok := detailHeadByBinding[p.PullBindingID]; ok && expectedHead != "" && p.HeadSHA != "" && !strings.EqualFold(p.HeadSHA, expectedHead) {
			rec.LocalState = "Paused"
			rec.BlockedReason = "pr_head_sha_mismatch"
			_ = r.persistRun(runPath, *rec)
			return TaskStepOutcome{State: "Paused", Action: "pr_head_sha_mismatch", BlockedReason: "pr_head_sha_mismatch"}, nil
		}
		pullBindingIDs = append(pullBindingIDs, p.PullBindingID)
	}
	if len(pullBindingIDs) == 0 && rec.PullBindingID != "" {
		pullBindingIDs = []string{rec.PullBindingID}
	}

	// P0-2 & Round-2 #3: Fresh re-validation (with real execID/execCycle) right before submit_execution!
	if _, _, err := r.verifyLiveAuthority(ctx, req, pol, rec.ExecutionID, rec.ExecutionCycle, "submit_review", outboundCand); err != nil {
		return TaskStepOutcome{State: "Paused", Action: "authority_changed_before_submit", BlockedReason: err.Error()}, err
	}

	opID := newOpUUID()
	rec.PendingOp = &StandalonePendingOp{
		OperationID:   opID,
		OpType:        "task.execution.submit",
		RequestDigest: opRequestDigest(evResp.Current.EvidenceVersion.String(), evResp.Current.Digest),
		CreatedAt:     r.now().Format(time.RFC3339),
	}
	// P0-3: Persistence failure aborts BEFORE submit_execution!
	if err := r.persistRun(runPath, *rec); err != nil {
		return TaskStepOutcome{State: "Paused", BlockedReason: "persist_failed"}, err
	}
	err := ser.WithWrite(ctx, rec.LeaseGeneration, func(cur ExecutionLeaseState) (int64, time.Time, time.Time, error) {
		tv, _ := detail.TaskVersion.Int64()
		pv, _ := pol.Policy.PolicyVersion.Int64()
		av, _ := pol.Policy.AssignmentVersion.Int64()
		evVer, _ := evResp.Current.EvidenceVersion.Int64()
		var submitted struct {
			Receipt          struct{ SubmissionID string `json:"submissionId"` } `json:"receipt"`
			ExecutionVersion json.Number                                         `json:"executionVersion"`
		}
		err := call(ctx, "submit_execution", map[string]any{
			"projectId":                 sc.Project,
			"taskId":                    rec.Task,
			"operationId":               opID,
			"expectedVersion":           tv,
			"expectedPolicyVersion":     pv,
			"expectedAssignmentVersion": av,
			"executionId":               cur.ExecutionID,
			"executionCycle":            cur.ExecutionCycle,
			"leaseGeneration":           cur.LeaseGeneration,
			"deviceId":                  sc.DeviceID,
			"revisionRound":             rec.RevisionRound,
			"evidenceVersion":           evVer,
			"expectedEvidenceDigest":    evResp.Current.Digest,
			"pullBindingIds":            pullBindingIDs,
			"note":                      fmt.Sprintf("Automated delivery (exec %s, commit %s).", cur.ExecutionID, rec.CommitSHA),
		}, &submitted)
		if err != nil {
			return 0, time.Time{}, time.Time{}, err
		}
		rec.SubmissionID = submitted.Receipt.SubmissionID
		nextVer, _ := submitted.ExecutionVersion.Int64()
		rec.ExecutionVersion = nextVer
		rec.PendingOp = nil
		rec.LocalState = "WaitingReview"
		_ = r.persistRun(runPath, *rec)
		return nextVer, time.Time{}, time.Time{}, nil
	})
	if err != nil {
		return TaskStepOutcome{State: "Submitting", BlockedReason: err.Error(), PendingOpType: "task.execution.submit"}, err
	}
	return TaskStepOutcome{State: "WaitingReview", Action: "submitted", WaitingExternal: true, ExecutionID: rec.ExecutionID, ExecutionCycle: rec.ExecutionCycle, ExecutionVersion: rec.ExecutionVersion, LeaseGeneration: rec.LeaseGeneration}, nil
}

// tryBeginFormalRejectionRevision implements C12 (get_revision_request) + C13 (begin_revision)
// inside the standalone worker (P1-3 / AD5 / BG02).
func (r *StandaloneRunner) tryBeginFormalRejectionRevision(ctx context.Context, call MCPCallFn, ser *ExecutionSerializer, req TaskStepRequest, sc ScopeRecord, grant StandaloneGrantDoc, pol *adPolicyEnvelope, detail *adExecDetail, rec *StandaloneRunRecord, runPath string) (bool, error) {
	var revReq struct {
		SubmissionID         string `json:"submissionId"`
		Verdict              string `json:"verdict"`
		Reason               string `json:"reason"`
		AnyPullAlreadyMerged bool   `json:"anyPullAlreadyMerged"`
	}
	err := call(ctx, "get_revision_request", map[string]any{
		"projectId":    sc.Project,
		"taskId":       rec.Task,
		"executionId":  rec.ExecutionID,
		"submissionId": rec.SubmissionID,
	}, &revReq)
	if err != nil {
		if strings.Contains(err.Error(), "REVISION_NOT_AVAILABLE") {
			return false, nil
		}
		return false, err
	}
	if revReq.Verdict != "Reject" {
		return false, nil
	}
	if grant.RevisionLimit >= 0 && rec.RevisionRound >= grant.RevisionLimit {
		rec.LocalState = "Paused"
		rec.BlockedReason = "REVISION_LIMIT"
		_ = r.persistRun(runPath, *rec)
		return false, errors.New("delivery: REVISION_LIMIT")
	}
	if _, _, verr := r.verifyLiveAuthority(ctx, req, pol, rec.ExecutionID, rec.ExecutionCycle, "revise_on_rejection", nil); verr != nil {
		rec.LocalState = "Paused"
		rec.BlockedReason = verr.Error()
		_ = r.persistRun(runPath, *rec)
		return false, verr
	}
	opID := newOpUUID()
	rec.PendingOp = &StandalonePendingOp{
		OperationID:   opID,
		OpType:        "task.execution.revision.begin",
		RequestDigest: opRequestDigest("FormalRejection", revReq.SubmissionID, fmt.Sprint(rec.RevisionRound)),
		CreatedAt:     r.now().Format(time.RFC3339),
	}
	if err := r.persistRun(runPath, *rec); err != nil {
		return false, err
	}
	var started struct {
		RevisionRound int        `json:"revisionRound"`
		Execution     adExecView `json:"execution"`
	}
	err = ser.WithWrite(ctx, rec.LeaseGeneration, func(cur ExecutionLeaseState) (int64, time.Time, time.Time, error) {
		tv, _ := detail.TaskVersion.Int64()
		pv, _ := pol.Policy.PolicyVersion.Int64()
		av, _ := pol.Policy.AssignmentVersion.Int64()
		cerr := call(ctx, "begin_revision", map[string]any{
			"projectId":                 sc.Project,
			"taskId":                    rec.Task,
			"operationId":               opID,
			"expectedVersion":           tv,
			"expectedPolicyVersion":     pv,
			"expectedAssignmentVersion": av,
			"executionId":               cur.ExecutionID,
			"executionCycle":            cur.ExecutionCycle,
			"leaseGeneration":           cur.LeaseGeneration,
			"deviceId":                  sc.DeviceID,
			"expectedExecutionVersion":  cur.ExecutionVersion,
			"expectedRevisionRound":     rec.RevisionRound,
			"triggerType":               "FormalRejection",
			"submissionId":              revReq.SubmissionID,
			"reason":                    revReq.Reason,
			"failureCategory":           "code",
		}, &started)
		if cerr != nil {
			return 0, time.Time{}, time.Time{}, cerr
		}
		adoptStandaloneExec(rec, &started.Execution)
		return rec.ExecutionVersion, time.Time{}, time.Time{}, nil
	})
	if err != nil {
		if strings.Contains(err.Error(), "REVISION_LIMIT") {
			rec.PendingOp = nil
			rec.LocalState = "Paused"
			rec.BlockedReason = "REVISION_LIMIT"
			_ = r.persistRun(runPath, *rec)
		}
		return false, err
	}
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
		if rec.HeadSHA != "" {
			rec.BaseSHA = rec.HeadSHA
		}
		rec.CommitSHA = ""
	}
	rec.TestPassed = false
	rec.TestedSnapshotDigest = ""
	return true, r.persistRun(runPath, *rec)
}

// tryDiagnoseCiFailure classifies CI failures (code vs credential/service/environment)
// and ONLY acts on failures bound to THIS task's exact PR binding AND authoritative current
// evidence head SHA (rejecting stale local heads and other PR bindings' heads, B17–B19).
func (r *StandaloneRunner) tryDiagnoseCiFailure(ctx context.Context, call MCPCallFn, ser *ExecutionSerializer, req TaskStepRequest, sc ScopeRecord, grant StandaloneGrantDoc, pol *adPolicyEnvelope, detail *adExecDetail, rec *StandaloneRunRecord, runPath string, ev *adDeliveryEvidencePayload) (bool, error) {
	// Resolve the SINGLE authoritative current head for rec.PullBindingID ONLY!
	var currentBoundHead string
	var targetBindingID string
	if rec.PullBindingID != "" {
		targetBindingID = rec.PullBindingID
		for _, p := range ev.Pulls {
			if p.PullBindingID == rec.PullBindingID {
				currentBoundHead = strings.ToLower(strings.TrimSpace(p.HeadSHA))
				break
			}
		}
	} else if len(ev.Pulls) == 1 {
		targetBindingID = ev.Pulls[0].PullBindingID
		currentBoundHead = strings.ToLower(strings.TrimSpace(ev.Pulls[0].HeadSHA))
	}
	if currentBoundHead == "" {
		return false, nil
	}
	// If local run already moved to a newer head that does not match evidence yet, wait (never act on stale head).
	if rec.HeadSHA != "" && !strings.EqualFold(strings.TrimSpace(rec.HeadSHA), currentBoundHead) {
		return false, nil
	}
	var failedCheck *ADCheckRun
	for idx := range ev.Checks {
		c := ev.Checks[idx]
		if c.Result != "failure" && c.Result != "error" {
			continue
		}
		if c.PullBindingID != "" && targetBindingID != "" && c.PullBindingID != targetBindingID {
			continue
		}
		if strings.ToLower(strings.TrimSpace(c.HeadSHA)) != currentBoundHead {
			continue
		}
		failedCheck = &ev.Checks[idx]
		break
	}
	if failedCheck == nil {
		return false, nil
	}
	gc, _ := r.newGitClient()
	if gc != nil {
		primaryDir := firstNonEmpty(grant.WorkspacePath, firstNonEmpty(grant.WorkspaceRootPath, sc.WorktreePath))
		_ = gc.VerifyRepoAndBase(ctx, primaryDir, r.cfg.RemoteName, ptrStrLocal(pol.BoundRepository), ptrNumStrLocal(pol.Policy.RepositoryID), ptrStrLocal(pol.Policy.TargetBranch))
	}
	logText, httpStatus, _ := FetchBoundedCiLog(ctx, gc, *failedCheck, r.cfg.AllowedCIHost)
	category, summary := ClassifyCiFailure(httpStatus, *failedCheck, logText)
	rec.FailureCategory = category
	rec.LastRevisionReason = summary

	// Non-code failures (service/credential/environment) NEVER call model or consume revision rounds!
	if category != "code" {
		rec.LocalState = "Paused"
		rec.BlockedReason = "non_code_failure:" + category
		rec.LastAction = "non_code_failure:" + category
		_ = r.persistRun(runPath, *rec)
		return false, nil
	}
	if grant.RevisionLimit >= 0 && rec.RevisionRound >= grant.RevisionLimit {
		rec.LocalState = "Paused"
		rec.BlockedReason = "REVISION_LIMIT"
		_ = r.persistRun(runPath, *rec)
		return false, errors.New("delivery: REVISION_LIMIT")
	}
	if _, _, verr := r.verifyLiveAuthority(ctx, req, pol, rec.ExecutionID, rec.ExecutionCycle, "revise_on_ci", nil); verr != nil {
		rec.LocalState = "Paused"
		rec.BlockedReason = verr.Error()
		_ = r.persistRun(runPath, *rec)
		return false, verr
	}
	opID := newOpUUID()
	rec.PendingOp = &StandalonePendingOp{
		OperationID:   opID,
		OpType:        "task.execution.revision.begin",
		RequestDigest: opRequestDigest("CiFailure", failedCheck.CheckKey, failedCheck.HeadSHA, failedCheck.RunID.String()),
		CreatedAt:     r.now().Format(time.RFC3339),
	}
	if err := r.persistRun(runPath, *rec); err != nil {
		return false, err
	}
	var started struct {
		RevisionRound int        `json:"revisionRound"`
		Execution     adExecView `json:"execution"`
	}
	err := ser.WithWrite(ctx, rec.LeaseGeneration, func(cur ExecutionLeaseState) (int64, time.Time, time.Time, error) {
		tv, _ := detail.TaskVersion.Int64()
		pv, _ := pol.Policy.PolicyVersion.Int64()
		av, _ := pol.Policy.AssignmentVersion.Int64()
		cerr := call(ctx, "begin_revision", map[string]any{
			"projectId":                 sc.Project,
			"taskId":                    rec.Task,
			"operationId":               opID,
			"expectedVersion":           tv,
			"expectedPolicyVersion":     pv,
			"expectedAssignmentVersion": av,
			"executionId":               cur.ExecutionID,
			"executionCycle":            cur.ExecutionCycle,
			"leaseGeneration":           cur.LeaseGeneration,
			"deviceId":                  sc.DeviceID,
			"expectedExecutionVersion":  cur.ExecutionVersion,
			"expectedRevisionRound":     rec.RevisionRound,
			"triggerType":               "CiFailure",
			"pullBindingId":             rec.PullBindingID,
			"headSha":                   failedCheck.HeadSHA,
			"checkKey":                  failedCheck.CheckKey,
			"runId":                     failedCheck.RunID.String(),
			"attempt":                   failedCheck.Attempt,
			"failureCategory":           category,
			"reason":                    summary,
		}, &started)
		if cerr != nil {
			return 0, time.Time{}, time.Time{}, cerr
		}
		adoptStandaloneExec(rec, &started.Execution)
		return rec.ExecutionVersion, time.Time{}, time.Time{}, nil
	})
	if err != nil {
		if strings.Contains(err.Error(), "REVISION_LIMIT") {
			rec.PendingOp = nil
			rec.LocalState = "Paused"
			rec.BlockedReason = "REVISION_LIMIT"
			_ = r.persistRun(runPath, *rec)
		}
		return false, err
	}
	rec.PendingOp = nil
	rec.LocalState = "Revising"
	rec.BlockedReason = ""
	rec.LastAction = fmt.Sprintf("revision_r%d_ci_failure", started.RevisionRound)
	if rec.HeadSHA != "" {
		rec.BaseSHA = rec.HeadSHA
	}
	rec.CommitSHA = ""
	rec.TestPassed = false
	rec.TestedSnapshotDigest = ""
	return true, r.persistRun(runPath, *rec)
}

// stepNonCode implements full AD6 Files/Link/Text delivery (P1-3):
// submission-only staging (never comment), get_delivery_evidence verification,
// AND formal C05-serialized submit_execution receipt (ZERO Git operations).
func (r *StandaloneRunner) stepNonCode(ctx context.Context, call MCPCallFn, ser *ExecutionSerializer, req TaskStepRequest, sc ScopeRecord, grant StandaloneGrantDoc, pol *adPolicyEnvelope, detail *adExecDetail, rec *StandaloneRunRecord, runPath string, outboundCand *OutboundApprovalBinding) (TaskStepOutcome, error) {
	var attachmentIDs []string
	var link, note string
	evArgs := map[string]any{
		"projectId":   sc.Project,
		"taskId":      rec.Task,
		"executionId": rec.ExecutionID,
	}

	switch pol.Deliverable {
	case "Files":
		if len(rec.StagedFiles) == 0 {
			if _, _, err := r.freezeFilesManifest(grant, rec, runPath); err != nil {
				return TaskStepOutcome{State: "Paused", BlockedReason: "files_manifest_failed"}, err
			}
		}
		root := firstNonEmpty(grant.WorkspacePath, grant.WorkspaceRootPath)
		// B20 / P12-09a: Re-verify full frozen manifest digest against disk & approved digest right before uploading!
		liveDigest, _, derr := computeLiveFilesManifestDigest(root, rec.StagedFiles)
		if derr != nil {
			return TaskStepOutcome{State: "Paused", BlockedReason: "invalid_deliverable_file"}, derr
		}
		if req.ApprovedOutbound != nil && req.ApprovedOutbound.Status == "approved" && req.ApprovedOutbound.ArtifactDigest != "" && liveDigest != req.ApprovedOutbound.ArtifactDigest {
			return TaskStepOutcome{State: "Paused", BlockedReason: "staged_file_changed_after_approval"}, errors.New("delivery: staged file manifest changed after approval; old approval invalidated")
		}
		for idx := range rec.StagedFiles {
			sf := &rec.StagedFiles[idx]
			if sf.FileID == "" {
				if _, _, err := r.verifyLiveAuthority(ctx, req, pol, rec.ExecutionID, rec.ExecutionCycle, "upload_files", outboundCand); err != nil {
					return TaskStepOutcome{State: "Paused", BlockedReason: err.Error()}, err
				}
				data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(sf.RelPath)))
				if err != nil {
					return TaskStepOutcome{State: "Paused", BlockedReason: err.Error()}, err
				}
				// Round-2 #4 & B20: Verify file content still matches its pre-approval ContentSHA256 before uploading!
				sum := sha256.Sum256(data)
				actualSHA := hex.EncodeToString(sum[:])
				if sf.ContentSHA256 == "" || actualSHA != sf.ContentSHA256 {
					return TaskStepOutcome{State: "Paused", BlockedReason: "staged_file_changed_after_approval"}, errors.New("delivery: staged file content changed after manifest freeze/approval")
				}
				rec.PendingOp = &StandalonePendingOp{
					OperationID:   sf.UploadID,
					OpType:        "post_file.submission",
					RequestDigest: actualSHA,
					BranchName:    sf.Name,
					CreatedAt:     r.now().Format(time.RFC3339),
				}
				if err := r.persistRun(runPath, *rec); err != nil {
					return TaskStepOutcome{State: "Paused", BlockedReason: "persist_failed"}, err
				}
				var uploaded struct {
					FileID      string `json:"fileId"`
					Destination string `json:"destination"`
					Attached    bool   `json:"attached"`
				}
				if err := call(ctx, "post_file", map[string]any{
					"projectId":     sc.Project,
					"taskId":        rec.Task,
					"destination":   "submission",
					"name":          sf.Name,
					"version":       mustInt64Num(detail.TaskVersion),
					"uploadId":      sf.UploadID,
					"contentBase64": base64.StdEncoding.EncodeToString(data),
				}, &uploaded); err != nil {
					return TaskStepOutcome{State: "Paused", BlockedReason: err.Error()}, err
				}
				if uploaded.Destination != "submission" || uploaded.Attached || uploaded.FileID == "" {
					return TaskStepOutcome{State: "Paused", BlockedReason: "submission_isolation_violated"}, errors.New("delivery: staged file did not honor submission isolation")
				}
				sf.FileID = uploaded.FileID
				rec.PendingOp = nil
				if err := r.persistRun(runPath, *rec); err != nil {
					return TaskStepOutcome{State: "Paused", BlockedReason: "persist_failed"}, err
				}
			}
			attachmentIDs = append(attachmentIDs, sf.FileID)
		}
		evArgs["stagedAttachmentIds"] = attachmentIDs
		note = firstNonEmpty(rec.CandidateNote, fmt.Sprintf("Automated Files delivery (%d file(s), exec %s).", len(attachmentIDs), rec.ExecutionID))

	case "Link":
		rawLink := strings.TrimSpace(rec.CandidateLink)
		u, err := url.Parse(rawLink)
		if rawLink == "" || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return TaskStepOutcome{State: "Paused", BlockedReason: "invalid_https_link"}, errors.New("delivery: Link deliverable requires an HTTPS URL without userinfo")
		}
		link = u.String()
		evArgs["candidateLink"] = link
		note = firstNonEmpty(rec.CandidateNote, "Automated Link delivery.")

	case "Text":
		note = strings.TrimSpace(rec.CandidateNote)
		if note == "" {
			return TaskStepOutcome{State: "Paused", BlockedReason: "missing_text_note"}, errors.New("delivery: Text deliverable requires CandidateNote")
		}
		evArgs["candidateNote"] = note
	}

	var evResp adDeliveryEvidenceResp
	if err := call(ctx, "get_delivery_evidence", evArgs, &evResp); err != nil {
		return TaskStepOutcome{State: rec.LocalState, BlockedReason: "evidence_failed"}, err
	}
	if evResp.Current == nil || !evResp.Current.Complete {
		blocked := "evidence_unavailable"
		if evResp.Current != nil {
			blocked = strings.Join(evResp.Current.BlockedReasons, ",")
		}
		rec.BlockedReason = blocked
		_ = r.persistRun(runPath, *rec)
		return TaskStepOutcome{State: rec.LocalState, Action: "noncode_waiting_evidence", BlockedReason: blocked, WaitingExternal: true}, nil
	}

	if _, _, err := r.verifyLiveAuthority(ctx, req, pol, rec.ExecutionID, rec.ExecutionCycle, "submit_review", outboundCand); err != nil {
		return TaskStepOutcome{State: "Paused", BlockedReason: err.Error()}, err
	}
	opID := newOpUUID()
	rec.PendingOp = &StandalonePendingOp{
		OperationID:   opID,
		OpType:        "task.execution.submit",
		RequestDigest: opRequestDigest(evResp.Current.EvidenceVersion.String(), evResp.Current.Digest),
		CreatedAt:     r.now().Format(time.RFC3339),
	}
	if err := r.persistRun(runPath, *rec); err != nil {
		return TaskStepOutcome{State: "Paused", BlockedReason: "persist_failed"}, err
	}
	err := ser.WithWrite(ctx, rec.LeaseGeneration, func(cur ExecutionLeaseState) (int64, time.Time, time.Time, error) {
		tv, _ := detail.TaskVersion.Int64()
		pv, _ := pol.Policy.PolicyVersion.Int64()
		av, _ := pol.Policy.AssignmentVersion.Int64()
		evVer, _ := evResp.Current.EvidenceVersion.Int64()
		args := map[string]any{
			"projectId":                 sc.Project,
			"taskId":                    rec.Task,
			"operationId":               opID,
			"expectedVersion":           tv,
			"expectedPolicyVersion":     pv,
			"expectedAssignmentVersion": av,
			"executionId":               cur.ExecutionID,
			"executionCycle":            cur.ExecutionCycle,
			"leaseGeneration":           cur.LeaseGeneration,
			"deviceId":                  sc.DeviceID,
			"revisionRound":             rec.RevisionRound,
			"evidenceVersion":           evVer,
			"expectedEvidenceDigest":    evResp.Current.Digest,
			"pullBindingIds":            []string{},
			"note":                      note,
		}
		if len(attachmentIDs) > 0 {
			args["attachmentIds"] = attachmentIDs
		}
		if link != "" {
			args["link"] = link
		}
		var submitted struct {
			Receipt          struct{ SubmissionID string `json:"submissionId"` } `json:"receipt"`
			ExecutionVersion json.Number                                         `json:"executionVersion"`
		}
		if cerr := call(ctx, "submit_execution", args, &submitted); cerr != nil {
			return 0, time.Time{}, time.Time{}, cerr
		}
		rec.SubmissionID = submitted.Receipt.SubmissionID
		nextVer, _ := submitted.ExecutionVersion.Int64()
		rec.ExecutionVersion = nextVer
		rec.PendingOp = nil
		rec.LocalState = "WaitingReview"
		rec.BlockedReason = ""
		_ = r.persistRun(runPath, *rec)
		return nextVer, time.Time{}, time.Time{}, nil
	})
	if err != nil {
		return TaskStepOutcome{State: "Submitting", BlockedReason: err.Error(), PendingOpType: "task.execution.submit"}, err
	}
	return TaskStepOutcome{State: "WaitingReview", Action: "submitted", WaitingExternal: true, ExecutionID: rec.ExecutionID, ExecutionCycle: rec.ExecutionCycle, ExecutionVersion: rec.ExecutionVersion, LeaseGeneration: rec.LeaseGeneration}, nil
}

func (r *StandaloneRunner) reportProgressSerialized(ctx context.Context, call MCPCallFn, ser *ExecutionSerializer, sc ScopeRecord, taskID string, rec *StandaloneRunRecord, state, action string, blocked []string) error {
	return ser.WithWrite(ctx, rec.LeaseGeneration, func(cur ExecutionLeaseState) (int64, time.Time, time.Time, error) {
		var out struct {
			Execution adExecView `json:"execution"`
		}
		err := call(ctx, "report_execution_progress", map[string]any{
			"projectId":                sc.Project,
			"taskId":                   taskID,
			"operationId":              newOpUUID(),
			"executionId":              cur.ExecutionID,
			"executionCycle":           cur.ExecutionCycle,
			"leaseGeneration":          cur.LeaseGeneration,
			"deviceId":                 sc.DeviceID,
			"expectedExecutionVersion": cur.ExecutionVersion,
			"state":                    state,
			"lastAction":               action,
			"blockedReasons":           blocked,
		}, &out)
		if err != nil {
			return 0, time.Time{}, time.Time{}, err
		}
		adoptStandaloneExec(rec, &out.Execution)
		return rec.ExecutionVersion, time.Time{}, time.Time{}, nil
	})
}

func isPeriodicRecheckReason(reason string) bool {
	switch reason {
	case "authorized_periodic_recheck", "external_wait_recheck", "degraded_sse_fallback_poll":
		return true
	default:
		return false
	}
}

func pendingOpTypeOf(p *StandalonePendingOp) string {
	if p == nil {
		return ""
	}
	return p.OpType
}

func adoptStandaloneExec(rec *StandaloneRunRecord, e *adExecView) {
	rec.ExecutionID = e.ExecutionID
	rec.ExecutionCycle = mustInt64Num(e.ExecutionCycle)
	rec.ExecutionVersion = mustInt64Num(e.ExecutionVersion)
	rec.LeaseGeneration = mustInt64Num(e.LeaseGeneration)
	rec.LeaseExpiresAt = e.LeaseExpiresAt
	rec.RevisionRound = e.RevisionRound
}

func mustInt64Num(n json.Number) int64 {
	v, _ := n.Int64()
	return v
}

func ptrStrLocal(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func ptrNumStrLocal(p *json.Number) string {
	if p == nil {
		return ""
	}
	return p.String()
}

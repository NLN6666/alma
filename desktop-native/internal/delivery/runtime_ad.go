//go:build !js

package delivery

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// MCPAgentConfig matches ALMA_AVATAR_MCP_FILE entries (single-project, non-manage bearer token).
type MCPAgentConfig struct {
	Panel   string `json:"panel"`
	User    string `json:"user"`
	Project string `json:"project"`
	Token   string `json:"token"`
}

// RuntimeBridge connects internal/delivery's scheduler & --stdio-v1 worker directly
// to the CollabPanel C01-C14 MCP contract, local grant files, and durable runs/*.json
// with zero UI dependencies (P12-03, P12-05, P12-07, P12-08, P12-10).
type RuntimeBridge struct {
	StoreDir       string
	MCPFile        string
	HTTPClient     *http.Client
	NowFn          func() time.Time
	StepRunnerHook func(ctx context.Context, req TaskStepRequest, grant LegacyGrantDoc, call MCPCallFn) (TaskStepOutcome, error)
}

// MCPCallFn invokes a CollabPanel MCP tool by name with JSON arguments.
type MCPCallFn func(ctx context.Context, name string, args any, out any) error

func (b *RuntimeBridge) now() time.Time {
	if b.NowFn != nil {
		return b.NowFn().UTC()
	}
	return time.Now().UTC()
}

func (b *RuntimeBridge) mcpFile() string {
	if strings.TrimSpace(b.MCPFile) != "" {
		return b.MCPFile
	}
	return strings.TrimSpace(os.Getenv("ALMA_AVATAR_MCP_FILE"))
}

// LoadAgentForScope resolves a single-project, non-manage MCP token for (panel, user, project).
// Supports both array format and legacy single-object format in ALMA_AVATAR_MCP_FILE.
func (b *RuntimeBridge) LoadAgentForScope(panel, user, project string) (MCPAgentConfig, error) {
	path := b.mcpFile()
	if path == "" {
		return MCPAgentConfig{}, errors.New("delivery: ALMA_AVATAR_MCP_FILE not configured")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return MCPAgentConfig{}, fmt.Errorf("delivery: read MCP config: %w", err)
	}
	normPanel := strings.TrimRight(strings.ToLower(strings.TrimSpace(panel)), "/") + "/"
	match := func(c MCPAgentConfig) bool {
		cp := strings.TrimRight(strings.ToLower(strings.TrimSpace(c.Panel)), "/") + "/"
		return cp == normPanel && c.User == user && c.Project == project && strings.TrimSpace(c.Token) != ""
	}
	var list []MCPAgentConfig
	if json.Unmarshal(raw, &list) == nil {
		for _, item := range list {
			if match(item) {
				item.Panel = strings.TrimRight(strings.TrimSpace(item.Panel), "/") + "/"
				return item, nil
			}
		}
	}
	var single MCPAgentConfig
	if json.Unmarshal(raw, &single) == nil && match(single) {
		single.Panel = strings.TrimRight(strings.TrimSpace(single.Panel), "/") + "/"
		return single, nil
	}
	return MCPAgentConfig{}, errors.New("delivery: no matching single-project MCP credential for scope")
}

// CallMCP invokes a CollabPanel MCP tool using a strict no-redirect HTTP client.
func (b *RuntimeBridge) CallMCP(ctx context.Context, ag MCPAgentConfig, name string, args any, out any) error {
	hc := b.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	cloned := *hc
	cloned.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	data, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": name, "arguments": args},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ag.Panel+"mcp", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+ag.Token)
	resp, err := cloned.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("delivery: MCP %s HTTP %d", name, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		for _, line := range bytes.Split(raw, []byte("\n")) {
			if bytes.HasPrefix(line, []byte("data:")) {
				raw = bytes.TrimSpace(line[5:])
				break
			}
		}
	}
	var reply struct {
		ID     int `json:"id"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.ID != 1 || len(reply.Result.Content) != 1 || reply.Result.Content[0].Type != "text" {
		return fmt.Errorf("delivery: invalid MCP response for %s", name)
	}
	text := reply.Result.Content[0].Text
	if reply.Result.IsError {
		return fmt.Errorf("delivery: panel refusal on %s: %s", name, text)
	}
	if out != nil && json.Unmarshal([]byte(text), out) != nil {
		return fmt.Errorf("delivery: decode MCP result for %s", name)
	}
	return nil
}

// VerifyToken enforces single-project, non-manage (panel:read + panel:write only) scope via whoami.
func (b *RuntimeBridge) VerifyToken(ctx context.Context, call MCPCallFn, user, project string) error {
	var me struct {
		UserID string `json:"userId"`
		Token  struct {
			Scopes     []string `json:"scopes"`
			ProjectIDs []string `json:"projectIds"`
		} `json:"token"`
	}
	if err := call(ctx, "whoami", struct{}{}, &me); err != nil {
		return err
	}
	if me.UserID != user || !slices.Equal(me.Token.ProjectIDs, []string{project}) {
		return errors.New("delivery: token user or project scope mismatch")
	}
	if slices.Contains(me.Token.Scopes, "panel:manage") {
		return errors.New("delivery: panel:manage token is forbidden for avatar execution")
	}
	if !slices.Contains(me.Token.Scopes, "panel:read") || !slices.Contains(me.Token.Scopes, "panel:write") {
		return errors.New("delivery: token requires both panel:read and panel:write")
	}
	for _, sc := range me.Token.Scopes {
		if sc != "panel:read" && sc != "panel:write" {
			return errors.New("delivery: unexpected extra token scope: " + sc)
		}
	}
	return nil
}

// SyncRevoke implements RevokeSyncer (C11 reconciliation + C06 idempotent revoke_execution_grant).
func (b *RuntimeBridge) SyncRevoke(ctx context.Context, sc ScopeRecord) (bool, error) {
	if sc.PendingRemoteRevokeOp == "" {
		return true, nil
	}
	ag, err := b.LoadAgentForScope(sc.Panel, sc.User, sc.Project)
	if err != nil {
		return false, err
	}
	call := func(c context.Context, name string, args, out any) error { return b.CallMCP(c, ag, name, args, out) }
	if err := b.VerifyToken(ctx, call, sc.User, sc.Project); err != nil {
		return false, err
	}
	var opRes struct {
		Status string `json:"status"`
	}
	if call(ctx, "get_operation_result", map[string]any{
		"projectId":     sc.Project,
		"operationId":   sc.PendingRemoteRevokeOp,
		"operationType": "task.execution.grant.revoke",
	}, &opRes) == nil && opRes.Status == "Succeeded" {
		return true, nil
	}
	grantID := sc.ScopeID
	panelGrantVersion := sc.PanelGrantVersion
	if sc.GrantRef != "" {
		if raw, rerr := os.ReadFile(sc.GrantRef); rerr == nil {
			var lg LegacyGrantDoc
			if json.Unmarshal(raw, &lg) == nil {
				if lg.GrantID != "" {
					grantID = lg.GrantID
				}
				if panelGrantVersion <= 0 && lg.GrantVersion > 0 {
					panelGrantVersion = lg.GrantVersion
				}
			}
		}
	}
	if panelGrantVersion <= 0 {
		panelGrantVersion = sc.GrantVersion
	}
	var ack struct {
		Revoked bool `json:"revoked"`
	}
	err = call(ctx, "revoke_execution_grant", map[string]any{
		"projectId":            sc.Project,
		"operationId":          sc.PendingRemoteRevokeOp,
		"grantId":              grantID,
		"expectedGrantVersion": panelGrantVersion,
		"reason":               firstNonEmpty(sc.PausedReason, "member_revoked_local"),
	}, &ack)
	if err != nil {
		return false, err
	}
	if !ack.Revoked {
		return false, errors.New("delivery: remote revoke_execution_grant returned revoked=false")
	}
	return true, nil
}

// ConfirmedClaimedCycles implements ClaimedInspector: verifies pre-leave claimed executions
// via C11/C04 before adding them to ContinueClaimedOnly's frozen set (ARC 2.2).
func (b *RuntimeBridge) ConfirmedClaimedCycles(ctx context.Context, sc ScopeRecord) ([]ClaimedCycleRef, error) {
	runsDir := filepath.Join(b.StoreDir, "runs")
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		return nil, nil
	}
	ag, agErr := b.LoadAgentForScope(sc.Panel, sc.User, sc.Project)
	var call MCPCallFn
	if agErr == nil {
		call = func(c context.Context, name string, args, out any) error { return b.CallMCP(c, ag, name, args, out) }
	}
	var confirmed []ClaimedCycleRef
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(runsDir, e.Name()))
		if rerr != nil {
			continue
		}
		var rec LegacyRunDoc
		if json.Unmarshal(raw, &rec) != nil || rec.Project != sc.Project || rec.User != sc.User || rec.LocalState == "Completed" {
			continue
		}
		if rec.ExecutionID != "" && rec.ExecutionCycle > 0 && (rec.PendingOp == nil || rec.PendingOp.OpType != "task.execution.claim") {
			confirmed = append(confirmed, ClaimedCycleRef{
				TaskID:         rec.Task,
				ExecutionID:    rec.ExecutionID,
				ExecutionCycle: rec.ExecutionCycle,
			})
			continue
		}
		// Unconfirmed claim: verify via C11/C04 before admitting into the frozen set.
		if call != nil && rec.PendingOp != nil && rec.PendingOp.OpType == "task.execution.claim" {
			var detail struct {
				Execution *struct {
					ExecutionID    string      `json:"executionId"`
					ExecutionCycle json.Number `json:"executionCycle"`
					DeviceID       string      `json:"deviceId"`
					MemberID       string      `json:"memberId"`
				} `json:"execution"`
			}
			if call(ctx, "get_task_execution", map[string]any{"projectId": sc.Project, "taskId": rec.Task}, &detail) == nil &&
				detail.Execution != nil && detail.Execution.MemberID == sc.User && detail.Execution.DeviceID == sc.DeviceID {
				cyc, _ := detail.Execution.ExecutionCycle.Int64()
				if cyc > 0 {
					confirmed = append(confirmed, ClaimedCycleRef{
						TaskID:         rec.Task,
						ExecutionID:    detail.Execution.ExecutionID,
						ExecutionCycle: cyc,
					})
				}
			}
		}
	}
	return confirmed, nil
}

// Callbacks returns ExecutionStepCallbacks wired to this bridge for GatedADExecutor.
func (b *RuntimeBridge) Callbacks() ExecutionStepCallbacks {
	return ExecutionStepCallbacks{
		ObserveTask:              b.observeTask,
		PrepareOutboundCandidate: b.prepareOutboundCandidate,
		VerifyPanelPolicy:        b.verifyPanelPolicy,
		RunOneStep:               b.runOneStep,
	}
}

// observeTask executes strictly read-only discovery (C01 + C04) and produces a planned-steps preview.
// NEVER claims, calls models, runs local commands, or writes business state.
func (b *RuntimeBridge) observeTask(ctx context.Context, sc ScopeRecord, taskID string) (ObservePlan, error) {
	plan := ObservePlan{
		TaskID:       taskID,
		PlannedSteps: []string{"verify_token", "read_delivery_policy", "inspect_task_execution"},
		ObservedAt:   b.now().Format(time.RFC3339),
	}
	ag, err := b.LoadAgentForScope(sc.Panel, sc.User, sc.Project)
	if err != nil {
		plan.BlockedReasons = append(plan.BlockedReasons, "token_missing")
		return plan, nil
	}
	call := func(c context.Context, name string, args, out any) error { return b.CallMCP(c, ag, name, args, out) }
	if err := b.VerifyToken(ctx, call, sc.User, sc.Project); err != nil {
		plan.BlockedReasons = append(plan.BlockedReasons, "token_invalid")
		return plan, nil
	}
	if taskID == "" {
		// Paginated C02 ready candidate scan (read-only).
		args := map[string]any{"projectId": sc.Project, "limit": 50}
		count := 0
		for {
			var page struct {
				Items      []struct{ TaskID string `json:"taskId"` } `json:"items"`
				NextCursor *string                                   `json:"nextCursor"`
			}
			if err := call(ctx, "list_ready_assignments", args, &page); err != nil {
				return plan, err
			}
			count += len(page.Items)
			if page.NextCursor == nil || *page.NextCursor == "" {
				break
			}
			args["cursor"] = *page.NextCursor
		}
		plan.PlannedSteps = append(plan.PlannedSteps, fmt.Sprintf("observe_ready_candidates(%d)", count))
		plan.BlockedReasons = append(plan.BlockedReasons, "pilot_mode_observe")
		return plan, nil
	}
	var pol struct {
		SchemaVersion    int         `json:"schemaVersion"`
		TaskVersion      json.Number `json:"taskVersion"`
		Deliverable      string      `json:"deliverable"`
		ExecutionEnabled bool        `json:"executionEnabled"`
		Policy           *struct {
			Mode           string   `json:"mode"`
			AllowedActions []string `json:"allowedActions"`
		} `json:"policy"`
	}
	if err := call(ctx, "get_delivery_policy", map[string]any{"projectId": sc.Project, "taskId": taskID}, &pol); err != nil {
		return plan, err
	}
	plan.TaskVersion = pol.TaskVersion.String()
	if !pol.ExecutionEnabled {
		plan.BlockedReasons = append(plan.BlockedReasons, "EXECUTION_DISABLED")
	}
	if pol.Policy != nil {
		if pol.Policy.Mode != "Agent" {
			plan.BlockedReasons = append(plan.BlockedReasons, "policy_mode_manual")
		}
		plan.PlannedSteps = append(plan.PlannedSteps, pol.Policy.AllowedActions...)
	}
	var detail struct {
		TaskState string `json:"taskState"`
	}
	if err := call(ctx, "get_task_execution", map[string]any{"projectId": sc.Project, "taskId": taskID}, &detail); err == nil {
		if detail.TaskState == "Locked" {
			plan.BlockedReasons = append(plan.BlockedReasons, "task_locked")
		}
	}
	plan.BlockedReasons = append(plan.BlockedReasons, "pilot_mode_observe")
	return plan, nil
}

func (b *RuntimeBridge) prepareOutboundCandidate(_ context.Context, sc ScopeRecord, taskID string) (*OutboundApprovalBinding, string, error) {
	if taskID == "" {
		return nil, "claim", nil
	}
	rec, ok := b.loadRun(sc.Panel, sc.User, sc.Project, taskID)
	if !ok || rec.LocalState == "" || rec.LocalState == "WaitingAuthorization" {
		return nil, "claim", nil
	}
	switch rec.LocalState {
	case "Publishing":
		digest := firstNonEmpty(rec.CommitSHA, rec.TestedSnapshotDigest)
		return &OutboundApprovalBinding{
			ScopeID:        sc.ScopeID,
			TaskID:         taskID,
			ExecutionID:    rec.ExecutionID,
			ExecutionCycle: rec.ExecutionCycle,
			Target:         firstNonEmpty(rec.BranchName, sc.Project),
			ArtifactDigest: digest,
			Actions:        []string{"git_push", "create_or_reuse_pr"},
			GrantVersion:   sc.GrantVersion,
			PolicyVersion:  rec.PolicyVersion,
		}, "git_push", nil
	case "Submitting", "WaitingCI", "WaitingMerge", "WaitingDeployment":
		digest := firstNonEmpty(rec.HeadSHA, firstNonEmpty(rec.CommitSHA, rec.TestedSnapshotDigest))
		return &OutboundApprovalBinding{
			ScopeID:        sc.ScopeID,
			TaskID:         taskID,
			ExecutionID:    rec.ExecutionID,
			ExecutionCycle: rec.ExecutionCycle,
			Target:         firstNonEmpty(rec.PullNumber, sc.Project),
			ArtifactDigest: digest,
			Actions:        []string{"submit_review"},
			GrantVersion:   sc.GrantVersion,
			PolicyVersion:  rec.PolicyVersion,
		}, "submit_review", nil
	default:
		return nil, "edit_local", nil
	}
}

func (b *RuntimeBridge) verifyPanelPolicy(ctx context.Context, sc ScopeRecord, taskID, _ string) (bool, error) {
	if taskID == "" {
		return true, nil
	}
	ag, err := b.LoadAgentForScope(sc.Panel, sc.User, sc.Project)
	if err != nil {
		return false, nil
	}
	call := func(c context.Context, name string, args, out any) error { return b.CallMCP(c, ag, name, args, out) }
	var pol struct {
		ExecutionEnabled bool `json:"executionEnabled"`
		Policy           *struct {
			Mode string `json:"mode"`
		} `json:"policy"`
	}
	if err := call(ctx, "get_delivery_policy", map[string]any{"projectId": sc.Project, "taskId": taskID}, &pol); err != nil {
		return false, err
	}
	return pol.ExecutionEnabled && pol.Policy != nil && pol.Policy.Mode == "Agent", nil
}

func (b *RuntimeBridge) runOneStep(ctx context.Context, req TaskStepRequest) (TaskStepOutcome, error) {
	sc := req.Scope
	ag, err := b.LoadAgentForScope(sc.Panel, sc.User, sc.Project)
	if err != nil {
		return TaskStepOutcome{State: "Paused", BlockedReason: "token_invalid"}, err
	}
	call := func(c context.Context, name string, args, out any) error { return b.CallMCP(c, ag, name, args, out) }
	if err := b.VerifyToken(ctx, call, sc.User, sc.Project); err != nil {
		return TaskStepOutcome{State: "Paused", BlockedReason: "token_invalid"}, err
	}
	var grant LegacyGrantDoc
	if sc.GrantRef != "" {
		if raw, rerr := os.ReadFile(sc.GrantRef); rerr == nil {
			_ = json.Unmarshal(raw, &grant)
		}
	}
	if b.StepRunnerHook != nil {
		return b.StepRunnerHook(ctx, req, grant, call)
	}

	// Default standalone worker C01->C04->C02->C03 claim & reconciliation path (zero model call checkpoint).
	taskID := req.TaskID
	if taskID == "" {
		var page struct {
			Items []struct {
				ProjectID string `json:"projectId"`
				TaskID    string `json:"taskId"`
			} `json:"items"`
		}
		if err := call(ctx, "list_ready_assignments", map[string]any{"projectId": sc.Project, "limit": 50}, &page); err != nil {
			return TaskStepOutcome{}, err
		}
		for _, it := range page.Items {
			if it.ProjectID == sc.Project && it.TaskID != "" {
				taskID = it.TaskID
				break
			}
		}
		if taskID == "" {
			return TaskStepOutcome{State: "Idle", Action: "no_ready_candidates"}, nil
		}
	}

	var pol struct {
		TaskVersion json.Number `json:"taskVersion"`
		Policy      *struct {
			PolicyVersion     json.Number `json:"policyVersion"`
			AssignmentVersion json.Number `json:"assignmentVersion"`
		} `json:"policy"`
	}
	if err := call(ctx, "get_delivery_policy", map[string]any{"projectId": sc.Project, "taskId": taskID}, &pol); err != nil {
		return TaskStepOutcome{}, err
	}
	var detail struct {
		TaskState   string      `json:"taskState"`
		TaskVersion json.Number `json:"taskVersion"`
		Execution   *struct {
			ExecutionID      string      `json:"executionId"`
			ExecutionCycle   json.Number `json:"executionCycle"`
			ExecutionVersion json.Number `json:"executionVersion"`
			LeaseGeneration  json.Number `json:"leaseGeneration"`
			State            string      `json:"state"`
			DeviceID         string      `json:"deviceId"`
		} `json:"execution"`
	}
	if err := call(ctx, "get_task_execution", map[string]any{"projectId": sc.Project, "taskId": taskID}, &detail); err != nil {
		return TaskStepOutcome{}, err
	}
	switch detail.TaskState {
	case "Locked":
		return TaskStepOutcome{State: "WaitingAuthorization", Action: "task_locked", BlockedReason: "task_locked", WaitingExternal: true}, nil
	case "InReview":
		return TaskStepOutcome{State: "WaitingReview", Action: "awaiting_human_review", WaitingExternal: true}, nil
	case "Done":
		var cyc int64
		if detail.Execution != nil {
			cyc, _ = detail.Execution.ExecutionCycle.Int64()
		}
		return TaskStepOutcome{
			State:  "Completed",
			Action: "task_done",
			ApprovedReceipt: &RecapApprovedTask{
				Panel:          sc.Panel,
				User:           sc.User,
				ProjectID:      sc.Project,
				ProjectName:    sc.ProjectName,
				TaskID:         taskID,
				ExecutionCycle: cyc,
				ReceiptID:      fmt.Sprintf("done_%s_%d", taskID, cyc),
				AvatarName:     sc.AvatarName,
				OccurredAt:     b.now().Format(time.RFC3339),
			},
		}, nil
	case "Ready":
		tv, _ := detail.TaskVersion.Int64()
		pv, _ := pol.Policy.PolicyVersion.Int64()
		av, _ := pol.Policy.AssignmentVersion.Int64()
		var claimed struct {
			Execution struct {
				ExecutionID      string      `json:"executionId"`
				ExecutionCycle   json.Number `json:"executionCycle"`
				ExecutionVersion json.Number `json:"executionVersion"`
				LeaseGeneration  json.Number `json:"leaseGeneration"`
			} `json:"execution"`
		}
		if err := call(ctx, "claim_task_execution", map[string]any{
			"projectId":                 sc.Project,
			"taskId":                    taskID,
			"operationId":               newOpUUID(),
			"expectedVersion":           tv,
			"expectedPolicyVersion":     pv,
			"expectedAssignmentVersion": av,
			"grantId":                   firstNonEmpty(grant.GrantID, sc.ScopeID),
			"grantVersion":              sc.GrantVersion,
			"agentId":                   "alma-avatar",
			"deviceId":                  sc.DeviceID,
			"expiresAt":                 sc.GrantExpiresAt,
		}, &claimed); err != nil {
			return TaskStepOutcome{State: "Paused", BlockedReason: err.Error()}, err
		}
		cyc, _ := claimed.Execution.ExecutionCycle.Int64()
		ver, _ := claimed.Execution.ExecutionVersion.Int64()
		lgen, _ := claimed.Execution.LeaseGeneration.Int64()
		return TaskStepOutcome{
			State:            "Preparing",
			Action:           "claimed",
			ExecutionID:      claimed.Execution.ExecutionID,
			ExecutionCycle:   cyc,
			ExecutionVersion: ver,
			LeaseGeneration:  lgen,
		}, nil
	default:
		if detail.Execution != nil {
			cyc, _ := detail.Execution.ExecutionCycle.Int64()
			ver, _ := detail.Execution.ExecutionVersion.Int64()
			lgen, _ := detail.Execution.LeaseGeneration.Int64()
			return TaskStepOutcome{
				State:            detail.Execution.State,
				Action:           "reconciled",
				ExecutionID:      detail.Execution.ExecutionID,
				ExecutionCycle:   cyc,
				ExecutionVersion: ver,
				LeaseGeneration:  lgen,
				WaitingExternal:  detail.Execution.State == "WaitingCI" || detail.Execution.State == "WaitingReview",
			}, nil
		}
		return TaskStepOutcome{State: "WaitingAuthorization", Action: "reconciled"}, nil
	}
}

type runFilePreview struct {
	LocalState           string `json:"localState"`
	ExecutionID          string `json:"executionId"`
	ExecutionCycle       int64  `json:"executionCycle"`
	BranchName           string `json:"branchName"`
	CommitSHA            string `json:"commitSha"`
	HeadSHA              string `json:"headSha"`
	TestedSnapshotDigest string `json:"testedSnapshotDigest"`
	PullNumber           string `json:"pullNumber"`
	PolicyVersion        string `json:"policyVersion"`
}

func (b *RuntimeBridge) loadRun(panel, user, project, task string) (runFilePreview, bool) {
	sum := sha256.Sum256([]byte(strings.Join([]string{panel, user, project, task}, "\x00")))
	path := filepath.Join(b.StoreDir, "runs", hex.EncodeToString(sum[:16])+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return runFilePreview{}, false
	}
	var out runFilePreview
	if json.Unmarshal(raw, &out) != nil {
		return runFilePreview{}, false
	}
	return out, true
}

func newOpUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

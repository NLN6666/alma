package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

// AD2-AD4 execution gate is open locally, subject to per-project policy.ExecutionEnabled
// and optional emergency kill-switch ALMA_DISABLE_COLLAB_AVATAR_EXEC=1.
const avatarExecutionGateOpen = true

func avatarExecutionAllowed() bool {
	return avatarExecutionGateOpen && os.Getenv("ALMA_DISABLE_COLLAB_AVATAR_EXEC") != "1"
}

func avatarEnabled() bool {
	return !webBuild && os.Getenv("ALMA_DISABLE_COLLAB_AVATAR") != "1"
}

var (
	errAvatarAuth       = errors.New("请为当前账号和项目配置单项目非管理分身 MCP 令牌（ALMA_AVATAR_MCP_FILE）。")
	errAvatarManageDeny = errors.New("分身授权拒绝使用包含 panel:manage 的管理令牌。")
	errAvatarReadOnly   = errors.New("分身授权需要 panel:write 权限，不能复用 P4 只读凭据。")
)

// avatarGrant stores local project-avatar configuration and pre-authorizations.
// No API keys or MCP tokens are ever written to this file.
type avatarGrant struct {
	Executor               *projectExecutor `json:"projectBot,omitempty"`
	Automatic              bool            `json:"automatic,omitempty"`
	GrantID                 string          `json:"grantId"`
	GrantVersion            int64           `json:"grantVersion"`
	PolicyGeneration        int64           `json:"policyGeneration,omitempty"`
	AgentID                 string          `json:"agentId"`
	DeviceID                string          `json:"deviceId"`
	Panel                   string          `json:"panel"`
	User                    string          `json:"user"`
	Project                 string          `json:"project"`
	Task                    string          `json:"task,omitempty"`
	DependsOnGroup          bool            `json:"dependsOnGroup,omitempty"`
	PreparingCheckpoint     bool            `json:"preparingCheckpoint,omitempty"`
	AllowedDispatchers      []string        `json:"allowedDispatchers,omitempty"`
	WorkspaceRootID         string          `json:"workspaceRootId,omitempty"`
	WorkspaceRootPath       string          `json:"workspaceRootPath,omitempty"`
	WorkspacePath           string          `json:"workspacePath,omitempty"`
	ReadableRefs            map[string]bool `json:"readableRefs"`
	WritablePaths           []string        `json:"writablePaths,omitempty"`
	TestCommand             string          `json:"testCommand,omitempty"`
	ModelKey                string          `json:"modelKey,omitempty"`
	ProviderID              string          `json:"providerId,omitempty"`
	ProviderName            string          `json:"providerName,omitempty"`
	ProviderType            string          `json:"providerType,omitempty"`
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
	MaxWallMinutes          int             `json:"maxWallMinutes"`
	LifetimeDays            int             `json:"lifetimeDays"`
	ExpiresAt               string          `json:"expiresAt"`
	RevisionLimit           int             `json:"revisionLimit"`
	PilotMode               string          `json:"pilotMode,omitempty"` // Observe (default) | Assisted | Autonomous
	LeavePolicy             string          `json:"leavePolicy"`
	AllowOnLockScreen       bool            `json:"allowOnLockScreen,omitempty"`
	CandidateLink           string          `json:"candidateLink,omitempty"`
	CandidateNote           string          `json:"candidateNote,omitempty"`
	AllowPersonalMemory    bool            `json:"allowPersonalMemory"`
	AllowProjectMemory     bool            `json:"allowProjectMemory"`
	PreauthorizedActions   map[string]bool `json:"preauthorizedActions"`
	BoundPolicyVersion     string          `json:"boundPolicyVersion,omitempty"`
	BoundAssignmentVersion string          `json:"boundAssignmentVersion,omitempty"`
	BoundExecutionCycle    string          `json:"boundExecutionCycle,omitempty"`
	BoundDeliverable       string          `json:"boundDeliverable,omitempty"`
	BoundBindingID         string          `json:"boundBindingId,omitempty"`
	BoundRepositoryID      string          `json:"boundRepositoryId,omitempty"`
	BoundTargetBranch      string          `json:"boundTargetBranch,omitempty"`
	Status                 string          `json:"status"` // Draft | Active | Paused | Revoked
	PendingSyncOp          string          `json:"pendingSyncOp,omitempty"`
	PendingOperationID     string          `json:"pendingOperationId,omitempty"`
	RevokedAt              string          `json:"revokedAt,omitempty"`
	RevokeReason           string          `json:"revokeReason,omitempty"`
}

type avatarAuthorityInput struct {
	Grant          avatarGrant
	Policy         *deliveryPolicyEnvelope
	Now            time.Time
	Action         string
	DeviceID       string
	WorkspaceTrust bool
	CurrentHost    string
	TokenValid     bool
	ExecutionCycle string
}

type avatarAuthorityVerdict struct {
	Allowed                 bool
	FallbackToManualConfirm bool
	ModelCallsPermitted     bool
	BlockedReasons          []string
}

type avatarDesk struct {
	stepping           bool
	grant              avatarGrant
	loaded             bool
	remotePolicy       *deliveryPolicyEnvelope
	providers          []api.ProvConfig
	writableText       string
	dispatchText       string
	inputPriceText     string
	outputPriceText    string
	maxOutputTokText   string
	perReqMaxCostText  string
	confirmOp          string
	showIDs            bool
	notice             string
	status             string
	verdict            avatarAuthorityVerdict
	run                avatarRunRecord
	hasRun             bool
}

func defaultAvatarGrant(panel string, i linkIdentity, deviceID string) avatarGrant {
	refs := map[string]bool{"title": true, "description": true, "checklist": true, "dependencies": true, "attachments": false}
	actions := make(map[string]bool, len(deliveryKnownActions))
	for _, a := range deliveryKnownActions {
		actions[a] = false
	}
	return avatarGrant{
		GrantID:              qwPaUUID(),
		GrantVersion:         0,
		AgentID:              "alma-avatar",
		DeviceID:             deviceID,
		Panel:                panel,
		User:                 i.User,
		Project:              i.Project,
		Task:                 i.Task,
		ReadableRefs:         refs,
		PreauthorizedActions: actions,
		MaxModelRequests:     10,
		MaxTotalTokens:       200000,
		MaxCostUSDMicros:     500000,
		MaxWallMinutes:       30,
		LifetimeDays:         30,
		ExpiresAt:            time.Now().UTC().Add(30 * 24 * time.Hour).Format(time.RFC3339),
		RevisionLimit:        2,
		LeavePolicy:          "PauseOnLeave",
		Status:               "Draft",
	}
}

func avatarStoreDir() string {
	base := cvLocalPath()
	if base == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(base), "collab-avatars")
}

func avatarWriteAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func loadOrCreateDeviceID(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("本地数据目录不可用。")
	}
	path := filepath.Join(dir, "device.json")
	if b, err := os.ReadFile(path); err == nil {
		var doc struct {
			DeviceID string `json:"deviceId"`
		}
		if json.Unmarshal(b, &doc) == nil && validLinkID.MatchString(doc.DeviceID) {
			return doc.DeviceID, nil
		}
	}
	id := qwPaUUID()
	b, _ := json.Marshal(map[string]string{"deviceId": id})
	if err := avatarWriteAtomic(path, b); err != nil {
		return "", err
	}
	return id, nil
}

func avatarGrantPath(dir, key, projectID string) string {
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, linkDigest(key, projectID)+".json")
}

func loadAvatarGrant(path string) (avatarGrant, bool, error) {
	if path == "" {
		return avatarGrant{}, false, nil
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return avatarGrant{}, false, nil
	}
	if err != nil {
		return avatarGrant{}, false, err
	}
	var g avatarGrant
	if err := json.Unmarshal(b, &g); err != nil {
		return avatarGrant{}, false, err
	}
	if g.ReadableRefs == nil {
		g.ReadableRefs = map[string]bool{}
	}
	if g.PreauthorizedActions == nil {
		g.PreauthorizedActions = map[string]bool{}
	}
	return g, true, nil
}

// Serialize usage accounting with pause, revoke and grant replacement.
var avatarGrantMu sync.Mutex

func saveAvatarGrant(path string, g avatarGrant) error {
	avatarGrantMu.Lock()
	defer avatarGrantMu.Unlock()
	return writeAvatarGrant(path, g)
}

func writeAvatarGrant(path string, g avatarGrant) error {
	if path == "" {
		return errors.New("授权文件路径不可用。")
	}
	b, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return err
	}
	return avatarWriteAtomic(path, b)
}

func validateAvatarWritablePaths(raw string) ([]string, error) {
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		p := strings.TrimSpace(strings.ReplaceAll(line, "\\", "/"))
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "-") || strings.Contains(p, ":") || strings.Contains(p, "\x00") {
			return nil, errors.New("可写路径必须为相对路径且不能以 - 或盘符开头：" + p)
		}
		cleaned := filepath.ToSlash(filepath.Clean(p))
		if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains("/"+cleaned+"/", "/.git/") || cleaned == ".git" {
			return nil, errors.New("禁止授权 .git 或越界相对路径：" + p)
		}
		out = append(out, cleaned)
	}
	return out, nil
}

func providerEndpointHost(p api.ProvConfig) (string, bool) {
	if p.Type == "acp" {
		return "", false
	}
	if p.BaseURL != "" {
		u, err := url.Parse(p.BaseURL)
		if err != nil || u.Hostname() == "" {
			return "", false
		}
		return strings.ToLower(u.Hostname()), true
	}
	switch strings.ToLower(p.Type) {
	case "openai":
		return "api.openai.com", true
	case "anthropic":
		return "api.anthropic.com", true
	case "google", "gemini":
		return "generativelanguage.googleapis.com", true
	case "deepseek":
		return "api.deepseek.com", true
	case "openrouter":
		return "openrouter.ai", true
	default:
		return "", false
	}
}

func avatarAgent(panel string, i linkIdentity) (workAgent, error) {
	return panelAgentFor(os.Getenv("ALMA_AVATAR_MCP_FILE"), panel, i)
}

type avatarCallFn func(ctx context.Context, name string, args any, out any) error

func avatarCallMCP(ag workAgent, ctx context.Context, name string, args any, out any) error {
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	req, err := http.NewRequestWithContext(ctx, "POST", ag.Panel+"mcp", bytes.NewReader(data))
	if err != nil {
		return errAvatarAuth
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+ag.Token)
	resp, err := client.Do(req)
	if err != nil {
		return errAvatarAuth
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errAvatarAuth
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return errAvatarAuth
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
		ID     int
		Result struct {
			IsError bool
			Content []struct{ Type, Text string }
		}
	}
	if json.Unmarshal(raw, &reply) != nil || reply.ID != 1 || len(reply.Result.Content) != 1 || reply.Result.Content[0].Type != "text" {
		return errAvatarAuth
	}
	text := reply.Result.Content[0].Text
	if reply.Result.IsError {
		if env, ok := parseDeliveryErrorText(text); ok {
			return panelRefusal(env.Code)
		}
		return errAvatarAuth
	}
	if out != nil && json.Unmarshal([]byte(text), out) != nil {
		return errAvatarAuth
	}
	return nil
}

func verifyAvatarToken(ctx context.Context, call avatarCallFn, i linkIdentity) error {
	var me struct {
		UserID string
		Token  struct{ Scopes, ProjectIDs []string }
	}
	if err := call(ctx, "whoami", struct{}{}, &me); err != nil {
		return errAvatarAuth
	}
	if me.UserID != i.User || !slices.Equal(me.Token.ProjectIDs, []string{i.Project}) {
		return errAvatarAuth
	}
	if slices.Contains(me.Token.Scopes, "panel:manage") {
		return errAvatarManageDeny
	}
	if !slices.Contains(me.Token.Scopes, "panel:write") {
		return errAvatarReadOnly
	}
	if !slices.Contains(me.Token.Scopes, "panel:read") {
		return errAvatarAuth
	}
	for _, s := range me.Token.Scopes {
		if s != "panel:read" && s != "panel:write" {
			return errAvatarAuth
		}
	}
	return nil
}

// evaluateAvatarAuthority enforces the strict four-way permission intersection before any model call or write.
func evaluateAvatarAuthority(in avatarAuthorityInput) avatarAuthorityVerdict {
	var reasons []string
	fallback := false
	g := in.Grant

	if !avatarExecutionAllowed() {
		reasons = append(reasons, "EXECUTION_DISABLED")
		fallback = true
	}
	if g.Status != "Active" {
		reasons = append(reasons, "grant_status_"+strings.ToLower(g.Status))
		fallback = true
	}
	if exp, err := time.Parse(time.RFC3339, g.ExpiresAt); err != nil || !exp.After(in.Now) {
		reasons = append(reasons, "grant_expired")
	}
	if in.DeviceID == "" || g.DeviceID != in.DeviceID {
		reasons = append(reasons, "device_mismatch")
	}
	if !in.WorkspaceTrust {
		reasons = append(reasons, "workspace_untrusted")
	}
	if !in.TokenValid {
		reasons = append(reasons, "token_invalid")
	}
	if g.BudgetUnknown {
		reasons = append(reasons, "BUDGET_UNKNOWN")
	} else if (g.MaxModelRequests > 0 && g.UsedModelRequests >= g.MaxModelRequests) ||
		(g.MaxTotalTokens > 0 && g.UsedTotalTokens >= g.MaxTotalTokens) ||
		(g.MaxCostUSDMicros > 0 && g.UsedCostUSDMicros >= g.MaxCostUSDMicros) {
		reasons = append(reasons, "BUDGET_EXHAUSTED")
	}
	if g.ProviderEndpointHost != "" && in.CurrentHost != "" && !strings.EqualFold(g.ProviderEndpointHost, in.CurrentHost) {
		reasons = append(reasons, "model_recipient_changed")
	}
	if in.Action != "" && !g.PreauthorizedActions[in.Action] {
		reasons = append(reasons, "action_not_preauthorized")
		fallback = true
	}

	if in.Policy == nil {
		reasons = append(reasons, "policy_unverified")
	} else {
		if !in.Policy.ExecutionEnabled {
			reasons = append(reasons, "EXECUTION_DISABLED")
			fallback = true
		}
		adapted := adaptDeliveryEnvelope(*in.Policy)
		if adapted.AutomationDisabled {
			reasons = append(reasons, adapted.Reason)
			fallback = true
		} else if p := in.Policy.Policy; p != nil {
			if p.Mode != "Agent" {
				reasons = append(reasons, "policy_mode_manual")
				fallback = true
			}
			if ptrStr(p.ExecutorMemberID) != g.User {
				reasons = append(reasons, "executor_mismatch")
			}
			if len(g.AllowedDispatchers) > 0 && ptrStr(p.DispatcherID) != "" && !slices.Contains(g.AllowedDispatchers, ptrStr(p.DispatcherID)) {
				reasons = append(reasons, "dispatcher_not_allowed")
			}
			if g.BoundPolicyVersion != "" && g.BoundPolicyVersion != p.PolicyVersion.String() {
				reasons = append(reasons, "policy_version_changed")
			}
			if g.BoundAssignmentVersion != "" && g.BoundAssignmentVersion != p.AssignmentVersion.String() {
				reasons = append(reasons, "assignment_version_changed")
			}
			if g.BoundExecutionCycle != "" && in.ExecutionCycle != "" && g.BoundExecutionCycle != in.ExecutionCycle {
				reasons = append(reasons, "execution_cycle_changed")
			}
			if g.BoundDeliverable != "" && g.BoundDeliverable != p.Deliverable {
				reasons = append(reasons, "deliverable_changed")
			}
			if g.BoundBindingID != "" && g.BoundBindingID != ptrStr(p.BindingID) {
				reasons = append(reasons, "repository_binding_changed")
			}
			if g.BoundRepositoryID != "" && g.BoundRepositoryID != ptrNumStr(p.RepositoryID) {
				reasons = append(reasons, "repository_id_changed")
			}
			if g.BoundTargetBranch != "" && g.BoundTargetBranch != ptrStr(p.TargetBranch) {
				reasons = append(reasons, "target_branch_changed")
			}
			if in.Action != "" && !slices.Contains(p.AllowedActions, in.Action) {
				reasons = append(reasons, "action_not_allowed_by_policy")
				fallback = true
			}
		}
	}

	modelPermitted := len(reasons) == 0 &&
		g.PreauthorizedActions["call_model"] &&
		in.Policy != nil && in.Policy.Policy != nil &&
		slices.Contains(in.Policy.Policy.AllowedActions, "call_model")

	return avatarAuthorityVerdict{
		Allowed:                 len(reasons) == 0,
		FallbackToManualConfirm: fallback,
		ModelCallsPermitted:     modelPermitted,
		BlockedReasons:          reasons,
	}
}

func (g avatarGrant) enabledActions() []string {
	var out []string
	for _, a := range deliveryKnownActions {
		if g.PreauthorizedActions[a] {
			out = append(out, a)
		}
	}
	return out
}

func syncBindAvatarGrant(ctx context.Context, call avatarCallFn, path string, g avatarGrant, i linkIdentity, policy *deliveryPolicyEnvelope) (avatarGrant, error) {
	if err := verifyAvatarToken(ctx, call, i); err != nil {
		return g, err
	}
	g.Task = i.Task
	if current, exists, err := loadAvatarGrant(path); err != nil {
		return g, err
	} else if exists {
		if current.GrantID != g.GrantID || current.GrantVersion != g.GrantVersion || current.PendingSyncOp == "revoke" || current.BudgetUnknown {
			return g, errors.New("授权或预算待核对，请勿重复绑定。")
		}
		g.UsedModelRequests = current.UsedModelRequests
		g.UsedTotalTokens = current.UsedTotalTokens
		g.UsedCostUSDMicros = current.UsedCostUSDMicros
	}
	actions := g.enabledActions()
	if len(actions) == 0 {
		return g, errors.New("请至少预授权一项操作。")
	}
	opID := g.PendingOperationID
	if g.PendingSyncOp != "bind" || !validLinkID.MatchString(opID) {
		opID = qwPaUUID()
		g.Status = "Draft"
		g.PendingSyncOp = "bind"
		g.PendingOperationID = opID
		if err := saveAvatarGrant(path, g); err != nil {
			return g, err
		}
	}
	args := map[string]any{
		"projectId":            i.Project,
		"operationId":          opID,
		"grantId":              g.GrantID,
		"grantVersion":         g.GrantVersion,
		"agentId":              g.AgentID,
		"deviceId":             g.DeviceID,
		"expiresAt":            g.ExpiresAt,
		"allowedActions":       actions,
		"allowedDispatcherIds": g.AllowedDispatchers,
		"revisionLimit":        g.RevisionLimit,
	}
	if i.Task != "" {
		args["nodeId"] = i.Task
	}
	if policy != nil && policy.Policy != nil {
		p := policy.Policy
		args["boundPolicyVersion"] = p.PolicyVersion
		args["boundAssignmentVersion"] = p.AssignmentVersion
		args["boundDeliverable"] = p.Deliverable
		if p.BindingID != nil {
			args["boundBindingId"] = *p.BindingID
		}
		if p.RepositoryID != nil {
			args["boundRepositoryId"] = p.RepositoryID.String()
		}
		if p.TargetBranch != nil {
			args["boundTargetBranch"] = *p.TargetBranch
		}
		g.BoundPolicyVersion = p.PolicyVersion.String()
		g.BoundAssignmentVersion = p.AssignmentVersion.String()
		g.BoundDeliverable = p.Deliverable
		g.BoundBindingID = ptrStr(p.BindingID)
		g.BoundRepositoryID = ptrNumStr(p.RepositoryID)
		g.BoundTargetBranch = ptrStr(p.TargetBranch)
	}
	if g.BoundExecutionCycle != "" {
		args["boundExecutionCycle"] = json.Number(g.BoundExecutionCycle)
	}
	var ack struct {
		GrantID      string
		GrantVersion json.Number
		Status       string
	}
	if err := call(ctx, "bind_execution_grant", args, &ack); err != nil {
		return g, err
	}
	if v, e := ack.GrantVersion.Int64(); e == nil {
		g.GrantVersion = v
	}
	g.Status = ack.Status
	if g.Status == "" {
		g.Status = "Active"
	}
	g.PendingSyncOp = ""
	g.PendingOperationID = ""
	if err := saveAvatarGrant(path, g); err != nil {
		return g, err
	}
	return g, nil
}

// revokeAvatarGrantLocal stops the avatar offline immediately before trying remote sync.
func revokeAvatarGrantLocal(path string, g avatarGrant, reason string) (avatarGrant, error) {
	return stopAvatarGrant(path, g, "Revoked", reason)
}

func stopAvatarGrant(path string, g avatarGrant, status, reason string) (avatarGrant, error) {
	avatarGrantMu.Lock()
	defer avatarGrantMu.Unlock()
	if live, ok, err := loadAvatarGrant(path); err != nil {
		return g, err
	} else if ok {
		if live.GrantID != g.GrantID || live.GrantVersion != g.GrantVersion {
			return g, errors.New("授权版本已变更，请重新打开设置。")
		}
		g = live
	}
	if status == "Paused" {
		if g.Status != "Active" {
			return g, errAvatarAuth
		}
		g.Status = status
		return g, writeAvatarGrant(path, g)
	}
	if reason == "" {
		reason = "member_revoked_local"
	}
	if g.PendingSyncOp != "revoke" || !validLinkID.MatchString(g.PendingOperationID) {
		g.PendingOperationID = qwPaUUID()
	}
	g.Status = "Revoked"
	g.PendingSyncOp = "revoke"
	g.RevokedAt = time.Now().UTC().Format(time.RFC3339)
	g.RevokeReason = reason
	if err := writeAvatarGrant(path, g); err != nil {
		return g, err
	}
	return g, nil
}

func syncRevokeAvatarGrant(ctx context.Context, call avatarCallFn, path string, g avatarGrant, i linkIdentity) (avatarGrant, bool, error) {
	// Reconcile unknown prior result before replaying the same operationId.
	var opRes operationResultPayload
	if call(ctx, "get_operation_result", map[string]any{
		"projectId":     i.Project,
		"operationId":   g.PendingOperationID,
		"operationType": "task.execution.grant.revoke",
	}, &opRes) == nil && opRes.Status == "Succeeded" {
		g.PendingSyncOp = ""
		g.PendingOperationID = ""
		g.Status = "Revoked"
		return g, true, saveAvatarGrant(path, g)
	}
	var ack struct {
		GrantID      string
		GrantVersion json.Number
		Revoked      bool
	}
	err := call(ctx, "revoke_execution_grant", map[string]any{
		"projectId":            i.Project,
		"operationId":          g.PendingOperationID,
		"grantId":              g.GrantID,
		"expectedGrantVersion": g.GrantVersion,
		"reason":               g.RevokeReason,
	}, &ack)
	if err != nil {
		// Keep PendingSyncOp = "revoke" so reconnect retries with the exact same operationId.
		return g, false, err
	}
	if v, e := ack.GrantVersion.Int64(); e == nil {
		g.GrantVersion = v
	}
	g.Status = "Revoked"
	g.PendingSyncOp = ""
	g.PendingOperationID = ""
	return g, true, saveAvatarGrant(path, g)
}

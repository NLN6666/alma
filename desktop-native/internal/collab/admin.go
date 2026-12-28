package collab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

const (
	rosterTimeout = 90 * time.Second
	maxAuditBytes = 16 << 20

	RoleTemplateTimeZoneID         = "timezone-editor"
	RoleTemplateAssignedDeadlineID = "assigned-deadline-editor"
)

// Exact 18 project business permissions from CollabPanel.Contracts/Operations.cs:67-75.
const ProjectAiSecurityManage = "project.ai_security.manage"

var ProjectRoleBusinessPermissionAll = []string{
	"project.view",
	"project.graph.edit",
	"project.task.assign",
	"project.task.due.edit",
	"project.task.review",
	"project.task.revalidate",
	"project.task.reopen",
	"project.gate.release",
	"project.gate.override",
	"project.task.archive",
	"project.task.delete",
	"project.file.view",
	"project.file.download",
	"project.member.add",
	"project.member.remove",
	"project.archive",
	"project.task.signoff",
	"project.announcement.publish",
	"project.description.edit",
	ProjectAiSecurityManage,
}

func ProjectPermissionLabel(perm string) string {
	switch perm {
	case "project.view":
		return "查看项目与交付"
	case "project.timezone.edit":
		return "修改项目时区"
	case "project.graph.edit":
		return "编辑任务图"
	case "project.task.assign":
		return "指派任务"
	case "project.member.add":
		return "添加项目成员"
	case "project.member.remove":
		return "移除项目成员"
	case "project.role.manage":
		return "管理项目角色"
	case "project.role.preview":
		return "预览项目角色"
	case "project.archive":
		return "归档或恢复项目"
	case "project.delete":
		return "删除项目"
	case "project.perm.explain":
		return "查看本人权限解释"
	case "project.task.work":
		return "开始任务与提交交付"
	case "project.task.due.edit":
		return "修改截止时间"
	case "project.task.due.edit@project":
		return "编辑项目内任务截止时间"
	case "project.task.review":
		return "审核交付"
	case "project.task.reopen":
		return "重开任务"
	case "project.task.revalidate":
		return "重验交付"
	case "project.task.signoff":
		return "参与 OA 会签"
	case "project.task.archive":
		return "归档或恢复任务"
	case "project.task.delete":
		return "删除任务"
	case "project.gate.release":
		return "手动放行"
	case "project.gate.override":
		return "签发强制开工凭证"
	case "project.announcement.publish":
		return "发布项目公告"
	case ProjectAiSecurityManage:
		return "管理 AI 与数据安全"
	case "project.description.edit":
		return "编辑项目说明"
	case "project.file.view":
		return "查看附件信息"
	case "project.file.download":
		return "下载附件"
	default:
		return perm
	}
}

// Project Settings, Members, Roles, Roster, Automation & Gitea Binding DTOs

type ProjectPermissionSource struct {
	SourceRole      *string  `json:"sourceRole"`
	EntryRole       *string  `json:"entryRole"`
	InheritancePath []string `json:"inheritancePath"`
	ValidUntil      *string  `json:"validUntil"`
}

type ProjectPermissionDecision struct {
	Permission string                    `json:"permission"`
	Context    string                    `json:"context"`
	Allowed    bool                      `json:"allowed"`
	Reason     string                    `json:"reason"`
	GrantScope *string                   `json:"grantScope"`
	Sources    []ProjectPermissionSource `json:"sources"`
}

type ProjectPermissionExplanation struct {
	ProjectID         string                      `json:"projectId"`
	PermissionVersion ProjectPermissionVersion    `json:"permissionVersion"`
	Decisions         []ProjectPermissionDecision `json:"decisions"`
}

type ProjectRoleOrderPreview struct {
	ProjectID         string                   `json:"projectId"`
	PermissionVersion ProjectPermissionVersion `json:"permissionVersion"`
	RoleIDs           []string                 `json:"roleIds"`
	SourceChanges     int                      `json:"sourceChanges"`
	ExpiresAt         string                   `json:"expiresAt"`
	Proof             string                   `json:"proof"`
}

type ProjectRoleTemplatePreview struct {
	ProjectID         string                   `json:"projectId"`
	PermissionVersion ProjectPermissionVersion `json:"permissionVersion"`
	RoleID            string                   `json:"roleId"`
	TemplateID        string                   `json:"templateId"`
	TemplateVersion   int                      `json:"templateVersion"`
	Added             []string                 `json:"added"`
	Removed           []string                 `json:"removed"`
	Kept              []string                 `json:"kept"`
	ExpiresAt         string                   `json:"expiresAt"`
	Proof             string                   `json:"proof"`
}

type AutomationRuleView struct {
	ID           string   `json:"id"`
	Trigger      string   `json:"trigger"`
	NodeIDs      []string `json:"nodeIds"`
	RecipientIDs []string `json:"recipientIds"`
	NotifyOwner  bool     `json:"notifyOwner"`
}

type ProjectAutomationView struct {
	Rules []AutomationRuleView `json:"rules"`
}

type GiteaBindingView struct {
	BindingID             *string  `json:"bindingId"`
	Repository            *string  `json:"repository"`
	Status                string   `json:"status"`
	LastSyncedAt          *string  `json:"lastSyncedAt"`
	Error                 *string  `json:"error"`
	AvailableRepositories []string `json:"availableRepositories"`
	OwnedRepositories     bool     `json:"ownedRepositories"`
}

type GiteaRepositoryOption struct {
	Repository   string `json:"repository"`
	RepositoryID Int64  `json:"repositoryId"`
}

type GiteaOwnedRepositories struct {
	Linked       bool                    `json:"linked"`
	Repositories []GiteaRepositoryOption `json:"repositories"`
	Error        *string                 `json:"error"`
}

type RosterPreviewRow struct {
	Row       int    `json:"row"`
	StudentID string `json:"studentId"`
	Name      string `json:"name"`
	ClassName string `json:"className"`
	Role      string `json:"role"`
	Status    string `json:"status"`
	Email     string `json:"email"`
}

type RosterPreview struct {
	Rows             []RosterPreviewRow `json:"rows"`
	Token            *string            `json:"token"`
	RequiresPassword bool               `json:"requiresPassword"`
	Gitea            bool               `json:"gitea"`
}

type RosterReceipt struct {
	CreatedAccounts int `json:"createdAccounts"`
	ReusedAccounts  int `json:"reusedAccounts"`
	AddedMembers    int `json:"addedMembers"`
	AssignedRoles   int `json:"assignedRoles"`
}

type RosterInitialAccount struct {
	UserName        string `json:"userName"`
	InitialPassword string `json:"initialPassword"`
}

type RosterCommitReceipt struct {
	Receipt         RosterReceipt          `json:"receipt"`
	InitialAccounts []RosterInitialAccount `json:"initialAccounts"`
	Replay          bool                   `json:"replay"`
	GiteaBatch      *string                `json:"giteaBatch"`
}

type RosterGiteaRow struct {
	Row       int    `json:"row"`
	StudentID string `json:"studentId"`
	Status    string `json:"status"`
}

type RosterGiteaStatus struct {
	Rows []RosterGiteaRow `json:"rows"`
}

// Audit DTOs matching AuditRoutes.cs

type AuditFilter struct {
	IncludeSecurity  bool    `json:"includeSecurity"`
	From             *string `json:"from"`
	Through          *string `json:"through"`
	ActorID          *string `json:"actorId"`
	Action           *string `json:"action"`
	Category         *string `json:"category"`
	Result           *string `json:"result"`
	TargetID         *string `json:"targetId"`
	CommandID        *string `json:"commandId"`
	ExcludeAnonymous bool    `json:"excludeAnonymous"`
}

type AuditCursor struct {
	OccurredAt string `json:"occurredAt"`
	AuditID    string `json:"auditId"`
}

type AuditEntry struct {
	AuditID              string  `json:"auditId"`
	OccurredAt           string  `json:"occurredAt"`
	ActorType            string  `json:"actorType"`
	ActorID              *string `json:"actorId"`
	ProjectID            *string `json:"projectId"`
	Action               string  `json:"action"`
	Category             string  `json:"category"`
	Sensitivity          string  `json:"sensitivity"`
	Result               string  `json:"result"`
	ErrorCode            *string `json:"errorCode"`
	TargetID             *string `json:"targetId"`
	RequestID            string  `json:"requestId"`
	CommandID            *string `json:"commandId"`
	TransactionID        string  `json:"transactionId"`
	RelatedTransactionID *string `json:"relatedTransactionId"`
	ActorName            *string `json:"actorName,omitempty"`
	TargetName           *string `json:"targetName,omitempty"`
}

type AuditPage struct {
	Entries    []AuditEntry `json:"entries"`
	NextBefore *AuditCursor `json:"nextBefore"`
	Total      int          `json:"total"`
	PageSize   int          `json:"pageSize"`
}

type AuditPermissionValue struct {
	Values    []string `json:"values"`
	ExpiresAt *string  `json:"expiresAt"`
}

type AuditPermissionChange struct {
	Kind          string                `json:"kind"`
	RoleID        *string               `json:"roleId"`
	RelatedRoleID *string               `json:"relatedRoleId"`
	Permission    *string               `json:"permission"`
	Before        *AuditPermissionValue `json:"before"`
	After         *AuditPermissionValue `json:"after"`
}

type AuditDerivedEvent struct {
	EventID string  `json:"eventId"`
	Type    string  `json:"type"`
	NodeID  *string `json:"nodeId"`
}

type AuditEntryDetail struct {
	Entry                AuditEntry             `json:"entry"`
	PermissionChange     *AuditPermissionChange `json:"permissionChange"`
	DerivedEvents        []AuditDerivedEvent    `json:"derivedEvents"`
	HasMoreDerivedEvents bool                   `json:"hasMoreDerivedEvents"`
}

// Workflow Templates & Project Batches DTOs matching WorkflowTemplates.cs

type WorkflowTemplateRole struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

type WorkflowTemplateChecklistItem struct {
	Text     string `json:"text"`
	Required bool   `json:"required"`
}

type WorkflowTemplateModule struct {
	ModuleID string `json:"moduleId"`
	Name     string `json:"name"`
}

// WorkflowTemplateNode preserves explicit nulls on RoleKey, DueOffsetDays, OpenOffsetDays,
// PlannedStartOffsetDays, and ModuleId to match WireJson RespectRequiredConstructorParameters.
type WorkflowTemplateNode struct {
	NodeID                 string                          `json:"nodeId"`
	Title                  string                          `json:"title"`
	Description            string                          `json:"description"`
	RoleKey                *string                         `json:"roleKey"`
	DueOffsetDays          *int                            `json:"dueOffsetDays"`
	OpenOffsetDays         *int                            `json:"openOffsetDays"`
	Join                   string                          `json:"join"`
	ManualReleaseRequired  bool                            `json:"manualReleaseRequired"`
	X                      float64                         `json:"x"`
	Y                      float64                         `json:"y"`
	Checklist              []WorkflowTemplateChecklistItem `json:"checklist"`
	Deliverable            string                          `json:"deliverable"`
	PlannedStartOffsetDays *int                            `json:"plannedStartOffsetDays"`
	Milestone              bool                            `json:"milestone"`
	ModuleID               *string                         `json:"moduleId"`
}

type WorkflowTemplateEdge struct {
	FromNodeID string `json:"fromNodeId"`
	ToNodeID   string `json:"toNodeId"`
	Threshold  string `json:"threshold"`
}

type WorkflowTemplateContent struct {
	Name        string                   `json:"name"`
	Description string                   `json:"description"`
	Roles       []WorkflowTemplateRole   `json:"roles"`
	Nodes       []WorkflowTemplateNode   `json:"nodes"`
	Edges       []WorkflowTemplateEdge   `json:"edges"`
	Modules     []WorkflowTemplateModule `json:"modules"`
}

type WorkflowTemplateView struct {
	ID        string                  `json:"id"`
	Version   Int64                   `json:"version"`
	UpdatedAt string                  `json:"updatedAt"`
	Template  WorkflowTemplateContent `json:"template"`
}

type WorkflowTemplateList struct {
	Templates []WorkflowTemplateView `json:"templates"`
}

type ProjectBatchTask struct {
	TemplateNodeID  string  `json:"templateNodeId"`
	NodeID          string  `json:"nodeId"`
	Title           string  `json:"title"`
	Version         Int64   `json:"version"`
	State           string  `json:"state"`
	CompletionStale bool    `json:"completionStale"`
	DueAt           *string `json:"dueAt"`
}

type ProjectBatchGroup struct {
	ProjectID       string             `json:"projectId"`
	ProjectName     string             `json:"projectName"`
	GroupName       string             `json:"groupName"`
	Archived        bool               `json:"archived"`
	TaskCount       int                `json:"taskCount"`
	DoneCount       int                `json:"doneCount"`
	OverdueCount    int                `json:"overdueCount"`
	InReviewCount   int                `json:"inReviewCount"`
	TimeZone        string             `json:"timeZone"`
	GraphRevision   Int64              `json:"graphRevision"`
	Tasks           []ProjectBatchTask `json:"tasks"`
	TemplateVersion Int64              `json:"templateVersion"`
}

type ProjectBatchView struct {
	ID              string              `json:"id"`
	Name            string              `json:"name"`
	TemplateID      string              `json:"templateId"`
	TemplateVersion Int64               `json:"templateVersion"`
	Groups          []ProjectBatchGroup `json:"groups"`
}

type ProjectBatchList struct {
	Batches []ProjectBatchView `json:"batches"`
}

// Account Management, Platform Roles & Agent Tokens DTOs

type ManagedAccountEntry struct {
	UserID   string `json:"userId"`
	UserName string `json:"userName"`
	Disabled bool   `json:"disabled"`
}

type ManagedAccountDirectory struct {
	Accounts  []ManagedAccountEntry `json:"accounts"`
	Truncated bool                  `json:"truncated"`
}

type ManagedAccount struct {
	UserID             string  `json:"userId"`
	UserName           string  `json:"userName"`
	Disabled           bool    `json:"disabled"`
	Revision           Int64   `json:"revision"`
	PasswordResetBlock *string `json:"passwordResetBlock"`
	GiteaLinked        bool    `json:"giteaLinked"`
	DeleteBlock        *string `json:"deleteBlock"`
}

type AccountAvailability struct {
	UserID   string `json:"userId"`
	Disabled bool   `json:"disabled"`
	Revision Int64  `json:"revision"`
}

type AccountPasswordReset struct {
	UserID            string `json:"userId"`
	Revision          Int64  `json:"revision"`
	TemporaryPassword string `json:"temporaryPassword"`
}

type AccountGiteaReset struct {
	UserID  string `json:"userId"`
	Removed bool   `json:"removed"`
}

type AccountRenamed struct {
	UserID   string `json:"userId"`
	UserName string `json:"userName"`
	Revision Int64  `json:"revision"`
}

type AccountDeleted struct {
	UserID   string `json:"userId"`
	Revision Int64  `json:"revision"`
}

type PlatformRoleAccount struct {
	UserID   string `json:"userId"`
	UserName string `json:"userName"`
	Disabled bool   `json:"disabled"`
}

type PlatformRoleView struct {
	ID               string                `json:"id"`
	Name             string                `json:"name"`
	CanCreateProject bool                  `json:"canCreateProject"`
	InheritsRoleIDs  []string              `json:"inheritsRoleIds"`
	Members          []PlatformRoleAccount `json:"members"`
}

type PlatformRoleList struct {
	PermissionVersion          Int64              `json:"permissionVersion"`
	CanDelegateProjectCreation bool               `json:"canDelegateProjectCreation"`
	Roles                      []PlatformRoleView `json:"roles"`
}

type PlatformRoleOrderPreview struct {
	PermissionVersion Int64    `json:"permissionVersion"`
	RoleIDs           []string `json:"roleIds"`
	SourceChanges     int      `json:"sourceChanges"`
	ExpiresAt         string   `json:"expiresAt"`
	Proof             string   `json:"proof"`
}

type AgentTokenView struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Prefix     string   `json:"prefix"`
	Scopes     []string `json:"scopes"`
	ProjectIDs []string `json:"projectIds"`
	CreatedAt  string   `json:"createdAt"`
	ExpiresAt  string   `json:"expiresAt"`
	LastUsedAt *string  `json:"lastUsedAt"`
	LastClient *string  `json:"lastClient"`
	Active     bool     `json:"active"`
}

type AgentTokenList struct {
	Tokens []AgentTokenView `json:"tokens"`
}

type CreatedAgentToken struct {
	Token  AgentTokenView `json:"token"`
	Secret string         `json:"secret"`
}

// Explicit nullable wire structs for commands requiring explicit null fields.

type SaveProjectRolePayload struct {
	ProjectID                 string   `json:"projectId"`
	ExpectedPermissionVersion Int64    `json:"expectedPermissionVersion"`
	RoleID                    *string  `json:"roleId"`
	Name                      string   `json:"name"`
	CanEditTimeZone           bool     `json:"canEditTimeZone"`
	CanEditAssignedDue        *bool    `json:"canEditAssignedDue,omitempty"`
	BusinessPermissions       []string `json:"businessPermissions,omitempty"`
}

type SetProjectRolePermissionsPayload struct {
	ProjectID                 string   `json:"projectId"`
	ExpectedPermissionVersion Int64    `json:"expectedPermissionVersion"`
	RoleID                    *string  `json:"roleId"`
	CanEditTimeZone           bool     `json:"canEditTimeZone"`
	CanEditAssignedDue        bool     `json:"canEditAssignedDue"`
	BusinessPermissions       []string `json:"businessPermissions,omitempty"`
}

type SetProjectDirectTimeZoneGrantPayload struct {
	ProjectID                 string  `json:"projectId"`
	ExpectedPermissionVersion Int64   `json:"expectedPermissionVersion"`
	UserID                    string  `json:"userId"`
	Granted                   bool    `json:"granted"`
	ExpiresAt                 *string `json:"expiresAt"`
}

type SetGiteaBindingPayload struct {
	ProjectID         string  `json:"projectId"`
	ExpectedBindingID *string `json:"expectedBindingId"`
	Repository        *string `json:"repository"`
	RepositoryID      *Int64  `json:"repositoryId,omitempty"`
}

type SavePlatformRolePayload struct {
	ExpectedPermissionVersion Int64   `json:"expectedPermissionVersion"`
	RoleID                    *string `json:"roleId"`
	Name                      string  `json:"name"`
	CanCreateProject          bool    `json:"canCreateProject"`
}

// Helper: TemplateFromProject mirrors CollabPanel's template-handoff.ts.
func TemplateFromProject(proj *ProjectProjection) WorkflowTemplateContent {
	nodeIDs := make(map[string]string, len(proj.Nodes))
	modIDs := make(map[string]string, len(proj.Modules))
	modules := make([]WorkflowTemplateModule, 0, len(proj.Modules))
	for _, m := range proj.Modules {
		nm := NewUUID()
		modIDs[m.ID] = nm
		modules = append(modules, WorkflowTemplateModule{ModuleID: nm, Name: m.Name})
	}
	nodes := make([]WorkflowTemplateNode, 0, len(proj.Nodes))
	for _, n := range proj.Nodes {
		if n.ArchivedAt != nil {
			continue
		}
		nid := NewUUID()
		nodeIDs[n.ID] = nid
		join := "ALL"
		if n.ConfiguredJoin != nil && *n.ConfiguredJoin != "" {
			join = *n.ConfiguredJoin
		}
		manual := false
		if n.ConfiguredManualReleaseReq != nil {
			manual = *n.ConfiguredManualReleaseReq
		}
		cl := make([]WorkflowTemplateChecklistItem, len(n.Checklist))
		for i, it := range n.Checklist {
			cl[i] = WorkflowTemplateChecklistItem{Text: it.Text, Required: it.Required}
		}
		var mid *string
		if n.ModuleID != nil {
			if mapped, ok := modIDs[*n.ModuleID]; ok {
				cp := mapped
				mid = &cp
			}
		}
		nodes = append(nodes, WorkflowTemplateNode{
			NodeID:                 nid,
			Title:                  n.Title,
			Description:            n.Description,
			RoleKey:                nil,
			DueOffsetDays:          nil,
			OpenOffsetDays:         nil,
			Join:                   join,
			ManualReleaseRequired:  manual,
			X:                      n.X,
			Y:                      n.Y,
			Checklist:              cl,
			Deliverable:            n.Deliverable,
			PlannedStartOffsetDays: nil,
			Milestone:              n.Milestone,
			ModuleID:               mid,
		})
	}
	edges := make([]WorkflowTemplateEdge, 0, len(proj.ConfiguredEdges))
	for _, e := range proj.ConfiguredEdges {
		f, fok := nodeIDs[e.FromNodeID]
		t, tok := nodeIDs[e.ToNodeID]
		if fok && tok {
			edges = append(edges, WorkflowTemplateEdge{FromNodeID: f, ToNodeID: t, Threshold: e.Threshold})
		}
	}
	name := proj.Name + " 模板"
	r := []rune(name)
	if len(r) > 128 {
		name = string(r[:128])
	}
	return WorkflowTemplateContent{
		Name:        name,
		Description: "",
		Roles:       []WorkflowTemplateRole{},
		Nodes:       nodes,
		Edges:       edges,
		Modules:     modules,
	}
}

// Helper methods for CSRF-protected POST/GET endpoints.

func (c *Client) postAuthedJSON(ctx context.Context, rel string, body any, out any) error {
	csrfToken, err := c.fetchCSRF(ctx)
	if err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return err
	}
	if err := c.doJSON(ctx, http.MethodPost, rel, body, csrfToken, out, false); err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return err
	}
	return nil
}

// Project Members, Permissions, Roles, Automation & Gitea Binding

func (c *Client) SearchProjectMembers(ctx context.Context, projectID, prefix string) ([]ProjectMemberView, error) {
	var out []ProjectMemberView
	err := c.postAuthedJSON(ctx, "api/projects/members/search", map[string]string{
		"projectId": projectID,
		"prefix":    prefix,
	}, &out)
	if out == nil {
		out = []ProjectMemberView{}
	}
	return out, err
}

func (c *Client) ExplainProjectPermissions(ctx context.Context, projectID string) (ProjectPermissionExplanation, error) {
	var out ProjectPermissionExplanation
	err := c.getJSONCloseOn401(ctx, "api/projects/"+url.PathEscape(projectID)+"/permissions/explanation", &out)
	if err == nil && out.ProjectID != projectID {
		return ProjectPermissionExplanation{}, errors.New("权限解释与当前项目不一致。")
	}
	if out.Decisions == nil {
		out.Decisions = []ProjectPermissionDecision{}
	}
	return out, err
}

func (c *Client) PreviewProjectRoleOrder(ctx context.Context, projectID string, expectedPermVer Int64, roleIDs []string) (ProjectRoleOrderPreview, error) {
	var out ProjectRoleOrderPreview
	err := c.postAuthedJSON(ctx, "api/projects/roles/reorder/preview", map[string]any{
		"projectId":                 projectID,
		"expectedPermissionVersion": expectedPermVer,
		"roleIds":                   roleIDs,
	}, &out)
	return out, err
}

func (c *Client) PreviewProjectRoleTemplate(ctx context.Context, projectID string, expectedPermVer Int64, roleID, templateID string, templateVersion int) (ProjectRoleTemplatePreview, error) {
	var out ProjectRoleTemplatePreview
	err := c.postAuthedJSON(ctx, "api/projects/roles/template/preview", map[string]any{
		"projectId":                 projectID,
		"expectedPermissionVersion": expectedPermVer,
		"roleId":                    roleID,
		"templateId":                templateID,
		"templateVersion":           templateVersion,
	}, &out)
	return out, err
}

func (c *Client) ProjectAutomation(ctx context.Context, projectID string) (ProjectAutomationView, error) {
	var out ProjectAutomationView
	err := c.getJSONCloseOn401(ctx, "api/projects/"+url.PathEscape(projectID)+"/automation", &out)
	if out.Rules == nil {
		out.Rules = []AutomationRuleView{}
	}
	return out, err
}

func (c *Client) GiteaBinding(ctx context.Context, projectID string) (GiteaBindingView, error) {
	var out GiteaBindingView
	err := c.getJSONCloseOn401(ctx, "api/projects/"+url.PathEscape(projectID)+"/gitea", &out)
	if out.AvailableRepositories == nil {
		out.AvailableRepositories = []string{}
	}
	return out, err
}

func (c *Client) GiteaOwnedRepositories(ctx context.Context) (GiteaOwnedRepositories, error) {
	var out GiteaOwnedRepositories
	err := c.getJSONCloseOn401(ctx, "api/account/gitea/repositories", &out)
	if out.Repositories == nil {
		out.Repositories = []GiteaRepositoryOption{}
	}
	return out, err
}

// Roster Import

func (c *Client) RosterTemplate(ctx context.Context, projectID string) ([]byte, error) {
	rel := "api/projects/" + url.PathEscape(projectID) + "/roster/template"
	resp, err := c.doRaw(ctx, http.MethodGet, rel, nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		c.Close()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseAPIError(resp)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

func rosterContentType(fileName string) (string, error) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(fileName), "."))
	switch ext {
	case "csv":
		return "text/csv", nil
	case "xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", nil
	default:
		return "", &APIError{Status: 400, Code: "ROSTER_TYPE_UNSUPPORTED", Message: "请选择 CSV 或 XLSX 名单。"}
	}
}

func (c *Client) rosterPost(ctx context.Context, projectID, suffix, fileName string, content []byte, previewToken, currentPassword string, withGitea bool, out any) error {
	ct, err := rosterContentType(fileName)
	if err != nil {
		return err
	}
	csrfToken, err := c.fetchCSRF(ctx)
	if err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return err
	}
	target := c.base + "api/projects/" + url.PathEscape(projectID) + "/roster/" + suffix
	u := ParseURL(target)
	if u == nil || !strings.HasPrefix(u.String(), c.base) {
		return errors.New("拒绝向未配置的地址上传名单。")
	}
	reqCtx := ctx
	var cancel context.CancelFunc
	if _, ok := ctx.Deadline(); !ok {
		reqCtx, cancel = context.WithTimeout(ctx, rosterTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, target, bytes.NewReader(content))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("Origin", c.origin)
	req.Header.Set(csrfHeaderName, csrfToken)
	req.Header.Set("Content-Type", ct)
	if previewToken != "" {
		req.Header.Set("X-Roster-Preview", previewToken)
	}
	if currentPassword != "" {
		enc := strings.ReplaceAll(url.QueryEscape(currentPassword), "+", "%20")
		req.Header.Set("X-Roster-Password", enc)
	}
	if withGitea {
		req.Header.Set("X-Roster-Gitea", "true")
	}
	c.mu.Lock()
	closed := c.closed
	sessVal, hasSess := c.session.Get()
	csrfVal, hasCsrf := c.csrf.Get()
	c.mu.Unlock()
	if closed {
		return &APIError{Status: http.StatusUnauthorized, Code: "AUTH_REQUIRED", Message: "协作会话已关闭。"}
	}
	if hasSess {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessVal})
	}
	if hasCsrf {
		req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrfVal})
	}
	if c.opts.OnRequest != nil {
		c.opts.OnRequest(http.MethodPost, target, "application/json")
	}
	resp, err := c.streamHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	c.captureCookies(resp)
	if resp.StatusCode == http.StatusUnauthorized {
		c.Close()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseAPIError(resp)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(out)
}

func (c *Client) PreviewRoster(ctx context.Context, projectID, fileName string, content []byte, withGitea bool) (RosterPreview, error) {
	var out RosterPreview
	err := c.rosterPost(ctx, projectID, "preview", fileName, content, "", "", withGitea, &out)
	if out.Rows == nil {
		out.Rows = []RosterPreviewRow{}
	}
	return out, err
}

func (c *Client) CommitRoster(ctx context.Context, projectID, fileName string, content []byte, previewToken, currentPassword string) (RosterCommitReceipt, error) {
	var out RosterCommitReceipt
	err := c.rosterPost(ctx, projectID, "commit", fileName, content, previewToken, currentPassword, false, &out)
	if out.InitialAccounts == nil {
		out.InitialAccounts = []RosterInitialAccount{}
	}
	return out, err
}

func (c *Client) RosterGiteaStatus(ctx context.Context, projectID, batchID string) (RosterGiteaStatus, error) {
	var out RosterGiteaStatus
	err := c.getJSONCloseOn401(ctx, "api/projects/"+url.PathEscape(projectID)+"/roster/gitea/"+url.PathEscape(batchID), &out)
	if out.Rows == nil {
		out.Rows = []RosterGiteaRow{}
	}
	return out, err
}

// Audit (Global when projectID == "", Project-scoped otherwise)

func auditBasePath(projectID string) string {
	if projectID == "" {
		return "api/audit"
	}
	return "api/projects/" + url.PathEscape(projectID) + "/audit"
}

func (c *Client) ListAudit(ctx context.Context, projectID string, filter AuditFilter, before *AuditCursor) (AuditPage, error) {
	q := url.Values{}
	if filter.IncludeSecurity {
		q.Set("includeSecurity", "true")
	}
	if filter.ExcludeAnonymous {
		q.Set("excludeAnonymous", "true")
	}
	if filter.From != nil && *filter.From != "" {
		q.Set("from", *filter.From)
	}
	if filter.Through != nil && *filter.Through != "" {
		q.Set("through", *filter.Through)
	}
	if filter.ActorID != nil && *filter.ActorID != "" {
		q.Set("actorId", *filter.ActorID)
	}
	if filter.Action != nil && *filter.Action != "" {
		q.Set("action", *filter.Action)
	}
	if filter.Category != nil && *filter.Category != "" {
		q.Set("category", *filter.Category)
	}
	if filter.Result != nil && *filter.Result != "" {
		q.Set("result", *filter.Result)
	}
	if filter.TargetID != nil && *filter.TargetID != "" {
		q.Set("targetId", *filter.TargetID)
	}
	if filter.CommandID != nil && *filter.CommandID != "" {
		q.Set("commandId", *filter.CommandID)
	}
	if before != nil && before.OccurredAt != "" && before.AuditID != "" {
		q.Set("beforeAt", before.OccurredAt)
		q.Set("beforeId", before.AuditID)
	}
	rel := auditBasePath(projectID)
	if enc := q.Encode(); enc != "" {
		rel += "?" + enc
	}
	var out AuditPage
	err := c.getJSONCloseOn401(ctx, rel, &out)
	if out.Entries == nil {
		out.Entries = []AuditEntry{}
	}
	return out, err
}

func (c *Client) AuditEntryDetail(ctx context.Context, projectID, auditID string, includeSecurity bool) (AuditEntryDetail, error) {
	sec := "false"
	if includeSecurity {
		sec = "true"
	}
	rel := auditBasePath(projectID) + "/" + url.PathEscape(auditID) + "?includeSecurity=" + sec
	var out AuditEntryDetail
	err := c.getJSONCloseOn401(ctx, rel, &out)
	if out.DerivedEvents == nil {
		out.DerivedEvents = []AuditDerivedEvent{}
	}
	return out, err
}

// ExportAudit POSTs the JSON AuditFilter with ZERO query params and returns the CSV bytes.
func (c *Client) ExportAudit(ctx context.Context, projectID string, filter AuditFilter) ([]byte, error) {
	csrfToken, err := c.fetchCSRF(ctx)
	if err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return nil, err
	}
	rel := auditBasePath(projectID) + "/export"
	resp, err := c.doRaw(ctx, http.MethodPost, rel, filter, csrfToken)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		c.Close()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseAPIError(resp)
	}
	ct := strings.TrimSpace(strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0])
	cd := resp.Header.Get("Content-Disposition")
	if ct != "text/csv" || !strings.HasPrefix(cd, "attachment;") {
		return nil, errors.New("审计导出响应格式无效。")
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxAuditBytes))
}

// Workflow Templates & Project Batches

func (c *Client) ListWorkflowTemplates(ctx context.Context) (WorkflowTemplateList, error) {
	var out WorkflowTemplateList
	err := c.getJSONCloseOn401(ctx, "api/workflow-templates", &out)
	if out.Templates == nil {
		out.Templates = []WorkflowTemplateView{}
	}
	return out, err
}

func (c *Client) ListProjectBatches(ctx context.Context) (ProjectBatchList, error) {
	var out ProjectBatchList
	err := c.getJSONCloseOn401(ctx, "api/project-batches", &out)
	if out.Batches == nil {
		out.Batches = []ProjectBatchView{}
	}
	return out, err
}

// Account Management

func (c *Client) ListManagedAccounts(ctx context.Context) (ManagedAccountDirectory, error) {
	var out ManagedAccountDirectory
	err := c.getJSONCloseOn401(ctx, "api/account-management/accounts", &out)
	if out.Accounts == nil {
		out.Accounts = []ManagedAccountEntry{}
	}
	return out, err
}

func (c *Client) LookupManagedAccount(ctx context.Context, userName string) (ManagedAccount, error) {
	var out ManagedAccount
	err := c.postAuthedJSON(ctx, "api/account-management/lookup", map[string]string{"userName": userName}, &out)
	return out, err
}

func (c *Client) SetAccountAvailability(ctx context.Context, userID string, disabled bool, expectedRevision Int64, idempotencyKey string) (AccountAvailability, error) {
	var out AccountAvailability
	err := c.postAuthedJSON(ctx, "api/account-management/availability", map[string]any{
		"userId":           userID,
		"disabled":         disabled,
		"expectedRevision": expectedRevision,
		"idempotencyKey":   idempotencyKey,
	}, &out)
	if err != nil {
		return out, err
	}
	if out.UserID != userID || out.Disabled != disabled || out.Revision != expectedRevision+1 {
		return out, &APIError{Status: 200, Code: "COMMAND_OUTCOME_UNKNOWN", Message: "账号状态回执无法确认，请重新核实。"}
	}
	return out, nil
}

func (c *Client) ResetAccountPassword(ctx context.Context, userID string, expectedRevision Int64, currentPassword string) (AccountPasswordReset, error) {
	var out AccountPasswordReset
	err := c.postAuthedJSON(ctx, "api/account-management/password/reset", map[string]any{
		"userId":           userID,
		"expectedRevision": expectedRevision,
		"currentPassword":  currentPassword,
	}, &out)
	if err != nil {
		return out, err
	}
	if out.UserID != userID || out.Revision != expectedRevision+1 {
		return out, &APIError{Status: 200, Code: "COMMAND_OUTCOME_UNKNOWN", Message: "重置密码回执无法确认，请重新核实。"}
	}
	return out, nil
}

func (c *Client) ResetAccountGitea(ctx context.Context, userID string) (AccountGiteaReset, error) {
	var out AccountGiteaReset
	err := c.postAuthedJSON(ctx, "api/account-management/gitea/reset", map[string]string{"userId": userID}, &out)
	return out, err
}

func (c *Client) RenameAccount(ctx context.Context, userID string, expectedRevision Int64, userName, currentPassword string) (AccountRenamed, error) {
	var out AccountRenamed
	err := c.postAuthedJSON(ctx, "api/account-management/rename", map[string]any{
		"userId":           userID,
		"expectedRevision": expectedRevision,
		"userName":         userName,
		"currentPassword":  currentPassword,
	}, &out)
	if err != nil {
		return out, err
	}
	if out.UserID != userID || out.UserName != userName || out.Revision != expectedRevision+1 {
		return out, &APIError{Status: 200, Code: "COMMAND_OUTCOME_UNKNOWN", Message: "重命名回执无法确认，请重新核实。"}
	}
	return out, nil
}

func (c *Client) DeleteAccount(ctx context.Context, userID string, expectedRevision Int64, currentPassword string) (AccountDeleted, error) {
	var out AccountDeleted
	err := c.postAuthedJSON(ctx, "api/account-management/delete", map[string]any{
		"userId":           userID,
		"expectedRevision": expectedRevision,
		"currentPassword":  currentPassword,
	}, &out)
	if err != nil {
		return out, err
	}
	if out.UserID != userID || out.Revision != expectedRevision+1 {
		return out, &APIError{Status: 200, Code: "COMMAND_OUTCOME_UNKNOWN", Message: "删除账号回执无法确认，请重新核实。"}
	}
	return out, nil
}

// Platform Roles

func (c *Client) ListPlatformRoles(ctx context.Context) (PlatformRoleList, error) {
	var out PlatformRoleList
	err := c.getJSONCloseOn401(ctx, "api/platform-roles", &out)
	if out.Roles == nil {
		out.Roles = []PlatformRoleView{}
	}
	return out, err
}

func (c *Client) LookupPlatformRoleAccount(ctx context.Context, userName string) (PlatformRoleAccount, error) {
	var out PlatformRoleAccount
	err := c.postAuthedJSON(ctx, "api/platform-roles/account", map[string]string{"userName": userName}, &out)
	return out, err
}

func (c *Client) PreviewPlatformRoleOrder(ctx context.Context, expectedPermVer Int64, roleIDs []string) (PlatformRoleOrderPreview, error) {
	var out PlatformRoleOrderPreview
	err := c.postAuthedJSON(ctx, "api/platform-roles/order-preview", map[string]any{
		"expectedPermissionVersion": expectedPermVer,
		"roleIds":                   roleIDs,
	}, &out)
	return out, err
}

// Personal Agent Tokens

func (c *Client) ListAgentTokens(ctx context.Context) (AgentTokenList, error) {
	var out AgentTokenList
	err := c.getJSONCloseOn401(ctx, "api/account/agent-tokens", &out)
	if out.Tokens == nil {
		out.Tokens = []AgentTokenView{}
	}
	return out, err
}

func (c *Client) CreateAgentToken(ctx context.Context, name string, scopes []string, lifetimeDays int, projectIDs []string) (CreatedAgentToken, error) {
	body := map[string]any{
		"name":         name,
		"scopes":       scopes,
		"lifetimeDays": lifetimeDays,
	}
	if len(projectIDs) > 0 {
		body["projectIds"] = projectIDs
	}
	var out CreatedAgentToken
	err := c.postAuthedJSON(ctx, "api/account/agent-tokens", body, &out)
	return out, err
}

func (c *Client) RevokeAgentToken(ctx context.Context, tokenID string) error {
	csrfToken, err := c.fetchCSRF(ctx)
	if err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return err
	}
	resp, err := c.doRaw(ctx, http.MethodPost, "api/account/agent-tokens/revoke", map[string]string{"tokenId": tokenID}, csrfToken)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		c.Close()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseAPIError(resp)
	}
	return nil
}

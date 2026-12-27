package collab

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// Int64 mirrors CollabPanel's DecimalInt64Converter: always encoded as a
// canonical base-10 quoted JSON string so 64-bit IDs/revisions never lose precision.
type Int64 int64

func (v Int64) MarshalJSON() ([]byte, error) {
	return []byte(strconv.Quote(strconv.FormatInt(int64(v), 10))), nil
}

func (v *Int64) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		return errors.New("collab: invalid int64")
	}
	if strings.HasPrefix(s, "\"") {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		s = text
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != s {
		return errors.New("collab: non-canonical int64")
	}
	*v = Int64(n)
	return nil
}

// Workbench & Notifications

type WorkspaceSummary struct {
	ActiveProjects int  `json:"activeProjects"`
	MyTasks        int  `json:"myTasks"`
	ReviewItems    int  `json:"reviewItems"`
	CanReview      bool `json:"canReview"`
}

type WorkspacePull struct {
	State *string `json:"state"`
	CI    *string `json:"ci"`
}

type WorkspaceItem struct {
	ProjectID        string         `json:"projectId"`
	ProjectName      string         `json:"projectName"`
	NodeID           string         `json:"nodeId"`
	Title            string         `json:"title"`
	State            string         `json:"state"`
	AwaitingUpstream bool           `json:"awaitingUpstream"`
	Pull             *WorkspacePull `json:"pull"`
}

type WorkspacePage struct {
	Items   []WorkspaceItem `json:"items"`
	HasMore bool            `json:"hasMore"`
}

type NotificationItem struct {
	ID          string  `json:"id"`
	ProjectID   string  `json:"projectId"`
	NodeID      *string `json:"nodeId"`
	ProjectName string  `json:"projectName"`
	Title       string  `json:"title"`
	Kind        string  `json:"kind"`
	Approved    *bool   `json:"approved"`
	CreatedAt   string  `json:"createdAt"`
	Read        bool    `json:"read"`
}

type NotificationPage struct {
	Items   []NotificationItem `json:"items"`
	Unread  int                `json:"unread"`
	HasMore bool               `json:"hasMore"`
}

type SiteAnnouncementView struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	Body       string  `json:"body"`
	AuthorName *string `json:"authorName"`
	CreatedAt  string  `json:"createdAt"`
}

type SiteAnnouncementList struct {
	Items      []SiteAnnouncementView `json:"items"`
	Unread     *string                `json:"unread"`
	CanPublish bool                   `json:"canPublish"`
}

// Project Projection & Sync

type ProjectProgress struct {
	ActiveTasks   int `json:"activeTasks"`
	EffectiveDone int `json:"effectiveDone"`
}

type ProjectPermissionVersion struct {
	Global  Int64 `json:"global"`
	Project Int64 `json:"project"`
}

type ProjectRolePermissions struct {
	CanEditTimeZone     bool     `json:"canEditTimeZone"`
	CanEditAssignedDue  bool     `json:"canEditAssignedDue"`
	BusinessPermissions []string `json:"businessPermissions,omitempty"`
}

type ProjectCapabilities struct {
	CanEditGraph                bool                    `json:"canEditGraph"`
	CanAssignTasks              bool                    `json:"canAssignTasks"`
	CanEditSettings             bool                    `json:"canEditSettings"`
	CanSetArchive               bool                    `json:"canSetArchive"`
	CanDelete                   bool                    `json:"canDelete"`
	CanSetInitialDue            bool                    `json:"canSetInitialDue"`
	CanAddMembers               bool                    `json:"canAddMembers"`
	CanRemoveMembers            bool                    `json:"canRemoveMembers"`
	CanManageRoles              bool                    `json:"canManageRoles"`
	CanDelegateTimeZone         bool                    `json:"canDelegateTimeZone"`
	CanManageDirectTimeZoneRule bool                    `json:"canManageDirectTimeZoneRules"`
	CanApplyRoleTemplates       bool                    `json:"canApplyRoleTemplates"`
	CanImportRoster             bool                    `json:"canImportRoster"`
	Audit                       AuditCapabilities       `json:"audit"`
	CanPreviewRoles             bool                    `json:"canPreviewRoles"`
	MemberRolePermissions       *ProjectRolePermissions `json:"memberRolePermissions,omitempty"`
	CanManageGitea              *bool                   `json:"canManageGitea,omitempty"`
	CanPublishAnnouncements     *bool                   `json:"canPublishAnnouncements,omitempty"`
	CanEditDescription          *bool                   `json:"canEditDescription,omitempty"`
}

type ProjectMemberView struct {
	UserID      string  `json:"userId"`
	UserName    string  `json:"userName"`
	IsTeacher   bool    `json:"isTeacher"`
	RosterName  *string `json:"rosterName,omitempty"`
	RosterClass *string `json:"rosterClass,omitempty"`
}

type ProjectOwnershipOffer struct {
	ID              string `json:"id"`
	PreviousOwnerID string `json:"previousOwnerId"`
	TargetID        string `json:"targetId"`
	TargetName      string `json:"targetName"`
	ExpiresAt       string `json:"expiresAt"`
}

type ProjectOwnershipView struct {
	CanOffer   bool                   `json:"canOffer"`
	Candidates []ProjectMemberView    `json:"candidates"`
	Offer      *ProjectOwnershipOffer `json:"offer"`
}

type RemovableProjectMember struct {
	UserID        string `json:"userId"`
	UserName      string `json:"userName"`
	Generation    Int64  `json:"generation"`
	CanAssignRole bool   `json:"canAssignRole"`
	IsTeacher     bool   `json:"isTeacher"`
}

type ProjectRoleAssignment struct {
	UserID    string  `json:"userId"`
	ExpiresAt *string `json:"expiresAt"`
}

type ProjectDirectTimeZoneGrant struct {
	UserID    string  `json:"userId"`
	UserName  string  `json:"userName"`
	ExpiresAt *string `json:"expiresAt"`
	IsDeny    bool    `json:"isDeny"`
}

type ProjectRoleView struct {
	ID                  string                  `json:"id"`
	Name                string                  `json:"name"`
	CanEditTimeZone     bool                    `json:"canEditTimeZone"`
	Assignments         []ProjectRoleAssignment `json:"assignments"`
	Rank                int                     `json:"rank"`
	InheritsRoleIDs     []string                `json:"inheritsRoleIds"`
	CanEditAssignedDue  bool                    `json:"canEditAssignedDue"`
	BusinessPermissions []string                `json:"businessPermissions,omitempty"`
}

type ProjectModuleLead struct {
	UserID   string  `json:"userId"`
	UserName *string `json:"userName"`
}

type ProjectModuleView struct {
	ID    string              `json:"id"`
	Name  string              `json:"name"`
	Leads []ProjectModuleLead `json:"leads"`
	Order int                 `json:"order"`
}

type TaskChecklistItem struct {
	ID       string `json:"id"`
	Text     string `json:"text"`
	Required bool   `json:"required"`
	Checked  bool   `json:"checked"`
}

type TaskWorkTotal struct {
	UserID   string  `json:"userId"`
	UserName *string `json:"userName"`
	Minutes  int     `json:"minutes"`
}

type TaskSignoff struct {
	UserID   string  `json:"userId"`
	UserName *string `json:"userName"`
	SignedAt *string `json:"signedAt"`
}

type ProjectTaskView struct {
	ID                            string              `json:"id"`
	Title                         string              `json:"title"`
	Description                   string              `json:"description"`
	State                         string              `json:"state"`
	AssigneeIDs                   []string            `json:"assigneeIds"`
	Version                       Int64               `json:"version"`
	X                             float64             `json:"x"`
	Y                             float64             `json:"y"`
	AwaitingUpstream              bool                `json:"awaitingUpstream"`
	CompletionStale               bool                `json:"completionStale"`
	EffectiveJoin                 string              `json:"effectiveJoin"`
	ConfiguredJoin                *string             `json:"configuredJoin"`
	EffectiveOpenAt               *string             `json:"effectiveOpenAt"`
	ConfiguredOpenAt              *string             `json:"configuredOpenAt"`
	ManualReleaseRequired         bool                `json:"manualReleaseRequired"`
	ManualReleased                bool                `json:"manualReleased"`
	ConfiguredManualReleaseReq    *bool               `json:"configuredManualReleaseRequired"`
	ArchivedAt                    *string             `json:"archivedAt"`
	DueAt                         *string             `json:"dueAt"`
	Checklist                     []TaskChecklistItem `json:"checklist"`
	AccessLimited                 bool                `json:"accessLimited"`
	ViewerIDs                     []string            `json:"viewerIds"`
	PrimaryAssigneeID             *string             `json:"primaryAssigneeId"`
	DeputyAssigneeIDs             []string            `json:"deputyAssigneeIds"`
	Deliverable                   string              `json:"deliverable"`
	CommentCount                  int                 `json:"commentCount"`
	PlannedStartAt                *string             `json:"plannedStartAt"`
	StartedAt                     *string             `json:"startedAt"`
	CompletedAt                   *string             `json:"completedAt"`
	Milestone                     bool                `json:"milestone"`
	WorkTotals                    []TaskWorkTotal     `json:"workTotals"`
	RoleID                        *string             `json:"roleId"`
	Signoffs                      []TaskSignoff       `json:"signoffs"`
	ModuleID                      *string             `json:"moduleId"`
}

type ProjectEdgeView struct {
	FromNodeID string `json:"fromNodeId"`
	ToNodeID   string `json:"toNodeId"`
	Threshold  string `json:"threshold"`
}

type ProjectProjection struct {
	ProjectID            string                       `json:"projectId"`
	Name                 string                       `json:"name"`
	GraphRevision        Int64                        `json:"graphRevision"`
	LayoutRevision       Int64                        `json:"layoutRevision"`
	Seq                  Int64                        `json:"seq"`
	StreamEpoch          string                       `json:"streamEpoch"`
	TimeZone             string                       `json:"timeZone"`
	SettingsRevision     Int64                        `json:"settingsRevision"`
	ArchivedAt           *string                      `json:"archivedAt"`
	ArchiveRevision      Int64                        `json:"archiveRevision"`
	Progress             ProjectProgress              `json:"progress"`
	PermissionVersion    ProjectPermissionVersion     `json:"permissionVersion"`
	Capabilities         ProjectCapabilities          `json:"capabilities"`
	AssignableMembers    []ProjectMemberView          `json:"assignableMembers"`
	Nodes                []ProjectTaskView            `json:"nodes"`
	EffectiveEdges       []ProjectEdgeView            `json:"effectiveEdges"`
	ConfiguredEdges      []ProjectEdgeView            `json:"configuredEdges"`
	RemovableMembers     []RemovableProjectMember     `json:"removableMembers"`
	Roles                []ProjectRoleView            `json:"roles"`
	DirectTimeZoneGrants []ProjectDirectTimeZoneGrant `json:"directTimeZoneGrants"`
	Ownership            *ProjectOwnershipView        `json:"ownership"`
	Modules              []ProjectModuleView          `json:"modules"`
}

type ProjectManifestEntry struct {
	Key         string `json:"key"`
	Fingerprint string `json:"fingerprint"`
}

type ProjectSnapshot struct {
	ProjectProjection
	ContextID               string                 `json:"contextId"`
	ProjectionSchemaVersion int                    `json:"projectionSchemaVersion"`
	ViewDigest              string                 `json:"viewDigest"`
	ValidUntil              string                 `json:"validUntil"`
	BaselineProof           string                 `json:"baselineProof"`
	Manifest                []ProjectManifestEntry `json:"manifest"`
}

// ProjectSyncCursor matches CollabPanel.Contracts.ProjectSyncCursor field-for-field
// (UnmappedMemberHandling.Disallow).
type ProjectSyncCursor struct {
	ProjectID               string                   `json:"projectId"`
	ContextID               string                   `json:"contextId"`
	StreamEpoch             string                   `json:"streamEpoch"`
	LastAppliedSeq          Int64                    `json:"lastAppliedSeq"`
	ViewDigest              string                   `json:"viewDigest"`
	ProjectionSchemaVersion int                      `json:"projectionSchemaVersion"`
	PermissionVersion       ProjectPermissionVersion `json:"permissionVersion"`
	ValidUntil              string                   `json:"validUntil"`
	BaselineProof           string                   `json:"baselineProof"`
	Manifest                []ProjectManifestEntry   `json:"manifest"`
}

type ProjectSyncMetadata struct {
	Name               string                `json:"name"`
	GraphRevision      Int64                 `json:"graphRevision"`
	LayoutRevision     Int64                 `json:"layoutRevision"`
	TimeZone           string                `json:"timeZone"`
	SettingsRevision   Int64                 `json:"settingsRevision"`
	ArchivedAt         *string               `json:"archivedAt"`
	ArchiveRevision    Int64                 `json:"archiveRevision"`
	Progress           ProjectProgress       `json:"progress"`
	Capabilities       ProjectCapabilities   `json:"capabilities"`
	HasConfiguredEdges bool                  `json:"hasConfiguredEdges"`
	Ownership          *ProjectOwnershipView `json:"ownership"`
}

type ProjectActivity struct {
	Seq    Int64  `json:"seq"`
	Type   string `json:"type"`
	NodeID string `json:"nodeId"`
}

type ProjectSyncUpsertRaw struct {
	Kind        string          `json:"kind"`
	Key         string          `json:"key"`
	Fingerprint string          `json:"fingerprint"`
	Data        json.RawMessage `json:"data"`
}

type ProjectSyncPatch struct {
	Remove []string               `json:"remove"`
	Upsert []ProjectSyncUpsertRaw `json:"upsert"`
}

type ProjectSyncBatch struct {
	Type                    string                   `json:"type,omitempty"`
	ContextID               string                   `json:"contextId"`
	StreamEpoch             string                   `json:"streamEpoch"`
	ProjectionSchemaVersion int                      `json:"projectionSchemaVersion"`
	BaseSeq                 Int64                    `json:"baseSeq"`
	TargetSeq               Int64                    `json:"targetSeq"`
	BaseViewDigest          string                   `json:"baseViewDigest"`
	TargetViewDigest        string                   `json:"targetViewDigest"`
	BaseProof               string                   `json:"baseProof"`
	PermissionVersion       ProjectPermissionVersion `json:"permissionVersion"`
	ValidUntil              string                   `json:"validUntil"`
	Patch                   ProjectSyncPatch         `json:"patch"`
	Activities              []ProjectActivity        `json:"activities"`
	BaselineProof           string                   `json:"baselineProof"`
}

// Overview, Knowledge, Description, Announcements & Gitea paths

type AttachmentView struct {
	FileID string `json:"fileId"`
	Name   string `json:"name"`
	Size   int    `json:"size"`
}

type KnowledgeFile struct {
	NodeID     string         `json:"nodeId"`
	File       AttachmentView `json:"file"`
	UploadedAt string         `json:"uploadedAt"`
	Source     string         `json:"source"`
}

type ProjectKnowledge struct {
	Items         []KnowledgeFile `json:"items"`
	NextBefore    *string         `json:"nextBefore"`
	CanAttach     bool            `json:"canAttach"`
	RepositoryURL *string         `json:"repositoryUrl"`
}

type GiteaReferenceView struct {
	Kind         string  `json:"kind"`
	Target       string  `json:"target"`
	URL          string  `json:"url"`
	Type         *string `json:"type"`
	State        *string `json:"state"`
	Title        *string `json:"title"`
	HeadSha      *string `json:"headSha"`
	CI           *string `json:"ci"`
	LastSyncedAt *string `json:"lastSyncedAt"`
	Error        *string `json:"error"`
}

type GiteaPathEntry struct {
	Path      string `json:"path"`
	Directory bool   `json:"directory"`
}

type GiteaPaths struct {
	Bound bool             `json:"bound"`
	Items []GiteaPathEntry `json:"items"`
	Error *string          `json:"error"`
}

type ProjectReadmeTarget struct {
	BindingID  string `json:"bindingId"`
	Repository string `json:"repository"`
}

type ProjectDescriptionView struct {
	Text            string               `json:"text"`
	Revision        Int64                `json:"revision"`
	Mentions        []string             `json:"mentions"`
	GiteaReferences []GiteaReferenceView `json:"giteaReferences"`
	Mentionable     []ProjectMemberView  `json:"mentionable"`
	Readme          *ProjectReadmeTarget `json:"readme"`
	Attachments     []AttachmentView     `json:"attachments"`
	CanAttachFiles  bool                 `json:"canAttachFiles"`
}

type ReadmeConflict struct {
	BindingID string  `json:"bindingId"`
	Sha       string  `json:"sha"`
	Text      *string `json:"text"`
}

type ProjectAnnouncementView struct {
	ID          string           `json:"id"`
	Title       string           `json:"title"`
	Body        string           `json:"body"`
	AuthorName  *string          `json:"authorName"`
	Mentions    []string         `json:"mentions"`
	CreatedAt   string           `json:"createdAt"`
	CanWithdraw bool             `json:"canWithdraw"`
	Attachments []AttachmentView `json:"attachments"`
	ViaAgent    bool             `json:"viaAgent"`
}

type ProjectAnnouncementList struct {
	Items           []ProjectAnnouncementView `json:"items"`
	GiteaReferences []GiteaReferenceView      `json:"giteaReferences"`
	Mentionable     []ProjectMemberView       `json:"mentionable"`
	CanAttachFiles  bool                      `json:"canAttachFiles"`
}

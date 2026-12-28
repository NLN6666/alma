package collab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	MaxSubmissionPulls = 20
	MaxTaskMentions    = 20
	uploadTimeout      = 150 * time.Second
)

// Task detail DTOs matching CollabPanel.Contracts (Projects.cs, Gitea.cs, Commands.cs).
// Every C# long / long? is represented as Int64 / *Int64 (canonical quoted decimal JSON strings).

type TaskCapabilities struct {
	CanStart              bool `json:"canStart"`
	CanSubmit             bool `json:"canSubmit"`
	CanReview             bool `json:"canReview"`
	CanApprove            bool `json:"canApprove"`
	CanRevalidate         bool `json:"canRevalidate"`
	CanRelease            bool `json:"canRelease"`
	CanIssueOverride      bool `json:"canIssueOverride"`
	CanStartWithOverride  bool `json:"canStartWithOverride"`
	CanSetArchive         bool `json:"canSetArchive"`
	CanDelete             bool `json:"canDelete"`
	CanEditDue            bool `json:"canEditDue"`
	CanAttachFiles        bool `json:"canAttachFiles"`
	CanCheckList          bool `json:"canCheckList"`
	CanComment            bool `json:"canComment"`
	CanNudge              bool `json:"canNudge"`
	CanConfirm            bool `json:"canConfirm"`
	CanLogWork            bool `json:"canLogWork"`
	CanSignOff            bool `json:"canSignOff"`
	CanSetSigners         bool `json:"canSetSigners"`
	CanAttachCommentFiles bool `json:"canAttachCommentFiles"`
}

type GateOverrideWindow struct {
	ExpiresAt             string `json:"expiresAt"`
	RemainingMilliseconds int    `json:"remainingMilliseconds"`
}

type SubmittedPullRequestView struct {
	Provider string `json:"provider"`
	Repo     string `json:"repo"`
	PrNumber Int64  `json:"prNumber"`
	Url      string `json:"url"`
	Source   string `json:"source"`
	Verified bool   `json:"verified"`
}

type ManualPrLabel struct {
	Provider string `json:"provider"`
	Repo     string `json:"repo"`
	PrNumber Int64  `json:"prNumber"`
	Url      string `json:"url"`
}

type TaskHistoricalPredecessorView struct {
	NodeID             string  `json:"nodeId"`
	ExecutionCycle     Int64   `json:"executionCycle"`
	CompletionRevision Int64   `json:"completionRevision"`
	Threshold          string  `json:"threshold"`
	Satisfied          bool    `json:"satisfied"`
	SubmissionID       *string `json:"submissionId"`
	DeletedNodeTitle   *string `json:"deletedNodeTitle,omitempty"`
}

type TaskHistoricalEvidenceView struct {
	DependencyRevision    Int64                           `json:"dependencyRevision"`
	Join                  string                          `json:"join"`
	Predecessors          []TaskHistoricalPredecessorView `json:"predecessors"`
	OpenAt                *string                         `json:"openAt"`
	TimeSatisfied         *bool                           `json:"timeSatisfied"`
	ManualReleaseRequired bool                            `json:"manualReleaseRequired"`
	ManualReleased        bool                            `json:"manualReleased"`
	ManualReleaseID       *string                         `json:"manualReleaseId"`
}

type TaskReviewView struct {
	Verdict     string                     `json:"verdict"`
	Reason      *string                    `json:"reason"`
	Evidence    TaskHistoricalEvidenceView `json:"evidence"`
	Attachments []AttachmentView           `json:"attachments"`
}

type TaskSubmissionView struct {
	ID               string                     `json:"id"`
	SubmittedVersion Int64                      `json:"submittedVersion"`
	ExecutionCycle   Int64                      `json:"executionCycle"`
	PullRequest      *SubmittedPullRequestView  `json:"pullRequest"`
	Review           *TaskReviewView            `json:"review"`
	ReopenReason     *string                    `json:"reopenReason"`
	Attachments      []AttachmentView           `json:"attachments"`
	Link             *string                    `json:"link"`
	Note             *string                    `json:"note"`
	PullRequests     []SubmittedPullRequestView `json:"pullRequests"`
	ViaAgent         bool                       `json:"viaAgent"`
}

type TaskValidationView struct {
	SubmissionID       string                     `json:"submissionId"`
	DecidedVersion     Int64                      `json:"decidedVersion"`
	ExecutionCycle     Int64                      `json:"executionCycle"`
	Verdict            string                     `json:"verdict"`
	Reason             string                     `json:"reason"`
	CompletionRevision *Int64                     `json:"completionRevision"`
	Evidence           TaskHistoricalEvidenceView `json:"evidence"`
}

type TaskReopenPreview struct {
	GraphRevision    Int64    `json:"graphRevision"`
	AwaitingUpstream bool     `json:"awaitingUpstream"`
	AffectedNodeIDs  []string `json:"affectedNodeIds"`
}

type TaskEvidenceView struct {
	NodeID    string `json:"nodeId"`
	Threshold string `json:"threshold"`
	Satisfied bool   `json:"satisfied"`
}

type GiteaPullView struct {
	State        *string `json:"state"`
	HeadSha      *string `json:"headSha"`
	CI           *string `json:"ci"`
	LastSyncedAt *string `json:"lastSyncedAt"`
	Error        *string `json:"error"`
}

type GiteaTaskPullView struct {
	Number       Int64   `json:"number"`
	State        *string `json:"state"`
	HeadSha      *string `json:"headSha"`
	CI           *string `json:"ci"`
	LastSyncedAt *string `json:"lastSyncedAt"`
	Error        *string `json:"error"`
}

type TaskGiteaView struct {
	Repository    *string             `json:"repository"`
	RepositoryURL *string             `json:"repositoryUrl"`
	Pull          *GiteaPullView      `json:"pull"`
	Pulls         []GiteaTaskPullView `json:"pulls"`
}

type TaskActivityView struct {
	Seq       Int64   `json:"seq"`
	Type      string  `json:"type"`
	At        string  `json:"at"`
	ActorName *string `json:"actorName"`
	ViaAgent  bool    `json:"viaAgent"`
}

type TaskCommentView struct {
	ID          string           `json:"id"`
	AuthorName  *string          `json:"authorName"`
	Mine        bool             `json:"mine"`
	Body        string           `json:"body"`
	At          string           `json:"at"`
	Mentions    []string         `json:"mentions"`
	Attachments []AttachmentView `json:"attachments"`
	ViaAgent    bool             `json:"viaAgent"`
}

type MilestoneConfirmationView struct {
	ID            string           `json:"id"`
	ConfirmerName *string          `json:"confirmerName"`
	Note          *string          `json:"note"`
	At            string           `json:"at"`
	Attachments   []AttachmentView `json:"attachments"`
}

type TaskWorkLogView struct {
	ID       string  `json:"id"`
	UserName *string `json:"userName"`
	Mine     bool    `json:"mine"`
	Minutes  int     `json:"minutes"`
	WorkedOn string  `json:"workedOn"`
	Note     *string `json:"note"`
	At       string  `json:"at"`
	ViaAgent bool    `json:"viaAgent"`
}

type ReviewDraftView struct {
	Approve  bool   `json:"approve"`
	Reason   string `json:"reason"`
	At       string `json:"at"`
	ViaAgent bool   `json:"viaAgent"`
}

type ProjectTaskDetail struct {
	ProjectID                 string                      `json:"projectId"`
	Task                      ProjectTaskView             `json:"task"`
	ExecutionCycle            Int64                       `json:"executionCycle"`
	CompletionRevision        Int64                       `json:"completionRevision"`
	Capabilities              TaskCapabilities            `json:"capabilities"`
	CurrentSubmissionID       *string                     `json:"currentSubmissionId"`
	CurrentSubmissionViaAgent bool                        `json:"currentSubmissionViaAgent,omitempty"`
	CurrentPullRequest        *SubmittedPullRequestView   `json:"currentPullRequest"`
	ReviewEvidenceDigest      *string                     `json:"reviewEvidenceDigest"`
	ReviewEvidence            []TaskEvidenceView          `json:"reviewEvidence"`
	Reopen                    *TaskReopenPreview          `json:"reopen"`
	ReopenReason              *string                     `json:"reopenReason"`
	History                   []TaskSubmissionView        `json:"history"`
	Validations               []TaskValidationView        `json:"validations"`
	NextBefore                *Int64                      `json:"nextBefore"`
	GateOverride              *GateOverrideWindow         `json:"gateOverride"`
	IsOverdue                 bool                        `json:"isOverdue"`
	CurrentAttachments        []AttachmentView            `json:"currentAttachments"`
	Gitea                     *TaskGiteaView              `json:"gitea,omitempty"`
	CurrentPullRequests       []SubmittedPullRequestView  `json:"currentPullRequests"`
	Activity                  []TaskActivityView          `json:"activity"`
	CurrentLink               *string                     `json:"currentLink"`
	CurrentNote               *string                     `json:"currentNote"`
	Comments                  []TaskCommentView           `json:"comments"`
	Mentionable               []ProjectMemberView         `json:"mentionable"`
	DescriptionMentions       []string                    `json:"descriptionMentions"`
	DescriptionAttachments    []AttachmentView            `json:"descriptionAttachments"`
	WorkLogs                  []TaskWorkLogView           `json:"workLogs"`
	GiteaReferences           []GiteaReferenceView        `json:"giteaReferences"`
	GiteaRepositoryURL        *string                     `json:"giteaRepositoryUrl,omitempty"`
	SignerCandidates          []ProjectMemberView         `json:"signerCandidates"`
	IneligibleSigners         []string                    `json:"ineligibleSigners"`
	MilestoneConfirmations    []MilestoneConfirmationView `json:"milestoneConfirmations"`
	ReviewTurnIDs             []string                    `json:"reviewTurnIds"`
	ReviewDraft               *ReviewDraftView            `json:"reviewDraft,omitempty"`
}

type CommandStreamReceipt struct {
	Scope     string `json:"scope"`
	ProjectID string `json:"projectId,omitempty"`
	Seq       Int64  `json:"seq"`
	Epoch     string `json:"epoch"`
}

type CommandReceipt struct {
	OK            bool                   `json:"ok"`
	CommandID     string                 `json:"commandId"`
	TransactionID string                 `json:"transactionId"`
	Streams       []CommandStreamReceipt `json:"streams"`
	Result        json.RawMessage        `json:"result"`
}

// Client endpoints for task details and attachment uploads.

func (c *Client) TaskDetail(ctx context.Context, projectID, nodeID string, before *Int64) (ProjectTaskDetail, error) {
	rel := "api/projects/" + url.PathEscape(projectID) + "/tasks/" + url.PathEscape(nodeID)
	if before != nil {
		rel += "?before=" + url.QueryEscape(strconv.FormatInt(int64(*before), 10))
	}
	var out ProjectTaskDetail
	if err := c.getJSONCloseOn401(ctx, rel, &out); err != nil {
		return out, err
	}
	if out.ProjectID != projectID || out.Task.ID != nodeID {
		return ProjectTaskDetail{}, errors.New("返回的任务详情与当前请求不一致。")
	}
	if out.History == nil {
		out.History = []TaskSubmissionView{}
	}
	if out.Validations == nil {
		out.Validations = []TaskValidationView{}
	}
	if out.Comments == nil {
		out.Comments = []TaskCommentView{}
	}
	if out.Activity == nil {
		out.Activity = []TaskActivityView{}
	}
	if out.WorkLogs == nil {
		out.WorkLogs = []TaskWorkLogView{}
	}
	if out.ReviewEvidence == nil {
		out.ReviewEvidence = []TaskEvidenceView{}
	}
	if out.CurrentAttachments == nil {
		out.CurrentAttachments = []AttachmentView{}
	}
	if out.CurrentPullRequests == nil {
		out.CurrentPullRequests = []SubmittedPullRequestView{}
	}
	if out.DescriptionAttachments == nil {
		out.DescriptionAttachments = []AttachmentView{}
	}
	if out.Mentionable == nil {
		out.Mentionable = []ProjectMemberView{}
	}
	if out.SignerCandidates == nil {
		out.SignerCandidates = []ProjectMemberView{}
	}
	if out.IneligibleSigners == nil {
		out.IneligibleSigners = []string{}
	}
	if out.MilestoneConfirmations == nil {
		out.MilestoneConfirmations = []MilestoneConfirmationView{}
	}
	if out.ReviewTurnIDs == nil {
		out.ReviewTurnIDs = []string{}
	}
	return out, nil
}

// UploadAttachment uploads a single multipart "file" field to POST /api/files.
// Exact query parameter shape required by TaskFileEndpoints.cs:
//   - project file: nodeID == "" -> 1 param (projectId)
//   - comment / review / milestone file: nodeID != "" && expectedVersion == nil -> 2 params (projectId, nodeId)
//   - submission file: nodeID != "" && expectedVersion != nil -> 3 params (projectId, nodeId, expectedVersion)
func (c *Client) UploadAttachment(ctx context.Context, projectID, nodeID string, expectedVersion *Int64, idempotencyKey, fileName string, content []byte) (AttachmentView, error) {
	return c.uploadAttachment(ctx, projectID, nodeID, expectedVersion, idempotencyKey, fileName, content, "", false)
}

func (c *Client) UploadWorkspaceFile(ctx context.Context, projectID, nodeID string, expectedVersion *Int64, key, name string, content []byte, user string, local bool) (AttachmentView, error) {
	if user == "" {
		return AttachmentView{}, errors.New("缺少协作账号。")
	}
	return c.uploadAttachment(ctx, projectID, nodeID, expectedVersion, key, name, content, user, local)
}

func (c *Client) uploadAttachment(ctx context.Context, projectID, nodeID string, expectedVersion *Int64, idempotencyKey, fileName string, content []byte, user string, local bool) (AttachmentView, error) {
	if projectID == "" || idempotencyKey == "" {
		return AttachmentView{}, errors.New("缺少项目编号或幂等键。")
	}
	if len(content) > maxAttachmentBytes {
		return AttachmentView{}, errors.New("单个附件超过 50 MiB 上限。")
	}
	csrfToken, err := c.fetchCSRF(ctx)
	if err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return AttachmentView{}, err
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	cleanName := filepath.Base(strings.ReplaceAll(fileName, "\\", "/"))
	if cleanName == "" || cleanName == "." || cleanName == "/" {
		cleanName = "attachment.bin"
	}
	part, err := mw.CreateFormFile("file", cleanName)
	if err != nil {
		return AttachmentView{}, err
	}
	if _, err := part.Write(content); err != nil {
		return AttachmentView{}, err
	}
	if err := mw.Close(); err != nil {
		return AttachmentView{}, err
	}

	q := url.Values{}
	q.Set("projectId", projectID)
	if nodeID != "" {
		q.Set("nodeId", nodeID)
		if expectedVersion != nil {
			q.Set("expectedVersion", strconv.FormatInt(int64(*expectedVersion), 10))
		}
	}
	route := "api/files?"
	if user != "" {
		route = "api/workspace-agent/files?"
	}
	target := c.base + route + q.Encode()
	u := ParseURL(target)
	if u == nil || !strings.HasPrefix(u.String(), c.base) {
		return AttachmentView{}, errors.New("拒绝向未配置的地址上传附件。")
	}

	upCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		upCtx, cancel = context.WithTimeout(ctx, uploadTimeout)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(upCtx, http.MethodPost, target, &buf)
	if err != nil {
		return AttachmentView{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("Origin", c.origin)
	req.Header.Set(csrfHeaderName, csrfToken)
	req.Header.Set("Idempotency-Key", idempotencyKey)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if user != "" {
		req.Header.Set("X-Workspace-User", user)
		req.Header.Set("X-Workspace-Local-Only", strconv.FormatBool(local))
	}

	c.mu.Lock()
	closed := c.closed
	sessVal, hasSess := c.session.Get()
	csrfVal, hasCsrf := c.csrf.Get()
	c.mu.Unlock()
	if closed {
		return AttachmentView{}, &APIError{Status: http.StatusUnauthorized, Code: "AUTH_REQUIRED", Message: "协作会话已关闭。"}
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
		return AttachmentView{}, err
	}
	defer resp.Body.Close()
	c.captureCookies(resp)
	if resp.StatusCode == http.StatusUnauthorized {
		c.Close()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return AttachmentView{}, parseAPIError(resp)
	}
	var out AttachmentView
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&out); err != nil {
		return AttachmentView{}, err
	}
	if out.FileID == "" {
		return AttachmentView{}, errors.New("上传回执缺少文件标识。")
	}
	return out, nil
}

// Pure helpers matching CollabPanel's frontend semantics.

var anyPullRE = regexp.MustCompile(`(?i)https://([^\s/?#()<>[\]]+)/((?:[^\s/?#()<>[\]]+/)+?)(?:-/)?(?:pull|pulls|merge_requests)/([1-9][0-9]{0,18})(?:[^0-9]|$)`)

// ExtractSubmissionPulls extracts deduplicated pull request labels from submission text.
// When a repository is bound, only links matching {boundRepoURL}pulls/{number} count.
// Without a bound repository, any GitHub /pull/N, Gitea /pulls/N, or GitLab /-/merge_requests/N link counts.
func ExtractSubmissionPulls(text, boundRepoName, boundRepoURL string) []ManualPrLabel {
	var out []ManualPrLabel
	seen := map[string]bool{}
	add := func(lbl ManualPrLabel) {
		key := strings.ToLower(lbl.Provider) + " " + strings.ToLower(lbl.Repo) + " " + strconv.FormatInt(int64(lbl.PrNumber), 10)
		if seen[key] || len(out) >= MaxSubmissionPulls {
			return
		}
		seen[key] = true
		out = append(out, lbl)
	}

	if boundRepoURL != "" && boundRepoName != "" {
		baseURL := boundRepoURL
		if !strings.HasSuffix(baseURL, "/") {
			baseURL += "/"
		}
		parsed, err := url.Parse(baseURL)
		if err != nil || parsed.Host == "" {
			return out
		}
		re := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(baseURL) + `pulls/([1-9][0-9]{0,18})(?:[^0-9]|$)`)
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			num, err := strconv.ParseInt(m[1], 10, 64)
			if err != nil || num <= 0 {
				continue
			}
			add(ManualPrLabel{
				Provider: parsed.Host,
				Repo:     boundRepoName,
				PrNumber: Int64(num),
				Url:      fmt.Sprintf("%spulls/%d", baseURL, num),
			})
		}
		return out
	}

	for _, m := range anyPullRE.FindAllStringSubmatch(text, -1) {
		raw := m[0]
		// Trim trailing non-digit boundary character captured by (?:[^0-9]|$).
		if len(raw) > 0 {
			last := raw[len(raw)-1]
			if last < '0' || last > '9' {
				raw = raw[:len(raw)-1]
			}
		}
		repo := strings.TrimSuffix(m[2], "/")
		num, err := strconv.ParseInt(m[3], 10, 64)
		if err != nil || num <= 0 {
			continue
		}
		add(ManualPrLabel{
			Provider: m[1],
			Repo:     repo,
			PrNumber: Int64(num),
			Url:      raw,
		})
	}
	return out
}

func isMentionBoundaryByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' ||
		b == ',' || b == '.' || b == ';' || b == ':' || b == '!' || b == '?' ||
		b == '(' || b == ')' || b == '[' || b == ']' || b == '<' || b == '>' ||
		b == '/' || b == '"' || b == '\''
}

// MentionAt uses byte offsets, so renderers and command payloads resolve
// the same complete account even when one username prefixes another.
func MentionAt(text string, pos int, members []ProjectMemberView) (ProjectMemberView, int) {
	if pos < 0 || pos >= len(text) || text[pos] != '@' || pos > 0 && text[pos-1] < 0x80 && !isMentionBoundaryByte(text[pos-1]) {
		return ProjectMemberView{}, pos
	}
	tail := text[pos+1:]
	if head, _, ok := strings.Cut(tail, ":"); ok && (strings.EqualFold(head, "FILES") || strings.EqualFold(head, "FOLDER")) {
		return ProjectMemberView{}, pos
	}
	var match ProjectMemberView
	end := pos
	for _, m := range members {
		if len(m.UserName) <= len(match.UserName) || !strings.HasPrefix(tail, m.UserName) {
			continue
		}
		next := pos + 1 + len(m.UserName)
		if next == len(text) || text[next] >= 0x80 || isMentionBoundaryByte(text[next]) {
			match, end = m, next
		}
	}
	return match, end
}

// ExtractMentions finds userIds of mentionable members referenced via @userName in text.
// Preserves order of appearance, deduplicates, and caps at MaxTaskMentions (20).
func ExtractMentions(text string, mentionable []ProjectMemberView) []string {
	if text == "" || len(mentionable) == 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for pos, ch := range text {
		if ch != '@' {
			continue
		}
		m, end := MentionAt(text, pos, mentionable)
		if end == pos || seen[m.UserID] {
			continue
		}
		seen[m.UserID] = true
		out = append(out, m.UserID)
		if len(out) == MaxTaskMentions {
			break
		}
	}
	return out
}

// DownstreamTasks returns all active tasks reachable downstream from startID via edges.
func DownstreamTasks(nodes []ProjectTaskView, edges []ProjectEdgeView, startID string) []ProjectTaskView {
	adj := map[string][]string{}
	for _, e := range edges {
		adj[e.FromNodeID] = append(adj[e.FromNodeID], e.ToNodeID)
	}
	visited := map[string]bool{startID: true}
	queue := []string{startID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, nxt := range adj[cur] {
			if !visited[nxt] {
				visited[nxt] = true
				queue = append(queue, nxt)
			}
		}
	}
	delete(visited, startID)
	var out []ProjectTaskView
	for _, n := range nodes {
		if n.ArchivedAt == nil && visited[n.ID] {
			out = append(out, n)
		}
	}
	return out
}

// IsUncertainCommandError matches CollabPanel's client.ts uncertainty rules:
// transport errors / EOF / timeouts, COMMAND_OUTCOME_UNKNOWN, or HTTP 5xx
// excluding explicit pre-commit / non-retryable codes.
func IsUncertainCommandError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return true
	}
	if apiErr.Code == "COMMAND_OUTCOME_UNKNOWN" {
		return true
	}
	if apiErr.Status >= 500 {
		switch apiErr.Code {
		case "AUDIT_UNAVAILABLE", "NOTIFICATION_WRITE_UNAVAILABLE", "ROSTER_DELIVERY_UNAVAILABLE":
			return false
		case "FILE_STORAGE_FULL":
			if apiErr.Status == http.StatusInsufficientStorage {
				return false
			}
		}
		return true
	}
	return false
}

// DescribeError maps CollabPanel error codes to concise user-facing Chinese messages.
func DescribeError(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		if IsUncertainCommandError(err) {
			return "提交结果未知。请先核实远端状态，再使用原请求重试，避免重复操作。"
		}
		return err.Error()
	}
	switch apiErr.Code {
	case "COMMAND_OUTCOME_UNKNOWN":
		return "提交结果未知。请先核实远端状态，再使用原请求重试，避免重复操作。"
	case "SELF_REVIEW":
		return "不能审核自己的提交（禁止自审）。"
	case "PERMISSION_DENIED":
		return "你没有权限执行此操作。"
	case "PROJECT_UNAVAILABLE", "TASK_UNAVAILABLE":
		return "此项目或任务不可访问。"
	case "AUTH_REQUIRED":
		return "登录已失效，请重新登录。"
	case "VERSION_CONFLICT":
		return "其他操作已更新此对象，请核对最新版本后再提交。"
	case "REVIEW_EVIDENCE_CHANGED":
		return "依赖证据已变化，请查看更新后的依据，再确认审核或重验。"
	case "REVIEW_NOT_YOUR_TURN":
		return "按审核顺序，主负责人、副负责人或模块负责人中排在你之前的人还能审核，请等待他们处理。"
	case "CHECKLIST_INCOMPLETE":
		return "还有必做检查项未勾选，请勾选后再提交审核。"
	case "CHECKLIST_LOCKED":
		return "只有待开始或进行中的任务可以勾选检查清单。"
	case "SIGNOFF_PENDING":
		return "还有会签人没有确认，全部会签后才能提交。"
	case "SIGNOFF_NOT_AVAILABLE":
		return "任务进行中时才能会签确认。"
	case "SIGNER_INELIGIBLE":
		return "会签人必须是项目成员，且为项目负责人或拥有“参与 OA 会签”权限的角色成员。"
	case "DELIVERABLE_MISMATCH":
		return "提交内容与任务的交付要求不符，请刷新后按最新要求提交。"
	case "TASK_ALREADY_STARTED":
		return "任务已开始：只能移除负责人（不能移除最后一人或审核中提交的人），不能新增；已完成的任务只能调整分级。"
	case "NO_OTHER_REVIEWER":
		return "指派给教师前，项目里还需要有这位教师以外能审核这个任务的人，否则提交后无人能审核。"
	case "GATE_UNSATISFIED":
		return "前置条件尚未满足，无法执行此操作。"
	case "MANUAL_RELEASE_NOT_AVAILABLE":
		return "当前没有待处理的手动放行。"
	case "GATE_OVERRIDE_NOT_AVAILABLE":
		return "当前不能签发或使用强制开工凭证；凭证可能已到期或失效。"
	case "NUDGE_TOO_SOON":
		return "这个任务一小时内已经催办过了，请稍后再试。"
	case "NUDGE_NOT_AVAILABLE":
		return "只能催办已指派给他人、待开始或进行中的任务。"
	case "MILESTONE_ACTION":
		return "里程碑没有负责人和提交，只能由教师在依赖满足后确认达成。"
	case "ASSIGNEE_NO_LONGER_MEMBER":
		return "原负责人已不是项目成员，不能重开此任务。"
	case "REOPEN_REQUIRES_OWNER_SELF_REVIEW":
		return "不能重开：这会要求唯一 Owner 审核或重新验证自己的交付。"
	case "PROJECT_ARCHIVED":
		return "项目已归档，请先恢复项目。"
	case "TASK_ARCHIVED":
		return "任务已归档，请先恢复任务。"
	case "TASK_HAS_DEPENDENCIES":
		return "任务仍有当前配置依赖或生效的冻结依赖，不能归档。"
	case "DELETE_REQUIRES_ARCHIVE":
		return "请先归档，再删除。"
	case "DELETE_NAME_MISMATCH":
		return "名称不匹配，请输入完整名称。"
	case "FILE_TYPE_UNSUPPORTED":
		return "文件内容与受支持的后缀不匹配，或文档、压缩包超出安全限制。"
	case "FILE_TOO_LARGE", "REQUEST_TOO_LARGE", "HTTP_413":
		return "文件或上传请求超过允许的大小上限，单个附件最多 50 MiB。"
	case "FILE_UNAVAILABLE":
		return "附件服务未启用，或此文件已不可访问。"
	case "FILE_ATTACHMENT_UNAVAILABLE":
		return "所选附件已失效或不能用于此提交，请移除后重新上传。"
	case "FILE_UPLOAD_IN_PROGRESS":
		return "本次上传仍在处理中，请稍后重试本次上传。"
	case "FILE_UPLOAD_EXPIRED":
		return "本次上传已过期，请重新选择文件以开始新的上传。"
	case "FILE_UPLOAD_LIMIT":
		return "已达到当前上传数量或并发上限，请稍后再试。"
	case "FILE_QUOTA_EXCEEDED":
		return "项目附件容量已达上限，无法继续上传。"
	case "FILE_STORAGE_FULL":
		return "附件存储卷可用空间不足，文件未上传。"
	case "INVALID_PR_LABEL":
		return "请填写有效的人工 PR 标签和 HTTPS 链接。"
	case "GITEA_PR_INVALID":
		return "请输入项目绑定仓库的 Gitea PR 链接。"
	case "IDEMPOTENCY_KEY_REUSED":
		return "请求标识已被使用，请重新查询后操作。"
	case "TIME_ZONE_CONFLICT":
		return "项目时区已改变，请按最新时区重新输入时间。"
	case "PLANNED_START_AFTER_DUE":
		return "计划开始不能晚于截止时间。"
	default:
		if apiErr.Message != "" {
			return apiErr.Message
		}
		return apiErr.Error()
	}
}

func TaskActivityText(typ string) string {
	switch typ {
	// Project journal event types (TaskDrawer.tsx).
	case "task.assigned":
		return "指派负责人"
	case "task.ranks.updated":
		return "调整负责人分级"
	case "task.access.updated":
		return "修改访问范围"
	case "task.started", "task.start":
		return "开始执行"
	case "task.start.override":
		return "凭强制放行开始任务"
	case "task.submitted", "task.submit":
		return "提交成果"
	case "task.review.approved", "review.approve":
		return "审核通过"
	case "task.review.rejected", "review.reject":
		return "审核驳回"
	case "review.draft":
		return "写入审核草稿"
	case "task.revalidated.approved", "task.revalidate.approve":
		return "重验通过"
	case "task.revalidated.rejected", "task.revalidate.reject":
		return "重验需返工"
	case "task.reopened", "task.reopen":
		return "重开任务"
	case "task.gate.released", "task.gate.release":
		return "手动放行"
	case "task.gate.override.issued", "task.gate.override":
		return "允许强制开工"
	case "task.due.updated", "task.due.update":
		return "修改截止时间"
	case "task.milestone.confirmed", "task.milestone.confirm":
		return "确认里程碑达成"
	case "task.kind.updated":
		return "切换任务与里程碑"
	case "task.plan.updated", "task.plan.update":
		return "修改计划开始"
	case "task.archived":
		return "归档"
	case "task.restored":
		return "恢复"
	case "task.archive.set":
		return "修改归档状态"
	case "task.details.updated", "node.update":
		return "修改任务内容"
	case "task.checklist.updated", "task.checklist.check":
		return "修改检查清单"
	case "task.deliverable.updated":
		return "修改交付要求"
	case "task.nudged", "task.nudge":
		return "催办负责人"
	case "task.work.logged", "task.work.log":
		return "登记工时"
	case "task.work.removed", "task.work.remove":
		return "删除工时记录"
	case "task.comment.added", "task.comment.add":
		return "发表评论"
	case "task.signers.updated", "task.signers.set":
		return "设置会签人"
	case "task.signed_off", "task.signoff":
		return "会签确认"
	case "task.assign":
		return "调整负责人"
	case "task.access.set":
		return "修改可见范围"
	default:
		return typ
	}
}

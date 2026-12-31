package api

import (
	"context"
	"net/http"
)

func (c *Client) CollabLocalModelsOnly(ctx context.Context) bool {
	local, err := c.CollabModelPolicy(ctx)
	return err == nil && local
}

func (c *Client) CollabModelPolicy(ctx context.Context) (bool, error) {
	var result struct{ LocalOnly bool }
	err := c.do(ctx, http.MethodGet, "/api/collab/model-policy", nil, &result)
	return result.LocalOnly, err
}

type CodeQuery struct {
	Host       string `json:"host"`
	Repo       string `json:"repo"`
	Repository string `json:"repository"`
	User       string `json:"user,omitempty"`
	Account    string `json:"account,omitempty"`
	Kind       string `json:"kind"`
	Number     string `json:"number,omitempty"`
	Page       int    `json:"page,omitempty"`
	Ref        string `json:"ref,omitempty"`
	Head       string `json:"head,omitempty"`
	Base       string `json:"base,omitempty"`
	Revision   string `json:"revision,omitempty"`
	Entry      string `json:"entry,omitempty"`
	PublicOnly bool   `json:"publicOnly,omitempty"`
}

type CodeRow struct{ Label, Note, Kind, Number, Ref string }
type CodePage struct {
	User, Account, At, Error, CI, Head, Base, Text, Ref string
	Provider, Host, Repo, Repository                    string
	Rows                                                []CodeRow
	More, Empty                                         bool
}

func (c *Client) ReadGitHub(ctx context.Context, q CodeQuery) (CodePage, error) {
	var result CodePage
	err := c.do(ctx, http.MethodPost, "/api/collab/github/read", q, &result)
	return result, err
}

func (c *Client) ReadCode(ctx context.Context, q CodeQuery) (CodePage, error) {
	var result CodePage
	err := c.do(ctx, http.MethodPost, "/api/collab/gitea/read", q, &result)
	return result, err
}

type GiteaInspectQuery struct {
	Host       string `json:"host"`
	Repo       string `json:"repo"`
	Repository string `json:"repository"`
	User       string `json:"user"`
	Account    string `json:"account"`
	Op         string `json:"op"`
	Page       int    `json:"page,omitempty"`
	Number     string `json:"number,omitempty"`
	Head       string `json:"head,omitempty"`
	Base       string `json:"base,omitempty"`
	RunID      string `json:"runId,omitempty"`
	RunAttempt int    `json:"runAttempt,omitempty"`
	JobID      string `json:"jobId,omitempty"`
	Offset     int    `json:"offset"`
	ChunkBytes int    `json:"chunkBytes,omitempty"`
	WikiName   string `json:"wikiName,omitempty"`
}

type GiteaDraftCommentInput struct {
	Path    string `json:"path"`
	Body    string `json:"body"`
	OldLine int    `json:"oldLine"`
	NewLine int    `json:"newLine"`
}

type GiteaMutateQuery struct {
	Host                          string                   `json:"host"`
	Repo                          string                   `json:"repo"`
	Repository                    string                   `json:"repository"`
	User                          string                   `json:"user"`
	Account                       string                   `json:"account"`
	Op                            string                   `json:"op"`
	Number                        string                   `json:"number,omitempty"`
	ExpectedHead                  string                   `json:"expectedHead,omitempty"`
	ExpectedBase                  string                   `json:"expectedBase,omitempty"`
	ReviewID                      string                   `json:"reviewId,omitempty"`
	CommentID                     string                   `json:"commentId,omitempty"`
	Event                         string                   `json:"event,omitempty"`
	Body                          string                   `json:"body,omitempty"`
	Comments                      []GiteaDraftCommentInput `json:"comments,omitempty"`
	Resolved                      *bool                    `json:"resolved,omitempty"`
	MergeStyle                    string                   `json:"mergeStyle,omitempty"`
	MergeTitle                    string                   `json:"mergeTitle,omitempty"`
	MergeMessage                  string                   `json:"mergeMessage,omitempty"`
	DeleteBranchAfterMerge        *bool                    `json:"deleteBranchAfterMerge,omitempty"`
	MergeWhenChecksSucceed        *bool                    `json:"mergeWhenChecksSucceed,omitempty"`
	UpdateStyle                   string                   `json:"updateStyle,omitempty"`
	ActionsControl                string                   `json:"actionsControl,omitempty"`
	WorkflowID                    string                   `json:"workflowId,omitempty"`
	RunID                         string                   `json:"runId,omitempty"`
	Ref                           string                   `json:"ref,omitempty"`
	WikiName                      string                   `json:"wikiName,omitempty"`
	WikiTitle                     string                   `json:"wikiTitle,omitempty"`
	WikiContent                   string                   `json:"wikiContent,omitempty"`
	WikiMessage                   string                   `json:"wikiMessage,omitempty"`
	ExpectedLastCommitSHA         string                   `json:"expectedLastCommitSha,omitempty"`
	ReleaseID                     string                   `json:"releaseId,omitempty"`
	TagName                       string                   `json:"tagName,omitempty"`
	TargetCommitish               string                   `json:"targetCommitish,omitempty"`
	ReleaseTitle                  string                   `json:"releaseTitle,omitempty"`
	ReleaseBody                   string                   `json:"releaseBody,omitempty"`
	Draft                         *bool                    `json:"draft,omitempty"`
	Prerelease                    *bool                    `json:"prerelease,omitempty"`
	RepoDescription               *string                  `json:"repoDescription,omitempty"`
	RepoDefaultBranch             string                   `json:"repoDefaultBranch,omitempty"`
	RepoPrivate                   *bool                    `json:"repoPrivate,omitempty"`
	HasWiki                       *bool                    `json:"hasWiki,omitempty"`
	HasIssues                     *bool                    `json:"hasIssues,omitempty"`
	HasPullRequests               *bool                    `json:"hasPullRequests,omitempty"`
	HasActions                    *bool                    `json:"hasActions,omitempty"`
	HasReleases                   *bool                    `json:"hasReleases,omitempty"`
	AllowMergeCommits             *bool                    `json:"allowMergeCommits,omitempty"`
	AllowRebase                   *bool                    `json:"allowRebase,omitempty"`
	AllowRebaseExplicit           *bool                    `json:"allowRebaseExplicit,omitempty"`
	AllowSquashMerge              *bool                    `json:"allowSquashMerge,omitempty"`
	DefaultDeleteBranchAfterMerge *bool                    `json:"defaultDeleteBranchAfterMerge,omitempty"`
	Collaborator                  string                   `json:"collaborator,omitempty"`
	CollaboratorPermission        string                   `json:"collaboratorPermission,omitempty"`
	CollaboratorAction            string                   `json:"collaboratorAction,omitempty"`
	RuleAction                    string                   `json:"ruleAction,omitempty"`
	RuleName                      string                   `json:"ruleName,omitempty"`
	EnablePush                    *bool                    `json:"enablePush,omitempty"`
	RequiredApprovals             *int                     `json:"requiredApprovals,omitempty"`
	DismissStaleApprovals         *bool                    `json:"dismissStaleApprovals,omitempty"`
	EnableStatusCheck             *bool                    `json:"enableStatusCheck,omitempty"`
	BlockOnOutdatedBranch         *bool                    `json:"blockOnOutdatedBranch,omitempty"`
	HookID                        string                   `json:"hookId,omitempty"`
	HookURL                       string                   `json:"hookUrl,omitempty"`
	HookEvents                    []string                 `json:"hookEvents,omitempty"`
	HookActive                    *bool                    `json:"hookActive,omitempty"`
	KeyID                         string                   `json:"keyId,omitempty"`
	KeyTitle                      string                   `json:"keyTitle,omitempty"`
	KeyPublic                     string                   `json:"keyPublic,omitempty"`
	KeyReadOnly                   *bool                    `json:"keyReadOnly,omitempty"`
}

type GiteaRepoPermissions struct {
	Admin bool `json:"admin"`
	Push  bool `json:"push"`
	Pull  bool `json:"pull"`
}

type GiteaReviewItem struct {
	ID            string `json:"id"`
	User          string `json:"user"`
	State         string `json:"state"`
	Body          string `json:"body"`
	CommitID      string `json:"commitId"`
	Stale         bool   `json:"stale"`
	Official      bool   `json:"official"`
	Dismissed     bool   `json:"dismissed"`
	CommentsCount int    `json:"commentsCount"`
	SubmittedAt   string `json:"submittedAt"`
	Own           bool   `json:"own"`
}

type GiteaReviewCommentItem struct {
	ID               string `json:"id"`
	ReviewID         string `json:"reviewId"`
	User             string `json:"user"`
	Resolver         string `json:"resolver"`
	Body             string `json:"body"`
	Path             string `json:"path"`
	CommitID         string `json:"commitId"`
	OriginalCommitID string `json:"originalCommitId"`
	DiffHunk         string `json:"diffHunk"`
	Line             int    `json:"line"`
	OldLine          int    `json:"oldLine"`
	CreatedAt        string `json:"createdAt"`
	Resolved         bool   `json:"resolved"`
}

type GiteaPullDetailSummary struct {
	Number           string   `json:"number"`
	Title            string   `json:"title"`
	Body             string   `json:"body"`
	State            string   `json:"state"`
	Draft            bool     `json:"draft"`
	Author           string   `json:"author"`
	Head             string   `json:"head"`
	Base             string   `json:"base"`
	HeadRef          string   `json:"headRef"`
	BaseRef          string   `json:"baseRef"`
	MergeBase        string   `json:"mergeBase"`
	Mergeable        bool     `json:"mergeable"`
	Merged           bool     `json:"merged"`
	MergedCommitSHA  string   `json:"mergedCommitSha"`
	ConflictedFiles  []string `json:"conflictedFiles"`
	AutoMergeMethod  string   `json:"autoMergeMethod"`
	AutoMergeTitle   string   `json:"autoMergeTitle"`
	AutoMergeMessage string   `json:"autoMergeMessage"`
	CIState          string   `json:"ciState"`
	Additions        int      `json:"additions"`
	Deletions        int      `json:"deletions"`
	ChangedFiles     int      `json:"changedFiles"`
	UpdatedAt        string   `json:"updatedAt"`
}

type GiteaPullFileItem struct {
	Filename  string `json:"filename"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

type GiteaPullBundle struct {
	PR            GiteaPullDetailSummary   `json:"pr"`
	Diff          string                   `json:"diff"`
	DiffTruncated bool                     `json:"diffTruncated"`
	Files         []GiteaPullFileItem      `json:"files"`
	Reviews       []GiteaReviewItem        `json:"reviews"`
	Comments      []GiteaReviewCommentItem `json:"comments"`
	Permissions   GiteaRepoPermissions     `json:"permissions"`
	CanSelfReview bool                     `json:"canSelfReview"`
}

type GiteaActionWorkflowItem struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	State string `json:"state"`
}

type GiteaActionRunItem struct {
	ID           string `json:"id"`
	RunNumber    int    `json:"runNumber"`
	RunAttempt   int    `json:"runAttempt"`
	DisplayTitle string `json:"displayTitle"`
	Path         string `json:"path"`
	Event        string `json:"event"`
	Status       string `json:"status"`
	Conclusion   string `json:"conclusion"`
	HeadBranch   string `json:"headBranch"`
	HeadSHA      string `json:"headSha"`
	Actor        string `json:"actor"`
	CreatedAt    string `json:"createdAt"`
	UpdatedAt    string `json:"updatedAt"`
}

type GiteaActionStepItem struct {
	Number     int    `json:"number"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

type GiteaActionJobItem struct {
	ID         string                `json:"id"`
	RunID      string                `json:"runId"`
	RunAttempt int                   `json:"runAttempt"`
	Name       string                `json:"name"`
	Status     string                `json:"status"`
	Conclusion string                `json:"conclusion"`
	RunnerName string                `json:"runnerName"`
	Steps      []GiteaActionStepItem `json:"steps"`
}

type GiteaActionsOverview struct {
	Workflows       []GiteaActionWorkflowItem `json:"workflows"`
	Runs            []GiteaActionRunItem      `json:"runs"`
	Jobs            []GiteaActionJobItem      `json:"jobs"`
	SelectedRunID   string                    `json:"selectedRunId"`
	SelectedAttempt int                       `json:"selectedAttempt"`
	Permissions     GiteaRepoPermissions      `json:"permissions"`
}

type GiteaActionsJobLogChunk struct {
	RunID      string `json:"runId"`
	RunAttempt int    `json:"runAttempt"`
	JobID      string `json:"jobId"`
	Offset     int    `json:"offset"`
	NextOffset int    `json:"nextOffset"`
	TotalBytes int    `json:"totalBytes"`
	EOF        bool   `json:"eof"`
	Text       string `json:"text"`
}

type GiteaWikiMeta struct {
	Title             string `json:"title"`
	SubURL            string `json:"subUrl"`
	LastCommitSHA     string `json:"lastCommitSha"`
	LastCommitMessage string `json:"lastCommitMessage"`
}

type GiteaWikiPage struct {
	Title         string `json:"title"`
	SubURL        string `json:"subUrl"`
	Content       string `json:"content"`
	LastCommitSHA string `json:"lastCommitSha"`
	CommitCount   int    `json:"commitCount"`
}

type GiteaReleaseAsset struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Size          int    `json:"size"`
	DownloadCount int    `json:"downloadCount"`
}

type GiteaReleaseItem struct {
	ID              string              `json:"id"`
	TagName         string              `json:"tagName"`
	TargetCommitish string              `json:"targetCommitish"`
	Name            string              `json:"name"`
	Body            string              `json:"body"`
	Draft           bool                `json:"draft"`
	Prerelease      bool                `json:"prerelease"`
	PublishedAt     string              `json:"publishedAt"`
	Author          string              `json:"author"`
	Assets          []GiteaReleaseAsset `json:"assets"`
}

type GiteaCollaboratorSetting struct {
	Login      string `json:"login"`
	Permission string `json:"permission"`
}

type GiteaBranchProtectionSetting struct {
	RuleName              string `json:"ruleName"`
	EnablePush            bool   `json:"enablePush"`
	RequiredApprovals     int    `json:"requiredApprovals"`
	DismissStaleApprovals bool   `json:"dismissStaleApprovals"`
	EnableStatusCheck     bool   `json:"enableStatusCheck"`
	BlockOnOutdatedBranch bool   `json:"blockOnOutdatedBranch"`
}

type GiteaTagProtectionSetting struct {
	ID          string `json:"id"`
	NamePattern string `json:"namePattern"`
}

type GiteaHookSetting struct {
	ID     string   `json:"id"`
	Type   string   `json:"type"`
	URL    string   `json:"url"`
	Events []string `json:"events"`
	Active bool     `json:"active"`
}

type GiteaDeployKeySetting struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Fingerprint string `json:"fingerprint"`
	ReadOnly    bool   `json:"readOnly"`
}

type GiteaRepoSettingsData struct {
	Permissions                   GiteaRepoPermissions           `json:"permissions"`
	Description                   string                         `json:"description"`
	DefaultBranch                 string                         `json:"defaultBranch"`
	IsPrivate                     bool                           `json:"isPrivate"`
	HasWiki                       bool                           `json:"hasWiki"`
	HasIssues                     bool                           `json:"hasIssues"`
	HasPullRequests               bool                           `json:"hasPullRequests"`
	HasActions                    bool                           `json:"hasActions"`
	HasReleases                   bool                           `json:"hasReleases"`
	AllowMergeCommits             bool                           `json:"allowMergeCommits"`
	AllowRebase                   bool                           `json:"allowRebase"`
	AllowRebaseExplicit           bool                           `json:"allowRebaseExplicit"`
	AllowSquashMerge              bool                           `json:"allowSquashMerge"`
	DefaultDeleteBranchAfterMerge bool                           `json:"defaultDeleteBranchAfterMerge"`
	Collaborators                 []GiteaCollaboratorSetting     `json:"collaborators"`
	BranchProtections             []GiteaBranchProtectionSetting `json:"branchProtections"`
	TagProtections                []GiteaTagProtectionSetting    `json:"tagProtections"`
	Hooks                         []GiteaHookSetting             `json:"hooks"`
	DeployKeys                    []GiteaDeployKeySetting        `json:"deployKeys"`
}

type GiteaInspectResponse struct {
	RepositoryPrivate *bool                    `json:"repositoryPrivate,omitempty"`
	Provider          string                   `json:"provider"`
	Host              string                   `json:"host"`
	Repo              string                   `json:"repo"`
	Repository        string                   `json:"repository"`
	User              string                   `json:"user"`
	Account           string                   `json:"account"`
	At                string                   `json:"at"`
	Error             string                   `json:"error"`
	FeatureDisabled   bool                     `json:"featureDisabled"`
	PullBundle        *GiteaPullBundle         `json:"pullBundle"`
	ActionsOverview   *GiteaActionsOverview    `json:"actionsOverview"`
	JobLog            *GiteaActionsJobLogChunk `json:"jobLog"`
	WikiPages         []GiteaWikiMeta          `json:"wikiPages"`
	WikiPage          *GiteaWikiPage           `json:"wikiPage"`
	Releases          []GiteaReleaseItem       `json:"releases"`
	Settings          *GiteaRepoSettingsData   `json:"settings"`
}

type GiteaMutateResponse struct {
	Provider           string `json:"provider"`
	Host               string `json:"host"`
	Repo               string `json:"repo"`
	Repository         string `json:"repository"`
	User               string `json:"user"`
	Account            string `json:"account"`
	At                 string `json:"at"`
	Error              string `json:"error"`
	Detail             string `json:"detail"`
	FeatureDisabled    bool   `json:"featureDisabled"`
	OK                 bool   `json:"ok"`
	ReviewID           string `json:"reviewId"`
	CommentID          string `json:"commentId"`
	Merged             bool   `json:"merged"`
	AutoMergeScheduled bool   `json:"autoMergeScheduled"`
	Head               string `json:"head"`
	Base               string `json:"base"`
	WikiLastCommitSHA  string `json:"wikiLastCommitSha"`
	ReleaseID          string `json:"releaseId"`
	RunID              string `json:"runId"`
}

func (c *Client) InspectGitea(ctx context.Context, q GiteaInspectQuery) (GiteaInspectResponse, error) {
	var result GiteaInspectResponse
	err := c.do(ctx, http.MethodPost, "/api/collab/gitea/inspect", q, &result)
	return result, err
}

func (c *Client) MutateGitea(ctx context.Context, q GiteaMutateQuery) (GiteaMutateResponse, error) {
	var result GiteaMutateResponse
	err := c.do(ctx, http.MethodPost, "/api/collab/gitea/mutate", q, &result)
	return result, err
}

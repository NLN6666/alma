package app

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

const (
	nativeDiffPageLines = 80
	nativeLogPageLines  = 100
	nativeLogChunkBytes = 64 * 1024
)

var giteaSurfaceErrors = map[string]string{
	"missing":       "未找到 Gitea CLI（gt）。请安装 gt 并登录当前实例。",
	"unsupported":   "当前 Gitea CLI 版本不支持该接口。",
	"login":         "当前实例没有可用的 gt 登录，请先执行 gt auth login。",
	"account":       "CLI 登录账号与协作核对身份不一致，操作已拦截。",
	"repository":    "远端仓库 ID、实例或名称与项目绑定不符，操作已拦截。",
	"changed":       "PR 提交或对象已更新（head/base 已变化），请刷新核对后再提交。",
	"conflict":      "存在冲突（代码合并冲突或 Wiki 提交已变化），请刷新并处理冲突。",
	"self_review":   "不能批准或驳回自己提交的 PR。",
	"unprocessable": "Gitea 拒绝了该操作（请检查必填项或仓库分支保护策略）。",
	"not_allowed":   "当前 PR 状态或仓库策略不允许此合并/修改操作。",
	"denied":        "无权执行此操作（可能需要管理员权限）。",
	"limit":         "Gitea 已限制请求频率，请稍后重试。",
	"disabled":      "此能力已通过环境变量禁用（ALMA_DISABLE_GITEA_REVIEW / ALMA_DISABLE_GITEA_ACTIONS）。",
	"cancelled":     "请求已取消。",
	"invalid":       "请求参数或 Gitea 响应格式无效。",
	"offline":       "无法连接本机 Alma 服务或 Gitea。",
	"large":         "响应超出大小上限。",
}

type nativeDiffLine struct {
	text      string
	kind      string // meta | hunk | add | del | ctx
	file      string
	oldLine   int
	newLine   int
	truncated bool
}

type nativeParsedDiff struct {
	lines       []nativeDiffLine
	files       []string
	fileOffsets map[string]int
}

var nativeHunkRe = regexp.MustCompile(`^@@ -([0-9]+)(?:,[0-9]+)? \+([0-9]+)(?:,[0-9]+)? @@`)

func parseNativePRDiff(raw string) nativeParsedDiff {
	out := nativeParsedDiff{fileOffsets: map[string]int{}}
	if raw == "" {
		return out
	}
	rawLines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	out.lines = make([]nativeDiffLine, 0, len(rawLines))
	var curFile string
	oldNo, newNo := 0, 0
	for _, line := range rawLines {
		if strings.HasPrefix(line, "diff --git ") {
			parts := strings.Split(strings.TrimPrefix(line, "diff --git "), " ")
			if len(parts) >= 2 {
				curFile = strings.TrimPrefix(parts[1], "b/")
			} else {
				curFile = strings.TrimPrefix(line, "diff --git ")
			}
			if _, ok := out.fileOffsets[curFile]; !ok {
				out.fileOffsets[curFile] = len(out.lines)
				out.files = append(out.files, curFile)
			}
			disp, trunc := truncateCodeLineDisplay(artDiffTabs(line), maxCodeDisplayLineRunes)
			out.lines = append(out.lines, nativeDiffLine{text: disp, kind: "meta", file: curFile, truncated: trunc})
			continue
		}
		if strings.HasPrefix(line, "+++ b/") {
			curFile = strings.TrimPrefix(line, "+++ b/")
			if _, ok := out.fileOffsets[curFile]; !ok {
				out.fileOffsets[curFile] = len(out.lines)
				out.files = append(out.files, curFile)
			}
		}
		if m := nativeHunkRe.FindStringSubmatch(line); m != nil {
			oldNo, _ = strconv.Atoi(m[1])
			newNo, _ = strconv.Atoi(m[2])
			disp, trunc := truncateCodeLineDisplay(artDiffTabs(line), maxCodeDisplayLineRunes)
			out.lines = append(out.lines, nativeDiffLine{text: disp, kind: "hunk", file: curFile, oldLine: oldNo, newLine: newNo, truncated: trunc})
			continue
		}
		kind := "meta"
		lnOld, lnNew := 0, 0
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			kind = "add"
			lnNew = newNo
			newNo++
		} else if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---") {
			kind = "del"
			lnOld = oldNo
			oldNo++
		} else if strings.HasPrefix(line, " ") {
			kind = "ctx"
			lnOld = oldNo
			lnNew = newNo
			oldNo++
			newNo++
		}
		disp, trunc := truncateCodeLineDisplay(artDiffTabs(line), maxCodeDisplayLineRunes)
		out.lines = append(out.lines, nativeDiffLine{
			text:      disp,
			kind:      kind,
			file:      curFile,
			oldLine:   lnOld,
			newLine:   lnNew,
			truncated: trunc,
		})
	}
	return out
}

func nativeActionsStreamKey(host, repo, repoID, account, runID string, attempt int, jobID string) string {
	return fmt.Sprintf("%s|%s|%s|%s|run:%s|attempt:%d|job:%s", host, repo, repoID, account, runID, attempt, jobID)
}

type giteaDraftComment struct {
	Path    string
	Body    string
	OldLine int
	NewLine int
}

type giteaConflictWorktreeState struct {
	dir        string
	files      []string
	selected   string
	content    string
	commitMsg  string
	remote     string
	branch     string
	committed  string
	pushed     bool
	notice     string
	errText    string
	busy       bool
}

type giteaActionsState struct {
	overview        *api.GiteaActionsOverview
	selectedRunID   string
	selectedAttempt int
	selectedJobID   string
	activeStreamKey string
	logLines        []string
	logPartialTail  string
	logOffsetBytes  int
	logTotalBytes   int
	logEOF          bool
	logLineOffset   int
	logStreaming    bool
	dispatchWF      string
	dispatchRef     string
	streamCancel    context.CancelFunc
	streamGen       uint64
}

type giteaWikiState struct {
	pages         []api.GiteaWikiMeta
	selectedName  string
	title         string
	content       string
	message       string
	lastCommitSHA string
	commitCount   int
	creating      bool
	conflict      bool
	confirmDelete bool
}

type giteaReleasesState struct {
	items           []api.GiteaReleaseItem
	editingID       string
	tagName         string
	target          string
	title           string
	body            string
	draft           bool
	prerelease      bool
	confirmDeleteID string
}

type giteaRepoSettingsState struct {
	data             *api.GiteaRepoSettingsData
	tab              string // general | collaborators | branches | tags | hooks | keys
	desc             string
	defaultBranch    string
	isPrivate        bool
	hasWiki          bool
	hasIssues        bool
	hasPullRequests  bool
	hasActions       bool
	hasReleases      bool
	allowMerge       bool
	allowRebase      bool
	allowRebaseExpl  bool
	allowSquash      bool
	defaultDelBranch bool
	collabUser       string
	collabPerm       string
	bpRuleName       string
	bpReqApprovals   string
	bpEnablePush     bool
	bpDismissStale   bool
	bpStatusCheck    bool
	bpBlockOutdated  bool
	tpPattern        string
	hookURL          string
	hookEvents       string
	hookActive       bool
	keyTitle         string
	keyPublic        string
	keyReadOnly      bool
}

type giteaNativeSurface struct {
	mode      string // pr_review | actions | wiki | releases | settings
	busy      bool
	notice    string
	errText   string
	reqCancel context.CancelFunc
	reqGen    uint64

	// PR deep review state
	prNumber        string
	pinnedHead      string
	pinnedBase      string
	bundle          *api.GiteaPullBundle
	parsedDiff      nativeParsedDiff
	selectedFile    string
	diffOffset      int
	tab             string // diff | reviews | merge
	commitFilter    string
	showAllComments bool
	inlineFile      string
	inlineOldLine   int
	inlineNewLine   int
	inlineBody      string
	draftComments   []giteaDraftComment
	draftEvent      string // COMMENT | APPROVED | REQUEST_CHANGES
	draftBody       string
	replyToID       string
	replyBody       string
	mergeStyle      string
	mergeTitle      string
	mergeMessage    string
	deleteBranch    bool
	autoMerge       bool
	conflictWS      giteaConflictWorktreeState

	// Sub-surfaces
	actions  giteaActionsState
	wiki     giteaWikiState
	releases giteaReleasesState
	settings giteaRepoSettingsState
}

func (s *giteaNativeSurface) cancelAll() {
	s.reqGen++
	if s.reqCancel != nil {
		s.reqCancel()
		s.reqCancel = nil
	}
	s.actions.stopStream()
}

func (ac *giteaActionsState) stopStream() {
	ac.streamGen++
	if ac.streamCancel != nil {
		ac.streamCancel()
		ac.streamCancel = nil
	}
	ac.logStreaming = false
	ac.activeStreamKey = ""
}

func (ac *giteaActionsState) resetLog() {
	ac.stopStream()
	ac.logLines = nil
	ac.logPartialTail = ""
	ac.logOffsetBytes = 0
	ac.logTotalBytes = 0
	ac.logEOF = false
	ac.logLineOffset = 0
}

func (ac *giteaActionsState) appendChunk(ch api.GiteaActionsJobLogChunk) {
	ac.logOffsetBytes = ch.NextOffset
	ac.logTotalBytes = ch.TotalBytes
	ac.logEOF = ch.EOF
	if ch.Text == "" {
		return
	}
	combined := ac.logPartialTail + strings.ReplaceAll(ch.Text, "\r\n", "\n")
	parts := strings.Split(combined, "\n")
	if ch.EOF {
		ac.logPartialTail = ""
		if len(parts) > 0 && parts[len(parts)-1] == "" {
			parts = parts[:len(parts)-1]
		}
	} else {
		ac.logPartialTail = parts[len(parts)-1]
		parts = parts[:len(parts)-1]
	}
	for _, line := range parts {
		disp, _ := truncateCodeLineDisplay(artDiffTabs(line), maxCodeDisplayLineRunes)
		ac.logLines = append(ac.logLines, disp)
	}
}

func (b *codeBrowser) closeNativeSurface() {
	if ns := b.nativeSurface; ns != nil {
		ns.cancelAll()
		b.nativeSurface = nil
	}
}

func shortHash(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	if sha == "" {
		return "-"
	}
	return sha
}

func (a *App) collabInspectGiteaFn() func(context.Context, api.GiteaInspectQuery) (api.GiteaInspectResponse, error) {
	if a.collab.native.inspectGitea != nil {
		return a.collab.native.inspectGitea
	}
	return func(ctx context.Context, q api.GiteaInspectQuery) (api.GiteaInspectResponse, error) {
		cl := a.client
		if cl == nil {
			return api.GiteaInspectResponse{Error: "offline"}, nil
		}
		return cl.InspectGitea(ctx, q)
	}
}

func (a *App) collabMutateGiteaFn() func(context.Context, api.GiteaMutateQuery) (api.GiteaMutateResponse, error) {
	if a.collab.native.mutateGitea != nil {
		return a.collab.native.mutateGitea
	}
	return func(ctx context.Context, q api.GiteaMutateQuery) (api.GiteaMutateResponse, error) {
		cl := a.client
		if cl == nil {
			return api.GiteaMutateResponse{Error: "offline"}, nil
		}
		return cl.MutateGitea(ctx, q)
	}
}

func (a *App) giteaScopeForFlow(f *linkFlow) (host, repo, repoID, user, account string, ok bool) {
	b, s := f.code, &a.collab
	if b == nil || b.github != nil || b.user == "" || b.account == "" || f.target.URL == "" || f.target.Repository == "" {
		return "", "", "", "", "", false
	}
	host = strings.TrimSuffix(s.gitea, "/")
	repo = strings.TrimSuffix(strings.TrimPrefix(f.target.URL, s.gitea), "/")
	if host == "" || repo == "" {
		return "", "", "", "", "", false
	}
	return host, repo, f.target.Repository, b.user, b.account, true
}

func (a *App) giteaVerifyEcho(f *linkFlow, provider, host, repo, repoID, user, account string) bool {
	wantHost, wantRepo, wantRepoID, wantUser, wantAccount, ok := a.giteaScopeForFlow(f)
	if !ok {
		return false
	}
	return (provider == "" || provider == "gitea") &&
		(host == "" || host == wantHost) &&
		(repo == "" || repo == wantRepo) &&
		(repoID == "" || repoID == wantRepoID) &&
		(user == "" || strings.EqualFold(user, wantUser)) &&
		(account == "" || account == wantAccount)
}

func (a *App) collabOpenNativeGiteaSurface(f *linkFlow, mode string) {
	b := f.code
	if b == nil || b.github != nil {
		return
	}
	b.closeNativeSurface()
	ns := &giteaNativeSurface{
		mode:       mode,
		tab:        "diff",
		draftEvent: "COMMENT",
		mergeStyle: "merge",
		settings: giteaRepoSettingsState{
			tab:        "general",
			collabPerm: "write",
			hookEvents: "push,pull_request",
			hookActive: true,
			keyReadOnly: true,
		},
	}
	if mode == "pr_review" {
		ns.prNumber = b.here.number
		ns.pinnedHead = b.page.Head
		ns.pinnedBase = b.page.Base
		if key := a.linkKey(); key != "" {
			if book, err := readLinks(key); err == nil {
				for root, binding := range book.Roots {
					if binding.Project == f.target.Project {
						ns.conflictWS.dir = root
						if binding.Remote != "" {
							ns.conflictWS.remote = binding.Remote
						}
						break
					}
				}
			}
		}
		ns.conflictWS.branch = b.page.Head
		if ns.conflictWS.remote == "" {
			ns.conflictWS.remote = "origin"
		}
	}
	b.nativeSurface = ns
	if mode == "pr_review" && os.Getenv("ALMA_DISABLE_GITEA_REVIEW") == "1" {
		ns.errText = giteaSurfaceErrors["disabled"]
		return
	}
	if mode == "actions" && os.Getenv("ALMA_DISABLE_GITEA_ACTIONS") == "1" {
		ns.errText = giteaSurfaceErrors["disabled"]
		return
	}
	switch mode {
	case "pr_review":
		a.giteaLoadPRBundle(f, ns, false)
	case "actions":
		a.giteaLoadActionsOverview(f, ns, "", 0)
	case "wiki":
		a.giteaLoadWikiList(f, ns)
	case "releases":
		a.giteaLoadReleases(f, ns)
	case "settings":
		a.giteaLoadSettings(f, ns)
	}
}

func (a *App) giteaRunInspect(f *linkFlow, ns *giteaNativeSurface, q api.GiteaInspectQuery, onOK func(api.GiteaInspectResponse)) {
	host, repo, repoID, user, account, ok := a.giteaScopeForFlow(f)
	if !ok {
		ns.errText = giteaSurfaceErrors["account"]
		return
	}
	if ns.reqCancel != nil {
		ns.reqCancel()
	}
	ns.reqGen++
	reqGen := ns.reqGen
	nativeGen := a.collab.native.gen
	epoch := a.collab.links.selection.Epoch
	q.Host, q.Repo, q.Repository, q.User, q.Account = host, repo, repoID, user, account
	ns.busy = true
	ns.errText = ""
	inspect := a.collabInspectGiteaFn()
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 25*time.Second)
	ns.reqCancel = cancel
	b := f.code
	go func() {
		defer cancel()
		resp, err := inspect(ctx, q)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			resp = api.GiteaInspectResponse{Error: "offline"}
		}
		a.update(func() {
			if a.collab.native.gen != nativeGen || a.collab.links.selection.Epoch != epoch ||
				!a.linkActive(f) || f.code != b || b.nativeSurface != ns || ns.reqGen != reqGen ||
				a.collab.native.ws.preview.client != nil {
				return
			}
			ns.busy = false
			if resp.Error != "" {
				if msg, ok := giteaSurfaceErrors[resp.Error]; ok {
					ns.errText = msg
				} else {
					ns.errText = giteaSurfaceErrors["invalid"]
				}
				return
			}
			if !a.giteaVerifyEcho(f, resp.Provider, resp.Host, resp.Repo, resp.Repository, resp.User, resp.Account) {
				ns.errText = giteaSurfaceErrors["repository"]
				return
			}
			onOK(resp)
		})
	}()
}

func (a *App) giteaRunMutate(f *linkFlow, ns *giteaNativeSurface, q api.GiteaMutateQuery, onOK func(api.GiteaMutateResponse)) {
	host, repo, repoID, user, account, ok := a.giteaScopeForFlow(f)
	if !ok {
		ns.errText = giteaSurfaceErrors["account"]
		return
	}
	if ns.reqCancel != nil {
		ns.reqCancel()
	}
	ns.reqGen++
	reqGen := ns.reqGen
	nativeGen := a.collab.native.gen
	epoch := a.collab.links.selection.Epoch
	q.Host, q.Repo, q.Repository, q.User, q.Account = host, repo, repoID, user, account
	ns.busy = true
	ns.errText = ""
	ns.notice = ""
	mutate := a.collabMutateGiteaFn()
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 25*time.Second)
	ns.reqCancel = cancel
	b := f.code
	go func() {
		defer cancel()
		resp, err := mutate(ctx, q)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			resp = api.GiteaMutateResponse{Error: "offline"}
		}
		a.update(func() {
			if a.collab.native.gen != nativeGen || a.collab.links.selection.Epoch != epoch ||
				!a.linkActive(f) || f.code != b || b.nativeSurface != ns || ns.reqGen != reqGen ||
				a.collab.native.ws.preview.client != nil {
				return
			}
			ns.busy = false
			if resp.Error != "" {
				if resp.Error == "conflict" && ns.mode == "wiki" {
					ns.wiki.conflict = true
				}
				if msg, ok := giteaSurfaceErrors[resp.Error]; ok {
					ns.errText = msg
				} else {
					ns.errText = giteaSurfaceErrors["invalid"]
				}
				return
			}
			if !a.giteaVerifyEcho(f, resp.Provider, resp.Host, resp.Repo, resp.Repository, resp.User, resp.Account) {
				ns.errText = giteaSurfaceErrors["repository"]
				return
			}
			onOK(resp)
		})
	}()
}

func (a *App) giteaLoadPRBundle(f *linkFlow, ns *giteaNativeSurface, repin bool) {
	q := api.GiteaInspectQuery{Op: "pr_bundle", Number: ns.prNumber}
	if !repin && ns.pinnedHead != "" {
		q.Head = ns.pinnedHead
		q.Base = ns.pinnedBase
	}
	a.giteaRunInspect(f, ns, q, func(resp api.GiteaInspectResponse) {
		if resp.PullBundle == nil {
			ns.errText = giteaSurfaceErrors["invalid"]
			return
		}
		ns.bundle = resp.PullBundle
		ns.pinnedHead = resp.PullBundle.PR.Head
		ns.pinnedBase = resp.PullBundle.PR.Base
		ns.parsedDiff = parseNativePRDiff(resp.PullBundle.Diff)
		if ns.selectedFile == "" && len(ns.parsedDiff.files) > 0 {
			ns.selectedFile = ns.parsedDiff.files[0]
		}
		if ns.conflictWS.branch == "" || repin {
			ns.conflictWS.branch = resp.PullBundle.PR.HeadRef
		}
		if ns.mergeTitle == "" {
			ns.mergeTitle = fmt.Sprintf("%s (#%s)", resp.PullBundle.PR.Title, resp.PullBundle.PR.Number)
		}
		if ns.bundle != nil && len(ns.bundle.PR.ConflictedFiles) > 0 && ns.conflictWS.dir != "" {
			a.giteaRefreshConflictWorktree(f, ns)
		}
	})
}

func (a *App) giteaRefreshConflictWorktree(f *linkFlow, ns *giteaNativeSurface) {
	dir := strings.TrimSpace(ns.conflictWS.dir)
	if dir == "" {
		ns.conflictWS.errText = "当前未关联本地工作树目录"
		return
	}
	ns.conflictWS.busy = true
	ns.conflictWS.errText = ""
	ns.conflictWS.notice = ""
	b := f.code
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 15*time.Second)
	go func() {
		defer cancel()
		files, err := listWorktreeConflictFiles(ctx, dir)
		a.update(func() {
			if !a.linkActive(f) || f.code != b || b.nativeSurface != ns {
				return
			}
			ns.conflictWS.busy = false
			if err != nil {
				ns.conflictWS.errText = err.Error()
				return
			}
			ns.conflictWS.files = files
			if len(files) == 0 {
				ns.conflictWS.selected = ""
				ns.conflictWS.content = ""
				ns.conflictWS.notice = "本地工作树无未解决冲突文件"
				return
			}
			pick := ns.conflictWS.selected
			if pick == "" {
				pick = files[0]
			}
			a.giteaOpenConflictFile(f, ns, pick)
		})
	}()
}

func (a *App) giteaOpenConflictFile(f *linkFlow, ns *giteaNativeSurface, rel string) {
	content, err := readWorktreeConflictFile(strings.TrimSpace(ns.conflictWS.dir), rel)
	if err != nil {
		ns.conflictWS.errText = err.Error()
		return
	}
	ns.conflictWS.selected = rel
	ns.conflictWS.content = content
	ns.conflictWS.errText = ""
}

func (a *App) giteaLoadActionsOverview(f *linkFlow, ns *giteaNativeSurface, runID string, attempt int) {
	ns.actions.resetLog()
	q := api.GiteaInspectQuery{Op: "actions_overview", Page: 1, RunID: runID, RunAttempt: attempt}
	a.giteaRunInspect(f, ns, q, func(resp api.GiteaInspectResponse) {
		if resp.ActionsOverview == nil {
			ns.errText = giteaSurfaceErrors["invalid"]
			return
		}
		ns.actions.overview = resp.ActionsOverview
		ns.actions.selectedRunID = resp.ActionsOverview.SelectedRunID
		ns.actions.selectedAttempt = resp.ActionsOverview.SelectedAttempt
		if ns.actions.dispatchWF == "" && len(resp.ActionsOverview.Workflows) > 0 {
			ns.actions.dispatchWF = resp.ActionsOverview.Workflows[0].ID
		}
		if ns.actions.dispatchRef == "" {
			ns.actions.dispatchRef = "main"
		}
		if len(resp.ActionsOverview.Jobs) > 0 {
			j := resp.ActionsOverview.Jobs[0]
			a.giteaStartJobLogStream(f, ns, j.RunID, j.RunAttempt, j.ID)
		}
	})
}

func (a *App) giteaStartJobLogStream(f *linkFlow, ns *giteaNativeSurface, runID string, attempt int, jobID string) {
	host, repo, repoID, user, account, ok := a.giteaScopeForFlow(f)
	if !ok {
		ns.errText = giteaSurfaceErrors["account"]
		return
	}
	ns.actions.resetLog()
	ns.actions.selectedRunID = runID
	ns.actions.selectedAttempt = attempt
	ns.actions.selectedJobID = jobID
	streamKey := nativeActionsStreamKey(host, repo, repoID, account, runID, attempt, jobID)
	ns.actions.activeStreamKey = streamKey
	ns.actions.logStreaming = true
	ns.actions.streamGen++
	streamGen := ns.actions.streamGen
	nativeGen := a.collab.native.gen
	epoch := a.collab.links.selection.Epoch
	ctx, cancel := context.WithCancel(a.collabNativeCtx())
	ns.actions.streamCancel = cancel
	inspect := a.collabInspectGiteaFn()
	b := f.code

	go func() {
		defer cancel()
		offset := 0
		for {
			if ctx.Err() != nil {
				return
			}
			chunkResp, err := inspect(ctx, api.GiteaInspectQuery{
				Host:       host,
				Repo:       repo,
				Repository: repoID,
				User:       user,
				Account:    account,
				Op:         "actions_job_log",
				RunID:      runID,
				RunAttempt: attempt,
				JobID:      jobID,
				Offset:     offset,
				ChunkBytes: nativeLogChunkBytes,
			})
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				chunkResp = api.GiteaInspectResponse{Error: "offline"}
			}
			done := false
			a.update(func() {
				if a.collab.native.gen != nativeGen || a.collab.links.selection.Epoch != epoch ||
					!a.linkActive(f) || f.code != b || b.nativeSurface != ns ||
					ns.actions.streamGen != streamGen || ns.actions.activeStreamKey != streamKey ||
					a.collab.native.ws.preview.client != nil {
					done = true
					return
				}
				if chunkResp.Error != "" {
					ns.actions.logStreaming = false
					if msg, ok := giteaSurfaceErrors[chunkResp.Error]; ok {
						ns.errText = msg
					} else {
						ns.errText = giteaSurfaceErrors["invalid"]
					}
					done = true
					return
				}
				if !a.giteaVerifyEcho(f, chunkResp.Provider, chunkResp.Host, chunkResp.Repo, chunkResp.Repository, chunkResp.User, chunkResp.Account) ||
					chunkResp.JobLog == nil ||
					chunkResp.JobLog.RunID != runID ||
					chunkResp.JobLog.RunAttempt != attempt ||
					chunkResp.JobLog.JobID != jobID {
					ns.actions.logStreaming = false
					ns.errText = giteaSurfaceErrors["changed"]
					done = true
					return
				}
				ns.actions.appendChunk(*chunkResp.JobLog)
				offset = chunkResp.JobLog.NextOffset
				if chunkResp.JobLog.EOF {
					ns.actions.logStreaming = false
					done = true
				}
			})
			if done {
				return
			}
		}
	}()
}

func (a *App) giteaLoadWikiList(f *linkFlow, ns *giteaNativeSurface) {
	a.giteaRunInspect(f, ns, api.GiteaInspectQuery{Op: "wiki_list", Page: 1}, func(resp api.GiteaInspectResponse) {
		ns.wiki.pages = resp.WikiPages
		ns.wiki.conflict = false
		if ns.wiki.selectedName == "" && !ns.wiki.creating && len(resp.WikiPages) > 0 {
			a.giteaLoadWikiPage(f, ns, resp.WikiPages[0].Title)
		}
	})
}

func (a *App) giteaLoadWikiPage(f *linkFlow, ns *giteaNativeSurface, name string) {
	a.giteaRunInspect(f, ns, api.GiteaInspectQuery{Op: "wiki_page", WikiName: name}, func(resp api.GiteaInspectResponse) {
		if resp.WikiPage == nil {
			ns.errText = giteaSurfaceErrors["invalid"]
			return
		}
		ns.wiki.creating = false
		ns.wiki.conflict = false
		ns.wiki.confirmDelete = false
		ns.wiki.selectedName = resp.WikiPage.Title
		ns.wiki.title = resp.WikiPage.Title
		ns.wiki.content = resp.WikiPage.Content
		ns.wiki.lastCommitSHA = resp.WikiPage.LastCommitSHA
		ns.wiki.commitCount = resp.WikiPage.CommitCount
		ns.wiki.message = ""
	})
}

func (a *App) giteaLoadReleases(f *linkFlow, ns *giteaNativeSurface) {
	a.giteaRunInspect(f, ns, api.GiteaInspectQuery{Op: "releases_list", Page: 1}, func(resp api.GiteaInspectResponse) {
		ns.releases.items = resp.Releases
	})
}

func (a *App) giteaLoadSettings(f *linkFlow, ns *giteaNativeSurface) {
	a.giteaRunInspect(f, ns, api.GiteaInspectQuery{Op: "repo_settings"}, func(resp api.GiteaInspectResponse) {
		if resp.Settings == nil {
			ns.errText = giteaSurfaceErrors["invalid"]
			return
		}
		d := resp.Settings
		st := &ns.settings
		st.data = d
		st.desc = d.Description
		st.defaultBranch = d.DefaultBranch
		st.isPrivate = d.IsPrivate
		st.hasWiki = d.HasWiki
		st.hasIssues = d.HasIssues
		st.hasPullRequests = d.HasPullRequests
		st.hasActions = d.HasActions
		st.hasReleases = d.HasReleases
		st.allowMerge = d.AllowMergeCommits
		st.allowRebase = d.AllowRebase
		st.allowRebaseExpl = d.AllowRebaseExplicit
		st.allowSquash = d.AllowSquashMerge
		st.defaultDelBranch = d.DefaultDeleteBranchAfterMerge
	})
}

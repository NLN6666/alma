package app

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

func openP907PRScreen(t *testing.T, a *App, tt interface {
	Frame()
	Click(string) error
}, waitFor func(func() bool) bool, srv *p906MockServer, prNum, head, base string) {
	t.Helper()
	a.collabOpenNativeCode(srv.projID, srv.nodeID, "2", srv.repoURL+"pulls/"+prNum)
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.code != nil && a.collab.links.flow.code.page.Account != ""
	}) {
		t.Fatal("gitea identity failed")
	}
	tt.Frame()
	if err := tt.Click("使用此账号查看"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.code != nil &&
			a.collab.links.flow.code.here.kind == "pull" && a.collab.links.flow.code.page.Head == head
	}) {
		t.Fatalf("gitea PR #%s not loaded", prNum)
	}
	tt.Frame()
	if err := tt.Click("文件树、行评论与评审"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.code != nil &&
			a.collab.links.flow.code.nativeSurface != nil &&
			a.collab.links.flow.code.nativeSurface.bundle != nil &&
			a.collab.links.flow.code.nativeSurface.bundle.PR.Base == base
	}) {
		t.Fatal("native PR review bundle not loaded")
	}
}

func TestCollabP907LongLogAndLargeDiffPerformanceGate(t *testing.T) {
	collabWebViewsCreated.Store(0)
	srv := newP906MockServer(t)
	head := strings.Repeat("a", 40)
	base := strings.Repeat("b", 40)

	// Build >= 3,000-line / 12-file diff with a 25,000-char single line.
	var diffBuf strings.Builder
	var files []api.GiteaPullFileItem
	longDiffLine := "+" + strings.Repeat("X", 25000)
	for fIdx := 0; fIdx < 12; fIdx++ {
		name := fmt.Sprintf("pkg/mod_%02d/file.go", fIdx)
		files = append(files, api.GiteaPullFileItem{Filename: name, Status: "modified", Additions: 250, Deletions: 5})
		fmt.Fprintf(&diffBuf, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1,5 +1,250 @@\n", name, name, name, name)
		for ln := 0; ln < 250; ln++ {
			if fIdx == 0 && ln == 10 {
				diffBuf.WriteString(longDiffLine + "\n")
			} else {
				fmt.Fprintf(&diffBuf, "+line_%02d_%03d := %d\n", fIdx, ln, ln)
			}
		}
	}
	hugeDiff := diffBuf.String()

	// Build >= 460 KiB / 4,500-line Actions log with a 22,000-char single line.
	var logBuf strings.Builder
	for i := 0; i < 4500; i++ {
		if i == 20 {
			logBuf.WriteString("LONG_LOG_" + strings.Repeat("中文A", 7400) + "\n")
		} else {
			fmt.Fprintf(&logBuf, "2026-12-27T04:00:%02dZ [build] step line %04d padding=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n", i%60, i)
		}
	}
	hugeLogBytes := []byte(logBuf.String())
	if len(hugeLogBytes) < 400*1024 {
		t.Fatalf("expected log >= 400 KiB, got %d", len(hugeLogBytes))
	}

	var cancelledStreams atomic.Int64
	gateBlock := make(chan struct{})
	defer close(gateBlock)

	a, tt, waitFor := newP903Harness(t, 2294, 1348)
	a.collab.native.giteaInput = "https://git.test/"
	a.collab.native.panelInput = srv.server.URL
	a.collab.native.clientOpts = collab.ClientOptions{Transport: srv.server.Client().Transport}
	a.collab.native.readCode = func(_ context.Context, q api.CodeQuery) (api.CodePage, error) {
		switch q.Kind {
		case "identity":
			return api.CodePage{Provider: "gitea", Host: "https://git.test", User: "gt-dev", Account: "11"}, nil
		case "pull":
			return api.CodePage{Provider: "gitea", Host: "https://git.test", Repo: "team/demo", Repository: "101", User: "gt-dev", Account: "11", Head: head, Base: base, CI: "success", Text: "# PR #7"}, nil
		default:
			return api.CodePage{Provider: "gitea", Host: "https://git.test", Repo: "team/demo", Repository: "101", User: "gt-dev", Account: "11", Rows: []api.CodeRow{}}, nil
		}
	}
	a.collab.native.inspectGitea = func(ctx context.Context, q api.GiteaInspectQuery) (api.GiteaInspectResponse, error) {
		switch q.Op {
		case "pr_bundle":
			return api.GiteaInspectResponse{
				Provider: "gitea", Host: q.Host, Repo: q.Repo, Repository: q.Repository, User: q.User, Account: q.Account,
				PullBundle: &api.GiteaPullBundle{
					PR: api.GiteaPullDetailSummary{
						Number: "7", Title: "Large diff gate", State: "open", Author: "author",
						Head: head, Base: base, HeadRef: "feat/huge", BaseRef: "main", Mergeable: true, CIState: "success",
						Additions: 3000, Deletions: 60, ChangedFiles: 12,
					},
					Diff: hugeDiff, Files: files, Permissions: api.GiteaRepoPermissions{Push: true, Pull: true},
				},
			}, nil
		case "actions_overview":
			attempt := q.RunAttempt
			if attempt == 0 {
				attempt = 1
			}
			return api.GiteaInspectResponse{
				Provider: "gitea", Host: q.Host, Repo: q.Repo, Repository: q.Repository, User: q.User, Account: q.Account,
				ActionsOverview: &api.GiteaActionsOverview{
					Workflows:       []api.GiteaActionWorkflowItem{{ID: "ci.yml", Name: "CI", Path: ".gitea/workflows/ci.yml", State: "active"}},
					Runs:            []api.GiteaActionRunItem{{ID: "100", RunNumber: 10, RunAttempt: attempt, DisplayTitle: "CI Build", Status: "completed", Conclusion: "success"}},
					Jobs:            []api.GiteaActionJobItem{{ID: "200", RunID: "100", RunAttempt: attempt, Name: "test-job", Status: "completed", Conclusion: "success"}, {ID: "201", RunID: "100", RunAttempt: attempt, Name: "hang-job", Status: "in_progress"}},
					SelectedRunID:   "100",
					SelectedAttempt: attempt,
					Permissions:     api.GiteaRepoPermissions{Push: true, Pull: true},
				},
			}, nil
		case "actions_job_log":
			if q.JobID == "201" {
				<-ctx.Done()
				cancelledStreams.Add(1)
				return api.GiteaInspectResponse{Error: "cancelled"}, ctx.Err()
			}
			end := min(len(hugeLogBytes), q.Offset+q.ChunkBytes)
			if end < len(hugeLogBytes) {
				for end > q.Offset && (hugeLogBytes[end]&0xc0) == 0x80 {
					end--
				}
			}
			return api.GiteaInspectResponse{
				Provider: "gitea", Host: q.Host, Repo: q.Repo, Repository: q.Repository, User: q.User, Account: q.Account,
				JobLog: &api.GiteaActionsJobLogChunk{
					RunID: q.RunID, RunAttempt: q.RunAttempt, JobID: q.JobID,
					Offset: q.Offset, NextOffset: end, TotalBytes: len(hugeLogBytes), EOF: end >= len(hugeLogBytes),
					Text: string(hugeLogBytes[q.Offset:end]),
				},
			}, nil
		}
		return api.GiteaInspectResponse{Error: "invalid"}, nil
	}

	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("connect failed")
	}
	a.collab.native.userName, a.collab.native.password = "u", "p"
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil && a.collab.native.ws.summaryLoaded }) {
		t.Fatal("login failed")
	}

	openP907PRScreen(t, a, tt, waitFor, srv, "7", head, base)
	diffStart := time.Now()
	tt.Frame()
	diffOpen := time.Since(diffStart)
	ns := a.collab.links.flow.code.nativeSurface
	if len(ns.parsedDiff.lines) < 3000 {
		t.Fatalf("expected >= 3000 diff lines, got %d", len(ns.parsedDiff.lines))
	}
	for _, ln := range ns.parsedDiff.lines {
		if utf8.RuneCountInString(ln.text) > maxCodeDisplayLineRunes+32 {
			t.Fatalf("diff line exceeded safe truncation limit: %d runes", utf8.RuneCountInString(ln.text))
		}
	}
	if diffOpen > 50*time.Millisecond {
		t.Fatalf("Gate 1 large diff firstFrame too slow: %v (limit 50ms)", diffOpen)
	}

	// Open Actions & stream >= 460 KiB / 4,500 lines
	if err := tt.Click("返回仓库浏览"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Actions · 运行与日志"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow.code.nativeSurface != nil &&
			a.collab.links.flow.code.nativeSurface.actions.logEOF &&
			len(a.collab.links.flow.code.nativeSurface.actions.logLines) >= 4500
	}) {
		t.Fatal("actions segmented log stream did not finish")
	}
	logStart := time.Now()
	tt.Frame()
	logOpen := time.Since(logStart)
	for _, line := range a.collab.links.flow.code.nativeSurface.actions.logLines {
		if utf8.RuneCountInString(line) > maxCodeDisplayLineRunes+32 {
			t.Fatalf("log line exceeded safe truncation limit: %d runes", utf8.RuneCountInString(line))
		}
	}
	if logOpen > 50*time.Millisecond {
		t.Fatalf("Gate 1 long log firstFrame too slow: %v (limit 50ms)", logOpen)
	}

	// Verify leaving cancels an in-flight segmented stream immediately.
	if err := tt.Click("hang-job · in_progress"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.links.flow.code.nativeSurface.actions.logStreaming }) {
		t.Fatal("expected hang-job stream active")
	}
	if err := tt.Click("返回仓库浏览"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return cancelledStreams.Load() >= 1 }) {
		t.Fatal("leaving Actions view did not cancel in-flight log stream")
	}
	if collabWebViewsCreated.Load() != 0 || srv.htmlHits.Load() != 0 {
		t.Fatalf("webviews=%d htmlHits=%d", collabWebViewsCreated.Load(), srv.htmlHits.Load())
	}
	t.Logf("Gate 1 P9-07 OK: diffBytes=%d diffLines=%d diffFirstFrame=%v logBytes=%d logLines=%d logFirstFrame=%v cancelledStreams=%d",
		len(hugeDiff), len(ns.parsedDiff.lines), diffOpen, len(hugeLogBytes), 4500, logOpen, cancelledStreams.Load())
}

func TestCollabP907TwoIdentityReviewStaleHeadMergeAndP502Surfaces(t *testing.T) {
	collabWebViewsCreated.Store(0)
	srv := newP906MockServer(t)
	head := strings.Repeat("1", 40)
	newHead := strings.Repeat("9", 40)
	base := strings.Repeat("2", 40)

	// Real local bare remote + worktree conflict fixture.
	tmp := t.TempDir()
	bare := filepath.Join(tmp, "origin.git")
	repoDir := filepath.Join(tmp, "work")
	runGit := func(dir string, args ...string) {
		cmd := exec.Command("git", args...)
		if dir != "" {
			cmd.Dir = dir
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	runGit("", "init", "--bare", "-q", bare)
	runGit("", "clone", "-q", bare, repoDir)
	runGit(repoDir, "config", "user.name", "Author")
	runGit(repoDir, "config", "user.email", "author@example.invalid")
	runGit(repoDir, "checkout", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "clash.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repoDir, "add", "clash.txt")
	runGit(repoDir, "commit", "-qm", "base")
	runGit(repoDir, "push", "-q", "-u", "origin", "main")
	runGit(repoDir, "checkout", "-q", "-b", "feat/clash")
	_ = os.WriteFile(filepath.Join(repoDir, "clash.txt"), []byte("feature side\n"), 0o644)
	runGit(repoDir, "commit", "-qam", "feat change")
	runGit(repoDir, "checkout", "-q", "main")
	_ = os.WriteFile(filepath.Join(repoDir, "clash.txt"), []byte("main side\n"), 0o644)
	runGit(repoDir, "commit", "-qam", "main change")
	runGit(repoDir, "checkout", "-q", "feat/clash")
	// Trigger expected conflict state.
	_ = exec.Command("git", "-C", repoDir, "merge", "main").Run()

	var mu sync.Mutex
	curUser := "reviewer"
	curAccount := "22"
	isAdmin := false
	prHead := head
	prMerged := false
	reviews := []api.GiteaReviewItem{}
	comments := []api.GiteaReviewCommentItem{}
	wikiPages := map[string]api.GiteaWikiPage{
		"Home": {Title: "Home", SubURL: "Home", Content: "# Initial", LastCommitSHA: strings.Repeat("c", 40), CommitCount: 1},
	}
	releases := []api.GiteaReleaseItem{}
	settings := api.GiteaRepoSettingsData{
		Permissions:   api.GiteaRepoPermissions{Admin: false, Push: true, Pull: true},
		Description:   "demo repo",
		DefaultBranch: "main",
		HasWiki:       true, HasIssues: true, HasPullRequests: true, HasActions: true, HasReleases: true,
		AllowMergeCommits: true, AllowSquashMerge: true,
	}

	a, tt, waitFor := newP903Harness(t, 1440, 1100)
	a.collab.native.giteaInput = "https://git.test/"
	a.collab.native.panelInput = srv.server.URL
	a.collab.native.clientOpts = collab.ClientOptions{Transport: srv.server.Client().Transport}
	a.collab.native.readCode = func(_ context.Context, q api.CodeQuery) (api.CodePage, error) {
		mu.Lock()
		u, ac, h := curUser, curAccount, prHead
		mu.Unlock()
		if q.Kind == "identity" {
			return api.CodePage{Provider: "gitea", Host: "https://git.test", User: u, Account: ac}, nil
		}
		if q.Kind == "pull" {
			return api.CodePage{Provider: "gitea", Host: "https://git.test", Repo: "team/demo", Repository: "101", User: u, Account: ac, Head: h, Base: base, CI: "success", Text: "# PR #7"}, nil
		}
		return api.CodePage{Provider: "gitea", Host: "https://git.test", Repo: "team/demo", Repository: "101", User: u, Account: ac}, nil
	}
	a.collab.native.inspectGitea = func(_ context.Context, q api.GiteaInspectQuery) (api.GiteaInspectResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		baseResp := api.GiteaInspectResponse{Provider: "gitea", Host: q.Host, Repo: q.Repo, Repository: q.Repository, User: curUser, Account: curAccount}
		switch q.Op {
		case "pr_bundle":
			visibleReviews := []api.GiteaReviewItem{}
			for _, rv := range reviews {
				if rv.State == "PENDING" && rv.User != curUser {
					continue
				}
				cp := rv
				cp.Own = rv.User == curUser
				visibleReviews = append(visibleReviews, cp)
			}
			baseResp.PullBundle = &api.GiteaPullBundle{
				PR: api.GiteaPullDetailSummary{
					Number: "7", Title: "Deep review PR", State: "open", Author: "author",
					Head: prHead, Base: base, HeadRef: "feat/clash", BaseRef: "main",
					Mergeable: !prMerged, Merged: prMerged, ConflictedFiles: []string{"clash.txt"}, CIState: "success",
				},
				Diff:     "diff --git a/clash.txt b/clash.txt\n@@ -1,1 +1,1 @@\n-base\n+feature side\n",
				Files:    []api.GiteaPullFileItem{{Filename: "clash.txt", Status: "modified", Additions: 1, Deletions: 1}},
				Reviews:  visibleReviews,
				Comments: comments,
				Permissions: api.GiteaRepoPermissions{Admin: isAdmin, Push: true, Pull: true},
				CanSelfReview: curUser == "author",
			}
		case "wiki_list":
			for _, wp := range wikiPages {
				baseResp.WikiPages = append(baseResp.WikiPages, api.GiteaWikiMeta{Title: wp.Title, SubURL: wp.SubURL, LastCommitSHA: wp.LastCommitSHA})
			}
		case "wiki_page":
			wp, ok := wikiPages[q.WikiName]
			if !ok {
				return api.GiteaInspectResponse{Error: "denied"}, nil
			}
			cp := wp
			baseResp.WikiPage = &cp
		case "releases_list":
			baseResp.Releases = append([]api.GiteaReleaseItem{}, releases...)
		case "repo_settings":
			if !isAdmin {
				return api.GiteaInspectResponse{Error: "denied"}, nil
			}
			cp := settings
			cp.Permissions.Admin = true
			baseResp.Settings = &cp
		}
		return baseResp, nil
	}
	a.collab.native.mutateGitea = func(_ context.Context, q api.GiteaMutateQuery) (api.GiteaMutateResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		resp := api.GiteaMutateResponse{Provider: "gitea", Host: q.Host, Repo: q.Repo, Repository: q.Repository, User: curUser, Account: curAccount, OK: true}
		switch q.Op {
		case "review_create":
			if q.ExpectedHead != prHead || q.ExpectedBase != base {
				return api.GiteaMutateResponse{Error: "changed"}, nil
			}
			idStr := strconv.Itoa(500 + len(reviews))
			reviews = append(reviews, api.GiteaReviewItem{ID: idStr, User: curUser, State: q.Event, Body: q.Body, CommitID: prHead, Own: true})
			for _, dc := range q.Comments {
				comments = append(comments, api.GiteaReviewCommentItem{ID: strconv.Itoa(800 + len(comments)), ReviewID: idStr, User: curUser, Body: dc.Body, Path: dc.Path, CommitID: prHead, Line: dc.NewLine, OldLine: dc.OldLine})
			}
			resp.ReviewID = idStr
		case "review_submit":
			if q.ExpectedHead != prHead {
				return api.GiteaMutateResponse{Error: "changed"}, nil
			}
			for i := range reviews {
				if reviews[i].ID == q.ReviewID {
					reviews[i].State = q.Event
					reviews[i].Body = q.Body
				}
			}
			resp.ReviewID = q.ReviewID
		case "comment_reply":
			comments = append(comments, api.GiteaReviewCommentItem{ID: "999", User: curUser, Body: q.Body, Path: "clash.txt", CommitID: prHead})
			resp.CommentID = "999"
		case "comment_resolve":
			for i := range comments {
				if comments[i].ID == q.CommentID {
					comments[i].Resolved = q.Resolved == nil || *q.Resolved
					if comments[i].Resolved {
						comments[i].Resolver = curUser
					} else {
						comments[i].Resolver = ""
					}
				}
			}
		case "pull_merge":
			if q.ExpectedHead != prHead {
				return api.GiteaMutateResponse{Error: "changed"}, nil
			}
			prMerged = true
			resp.Merged = true
		case "wiki_save":
			if q.WikiName != "" {
				cur := wikiPages[q.WikiName]
				if q.ExpectedLastCommitSHA != "" && cur.LastCommitSHA != q.ExpectedLastCommitSHA {
					return api.GiteaMutateResponse{Error: "conflict"}, nil
				}
			}
			newSHA := strings.Repeat("d", 40)
			wikiPages[q.WikiTitle] = api.GiteaWikiPage{Title: q.WikiTitle, SubURL: q.WikiTitle, Content: q.WikiContent, LastCommitSHA: newSHA, CommitCount: 2}
			resp.WikiLastCommitSHA = newSHA
		case "wiki_delete":
			delete(wikiPages, q.WikiName)
		case "release_save":
			relID := "301"
			releases = append(releases, api.GiteaReleaseItem{ID: relID, TagName: q.TagName, Name: q.ReleaseTitle, Body: q.ReleaseBody, Draft: q.Draft != nil && *q.Draft})
			resp.ReleaseID = relID
		case "settings_collaborator":
			if !isAdmin {
				return api.GiteaMutateResponse{Error: "denied"}, nil
			}
			settings.Collaborators = append(settings.Collaborators, api.GiteaCollaboratorSetting{Login: q.Collaborator, Permission: q.CollaboratorPermission})
		}
		return resp, nil
	}

	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("connect failed")
	}
	a.collab.native.userName, a.collab.native.password = "u", "p"
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil && a.collab.native.ws.summaryLoaded }) {
		t.Fatal("login failed")
	}

	// Update mock association login to reviewer for two-sided verification.
	srv.mu.Lock()
	srv.giteaLogin = "reviewer"
	srv.mu.Unlock()
	openP907PRScreen(t, a, tt, waitFor, srv, "7", head, base)
	tt.Frame()
	if !tt.HasText("代码评审不替代协作任务业务批准") {
		t.Fatal("missing business-approval boundary notice")
	}

	// Add inline draft comment & save PENDING draft.
	ns := a.collab.links.flow.code.nativeSurface
	ns.inlineFile = "clash.txt"
	ns.inlineNewLine = 1
	ns.inlineBody = "please double check conflict"
	tt.Frame()
	if err := tt.Click("加入草稿队列"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("评审与提交 (0)"); err != nil {
		t.Fatal(err)
	}
	ns.draftBody = "pending draft summary"
	tt.Frame()
	if err := tt.Click("保存为 PENDING 草稿"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		mu.Lock()
		ok := len(reviews) == 1 && reviews[0].State == "PENDING"
		mu.Unlock()
		return ok && !ns.busy
	}) {
		t.Fatal("PENDING review not saved")
	}

	// Verify author cannot see reviewer's PENDING draft.
	mu.Lock()
	curUser, curAccount = "author", "11"
	mu.Unlock()
	srv.mu.Lock()
	srv.giteaLogin = "author"
	srv.mu.Unlock()
	openP907PRScreen(t, a, tt, waitFor, srv, "7", head, base)
	if len(a.collab.links.flow.code.nativeSurface.bundle.Reviews) != 0 {
		t.Fatal("author must not see reviewer PENDING draft")
	}

	// Switch back to reviewer, verify stale head rejects submit.
	mu.Lock()
	curUser, curAccount, prHead = "reviewer", "22", newHead
	mu.Unlock()
	srv.mu.Lock()
	srv.giteaLogin = "reviewer"
	srv.mu.Unlock()
	openP907PRScreen(t, a, tt, waitFor, srv, "7", newHead, base)
	ns = a.collab.links.flow.code.nativeSurface
	ns.pinnedHead = head // simulate stale UI pin
	tt.Frame()
	if err := tt.Click("评审与提交 (1)"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("提交为 APPROVED"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return strings.Contains(ns.errText, "head/base 已变化") }) {
		t.Fatalf("expected stale head error, got %q", ns.errText)
	}

	// Re-pin & approve + merge.
	mu.Lock()
	prHead = head
	mu.Unlock()
	ns.pinnedHead = head
	tt.Frame()
	if err := tt.Click("提交为 APPROVED"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		mu.Lock()
		ok := reviews[0].State == "APPROVED"
		mu.Unlock()
		return ok && !ns.busy
	}) {
		t.Fatal("expected review approved")
	}
	tt.Frame()
	if err := tt.Click("合并与冲突处理"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("执行合并 PR #7"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		mu.Lock()
		ok := prMerged
		mu.Unlock()
		return ok && !ns.busy
	}) {
		t.Fatalf("expected PR merged (busy=%v err=%q notice=%q)", ns.busy, ns.errText, ns.notice)
	}

	// Real local conflict resolution (marker check blocks stage, clean commit + push succeeds).
	ns.conflictWS.dir = repoDir
	ns.conflictWS.remote = "origin"
	ns.conflictWS.branch = "feat/clash"
	a.giteaRefreshConflictWorktree(a.collab.links.flow, ns)
	if !waitFor(func() bool { return len(ns.conflictWS.files) == 1 && ns.conflictWS.selected == "clash.txt" }) {
		t.Fatalf("expected clash.txt conflict detected: %+v", ns.conflictWS)
	}
	if err := saveAndStageWorktreeConflictFile(context.Background(), repoDir, "clash.txt", "<<<<<<< HEAD\nbad\n"); err == nil {
		t.Fatal("expected marker check to reject staging")
	}
	if err := saveAndStageWorktreeConflictFile(context.Background(), repoDir, "clash.txt", "resolved cleanly\n"); err != nil {
		t.Fatalf("stage clean conflict failed: %v", err)
	}
	commitSHA, err := commitWorktreeConflictResolution(context.Background(), repoDir, "resolve clash.txt")
	if err != nil || commitSHA == "" {
		t.Fatalf("commit resolution failed: %v", err)
	}
	if err := pushWorktreeConflictResolution(context.Background(), repoDir, "origin", "feat/clash"); err != nil {
		t.Fatalf("push resolution failed: %v", err)
	}

	// P5-02 #2 Wiki conflict & save
	tt.Frame()
	if err := tt.Click("返回仓库浏览"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Wiki"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.links.flow.code.nativeSurface != nil && a.collab.links.flow.code.nativeSurface.wiki.selectedName == "Home" }) {
		t.Fatal("wiki Home not loaded")
	}
	mu.Lock()
	wikiPages["Home"] = api.GiteaWikiPage{Title: "Home", SubURL: "Home", Content: "# Remote edit", LastCommitSHA: strings.Repeat("e", 40)}
	mu.Unlock()
	tt.Frame()
	if err := tt.Click("保存 Wiki 页面"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.links.flow.code.nativeSurface.wiki.conflict }) {
		t.Fatal("expected wiki conflict warning")
	}
	wiki := a.collab.links.flow.code.nativeSurface
	wiki.wiki.message = "旧页面的提交说明"
	for _, label := range []string{"删除页面", "确认删除"} {
		tt.Frame()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	if !waitFor(func() bool { return !wiki.busy && tt.HasText("暂无 Wiki 页面") }) {
		t.Fatal("last Wiki page was not removed", tt.Texts())
	}
	if err := tt.Click("+ 新建页面"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !wiki.wiki.creating || wiki.wiki.message != "" || wiki.wiki.lastCommitSHA != "" || wiki.wiki.conflict {
		t.Fatal("new page retained deleted page metadata")
	}

	// P5-02 #3 Releases CRUD
	tt.Frame()
	if err := tt.Click("返回仓库浏览"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Release"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.links.flow.code.nativeSurface != nil && a.collab.links.flow.code.nativeSurface.mode == "releases" }) {
		t.Fatal("releases view not opened")
	}
	rel := &a.collab.links.flow.code.nativeSurface.releases
	rel.tagName = "v1.0.0"
	rel.title = "First Release"
	tt.Frame()
	if err := tt.Click("保存 Release"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return len(releases) == 1 && releases[0].TagName == "v1.0.0" }) {
		t.Fatal("release not saved")
	}

	// P5-02 #4 Settings non-admin denied vs admin allowed
	tt.Frame()
	if err := tt.Click("返回仓库浏览"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("仓库设置"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return strings.Contains(a.collab.links.flow.code.nativeSurface.errText, "无权执行") }) {
		t.Fatal("expected non-admin settings denied")
	}
	mu.Lock()
	isAdmin = true
	mu.Unlock()
	tt.Frame()
	if err := tt.Click("刷新当前视图"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.code != nil &&
			a.collab.links.flow.code.nativeSurface != nil &&
			a.collab.links.flow.code.nativeSurface.settings.data != nil
	}) {
		ns2 := a.collab.links.flow.code.nativeSurface
		t.Fatalf("expected admin settings loaded (mode=%q busy=%v err=%q notice=%q)", ns2.mode, ns2.busy, ns2.errText, ns2.notice)
	}

	// Kill switches
	t.Setenv("ALMA_DISABLE_GITEA_REVIEW", "1")
	t.Setenv("ALMA_DISABLE_GITEA_ACTIONS", "1")
	a.collabOpenNativeGiteaSurface(a.collab.links.flow, "actions")
	if !strings.Contains(a.collab.links.flow.code.nativeSurface.errText, "禁用") {
		t.Fatal("expected actions kill switch error")
	}
	a.collabOpenNativeGiteaSurface(a.collab.links.flow, "pr_review")
	if !strings.Contains(a.collab.links.flow.code.nativeSurface.errText, "禁用") {
		t.Fatal("expected review kill switch error")
	}
	if collabWebViewsCreated.Load() != 0 || srv.htmlHits.Load() != 0 {
		t.Fatalf("webviews=%d htmlHits=%d", collabWebViewsCreated.Load(), srv.htmlHits.Load())
	}
}

func TestCollabP907RealKestrelTwoIdentityReviewMergeAndTaskApproval(t *testing.T) {
	kestrel := os.Getenv("ALMA_P907_URL")
	if kestrel == "" {
		t.Skip("ALMA_P907_URL not set")
	}
	tUser, tPass := os.Getenv("ALMA_P907_TEACHER"), os.Getenv("ALMA_P907_TEACHER_PASS")
	sUser, sPass := os.Getenv("ALMA_P907_STUDENT"), os.Getenv("ALMA_P907_STUDENT_PASS")
	var htmlHits atomic.Int64
	opts := collab.ClientOptions{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		OnRequest: func(_, rawURL, accept string) {
			if strings.Contains(accept, "text/html") || strings.HasSuffix(rawURL, ".html") || strings.HasSuffix(rawURL, ".js") || strings.HasSuffix(rawURL, ".css") {
				htmlHits.Add(1)
			}
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	loginFresh := func(user, pass, fresh string) (*collab.SessionState, string) {
		st, err := collab.LoginPassword(ctx, kestrel, "", user, pass, opts)
		if err != nil {
			t.Fatalf("login %s: %v", user, err)
		}
		if st.Session.MustChangePassword {
			if err := st.Client.ChangePassword(ctx, pass, fresh); err != nil {
				t.Fatalf("change password %s: %v", user, err)
			}
			st.Client.Close()
			st, err = collab.LoginPassword(ctx, kestrel, "", user, fresh, opts)
			if err != nil {
				t.Fatalf("relogin %s: %v", user, err)
			}
			return st, fresh
		}
		return st, pass
	}
	teacher, tPass := loginFresh(tUser, tPass, "P907Teacher-Pass-99!")
	defer teacher.Client.Close()
	student, sPass := loginFresh(sUser, sPass, "P907Student-Pass-99!")
	defer student.Client.Close()
	studentID := student.Session.UserID

	var created struct {
		Result struct {
			ProjectID string `json:"projectId"`
		} `json:"result"`
	}
	if err := teacher.Client.ExecuteCommand(ctx, "project.create", collab.NewUUID(), map[string]string{"name": "P9-07 评审与业务批准分离演练"}, "", &created); err != nil {
		t.Fatalf("project.create: %v", err)
	}
	projID := created.Result.ProjectID
	if err := teacher.Client.ExecuteCommand(ctx, "project.member.add", collab.NewUUID(), map[string]string{
		"projectId": projID, "userId": studentID,
	}, tPass, nil); err != nil {
		t.Fatalf("project.member.add: %v", err)
	}
	nodeA := collab.NewUUID()
	nodeB := collab.NewUUID()
	if err := teacher.Client.ExecuteCommand(ctx, "graph.patch", collab.NewUUID(), collab.PatchGraphPayload{
		ProjectID: projID, ExpectedGraphRevision: 0,
		Operations: []collab.GraphOp{
			{Type: "node.create", NodeID: nodeA, Title: "A-待评审PR任务", Description: "关联 PR #7"},
			{Type: "deliverable.set", NodeID: nodeA, Deliverable: "Link"},
			{Type: "node.create", NodeID: nodeB, Title: "B-下游依赖任务", Description: "依赖 A"},
			{Type: "edge.add", FromNodeID: nodeA, ToNodeID: nodeB},
		},
	}, "", nil); err != nil {
		t.Fatalf("graph.patch: %v", err)
	}
	snapPatch, err := teacher.Client.Snapshot(ctx, projID)
	if err != nil {
		t.Fatalf("teacher snapshot after patch: %v", err)
	}
	verOf := func(id string) collab.Int64 {
		for _, n := range snapPatch.Nodes {
			if n.ID == id {
				return n.Version
			}
		}
		t.Fatalf("node %s missing from snapshot", id)
		return 0
	}
	if err := teacher.Client.ExecuteCommand(ctx, "task.assign", collab.NewUUID(), map[string]any{
		"projectId": projID, "nodeId": nodeA, "assigneeIds": []string{studentID}, "expectedVersion": verOf(nodeA),
	}, "", nil); err != nil {
		t.Fatalf("task.assign A: %v", err)
	}
	if err := teacher.Client.ExecuteCommand(ctx, "task.assign", collab.NewUUID(), map[string]any{
		"projectId": projID, "nodeId": nodeB, "assigneeIds": []string{studentID}, "expectedVersion": verOf(nodeB),
	}, "", nil); err != nil {
		t.Fatalf("task.assign B: %v", err)
	}

	// Student starts and submits Task A with a PR link.
	snap0, err := student.Client.Snapshot(ctx, projID)
	if err != nil {
		t.Fatalf("student snapshot0: %v", err)
	}
	var verA collab.Int64
	for _, n := range snap0.Nodes {
		if n.ID == nodeA {
			verA = n.Version
		}
	}
	if err := student.Client.ExecuteCommand(ctx, "task.start", collab.NewUUID(), map[string]any{
		"projectId": projID, "nodeId": nodeA, "expectedVersion": verA,
	}, "", nil); err != nil {
		t.Fatalf("task.start: %v", err)
	}
	snap1, err := student.Client.Snapshot(ctx, projID)
	if err != nil {
		t.Fatalf("student snapshot1: %v", err)
	}
	for _, n := range snap1.Nodes {
		if n.ID == nodeA {
			verA = n.Version
		}
	}
	if err := student.Client.ExecuteCommand(ctx, "task.submit", collab.NewUUID(), map[string]any{
		"projectId": projID, "nodeId": nodeA, "expectedVersion": verA,
		"link": "https://git.test/team/demo/pulls/7", "note": "submitted PR #7",
	}, "", nil); err != nil {
		t.Fatalf("task.submit: %v", err)
	}

	// Confirm Task A is InReview and Task B is Locked BEFORE Gitea review+merge.
	verifyStates := func(wantA, wantB string) collab.ProjectSnapshot {
		sn, err := teacher.Client.Snapshot(ctx, projID)
		if err != nil {
			t.Fatalf("teacher snapshot: %v", err)
		}
		var gotA, gotB string
		for _, n := range sn.Nodes {
			if n.ID == nodeA {
				gotA = n.State
			} else if n.ID == nodeB {
				gotB = n.State
			}
		}
		if gotA != wantA || gotB != wantB {
			t.Fatalf("expected A=%s B=%s, got A=%s B=%s", wantA, wantB, gotA, gotB)
		}
		return sn
	}
	verifyStates("InReview", "Locked")

	// Boot real MyGo UI logged in as teacher and execute Gitea PR #7 approve + merge.
	prHead := strings.Repeat("a", 40)
	prBase := strings.Repeat("b", 40)
	var giteaApproved atomic.Bool
	var giteaMerged atomic.Bool

	a, tt, waitFor := newP903Harness(t, 1440, 1200)
	a.collab.native.giteaInput = "https://git.test/"
	a.collab.native.panelInput = kestrel
	a.collab.native.clientOpts = opts
	a.collab.native.inspectGitea = func(_ context.Context, q api.GiteaInspectQuery) (api.GiteaInspectResponse, error) {
		reviews := []api.GiteaReviewItem{}
		if giteaApproved.Load() {
			reviews = append(reviews, api.GiteaReviewItem{ID: "501", User: "reviewer", State: "APPROVED", CommitID: prHead})
		}
		return api.GiteaInspectResponse{
			Provider: "gitea", Host: q.Host, Repo: q.Repo, Repository: q.Repository, User: q.User, Account: q.Account,
			PullBundle: &api.GiteaPullBundle{
				PR: api.GiteaPullDetailSummary{
					Number: "7", Title: "PR #7", State: "open", Author: "author",
					Head: prHead, Base: prBase, HeadRef: "feat/p907", BaseRef: "main",
					Mergeable: !giteaMerged.Load(), Merged: giteaMerged.Load(), CIState: "success",
				},
				Diff:    "diff --git a/a.go b/a.go\n@@ -1,1 +1,1 @@\n-old\n+new\n",
				Files:   []api.GiteaPullFileItem{{Filename: "a.go", Status: "modified", Additions: 1, Deletions: 1}},
				Reviews: reviews,
				Permissions: api.GiteaRepoPermissions{Admin: false, Push: true, Pull: true},
			},
		}, nil
	}
	a.collab.native.mutateGitea = func(_ context.Context, q api.GiteaMutateQuery) (api.GiteaMutateResponse, error) {
		switch q.Op {
		case "review_create":
			if q.Event == "APPROVED" {
				giteaApproved.Store(true)
			}
			return api.GiteaMutateResponse{Provider: "gitea", Host: q.Host, Repo: q.Repo, Repository: q.Repository, User: q.User, Account: q.Account, OK: true, ReviewID: "501"}, nil
		case "pull_merge":
			giteaMerged.Store(true)
			return api.GiteaMutateResponse{Provider: "gitea", Host: q.Host, Repo: q.Repo, Repository: q.Repository, User: q.User, Account: q.Account, OK: true, Merged: true}, nil
		}
		return api.GiteaMutateResponse{Error: "invalid"}, nil
	}

	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("teacher connect failed")
	}
	a.collab.native.userName, a.collab.native.password = tUser, tPass
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil && a.collab.native.ws.summaryLoaded }) {
		t.Fatal("teacher login failed")
	}
	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "tasks", TaskID: nodeA, Filter: "active", DeadlineFilter: "all"})
	if !waitFor(func() bool { return a.collab.native.ws.syncState.Phase == collab.SyncLive && a.collab.native.ws.task.detail != nil }) {
		t.Fatalf("teacher task detail did not load: err=%s", a.collab.native.ws.task.errText)
	}

	a.collab.links.flow = &linkFlow{
		target: linkIdentity{
			User:       teacher.Session.UserID,
			Project:    projID,
			Task:       nodeA,
			Repository: "101",
			URL:        "https://git.test/team/demo/",
		},
		code: &codeBrowser{
			user:    "reviewer",
			account: "22",
			here:    codeLocation{kind: "pull", number: "7"},
			page:    api.CodePage{Head: prHead, Base: prBase},
		},
		key:     a.linkKey(),
		current: a.current,
	}
	a.collabOpenNativeGiteaSurface(a.collab.links.flow, "pr_review")
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.code != nil &&
			a.collab.links.flow.code.nativeSurface != nil && a.collab.links.flow.code.nativeSurface.bundle != nil
	}) {
		t.Fatal("native PR review bundle did not load against Kestrel")
	}
	tt.Frame()
	if err := tt.Click("评审与提交 (0)"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("批准 (APPROVED)"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("正式提交评审"); err != nil {
		t.Fatal(err)
	}
	// Wait for both mutations AND follow-up reload to finish before clicking next control.
	if !waitFor(func() bool {
		return giteaApproved.Load() && a.collab.links.flow.code.nativeSurface != nil && !a.collab.links.flow.code.nativeSurface.busy
	}) {
		t.Fatalf("Gitea APPROVED review failed: err=%s", a.collab.links.flow.code.nativeSurface.errText)
	}
	tt.Frame()
	if err := tt.Click("合并与冲突处理"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("执行合并 PR #7"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return giteaMerged.Load() && a.collab.links.flow.code.nativeSurface != nil && !a.collab.links.flow.code.nativeSurface.busy
	}) {
		t.Fatalf("Gitea PR merge failed: err=%s", a.collab.links.flow.code.nativeSurface.errText)
	}
	// Proves Gitea approve + merge NEVER auto-approves CollabPanel tasks.
	verifyStates("InReview", "Locked")
	a.collabLeaveFlow()

	// Now teacher runs explicit CollabPanel business review.approve -> unlocks A=Done, B=Ready.
	detail, err := teacher.Client.TaskDetail(ctx, projID, nodeA, nil)
	if err != nil {
		t.Fatalf("teacher task detail: %v", err)
	}
	if err := teacher.Client.ExecuteCommand(ctx, "review.approve", collab.NewUUID(), map[string]any{
		"projectId":       projID,
		"nodeId":          nodeA,
		"expectedVersion": detail.Task.Version,
		"submissionId":    *detail.CurrentSubmissionID,
		"evidenceDigest":  *detail.ReviewEvidenceDigest,
		"note":            "business approved after PR merge",
	}, "", nil); err != nil {
		t.Fatalf("review.approve: %v", err)
	}
	verifyStates("Done", "Ready")

	if collabWebViewsCreated.Load() != 0 || htmlHits.Load() != 0 {
		t.Fatalf("webviews=%d htmlHits=%d", collabWebViewsCreated.Load(), htmlHits.Load())
	}
	fmt.Printf("PASS TestCollabP907RealKestrelTwoIdentityReviewMergeAndTaskApproval: preMerge=InReview/Locked postMerge=InReview/Locked postApprove=Done/Ready webviews=0 htmlHits=0\n")
}

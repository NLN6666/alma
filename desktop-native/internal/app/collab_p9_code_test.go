package app

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

type p906MockServer struct {
	mu          sync.Mutex
	server      *httptest.Server
	projID      string
	userID      string
	nodeID      string
	bindingID   string
	repoID      string
	repoURL     string
	giteaLinked bool
	giteaLogin  string
	assocErr    int
	revoked     bool
	eventsCh    chan string
	htmlHits    atomic.Int64
	assocHits   atomic.Int64
}

func newP906MockServer(t *testing.T) *p906MockServer {
	t.Helper()
	m := &p906MockServer{
		projID:      "aaaaaaaa-0000-4000-8000-000000000006",
		userID:      "11111111-1111-4111-8111-111111111116",
		nodeID:      "22222222-2222-4222-8222-222222222226",
		bindingID:   "33333333-3333-4333-8333-333333333336",
		repoID:      "101",
		repoURL:     "https://git.test/team/demo/",
		giteaLinked: true,
		giteaLogin:  "gt-dev",
		eventsCh:    make(chan string, 8),
	}
	m.server = httptest.NewTLSServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.server.Close)
	return m
}

func (m *p906MockServer) snapshot() collab.ProjectSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	manifest := []collab.ProjectManifestEntry{
		{Key: "project", Fingerprint: p902FP("root:" + m.projID)},
		{Key: "node:" + m.nodeID, Fingerprint: p902FP("node:" + m.nodeID + ":2")},
	}
	sort.Slice(manifest, func(i, j int) bool { return manifest[i].Key < manifest[j].Key })
	return collab.ProjectSnapshot{
		ProjectProjection: collab.ProjectProjection{
			ProjectID:         m.projID,
			Name:              "P9-06 原生仓库解耦",
			GraphRevision:     1,
			LayoutRevision:    1,
			Seq:               1,
			StreamEpoch:       "eeeeeeee-0000-4000-8000-000000000006",
			TimeZone:          "Asia/Shanghai",
			Progress:          collab.ProjectProgress{ActiveTasks: 1, EffectiveDone: 0},
			PermissionVersion: collab.ProjectPermissionVersion{Global: 1, Project: 1},
			AssignableMembers: []collab.ProjectMemberView{},
			Nodes: []collab.ProjectTaskView{{
				ID: m.nodeID, Title: "双提供方 PR 验证", Description: "关联 #4",
				State: "InReview", AssigneeIDs: []string{m.userID}, Version: 2,
				X: 120, Y: 120, EffectiveJoin: "ALL", Deliverable: "PullRequest",
			}},
			EffectiveEdges:   []collab.ProjectEdgeView{},
			ConfiguredEdges:  []collab.ProjectEdgeView{},
			RemovableMembers: []collab.RemovableProjectMember{},
			Roles:            []collab.ProjectRoleView{},
			Modules:          []collab.ProjectModuleView{},
		},
		ContextID:               "cccccccc-0000-4000-8000-000000000006",
		ProjectionSchemaVersion: collab.ProjectionSchemaVersion,
		ViewDigest:              collab.ManifestDigest(manifest),
		ValidUntil:              time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
		BaselineProof:           p902FP("proof:" + m.projID),
		Manifest:                manifest,
	}
}

func (m *p906MockServer) serve(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.Header.Get("Accept"), "text/html") || strings.HasSuffix(r.URL.Path, ".html") ||
		strings.HasSuffix(r.URL.Path, ".js") || strings.HasSuffix(r.URL.Path, ".css") {
		m.htmlHits.Add(1)
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/auth/providers":
		_ = json.NewEncoder(w).Encode(collab.AuthProviders{Gitea: true})
	case "/auth/csrf":
		_ = json.NewEncoder(w).Encode(map[string]string{"token": "csrf"})
	case "/auth/login":
		http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "s-p906", Path: "/", Secure: true, HttpOnly: true})
		w.WriteHeader(http.StatusNoContent)
	case "/api/session":
		_ = json.NewEncoder(w).Encode(collab.SessionView{UserID: m.userID, Capabilities: collab.WorkspaceCapabilities{CanCreateProject: true}})
	case "/api/account/gitea":
		m.mu.Lock()
		linked, login := m.giteaLinked, m.giteaLogin
		m.mu.Unlock()
		var ptr *string
		if linked {
			ptr = &login
		}
		_ = json.NewEncoder(w).Encode(collab.GiteaAccountView{Linked: linked, UserName: ptr})
	case "/api/workspace/summary":
		_ = json.NewEncoder(w).Encode(collab.WorkspaceSummary{ActiveProjects: 1, MyTasks: 1})
	case "/api/workspace/tasks", "/api/workspace/reviews":
		_ = json.NewEncoder(w).Encode(collab.WorkspacePage{Items: []collab.WorkspaceItem{}})
	case "/api/notifications":
		_ = json.NewEncoder(w).Encode(collab.NotificationPage{Items: []collab.NotificationItem{}})
	case "/api/notifications/events":
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: sync.ready\ndata: {}\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	case "/api/announcements":
		_ = json.NewEncoder(w).Encode(collab.SiteAnnouncementList{Items: []collab.SiteAnnouncementView{}})
	case "/api/projects":
		_ = json.NewEncoder(w).Encode([]collab.ProjectSummary{{ProjectID: m.projID, Name: "P9-06 原生仓库解耦"}})
	case "/api/projects/" + m.projID + "/association":
		m.assocHits.Add(1)
		m.mu.Lock()
		errCode, revoked, bindID, repoID, repoURL := m.assocErr, m.revoked, m.bindingID, m.repoID, m.repoURL
		m.mu.Unlock()
		if errCode > 0 {
			w.WriteHeader(errCode)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "FORBIDDEN", "message": "denied"})
			return
		}
		if revoked {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		taskID := r.URL.Query().Get("task")
		resp := map[string]any{
			"userId":        m.userID,
			"projectId":     m.projID,
			"taskId":        nil,
			"taskVersion":   nil,
			"archived":      false,
			"bindingId":     bindID,
			"repositoryId":  repoID,
			"repositoryUrl": repoURL,
		}
		if taskID == m.nodeID {
			resp["taskId"] = m.nodeID
			resp["taskVersion"] = "2"
		}
		_ = json.NewEncoder(w).Encode(resp)
	case "/api/snapshot":
		_ = json.NewEncoder(w).Encode(m.snapshot())
	case "/api/events":
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: sync.ready\ndata: {}\n\n"))
		flusher, _ := w.(http.Flusher)
		if flusher != nil {
			flusher.Flush()
		}
		for {
			select {
			case ev := <-m.eventsCh:
				_, _ = w.Write([]byte("event: " + ev + "\ndata: {}\n\n"))
				if flusher != nil {
					flusher.Flush()
				}
			case <-r.Context().Done():
				return
			}
		}
	case "/api/projects/" + m.projID + "/tasks/" + m.nodeID:
		m.mu.Lock()
		repoURL := m.repoURL
		m.mu.Unlock()
		repoName := "team/demo"
		headSHA := strings.Repeat("a", 40)
		prState, ciState := "open", "failed"
		pullType, issueType := "pull", "issue"
		synced := "2026-12-27T01:00:00Z"
		detail := collab.ProjectTaskDetail{
			ProjectID: m.projID,
			Task: collab.ProjectTaskView{
				ID: m.nodeID, Title: "双提供方 PR 验证", Description: "关联 #4",
				State: "InReview", AssigneeIDs: []string{m.userID}, Version: 2,
				EffectiveJoin: "ALL", Deliverable: "PullRequest",
			},
			ExecutionCycle:      1,
			CurrentSubmissionID: p906StrPtr("sub-1"),
			CurrentPullRequests: []collab.SubmittedPullRequestView{
				{Provider: "gitea", Repo: "team/demo", PrNumber: 4, Url: repoURL + "pulls/4", Source: "bound", Verified: true},
				{Provider: "github", Repo: "team/demo", PrNumber: 4, Url: "https://github.test/team/demo/pull/4", Source: "manual", Verified: false},
			},
			Gitea: &collab.TaskGiteaView{
				Repository:    &repoName,
				RepositoryURL: &repoURL,
				Pull:          &collab.GiteaPullView{State: &prState, HeadSha: &headSHA, CI: &ciState, LastSyncedAt: &synced},
			},
			GiteaReferences: []collab.GiteaReferenceView{
				{Kind: "number", Target: "4", URL: repoURL + "pulls/4", Type: &pullType, State: &prState, Title: p906StrPtr("Gitea PR #4"), HeadSha: &headSHA, CI: &ciState, LastSyncedAt: &synced},
				{Kind: "number", Target: "9", URL: repoURL + "issues/9", Type: &issueType, State: p906StrPtr("open"), Title: p906StrPtr("Issue #9")},
			},
		}
		_ = json.NewEncoder(w).Encode(detail)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func p906StrPtr(s string) *string { return &s }

func TestCollabP906DualProviderSameNumberSameNameDiffLineAndReturn(t *testing.T) {
	t.Setenv("ALMA_COLLAB_GITHUB_HOSTS", "github.test")
	srv := newP906MockServer(t)
	a, tt, waitFor := newP903Harness(t, 1440, 1200)
	a.collab.native.panelInput = srv.server.URL
	a.collab.native.giteaInput = "https://git.test/"
	a.collab.native.clientOpts = collab.ClientOptions{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	}

	gtHead := strings.Repeat("a", 40)
	gtBase := strings.Repeat("1", 40)
	ghHead := strings.Repeat("b", 40)
	ghBase := strings.Repeat("2", 40)
	commitSHA := strings.Repeat("c", 40)
	treeSHA := strings.Repeat("d", 40)
	blobSHA := strings.Repeat("e", 40)
	longLine := "L" + strings.Repeat("x", 20500)

	var gtCalls, ghCalls atomic.Int64
	a.collab.native.readCode = func(_ context.Context, q api.CodeQuery) (api.CodePage, error) {
		gtCalls.Add(1)
		base := api.CodePage{Provider: "gitea", Host: "https://git.test", Repo: "team/demo", Repository: "101", User: "gt-dev", Account: "11", At: "2026-12-27T01:00:00Z"}
		switch q.Kind {
		case "identity":
			return api.CodePage{Provider: "gitea", Host: "https://git.test", User: "gt-dev", Account: "11"}, nil
		case "branches":
			base.Rows = []api.CodeRow{{Label: "main", Kind: "tree", Ref: treeSHA}}
		case "tree":
			base.Rows = []api.CodeRow{{Label: "big.js", Kind: "blob", Ref: blobSHA, Note: "20501 B"}}
		case "blob":
			base.Text = longLine + "\nsecond-line"
		case "commits":
			base.Rows = []api.CodeRow{{Label: "feat: init", Kind: "commit", Ref: commitSHA}}
		case "commit":
			base.Text = "feat: init"
			base.Rows = []api.CodeRow{{Label: "浏览此提交", Kind: "tree", Ref: treeSHA}}
		case "issues":
			base.Rows = []api.CodeRow{{Label: "#9 Issue Nine", Kind: "issue", Number: "9", Note: "open"}}
		case "issue":
			base.Text = "#9 Issue Nine · open\nbody"
		case "pull":
			base.Head, base.Base, base.CI = gtHead, gtBase, "failure"
			base.Text = "#4 Gitea Fix · open\nbound pull"
		case "diff":
			base.Head, base.Base = gtHead, gtBase
			base.Text = "diff --git a/app.go b/app.go\n@@ -10,1 +12,2 @@\n-old\n+new line one\n+new line two"
		}
		return base, nil
	}
	a.collab.native.readGitHub = func(_ context.Context, q api.CodeQuery) (api.CodePage, error) {
		ghCalls.Add(1)
		base := api.CodePage{Provider: "github", Host: "https://github.test", Repo: "team/demo", Repository: "202", User: "gh-dev", Account: "99", At: "2026-12-27T01:00:00Z"}
		switch q.Kind {
		case "identity":
			return api.CodePage{Provider: "github", Host: "https://github.test", Repo: "team/demo", User: "gh-dev", Account: "99"}, nil
		case "pulls":
			base.Rows = []api.CodeRow{{Label: "#4 GitHub Only", Kind: "pull", Number: "4", Note: "open"}}
		case "pull":
			base.Head, base.Base, base.CI = ghHead, ghBase, "success"
			base.Text = "#4 GitHub Only · open\nmanual pull"
		case "diff":
			base.Head, base.Base = ghHead, ghBase
			base.Text = "diff --git a/gh.go b/gh.go\n@@ -1,1 +3,1 @@\n-gh old\n+gh new line"
		}
		return base, nil
	}

	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("connect failed")
	}
	a.collab.native.userName, a.collab.native.password = "dev", "pw"
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil && a.collab.native.ws.summaryLoaded }) {
		t.Fatal("login failed")
	}

	a.collabNavTo(collabNavEntry{
		Kind: routeProject, ProjectID: srv.projID, Tab: "tasks", TaskID: srv.nodeID,
		Filter: "active", DeadlineFilter: "all",
	})
	if !waitFor(func() bool { return a.collab.native.ws.syncState.Phase == collab.SyncLive }) {
		t.Fatal("project sync did not become live")
	}
	tt.Frame()
	if !waitFor(func() bool { return a.collab.native.ws.task.detail != nil }) {
		t.Fatalf("task detail did not load: err=%s", a.collab.native.ws.task.errText)
	}
	// Keep the drawer scrollable. The main pane has its own viewport and
	// clamps to its actual height, which depends on font metrics and layout.
	for i := 0; i < 40; i++ {
		a.collab.native.ws.task.detail.Comments = append(a.collab.native.ws.task.detail.Comments, collab.TaskCommentView{
			ID: fmt.Sprintf("pad-%d", i), Body: "滚动位置验证占位评论", At: "2026-12-27T01:00:00Z",
		})
	}
	tt.Frame()
	scrollY := min(float32(240), a.collab.native.ws.mainScroll.MaxY/2)
	if scrollY <= 0 {
		t.Fatal("expected a scrollable project pane")
	}
	a.collab.native.ws.mainScroll.Y = scrollY
	tt.Frame()
	if got := a.collab.native.ws.mainScroll.Y; got != scrollY {
		t.Fatalf("did not reach requested offset: %v vs %v", got, scrollY)
	}
	if !tt.HasText("已绑定验证") || !tt.HasText("人工标签") {
		t.Fatalf("expected verified Gitea and manual GitHub badges, got %v", tt.Texts())
	}

	// 1. Open bound Gitea repository from task -> branches -> tree -> blob (20,501 chars truncated at 4,000) -> commits -> commit -> issues -> issue
	if err := tt.Click("浏览仓库"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.code != nil && a.collab.links.flow.code.page.Account == "11"
	}) {
		t.Fatal("gitea identity check failed")
	}
	tt.Frame()
	if err := tt.Click("使用此账号查看"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow.code.here.kind == "branches" && len(a.collab.links.flow.code.page.Rows) == 1
	}) {
		t.Fatal("branches not loaded")
	}
	tt.Frame()
	if err := tt.Click("main"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow.code.here.kind == "tree" && len(a.collab.links.flow.code.page.Rows) == 1
	}) {
		t.Fatal("tree not loaded")
	}
	tt.Frame()
	if err := tt.Click("big.js"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow.code.here.kind == "blob" && len(a.collab.links.flow.code.lines) == 2
	}) {
		t.Fatal("blob not loaded")
	}
	tt.Frame()
	if !tt.HasText("单行已截断") {
		t.Fatal("expected long single line (>4000 runes) to be safely truncated")
	}
	// Back to tree -> commits -> commit
	if err := tt.Click("返回上一层"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.links.flow.code.here.kind == "tree" && !a.collab.links.flow.busy }) {
		t.Fatal("did not return to tree")
	}
	tt.Frame()
	if err := tt.Click("提交历史"); err != nil {
		t.Fatalf("click 提交历史 failed (tip=%q page=%+v busy=%v): %v", a.collab.links.flow.code.here.tip, a.collab.links.flow.code.page, a.collab.links.flow.busy, err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow.code.here.kind == "commits" && len(a.collab.links.flow.code.page.Rows) == 1
	}) {
		t.Fatal("commits not loaded")
	}
	tt.Frame()
	if err := tt.Click("feat: init"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow.code.here.kind == "commit" && a.collab.links.flow.code.page.Text == "feat: init"
	}) {
		t.Fatal("commit detail not loaded")
	}
	tt.Frame()
	if err := tt.Click("Issue"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow.code.here.kind == "issues" && len(a.collab.links.flow.code.page.Rows) == 1
	}) {
		t.Fatal("issues not loaded")
	}
	tt.Frame()
	if err := tt.Click("#9 Issue Nine"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow.code.here.kind == "issue" && strings.Contains(a.collab.links.flow.code.page.Text, "Issue Nine")
	}) {
		t.Fatal("issue detail not loaded")
	}
	tt.Frame()
	if err := tt.Click("返回协作页面"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if cur := a.collab.native.ws.current(); cur == nil || cur.TaskID != srv.nodeID || cur.Tab != "tasks" || cur.Filter != "active" {
		t.Fatalf("did not restore exact task route: %+v", cur)
	}
	if a.collab.native.ws.mainScroll.Y != scrollY {
		t.Fatalf("expected scrollY=%v restored, got %v", scrollY, a.collab.native.ws.mainScroll.Y)
	}

	// 2. Open bound Gitea PR #4 directly from task card -> diff -> return with line citation
	if err := tt.Click("在 Alma 查看 PR #4"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.code != nil && a.collab.links.flow.code.page.Account == "11"
	}) {
		t.Fatal("gitea PR #4 identity failed")
	}
	tt.Frame()
	if err := tt.Click("使用此账号查看"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow.code.here.kind == "pull" && a.collab.links.flow.code.page.Head == gtHead
	}) {
		t.Fatal("gitea PR #4 not loaded")
	}
	tt.Frame()
	if !tt.HasText("CI · 失败") {
		t.Fatalf("expected Gitea PR #4 CI failure, got %v", tt.Texts())
	}
	if err := tt.Click("查看差异"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow.code.here.kind == "diff" && len(a.collab.links.flow.code.lines) == 5
	}) {
		t.Fatal("gitea diff not loaded")
	}
	tt.Frame()
	if err := tt.Click("4"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("带所选行引用返回原任务"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	ref := a.collab.native.ws.task.lastCodeRef
	if ref == nil || ref.Provider != "gitea" || ref.RepositoryID != "101" || ref.HeadSHA != gtHead || ref.ReadOnlyManual {
		t.Fatalf("unexpected returned Gitea ref: %+v", ref)
	}
	if !tt.HasText("已绑定核验") || !tt.HasText(gtHead) {
		t.Fatalf("expected verified Gitea ref card in task drawer, got %v", tt.Texts())
	}

	// 3. Open manual GitHub PR #4 (same number & repo name, zero Gitea calls!)
	gtBefore := gtCalls.Load()
	// The returned citation above the submissions can push the second PR
	// below the visible drawer. Scroll the drawer, not the project.
	if target, ok := tt.Find("在 GitHub 只读查看 PR #4"); ok {
		head, _ := tt.Find("关闭详情")
		scroll := &a.collab.native.ws.drawerScroll
		scroll.Y = min(scroll.MaxY, max(0, scroll.Y+target.Y-head.Y-160))
		tt.Frame()
	}
	if err := tt.Click("在 GitHub 只读查看 PR #4"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.code != nil && a.collab.links.flow.code.page.Account == "99"
	}) {
		t.Fatal("github identity failed")
	}
	tt.Frame()
	if err := tt.Click("使用此账号查看"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.code != nil &&
			a.collab.links.flow.code.here.kind == "pull" && a.collab.links.flow.code.page.Head == ghHead
	}) {
		t.Fatalf("github PR #4 auto-pin jump failed: %+v", a.collab.links.flow.code)
	}
	if gtCalls.Load() != gtBefore {
		t.Fatal("GitHub read must not invoke Gitea reader")
	}
	tt.Frame()
	ghText := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{"GitHub · gh-dev · ID 99", "CI · 通过", "人工标签", "检查详情"} {
		if !strings.Contains(ghText, want) {
			t.Fatalf("missing %q in GitHub view: %s", want, ghText)
		}
	}
	for _, forbid := range []string{"Gitea", "Actions", "交给 AI", "文件树、行评论与评审"} {
		if strings.Contains(ghText, forbid) {
			t.Fatalf("GitHub view must not contain %q", forbid)
		}
	}
	if err := tt.Click("查看差异"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow.code.here.kind == "diff" && len(a.collab.links.flow.code.lines) == 4
	}) {
		t.Fatal("github diff not loaded")
	}
	tt.Frame()
	if err := tt.Click("4"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("带只读行引用返回原任务"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	ghRef := a.collab.native.ws.task.lastCodeRef
	if ghRef == nil || ghRef.Provider != "github" || ghRef.RepositoryID != "202" || ghRef.HeadSHA != ghHead || !ghRef.ReadOnlyManual {
		t.Fatalf("unexpected returned GitHub ref: %+v", ghRef)
	}
	if gtCalls.Load() != gtBefore || ghCalls.Load() == 0 {
		t.Fatalf("provider isolation violated: gtDelta=%d ghCalls=%d", gtCalls.Load()-gtBefore, ghCalls.Load())
	}
	if collabWebViewsCreated.Load() != 0 || srv.htmlHits.Load() != 0 || srv.assocHits.Load() == 0 {
		t.Fatalf("webviews=%d htmlHits=%d assocHits=%d", collabWebViewsCreated.Load(), srv.htmlHits.Load(), srv.assocHits.Load())
	}
}

func TestCollabP906AccountSwitchRebindRevokeAndWorktreeLink(t *testing.T) {
	srv := newP906MockServer(t)

	// Local loopback mock for alma-server workspaces & threads + real git root/child worktree.
	tmp := t.TempDir()
	rootDir := filepath.Join(tmp, "repo-root")
	childDir := filepath.Join(tmp, "repo-child")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = tmp
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	git("init", "-q", rootDir)
	git("-C", rootDir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "init", "--allow-empty")
	git("-C", rootDir, "remote", "add", "origin", "https://git.test/team/demo.git")
	git("-C", rootDir, "worktree", "add", "-q", "-b", "feat/p906", childDir)

	rootWSID := "ws-root"
	childWSID := "ws-child"
	chatID := "chat-p906"
	var almaMu sync.Mutex
	wsList := []api.Workspace{
		{ID: rootWSID, Name: "Root", Path: rootDir},
		{ID: childWSID, Name: "Child", Path: childDir, IsWorktree: true, ParentWorkspaceID: &rootWSID},
	}
	threads := []api.Thread{{ID: chatID, Title: "P9-06 开发对话", WorkspaceID: &childWSID}}
	almaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		almaMu.Lock()
		defer almaMu.Unlock()
		switch r.URL.Path {
		case "/api/workspaces":
			_ = json.NewEncoder(w).Encode(wsList)
		case "/api/threads":
			_ = json.NewEncoder(w).Encode(threads)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer almaSrv.Close()

	a, tt, waitFor := newP903Harness(t, 1440, 1200)
	a.client = api.NewClient(almaSrv.URL)
	a.collab.native.panelInput = srv.server.URL
	a.collab.native.giteaInput = "https://git.test/"
	a.collab.native.clientOpts = collab.ClientOptions{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	}

	var mode atomic.Int32 // 0=ok, 1=wrong repo id, 2=wrong account, 3=changed head
	headA := strings.Repeat("a", 40)
	headB := strings.Repeat("b", 40)
	base := strings.Repeat("1", 40)
	a.collab.native.readCode = func(_ context.Context, q api.CodeQuery) (api.CodePage, error) {
		switch mode.Load() {
		case 1:
			return api.CodePage{Provider: "gitea", Host: "https://git.test", Repo: "team/demo", Repository: "999", User: "gt-dev", Account: "11"}, nil
		case 2:
			return api.CodePage{Provider: "gitea", Host: "https://git.test", Repo: "team/demo", Repository: "101", User: "someone-else", Account: "22"}, nil
		}
		if q.Kind == "identity" {
			return api.CodePage{Provider: "gitea", Host: "https://git.test", User: "gt-dev", Account: "11"}, nil
		}
		h := headA
		if mode.Load() == 3 {
			h = headB
		}
		if q.Kind == "diff" {
			return api.CodePage{Provider: "gitea", Host: "https://git.test", Repo: "team/demo", Repository: "101", User: "gt-dev", Account: "11", Head: h, Base: base, Text: "diff --git a/x b/x\n+ok"}, nil
		}
		return api.CodePage{Provider: "gitea", Host: "https://git.test", Repo: "team/demo", Repository: "101", User: "gt-dev", Account: "11", Head: h, Base: base, CI: "success", Text: "#4 Fix"}, nil
	}

	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("connect failed")
	}
	a.collab.native.userName, a.collab.native.password = "dev", "pw"
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil && a.collab.native.ws.summaryLoaded }) {
		t.Fatal("login failed")
	}

	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: srv.projID, Tab: "tasks", TaskID: srv.nodeID, Filter: "active", DeadlineFilter: "all"})
	if !waitFor(func() bool { return a.collab.native.ws.syncState.Phase == collab.SyncLive }) {
		t.Fatal("project sync did not become live")
	}
	tt.Frame()
	if !waitFor(func() bool { return a.collab.native.ws.task.detail != nil }) {
		t.Fatalf("task detail did not load: err=%s", a.collab.native.ws.task.errText)
	}

	// 1. Bind real child worktree & attach chat, then return natively via linkReturn.
	a.collabOpenLocalWorkspaceLink(srv.projID, srv.nodeID)
	if !waitFor(func() bool { return a.collab.links.flow != nil }) {
		t.Fatal("link flow did not open")
	}
	tt.Frame()
	if !waitFor(func() bool { return a.collab.links.flow != nil && len(a.collab.links.flow.spaces) == 2 }) {
		t.Fatal("workspaces did not load")
	}
	tt.Frame()
	if err := tt.Click("选择工作区 · " + childWSID); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.tree.Workspace == childWSID && !a.collab.links.flow.busy
	}) {
		t.Fatal("child worktree inspect failed")
	}
	tt.Frame()
	if a.collab.links.flow.remote != "origin" {
		t.Fatal("unique matching remote was not preselected")
	}
	tt.Frame()
	if err := tt.Click("关联此工作区"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("确认操作"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && strings.Contains(a.collab.links.flow.notice, "已更新")
	}) {
		t.Fatal("worktree bind failed")
	}
	tt.Frame()
	if err := tt.Click("关联此对话"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("确认操作"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.links.flow == nil }) {
		t.Fatal("chat attach did not enter chat")
	}
	if a.current != chatID {
		t.Fatalf("expected current chat %q, got %q", chatID, a.current)
	}

	// Simulate clicking "返回关联任务或项目" from chat directly back to native task drawer.
	a.collab.shown = false
	a.threads = threads
	key := a.linkKey()
	book, err := readLinks(key)
	if err != nil {
		t.Fatal(err)
	}
	fRet := &linkFlow{key: key, current: chatID, book: book, target: linkIdentity{User: srv.userID, Project: srv.projID, Task: srv.nodeID}}
	a.collab.shown = true
	a.collab.links.flow = fRet
	a.loadLink(fRet, childWSID, "return")
	if !waitFor(func() bool {
		return a.collab.links.flow == nil && a.collab.native.ws.current() != nil && a.collab.native.ws.current().TaskID == srv.nodeID
	}) {
		t.Fatalf("native chat->task return failed: flow=%v cur=%+v", a.collab.links.flow, a.collab.native.ws.current())
	}

	// 2. Repo ID mismatch & CLI account mismatch & advancing head SHA rejected.
	a.collabOpenNativeCode(srv.projID, srv.nodeID, "2", "https://git.test/team/demo/pulls/4")
	mode.Store(1)
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.code != nil && a.collab.links.flow.code.page.Error == "repository"
	}) {
		t.Fatal("expected repository mismatch error")
	}
	mode.Store(2)
	a.codeGo(a.collab.links.flow, codeLocation{kind: "identity"}, false)
	if !waitFor(func() bool { return a.collab.links.flow.code.page.Error == "account" }) {
		t.Fatal("expected account mismatch error")
	}
	mode.Store(0)
	a.codeGo(a.collab.links.flow, codeLocation{kind: "pull", number: "4"}, false)
	if !waitFor(func() bool { return a.collab.links.flow.code.page.Head == headA }) {
		t.Fatal("expected pull headA")
	}
	mode.Store(3)
	a.codeGo(a.collab.links.flow, codeLocation{kind: "diff", number: "4", head: headA, base: base}, true)
	if !waitFor(func() bool { return a.collab.links.flow.code.page.Error == "changed" }) {
		t.Fatal("expected changed SHA error")
	}

	// 3. Rebind on server invalidates flow on next check; view.revoked immediately drops flow.
	srv.mu.Lock()
	srv.bindingID = "99999999-9999-4999-8999-999999999999"
	srv.mu.Unlock()
	mode.Store(0)
	a.codeCheck(a.collab.links.flow)
	if !waitFor(func() bool { return a.collab.links.flow == nil }) {
		t.Fatal("expected rebind mismatch to drop active code flow")
	}

	a.collabOpenNativeCode(srv.projID, srv.nodeID, "2", "https://git.test/team/demo/pulls/4")
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.code != nil && a.collab.links.flow.code.page.Account == "11" && !a.collab.links.flow.busy
	}) {
		t.Fatal("expected identity rechecked")
	}
	a.codeGo(a.collab.links.flow, codeLocation{kind: "pull", number: "4"}, false)
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.code != nil && a.collab.links.flow.code.page.Head == headA
	}) {
		t.Fatal("expected pull reopened")
	}
	srv.mu.Lock()
	srv.revoked = true
	srv.mu.Unlock()
	srv.eventsCh <- "view.revoked"
	if !waitFor(func() bool {
		return a.collab.links.flow == nil && a.collab.native.ws.syncState.Phase == collab.SyncRevoked
	}) {
		t.Fatal("expected view.revoked to immediately drop code flow and clear projection")
	}
	if collabWebViewsCreated.Load() != 0 || srv.htmlHits.Load() != 0 {
		t.Fatalf("webviews=%d htmlHits=%d", collabWebViewsCreated.Load(), srv.htmlHits.Load())
	}
}

func TestCollabP906RealKestrelAssociationRebindRevokeAndWorktree(t *testing.T) {
	kestrel := os.Getenv("ALMA_P906_URL")
	if kestrel == "" {
		t.Skip("ALMA_P906_URL not set")
	}
	tUser, tPass := os.Getenv("ALMA_P906_TEACHER"), os.Getenv("ALMA_P906_TEACHER_PASS")
	sUser, sPass := os.Getenv("ALMA_P906_STUDENT"), os.Getenv("ALMA_P906_STUDENT_PASS")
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
	teacher, tPass := loginFresh(tUser, tPass, "P906Teacher-Pass-99!")
	defer teacher.Client.Close()
	studentPre, sPass := loginFresh(sUser, sPass, "P906Student-Pass-99!")
	studentID := studentPre.Session.UserID
	studentPre.Client.Close()

	var created struct {
		Result struct {
			ProjectID string `json:"projectId"`
		} `json:"result"`
	}
	if err := teacher.Client.ExecuteCommand(ctx, "project.create", collab.NewUUID(), map[string]string{"name": "P9-06 真实关联与撤权演练"}, "", &created); err != nil {
		t.Fatalf("project.create: %v", err)
	}
	projID := created.Result.ProjectID
	if err := teacher.Client.ExecuteCommand(ctx, "project.member.add", collab.NewUUID(), map[string]string{
		"projectId": projID, "userId": studentID,
	}, tPass, nil); err != nil {
		t.Fatalf("project.member.add: %v", err)
	}
	nodeID := collab.NewUUID()
	if err := teacher.Client.ExecuteCommand(ctx, "graph.patch", collab.NewUUID(), collab.PatchGraphPayload{
		ProjectID: projID, ExpectedGraphRevision: 0,
		Operations: []collab.GraphOp{{Type: "node.create", NodeID: nodeID, Title: "P906 原生关联任务", Description: "d", Deliverable: "PullRequest"}},
	}, "", nil); err != nil {
		t.Fatalf("graph.patch: %v", err)
	}

	// Real local git root & child worktree + loopback mock alma-server.
	tmp := t.TempDir()
	rootDir := filepath.Join(tmp, "root")
	childDir := filepath.Join(tmp, "child")
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = tmp
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	git("init", "-q", rootDir)
	git("-C", rootDir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "init", "--allow-empty")
	git("-C", rootDir, "worktree", "add", "-q", "-b", "p906", childDir)
	rootWSID, childWSID, chatID := "ws-r", "ws-c", "chat-r"
	wsList := []api.Workspace{{ID: rootWSID, Name: "Root", Path: rootDir}, {ID: childWSID, Name: "Child", Path: childDir, IsWorktree: true, ParentWorkspaceID: &rootWSID}}
	threads := []api.Thread{{ID: chatID, Title: "P906", WorkspaceID: &childWSID}}
	almaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/workspaces":
			_ = json.NewEncoder(w).Encode(wsList)
		case "/api/threads":
			_ = json.NewEncoder(w).Encode(threads)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer almaSrv.Close()

	a, tt, waitFor := newP903Harness(t, 1440, 1200)
	a.client = api.NewClient(almaSrv.URL)
	a.collab.native.panelInput = kestrel
	a.collab.native.clientOpts = opts
	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("student connect failed")
	}
	a.collab.native.userName, a.collab.native.password = sUser, sPass
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil && a.collab.native.ws.summaryLoaded }) {
		t.Fatal("student login failed")
	}

	// Verify real Association endpoint returns exact user/project/task without any web bridge.
	assoc, err := a.collab.native.session.Client.Association(ctx, projID, nodeID)
	if err != nil || assoc.UserID != studentID || assoc.ProjectID != projID || assoc.TaskID == nil || *assoc.TaskID != nodeID {
		t.Fatalf("unexpected real Association: %+v err=%v", assoc, err)
	}
	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "tasks", TaskID: nodeID, Filter: "active", DeadlineFilter: "all"})
	if !waitFor(func() bool { return a.collab.native.ws.syncState.Phase == collab.SyncLive }) {
		t.Fatal("student project sync did not become live")
	}
	tt.Frame()
	if !waitFor(func() bool { return a.collab.native.ws.task.detail != nil }) {
		t.Fatalf("student task detail did not load: err=%s", a.collab.native.ws.task.errText)
	}

	// Bind local child worktree natively.
	a.collabOpenLocalWorkspaceLink(projID, nodeID)
	if !waitFor(func() bool { return a.collab.links.flow != nil && len(a.collab.links.flow.spaces) == 2 }) {
		t.Fatal("real workspaces did not load")
	}
	tt.Frame()
	if err := tt.Click("选择工作区 · " + childWSID); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.tree.Workspace == childWSID && !a.collab.links.flow.busy
	}) {
		t.Fatal("real child worktree inspect failed")
	}
	tt.Frame()
	if err := tt.Click("关联此工作区"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("确认操作"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && strings.Contains(a.collab.links.flow.notice, "已更新")
	}) {
		t.Fatal("real worktree bind failed")
	}

	// Teacher removes student -> real Association denied & live SSE revokes flow.
	snap, err := teacher.Client.Snapshot(ctx, projID)
	if err != nil {
		t.Fatalf("teacher snapshot: %v", err)
	}
	var gen collab.Int64 = 1
	for _, rm := range snap.RemovableMembers {
		if rm.UserID == studentID {
			gen = rm.Generation
		}
	}
	if err := teacher.Client.ExecuteCommand(ctx, "project.member.remove", collab.NewUUID(), map[string]any{
		"projectId": projID, "userId": studentID, "expectedGeneration": gen,
	}, "", nil); err != nil {
		t.Fatalf("project.member.remove: %v", err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow == nil && a.collab.native.ws.syncState.Phase == collab.SyncRevoked
	}) {
		t.Fatalf("expected member removal to revoke sync & drop flow: flow=%v phase=%s", a.collab.links.flow, a.collab.native.ws.syncState.Phase)
	}
	if _, err := a.collab.native.session.Client.Association(ctx, projID, nodeID); err == nil {
		t.Fatal("expected Association to fail after member removal")
	}
	if collabWebViewsCreated.Load() != 0 || htmlHits.Load() != 0 {
		t.Fatalf("webviews=%d htmlHits=%d", collabWebViewsCreated.Load(), htmlHits.Load())
	}
	fmt.Printf("PASS TestCollabP906RealKestrelAssociationRebindRevokeAndWorktree: revoked=true worktreeBound=true webviews=0 htmlHits=0\n")
}

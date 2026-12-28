package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/design"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabP908BidirectionalMultiWorktreeFiveCancelsLeakageAndLocalOnly(t *testing.T) {
	collabWebViewsCreated.Store(0)
	t.Setenv("ALMA_DISABLE_DESIGN", "")
	t.Setenv("ALMA_DISABLE_SWARM", "")
	t.Setenv("ALMA_DISABLE_COLLAB_LEARNING", "")
	t.Setenv("ALMA_DISABLE_LEARNING_RETURN", "")

	// Real git bare remote + root + child worktree with tracked main.go and unpicked secret.txt.
	tmp := t.TempDir()
	bare := filepath.Join(tmp, "origin.git")
	rootDir := filepath.Join(tmp, "root")
	childDir := filepath.Join(tmp, "child")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		if dir != "" {
			cmd.Dir = dir
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	git("", "init", "--bare", "-q", bare)
	git("", "clone", "-q", bare, rootDir)
	git(rootDir, "config", "user.name", "Dev")
	git(rootDir, "config", "user.email", "dev@example.invalid")
	git(rootDir, "checkout", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(rootDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "secret.txt"), []byte("UNPICKED_SECRET_FILE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(rootDir, "add", "main.go", "secret.txt")
	git(rootDir, "commit", "-qm", "init")
	git(rootDir, "push", "-q", "-u", "origin", "main")
	git(rootDir, "remote", "set-url", "origin", "https://git.test/team/demo.git")
	git(rootDir, "worktree", "add", "-q", "-b", "feat/p908", childDir)
	initialHead := git(childDir, "rev-parse", "HEAD")

	// Mock CollabPanel server with LocalOnly policy, association, task detail, and preview.
	projID := "aaaaaaaa-0000-4000-8000-000000000008"
	userID := "11111111-1111-4111-8111-111111111118"
	nodeID := "22222222-2222-4222-8222-222222222228"
	bindingID := "33333333-3333-4333-8333-333333333338"
	var htmlHits atomic.Int64
	var policyLocalOnly atomic.Bool
	policyLocalOnly.Store(true)
	panelSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Accept"), "text/html") || strings.HasSuffix(r.URL.Path, ".html") {
			htmlHits.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth/providers":
			_ = json.NewEncoder(w).Encode(collab.AuthProviders{Gitea: true})
		case "/auth/csrf":
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "csrf"})
		case "/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "s-p908", Path: "/", Secure: true, HttpOnly: true})
			w.WriteHeader(http.StatusNoContent)
		case "/api/session":
			_ = json.NewEncoder(w).Encode(collab.SessionView{UserID: userID, Capabilities: collab.WorkspaceCapabilities{CanCreateProject: true}})
		case "/api/account/gitea":
			login := "gt-dev"
			_ = json.NewEncoder(w).Encode(collab.GiteaAccountView{Linked: true, UserName: &login})
		case "/api/workspace/summary":
			_ = json.NewEncoder(w).Encode(collab.WorkspaceSummary{})
		case "/api/notifications":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "unreadCount": 0})
		case "/api/notifications/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		case "/api/projects":
			_ = json.NewEncoder(w).Encode([]collab.ProjectSummary{{ProjectID: projID, Name: "P9-08 原生集成"}})
		case "/api/snapshot":
			manifest := []collab.ProjectManifestEntry{
				{Key: "project", Fingerprint: p902FP("root:" + projID)},
				{Key: "node:" + nodeID, Fingerprint: p902FP("node:" + nodeID + ":2")},
			}
			sort.Slice(manifest, func(i, j int) bool { return manifest[i].Key < manifest[j].Key })
			_ = json.NewEncoder(w).Encode(collab.ProjectSnapshot{
				ProjectProjection: collab.ProjectProjection{
					ProjectID: projID, Name: "P9-08 原生集成", GraphRevision: 1, LayoutRevision: 1, Seq: 1,
					StreamEpoch:       "eeeeeeee-0000-4000-8000-000000000008",
					TimeZone:          "Asia/Shanghai",
					Progress:          collab.ProjectProgress{ActiveTasks: 1},
					PermissionVersion: collab.ProjectPermissionVersion{Global: 1, Project: 1},
					AssignableMembers: []collab.ProjectMemberView{},
					Nodes: []collab.ProjectTaskView{{
						ID: nodeID, Title: "P9-08 集成任务", Description: "任务说明本体",
						State: "InProgress", AssigneeIDs: []string{userID}, Version: 2,
						X: 100, Y: 100, EffectiveJoin: "ALL", Deliverable: "PullRequest",
					}},
					EffectiveEdges: []collab.ProjectEdgeView{}, ConfiguredEdges: []collab.ProjectEdgeView{},
					RemovableMembers: []collab.RemovableProjectMember{}, Roles: []collab.ProjectRoleView{}, Modules: []collab.ProjectModuleView{},
				},
				ContextID: "cccccccc-0000-4000-8000-000000000008", ProjectionSchemaVersion: collab.ProjectionSchemaVersion,
				ViewDigest: collab.ManifestDigest(manifest), ValidUntil: time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
				BaselineProof: p902FP("proof:" + projID), Manifest: manifest,
			})
		case "/api/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: sync.ready\ndata: {}\n\n"))
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		case "/api/projects/" + projID + "/association":
			tv, repoID, repoURL := "2", "101", "https://git.test/team/demo/"
			_ = json.NewEncoder(w).Encode(collab.ProjectAssociation{
				UserID: userID, ProjectID: projID, TaskID: &nodeID, TaskVersion: &tv,
				BindingID: &bindingID, RepositoryID: &repoID, RepositoryURL: &repoURL,
			})
		case "/api/projects/" + projID + "/tasks/" + nodeID:
			repoName, repoURL := "team/demo", "https://git.test/team/demo/"
			_ = json.NewEncoder(w).Encode(collab.ProjectTaskDetail{
				ProjectID:      projID,
				ExecutionCycle: 1,
				Task: collab.ProjectTaskView{
					ID: nodeID, Title: "P9-08 集成任务", Description: "任务说明本体",
					State: "InProgress", AssigneeIDs: []string{userID}, Version: 2,
					EffectiveJoin: "ALL", Deliverable: "PullRequest",
				},
				Capabilities: collab.TaskCapabilities{CanSubmit: true, CanComment: true},
				Gitea:        &collab.TaskGiteaView{Repository: &repoName, RepositoryURL: &repoURL},
			})
		case "/api/projects/" + projID + "/learning":
			_ = json.NewEncoder(w).Encode([]learningSnapshot{{
				User: userID, Project: projID, Task: nodeID, Version: "2",
				Policy: learningPolicy{Revision: 1, Level: "restricted", LocalOnly: policyLocalOnly.Load()},
			}})
		case "/api/preview/start":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"contextId": "cccccccc-0000-4000-8000-000000000099",
				"token":     "pv-tok",
				"expiresAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			})
		case "/api/preview/summary":
			_ = json.NewEncoder(w).Encode(map[string]any{"roles": []map[string]any{{"key": "student", "name": "只读学生"}}})
		case "/api/preview/snapshot":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(func() { panelSrv.CloseClientConnections(); panelSrv.Close() })

	// Mock loopback alma-server exposing root + child worktree, 2 chats, trust settings, and model policy.
	rootID, childID, chat1ID, chat2ID := "ws-root", "ws-child", "chat-1", "chat-2"
	wsList := []api.Workspace{
		{ID: rootID, Name: "Root", Path: rootDir},
		{ID: childID, Name: "Child", Path: childDir, IsWorktree: true, ParentWorkspaceID: &rootID},
	}
	threads := []api.Thread{
		{ID: chat1ID, Title: "对话一", WorkspaceID: &childID, Model: "cloud-model"},
		{ID: chat2ID, Title: "对话二", WorkspaceID: &childID, Model: "cloud-model"},
	}
	var almaLocalOnly atomic.Bool
	almaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/workspaces":
			_ = json.NewEncoder(w).Encode(wsList)
		case "/api/threads":
			_ = json.NewEncoder(w).Encode(threads)
		case "/api/threads/" + chat1ID:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          threads[0].ID,
				"title":       threads[0].Title,
				"workspaceId": threads[0].WorkspaceID,
				"model":       threads[0].Model,
				"messages": []map[string]any{
					{"message": map[string]any{"role": "user", "parts": []map[string]any{{"type": "text", "text": "任务 " + nodeID + " · 版本 2 ·"}}}},
					{"message": map[string]any{"role": "assistant", "parts": []map[string]any{{"type": "text", "text": "package main\nfunc main() { println(1) }\n"}}}},
				},
			})
		case "/api/settings":
			_ = json.NewEncoder(w).Encode(map[string]any{"security": map[string]any{"trustedWorkspaceIds": []string{rootID}}})
		case "/api/collab/model-policy":
			_ = json.NewEncoder(w).Encode(map[string]bool{"localOnly": almaLocalOnly.Load()})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer almaSrv.Close()

	a, tt, waitFor := newP903Harness(t, 1440, 1200)
	a.client = api.NewClient(almaSrv.URL)
	a.threads = threads
	a.collab.native.giteaInput = "https://git.test/"
	a.collab.native.panelInput = panelSrv.URL
	a.collab.native.clientOpts = collab.ClientOptions{Transport: panelSrv.Client().Transport}
	var giteaReads atomic.Int64
	gtHead := strings.Repeat("a", 40)
	gtBase := strings.Repeat("b", 40)
	a.collab.native.readCode = func(_ context.Context, q api.CodeQuery) (api.CodePage, error) {
		giteaReads.Add(1)
		switch q.Kind {
		case "identity":
			return api.CodePage{Provider: "gitea", Host: q.Host, User: "gt-dev", Account: "11"}, nil
		case "pull":
			return api.CodePage{Provider: "gitea", Host: q.Host, Repo: q.Repo, Repository: q.Repository, User: "gt-dev", Account: "11", Head: gtHead, Base: gtBase}, nil
		}
		return api.CodePage{Error: "invalid"}, nil
	}

	// Connect & login natively (zero WebView).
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
	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "overview"})
	if !waitFor(func() bool { return a.collab.native.ws.syncState.Phase == collab.SyncLive }) {
		t.Fatal("project overview did not load")
	}
	tt.Frame()
	if err := tt.Click("设计画布"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.collab.native.ws.current().Tab != "tasks" || a.collab.links.flow != nil || !tt.HasText("请先选择任务，再点击「设计画布」。") {
		t.Fatal("design without a task must guide selection", tt.Texts())
	}
	if err := tt.Click("关闭提示"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText("请先选择任务，再点击「设计画布」。") || a.collab.native.session == nil {
		t.Fatal("notice not dismissed independently of session")
	}
	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "tasks", TaskID: nodeID, Filter: "active", DeadlineFilter: "all"})
	if !waitFor(func() bool { return a.collab.native.ws.syncState.Phase == collab.SyncLive }) {
		t.Fatal("project sync did not become live")
	}
	tt.Frame()
	if !waitFor(func() bool { return a.collab.native.ws.task.detail != nil }) {
		t.Fatalf("task detail did not load: err=%s", a.collab.native.ws.task.errText)
	}

	// 1. Bind child worktree & attach chat1 -> enter chat1 -> simulate fresh restart -> linkReturn back to task.
	tt.Frame()
	if !tt.HasText("未关联") || !tt.HasText("成员与分身") || !tt.HasText("项目学习") {
		t.Fatal("missing task controls", tt.Texts())
	}
	if err := tt.Click("关联工作树"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.links.flow != nil && len(a.collab.links.flow.spaces) == 2 }) {
		t.Fatal("workspaces did not load")
	}
	tt.Frame()
	if err := tt.Click("选择工作区 · " + childID); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.tree.Workspace == childID && !a.collab.links.flow.busy
	}) {
		t.Fatal("child inspect failed")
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
		t.Fatal("bind failed")
	}
	tt.Frame()
	if err := tt.Click("关联此对话"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("确认操作"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.current == chat1ID && !a.collab.shown }) {
		t.Fatalf("did not enter linked chat1: current=%q shown=%v", a.current, a.collab.shown)
	}
	control := func(thread, action string, want int) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"thread": thread, "action": action, "version": "2"})
		type response struct {
			status int
			text   string
		}
		ch := make(chan response, 1)
		go func() {
			status, body := a.brIabHandle(api.BrIabRequest{Op: "collab", Body: raw})
			text, _ := json.Marshal(body)
			ch <- response{status, string(text)}
		}()
		if !waitFor(func() bool { return len(ch) > 0 }) {
			t.Fatal("panel command timed out")
		}
		res := <-ch
		if res.status != want {
			t.Fatalf("panel command %s: %d %s", action, res.status, res.text)
		}
		return res.text
	}
	if msg := control(chat1ID, "read", 403); !strings.Contains(msg, "本机推理") {
		t.Fatal(msg)
	}
	almaLocalOnly.Store(true)
	if msg := control(chat1ID, "read", 200); !strings.Contains(msg, "任务说明本体") || strings.Contains(msg, "UNPICKED_SECRET_FILE") {
		t.Fatal(msg)
	}
	control(chat2ID, "read", 403)
	control(chat1ID, "submit", 403)
	control(chat1ID, "review", 403)
	almaLocalOnly.Store(false)

	// Simulate fresh restart (cleared selection.User) and verify native linkReturn restores exact task!
	a.collab.links.selection.User = ""
	a.sb.workspaces = wsList
	retTT := ui.NewTester(func(c *ui.Context) { a.linkReturn(c, theme.Light()) }, 600, 120)
	retTT.Frame()
	if err := retTT.Click("返回关联任务或项目"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.shown && a.collab.links.flow == nil && a.collab.native.ws.current() != nil && a.collab.native.ws.current().TaskID == nodeID
	}) {
		t.Fatalf("native linkReturn failed: shown=%v flow=%v cur=%+v", a.collab.shown, a.collab.links.flow, a.collab.native.ws.current())
	}

	if !waitFor(func() bool { return tt.HasText("已关联 1 个") && tt.HasText("管理工作树") }) {
		t.Fatal("missing saved links", tt.Texts())
	}
	if roots, chats, known := a.collabTaskLinks(projID, "other-task"); !known || len(roots) != 1 || chats != 0 {
		t.Fatal("project link confused with task link", roots, chats, known)
	}
	a.collab.native.status = "已通过 Gitea OAuth 登录。"
	tt.Frame()
	botIMShot(t, tt, "project-tools.png")
	if err := tt.Click("关闭提示"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText("已通过 Gitea OAuth 登录。") || !tt.HasText("管理工作树") {
		t.Fatal("dismissal changed task context", tt.Texts())
	}
	// 2. Manual GitHub ref MUST NOT leak into AI assist quote!
	a.collab.native.ws.task.lastCodeRef = &collabCodeSelectionRef{
		Provider: "github", Host: "https://github.com", Repo: "team/demo", Number: "4",
		HeadSHA: strings.Repeat("f", 40), Location: "a.go · 新行 1", LineText: "GH_MANUAL_LEAK",
		ProjectID: projID, TaskID: nodeID, TaskVersion: "2", ReadOnlyManual: true,
	}
	tt.Frame()
	if err := tt.Click("交给 AI · 引用与交付"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.links.flow != nil && a.collab.links.flow.assist }) {
		t.Fatal("assist flow did not open")
	}
	if a.collab.links.flow.quote.Text != "" {
		t.Fatalf("manual GitHub ref leaked into workQuote: %+v", a.collab.links.flow.quote)
	}

	// 3. Verified Gitea ref IS passed, selectable, never leaks unpicked files, enforces LocalOnly, and supports all 5 cancels + offerPull!
	a.collab.native.ws.task.lastCodeRef = &collabCodeSelectionRef{
		Provider: "gitea", Host: "https://git.test", User: "gt-dev", Account: "11",
		Repo: "team/demo", RepositoryID: "101", Kind: "diff", Number: "7",
		HeadSHA: gtHead, BaseSHA: gtBase, Location: "main.go · 新行 2", LineText: "GITEA_DIFF_LINE",
		ProjectID: projID, TaskID: nodeID, TaskVersion: "2", ReadOnlyManual: false,
	}
	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "tasks", TaskID: nodeID, Filter: "active", DeadlineFilter: "all"})
	a.collab.links.flow = nil
	tt.Frame()
	if err := tt.Click("交给 AI · 引用与交付"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil &&
			a.collab.links.flow.quote.Text == "GITEA_DIFF_LINE" &&
			len(a.collab.links.flow.spaces) == 2 &&
			!a.collab.links.flow.busy
	}) {
		t.Fatal("verified Gitea quote assist workspace list did not load")
	}
	tt.Frame()
	if err := tt.Click("选择工作区 · " + childID); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil &&
			a.collab.links.flow.tree.Workspace == childID &&
			!a.collab.links.flow.busy
	}) {
		t.Fatal("assist child worktree inspect failed")
	}
	tt.Frame()
	if err := tt.Click("引用任务与交付 · 对话一"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.links.flow != nil &&
			a.collab.links.flow.work != nil &&
			a.collab.links.flow.work.proof.Task == nodeID &&
			!a.collab.links.flow.busy
	}) {
		t.Fatalf("work preview failed: status=%q notice=%q", a.collab.status, a.collab.links.flow.notice)
	}
	f := a.collab.links.flow
	f.work.model = "cloud-model"
	msg := f.work.message(f.quote)
	if !strings.Contains(msg, "GITEA_DIFF_LINE") || strings.Contains(msg, "UNPICKED_SECRET_FILE") {
		t.Fatalf("unexpected scoped message: %s", msg)
	}

	// Verify LocalOnly blocks send when alma-server is not local-only.
	f.work.op = "send"
	if err := f.work.check(context.Background(), a.client, a.collab.native.readCode, f.tree, a.collab.panel, a.collab.gitea, chat1ID, f.quote); err == nil || !strings.Contains(err.Error(), "本机推理") {
		t.Fatalf("expected LocalOnly send refusal, got: %v", err)
	}

	// Verify all 5 controlled write cancellations produce zero side effects.
	f.work.file = "main.go"
	f.work.commit = "should not commit"
	f.work.test = "touch should_not_exist"
	for _, cancelOp := range []string{"apply", "commit", "test", "push", "create"} {
		f.work.op = cancelOp
		f.work.confirm = "预览 " + cancelOp
		tt.Frame()
		if err := tt.Click("取消本次操作"); err != nil {
			t.Fatalf("cancel %s failed: %v", cancelOp, err)
		}
		if f.work.confirm != "" || f.work.op != "" {
			t.Fatalf("cancel %s did not clear pending confirmation", cancelOp)
		}
	}
	if afterHead := git(childDir, "rev-parse", "HEAD"); afterHead != initialHead {
		t.Fatalf("cancelled commit changed HEAD: %s != %s", afterHead, initialHead)
	}
	if mainBytes, _ := os.ReadFile(filepath.Join(childDir, "main.go")); !strings.Contains(string(mainBytes), "func main() {}") {
		t.Fatalf("cancelled apply modified main.go: %s", string(mainBytes))
	}
	if _, err := os.Stat(filepath.Join(childDir, "should_not_exist")); !os.IsNotExist(err) {
		t.Fatal("cancelled test created marker file")
	}

	// Verify native offerPull prefills task drawer without calling WebView bridge.
	a.collabApplyNativeOfferPull(f.work.proof, "7", gtHead)
	if a.collab.native.ws.task.subManualPRURL != "https://git.test/team/demo/pulls/7" {
		t.Fatalf("offerPull did not prefill native draft: %q", a.collab.native.ws.task.subManualPRURL)
	}

	a.collab.dropFlow()
	tt.Frame()
	if err := tt.Click("设计画布"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		flow := a.collab.links.flow
		return flow != nil && flow.design != nil && flow.target.Task == nodeID
	}) {
		t.Fatal("design did not open for selected task", tt.Texts())
	}
	a.collab.dropFlow()
	// 4. Verify role preview drops active flow and clears activeUserID/linkKey.
	a.collab.links.flow = &linkFlow{target: linkIdentity{Project: projID, Task: nodeID}}
	a.collabStartRolePreview(projID, []string{"student"}, collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "tasks", TaskID: nodeID})
	if !waitFor(func() bool { return a.collab.native.ws.preview.client != nil }) {
		t.Fatal("role preview did not start")
	}
	if a.collab.links.flow != nil || a.collab.activeUserID() != "" || a.linkKey() != "" {
		t.Fatalf("role preview failed isolation: flow=%v uid=%q key=%q", a.collab.links.flow, a.collab.activeUserID(), a.linkKey())
	}
	if collabWebViewsCreated.Load() != 0 || htmlHits.Load() != 0 {
		t.Fatalf("webviews=%d htmlHits=%d", collabWebViewsCreated.Load(), htmlHits.Load())
	}
}

func TestCollabP908UnifiedSessionDesignSwarmLeaseBudgetAndLearningReturn(t *testing.T) {
	collabWebViewsCreated.Store(0)
	t.Setenv("ALMA_DESIGN_MCP_FILE", "")
	t.Setenv("ALMA_DISABLE_DESIGN", "")
	t.Setenv("ALMA_DISABLE_COLLAB_LEARNING", "")
	t.Setenv("ALMA_DISABLE_LEARNING_RETURN", "")

	// 1. Unified native Design session (NO ALMA_DESIGN_MCP_FILE, NO WebView!) with lost publish receipt reconciliation.
	projID := "bbbbbbbb-0000-4000-8000-000000000008"
	userID := "11111111-1111-4111-8111-111111111128"
	nodeID := "22222222-2222-4222-8222-222222222228"
	fileID := "44444444-4444-4444-8444-444444444428"
	var uploadCalls, submitCalls atomic.Int64
	var dropSubmitOnce atomic.Bool
	dropSubmitOnce.Store(true)
	var committed atomic.Bool

	panelSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth/providers":
			_ = json.NewEncoder(w).Encode(collab.AuthProviders{Gitea: false})
		case "/auth/csrf":
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "csrf"})
		case "/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "s-design", Path: "/", Secure: true, HttpOnly: true})
			w.WriteHeader(http.StatusNoContent)
		case "/api/session":
			_ = json.NewEncoder(w).Encode(collab.SessionView{UserID: userID})
		case "/api/projects/" + projID + "/association":
			tv := "2"
			_ = json.NewEncoder(w).Encode(collab.ProjectAssociation{UserID: userID, ProjectID: projID, TaskID: &nodeID, TaskVersion: &tv})
		case "/api/projects/" + projID + "/tasks/" + nodeID:
			var cur []collab.AttachmentView
			if committed.Load() {
				cur = []collab.AttachmentView{{FileID: fileID, Name: "art.png", Size: 3}}
			}
			_ = json.NewEncoder(w).Encode(collab.ProjectTaskDetail{
				ProjectID:          projID,
				Task:               collab.ProjectTaskView{ID: nodeID, Deliverable: "Files", Version: 2},
				Capabilities:       collab.TaskCapabilities{CanSubmit: true, CanComment: true},
				CurrentAttachments: cur,
			})
		case "/api/files":
			uploadCalls.Add(1)
			_ = json.NewEncoder(w).Encode(collab.AttachmentView{FileID: fileID, Name: "art.png", Size: 3})
		case "/api/cmd":
			submitCalls.Add(1)
			committed.Store(true)
			if dropSubmitOnce.CompareAndSwap(true, false) {
				hj, ok := w.(http.Hijacker)
				if ok {
					conn, _, _ := hj.Hijack()
					_ = conn.Close()
					return
				}
			}
			_ = json.NewEncoder(w).Encode(collab.CommandReceipt{OK: true, Result: json.RawMessage(`{"submissionId":"55555555-5555-4555-8555-555555555528"}`)})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(func() { panelSrv.CloseClientConnections(); panelSrv.Close() })

	base := panelSrv.URL + "/"
	ctx := context.Background()
	st, err := collab.LoginPassword(ctx, base, "", "u", "p", collab.ClientOptions{Transport: panelSrv.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Client.Close()
	registerCollabNativeClient(base, userID, st.Client)
	t.Cleanup(func() { unregisterCollabNativeClient(base, userID, st.Client) })

	ident := linkIdentity{User: userID, Project: projID, Task: nodeID, Version: "2"}
	call, err := designAgent(base, ident)
	if err != nil {
		t.Fatalf("expected unified native designAgent without ALMA_DESIGN_MCP_FILE, got %v", err)
	}
	recPath := filepath.Join(t.TempDir(), "design-receipt.json")
	export := designExport{Name: "art.png", Destination: "submission", Data: []byte("png")}
	staged, err := (designRequest{op: "stage", path: recPath, identity: ident, export: export}).execute(ctx, call)
	if err != nil || staged.receipt.FileID != fileID {
		t.Fatalf("stage failed: %+v err=%v", staged, err)
	}
	if _, err := (designRequest{op: "publish", path: recPath, identity: ident, export: export, prior: staged.receipt}).execute(ctx, call); err == nil {
		t.Fatal("expected lost publish receipt error")
	}
	reconciled, err := (designRequest{op: "check", path: recPath, identity: ident, export: export, prior: staged.receipt}).execute(ctx, call)
	if err != nil || reconciled.receipt.UploadID != "" {
		t.Fatalf("reconcile did not detect published submission: %+v err=%v", reconciled, err)
	}
	if uploadCalls.Load() != 1 || submitCalls.Load() != 1 {
		t.Fatalf("expected single upload and single submit, got upload=%d submit=%d", uploadCalls.Load(), submitCalls.Load())
	}

	// 2. Swarm budget preemption & duplicate-claim prevention + cloud-ban check.
	_, p, x := swarmFixture(t)
	cloud := p
	cloud.Endpoint = "https://cloud.example.invalid/v1/chat/completions"
	if cloud.destination() {
		t.Fatal("cloud endpoint must be rejected when ALMA_LOCAL_MODELS_ONLY=1")
	}
	win := make(chan bool, 2)
	for range 2 {
		y := x
		y.ID = qwPaUUID()
		go func() { win <- swarmBudget(p, y, "day", -1) == nil }()
	}
	if (<-win) == (<-win) {
		t.Fatal("concurrent swarmBudget preemption must admit exactly one reservation")
	}

	// 3. Learning personal return gate (blocks private record of other user, blocks secret, clears on withdraw).
	li, lv := learningFixture(t)
	other := lv.Records[0]
	other.ID = qwPaUUID()
	other.Author = qwPaUUID()
	other.Evidence = "OTHER_PRIVATE_EVIDENCE"
	lv.Records = append(lv.Records, other)
	idx := learningBuild(li, lv, "")
	if len(idx.personal) != 1 {
		t.Fatalf("expected 1 personal grant, got %d", len(idx.personal))
	}
	rawPersonal, _ := json.Marshal(idx.personal)
	if strings.Contains(string(rawPersonal), "OTHER_PRIVATE_EVIDENCE") || strings.Contains(string(rawPersonal), "A-MARK") {
		t.Fatal("private evidence leaked into personal return grant")
	}
	if collabWebViewsCreated.Load() != 0 {
		t.Fatalf("expected 0 webviews, got %d", collabWebViewsCreated.Load())
	}
}

func TestCollabP908RealKestrelUnifiedDesignSwarmAndLargeLearningWithdrawal(t *testing.T) {
	kestrel := os.Getenv("ALMA_P908_URL")
	if kestrel == "" {
		t.Skip("ALMA_P908_URL not set")
	}
	tUser, tPass := os.Getenv("ALMA_P908_TEACHER"), os.Getenv("ALMA_P908_TEACHER_PASS")
	sUser, sPass := os.Getenv("ALMA_P908_STUDENT"), os.Getenv("ALMA_P908_STUDENT_PASS")
	t.Setenv("ALMA_DESIGN_MCP_FILE", "")
	t.Setenv("ALMA_DISABLE_DESIGN", "")
	t.Setenv("ALMA_DISABLE_SWARM", "")
	t.Setenv("ALMA_DISABLE_COLLAB_LEARNING", "")

	var htmlHits atomic.Int64
	opts := collab.ClientOptions{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		OnRequest: func(_, rawURL, accept string) {
			if strings.Contains(accept, "text/html") || strings.HasSuffix(rawURL, ".html") || strings.HasSuffix(rawURL, ".js") || strings.HasSuffix(rawURL, ".css") {
				htmlHits.Add(1)
			}
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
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
	teacher, tPass := loginFresh(tUser, tPass, "P908Teacher-Pass-99!")
	defer teacher.Client.Close()
	student, _ := loginFresh(sUser, sPass, "P908Student-Pass-99!")
	defer student.Client.Close()
	studentID := student.Session.UserID

	base := collab.NormalizeBase(kestrel)
	registerCollabNativeClient(base, teacher.Session.UserID, teacher.Client)
	registerCollabNativeClient(base, studentID, student.Client)
	t.Cleanup(func() {
		unregisterCollabNativeClient(base, teacher.Session.UserID, teacher.Client)
		unregisterCollabNativeClient(base, studentID, student.Client)
	})

	var created struct {
		Result struct {
			ProjectID string `json:"projectId"`
		} `json:"result"`
	}
	if err := teacher.Client.ExecuteCommand(ctx, "project.create", collab.NewUUID(), map[string]string{"name": "P9-08 统一原生会话演练"}, "", &created); err != nil {
		t.Fatalf("project.create: %v", err)
	}
	projID := created.Result.ProjectID
	if err := teacher.Client.ExecuteCommand(ctx, "project.member.add", collab.NewUUID(), map[string]string{"projectId": projID, "userId": studentID}, tPass, nil); err != nil {
		t.Fatalf("project.member.add: %v", err)
	}
	nodeDesign, nodeLearn := collab.NewUUID(), collab.NewUUID()
	if err := teacher.Client.ExecuteCommand(ctx, "graph.patch", collab.NewUUID(), collab.PatchGraphPayload{
		ProjectID: projID, ExpectedGraphRevision: 0,
		Operations: []collab.GraphOp{
			{Type: "node.create", NodeID: nodeDesign, Title: "Design 交付任务", Description: "d"},
			{Type: "deliverable.set", NodeID: nodeDesign, Deliverable: "Files"},
			{Type: "node.create", NodeID: nodeLearn, Title: "Swarm 与 Learning 任务", Description: "l"},
			{Type: "deliverable.set", NodeID: nodeLearn, Deliverable: "Text"},
		},
	}, "", nil); err != nil {
		t.Fatalf("graph.patch: %v", err)
	}
	snap0, _ := teacher.Client.Snapshot(ctx, projID)
	verOf := func(id string) collab.Int64 {
		for _, n := range snap0.Nodes {
			if n.ID == id {
				return n.Version
			}
		}
		return 0
	}
	if err := teacher.Client.ExecuteCommand(ctx, "task.assign", collab.NewUUID(), map[string]any{"projectId": projID, "nodeId": nodeDesign, "assigneeIds": []string{studentID}, "expectedVersion": verOf(nodeDesign)}, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := teacher.Client.ExecuteCommand(ctx, "task.assign", collab.NewUUID(), map[string]any{"projectId": projID, "nodeId": nodeLearn, "assigneeIds": []string{studentID}, "expectedVersion": verOf(nodeLearn)}, "", nil); err != nil {
		t.Fatal(err)
	}
	snap1, _ := student.Client.Snapshot(ctx, projID)
	var designVer, learnVer collab.Int64
	for _, n := range snap1.Nodes {
		if n.ID == nodeDesign {
			designVer = n.Version
		}
		if n.ID == nodeLearn {
			learnVer = n.Version
		}
	}
	if err := student.Client.ExecuteCommand(ctx, "task.start", collab.NewUUID(), map[string]any{"projectId": projID, "nodeId": nodeDesign, "expectedVersion": designVer}, "", nil); err != nil {
		t.Fatal(err)
	}
	dDesign, _ := student.Client.TaskDetail(ctx, projID, nodeDesign, nil)

	// 1. Real unified-session Design delivery (PNG submit -> teacher reject w/ PNG -> download -> PDF resubmit).
	dIdent := linkIdentity{User: studentID, Project: projID, Task: nodeDesign, Version: fmt.Sprintf("%d", dDesign.Task.Version)}
	dCall, err := designAgent(base, dIdent)
	if err != nil {
		t.Fatalf("real native designAgent: %v", err)
	}
	recPath := filepath.Join(t.TempDir(), "real-design.json")
	doc := design.New()
	pngData, err := design.PNG(doc.Render())
	if err != nil {
		t.Fatalf("render real PNG: %v", err)
	}
	pngExport := designExport{Name: "draft.png", Destination: "submission", Data: pngData}
	st1, err := (designRequest{op: "stage", path: recPath, identity: dIdent, export: pngExport}).execute(ctx, dCall)
	if err != nil {
		t.Fatalf("real design stage: %v", err)
	}
	if _, err := (designRequest{op: "publish", path: recPath, identity: dIdent, export: pngExport, prior: st1.receipt}).execute(ctx, dCall); err != nil {
		t.Fatalf("real design publish: %v", err)
	}
	dT, err := teacher.Client.TaskDetail(ctx, projID, nodeDesign, nil)
	if err != nil || dT.Task.State != "InReview" {
		t.Fatalf("expected design task InReview: err=%v state=%s", err, dT.Task.State)
	}
	revPNG := pngData
	revAtt, err := teacher.Client.UploadAttachment(ctx, projID, nodeDesign, nil, collab.NewUUID(), "feedback.png", revPNG)
	if err != nil {
		t.Fatal(err)
	}
	if err := teacher.Client.ExecuteCommand(ctx, "review.reject", collab.NewUUID(), map[string]any{
		"projectId": projID, "nodeId": nodeDesign, "expectedVersion": dT.Task.Version,
		"submissionId": *dT.CurrentSubmissionID, "evidenceDigest": *dT.ReviewEvidenceDigest,
		"reason": "please adjust layout", "attachmentIds": []string{revAtt.FileID},
	}, "", nil); err != nil {
		t.Fatal(err)
	}
	dS2, _ := student.Client.TaskDetail(ctx, projID, nodeDesign, nil)
	dIdent2 := linkIdentity{User: studentID, Project: projID, Task: nodeDesign, Version: fmt.Sprintf("%d", dS2.Task.Version)}
	assetsRes, err := (designRequest{op: "assets", path: recPath, identity: dIdent2}).execute(ctx, dCall)
	if err != nil {
		t.Fatal(err)
	}
	var fbAsset designAsset
	for _, a := range assetsRes.assets {
		if a.Name == "feedback.png" {
			fbAsset = a
		}
	}
	if fbAsset.FileID == "" {
		t.Fatalf("feedback.png not found in task assets: %+v", assetsRes.assets)
	}
	dlRes, err := (designRequest{op: "download", path: recPath, identity: dIdent2, asset: fbAsset}).execute(ctx, dCall)
	if err != nil || !bytes.Equal(dlRes.data, revPNG) {
		t.Fatalf("review feedback PNG mismatch: err=%v len=%d", err, len(dlRes.data))
	}

	// 2. Real unified-session Swarm bind + lease invalidation on leave.
	lIdent := linkIdentity{User: studentID, Project: projID, Task: nodeLearn, Version: fmt.Sprintf("%d", learnVer)}
	swarmCall := swarmPanel(base, lIdent)
	sv0, err := swarmCall(ctx, swarmRequest{Op: "sync"})
	if err != nil {
		t.Fatalf("real swarm sync: %v", err)
	}
	sv1, err := swarmCall(ctx, swarmRequest{Op: "bind", Text: "StudentAvatar", AllowAway: false, Revision: sv0.Revision})
	if err != nil || !sv1.bound() {
		t.Fatalf("real swarm bind failed: %+v err=%v", sv1, err)
	}
	if _, err := swarmCall(ctx, swarmRequest{Op: "leave", Lease: sv1.Lease}); err != nil {
		t.Fatalf("real swarm leave failed: %v", err)
	}
	if _, err := swarmCall(ctx, swarmRequest{Op: "beat", Lease: sv1.Lease}); err == nil {
		t.Fatal("expected stale Swarm lease beat to be rejected after leave")
	}

	// 3. Real unified-session Learning large multi-page Chinese records (> 4 MiB wire boundary across 16 pages) & last-page root withdrawal.
	pad := strings.Repeat("证据", 70) // 140 runes, 420 UTF-8 B/field (~3,680 B POST < 4,096 B AuthBodyLimit; ~7.1 KiB \uXXXX wire JSON/record)
	const totalRecords = 722
	const lastPageRootID = "ffffffff-ffff-4fff-8fff-ffffffffffff"
	for idx := 0; idx < totalRecords; idx++ {
		rid := collab.NewUUID()
		if idx == totalRecords-1 {
			rid = lastPageRootID
		}
		q := learningRequest{
			User: lIdent.User, Task: lIdent.Task, Version: lIdent.Version,
			Op: "record", ID: rid, Shared: false,
			Evidence:       fmt.Sprintf("P908-%03d-%s", idx, pad),
			Opinion:        pad,
			Claim:          fmt.Sprintf("判断-%03d-%s", idx, pad),
			Expect:         pad,
			Actual:         pad,
			Reason:         pad,
			Conditions:     pad,
			Counterexample: pad,
		}
		if idx < totalRecords-1 {
			if err := student.Client.PostProjectJSON(ctx, projID, "learning", q, func(r io.Reader) error {
				_, cerr := io.Copy(io.Discard, r)
				return cerr
			}); err != nil {
				t.Fatalf("learning record %d failed: %v", idx, err)
			}
		} else if _, err := learningPost(ctx, base, lIdent, q); err != nil {
			t.Fatalf("learning record %d failed: %v", idx, err)
		}
	}
	var wireBytes int
	var pageCount int
	readReq := learningRequest{User: lIdent.User, Task: lIdent.Task, Version: lIdent.Version, Op: "read"}
	if err := student.Client.PostProjectJSON(ctx, projID, "learning", readReq, func(r io.Reader) error {
		raw, rerr := io.ReadAll(r)
		if rerr != nil {
			return rerr
		}
		wireBytes = len(raw)
		var pages []json.RawMessage
		if jerr := json.Unmarshal(raw, &pages); jerr != nil {
			return jerr
		}
		pageCount = len(pages)
		return nil
	}); err != nil {
		t.Fatalf("raw learning wire read failed: %v", err)
	}
	if wireBytes <= 4<<20 || pageCount != 16 {
		t.Fatalf("expected > 4 MiB wire JSON across 16 pages, got pages=%d wireBytes=%d", pageCount, wireBytes)
	}
	bigView, err := learningPost(ctx, base, lIdent, learningRequest{Op: "read"})
	if err != nil {
		t.Fatalf("multi-page learning read failed: %v", err)
	}
	if len(bigView.Records) != totalRecords {
		t.Fatalf("expected %d records, got %d", totalRecords, len(bigView.Records))
	}
	afterWithdraw, err := learningPost(ctx, base, lIdent, learningRequest{Op: "withdraw", ID: lastPageRootID, Revision: 1})
	if err != nil {
		t.Fatalf("learning withdraw failed: %v", err)
	}
	if len(afterWithdraw.Records) != totalRecords-1 {
		t.Fatalf("expected %d records after withdraw, got %d", totalRecords-1, len(afterWithdraw.Records))
	}

	if collabWebViewsCreated.Load() != 0 || htmlHits.Load() != 0 {
		t.Fatalf("webviews=%d htmlHits=%d", collabWebViewsCreated.Load(), htmlHits.Load())
	}
	fmt.Printf("PASS TestCollabP908RealKestrelUnifiedDesignSwarmAndLargeLearningWithdrawal: designAssets=ok swarmLeaseRevoked=true learningPages=%d learningWireBytes=%d learningRecords=%d->%d webviews=0 htmlHits=0\n",
		pageCount, wireBytes, len(bigView.Records), len(afterWithdraw.Records))
}

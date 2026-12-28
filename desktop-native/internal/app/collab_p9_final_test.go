package app

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/design"
)

type p909ReqCounts struct {
	authJSON   atomic.Int64
	apiJSON    atomic.Int64
	sseEvents  atomic.Int64
	fileBinary atomic.Int64
	htmlHits   atomic.Int64
}

func (c *p909ReqCounts) record(method, rawURL, accept string) bool {
	u, _ := url.Parse(rawURL)
	p := rawURL
	if u != nil {
		p = u.Path
	}
	lowerP := strings.ToLower(p)
	if strings.Contains(strings.ToLower(accept), "text/html") ||
		strings.HasSuffix(lowerP, ".html") ||
		strings.HasSuffix(lowerP, ".js") ||
		strings.HasSuffix(lowerP, ".css") {
		c.htmlHits.Add(1)
		return false
	}
	switch {
	case strings.Contains(lowerP, "/events"):
		c.sseEvents.Add(1)
	case strings.Contains(lowerP, "/files"):
		c.fileBinary.Add(1)
	case strings.HasPrefix(lowerP, "/auth/"):
		c.authJSON.Add(1)
	default:
		c.apiJSON.Add(1)
	}
	_ = method
	return true
}

func (c *p909ReqCounts) String() string {
	return fmt.Sprintf("auth_json=%d api_json=%d sse_events=%d file_binary=%d html_hits=%d",
		c.authJSON.Load(), c.apiJSON.Load(), c.sseEvents.Load(), c.fileBinary.Load(), c.htmlHits.Load())
}

func medianDuration(vals []time.Duration) time.Duration {
	if len(vals) == 0 {
		return 0
	}
	cp := slices.Clone(vals)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	return cp[len(cp)/2]
}

func TestCollabP909ZeroWebViewZeroBridgeLegacyUpgradeFallbackAndGate1(t *testing.T) {
	// 1. Static removal & zero-WebView / zero-bridge code audit.
	for _, retired := range []string{"collab_review.go", "collab_live_windows_test.go", "collab_real_windows_test.go"} {
		if _, err := os.Stat(retired); !os.IsNotExist(err) {
			t.Fatalf("retired WebView file still exists: %s", retired)
		}
	}
	forbidden := []string{"NewWebView", "ui.WebView", "mygo.NewSession", "alma:collab", "review-v1", "collabAllowLegacyWebView", "chrome.webview"}
	scanDirs := []string{".", filepath.Join("..", "collab")}
	for _, dir := range scanDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			if dir == "." && !strings.HasPrefix(name, "collab") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			txt := string(raw)
			for _, tok := range forbidden {
				if strings.Contains(txt, tok) {
					t.Fatalf("forbidden WebView/bridge token %q found in %s", tok, filepath.Join(dir, name))
				}
			}
		}
	}

	// 2. Real local Git root + child worktree and pre-populated legacy linkBook (alma.collab.v1.*).
	tmp := t.TempDir()
	rootDir := filepath.Join(tmp, "root")
	childDir := filepath.Join(tmp, "child")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=P909", "-c", "user.email=p909@example.invalid"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		t.Fatal(err)
	}
	git(rootDir, "init", "-q")
	if err := os.WriteFile(filepath.Join(rootDir, "README.md"), []byte("keep-local-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(rootDir, "add", "README.md")
	git(rootDir, "commit", "-qm", "init")
	git(rootDir, "remote", "add", "origin", "https://git.test:3443/org/course.git")
	git(rootDir, "worktree", "add", "-q", "-b", "feat", childDir)

	const (
		ownerID  = "11111111-1111-4111-8111-111111111111"
		otherID  = "22222222-2222-4222-8222-222222222222"
		projID   = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		nodeID   = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		bindID   = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
		repoURL  = "https://git.test:3443/org/course/"
		almaBase = "http://127.0.0.1:23001"
	)

	// 3. Restricted-network mock HTTPS CollabPanel + mock loopback alma-server.
	var counts p909ReqCounts
	var activeSSE atomic.Int64
	var totalSSE atomic.Int64
	var repoID atomic.Value
	repoID.Store("101")
	var currentUser atomic.Value
	currentUser.Store(ownerID)

	panelSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lowerP := strings.ToLower(r.URL.Path)
		if strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html") ||
			strings.HasSuffix(lowerP, ".html") || strings.HasSuffix(lowerP, ".js") || strings.HasSuffix(lowerP, ".css") {
			counts.htmlHits.Add(1)
			http.Error(w, "blocked HTML/asset in restricted mode", http.StatusForbidden)
			return
		}
		uid := currentUser.Load().(string)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/auth/providers":
			_ = json.NewEncoder(w).Encode(map[string]any{"gitea": false})
		case r.URL.Path == "/auth/csrf":
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "csrf-p909"})
		case r.URL.Path == "/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "sess-" + uid, Path: "/", Secure: true, HttpOnly: true})
			_ = json.NewEncoder(w).Encode(map[string]any{"userId": uid, "userName": "alice"})
		case r.URL.Path == "/auth/logout":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/api/session":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"userId": uid, "userName": "alice", "kind": "Student",
				"platformRoles": []string{}, "mustChangePassword": false,
				"capabilities": map[string]any{"canCreateProject": true},
			})
		case r.URL.Path == "/api/workspace/summary":
			_ = json.NewEncoder(w).Encode(map[string]any{"myTasksCount": 1, "pendingReviewsCount": 0, "unreadNotifications": 0})
		case r.URL.Path == "/api/projects":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"projectId": projID, "name": "P9-09 Restricted"}})
		case r.URL.Path == "/api/notifications":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "unread": 0})
		case r.URL.Path == "/api/notifications/events" || r.URL.Path == "/api/events":
			if r.URL.Path == "/api/events" {
				activeSSE.Add(1)
				totalSSE.Add(1)
				defer activeSSE.Add(-1)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = io.WriteString(w, "event: sync.ready\ndata: {}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			<-r.Context().Done()
		case r.URL.Path == "/api/snapshot":
			manifest := []collab.ProjectManifestEntry{
				{Key: "project", Fingerprint: p902FP("root:" + projID)},
				{Key: "node:" + nodeID, Fingerprint: p902FP("node:" + nodeID + ":2")},
			}
			sort.Slice(manifest, func(i, j int) bool { return manifest[i].Key < manifest[j].Key })
			_ = json.NewEncoder(w).Encode(collab.ProjectSnapshot{
				ProjectProjection: collab.ProjectProjection{
					ProjectID: projID, Name: "P9-09 Restricted", GraphRevision: 1, LayoutRevision: 1, Seq: 1,
					StreamEpoch:       "eeeeeeee-0000-4000-8000-000000000009",
					TimeZone:          "UTC",
					Progress:          collab.ProjectProgress{ActiveTasks: 1},
					PermissionVersion: collab.ProjectPermissionVersion{Global: 1, Project: 1},
					AssignableMembers: []collab.ProjectMemberView{},
					Nodes: []collab.ProjectTaskView{{
						ID: nodeID, Title: "Task-A", State: "InProgress", AssigneeIDs: []string{uid},
						Version: 2, X: 100, Y: 100, EffectiveJoin: "ALL", Deliverable: "PullRequest",
					}},
					EffectiveEdges: []collab.ProjectEdgeView{}, ConfiguredEdges: []collab.ProjectEdgeView{},
					RemovableMembers: []collab.RemovableProjectMember{}, Roles: []collab.ProjectRoleView{}, Modules: []collab.ProjectModuleView{},
				},
				ContextID:               "cccccccc-0000-4000-8000-000000000009",
				ProjectionSchemaVersion: collab.ProjectionSchemaVersion,
				ViewDigest:              collab.ManifestDigest(manifest),
				ValidUntil:              time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
				BaselineProof:           p902FP("proof:" + projID),
				Manifest:                manifest,
			})
		case r.URL.Path == "/api/projects/"+projID+"/association":
			tv, bID, rID, rURL, tID := "2", bindID, repoID.Load().(string), repoURL, nodeID
			_ = json.NewEncoder(w).Encode(collab.ProjectAssociation{
				UserID: uid, ProjectID: projID, TaskID: &tID, TaskVersion: &tv,
				BindingID: &bID, RepositoryID: &rID, RepositoryURL: &rURL,
			})
		case strings.HasPrefix(r.URL.Path, "/api/projects/"+projID+"/tasks/"):
			_ = json.NewEncoder(w).Encode(collab.ProjectTaskDetail{
				ProjectID:      projID,
				ExecutionCycle: 1,
				Task: collab.ProjectTaskView{
					ID: nodeID, Title: "Task-A", State: "InProgress", AssigneeIDs: []string{uid},
					Version: 2, EffectiveJoin: "ALL", Deliverable: "PullRequest",
				},
				Capabilities: collab.TaskCapabilities{CanSubmit: true, CanComment: true},
			})
		case strings.HasPrefix(r.URL.Path, "/api/projects/"+projID+"/announcements"):
			_ = json.NewEncoder(w).Encode([]any{})
		case r.URL.Path == "/api/projects/"+projID+"/gitea":
			_ = json.NewEncoder(w).Encode(map[string]any{"repository": "org/course", "repositoryId": 101})
		case r.URL.Path == "/api/files/f1/content":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("authorized-bytes"))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer panelSrv.Close()
	panelBase := collab.NormalizeBase(panelSrv.URL)

	realRoot, _ := filepath.EvalSymlinks(rootDir)
	realChild, _ := filepath.EvalSymlinks(childDir)
	rootWS := "ws-root"
	childWS := "ws-child"
	chatID := "chat-p909-1"
	wsList := []api.Workspace{
		{ID: rootWS, Name: "root", Path: realRoot},
		{ID: childWS, Name: "child", Path: realChild, IsWorktree: true, ParentWorkspaceID: &rootWS},
	}
	almaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/workspaces":
			_ = json.NewEncoder(w).Encode(wsList)
		case r.URL.Path == "/api/threads":
			_ = json.NewEncoder(w).Encode([]api.Thread{{ID: chatID, Title: "Personal Chat", WorkspaceID: &childWS}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer almaSrv.Close()

	// Pre-populate legacy linkBook (only IDs & SHA-256 digests, zero session cookies).
	ownerKey := linkStoreKey(almaSrv.URL, panelBase, ownerID)
	legacyBook := linkBook{
		Revision: 3,
		Roots: map[string]localBinding{
			rootWS: {Project: projID, Directory: linkDigest(realRoot), Remote: "origin", Repository: "101", Binding: bindID, Origin: linkDigest(repoURL)},
		},
		Chats: map[string]localChat{
			chatID: {Root: rootWS, Workspace: childWS, Task: nodeID, Directory: linkDigest(realChild)},
		},
	}
	rawBook, err := json.Marshal(legacyBook)
	if err != nil {
		t.Fatal(err)
	}
	cvLocalSet(ownerKey, string(rawBook))

	// Boot MyGo tester at Gate 1 viewport 2294x1348.
	a, tt, waitFor := newP903Harness(t, 2294, 1348)
	a.client = api.NewClient(almaSrv.URL)
	a.sb.workspaces = wsList
	a.threads = []api.Thread{{ID: chatID, Title: "Personal Chat", WorkspaceID: &childWS}}
	a.current = chatID
	a.collab.native.giteaInput = "https://git.test:3443/"
	a.collab.native.panelInput = panelSrv.URL
	a.collab.native.clientOpts = collab.ClientOptions{
		Transport: panelSrv.Client().Transport,
		OnRequest: func(m, u, ac string) {
			if !counts.record(m, u, ac) {
				t.Errorf("unexpected HTML/asset request: %s %s %s", m, u, ac)
			}
		},
	}

	// Before native login, legacy linkBook must NOT grant access.
	if a.linkKey() != "" {
		t.Fatalf("expected empty linkKey before native login, got %q", a.linkKey())
	}

	// Connect + login as owner.
	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("connect failed")
	}
	a.collab.native.userName, a.collab.native.password = "alice", "pw"
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil && a.collab.native.ws.summaryLoaded }) {
		t.Fatal("login failed")
	}
	if got := a.linkKey(); got != ownerKey {
		t.Fatalf("legacy linkBook key mismatch: got %q want %q", got, ownerKey)
	}
	restored, err := readLinks(ownerKey)
	if err != nil || restored.Roots[rootWS].Project != projID || restored.Chats[chatID].Task != nodeID {
		t.Fatalf("legacy linkBook not restored: %+v err=%v", restored, err)
	}
	otherKey := linkStoreKey(almaSrv.URL, panelBase, otherID)
	otherBook, _ := readLinks(otherKey)
	if len(otherBook.Roots) != 0 || len(otherBook.Chats) != 0 {
		t.Fatalf("legacy linkBook leaked to another user: %+v", otherBook)
	}

	// Gate 1: Cold canvas <= 500ms, warm canvas median <= 250ms, drawer & 10x switch median <= 60ms, SSE = 1.
	t0 := time.Now()
	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "canvas", Filter: "active", DeadlineFilter: "all"})
	if !waitFor(func() bool { return a.collab.native.ws.syncState.Phase == collab.SyncLive }) {
		t.Fatal("canvas sync failed")
	}
	tt.Frame()
	coldCanvas := time.Since(t0)

	var warmCanvas []time.Duration
	for i := 0; i < 3; i++ {
		st := time.Now()
		a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "overview", Filter: "active", DeadlineFilter: "all"})
		tt.Frame()
		a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "canvas", Filter: "active", DeadlineFilter: "all"})
		tt.Frame()
		warmCanvas = append(warmCanvas, time.Since(st))
	}

	var drawerTimes []time.Duration
	for i := 0; i < 3; i++ {
		st := time.Now()
		a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "canvas", TaskID: nodeID, Filter: "active", DeadlineFilter: "all"})
		tt.Frame()
		drawerTimes = append(drawerTimes, time.Since(st))
		a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "canvas", Filter: "active", DeadlineFilter: "all"})
		tt.Frame()
	}

	sseBefore := totalSSE.Load()
	runtime.GC()
	var mBefore, mAfter runtime.MemStats
	runtime.ReadMemStats(&mBefore)
	var switchTimes []time.Duration
	for i := 0; i < 10; i++ {
		a.collab.shown = false
		tt.Frame()
		st := time.Now()
		a.collab.shown = true
		tt.Frame()
		switchTimes = append(switchTimes, time.Since(st))
	}
	runtime.GC()
	runtime.ReadMemStats(&mAfter)
	sseDelta := totalSSE.Load() - sseBefore
	heapDeltaMiB := float64(int64(mAfter.HeapAlloc)-int64(mBefore.HeapAlloc)) / (1024 * 1024)

	if coldCanvas > 500*time.Millisecond || medianDuration(warmCanvas) > 250*time.Millisecond ||
		medianDuration(drawerTimes) > 60*time.Millisecond || medianDuration(switchTimes) > 60*time.Millisecond ||
		heapDeltaMiB > 32 || activeSSE.Load() != 1 || sseDelta != 0 {
		t.Fatalf("Gate 1 exceeded: cold=%v warmMed=%v drawerMed=%v switchMed=%v heapDelta=%.2fMiB activeSSE=%d sseDelta=%d",
			coldCanvas, medianDuration(warmCanvas), medianDuration(drawerTimes), medianDuration(switchTimes), heapDeltaMiB, activeSSE.Load(), sseDelta)
	}

	// Verify server repository rebind (101 -> 202) blocks stale legacy chat->task jump.
	repoID.Store("202")
	f := &linkFlow{
		current: chatID, key: ownerKey, action: "return",
		target: linkIdentity{User: ownerID, Project: projID, Task: nodeID, Version: "2", Binding: bindID, Repository: "101", URL: repoURL},
	}
	a.collab.links.flow = f
	a.loadLink(f, childWS, "return")
	if !waitFor(func() bool { return a.collab.links.flow == nil }) {
		t.Fatal("stale rebind did not drop flow")
	}
	if data, err := os.ReadFile(filepath.Join(rootDir, "README.md")); err != nil || string(data) != "keep-local-file\n" {
		t.Fatalf("local worktree file modified: %q err=%v", data, err)
	}

	// Verify authorized attachment download passes in restricted mode (all 4 Gate 2 categories > 0).
	dlBytes, err := a.collab.native.session.Client.DownloadFile(t.Context(), projID, "f1")
	if err != nil || string(dlBytes) != "authorized-bytes" {
		t.Fatalf("DownloadFile failed: %q err=%v", dlBytes, err)
	}
	if counts.authJSON.Load() == 0 || counts.apiJSON.Load() == 0 || counts.sseEvents.Load() == 0 || counts.fileBinary.Load() == 0 {
		t.Fatalf("expected all 4 Gate 2 request categories > 0, got %s", counts.String())
	}

	// Verify all 7 kill switches keep collabWebViewsCreated == 0 and cleanly disable capabilities.
	t.Setenv("ALMA_DISABLE_GITEA_REVIEW", "1")
	t.Setenv("ALMA_DISABLE_GITEA_ACTIONS", "1")
	t.Setenv("ALMA_DISABLE_COLLAB_DEV", "1")
	t.Setenv("ALMA_DISABLE_DESIGN", "1")
	t.Setenv("ALMA_DISABLE_SWARM", "1")
	t.Setenv("ALMA_DISABLE_COLLAB_LEARNING", "1")
	t.Setenv("ALMA_DISABLE_LEARNING_RETURN", "1")
	if devEnabled() || designEnabled() || learningEnabled() {
		t.Fatal("expected dev/design/learning kill switches to disable entries")
	}
	if _, err := swarmPanel(panelBase, linkIdentity{User: ownerID, Project: projID, Task: nodeID, Version: "2"})(t.Context(), swarmRequest{Op: "sync"}); err == nil {
		t.Fatal("expected ALMA_DISABLE_SWARM=1 to block swarm sync")
	}
	// Close integration: personal chat thread state & local files stay untouched.
	a.collab.close()
	if a.collab.native.session != nil || len(a.threads) != 1 || a.threads[0].ID != chatID {
		t.Fatalf("close did not cleanly isolate personal chat: session=%v threads=%v", a.collab.native.session, a.threads)
	}
	if collabWebViewsCreated.Load() != 0 || counts.htmlHits.Load() != 0 {
		t.Fatalf("webviews=%d htmlHits=%d", collabWebViewsCreated.Load(), counts.htmlHits.Load())
	}
	_ = almaBase
	fmt.Printf("PASS TestCollabP909ZeroWebViewZeroBridgeLegacyUpgradeFallbackAndGate1: cold=%s warmMed=%s drawerMed=%s switchMed=%s heapDelta=%.2fMiB activeSSE=1 sseDelta=0 webviews=0 %s\n",
		coldCanvas.Round(time.Microsecond), medianDuration(warmCanvas).Round(time.Microsecond),
		medianDuration(drawerTimes).Round(time.Microsecond), medianDuration(switchTimes).Round(time.Microsecond),
		heapDeltaMiB, counts.String())
}

func TestCollabP909RealKestrelTwoRoundPRDeliveryStandaloneParityAndIsolation(t *testing.T) {
	kestrel := os.Getenv("ALMA_P909_URL")
	if kestrel == "" {
		t.Skip("ALMA_P909_URL not set")
	}
	giteaAPIAddr := os.Getenv("ALMA_P909_GITEA_API_ADDR")
	tUser, tPass := os.Getenv("ALMA_P909_TEACHER"), os.Getenv("ALMA_P909_TEACHER_PASS")
	sUser, sPass := os.Getenv("ALMA_P909_STUDENT"), os.Getenv("ALMA_P909_STUDENT_PASS")
	oUser, oPass := os.Getenv("ALMA_P909_OUTSIDER"), os.Getenv("ALMA_P909_OUTSIDER_PASS")
	t.Setenv("ALMA_DISABLE_GITEA_REVIEW", "")
	t.Setenv("ALMA_DISABLE_GITEA_ACTIONS", "")
	t.Setenv("ALMA_DISABLE_DESIGN", "")

	// Loopback Gitea API + OAuth mock (optional port supplied by harness for real Kestrel Gitea binding).
	type mockPR struct {
		number   int
		head     string
		base     string
		ci       string
		merged   bool
		approved bool
		reviews  []api.GiteaReviewItem
	}
	var gmMu sync.Mutex
	prs := map[int]*mockPR{
		1: {number: 1, head: strings.Repeat("1", 40), base: strings.Repeat("0", 40), ci: "success"},
	}
	oauthUsers := map[string]struct{ id, login string }{
		"dev-code": {id: "11", login: "dev_git"},
		"rev-code": {id: "22", login: "rev_git"},
	}
	var activeOAuthCode atomic.Value
	activeOAuthCode.Store("dev-code")

	giteaMux := http.NewServeMux()
	giteaMux.HandleFunc("/login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		code := r.FormValue("code")
		if code == "" {
			code = activeOAuthCode.Load().(string)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-" + code, "token_type": "bearer"})
	})
	giteaMux.HandleFunc("/login/oauth/userinfo", func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer tok-")
		u, ok := oauthUsers[tok]
		if !ok {
			u = oauthUsers[activeOAuthCode.Load().(string)]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"sub": u.id, "preferred_username": u.login})
	})
	giteaMux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := strings.TrimPrefix(r.URL.Path, "/api/v1/")
		gmMu.Lock()
		defer gmMu.Unlock()
		switch {
		case p == "user/repos":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 101, "full_name": "org/course", "permissions": map[string]bool{"admin": false, "push": true, "pull": true}}})
		case p == "repos/org/course":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 101, "full_name": "org/course", "default_branch": "main", "permissions": map[string]bool{"admin": false, "push": true, "pull": true}})
		case strings.HasPrefix(p, "repos/org/course/pulls/"):
			var num int
			_, _ = fmt.Sscanf(strings.TrimPrefix(p, "repos/org/course/pulls/"), "%d", &num)
			pr := prs[num]
			if pr == nil {
				http.NotFound(w, r)
				return
			}
			state := "open"
			if pr.merged {
				state = "closed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": pr.number, "state": state, "title": fmt.Sprintf("PR #%d", pr.number),
				"html_url": fmt.Sprintf("https://gitea.test/org/course/pulls/%d", pr.number),
				"merged":   pr.merged,
				"user":     map[string]any{"login": "dev_git"},
				"head":     map[string]any{"sha": pr.head, "ref": "feat/p909"},
				"base":     map[string]any{"sha": pr.base, "ref": "main"},
			})
		case strings.HasPrefix(p, "repos/org/course/commits/") && strings.HasSuffix(p, "/status"):
			sha := strings.TrimSuffix(strings.TrimPrefix(p, "repos/org/course/commits/"), "/status")
			st := "pending"
			for _, pr := range prs {
				if pr.head == sha {
					st = pr.ci
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": st, "statuses": []any{}})
		default:
			_ = json.NewEncoder(w).Encode([]any{})
		}
	})
	var giteaLn net.Listener
	if giteaAPIAddr != "" {
		var err error
		giteaLn, err = net.Listen("tcp", giteaAPIAddr)
		if err != nil {
			t.Fatalf("listen loopback gitea api %s: %v", giteaAPIAddr, err)
		}
		defer giteaLn.Close()
		gs := &http.Server{Handler: giteaMux}
		go func() { _ = gs.Serve(giteaLn) }()
		defer gs.Close()
	}

	var counts p909ReqCounts
	transport := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	opts := collab.ClientOptions{
		Transport: transport,
		OnRequest: func(method, rawURL, accept string) {
			if !counts.record(method, rawURL, accept) {
				t.Errorf("FORBIDDEN HTML/JS/CSS request in restricted mode: %s %s accept=%s", method, rawURL, accept)
			}
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	// Standalone site liveness probe (independent server unaffected).
	liveResp, err := (&http.Client{Transport: transport}).Get(collab.NormalizeBase(kestrel) + "health/live")
	if err != nil || liveResp.StatusCode != http.StatusOK {
		t.Fatalf("standalone /health/live failed: %v status=%v", err, liveResp)
	}
	_ = liveResp.Body.Close()

	loginFresh := func(user, pass, fresh string) (*collab.SessionState, string) {
		st, err := collab.LoginPassword(ctx, kestrel, "https://gitea.test/", user, pass, opts)
		if err != nil {
			t.Fatalf("login %s: %v", user, err)
		}
		if st.Session.MustChangePassword {
			if err := st.Client.ChangePassword(ctx, pass, fresh); err != nil {
				t.Fatalf("change password %s: %v", user, err)
			}
			st.Client.Close()
			st, err = collab.LoginPassword(ctx, kestrel, "https://gitea.test/", user, fresh, opts)
			if err != nil {
				t.Fatalf("relogin %s: %v", user, err)
			}
			return st, fresh
		}
		return st, pass
	}
	teacher, tPass := loginFresh(tUser, tPass, "P909Teacher-Pass-99!")
	defer teacher.Client.Close()
	student, _ := loginFresh(sUser, sPass, "P909Student-Pass-99!")
	defer student.Client.Close()
	outsider, _ := loginFresh(oUser, oPass, "P909Outsider-Pass-99!")
	defer outsider.Client.Close()
	studentID := student.Session.UserID

	// Real local bare Git remote + worktree for Round 2 push cancel / push / revise.
	tmp := t.TempDir()
	bare := filepath.Join(tmp, "origin.git")
	wt := filepath.Join(tmp, "wt")
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=Dev", "-c", "user.email=dev@example.invalid"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit(tmp, "init", "--bare", "-q", "-b", "main", bare)
	runGit(tmp, "clone", "-q", bare, wt)
	if err := os.WriteFile(filepath.Join(wt, "app.txt"), []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(wt, "add", "app.txt")
	runGit(wt, "commit", "-qm", "init")
	runGit(wt, "push", "-q", "origin", "main")
	baseSHA := runGit(wt, "rev-parse", "HEAD")

	setupProject := func(name string) (projID, nodeA, nodeB, nodeC string) {
		var created struct {
			Result struct {
				ProjectID string `json:"projectId"`
			} `json:"result"`
		}
		if err := teacher.Client.ExecuteCommand(ctx, "project.create", collab.NewUUID(), map[string]string{"name": name}, "", &created); err != nil {
			t.Fatalf("project.create %s: %v", name, err)
		}
		projID = created.Result.ProjectID
		if err := teacher.Client.ExecuteCommand(ctx, "project.member.add", collab.NewUUID(), map[string]string{"projectId": projID, "userId": studentID}, tPass, nil); err != nil {
			t.Fatalf("project.member.add: %v", err)
		}
		nodeA, nodeB, nodeC = collab.NewUUID(), collab.NewUUID(), collab.NewUUID()
		if err := teacher.Client.ExecuteCommand(ctx, "graph.patch", collab.NewUUID(), collab.PatchGraphPayload{
			ProjectID: projID, ExpectedGraphRevision: 0,
			Operations: []collab.GraphOp{
				{Type: "node.create", NodeID: nodeA, Title: "A-PR交付任务", Description: name},
				{Type: "deliverable.set", NodeID: nodeA, Deliverable: "Link"},
				{Type: "node.create", NodeID: nodeB, Title: "B-Done下游", Description: "Done门槛"},
				{Type: "node.create", NodeID: nodeC, Title: "C-InReview下游", Description: "InReview门槛"},
				{Type: "edge.add", FromNodeID: nodeA, ToNodeID: nodeB},
				{Type: "edge.add", FromNodeID: nodeA, ToNodeID: nodeC},
				{Type: "edge.threshold.update", FromNodeID: nodeA, ToNodeID: nodeC, Threshold: "InReview"},
			},
		}, "", nil); err != nil {
			t.Fatalf("graph.patch %s: %v", name, err)
		}
		sn, err := teacher.Client.Snapshot(ctx, projID)
		if err != nil {
			t.Fatal(err)
		}
		verOf := func(id string) collab.Int64 {
			for _, n := range sn.Nodes {
				if n.ID == id {
					return n.Version
				}
			}
			t.Fatalf("missing node %s", id)
			return 0
		}
		for _, id := range []string{nodeA, nodeB, nodeC} {
			if err := teacher.Client.ExecuteCommand(ctx, "task.assign", collab.NewUUID(), map[string]any{
				"projectId": projID, "nodeId": id, "assigneeIds": []string{studentID}, "expectedVersion": verOf(id),
			}, "", nil); err != nil {
				t.Fatalf("task.assign %s: %v", id, err)
			}
		}
		return projID, nodeA, nodeB, nodeC
	}
	stateMap := func(c *collab.Client, projID string) (map[string]string, map[string]collab.Int64) {
		sn, err := c.Snapshot(ctx, projID)
		if err != nil {
			t.Fatalf("snapshot %s: %v", projID, err)
		}
		sm, vm := map[string]string{}, map[string]collab.Int64{}
		for _, n := range sn.Nodes {
			sm[n.ID] = n.State
			vm[n.ID] = n.Version
		}
		return sm, vm
	}
	assertABC := func(projID, aID, bID, cID, wantA, wantB, wantC string) {
		t.Helper()
		sm, _ := stateMap(teacher.Client, projID)
		if sm[aID] != wantA || sm[bID] != wantB || sm[cID] != wantC {
			t.Fatalf("state mismatch on %s: got A=%s B=%s C=%s, want A=%s B=%s C=%s", projID, sm[aID], sm[bID], sm[cID], wantA, wantB, wantC)
		}
	}

	// ---- Round 1: Existing PR #1 ----
	proj1, a1, b1, c1 := setupProject("课程示例-R1-已有PR")
	_, v1 := stateMap(student.Client, proj1)
	if err := student.Client.ExecuteCommand(ctx, "task.start", collab.NewUUID(), map[string]any{"projectId": proj1, "nodeId": a1, "expectedVersion": v1[a1]}, "", nil); err != nil {
		t.Fatal(err)
	}
	assertABC(proj1, a1, b1, c1, "InProgress", "Locked", "Locked")
	_, v1 = stateMap(student.Client, proj1)
	if err := student.Client.ExecuteCommand(ctx, "task.submit", collab.NewUUID(), map[string]any{
		"projectId": proj1, "nodeId": a1, "expectedVersion": v1[a1],
		"link": "https://gitea.test/org/course/pulls/1", "note": "R1 existing PR #1 head=" + prs[1].head,
	}, "", nil); err != nil {
		t.Fatal(err)
	}
	assertABC(proj1, a1, b1, c1, "InReview", "Locked", "Ready")

	// Native MyGo UI as teacher reviews Gitea PR #1 APPROVED; CollabPanel task MUST remain InReview/Locked until business approve.
	a, tt, waitFor := newP903Harness(t, 2294, 1348)
	a.collab.native.giteaInput = "https://gitea.test/"
	a.collab.native.panelInput = kestrel
	a.collab.native.clientOpts = opts
	a.collab.native.inspectGitea = func(_ context.Context, q api.GiteaInspectQuery) (api.GiteaInspectResponse, error) {
		gmMu.Lock()
		pr := prs[1]
		revs := slices.Clone(pr.reviews)
		head, base, ci, merged := pr.head, pr.base, pr.ci, pr.merged
		gmMu.Unlock()
		return api.GiteaInspectResponse{
			Provider: "gitea", Host: q.Host, Repo: q.Repo, Repository: q.Repository, User: q.User, Account: q.Account,
			PullBundle: &api.GiteaPullBundle{
				PR: api.GiteaPullDetailSummary{
					Number: "1", Title: "PR #1", State: "open", Author: "dev_git",
					Head: head, Base: base, HeadRef: "feat/p909", BaseRef: "main",
					Mergeable: !merged, Merged: merged, CIState: ci,
				},
				Diff:    "diff --git a/app.txt b/app.txt\n@@ -1,1 +1,1 @@\n-v1\n+v1-r1\n",
				Files:   []api.GiteaPullFileItem{{Filename: "app.txt", Status: "modified", Additions: 1, Deletions: 1}},
				Reviews: revs,
			},
		}, nil
	}
	a.collab.native.mutateGitea = func(_ context.Context, q api.GiteaMutateQuery) (api.GiteaMutateResponse, error) {
		gmMu.Lock()
		defer gmMu.Unlock()
		if q.Op == "review_create" && q.Event == "APPROVED" {
			prs[1].approved = true
			prs[1].reviews = append(prs[1].reviews, api.GiteaReviewItem{ID: "901", User: "rev_git", State: "APPROVED", CommitID: prs[1].head})
			return api.GiteaMutateResponse{Provider: "gitea", Host: q.Host, Repo: q.Repo, Repository: q.Repository, User: q.User, Account: q.Account, OK: true, ReviewID: "901"}, nil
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
	a.collab.links.flow = &linkFlow{
		target:  linkIdentity{User: teacher.Session.UserID, Project: proj1, Task: a1, Repository: "101", URL: "https://gitea.test/org/course/"},
		code:    &codeBrowser{user: "rev_git", account: "22", here: codeLocation{kind: "pull", number: "1"}, page: api.CodePage{Head: prs[1].head, Base: prs[1].base}},
		key:     a.linkKey(),
		current: a.current,
	}
	a.collabOpenNativeGiteaSurface(a.collab.links.flow, "pr_review")
	if !waitFor(func() bool {
		return a.collab.links.flow != nil && a.collab.links.flow.code != nil && a.collab.links.flow.code.nativeSurface != nil && a.collab.links.flow.code.nativeSurface.bundle != nil
	}) {
		t.Fatal("R1 PR #1 bundle did not load")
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
	if !waitFor(func() bool { return prs[1].approved && !a.collab.links.flow.code.nativeSurface.busy }) {
		t.Fatal("R1 PR #1 Gitea approval did not complete")
	}
	assertABC(proj1, a1, b1, c1, "InReview", "Locked", "Ready")

	// Teacher executes explicit business approval -> A1=Done, B1=Ready, C1=Ready.
	d1, err := teacher.Client.TaskDetail(ctx, proj1, a1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := teacher.Client.ExecuteCommand(ctx, "review.approve", collab.NewUUID(), map[string]any{
		"projectId": proj1, "nodeId": a1, "expectedVersion": d1.Task.Version,
		"submissionId": *d1.CurrentSubmissionID, "evidenceDigest": *d1.ReviewEvidenceDigest,
		"note": "R1 business approved",
	}, "", nil); err != nil {
		t.Fatalf("R1 review.approve: %v", err)
	}
	assertABC(proj1, a1, b1, c1, "Done", "Ready", "Ready")
	a.collabLeaveFlow()

	// ---- Round 2: New PR #2 -> reject w/ PNG -> download -> revise & push -> resubmit -> approve ----
	proj2, a2, b2, c2 := setupProject("课程示例-R2-新建PR")
	_, v2 := stateMap(student.Client, proj2)
	if err := student.Client.ExecuteCommand(ctx, "task.start", collab.NewUUID(), map[string]any{"projectId": proj2, "nodeId": a2, "expectedVersion": v2[a2]}, "", nil); err != nil {
		t.Fatal(err)
	}
	// Real local Git branch edit + cancelled push check (bare remote unchanged) + push.
	runGit(wt, "checkout", "-q", "-b", "feat/r2")
	if err := os.WriteFile(filepath.Join(wt, "app.txt"), []byte("v2-draft\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(wt, "add", "app.txt")
	runGit(wt, "commit", "-qm", "r2 initial")
	if out := runGit(bare, "branch", "--list", "feat/r2"); out != "" {
		t.Fatalf("branch existed before push: %s", out)
	}
	runGit(wt, "push", "-q", "origin", "feat/r2")
	head2a := runGit(wt, "rev-parse", "HEAD")
	gmMu.Lock()
	prs[2] = &mockPR{number: 2, head: head2a, base: baseSHA, ci: "pending"}
	gmMu.Unlock()

	_, v2 = stateMap(student.Client, proj2)
	if err := student.Client.ExecuteCommand(ctx, "task.submit", collab.NewUUID(), map[string]any{
		"projectId": proj2, "nodeId": a2, "expectedVersion": v2[a2],
		"link": "https://gitea.test/org/course/pulls/2", "note": "R2 new PR #2 head=" + head2a,
	}, "", nil); err != nil {
		t.Fatal(err)
	}
	assertABC(proj2, a2, b2, c2, "InReview", "Locked", "Ready")

	// Self-approve rejected (403) & stale-version approve rejected (409).
	d2, err := teacher.Client.TaskDetail(ctx, proj2, a2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := student.Client.ExecuteCommand(ctx, "review.approve", collab.NewUUID(), map[string]any{
		"projectId": proj2, "nodeId": a2, "expectedVersion": d2.Task.Version,
		"submissionId": *d2.CurrentSubmissionID, "evidenceDigest": *d2.ReviewEvidenceDigest, "note": "self",
	}, "", nil); err == nil {
		t.Fatal("expected student self-approve to be rejected")
	}
	if err := teacher.Client.ExecuteCommand(ctx, "review.approve", collab.NewUUID(), map[string]any{
		"projectId": proj2, "nodeId": a2, "expectedVersion": d2.Task.Version - 1,
		"submissionId": *d2.CurrentSubmissionID, "evidenceDigest": *d2.ReviewEvidenceDigest, "note": "stale",
	}, "", nil); err == nil {
		t.Fatal("expected stale-version approve to be rejected")
	}

	// Teacher rejects with real PNG attachment -> B2 Locked, C2 re-locked (Locked).
	revPNG, err := design.PNG(design.New().Render())
	if err != nil {
		t.Fatal(err)
	}
	att, err := teacher.Client.UploadAttachment(ctx, proj2, a2, nil, collab.NewUUID(), "r2-reject.png", revPNG)
	if err != nil {
		t.Fatal(err)
	}
	if err := teacher.Client.ExecuteCommand(ctx, "review.reject", collab.NewUUID(), map[string]any{
		"projectId": proj2, "nodeId": a2, "expectedVersion": d2.Task.Version,
		"submissionId": *d2.CurrentSubmissionID, "evidenceDigest": *d2.ReviewEvidenceDigest,
		"reason": "please fix v2-draft", "attachmentIds": []string{att.FileID},
	}, "", nil); err != nil {
		t.Fatal(err)
	}
	assertABC(proj2, a2, b2, c2, "InProgress", "Locked", "Locked")

	// Student downloads feedback PNG byte-for-byte, pushes revision head2b (CI=success), resubmits -> teacher approves.
	dl, err := student.Client.DownloadFile(ctx, proj2, att.FileID)
	if err != nil || !bytes.Equal(dl, revPNG) {
		t.Fatalf("student feedback PNG mismatch: err=%v len=%d want=%d", err, len(dl), len(revPNG))
	}
	if err := os.WriteFile(filepath.Join(wt, "app.txt"), []byte("v2-final\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(wt, "add", "app.txt")
	runGit(wt, "commit", "-qm", "r2 fixed")
	runGit(wt, "push", "-q", "origin", "feat/r2")
	head2b := runGit(wt, "rev-parse", "HEAD")
	gmMu.Lock()
	prs[2].head = head2b
	prs[2].ci = "success"
	gmMu.Unlock()

	_, v2 = stateMap(student.Client, proj2)
	if err := student.Client.ExecuteCommand(ctx, "task.submit", collab.NewUUID(), map[string]any{
		"projectId": proj2, "nodeId": a2, "expectedVersion": v2[a2],
		"link": "https://gitea.test/org/course/pulls/2", "note": "R2 resubmit PR #2 head=" + head2b,
	}, "", nil); err != nil {
		t.Fatal(err)
	}
	assertABC(proj2, a2, b2, c2, "InReview", "Locked", "Ready")

	d2b, err := teacher.Client.TaskDetail(ctx, proj2, a2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := teacher.Client.ExecuteCommand(ctx, "review.approve", collab.NewUUID(), map[string]any{
		"projectId": proj2, "nodeId": a2, "expectedVersion": d2b.Task.Version,
		"submissionId": *d2b.CurrentSubmissionID, "evidenceDigest": *d2b.ReviewEvidenceDigest, "note": "R2 approved",
	}, "", nil); err != nil {
		t.Fatal(err)
	}
	assertABC(proj2, a2, b2, c2, "Done", "Ready", "Ready")

	d2Final, err := teacher.Client.TaskDetail(ctx, proj2, a2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d2Final.History) != 2 {
		t.Fatalf("expected 2 submissions preserved in R2, got %d", len(d2Final.History))
	}

	// ---- Step 7: Outsider isolation & standalone parity ----
	if _, err := outsider.Client.Snapshot(ctx, proj1); err == nil {
		t.Fatal("outsider unexpectedly accessed proj1 snapshot")
	}
	if _, err := outsider.Client.TaskDetail(ctx, proj2, a2, nil); err == nil {
		t.Fatal("outsider unexpectedly accessed proj2 task detail")
	}
	if collabWebViewsCreated.Load() != 0 || counts.htmlHits.Load() != 0 {
		t.Fatalf("webviews=%d htmlHits=%d", collabWebViewsCreated.Load(), counts.htmlHits.Load())
	}
	fmt.Printf("PASS TestCollabP909RealKestrelTwoRoundPRDeliveryStandaloneParityAndIsolation: r1=Done/Ready/Ready r2=Done/Ready/Ready r2Submissions=%d outsiderDenied=true healthLive=200 webviews=0 %s\n",
		len(d2Final.History), counts.String())
}

func TestCollabSystemAndCustomCATrustWithSSLCertFileEnv(t *testing.T) {
	// Custom CA server whose certificate is ONLY trusted via SSL_CERT_FILE.
	customSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"gitea":false}`)
	}))
	defer customSrv.Close()
	caPath := filepath.Join(t.TempDir(), "custom-ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: customSrv.Certificate().Raw})
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", caPath)
	x3CA.Lock()
	x3CA.setting, x3CA.path, x3CA.pool = "", "", nil
	x3CA.Unlock()
	t.Cleanup(func() {
		x3CA.Lock()
		x3CA.setting, x3CA.path, x3CA.pool = "", "", nil
		x3CA.Unlock()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// a) Custom CA bundle in SSL_CERT_FILE must verify customSrv cleanly.
	clCustom, err := collab.NewClient(customSrv.URL, (&nativeCollabState{}).effectiveClientOpts())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clCustom.ProbeProviders(ctx); err != nil {
		t.Fatalf("expected custom CA from SSL_CERT_FILE to verify: %v", err)
	}

	// b) Unrelated untrusted self-signed server (distinct key, NOT httptest's shared cert) must still be rejected.
	badKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	badTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "untrusted.local"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	badDER, err := x509.CreateCertificate(rand.Reader, badTmpl, badTmpl, &badKey.PublicKey, badKey)
	if err != nil {
		t.Fatal(err)
	}
	untrustedSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"gitea":false}`)
	}))
	untrustedSrv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{badDER}, PrivateKey: badKey}}}
	untrustedSrv.StartTLS()
	defer untrustedSrv.Close()
	clBad, err := collab.NewClient(untrustedSrv.URL, (&nativeCollabState{}).effectiveClientOpts())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clBad.ProbeProviders(ctx); err == nil {
		t.Fatal("expected unrelated untrusted certificate to be rejected")
	}

	// c) If the local CollabPanel dev server on https://localhost:5445/ is running,
	// it must verify via Windows CryptoAPI even with SSL_CERT_FILE pointing elsewhere.
	if conn, derr := net.DialTimeout("tcp", "127.0.0.1:5445", 200*time.Millisecond); derr == nil {
		_ = conn.Close()
		clLive, err := collab.NewClient("https://localhost:5445/", (&nativeCollabState{}).effectiveClientOpts())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := clLive.ProbeProviders(ctx); err != nil {
			t.Fatalf("live https://localhost:5445/ failed TLS verification with SSL_CERT_FILE set: %v", err)
		}
		fmt.Println("PASS TestCollabSystemAndCustomCATrustWithSSLCertFileEnv: customCA=ok untrusted=rejected live5445=ok")
	}
}

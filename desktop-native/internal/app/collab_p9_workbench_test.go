package app

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

func p902FP(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%X", sum)
}

func p902Snapshot(projID, name, ctxID, epoch string, nodes []collab.ProjectTaskView, members []collab.ProjectMemberView, canCreate bool) collab.ProjectSnapshot {
	rootFP := p902FP("root:" + projID + ":" + name)
	manifest := []collab.ProjectManifestEntry{{Key: "project", Fingerprint: rootFP}}
	for _, n := range nodes {
		manifest = append(manifest, collab.ProjectManifestEntry{Key: "node:" + n.ID, Fingerprint: p902FP("node:" + n.ID + ":" + n.Title)})
	}
	if len(members) > 0 {
		byPrefix := map[string]bool{}
		for _, m := range members {
			p := m.UserID[:1]
			if !byPrefix[p] {
				byPrefix[p] = true
				manifest = append(manifest, collab.ProjectManifestEntry{Key: "members:" + p, Fingerprint: p902FP("members:" + p)})
			}
		}
	}
	// Sort manifest by Key ascending.
	for i := 0; i < len(manifest); i++ {
		for j := i + 1; j < len(manifest); j++ {
			if manifest[j].Key < manifest[i].Key {
				manifest[i], manifest[j] = manifest[j], manifest[i]
			}
		}
	}
	canEdit := canCreate
	canPub := canCreate
	return collab.ProjectSnapshot{
		ProjectProjection: collab.ProjectProjection{
			ProjectID:         projID,
			Name:              name,
			Seq:               1,
			StreamEpoch:       epoch,
			TimeZone:          "Asia/Shanghai",
			Progress:          collab.ProjectProgress{ActiveTasks: len(nodes)},
			PermissionVersion: collab.ProjectPermissionVersion{Global: 1, Project: 1},
			Capabilities: collab.ProjectCapabilities{
				CanEditDescription:      &canEdit,
				CanPublishAnnouncements: &canPub,
			},
			AssignableMembers:    members,
			Nodes:                nodes,
			EffectiveEdges:       []collab.ProjectEdgeView{},
			ConfiguredEdges:      []collab.ProjectEdgeView{},
			RemovableMembers:     []collab.RemovableProjectMember{},
			Roles:                []collab.ProjectRoleView{},
			DirectTimeZoneGrants: []collab.ProjectDirectTimeZoneGrant{},
			Modules:              []collab.ProjectModuleView{},
		},
		ContextID:               ctxID,
		ProjectionSchemaVersion: collab.ProjectionSchemaVersion,
		ViewDigest:              collab.ManifestDigest(manifest),
		ValidUntil:              time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339),
		BaselineProof:           p902FP("proof:" + projID),
		Manifest:                manifest,
	}
}

type p902MockServer struct {
	mu           sync.Mutex
	server       *httptest.Server
	eventsOpened atomic.Int64
	htmlHits     atomic.Int64
	revoked      bool
	revokeCh     chan struct{}
	projID       string
	taskID       string
	userID       string
	descText     string
	annItems     []collab.ProjectAnnouncementView
	commands     chan projectMentionCommand
	notifs       []collab.NotificationItem
}

func newP902MockServer(t *testing.T) *p902MockServer {
	t.Helper()
	m := &p902MockServer{
		revokeCh: make(chan struct{}),
		projID:   "aaaaaaaa-0000-4000-8000-000000000001",
		taskID:   "bbbbbbbb-0000-4000-8000-000000000002",
		userID:   "11111111-1111-4111-8111-111111111111",
		descText: "初始项目说明",
	}
	nid := m.taskID
	m.notifs = []collab.NotificationItem{
		{ID: "n1", ProjectID: m.projID, NodeID: &nid, ProjectName: "课程项目", Title: "实现原生同步", Kind: "task.assigned", CreatedAt: "2026-12-26T12:00:00Z", Read: false},
		{ID: "n2", ProjectID: m.projID, NodeID: nil, ProjectName: "课程项目", Title: "已读历史公告", Kind: "project.announcement", CreatedAt: "2026-12-26T11:00:00Z", Read: true},
	}
	for i := 3; i <= 26; i++ {
		m.notifs = append(m.notifs, collab.NotificationItem{
			ID: fmt.Sprintf("n%d", i), ProjectID: m.projID, NodeID: &nid, ProjectName: "课程项目",
			Title: fmt.Sprintf("实现原生同步 #%d", i), Kind: "task.assigned", CreatedAt: "2026-12-26T10:00:00Z", Read: false,
		})
	}
	m.server = httptest.NewTLSServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.server.Close)
	return m
}

func (m *p902MockServer) serve(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, ".html") || strings.HasSuffix(r.URL.Path, ".js") || strings.HasSuffix(r.URL.Path, ".css") {
		m.htmlHits.Add(1)
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/api/projects/" + m.projID + "/gitea/suggestions":
		title := "修复验收"
		_ = json.NewEncoder(w).Encode(collab.GiteaSuggestions{Bound: true, Items: []collab.GiteaReferenceView{
			{Kind: "pull", Target: "42", Title: &title, URL: "https://git.example.test/team/repo/pulls/42"},
			{Kind: "issue", Target: "9", URL: "https://git.example.test/team/repo/issues/9"},
		}})
	case "/api/projects/" + m.projID + "/gitea/paths":
		items := []collab.GiteaPathEntry{{Path: "docs", Directory: true}, {Path: "README.md"}}
		if r.URL.Query().Get("q") == "docs/" {
			items = []collab.GiteaPathEntry{{Path: "docs/design.md"}}
		}
		_ = json.NewEncoder(w).Encode(collab.GiteaPaths{Bound: true, Items: items})
	case "/api/files":
		file, header, err := r.FormFile("file")
		if err != nil || r.URL.Query().Get("projectId") != m.projID || r.URL.Query().Has("nodeId") {
			w.WriteHeader(400)
			return
		}
		defer file.Close()
		_ = json.NewEncoder(w).Encode(collab.AttachmentView{FileID: "new", Name: header.Filename, Size: int(header.Size)})
	case "/auth/providers":
		_ = json.NewEncoder(w).Encode(collab.AuthProviders{Gitea: false})
	case "/auth/csrf":
		http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Csrf", Value: "c1", Path: "/", Secure: true, HttpOnly: true})
		_ = json.NewEncoder(w).Encode(map[string]string{"token": "t1"})
	case "/auth/login":
		http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "s1", Path: "/", Secure: true, HttpOnly: true})
		w.WriteHeader(http.StatusNoContent)
	case "/auth/logout":
		w.WriteHeader(http.StatusNoContent)
	case "/api/session":
		_ = json.NewEncoder(w).Encode(collab.SessionView{UserID: m.userID, Capabilities: collab.WorkspaceCapabilities{CanCreateProject: true}})
	case "/api/workspace/summary":
		_ = json.NewEncoder(w).Encode(collab.WorkspaceSummary{ActiveProjects: 1, MyTasks: 1, ReviewItems: 0, CanReview: true})
	case "/api/workspace/tasks", "/api/workspace/reviews":
		_ = json.NewEncoder(w).Encode(collab.WorkspacePage{Items: []collab.WorkspaceItem{
			{ProjectID: m.projID, ProjectName: "课程项目", NodeID: m.taskID, Title: "实现原生同步", State: "Ready"},
		}})
	case "/api/projects":
		m.mu.Lock()
		rev := m.revoked
		m.mu.Unlock()
		if rev {
			_ = json.NewEncoder(w).Encode([]collab.ProjectSummary{})
			return
		}
		_ = json.NewEncoder(w).Encode([]collab.ProjectSummary{{ProjectID: m.projID, Name: "课程项目"}})
	case "/api/notifications":
		m.mu.Lock()
		rows := m.notifs
		m.mu.Unlock()
		unread := 0
		for _, n := range rows {
			if !n.Read {
				unread++
			}
		}
		_ = json.NewEncoder(w).Encode(collab.NotificationPage{Items: rows, Unread: unread, HasMore: r.URL.Query().Get("page") == "1"})
	case "/api/notifications/events":
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = w.Write([]byte(": heartbeat\n\n"))
		flusher.Flush()
		<-r.Context().Done()
	case "/api/announcements":
		_ = json.NewEncoder(w).Encode(collab.SiteAnnouncementList{Items: []collab.SiteAnnouncementView{}})
	case "/api/snapshot":
		m.mu.Lock()
		rev := m.revoked
		m.mu.Unlock()
		if rev {
			http.Error(w, `{"code":"PROJECT_UNAVAILABLE"}`, http.StatusNotFound)
			return
		}
		due := "2026-12-20T12:00:00Z"
		nodes := []collab.ProjectTaskView{{
			ID: m.taskID, Title: "实现原生同步", State: "Ready", Version: 1,
			AssigneeIDs: []string{m.userID}, EffectiveJoin: "ALL", Deliverable: "PullRequest",
			DueAt: &due, WorkTotals: []collab.TaskWorkTotal{{UserID: m.userID, Minutes: 90}},
			Checklist: []collab.TaskChecklistItem{}, ViewerIDs: []string{}, DeputyAssigneeIDs: []string{}, Signoffs: []collab.TaskSignoff{},
		}}
		members := []collab.ProjectMemberView{{UserID: m.userID, UserName: "alice", IsTeacher: true}}
		_ = json.NewEncoder(w).Encode(p902Snapshot(m.projID, "课程项目", "cccccccc-0000-4000-8000-000000000001", "dddddddd-0000-4000-8000-000000000001", nodes, members, true))
	case "/api/events":
		m.eventsOpened.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = w.Write([]byte("event: sync.ready\ndata: {}\n\n"))
		flusher.Flush()
		select {
		case <-m.revokeCh:
			_, _ = w.Write([]byte("event: view.revoked\ndata: {}\n\n"))
			flusher.Flush()
		case <-r.Context().Done():
		}
	case "/api/projects/" + m.projID + "/description":
		m.mu.Lock()
		txt := m.descText
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(collab.ProjectDescriptionView{Text: txt, Revision: 1, Mentions: []string{}, GiteaReferences: []collab.GiteaReferenceView{}, Mentionable: []collab.ProjectMemberView{}, Attachments: []collab.AttachmentView{}})
	case "/api/projects/" + m.projID + "/announcements":
		m.mu.Lock()
		items := m.annItems
		m.mu.Unlock()
		if items == nil {
			items = []collab.ProjectAnnouncementView{}
		}
		_ = json.NewEncoder(w).Encode(collab.ProjectAnnouncementList{Items: items, GiteaReferences: []collab.GiteaReferenceView{}, Mentionable: []collab.ProjectMemberView{}})
	case "/api/projects/" + m.projID + "/knowledge":
		_ = json.NewEncoder(w).Encode(collab.ProjectKnowledge{Items: []collab.KnowledgeFile{
			{NodeID: m.taskID, File: collab.AttachmentView{FileID: "f2", Name: "spec.md", Size: 20}, UploadedAt: "2026-12-26T12:00:00Z", Source: "comment"},
			{NodeID: m.taskID, File: collab.AttachmentView{FileID: "f1", Name: "spec.md", Size: 10}, UploadedAt: "2026-12-26T11:00:00Z", Source: "comment"},
		}})
	case "/api/cmd":
		var env struct {
			Type    string
			Payload json.RawMessage
		}
		_ = json.NewDecoder(r.Body).Decode(&env)
		if m.commands != nil {
			var cmd projectMentionCommand
			cmd.op = env.Type
			_ = json.Unmarshal(env.Payload, &cmd)
			m.commands <- cmd
		}
		if env.Type == "project.announcement.publish" {
			var p struct{ Title, Body string }
			_ = json.Unmarshal(env.Payload, &p)
			m.mu.Lock()
			m.annItems = append(m.annItems, collab.ProjectAnnouncementView{ID: "pa1", Title: p.Title, Body: p.Body, CreatedAt: "2026-12-26T12:30:00Z", CanWithdraw: true})
			m.mu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{}})
	default:
		http.NotFound(w, r)
	}
}

type projectMentionCommand struct {
	op            string
	Mentions      []string
	AttachmentIDs []string
	OverwriteSha  string
}

func TestCollabProjectMentionCommands(t *testing.T) {
	srv := newP902MockServer(t)
	srv.commands = make(chan projectMentionCommand, 5)
	st, err := collab.LoginPassword(t.Context(), srv.server.URL, "", "alice", "pw", collab.ClientOptions{Transport: srv.server.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Client.Close()
	a, _ := liveApp()
	posted := make(chan func(), 3)
	a.post = func(fn func()) { posted <- fn }
	a.collab.native.session = st
	ws := &a.collab.native.ws
	ws.syncProjID = srv.projID
	ws.desc = &collab.ProjectDescriptionView{Mentionable: []collab.ProjectMemberView{{UserID: "first", UserName: "alice"}}, Readme: &collab.ProjectReadmeTarget{BindingID: "repo"}}
	ws.desc.CanAttachFiles = true
	ws.desc.Attachments = []collab.AttachmentView{{FileID: "old", Name: "old.txt"}}
	ws.pickFileHook = func() (string, []byte, error) { return "new.txt", []byte("attached"), nil }
	a.collabPickAndUploadAttachment("announcement", srv.projID, "", nil)
	for range 2 {
		select {
		case fn := <-posted:
			fn()
		case <-time.After(3 * time.Second):
			t.Fatal("upload timeout")
		}
	}
	ws.projAnn = &collab.ProjectAnnouncementList{CanAttachFiles: true, Mentionable: []collab.ProjectMemberView{{UserID: "second", UserName: "bob"}}}
	ws.descDraft = "请@alice，@bob @alice"
	ws.projAnnTitle, ws.projAnnBody = "复核", ws.descDraft
	check := func(op, id, sha string) {
		t.Helper()
		select {
		case cmd := <-srv.commands:
			if op == "project.description.set" && (cmd.AttachmentIDs == nil || len(cmd.AttachmentIDs) != 0) {
				t.Fatal("last attachment not removed", cmd)
			}
			if op == "project.announcement.publish" && strings.Join(cmd.AttachmentIDs, ",") != "new" {
				t.Fatal("wrong attachment", cmd)
			}
			if cmd.op != op || strings.Join(cmd.Mentions, ",") != id || cmd.OverwriteSha != sha {
				t.Fatal(cmd)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("missing command", op)
		}
		select {
		case <-posted:
		case <-time.After(3 * time.Second):
			t.Fatal("command did not finish")
		}
	}
	a.collabSaveDescription(srv.projID, nil)
	check("project.description.set", "first", "")
	a.collabPublishProjectAnnouncement(srv.projID)
	check("project.announcement.publish", "second", "")
	ws.descBusy = false
	ws.descCommitReadme = true
	a.collabSaveDescription(srv.projID, &collab.ReadmeConflict{BindingID: "repo", Sha: "prior"})
	check("project.description.readme.commit", "", "prior")
	if len(srv.commands) != 0 {
		t.Fatal("duplicate notification command")
	}
}

func TestCollabP902NotificationJumpAndReturnState(t *testing.T) {
	srv := newP902MockServer(t)
	a, tt, waitFor := newP9Harness(t)
	a.collab.native.clientOpts = collab.ClientOptions{Transport: srv.server.Client().Transport}
	a.collab.native.panelInput = srv.server.URL
	a.collabNativeConnect()
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("connect failed")
	}
	a.collab.native.userName, a.collab.native.password = "alice", "pw"
	a.collabNativeLoginPassword()
	if !waitFor(func() bool { return a.collab.native.session != nil && a.collab.native.ws.notifLoaded }) {
		t.Fatal("login/notifs failed")
	}

	if err := tt.Click("通知中心 (25)"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.ws.current().Kind == routeNotifications }) {
		t.Fatal("did not enter notifications")
	}
	if err := tt.Click("仅未读"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	cur := a.collab.native.ws.current()
	cur.Search = "同步"
	cur.Page = 2
	tt.Frame()
	if a.collab.native.ws.mainScroll.MaxY < 180 {
		t.Fatalf("expected scrollable notifications list with MaxY >= 180, got %.1f", a.collab.native.ws.mainScroll.MaxY)
	}
	a.collab.native.ws.mainScroll.Y = 180
	tt.Frame()
	if strings.Contains(strings.Join(tt.Texts(), "\n"), "已读历史公告") {
		t.Fatal("read notification leaked into unread filter")
	}
	if err := tt.Click("查看对象"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.native.ws.syncState.Phase == collab.SyncLive && a.collab.native.ws.current().Tab == "tasks"
	}) {
		t.Fatalf("did not jump to live task: %+v", a.collab.native.ws.syncState)
	}
	if err := tt.Click("后退"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	back := a.collab.native.ws.current()
	if back.Kind != routeNotifications || back.Filter != "unread" || back.Search != "同步" || back.Page != 2 || back.ScrollY != 180 || a.collab.native.ws.mainScroll.Y != 180 {
		t.Fatalf("return lost notification state: entry=%+v scrollY=%.1f", back, a.collab.native.ws.mainScroll.Y)
	}
	if collabWebViewsCreated.Load() != 0 || srv.htmlHits.Load() != 0 {
		t.Fatalf("unexpected WebView=%d HTML=%d", collabWebViewsCreated.Load(), srv.htmlHits.Load())
	}
}

func TestCollabP902SingleSubscriptionAcrossRepeatedSwitches(t *testing.T) {
	srv := newP902MockServer(t)
	a, tt, waitFor := newP9Harness(t)
	a.collab.native.clientOpts = collab.ClientOptions{Transport: srv.server.Client().Transport}
	a.collab.native.panelInput = srv.server.URL
	a.collabNativeConnect()
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("connect failed")
	}
	a.collab.native.userName, a.collab.native.password = "alice", "pw"
	a.collabNativeLoginPassword()
	if !waitFor(func() bool { return a.collab.native.session != nil && len(a.collab.native.projects) == 1 }) {
		t.Fatal("login failed")
	}

	if err := tt.Click("课程项目"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.native.ws.syncState.Phase == collab.SyncLive && collab.ActiveProjectStreams() == 1
	}) {
		t.Fatal("project stream did not become live")
	}
	// Verify header/tab bar coordinates never shift when switching between overview, canvas, and other tabs.
	for _, vp := range [][2]int{{1100, 900}, {1680, 960}} {
		tt.SetSize(vp[0], vp[1])
		tt.Frame()
		baseTabRect, ok := tt.Find("流程画布")
		if !ok {
			t.Fatalf("viewport %dx%d: missing 流程画布 tab", vp[0], vp[1])
		}
		for _, tab := range []string{"流程画布", "项目概览"} {
			if err := tt.Click(tab); err != nil {
				t.Fatal(vp, tab, err)
			}
			tt.Frame()
			gotRect, ok := tt.Find("流程画布")
			if !ok {
				t.Fatalf("viewport %dx%d tab %s: missing 流程画布 tab", vp[0], vp[1], tab)
			}
			if gotRect.X != baseTabRect.X || gotRect.Y != baseTabRect.Y {
				t.Fatalf("viewport %dx%d tab %s shifted 流程画布 from (%.1f,%.1f) to (%.1f,%.1f)", vp[0], vp[1], tab, baseTabRect.X, baseTabRect.Y, gotRect.X, gotRect.Y)
			}
		}
	}
	tt.SetSize(1100, 900)
	tt.Frame()
	baseTabRect, ok := tt.Find("流程画布")
	if !ok {
		t.Fatal("missing 流程画布 tab before loop")
	}
	// Switch across all project tabs repeatedly — must stay on the exact same 1 stream and tab position!
	for _, tab := range []string{"流程画布", "时间轴", "任务列表", "知识库", "贡献统计", "项目设置", "项目概览", "任务列表", "知识库", "时间轴", "项目概览"} {
		if err := tt.Click(tab); err != nil {
			t.Fatal(tab, err)
		}
		tt.Frame()
		if gotRect, ok := tt.Find("流程画布"); !ok || gotRect.X != baseTabRect.X || gotRect.Y != baseTabRect.Y {
			t.Fatalf("tab %s shifted 流程画布 from (%.1f,%.1f) to (%.1f,%.1f) ok=%v", tab, baseTabRect.X, baseTabRect.Y, gotRect.X, gotRect.Y, ok)
		}
		if got := collab.ActiveProjectStreams(); got != 1 {
			t.Fatalf("tab %s changed active streams to %d", tab, got)
		}
	}
	if got := srv.eventsOpened.Load(); got != 1 {
		t.Fatalf("opened %d /api/events streams inside same project, want 1", got)
	}
	// Verify knowledge latest-vs-history dedup.
	if err := tt.Click("知识库"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.ws.know != nil }) {
		t.Fatal("knowledge not loaded")
	}
	tt.Frame()
	if len(tt.FindAll("spec.md")) != 1 || !tt.HasText("20 B") || tt.HasText("10 B") {
		t.Fatal("collapsed knowledge must show only the latest file", tt.Texts())
	}
	if err := tt.Click("文件历史（1）"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(tt.FindAll("spec.md")) != 2 || !tt.HasText("10 B") || !tt.HasText("历史版本 · 2026-12-26T11:00:00Z") {
		t.Fatalf("older version is not available: %v", tt.Texts())
	}

	// Revoke via SSE view.revoked -> restricted task immediately disappears.
	srv.mu.Lock()
	srv.revoked = true
	close(srv.revokeCh)
	srv.mu.Unlock()
	if !waitFor(func() bool {
		return a.collab.native.ws.syncState.Phase == collab.SyncRevoked && a.collab.native.ws.syncState.Projection == nil
	}) {
		t.Fatal("revoked event did not clear projection")
	}
	tt.Frame()
	if strings.Contains(strings.Join(tt.Texts(), "\n"), "实现原生同步") {
		t.Fatal("revoked task remained rendered")
	}
	a.collabNativeLogout()
	if !waitFor(func() bool { return collab.ActiveProjectStreams() == 0 }) {
		t.Fatalf("stream leak after logout: %d", collab.ActiveProjectStreams())
	}
}

func TestCollabP902RealKestrel(t *testing.T) {
	kestrel := os.Getenv("ALMA_P902_URL")
	if kestrel == "" {
		t.Skip("set ALMA_P902_URL to run real two-account Kestrel SSE drill")
	}
	tUser, tPass := os.Getenv("ALMA_P902_TEACHER"), os.Getenv("ALMA_P902_TEACHER_PASS")
	sUser, sPass := os.Getenv("ALMA_P902_STUDENT"), os.Getenv("ALMA_P902_STUDENT_PASS")
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	var eventsHits, htmlHits atomic.Int64
	opts := collab.ClientOptions{
		Transport: tr,
		OnRequest: func(_, rawURL, accept string) {
			if strings.Contains(rawURL, "/api/events") {
				eventsHits.Add(1)
			}
			if strings.Contains(accept, "text/html") || strings.HasSuffix(rawURL, ".html") || strings.HasSuffix(rawURL, ".js") || strings.HasSuffix(rawURL, ".css") {
				htmlHits.Add(1)
			}
		},
	}

	// 1. Prepare real teacher + student accounts and project/task/announcement.
	ctx := context.Background()
	teacher, err := collab.LoginPassword(ctx, kestrel, "", tUser, tPass, opts)
	if err != nil {
		t.Fatalf("teacher login: %v", err)
	}
	defer teacher.Client.Close()
	if teacher.Session.MustChangePassword {
		fresh := "P902Teacher-Pass-99!"
		if err := teacher.Client.ChangePassword(ctx, tPass, fresh); err != nil {
			t.Fatal(err)
		}
		teacher, err = collab.LoginPassword(ctx, kestrel, "", tUser, fresh, opts)
		if err != nil {
			t.Fatal(err)
		}
		defer teacher.Client.Close()
	}
	studentSt, err := collab.LoginPassword(ctx, kestrel, "", sUser, sPass, opts)
	if err != nil {
		t.Fatalf("student initial login: %v", err)
	}
	sFresh := "P902Student-Pass-99!"
	if studentSt.Session.MustChangePassword {
		if err := studentSt.Client.ChangePassword(ctx, sPass, sFresh); err != nil {
			t.Fatal(err)
		}
		sPass = sFresh
	} else {
		studentSt.Client.Close()
	}
	studentSt, err = collab.LoginPassword(ctx, kestrel, "", sUser, sPass, opts)
	if err != nil {
		t.Fatal(err)
	}
	studentID := studentSt.Session.UserID
	studentSt.Client.Close()

	var createReceipt struct {
		Result struct {
			ProjectID string `json:"projectId"`
		} `json:"result"`
	}
	if err := teacher.Client.ExecuteCommand(ctx, "project.create", qwPaUUID(), map[string]string{"name": "P9-02 协同实测"}, "", &createReceipt); err != nil {
		t.Fatalf("project.create: %v", err)
	}
	projID := createReceipt.Result.ProjectID
	if err := teacher.Client.ExecuteCommand(ctx, "project.member.add", qwPaUUID(), map[string]string{"projectId": projID, "userId": studentID}, tPass, nil); err != nil {
		// Retry with current teacher password if rotated.
		if err2 := teacher.Client.ExecuteCommand(ctx, "project.member.add", qwPaUUID(), map[string]string{"projectId": projID, "userId": studentID}, "P902Teacher-Pass-99!", nil); err2 != nil {
			t.Fatalf("project.member.add: %v / %v", err, err2)
		}
	}
	nodeID := qwPaUUID()
	if err := teacher.Client.ExecuteCommand(ctx, "graph.patch", qwPaUUID(), map[string]any{
		"projectId": projID, "expectedGraphRevision": "0",
		"operations": []map[string]any{{"type": "node.create", "nodeId": nodeID, "title": "实现原生同步", "description": "P9-02 Real SSE"}},
	}, "", nil); err != nil {
		t.Fatalf("graph.patch: %v", err)
	}
	initSnap, err := teacher.Client.Snapshot(ctx, projID)
	if err != nil {
		t.Fatalf("teacher snapshot before assign: %v", err)
	}
	var nodeVer collab.Int64 = 1
	for _, nd := range initSnap.Nodes {
		if nd.ID == nodeID {
			nodeVer = nd.Version
		}
	}
	if err := teacher.Client.ExecuteCommand(ctx, "task.assign", qwPaUUID(), map[string]any{
		"projectId": projID, "nodeId": nodeID, "assigneeIds": []string{studentID}, "expectedVersion": nodeVer,
	}, "", nil); err != nil {
		t.Fatalf("task.assign: %v", err)
	}
	if err := teacher.Client.ExecuteCommand(ctx, "project.announcement.publish", qwPaUUID(), map[string]any{
		"projectId": projID, "title": "第一阶段启动", "body": "原生协作开始验收",
	}, "", nil); err != nil {
		t.Fatalf("announcement.publish: %v", err)
	}

	// 2. Student logs into MyGo native UI.
	a, tt, waitFor := newP9Harness(t)
	a.collab.native.clientOpts = opts
	a.collab.native.panelInput = kestrel
	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatalf("connect failed: %s", a.collab.native.errText)
	}
	a.collab.native.userName, a.collab.native.password = sUser, sPass
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.native.session != nil && a.collab.native.ws.summaryLoaded && a.collab.native.ws.notifLoaded
	}) {
		t.Fatalf("student login failed: %s %s", a.collab.native.status, a.collab.native.errText)
	}
	if a.collab.native.ws.summary.MyTasks != 1 || a.collab.native.ws.notifPage.Unread < 1 {
		t.Fatalf("unexpected student summary/notifs: %+v %+v", a.collab.native.ws.summary, a.collab.native.ws.notifPage)
	}
	if err := tt.Click(fmt.Sprintf("通知中心 (%d)", a.collab.native.ws.notifPage.Unread)); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("仅未读"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("查看对象"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.native.ws.syncState.Phase == collab.SyncLive && a.collab.native.ws.syncState.Projection != nil
	}) {
		t.Fatalf("real Kestrel ProjectSync did not become live: phase=%s", a.collab.native.ws.syncState.Phase)
	}
	for _, tab := range []string{"项目概览", "时间轴", "知识库", "贡献统计"} {
		if err := tt.Click(tab); err != nil {
			t.Fatal(tab, err)
		}
		tt.Frame()
	}
	if eventsHits.Load() != 1 || collab.ActiveProjectStreams() != 1 {
		t.Fatalf("expected 1 SSE stream across tabs, hits=%d active=%d", eventsHits.Load(), collab.ActiveProjectStreams())
	}
	// Back through project tabs until we return to notifications with unread filter preserved.
	for range 6 {
		if a.collab.native.ws.current().Kind == routeNotifications {
			break
		}
		if err := tt.Click("后退"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	if cur := a.collab.native.ws.current(); cur.Kind != routeNotifications || cur.Filter != "unread" {
		t.Fatalf("expected notifications unread preserved, got %+v", cur)
	}

	// 3. Re-enter project, unassign task (live SSE batch delta), then revoke membership -> student SSE receives view.revoked!
	if err := tt.Click("查看对象"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.ws.syncState.Phase == collab.SyncLive }) {
		t.Fatal("re-enter project did not become live")
	}
	snap, err := teacher.Client.Snapshot(ctx, projID)
	if err != nil {
		t.Fatal(err)
	}
	var curNodeVer collab.Int64
	for _, nd := range snap.Nodes {
		if nd.ID == nodeID {
			curNodeVer = nd.Version
		}
	}
	if err := teacher.Client.ExecuteCommand(ctx, "task.assign", qwPaUUID(), map[string]any{
		"projectId": projID, "nodeId": nodeID, "assigneeIds": []string{}, "expectedVersion": curNodeVer,
	}, "", nil); err != nil {
		t.Fatalf("task.assign clear: %v", err)
	}
	if !waitFor(func() bool {
		proj := a.collab.native.ws.syncState.Projection
		return proj != nil && len(proj.Nodes) == 1 && len(proj.Nodes[0].AssigneeIDs) == 0
	}) {
		t.Fatalf("live SSE batch did not clear task assignee: %+v", a.collab.native.ws.syncState.Projection)
	}
	snap, err = teacher.Client.Snapshot(ctx, projID)
	if err != nil {
		t.Fatal(err)
	}
	var gen collab.Int64
	for _, rm := range snap.RemovableMembers {
		if rm.UserID == studentID {
			gen = rm.Generation
		}
	}
	if err := teacher.Client.ExecuteCommand(ctx, "project.member.remove", qwPaUUID(), map[string]any{
		"projectId": projID, "userId": studentID, "expectedGeneration": gen,
	}, "", nil); err != nil {
		t.Fatalf("project.member.remove: %v", err)
	}
	if !waitFor(func() bool {
		return a.collab.native.ws.syncState.Phase == collab.SyncRevoked && a.collab.native.ws.syncState.Projection == nil
	}) {
		t.Fatalf("expected SyncRevoked after member removal, got %s", a.collab.native.ws.syncState.Phase)
	}
	tt.Frame()
	if strings.Contains(strings.Join(tt.Texts(), "\n"), "实现原生同步") {
		t.Fatal("removed student still saw revoked task")
	}
	if collabWebViewsCreated.Load() != 0 || htmlHits.Load() != 0 {
		t.Fatalf("unexpected WebView=%d HTML=%d", collabWebViewsCreated.Load(), htmlHits.Load())
	}
	fmt.Printf("PASS TestCollabP902RealKestrel: eventsHits=%d webviews=0 htmlHits=0 revoked=true\n", eventsHits.Load())
}

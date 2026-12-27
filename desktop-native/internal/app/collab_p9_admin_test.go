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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

type p905MockServer struct {
	mu          sync.Mutex
	server      *httptest.Server
	projID      string
	userID      string
	nodeID      string
	isAdmin     bool
	pvHidden    bool
	pvEvents    chan string
	dlGate      chan struct{}
	pvTokenSeen []string
	htmlHits    atomic.Int64
	eventsHits  atomic.Int64
}

func newP905MockServer(t *testing.T, isAdmin bool) *p905MockServer {
	t.Helper()
	m := &p905MockServer{
		projID:   "aaaaaaaa-0000-4000-8000-000000000005",
		userID:   "11111111-1111-4111-8111-111111111111",
		nodeID:   "10000000-0000-4000-8000-000000000005",
		isAdmin:  isAdmin,
		pvEvents: make(chan string, 4),
		dlGate:   make(chan struct{}),
	}
	m.server = httptest.NewTLSServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.server.Close)
	return m
}

func (m *p905MockServer) snapshot(contextID string) collab.ProjectSnapshot {
	manifest := []collab.ProjectManifestEntry{
		{Key: "project", Fingerprint: p902FP("root:" + m.projID)},
		{Key: "node:" + m.nodeID, Fingerprint: p902FP("node:" + m.nodeID)},
		{Key: "members:1", Fingerprint: p902FP("mem:1")},
	}
	sort.Slice(manifest, func(i, j int) bool { return manifest[i].Key < manifest[j].Key })
	caps := collab.ProjectCapabilities{
		CanEditGraph:     m.isAdmin,
		CanEditSettings:  m.isAdmin,
		CanManageRoles:   m.isAdmin,
		CanPreviewRoles:  m.isAdmin,
		Audit:            collab.AuditCapabilities{CanView: m.isAdmin, CanViewSecurity: m.isAdmin, CanExport: m.isAdmin},
	}
	return collab.ProjectSnapshot{
		ProjectProjection: collab.ProjectProjection{
			ProjectID: m.projID, Name: "P9-05 Mock", GraphRevision: 1, LayoutRevision: 1, Seq: 1,
			StreamEpoch: "eeeeeeee-0000-4000-8000-000000000005", TimeZone: "Asia/Shanghai", SettingsRevision: 1,
			Progress:          collab.ProjectProgress{ActiveTasks: 1},
			PermissionVersion: collab.ProjectPermissionVersion{Global: 1, Project: 1},
			Capabilities:      caps,
			AssignableMembers: []collab.ProjectMemberView{{UserID: m.userID, UserName: "alice", IsTeacher: m.isAdmin}},
			Nodes: []collab.ProjectTaskView{{
				ID: m.nodeID, Title: "预览任务A", Description: "任务说明", State: "Ready",
				AssigneeIDs: []string{m.userID}, Version: 1, X: 80, Y: 80, EffectiveJoin: "ALL", Deliverable: "Files",
			}},
			EffectiveEdges:   []collab.ProjectEdgeView{},
			RemovableMembers: []collab.RemovableProjectMember{},
			Roles:            []collab.ProjectRoleView{},
			Modules:          []collab.ProjectModuleView{},
		},
		ContextID:               contextID,
		ProjectionSchemaVersion: collab.ProjectionSchemaVersion,
		ViewDigest:              collab.ManifestDigest(manifest),
		ValidUntil:              time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339),
		BaselineProof:           p902FP("proof:" + m.projID + ":" + contextID),
		Manifest:                manifest,
	}
}

func (m *p905MockServer) serve(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, ".html") || strings.HasSuffix(r.URL.Path, ".js") || strings.HasSuffix(r.URL.Path, ".css") {
		m.htmlHits.Add(1)
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/auth/providers":
		_ = json.NewEncoder(w).Encode(collab.AuthProviders{Gitea: false})
	case r.URL.Path == "/auth/csrf":
		http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Csrf", Value: "c1", Path: "/", Secure: true, HttpOnly: true})
		_ = json.NewEncoder(w).Encode(map[string]string{"token": "t1"})
	case r.URL.Path == "/auth/login":
		http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "s1", Path: "/", Secure: true, HttpOnly: true})
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Path == "/api/session":
		_ = json.NewEncoder(w).Encode(collab.SessionView{
			UserID: m.userID,
			Capabilities: collab.WorkspaceCapabilities{
				CanCreateProject:           m.isAdmin,
				CanManageAccounts:          m.isAdmin,
				CanManagePlatformRoles:     m.isAdmin,
				CanManageWorkflowTemplates: m.isAdmin,
				Audit:                      collab.AuditCapabilities{CanView: m.isAdmin, CanViewSecurity: m.isAdmin, CanExport: m.isAdmin},
			},
		})
	case r.URL.Path == "/api/workspace/summary":
		_ = json.NewEncoder(w).Encode(collab.WorkspaceSummary{ActiveProjects: 1})
	case r.URL.Path == "/api/workspace/tasks", r.URL.Path == "/api/workspace/reviews":
		_ = json.NewEncoder(w).Encode(collab.WorkspacePage{Items: []collab.WorkspaceItem{}})
	case r.URL.Path == "/api/notifications":
		_ = json.NewEncoder(w).Encode(collab.NotificationPage{Items: []collab.NotificationItem{}})
	case r.URL.Path == "/api/notifications/events":
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ": hb\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	case r.URL.Path == "/api/announcements":
		_ = json.NewEncoder(w).Encode(collab.SiteAnnouncementList{Items: []collab.SiteAnnouncementView{}})
	case r.URL.Path == "/api/projects":
		_ = json.NewEncoder(w).Encode([]collab.ProjectSummary{{ProjectID: m.projID, Name: "P9-05 Mock"}})
	case r.URL.Path == "/api/snapshot":
		_ = json.NewEncoder(w).Encode(m.snapshot("cccccccc-0000-4000-8000-000000000005"))
	case r.URL.Path == "/api/events":
		m.eventsHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: sync.ready\ndata: {}\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	case r.URL.Path == "/api/preview/options":
		_ = json.NewEncoder(w).Encode([]collab.ProjectPreviewRole{{Key: "Member", Name: "Member"}})
	case r.URL.Path == "/api/preview/start":
		_ = json.NewEncoder(w).Encode(collab.ProjectPreviewTicket{
			ContextID: "dddddddd-0000-4000-8000-000000000005",
			ExpiresAt: time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
			Token:     strings.Repeat("a", 64),
		})
	case r.URL.Path == "/api/preview/end":
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Path == "/api/preview/snapshot":
		m.mu.Lock()
		m.pvTokenSeen = append(m.pvTokenSeen, r.Header.Get("X-Preview-Context"))
		hidden := m.pvHidden
		m.mu.Unlock()
		if hidden {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(m.snapshot("dddddddd-0000-4000-8000-000000000005"))
	case r.URL.Path == "/api/preview/read/permissions":
		m.mu.Lock()
		m.pvTokenSeen = append(m.pvTokenSeen, r.Header.Get("X-Preview-Context"))
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(collab.ProjectPreviewSummary{
			Roles:        []collab.ProjectPreviewRole{{Key: "Member", Name: "Member"}},
			Capabilities: []collab.ProjectPreviewCapability{{Permission: "project.view", Decision: "Allowed"}},
		})
	case r.URL.Path == "/api/preview/read/tasks/"+m.nodeID:
		m.mu.Lock()
		m.pvTokenSeen = append(m.pvTokenSeen, r.Header.Get("X-Preview-Context"))
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(collab.ProjectTaskDetail{
			ProjectID: m.projID,
			Task: collab.ProjectTaskView{
				ID: m.nodeID, Title: "预览任务A", Description: "任务说明", State: "Ready",
				AssigneeIDs: []string{m.userID}, Version: 1, EffectiveJoin: "ALL", Deliverable: "Files",
			},
			ExecutionCycle:     1,
			CurrentAttachments: []collab.AttachmentView{{FileID: "f-meta", Name: "spec.pdf", Size: 128}},
			History:            []collab.TaskSubmissionView{},
			Validations:        []collab.TaskValidationView{},
		})
	case r.URL.Path == "/api/preview/events":
		m.mu.Lock()
		m.pvTokenSeen = append(m.pvTokenSeen, r.Header.Get("X-Preview-Context"))
		hidden := m.pvHidden
		m.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if hidden {
			_, _ = io.WriteString(w, "event: preview.hidden\ndata: {}\n\n")
		} else {
			_, _ = io.WriteString(w, "event: sync.ready\ndata: {}\n\n")
		}
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		for {
			select {
			case ev := <-m.pvEvents:
				_, _ = io.WriteString(w, "event: "+ev+"\ndata: {}\n\n")
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
			case <-r.Context().Done():
				return
			}
		}
	case strings.HasPrefix(r.URL.Path, "/api/files/"):
		// Hold download open until request context is cancelled or dlGate is closed.
		select {
		case <-m.dlGate:
			_, _ = io.WriteString(w, "file-bytes")
		case <-r.Context().Done():
		}
	case r.URL.Path == "/api/projects/"+m.projID+"/description":
		_ = json.NewEncoder(w).Encode(collab.ProjectDescriptionView{Text: "desc", Revision: 1, Attachments: []collab.AttachmentView{}})
	case r.URL.Path == "/api/projects/"+m.projID+"/announcements":
		_ = json.NewEncoder(w).Encode(collab.ProjectAnnouncementList{Items: []collab.ProjectAnnouncementView{}})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestCollabP905PermissionMatrixPreviewIsolationAndRefreshDrafts(t *testing.T) {
	opts := collab.ClientOptions{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	}

	// 1. Student permission matrix: zero admin sidebar entries & no project audit tab.
	studentSrv := newP905MockServer(t, false)
	aS, ttS, waitS := newP903Harness(t, 1440, 1200)
	aS.collab.native.clientOpts = opts
	aS.collab.native.panelInput = studentSrv.server.URL
	ttS.Frame()
	if err := ttS.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitS(func() bool { return aS.collab.native.connected }) {
		t.Fatal("student connect failed")
	}
	aS.collab.native.userName, aS.collab.native.password = "student", "pw"
	ttS.Frame()
	if err := ttS.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitS(func() bool { return aS.collab.native.session != nil && aS.collab.native.ws.summaryLoaded }) {
		t.Fatal("student login failed")
	}
	ttS.Frame()
	for _, forbidden := range []string{"流程模板", "批次总览", "账号管理", "平台角色", "全局审计"} {
		if ttS.HasText(forbidden) {
			t.Fatalf("student must not see admin entry %q", forbidden)
		}
	}
	aS.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: studentSrv.projID, Tab: "overview", Filter: "active", DeadlineFilter: "all"})
	if !waitS(func() bool { return aS.collab.native.ws.syncState.Phase == collab.SyncLive }) {
		t.Fatal("student project not live")
	}
	ttS.Frame()
	if ttS.HasText("项目审计") {
		t.Fatal("student must not see project audit tab")
	}

	// 2. Admin: sees all surfaces, normal refresh preserves drafts, preview isolates & cancels downloads.
	adminSrv := newP905MockServer(t, true)
	a, tt, waitFor := newP903Harness(t, 1440, 1400)
	a.collab.native.clientOpts = opts
	a.collab.native.panelInput = adminSrv.server.URL
	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("admin connect failed")
	}
	a.collab.native.userName, a.collab.native.password = "admin", "pw"
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil && a.collab.native.ws.summaryLoaded }) {
		t.Fatal("admin login failed")
	}
	tt.Frame()
	for _, required := range []string{"流程模板", "批次总览", "账号管理", "平台角色", "全局审计"} {
		if !tt.HasText(required) {
			t.Fatalf("admin should see %q", required)
		}
	}

	// Open project settings, verify normal refresh keeps uncommitted timezone draft.
	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: adminSrv.projID, Tab: "settings", Filter: "active", DeadlineFilter: "all"})
	if !waitFor(func() bool { return a.collab.native.ws.syncState.Phase == collab.SyncLive }) {
		t.Fatal("admin project not live")
	}
	a.collab.native.ws.admin.tzDraft = "UTC"
	a.collab.native.ws.admin.tzDraftInit = true
	a.collab.native.ws.admin.tzDraftRev = 1
	a.collab.native.ws.projectSync.RefreshAuthorization()
	if !waitFor(func() bool { return a.collab.native.ws.syncState.Phase == collab.SyncLive }) {
		t.Fatal("admin project did not resync")
	}
	if a.collab.native.ws.admin.tzDraft != "UTC" {
		t.Fatalf("expected normal refresh to preserve valid timezone draft, got %q", a.collab.native.ws.admin.tzDraft)
	}

	// Start an in-flight download and a fake AI/workspace link flow, then enter Role Preview!
	var savedAfterPreview atomic.Bool
	a.collab.native.ws.saveFileHook = func(name string, data []byte) (string, error) {
		savedAfterPreview.Store(true)
		return "mem://" + name, nil
	}
	a.collabDownloadAttachment(adminSrv.projID, collab.AttachmentView{FileID: "f-slow", Name: "slow.txt", Size: 10})
	a.collab.links.flow = &linkFlow{target: linkIdentity{Project: adminSrv.projID, Task: adminSrv.nodeID}}

	a.collab.native.ws.admin.settingsTab = "permissions"
	tt.Frame()
	if !waitFor(func() bool { return a.collab.native.ws.admin.roles.previewOptsOK }) {
		t.Fatal("preview options did not load")
	}
	tt.Frame()
	if err := tt.Click("预览：Member"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.native.ws.preview.client != nil && a.collab.native.ws.preview.state.Phase == collab.SyncLive &&
			a.collab.native.ws.preview.summary != nil
	}) {
		t.Fatal("role preview did not become live")
	}
	close(adminSrv.dlGate)
	if a.collab.links.flow != nil {
		t.Fatal("entering preview must clear AI/workspace link flow")
	}
	if savedAfterPreview.Load() {
		t.Fatal("entering preview must cancel in-flight download before saving")
	}
	tt.Frame()
	if !tt.HasText("角色预览 · 只读") || !tt.HasText("查看项目与交付 · 允许") {
		t.Fatal("expected read-only preview banner and simulated capability table")
	}
	// Open preview task detail -> attachment metadata visible, ZERO download button.
	if err := tt.Click("预览任务A · 待开始"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.ws.preview.detail != nil }) {
		t.Fatal("preview task detail did not load")
	}
	tt.Frame()
	if !tt.HasText("spec.pdf · 128 字节") {
		t.Fatal("expected metadata-only attachment in preview detail")
	}
	if tt.HasText("下载：spec.pdf") {
		t.Fatal("preview must never render attachment download button")
	}

	// Simulate preview.hidden -> tasks disappear.
	adminSrv.pvEvents <- "preview.hidden"
	if !waitFor(func() bool { return a.collab.native.ws.preview.state.Phase == collab.SyncHidden }) {
		t.Fatal("expected SyncHidden on preview.hidden event")
	}
	tt.Frame()
	if !tt.HasText("目标角色当前没有项目查看权") {
		t.Fatal("expected hidden message when role lacks project view permission")
	}

	// Exit preview -> returns cleanly to settings view.
	if err := tt.Click("退出预览"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.ws.preview.client == nil }) {
		t.Fatal("preview did not exit")
	}
	adminSrv.mu.Lock()
	for _, tok := range adminSrv.pvTokenSeen {
		if tok != strings.Repeat("a", 64) {
			t.Fatalf("missing X-Preview-Context on preview request: %q", tok)
		}
	}
	adminSrv.mu.Unlock()
	if collabWebViewsCreated.Load() != 0 || studentSrv.htmlHits.Load() != 0 || adminSrv.htmlHits.Load() != 0 {
		t.Fatalf("webviews=%d htmlHits=%d/%d", collabWebViewsCreated.Load(), studentSrv.htmlHits.Load(), adminSrv.htmlHits.Load())
	}
}

func TestCollabP905RealKestrelAdminRolesTemplatesRosterAuditAndPreview(t *testing.T) {
	kestrel := os.Getenv("ALMA_P905_URL")
	if kestrel == "" {
		t.Skip("ALMA_P905_URL not set")
	}
	dUser, dPass := os.Getenv("ALMA_P905_DIRECTOR"), os.Getenv("ALMA_P905_DIRECTOR_PASS")
	tUser, tPass := os.Getenv("ALMA_P905_TEACHER"), os.Getenv("ALMA_P905_TEACHER_PASS")
	sUser, sPass := os.Getenv("ALMA_P905_STUDENT"), os.Getenv("ALMA_P905_STUDENT_PASS")
	var htmlHits atomic.Int64
	opts := collab.ClientOptions{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		OnRequest: func(_, rawURL, accept string) {
			if strings.Contains(accept, "text/html") || strings.HasSuffix(rawURL, ".html") || strings.HasSuffix(rawURL, ".js") || strings.HasSuffix(rawURL, ".css") {
				htmlHits.Add(1)
			}
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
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

	director, dPass := loginFresh(dUser, dPass, "P905Director-Pass-99!")
	defer director.Client.Close()
	teacher, tPass := loginFresh(tUser, tPass, "P905Teacher-Pass-99!")
	defer teacher.Client.Close()
	student, _ := loginFresh(sUser, sPass, "P905Student-Pass-99!")
	defer student.Client.Close()

	// 1. Director: accounts availability toggle, platform role save, global audit query & CSV export.
	if !director.Session.Capabilities.CanManageAccounts || !director.Session.Capabilities.CanManagePlatformRoles || !director.Session.Capabilities.Audit.CanView {
		t.Fatalf("director missing expected capabilities: %+v", director.Session.Capabilities)
	}
	stuAcc, err := director.Client.LookupManagedAccount(ctx, sUser)
	if err != nil {
		t.Fatalf("lookup student: %v", err)
	}
	dis, err := director.Client.SetAccountAvailability(ctx, stuAcc.UserID, true, stuAcc.Revision, collab.NewUUID())
	if err != nil || !dis.Disabled {
		t.Fatalf("disable student failed: err=%v res=%+v", err, dis)
	}
	if _, err := director.Client.SetAccountAvailability(ctx, stuAcc.UserID, false, dis.Revision, collab.NewUUID()); err != nil {
		t.Fatalf("re-enable student failed: %v", err)
	}
	prList, err := director.Client.ListPlatformRoles(ctx)
	if err != nil {
		t.Fatalf("list platform roles: %v", err)
	}
	if err := director.Client.ExecuteCommand(ctx, "panel.role.save", collab.NewUUID(), collab.SavePlatformRolePayload{
		ExpectedPermissionVersion: prList.PermissionVersion,
		RoleID:                    nil,
		Name:                      "P905课程助教",
		CanCreateProject:          false,
	}, dPass, nil); err != nil {
		t.Fatalf("panel.role.save: %v", err)
	}
	gAudit, err := director.Client.ListAudit(ctx, "", collab.AuditFilter{IncludeSecurity: true}, nil)
	if err != nil || len(gAudit.Entries) == 0 {
		t.Fatalf("global audit list failed: err=%v len=%d", err, len(gAudit.Entries))
	}
	gCSV, err := director.Client.ExportAudit(ctx, "", collab.AuditFilter{IncludeSecurity: true})
	if err != nil || !bytes.Contains(gCSV, []byte(",")) {
		t.Fatalf("global audit export failed: err=%v len=%d", err, len(gCSV))
	}

	// 2. Teacher: Agent Token, Project + Template + Batch + Roster + Project Role + Preview + Project Audit.
	tok, err := teacher.Client.CreateAgentToken(ctx, "p905-mcp", []string{"panel:read"}, 7, nil)
	if err != nil || !strings.HasPrefix(tok.Secret, "cpat_") {
		t.Fatalf("create agent token failed: err=%v prefix=%q", err, tok.Token.Prefix)
	}
	if err := teacher.Client.RevokeAgentToken(ctx, tok.Token.ID); err != nil {
		t.Fatalf("revoke agent token failed: %v", err)
	}

	var createReceipt struct {
		Result struct {
			ProjectID string `json:"projectId"`
		} `json:"result"`
	}
	if err := teacher.Client.ExecuteCommand(ctx, "project.create", collab.NewUUID(), map[string]string{"name": "P9-05 管理与预览实测"}, "", &createReceipt); err != nil {
		t.Fatalf("project.create: %v", err)
	}
	projID := createReceipt.Result.ProjectID
	nodeID := collab.NewUUID()
	if err := teacher.Client.ExecuteCommand(ctx, "graph.patch", collab.NewUUID(), collab.PatchGraphPayload{
		ProjectID: projID, ExpectedGraphRevision: 0,
		Operations: []collab.GraphOp{{Type: "node.create", NodeID: nodeID, Title: "管理验证任务", Description: "d"}},
	}, "", nil); err != nil {
		t.Fatalf("graph.patch: %v", err)
	}
	snap, err := teacher.Client.Snapshot(ctx, projID)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	// Save project as workflow template & create batch.
	tplID := collab.NewUUID()
	tpl := collab.TemplateFromProject(&snap.ProjectProjection)
	tpl.Name = "P905模板"
	if err := teacher.Client.ExecuteCommand(ctx, "workflow.template.save", collab.NewUUID(), map[string]any{
		"templateId": tplID, "expectedVersion": collab.Int64(0), "template": tpl,
	}, "", nil); err != nil {
		t.Fatalf("workflow.template.save: %v", err)
	}
	batchID := collab.NewUUID()
	if err := teacher.Client.ExecuteCommand(ctx, "project.create.template", collab.NewUUID(), map[string]any{
		"templateId": tplID, "templateVersion": collab.Int64(1),
		"name": "P905批次-第1组", "timeZone": "Asia/Shanghai", "startDate": "2026-12-26",
		"batchId": batchID, "batchName": "P905批次", "groupName": "第1组",
	}, "", nil); err != nil {
		t.Fatalf("project.create.template: %v", err)
	}
	batches, err := teacher.Client.ListProjectBatches(ctx)
	if err != nil || len(batches.Batches) == 0 {
		t.Fatalf("list batches failed: err=%v len=%d", err, len(batches.Batches))
	}

	// CSV Roster preview & commit.
	csvRoster := []byte("\uFEFF学号,姓名,班级,项目角色,邮箱\r\np905stu01,测试甲,一班,,\r\n")
	rPrev, err := teacher.Client.PreviewRoster(ctx, projID, "roster.csv", csvRoster, false)
	if err != nil || rPrev.Token == nil {
		t.Fatalf("PreviewRoster failed: err=%v prev=%+v", err, rPrev)
	}
	rCommit, err := teacher.Client.CommitRoster(ctx, projID, "roster.csv", csvRoster, *rPrev.Token, tPass)
	if err != nil || rCommit.Receipt.AddedMembers != 1 {
		t.Fatalf("CommitRoster failed: err=%v res=%+v", err, rCommit)
	}

	// Role preview end-to-end inside real MyGo UI.
	a, tt, waitFor := newP903Harness(t, 1440, 1400)
	a.collab.native.clientOpts = opts
	a.collab.native.panelInput = kestrel
	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatalf("teacher connect failed: %s", a.collab.native.errText)
	}
	a.collab.native.userName, a.collab.native.password = tUser, tPass
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil && a.collab.native.ws.summaryLoaded }) {
		t.Fatal("teacher login failed")
	}
	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "settings", Filter: "active", DeadlineFilter: "all"})
	if !waitFor(func() bool {
		return a.collab.native.ws.syncState.Phase == collab.SyncLive && a.collab.native.ws.admin.roles.previewOptsOK
	}) {
		t.Fatalf("teacher settings/preview options not live")
	}
	a.collab.native.ws.admin.settingsTab = "permissions"
	tt.Frame()
	if err := tt.Click("预览：Owner"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.native.ws.preview.client != nil && a.collab.native.ws.preview.state.Phase == collab.SyncLive &&
			a.collab.native.ws.preview.summary != nil
	}) {
		t.Fatal("real Kestrel preview did not become live")
	}
	tt.Frame()
	if !tt.HasText("角色预览 · 只读") || !tt.HasText("模拟能力") {
		t.Fatal("expected read-only preview UI")
	}
	if err := tt.Click("退出预览"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.ws.preview.client == nil }) {
		t.Fatal("preview did not exit")
	}

	// 3. Student must be denied admin endpoints (403).
	if _, err := student.Client.ListManagedAccounts(ctx); err == nil {
		t.Fatal("expected student to be denied account management")
	}
	if _, err := student.Client.ListWorkflowTemplates(ctx); err == nil {
		t.Fatal("expected student to be denied workflow templates")
	}
	if collabWebViewsCreated.Load() != 0 || htmlHits.Load() != 0 {
		t.Fatalf("webviews=%d htmlHits=%d", collabWebViewsCreated.Load(), htmlHits.Load())
	}
	fmt.Printf("PASS TestCollabP905RealKestrelAdminRolesTemplatesRosterAuditAndPreview: auditRows=%d rosterAdded=%d batches=%d webviews=0 htmlHits=0\n",
		len(gAudit.Entries), rCommit.Receipt.AddedMembers, len(batches.Batches))
}

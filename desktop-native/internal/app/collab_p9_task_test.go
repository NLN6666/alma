package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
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

type p904MockServer struct {
	mu          sync.Mutex
	server      *httptest.Server
	projID      string
	userID      string
	otherID     string
	node1ID     string
	node2ID     string
	nodes       []collab.ProjectTaskView
	edges       []collab.ProjectEdgeView
	comments    []collab.TaskCommentView
	history     []collab.TaskSubmissionView
	files       map[string][]byte
	fileMeta    map[string]collab.AttachmentView
	uploadQuery []string
	submitKeys  []string
	submitCount int
	dropSubmit  bool
	commentMent []string
	commentAtts []string
	curSubID    *string
	curSubAtts  []collab.AttachmentView
	htmlHits    atomic.Int64
	eventsHits  atomic.Int64
}

func newP904MockServer(t *testing.T) *p904MockServer {
	t.Helper()
	n1 := "10000000-0000-4000-8000-000000000001"
	n2 := "10000000-0000-4000-8000-000000000002"
	u1 := "11111111-1111-4111-8111-111111111111"
	u2 := "22222222-2222-4222-8222-222222222222"
	m := &p904MockServer{
		projID:  "aaaaaaaa-0000-4000-8000-000000000004",
		userID:  u1,
		otherID: u2,
		node1ID: n1,
		node2ID: n2,
		nodes: []collab.ProjectTaskView{
			{
				ID: n1, Title: "任务一：交付", Description: "上传交付件", State: "InProgress",
				AssigneeIDs: []string{u1}, Version: 2, X: 80, Y: 120,
				EffectiveJoin: "ALL", Deliverable: "Files",
				Checklist: []collab.TaskChecklistItem{{ID: "cl-1", Text: "自检通过", Required: true, Checked: false}},
			},
			{
				ID: n2, Title: "任务二：联调", Description: "等待任务一完成", State: "Locked",
				AssigneeIDs: []string{u1}, Version: 1, X: 420, Y: 120,
				AwaitingUpstream: true, EffectiveJoin: "ALL", Deliverable: "Text",
			},
		},
		edges:      []collab.ProjectEdgeView{{FromNodeID: n1, ToNodeID: n2, Threshold: "Done"}},
		files:      map[string][]byte{},
		fileMeta:   map[string]collab.AttachmentView{},
		dropSubmit: true,
	}
	m.server = httptest.NewTLSServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.server.Close)
	return m
}

func (m *p904MockServer) snapshot() collab.ProjectSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	manifest := []collab.ProjectManifestEntry{{Key: "project", Fingerprint: p902FP("root:" + m.projID)}}
	for _, n := range m.nodes {
		manifest = append(manifest, collab.ProjectManifestEntry{Key: "node:" + n.ID, Fingerprint: p902FP(fmt.Sprintf("node:%s:%d:%d", n.ID, n.Version, n.CommentCount))})
	}
	manifest = append(manifest, collab.ProjectManifestEntry{Key: "effective:" + m.node2ID, Fingerprint: p902FP("eff:" + m.node2ID)})
	manifest = append(manifest, collab.ProjectManifestEntry{Key: "configured:" + m.node2ID, Fingerprint: p902FP("cfg:" + m.node2ID)})
	manifest = append(manifest, collab.ProjectManifestEntry{Key: "members:" + m.userID[:1], Fingerprint: p902FP("mem:" + m.userID[:1])})
	manifest = append(manifest, collab.ProjectManifestEntry{Key: "members:" + m.otherID[:1], Fingerprint: p902FP("mem:" + m.otherID[:1])})
	sort.Slice(manifest, func(i, j int) bool { return manifest[i].Key < manifest[j].Key })
	return collab.ProjectSnapshot{
		ProjectProjection: collab.ProjectProjection{
			ProjectID:         m.projID,
			Name:              "P9-04 Mock",
			GraphRevision:     1,
			LayoutRevision:    1,
			Seq:               1,
			StreamEpoch:       "eeeeeeee-0000-4000-8000-000000000004",
			TimeZone:          "Asia/Shanghai",
			Progress:          collab.ProjectProgress{ActiveTasks: len(m.nodes)},
			PermissionVersion: collab.ProjectPermissionVersion{Global: 1, Project: 1},
			Capabilities:      collab.ProjectCapabilities{CanAssignTasks: true},
			AssignableMembers: []collab.ProjectMemberView{
				{UserID: m.userID, UserName: "student", IsTeacher: false},
				{UserID: m.otherID, UserName: "teacher", IsTeacher: true},
			},
			Nodes:            append([]collab.ProjectTaskView(nil), m.nodes...),
			EffectiveEdges:   m.edges,
			ConfiguredEdges:  m.edges,
			RemovableMembers: []collab.RemovableProjectMember{},
			Roles:            []collab.ProjectRoleView{},
			Modules:          []collab.ProjectModuleView{},
		},
		ContextID:               "cccccccc-0000-4000-8000-000000000004",
		ProjectionSchemaVersion: collab.ProjectionSchemaVersion,
		ViewDigest:              collab.ManifestDigest(manifest),
		ValidUntil:              time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339),
		BaselineProof:           p902FP("proof:" + m.projID),
		Manifest:                manifest,
	}
}

func (m *p904MockServer) serve(w http.ResponseWriter, r *http.Request) {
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
		_ = json.NewEncoder(w).Encode(collab.SessionView{UserID: m.userID, Capabilities: collab.WorkspaceCapabilities{}})
	case r.URL.Path == "/api/workspace/summary":
		_ = json.NewEncoder(w).Encode(collab.WorkspaceSummary{ActiveProjects: 1, MyTasks: 1})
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
		_ = json.NewEncoder(w).Encode([]collab.ProjectSummary{{ProjectID: m.projID, Name: "P9-04 Mock"}})
	case r.URL.Path == "/api/snapshot":
		_ = json.NewEncoder(w).Encode(m.snapshot())
	case r.URL.Path == "/api/events":
		m.eventsHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: sync.ready\ndata: {}\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	case r.URL.Path == "/api/projects/"+m.projID+"/tasks/"+m.node1ID || r.URL.Path == "/api/projects/"+m.projID+"/tasks/"+m.node2ID:
		nodeID := m.node1ID
		if strings.HasSuffix(r.URL.Path, m.node2ID) {
			nodeID = m.node2ID
		}
		m.mu.Lock()
		var nd collab.ProjectTaskView
		for _, n := range m.nodes {
			if n.ID == nodeID {
				nd = n
				break
			}
		}
		caps := collab.TaskCapabilities{}
		var curSub *string
		var curAtts []collab.AttachmentView
		var hist []collab.TaskSubmissionView
		var cmts []collab.TaskCommentView
		if nodeID == m.node1ID {
			caps = collab.TaskCapabilities{
				CanSubmit:             nd.State == "InProgress",
				CanCheckList:          nd.State == "InProgress",
				CanComment:            true,
				CanAttachFiles:        true,
				CanAttachCommentFiles: true,
			}
			curSub = m.curSubID
			curAtts = append([]collab.AttachmentView(nil), m.curSubAtts...)
			hist = append([]collab.TaskSubmissionView(nil), m.history...)
			cmts = append([]collab.TaskCommentView(nil), m.comments...)
		}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(collab.ProjectTaskDetail{
			ProjectID:              m.projID,
			Task:                   nd,
			ExecutionCycle:         1,
			Capabilities:           caps,
			CurrentSubmissionID:    curSub,
			CurrentAttachments:     curAtts,
			History:                hist,
			Validations:            []collab.TaskValidationView{},
			Comments:               cmts,
			Mentionable:            []collab.ProjectMemberView{{UserID: m.otherID, UserName: "teacher", IsTeacher: true}},
			ReviewEvidence:         []collab.TaskEvidenceView{},
			Activity:               []collab.TaskActivityView{},
			WorkLogs:               []collab.TaskWorkLogView{},
			DescriptionAttachments: []collab.AttachmentView{},
			SignerCandidates:       []collab.ProjectMemberView{},
			IneligibleSigners:      []string{},
			MilestoneConfirmations: []collab.MilestoneConfirmationView{},
			ReviewTurnIDs:          []string{},
		})
	case r.URL.Path == "/api/files" && r.Method == http.MethodPost:
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, "bad multipart", 400)
			return
		}
		part, err := mr.NextPart()
		if err != nil {
			http.Error(w, "missing part", 400)
			return
		}
		data, _ := io.ReadAll(part)
		fid := collab.NewUUID()
		att := collab.AttachmentView{FileID: fid, Name: part.FileName(), Size: len(data)}
		m.mu.Lock()
		m.uploadQuery = append(m.uploadQuery, r.URL.RawQuery)
		m.files[fid] = data
		m.fileMeta[fid] = att
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(att)
	case r.URL.Path == "/api/cmd" && r.Method == http.MethodPost:
		var env struct {
			Type           string          `json:"type"`
			IdempotencyKey string          `json:"idempotencyKey"`
			Payload        json.RawMessage `json:"payload"`
		}
		_ = json.NewDecoder(r.Body).Decode(&env)
		m.mu.Lock()
		defer m.mu.Unlock()
		switch env.Type {
		case "task.checklist.check":
			var p struct {
				ItemID  string `json:"itemId"`
				Checked bool   `json:"checked"`
			}
			_ = json.Unmarshal(env.Payload, &p)
			for i := range m.nodes[0].Checklist {
				if m.nodes[0].Checklist[i].ID == p.ItemID {
					m.nodes[0].Checklist[i].Checked = p.Checked
				}
			}
		case "task.comment.add":
			var p struct {
				Body          string   `json:"body"`
				Mentions      []string `json:"mentions"`
				AttachmentIDs []string `json:"attachmentIds"`
			}
			_ = json.Unmarshal(env.Payload, &p)
			m.commentMent = append([]string(nil), p.Mentions...)
			m.commentAtts = append([]string(nil), p.AttachmentIDs...)
			var atts []collab.AttachmentView
			for _, id := range p.AttachmentIDs {
				if meta, ok := m.fileMeta[id]; ok {
					atts = append(atts, meta)
				}
			}
			who := "student"
			m.comments = append(m.comments, collab.TaskCommentView{
				ID: collab.NewUUID(), AuthorName: &who, Mine: true, Body: p.Body,
				At: time.Now().UTC().Format(time.RFC3339), Attachments: atts,
			})
			m.nodes[0].CommentCount = len(m.comments)
		case "task.submit":
			m.submitKeys = append(m.submitKeys, env.IdempotencyKey)
			already := false
			for _, k := range m.submitKeys[:len(m.submitKeys)-1] {
				if k == env.IdempotencyKey {
					already = true
					break
				}
			}
			if !already {
				var p struct {
					Note          string   `json:"note"`
					AttachmentIDs []string `json:"attachmentIds"`
				}
				_ = json.Unmarshal(env.Payload, &p)
				m.submitCount++
				sid := collab.NewUUID()
				m.curSubID = &sid
				m.curSubAtts = nil
				for _, id := range p.AttachmentIDs {
					if meta, ok := m.fileMeta[id]; ok {
						m.curSubAtts = append(m.curSubAtts, meta)
					}
				}
				note := p.Note
				m.history = append(m.history, collab.TaskSubmissionView{
					ID: sid, SubmittedVersion: 2, ExecutionCycle: 1, Note: &note, Attachments: m.curSubAtts,
				})
				m.nodes[0].State = "InReview"
				m.nodes[0].Version = 3
			}
			if m.dropSubmit {
				m.dropSubmit = false
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, `{"code":"BAD_GATEWAY"}`)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(collab.CommandReceipt{
			OK: true, CommandID: collab.NewUUID(), TransactionID: collab.NewUUID(),
			Streams: []collab.CommandStreamReceipt{{Scope: "project", ProjectID: m.projID, Seq: 2, Epoch: "eeeeeeee-0000-4000-8000-000000000004"}},
			Result:  json.RawMessage(`{}`),
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestCollabP904CanvasDrawerSyncAndLostReceiptVerifyOnce(t *testing.T) {
	srv := newP904MockServer(t)
	opts := collab.ClientOptions{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	}
	a, tt, waitFor := newP903Harness(t, 1440, 1600)
	a.collab.native.clientOpts = opts
	a.collab.native.panelInput = srv.server.URL
	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("connect failed")
	}
	a.collab.native.userName, a.collab.native.password = "student", "pw"
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil && a.collab.native.ws.summaryLoaded }) {
		t.Fatal("login failed")
	}

	// Open canvas and single-click node 1 to open the native task drawer.
	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: srv.projID, Tab: "canvas", Filter: "active", DeadlineFilter: "all"})
	if !waitFor(func() bool {
		return a.collab.native.ws.syncState.Phase == collab.SyncLive && a.collab.native.ws.canvas.lastW > 0
	}) {
		t.Fatal("canvas not live")
	}
	cs := &a.collab.native.ws.canvas
	cr := p903CanvasRect(t, a)
	lx, ly := cs.graphToLocal(80+collab.GraphCardW/2, 120+collab.GraphCardH/2)
	tt.ClickAt(cr.X+lx, cr.Y+ly)
	tt.Frame()
	if !waitFor(func() bool { return a.collab.native.ws.task.detail != nil }) {
		t.Fatalf("drawer detail did not load: err=%s", a.collab.native.ws.task.errText)
	}
	tt.Frame()
	if !tt.HasText("→ 任务二：联调（必须完成）") {
		t.Fatal("expected clickable downstream dependency link in drawer")
	}

	// The canvas and drawer have independent scroll areas. Click only visible actions.
	clickDrawer := func(label string) error {
		tt.Frame()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing drawer control %q", label)
		}
		scroll := &a.collab.native.ws.drawerScroll
		view := p903CanvasRect(t, a)
		if r.Y < view.Y || r.Y+r.H > view.Y+view.H {
			scroll.Y = max(0, min(scroll.MaxY, scroll.Y+r.Y-view.Y-view.H/2))
			tt.Frame()
		}
		return tt.Click(label)
	}
	// Toggle required checklist item.
	if err := clickDrawer("☐ 自检通过 [必做]"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return srv.nodes[0].Checklist[0].Checked
	}) {
		t.Fatal("checklist item did not toggle on server")
	}

	// Upload comment attachment (must have 2 params, NO expectedVersion) and send @mention comment.
	a.collab.native.ws.pickFileHook = func() (string, []byte, error) {
		return "comment.txt", []byte("cmt-bytes"), nil
	}
	a.collabPickAndUploadAttachment("comment", srv.projID, srv.node1ID, nil)
	if !waitFor(func() bool { return len(a.collab.native.ws.task.uploadedIDs("comment")) == 1 }) {
		t.Fatal("comment attachment upload failed")
	}
	a.collab.native.ws.task.commentBody = "请 @teacher 查收"
	tt.Frame()
	if err := clickDrawer("发表评论"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.comments) == 1
	}) {
		t.Fatal("comment did not post")
	}
	srv.mu.Lock()
	if len(srv.commentMent) != 1 || srv.commentMent[0] != srv.otherID {
		t.Fatalf("expected teacher mention, got %v", srv.commentMent)
	}
	if len(srv.commentAtts) != 1 {
		t.Fatalf("expected 1 comment attachment, got %v", srv.commentAtts)
	}
	if strings.Contains(srv.uploadQuery[0], "expectedVersion") {
		t.Fatalf("comment upload must not send expectedVersion: %s", srv.uploadQuery[0])
	}
	srv.mu.Unlock()

	// Upload submission attachment (must have 3 params WITH expectedVersion=2).
	a.collab.native.ws.pickFileHook = func() (string, []byte, error) {
		return "deliverable.txt", []byte("sub-bytes"), nil
	}
	ver := collab.Int64(2)
	a.collabPickAndUploadAttachment("submission", srv.projID, srv.node1ID, &ver)
	if !waitFor(func() bool { return len(a.collab.native.ws.task.uploadedIDs("submission")) == 1 }) {
		t.Fatal("submission attachment upload failed")
	}
	srv.mu.Lock()
	if !strings.Contains(srv.uploadQuery[1], "expectedVersion=2") {
		t.Fatalf("submission upload must send expectedVersion=2, got %s", srv.uploadQuery[1])
	}
	srv.mu.Unlock()

	// Submit deliverable -> server commits then drops receipt (502).
	a.collab.native.ws.task.subNote = "交付说明"
	tt.Frame()
	if err := clickDrawer("提交审核"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.ws.task.pending != nil && a.collab.native.ws.task.pending.unknown }) {
		t.Fatal("expected unknown-outcome pending command after 502")
	}
	tt.Frame()
	if tt.HasText("使用原请求重试") {
		t.Fatal("retry button must be hidden until remote state is verified")
	}
	// Verify remote state first.
	if err := clickDrawer("先核实远端状态"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.native.ws.task.pending != nil && a.collab.native.ws.task.pending.verified &&
			a.collab.native.ws.syncState.Phase == collab.SyncLive && a.collab.native.ws.syncState.Projection != nil
	}) {
		t.Fatal("verify remote state did not complete")
	}
	tt.Frame()
	if err := clickDrawer("使用原请求重试"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.ws.task.pending == nil && !a.collab.native.ws.task.busy }) {
		t.Fatal("retry with original key did not clear pending command")
	}

	srv.mu.Lock()
	subCount := srv.submitCount
	keys := append([]string(nil), srv.submitKeys...)
	srv.mu.Unlock()
	if subCount != 1 {
		t.Fatalf("expected exactly 1 submission execution, got %d", subCount)
	}
	if len(keys) != 2 || keys[0] != keys[1] {
		t.Fatalf("expected retry to reuse exact original idempotencyKey, got %v", keys)
	}
	if collabWebViewsCreated.Load() != 0 || srv.htmlHits.Load() != 0 {
		t.Fatalf("webviews=%d htmlHits=%d", collabWebViewsCreated.Load(), srv.htmlHits.Load())
	}
}

type dropOnceSubmitRT struct {
	base    http.RoundTripper
	dropped atomic.Bool
}

func (rt *dropOnceSubmitRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/api/cmd" && req.Method == http.MethodPost && !rt.dropped.Load() {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte(`"task.submit"`)) && rt.dropped.CompareAndSwap(false, true) {
			resp, err := rt.base.RoundTrip(req)
			if err == nil && resp != nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
			// Simulate connection drop AFTER Kestrel committed the submission.
			return nil, io.ErrUnexpectedEOF
		}
	}
	return rt.base.RoundTrip(req)
}

func TestCollabP904RealKestrelTwoAccountDeliveryAndAudit(t *testing.T) {
	kestrel := os.Getenv("ALMA_P904_URL")
	if kestrel == "" {
		t.Skip("ALMA_P904_URL not set")
	}
	tUser, tPass := os.Getenv("ALMA_P904_TEACHER"), os.Getenv("ALMA_P904_TEACHER_PASS")
	sUser, sPass := os.Getenv("ALMA_P904_STUDENT"), os.Getenv("ALMA_P904_STUDENT_PASS")
	baseTR := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	var htmlHits atomic.Int64
	onReq := func(_, rawURL, accept string) {
		if strings.Contains(accept, "text/html") || strings.HasSuffix(rawURL, ".html") || strings.HasSuffix(rawURL, ".js") || strings.HasSuffix(rawURL, ".css") {
			htmlHits.Add(1)
		}
	}
	opts := collab.ClientOptions{Transport: baseTR, OnRequest: onReq}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	loginAndEnsurePass := func(user, pass, fresh string) (*collab.SessionState, string) {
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

	teacher, tPass := loginAndEnsurePass(tUser, tPass, "P904Teacher-Pass-99!")
	defer teacher.Client.Close()
	studentAPI, sPass := loginAndEnsurePass(sUser, sPass, "P904Student-Pass-99!")
	defer studentAPI.Client.Close()

	// Teacher creates project with TSelf, T1 (Files + required checklist), and T2 (depends on T1 Done).
	var createReceipt struct {
		Result struct {
			ProjectID string `json:"projectId"`
		} `json:"result"`
	}
	if err := teacher.Client.ExecuteCommand(ctx, "project.create", collab.NewUUID(), map[string]string{"name": "P9-04 交付闭环实测"}, "", &createReceipt); err != nil {
		t.Fatalf("project.create: %v", err)
	}
	projID := createReceipt.Result.ProjectID
	if err := teacher.Client.ExecuteCommand(ctx, "project.member.add", collab.NewUUID(), map[string]string{
		"projectId": projID,
		"userId":    studentAPI.Session.UserID,
	}, tPass, nil); err != nil {
		t.Fatalf("project.member.add: %v", err)
	}

	tSelfID, t1ID, t2ID, clID := collab.NewUUID(), collab.NewUUID(), collab.NewUUID(), collab.NewUUID()
	if err := teacher.Client.ExecuteCommand(ctx, "graph.patch", collab.NewUUID(), collab.PatchGraphPayload{
		ProjectID:             projID,
		ExpectedGraphRevision: 0,
		Operations: []collab.GraphOp{
			{Type: "node.create", NodeID: tSelfID, Title: "TSelf 自审校验", Description: "教师自交自审拒绝"},
			{Type: "deliverable.set", NodeID: tSelfID, Deliverable: "Text"},
			{Type: "node.create", NodeID: t1ID, Title: "T1 附件交付", Description: "提交真实文件"},
			{Type: "deliverable.set", NodeID: t1ID, Deliverable: "Files"},
			{Type: "checklist.set", NodeID: t1ID, Items: []collab.ChecklistItemInput{{ID: clID, Text: "已完成自检", Required: true}}},
			{Type: "node.create", NodeID: t2ID, Title: "T2 下游验证", Description: "依赖 T1 完成"},
			{Type: "edge.add", FromNodeID: t1ID, ToNodeID: t2ID},
		},
	}, "", nil); err != nil {
		t.Fatalf("graph.patch: %v", err)
	}
	// Verify NO_OTHER_REVIEWER refusal when assigning the sole teacher to TSelf.
	if err := teacher.Client.ExecuteCommand(ctx, "task.assign", collab.NewUUID(), map[string]any{
		"projectId": projID, "nodeId": tSelfID, "assigneeIds": []string{teacher.Session.UserID}, "expectedVersion": collab.Int64(1),
	}, "", nil); err == nil || !strings.Contains(collab.DescribeError(err), "审核") {
		t.Fatalf("expected NO_OTHER_REVIEWER refusal on TSelf, got: %v (%s)", err, collab.DescribeError(err))
	}
	// Read exact post-patch versions from snapshot before assigning T1 and T2.
	snap0, err := teacher.Client.Snapshot(ctx, projID)
	if err != nil {
		t.Fatalf("Snapshot after graph.patch: %v", err)
	}
	verOf := func(id string) collab.Int64 {
		for _, n := range snap0.Nodes {
			if n.ID == id {
				return n.Version
			}
		}
		t.Fatalf("node %s missing from snapshot", id)
		return 0
	}
	if err := teacher.Client.ExecuteCommand(ctx, "task.assign", collab.NewUUID(), map[string]any{
		"projectId": projID, "nodeId": t1ID, "assigneeIds": []string{studentAPI.Session.UserID}, "expectedVersion": verOf(t1ID),
	}, "", nil); err != nil {
		t.Fatalf("assign T1: %v", err)
	}
	if err := teacher.Client.ExecuteCommand(ctx, "task.assign", collab.NewUUID(), map[string]any{
		"projectId": projID, "nodeId": t2ID, "assigneeIds": []string{studentAPI.Session.UserID}, "expectedVersion": verOf(t2ID),
	}, "", nil); err != nil {
		t.Fatalf("assign T2: %v", err)
	}

	// Student opens native Alma desktop app with drop-once transport for task.submit.
	studentTR := &dropOnceSubmitRT{base: baseTR}
	a, tt, waitFor := newP903Harness(t, 1440, 1600)
	a.collab.native.clientOpts = collab.ClientOptions{Transport: studentTR, OnRequest: onReq}
	a.collab.native.panelInput = kestrel
	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatalf("student connect failed: %s", a.collab.native.errText)
	}
	a.collab.native.userName, a.collab.native.password = sUser, sPass
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil && a.collab.native.ws.summaryLoaded }) {
		t.Fatal("student login failed")
	}

	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "tasks", TaskID: t1ID, Filter: "active", DeadlineFilter: "all"})
	if !waitFor(func() bool {
		return a.collab.native.ws.syncState.Phase == collab.SyncLive && a.collab.native.ws.task.detail != nil
	}) {
		t.Fatalf("student task detail not live: err=%s", a.collab.native.ws.task.errText)
	}
	tt.Frame()
	// Start T1 and toggle required checklist item.
	if err := tt.Click("开始任务"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.native.ws.task.detail != nil && a.collab.native.ws.task.detail.Task.State == "InProgress"
	}) {
		t.Fatalf("start T1 failed: err=%s", a.collab.native.ws.task.actionErr)
	}
	tt.Frame()
	if err := tt.Click("☐ 已完成自检 [必做]"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return len(a.collab.native.ws.task.detail.Task.Checklist) == 1 && a.collab.native.ws.task.detail.Task.Checklist[0].Checked
	}) {
		t.Fatal("checklist toggle did not sync")
	}

	// Upload comment attachment (cmt.txt) and post comment.
	cmtBytes := []byte("real-comment-attachment-v1\n")
	a.collab.native.ws.pickFileHook = func() (string, []byte, error) { return "cmt.txt", cmtBytes, nil }
	a.collabPickAndUploadAttachment("comment", projID, t1ID, nil)
	if !waitFor(func() bool { return len(a.collab.native.ws.task.uploadedIDs("comment")) == 1 }) {
		t.Fatalf("comment upload failed: %+v", a.collab.native.ws.task.uploads["comment"])
	}
	a.collab.native.ws.task.commentBody = "已上传注释附件"
	tt.Frame()
	if err := tt.Click("发表评论"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return len(a.collab.native.ws.task.detail.Comments) == 1 }) {
		t.Fatalf("comment post failed: err=%s", a.collab.native.ws.task.actionErr)
	}
	// Exercise the native drawer download button byte-for-byte against real Kestrel.
	var savedMu sync.Mutex
	var savedName string
	var savedBytes []byte
	a.collab.native.ws.saveFileHook = func(name string, data []byte) (string, error) {
		savedMu.Lock()
		savedName, savedBytes = name, append([]byte(nil), data...)
		savedMu.Unlock()
		return "memory://" + name, nil
	}
	tt.Frame()
	if err := tt.Click(fmt.Sprintf("下载：cmt.txt（%d B）", len(cmtBytes))); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		savedMu.Lock()
		defer savedMu.Unlock()
		return savedName == "cmt.txt" && bytes.Equal(savedBytes, cmtBytes)
	}) {
		savedMu.Lock()
		gotName, gotLen := savedName, len(savedBytes)
		savedMu.Unlock()
		t.Fatalf("UI comment attachment download mismatch: name=%q len=%d notice=%s", gotName, gotLen, a.collab.native.ws.attachNotice)
	}

	// Upload submission attachment (sub.txt) with expectedVersion.
	subBytes := []byte("real-submission-deliverable-v1\n")
	a.collab.native.ws.pickFileHook = func() (string, []byte, error) { return "sub.txt", subBytes, nil }
	curVer := a.collab.native.ws.task.detail.Task.Version
	a.collabPickAndUploadAttachment("submission", projID, t1ID, &curVer)
	if !waitFor(func() bool { return len(a.collab.native.ws.task.uploadedIDs("submission")) == 1 }) {
		t.Fatalf("submission upload failed: %+v", a.collab.native.ws.task.uploads["submission"])
	}

	// Submit T1 -> dropOnceSubmitRT drops response AFTER Kestrel commits!
	a.collab.native.ws.task.subNote = "首次交付"
	tt.Frame()
	if err := tt.Click("提交审核"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.ws.task.pending != nil && a.collab.native.ws.task.pending.unknown }) {
		t.Fatalf("expected unknown pending command after EOF: err=%s", a.collab.native.ws.task.actionErr)
	}
	tt.Frame()
	if tt.HasText("使用原请求重试") {
		t.Fatal("retry button must stay hidden before remote verification")
	}
	// Verify remote state then retry with exact original idempotencyKey.
	if err := tt.Click("先核实远端状态"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool {
		return a.collab.native.ws.task.pending != nil && a.collab.native.ws.task.pending.verified &&
			a.collab.native.ws.syncState.Phase == collab.SyncLive && a.collab.native.ws.syncState.Projection != nil
	}) {
		t.Fatal("verify failed")
	}
	tt.Frame()
	if err := tt.Click("使用原请求重试"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.ws.task.pending == nil && !a.collab.native.ws.task.busy }) {
		t.Fatalf("retry failed: err=%s", a.collab.native.ws.task.actionErr)
	}

	// Verify DB has exactly 1 submission, student cannot review own submission (403 SELF_REVIEW).
	dStudent, err := studentAPI.Client.TaskDetail(ctx, projID, t1ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(dStudent.History) != 1 || len(dStudent.CurrentAttachments) != 1 || len(dStudent.Comments) != 1 || len(dStudent.Comments[0].Attachments) != 1 {
		t.Fatalf("unexpected detail counts: hist=%d curAtts=%d comments=%d cmtAtts=%d",
			len(dStudent.History), len(dStudent.CurrentAttachments), len(dStudent.Comments), len(dStudent.Comments[0].Attachments))
	}
	if dStudent.CurrentAttachments[0].FileID == dStudent.Comments[0].Attachments[0].FileID {
		t.Fatal("submission and comment attachment IDs must be distinct")
	}

	// Teacher inspects detail, verifies self-review refusal on student, rejects with review attachment.
	dTeacher, err := teacher.Client.TaskDetail(ctx, projID, t1ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := studentAPI.Client.ExecuteCommand(ctx, "review.approve", collab.NewUUID(), map[string]any{
		"projectId": projID, "nodeId": t1ID, "expectedVersion": dTeacher.Task.Version,
		"submissionId": *dTeacher.CurrentSubmissionID, "evidenceDigest": *dTeacher.ReviewEvidenceDigest,
	}, "", nil); err == nil {
		t.Fatal("expected student self-review to be refused")
	} else {
		var apiErr *collab.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for student self-review, got: %v", err)
		}
	}
	// Byte-for-byte download check for submission & comment attachments.
	dlSub, err := teacher.Client.DownloadFile(ctx, projID, dTeacher.CurrentAttachments[0].FileID)
	if err != nil || !bytes.Equal(dlSub, subBytes) {
		t.Fatalf("sub.txt mismatch: err=%v len=%d", err, len(dlSub))
	}
	dlCmt, err := teacher.Client.DownloadFile(ctx, projID, dTeacher.Comments[0].Attachments[0].FileID)
	if err != nil || !bytes.Equal(dlCmt, cmtBytes) {
		t.Fatalf("cmt.txt mismatch: err=%v len=%d", err, len(dlCmt))
	}

	// Reject with review attachment (NO expectedVersion).
	revBytes := []byte("real-review-feedback-v1\n")
	revAtt, err := teacher.Client.UploadAttachment(ctx, projID, t1ID, nil, collab.NewUUID(), "rev.txt", revBytes)
	if err != nil {
		t.Fatalf("review upload: %v", err)
	}
	if err := teacher.Client.ExecuteCommand(ctx, "review.reject", collab.NewUUID(), map[string]any{
		"projectId": projID, "nodeId": t1ID, "expectedVersion": dTeacher.Task.Version,
		"submissionId": *dTeacher.CurrentSubmissionID, "evidenceDigest": *dTeacher.ReviewEvidenceDigest,
		"reason": "请补充测试输出", "attachmentIds": []string{revAtt.FileID},
	}, "", nil); err != nil {
		t.Fatalf("review reject: %v", err)
	}

	// Verify stale version submission is rejected with 409 VERSION_CONFLICT.
	staleVer := dTeacher.Task.Version - 1
	err = studentAPI.Client.ExecuteCommand(ctx, "task.submit", collab.NewUUID(), map[string]any{
		"projectId": projID, "nodeId": t1ID, "expectedVersion": staleVer,
		"attachmentIds": []string{dStudent.CurrentAttachments[0].FileID},
	}, "", nil)
	if err == nil || !strings.Contains(err.Error(), "version") && !strings.Contains(collab.DescribeError(err), "其他操作已更新") {
		t.Fatalf("expected stale version refusal, got: %v", err)
	}

	// Student resubmits T1 with a fresh submission attachment; teacher approves -> T2 unlocks live via SSE!
	dStudent2, err := studentAPI.Client.TaskDetail(ctx, projID, t1ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Check review attachment downloaded byte-for-byte & isolated from comment/submission.
	if len(dStudent2.History[0].Review.Attachments) != 1 {
		t.Fatalf("expected 1 review attachment, got %+v", dStudent2.History[0].Review)
	}
	dlRev, err := studentAPI.Client.DownloadFile(ctx, projID, dStudent2.History[0].Review.Attachments[0].FileID)
	if err != nil || !bytes.Equal(dlRev, revBytes) {
		t.Fatalf("rev.txt mismatch: err=%v len=%d", err, len(dlRev))
	}

	subAtt2, err := studentAPI.Client.UploadAttachment(ctx, projID, t1ID, &dStudent2.Task.Version, collab.NewUUID(), "sub2.txt", []byte("sub-v2\n"))
	if err != nil {
		t.Fatalf("sub2 upload: %v", err)
	}
	if err := studentAPI.Client.ExecuteCommand(ctx, "task.submit", collab.NewUUID(), map[string]any{
		"projectId": projID, "nodeId": t1ID, "expectedVersion": dStudent2.Task.Version,
		"note": "已补充", "attachmentIds": []string{subAtt2.FileID},
	}, "", nil); err != nil {
		t.Fatalf("resubmit: %v", err)
	}
	dTeacher2, err := teacher.Client.TaskDetail(ctx, projID, t1ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := teacher.Client.ExecuteCommand(ctx, "review.approve", collab.NewUUID(), map[string]any{
		"projectId": projID, "nodeId": t1ID, "expectedVersion": dTeacher2.Task.Version,
		"submissionId": *dTeacher2.CurrentSubmissionID, "evidenceDigest": *dTeacher2.ReviewEvidenceDigest,
		"note": "审核通过",
	}, "", nil); err != nil {
		t.Fatalf("approve: %v", err)
	}

	// Verify student's live SSE projection updates T1=Done and unlocks T2=Ready!
	if !waitFor(func() bool {
		proj := a.collab.native.ws.syncState.Projection
		if proj == nil {
			return false
		}
		var s1, s2 string
		for _, n := range proj.Nodes {
			if n.ID == t1ID {
				s1 = n.State
			} else if n.ID == t2ID {
				s2 = n.State
			}
		}
		return s1 == "Done" && s2 == "Ready"
	}) {
		t.Fatalf("live SSE did not reflect T1=Done and T2=Ready")
	}

	if collabWebViewsCreated.Load() != 0 || htmlHits.Load() != 0 {
		t.Fatalf("expected 0 webviews and 0 htmlHits, got webviews=%d htmlHits=%d", collabWebViewsCreated.Load(), htmlHits.Load())
	}
	fmt.Printf("PASS TestCollabP904RealKestrelTwoAccountDeliveryAndAudit: submissions=%d cmtAtts=1 revAtts=1 t1=Done t2=Ready webviews=0 htmlHits=0\n",
		len(dTeacher2.History))
}

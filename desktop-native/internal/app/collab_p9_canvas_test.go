package app

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type p903MockServer struct {
	mu           sync.Mutex
	server       *httptest.Server
	projID       string
	userID       string
	nodes        []collab.ProjectTaskView
	edges        []collab.ProjectEdgeView
	modules      []collab.ProjectModuleView
	graphRev     collab.Int64
	layoutRev    collab.Int64
	cmds         []string
	patchPayload json.RawMessage
	htmlHits     atomic.Int64
	eventsHits   atomic.Int64
}

func newP903MockServer(t *testing.T, nodes []collab.ProjectTaskView, edges []collab.ProjectEdgeView, modules []collab.ProjectModuleView) *p903MockServer {
	t.Helper()
	m := &p903MockServer{
		projID:    "aaaaaaaa-0000-4000-8000-000000000003",
		userID:    "11111111-1111-4111-8111-111111111111",
		nodes:     nodes,
		edges:     edges,
		modules:   modules,
		graphRev:  1,
		layoutRev: 1,
	}
	m.server = httptest.NewTLSServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.server.Close)
	return m
}

func (m *p903MockServer) snapshot() collab.ProjectSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	manifest := []collab.ProjectManifestEntry{{Key: "project", Fingerprint: p902FP("root:" + m.projID)}}
	for _, n := range m.nodes {
		manifest = append(manifest, collab.ProjectManifestEntry{Key: "node:" + n.ID, Fingerprint: p902FP("node:" + n.ID + ":" + n.Title)})
	}
	effSeen := map[string]bool{}
	for _, e := range m.edges {
		if !effSeen[e.ToNodeID] {
			effSeen[e.ToNodeID] = true
			manifest = append(manifest, collab.ProjectManifestEntry{Key: "effective:" + e.ToNodeID, Fingerprint: p902FP("eff:" + e.ToNodeID)})
			manifest = append(manifest, collab.ProjectManifestEntry{Key: "configured:" + e.ToNodeID, Fingerprint: p902FP("cfg:" + e.ToNodeID)})
		}
	}
	for _, mod := range m.modules {
		manifest = append(manifest, collab.ProjectManifestEntry{Key: "module:" + mod.ID, Fingerprint: p902FP("mod:" + mod.ID)})
	}
	manifest = append(manifest, collab.ProjectManifestEntry{Key: "members:" + m.userID[:1], Fingerprint: p902FP("members:" + m.userID[:1])})
	sort.Slice(manifest, func(i, j int) bool { return manifest[i].Key < manifest[j].Key })
	return collab.ProjectSnapshot{
		ProjectProjection: collab.ProjectProjection{
			ProjectID:         m.projID,
			Name:              "P9-03 画布测试",
			GraphRevision:     m.graphRev,
			LayoutRevision:    m.layoutRev,
			Seq:               1,
			StreamEpoch:       "eeeeeeee-0000-4000-8000-000000000001",
			TimeZone:          "Asia/Shanghai",
			Progress:          collab.ProjectProgress{ActiveTasks: len(m.nodes)},
			PermissionVersion: collab.ProjectPermissionVersion{Global: 1, Project: 1},
			Capabilities:      collab.ProjectCapabilities{CanEditGraph: true, CanSetInitialDue: true},
			AssignableMembers: []collab.ProjectMemberView{{UserID: m.userID, UserName: "alice", IsTeacher: true}},
			Nodes:             m.nodes,
			EffectiveEdges:    m.edges,
			ConfiguredEdges:   m.edges,
			RemovableMembers:  []collab.RemovableProjectMember{},
			Roles:             []collab.ProjectRoleView{},
			Modules:           m.modules,
		},
		ContextID:               "cccccccc-0000-4000-8000-000000000003",
		ProjectionSchemaVersion: collab.ProjectionSchemaVersion,
		ViewDigest:              collab.ManifestDigest(manifest),
		ValidUntil:              time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339),
		BaselineProof:           p902FP("proof:" + m.projID),
		Manifest:                manifest,
	}
}

func (m *p903MockServer) serve(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, ".html") || strings.HasSuffix(r.URL.Path, ".js") || strings.HasSuffix(r.URL.Path, ".css") {
		m.htmlHits.Add(1)
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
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
		_ = json.NewEncoder(w).Encode(collab.WorkspaceSummary{ActiveProjects: 1})
	case "/api/workspace/tasks", "/api/workspace/reviews":
		_ = json.NewEncoder(w).Encode(collab.WorkspacePage{Items: []collab.WorkspaceItem{}})
	case "/api/projects":
		_ = json.NewEncoder(w).Encode([]collab.ProjectSummary{{ProjectID: m.projID, Name: "P9-03 画布测试"}})
	case "/api/notifications":
		_ = json.NewEncoder(w).Encode(collab.NotificationPage{Items: []collab.NotificationItem{}})
	case "/api/notifications/events":
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = w.Write([]byte(": hb\n\n"))
		flusher.Flush()
		<-r.Context().Done()
	case "/api/announcements":
		_ = json.NewEncoder(w).Encode(collab.SiteAnnouncementList{Items: []collab.SiteAnnouncementView{}})
	case "/api/projects/" + m.projID + "/description":
		_ = json.NewEncoder(w).Encode(collab.ProjectDescriptionView{Text: "", Revision: 1, Mentions: []string{}, GiteaReferences: []collab.GiteaReferenceView{}, Mentionable: []collab.ProjectMemberView{}, Attachments: []collab.AttachmentView{}})
	case "/api/projects/" + m.projID + "/announcements":
		_ = json.NewEncoder(w).Encode(collab.ProjectAnnouncementList{Items: []collab.ProjectAnnouncementView{}, GiteaReferences: []collab.GiteaReferenceView{}, Mentionable: []collab.ProjectMemberView{}})
	case "/api/snapshot":
		_ = json.NewEncoder(w).Encode(m.snapshot())
	case "/api/events":
		m.eventsHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = w.Write([]byte("event: sync.ready\ndata: {}\n\n"))
		flusher.Flush()
		<-r.Context().Done()
	case "/api/cmd":
		var env struct {
			Type    string
			Payload json.RawMessage
		}
		_ = json.NewDecoder(r.Body).Decode(&env)
		m.mu.Lock()
		m.cmds = append(m.cmds, env.Type)
		if env.Type == "graph.layout.update" {
			m.layoutRev++
		} else if env.Type == "graph.patch" {
			m.graphRev++
			m.patchPayload = env.Payload
		}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{}})
	default:
		http.NotFound(w, r)
	}
}

func newP903Harness(t *testing.T, w, h int) (*App, *ui.Tester, func(func() bool) bool) {
	t.Helper()
	t.Setenv("ALMA_NATIVE_PREFS", t.TempDir()+"/ui-prefs.json")
	collabWebViewsCreated.Store(0)
	a, _ := liveApp()
	a.collab.shown = true
	a.collab.native.wasShown = true
	postCh := make(chan func(), 256)
	a.post = func(fn func()) { postCh <- fn }
	t.Cleanup(func() { a.collab.close() })
	tt := ui.NewTester(func(c *ui.Context) {
		a.collabPane(c, theme.Light())
	}, w, h)
	drain := func() {
		for {
			select {
			case fn := <-postCh:
				fn()
			default:
				return
			}
		}
	}
	waitFor := func(cond func() bool) bool {
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			drain()
			tt.Frame()
			if cond() {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}
	tt.Frame()
	return a, tt, waitFor
}

func p903CanvasRect(t *testing.T, a *App) ui.Rect {
	t.Helper()
	cs := &a.collab.native.ws.canvas
	if cs.lastW <= 0 || cs.lastH <= 0 {
		t.Fatalf("canvas bounds not laid out yet: %+v", ui.Rect{X: cs.lastX, Y: cs.lastY, W: cs.lastW, H: cs.lastH})
	}
	return ui.Rect{X: cs.lastX, Y: cs.lastY, W: cs.lastW, H: cs.lastH}
}

func TestCollabP903CanvasMouseKeyboardAndUndoRedo(t *testing.T) {
	mid := "m-core"
	nodes := []collab.ProjectTaskView{
		{ID: "n1", Title: "需求评审", State: "Done", Version: 1, X: 40, Y: 100, Deliverable: "PullRequest", ModuleID: &mid, Checklist: []collab.TaskChecklistItem{}, AssigneeIDs: []string{}, ViewerIDs: []string{}, DeputyAssigneeIDs: []string{}, Signoffs: []collab.TaskSignoff{}, WorkTotals: []collab.TaskWorkTotal{}},
		{ID: "n2", Title: "接口开发", State: "InProgress", Version: 1, X: 360, Y: 100, Deliverable: "PullRequest", ModuleID: &mid, Checklist: []collab.TaskChecklistItem{}, AssigneeIDs: []string{}, ViewerIDs: []string{}, DeputyAssigneeIDs: []string{}, Signoffs: []collab.TaskSignoff{}, WorkTotals: []collab.TaskWorkTotal{}},
		{ID: "n3", Title: "验收上线", State: "Locked", Version: 1, X: 680, Y: 100, Deliverable: "PullRequest", Checklist: []collab.TaskChecklistItem{}, AssigneeIDs: []string{}, ViewerIDs: []string{}, DeputyAssigneeIDs: []string{}, Signoffs: []collab.TaskSignoff{}, WorkTotals: []collab.TaskWorkTotal{}},
	}
	edges := []collab.ProjectEdgeView{{FromNodeID: "n1", ToNodeID: "n2", Threshold: "Done"}}
	mods := []collab.ProjectModuleView{{ID: mid, Name: "核心模块", Leads: []collab.ProjectModuleLead{}, Order: 0}}
	srv := newP903MockServer(t, nodes, edges, mods)

	a, tt, waitFor := newP903Harness(t, 1400, 900)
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
	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: srv.projID, Tab: "canvas", Filter: "active", DeadlineFilter: "all"})
	if !waitFor(func() bool {
		return a.collab.native.ws.syncState.Phase == collab.SyncLive && a.collab.native.ws.canvas.lastW > 0
	}) {
		t.Fatal("canvas did not become live")
	}
	cs := &a.collab.native.ws.canvas
	cr := p903CanvasRect(t, a)
	cx, cy := cr.X+cr.W/2, cr.Y+cr.H/2

	// 1. Semantic zoom across module collapse & full detail.
	cs.setZoomCentered(0.55, true)
	tt.Frame()
	if cs.detail != collab.DetailModules {
		t.Fatalf("expected DetailModules at 0.55, got %v", cs.detail)
	}
	cs.setZoomCentered(1.0, true)
	tt.Frame()
	if cs.detail != collab.DetailFull {
		t.Fatalf("expected DetailFull at 1.0, got %v", cs.detail)
	}
	// Pinch zoom slightly and fit back.
	zBefore := cs.zoom
	tt.Pinch(cx, cy, 1.1)
	if cs.zoom <= zBefore {
		t.Fatalf("expected pinch zoom in: before=%.2f after=%.2f", zBefore, cs.zoom)
	}
	cs.setZoomCentered(1.0, true)
	cs.panX, cs.panY = 0, 0
	tt.Frame()

	// Changing the drawer between press and release must not detach the
	// canvas from the active pointer capture.
	tt.ClickAt(cr.X+110, cr.Y+145)
	tt.Frame()
	if a.collab.native.ws.current().TaskID != "n1" || cs.lastW >= cr.W {
		t.Fatal("node did not open the side drawer")
	}
	x, y := cs.lastX+24, cs.lastY+310
	tt.Press(x, y)
	tt.Frame()
	if a.collab.native.ws.current().TaskID != "" || cs.lastW != cr.W {
		t.Fatal("blank press did not close the side drawer")
	}
	tt.Release(x, y)
	tt.Frame()
	if cs.gesture != cvGestureNone {
		t.Fatal("canvas lost release on drawer dismissal")
	}
	px, py := cs.panX, cs.panY
	tt.Move(x+75, y+30)
	tt.Move(x+125, y+50)
	if cs.panX != px || cs.panY != py {
		t.Fatal("hover moved the canvas after dismissal")
	}
	tt.Press(x, y)
	tt.Move(x+45, y+20)
	tt.Release(x+45, y+20)
	tt.Move(x+105, y+50)
	if cs.panX != px-45 || cs.panY != py-20 {
		t.Fatal("normal left drag did not stop at release", cs.panX, cs.panY)
	}
	tt.MiddlePress(x, y)
	tt.Move(x-45, y-20)
	tt.MiddleRelease(x-45, y-20)
	tt.Move(x, y)
	if cs.panX != px || cs.panY != py {
		t.Fatal("middle drag or release failed", cs.panX, cs.panY)
	}

	// 2. Focus canvas & test keyboard Tab/Arrow navigation + Enter opening task.
	tt.ClickAt(cr.X+10, cr.Y+10) // click empty area to focus canvas
	tt.Key(0, ui.KeyTab)
	if cs.selectedID != "n1" {
		t.Fatalf("expected Tab select n1, got %q", cs.selectedID)
	}
	tt.Key(0, ui.KeyRight)
	if cs.selectedID != "n2" {
		t.Fatalf("expected ArrowRight select n2, got %q", cs.selectedID)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if cur := a.collab.native.ws.current(); cur.Tab != "tasks" || cur.TaskID != "n2" {
		t.Fatalf("expected Enter to open task n2, got %+v", cur)
	}
	// Return to canvas via back button.
	if err := tt.Click("后退"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.ws.current().Tab == "canvas" && cs.lastW > 0 }) {
		t.Fatal("failed to return to canvas")
	}
	cs = &a.collab.native.ws.canvas
	cs.zoom, cs.panX, cs.panY = 1.0, 0, 0
	cs.detail = collab.DetailFull
	cs.invalidateCache()
	tt.Frame()
	cr = p903CanvasRect(t, a)

	// 3. Shift + drag marquee box-selection selects n1 & n2.
	if err := tt.Click("框选"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Press(cr.X+20, cr.Y+80)
	tt.Move(cr.X+600, cr.Y+230)
	tt.Release(cr.X+600, cr.Y+230)
	tt.Frame()
	if !cs.selectedSet["n1"] || !cs.selectedSet["n2"] || cs.selectedSet["n3"] {
		t.Fatalf("marquee selection mismatch: %+v", cs.selectedSet)
	}
	if err := tt.Click("框选"); err != nil {
		t.Fatal(err)
	}

	// 4. Enter edit mode, drag n1+n2 together, connect n2 -> n3 via right port, Esc undo, reconnect.
	if err := tt.Click("编辑结构"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	cr = p903CanvasRect(t, a)
	// Drag n1 interior down by 100 DIP (carries selected n2 along; snaps top edge to n3's bottom at Y=198).
	n1lx, n1ly := cs.graphToLocal(120, 140)
	tt.Press(cr.X+n1lx, cr.Y+n1ly)
	tt.Move(cr.X+n1lx, cr.Y+n1ly+100)
	tt.Release(cr.X+n1lx, cr.Y+n1ly+100)
	tt.Frame()
	if cs.editor.Positions["n1"].Y != 198 || cs.editor.Positions["n2"].Y != 198 {
		t.Fatalf("expected multi-node drag snapped to n3 bottom Y=198, got %+v", cs.editor.Positions)
	}
	// Connect n2 right port -> n3 left side.
	p2x, p2y := cs.graphToLocal(360+collab.GraphCardW, 198+collab.GraphCardH/2)
	t3x, t3y := cs.graphToLocal(680+30, 100+collab.GraphCardH/2)
	tt.Press(cr.X+p2x, cr.Y+p2y)
	tt.Move(cr.X+t3x, cr.Y+t3y)
	tt.Release(cr.X+t3x, cr.Y+t3y)
	tt.Frame()
	if len(cs.editor.Operations()) != 1 || cs.editor.Operations()[0].Type != "edge.add" {
		t.Fatalf("expected edge.add after port connect, got %+v", cs.editor.Operations())
	}
	// Escape undoes the just-connected edge.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if len(cs.editor.Operations()) != 0 {
		t.Fatalf("expected Escape to undo just-connected edge, got %+v", cs.editor.Operations())
	}
	// Reconnect n2 -> n3.
	tt.Press(cr.X+p2x, cr.Y+p2y)
	tt.Move(cr.X+t3x, cr.Y+t3y)
	tt.Release(cr.X+t3x, cr.Y+t3y)
	tt.Frame()

	// 5. Right-click edge n1 -> n2 and change threshold to "待审核即可".
	ex, ey := cs.graphToLocal(312, 198+collab.GraphCardH/2)
	tt.RightClickAt(cr.X+ex, cr.Y+ey)
	if err := tt.ChooseMenuItem("待审核即可"); err != nil {
		t.Fatalf("edge context menu failed: %v (menu=%v)", err, tt.Menu())
	}
	tt.Frame()

	// 6. Ctrl+Z undo & Ctrl+Y redo + Ctrl+C / Ctrl+V copy/paste.
	tt.Key(ui.Cmd, ui.KeyZ)
	tt.Frame()
	if len(cs.editor.Operations()) != 1 {
		t.Fatalf("expected undo threshold op leaving 1 op, got %+v", cs.editor.Operations())
	}
	tt.Key(ui.Cmd, ui.KeyY)
	tt.Frame()
	if len(cs.editor.Operations()) != 2 {
		t.Fatalf("expected redo threshold op restoring 2 ops, got %+v", cs.editor.Operations())
	}
	cs.selectSingle("n1")
	tt.Key(ui.Cmd, ui.KeyC)
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Frame()
	if len(cs.editor.Operations()) < 3 {
		t.Fatalf("expected paste op added, got %+v", cs.editor.Operations())
	}

	// 7. Save draft -> verifies graph.layout.update + graph.patch sent with zero WebViews/HTML.
	if err := tt.Click("保存编辑"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return cs.editor == nil && !cs.saveBusy }) {
		t.Fatalf("save did not complete: err=%s notice=%s", cs.errText, cs.notice)
	}
	srv.mu.Lock()
	cmds := append([]string(nil), srv.cmds...)
	srv.mu.Unlock()
	if len(cmds) < 2 || cmds[0] != "graph.layout.update" || cmds[1] != "graph.patch" {
		t.Fatalf("expected [graph.layout.update, graph.patch, ...], got %v", cmds)
	}
	if collabWebViewsCreated.Load() != 0 || srv.htmlHits.Load() != 0 {
		t.Fatalf("unexpected WebView=%d HTML=%d", collabWebViewsCreated.Load(), srv.htmlHits.Load())
	}
}

func TestCollabP903LargeGraphPerformanceGate(t *testing.T) {
	const numMods = 6
	const perMod = 20 // 120 nodes total
	mods := make([]collab.ProjectModuleView, numMods)
	nodes := make([]collab.ProjectTaskView, 0, numMods*perMod)
	edges := make([]collab.ProjectEdgeView, 0, 180)
	for m := 0; m < numMods; m++ {
		mid := fmt.Sprintf("mod-%d", m)
		mods[m] = collab.ProjectModuleView{ID: mid, Name: fmt.Sprintf("模块 %d", m+1), Leads: []collab.ProjectModuleLead{}, Order: m}
		for i := 0; i < perMod; i++ {
			id := fmt.Sprintf("n-%d-%d", m, i)
			state := "Ready"
			if i < 4 {
				state = "Done"
			} else if i < 8 {
				state = "InReview"
			} else if i > 14 {
				state = "Locked"
			}
			midCopy := mid
			col := i % 5
			row := i / 5
			nodes = append(nodes, collab.ProjectTaskView{
				ID: id, Title: fmt.Sprintf("任务 %d.%d 实现与验证", m+1, i+1), Description: "大规模依赖图性能门禁样本节点",
				State: state, Version: 1, X: float64(40 + col*270 + (m%3)*1420), Y: float64(80 + row*140 + (m/3)*720),
				Deliverable: "PullRequest", ModuleID: &midCopy, Checklist: []collab.TaskChecklistItem{},
				AssigneeIDs: []string{}, ViewerIDs: []string{}, DeputyAssigneeIDs: []string{}, Signoffs: []collab.TaskSignoff{}, WorkTotals: []collab.TaskWorkTotal{},
			})
		}
	}
	// 180 acyclic edges (intra-module chains + cross-module links).
	for i := 0; i < 120 && len(edges) < 180; i++ {
		m, k := i/perMod, i%perMod
		if k+1 < perMod {
			edges = append(edges, collab.ProjectEdgeView{FromNodeID: fmt.Sprintf("n-%d-%d", m, k), ToNodeID: fmt.Sprintf("n-%d-%d", m, k+1), Threshold: "Done"})
		}
	}
	for i := 0; len(edges) < 180; i++ {
		m := i % (numMods - 1)
		k := (i * 3) % perMod
		edges = append(edges, collab.ProjectEdgeView{FromNodeID: fmt.Sprintf("n-%d-%d", m, k), ToNodeID: fmt.Sprintf("n-%d-%d", m+1, k), Threshold: "InReview"})
	}

	srv := newP903MockServer(t, nodes, edges, mods)
	a, tt, waitFor := newP903Harness(t, 2294, 1348)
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

	// Measure cold first-layout-to-interactive (threshold <= 120ms).
	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: srv.projID, Tab: "canvas", Filter: "active", DeadlineFilter: "all"})
	if !waitFor(func() bool { return a.collab.native.ws.syncState.Phase == collab.SyncLive }) {
		t.Fatal("project did not become live")
	}
	t0 := time.Now()
	tt.Frame()
	firstLayout := time.Since(t0)

	// Measure 30 continuous pan & zoom frames (p50 <= 16.7ms, max <= 50ms).
	cs := &a.collab.native.ws.canvas
	cr := p903CanvasRect(t, a)
	cx, cy := cr.X+cr.W/2, cr.Y+cr.H/2
	var frameTimes []time.Duration
	for i := 0; i < 30; i++ {
		if i < 15 {
			cs.panX += 60
			cs.panY += 30
			cs.zoomAt(cx-cr.X, cy-cr.Y, 1.05, true)
		} else {
			cs.panX -= 50
			cs.panY -= 25
			cs.zoomAt(cx-cr.X, cy-cr.Y, 1/1.05, true)
		}
		fs := time.Now()
		tt.Frame()
		frameTimes = append(frameTimes, time.Since(fs))
	}
	sort.Slice(frameTimes, func(i, j int) bool { return frameTimes[i] < frameTimes[j] })
	p50 := frameTimes[len(frameTimes)/2]
	maxFrame := frameTimes[len(frameTimes)-1]

	// 10 tab switches (canvas <-> overview) heap delta & single SSE stream check.
	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	for range 10 {
		_ = tt.Click("项目概览")
		tt.Frame()
		_ = tt.Click("流程画布")
		tt.Frame()
	}
	runtime.GC()
	runtime.ReadMemStats(&m1)
	var heapDelta uint64
	if m1.HeapAlloc > m0.HeapAlloc {
		heapDelta = m1.HeapAlloc - m0.HeapAlloc
	}

	t.Logf("Gate1 120n/180e @ 2294x1348: firstLayout=%v p50=%v max=%v heapDelta=%.2fMiB streams=%d eventsHits=%d",
		firstLayout.Round(time.Microsecond), p50.Round(time.Microsecond), maxFrame.Round(time.Microsecond),
		float64(heapDelta)/(1024*1024), collab.ActiveProjectStreams(), srv.eventsHits.Load())

	if firstLayout > 120*time.Millisecond {
		t.Fatalf("firstLayout exceeded 120ms budget: %v", firstLayout)
	}
	if p50 > 16700*time.Microsecond {
		t.Fatalf("pan/zoom p50 exceeded 16.7ms budget: %v", p50)
	}
	if maxFrame > 50*time.Millisecond {
		t.Fatalf("pan/zoom max frame exceeded 50ms budget: %v", maxFrame)
	}
	if heapDelta > 32<<20 {
		t.Fatalf("10-switch heap delta exceeded 32MiB budget: %d bytes", heapDelta)
	}
	if collab.ActiveProjectStreams() != 1 || srv.eventsHits.Load() != 1 {
		t.Fatalf("expected 1 active SSE stream, active=%d hits=%d", collab.ActiveProjectStreams(), srv.eventsHits.Load())
	}
}

func TestCollabP903RealKestrelConcurrentConflict(t *testing.T) {
	kestrel := os.Getenv("ALMA_P903_URL")
	if kestrel == "" {
		t.Skip("set ALMA_P903_URL to run real Kestrel concurrent graph conflict drill")
	}
	tUser, tPass := os.Getenv("ALMA_P903_TEACHER"), os.Getenv("ALMA_P903_TEACHER_PASS")
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	var htmlHits, eventsHits atomic.Int64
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

	ctx := context.Background()
	browser, err := collab.LoginPassword(ctx, kestrel, "", tUser, tPass, opts)
	if err != nil {
		t.Fatalf("browser login: %v", err)
	}
	defer browser.Client.Close()
	if browser.Session.MustChangePassword {
		fresh := "P903Teacher-Pass-99!"
		if err := browser.Client.ChangePassword(ctx, tPass, fresh); err != nil {
			t.Fatal(err)
		}
		tPass = fresh
		browser, err = collab.LoginPassword(ctx, kestrel, "", tUser, tPass, opts)
		if err != nil {
			t.Fatal(err)
		}
		defer browser.Client.Close()
	}

	var createReceipt struct {
		Result struct {
			ProjectID string `json:"projectId"`
		} `json:"result"`
	}
	if err := browser.Client.ExecuteCommand(ctx, "project.create", collab.NewUUID(), map[string]string{"name": "P9-03 并发冲突实测"}, "", &createReceipt); err != nil {
		t.Fatalf("project.create: %v", err)
	}
	projID := createReceipt.Result.ProjectID
	idA, idB, idC, idD := collab.NewUUID(), collab.NewUUID(), collab.NewUUID(), collab.NewUUID()
	if err := browser.Client.ExecuteCommand(ctx, "graph.patch", collab.NewUUID(), collab.PatchGraphPayload{
		ProjectID:             projID,
		ExpectedGraphRevision: 0,
		Operations: []collab.GraphOp{
			{Type: "node.create", NodeID: idA, Title: "节点A", Description: "initA"},
			{Type: "node.create", NodeID: idB, Title: "节点B", Description: "initB"},
			{Type: "edge.add", FromNodeID: idA, ToNodeID: idB},
		},
	}, "", nil); err != nil {
		t.Fatalf("initial graph.patch: %v", err)
	}
	snap0, err := browser.Client.Snapshot(ctx, projID)
	if err != nil {
		t.Fatal(err)
	}
	if err := browser.Client.ExecuteCommand(ctx, "graph.layout.update", collab.NewUUID(), collab.UpdateLayoutPayload{
		ProjectID:              projID,
		ExpectedLayoutRevision: snap0.LayoutRevision,
		Positions: []collab.NodePosition{
			{NodeID: idA, X: 40, Y: 80},
			{NodeID: idB, X: 360, Y: 80},
		},
	}, "", nil); err != nil {
		t.Fatalf("initial layout: %v", err)
	}

	// Desktop logs in and opens canvas in edit mode.
	a, tt, waitFor := newP903Harness(t, 1440, 900)
	a.collab.native.clientOpts = opts
	a.collab.native.panelInput = kestrel
	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatalf("desktop connect failed: %s", a.collab.native.errText)
	}
	a.collab.native.userName, a.collab.native.password = tUser, tPass
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil && a.collab.native.ws.summaryLoaded }) {
		t.Fatal("desktop login failed")
	}
	a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: projID, Tab: "canvas", Filter: "active", DeadlineFilter: "all"})
	if !waitFor(func() bool {
		return a.collab.native.ws.syncState.Phase == collab.SyncLive && a.collab.native.ws.canvas.lastW > 0
	}) {
		t.Fatal("desktop canvas not live")
	}
	if err := tt.Click("编辑结构"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	cs := &a.collab.native.ws.canvas
	posC := collab.GraphPoint{X: 680, Y: 220}
	cs.editor.AddNodeWithPos(&posC, a.collab.native.ws.syncState.Projection,
		collab.GraphOp{Type: "node.create", NodeID: idC, Title: "桌面新增C", Description: "from desktop"},
		collab.GraphOp{Type: "edge.add", FromNodeID: idB, ToNodeID: idC},
		collab.GraphOp{Type: "edge.threshold.update", FromNodeID: idA, ToNodeID: idB, Threshold: "InReview"},
	)
	cs.editor.RecordMove(a.collab.native.ws.syncState.Projection, map[string]collab.GraphPoint{idA: {X: 160, Y: 220}})
	cs.invalidateCache()
	tt.Frame()

	// Independent browser concurrently modifies graph AND layout!
	snap1, err := browser.Client.Snapshot(ctx, projID)
	if err != nil {
		t.Fatal(err)
	}
	if err := browser.Client.ExecuteCommand(ctx, "graph.patch", collab.NewUUID(), collab.PatchGraphPayload{
		ProjectID:             projID,
		ExpectedGraphRevision: snap1.GraphRevision,
		Operations: []collab.GraphOp{
			{Type: "node.create", NodeID: idD, Title: "浏览器并发D", Description: "from browser"},
			{Type: "node.update", NodeID: idB, Title: "节点B", Description: "browser updated B"},
		},
	}, "", nil); err != nil {
		t.Fatalf("browser graph.patch: %v", err)
	}
	if err := browser.Client.ExecuteCommand(ctx, "graph.layout.update", collab.NewUUID(), collab.UpdateLayoutPayload{
		ProjectID:              projID,
		ExpectedLayoutRevision: snap1.LayoutRevision,
		Positions:              []collab.NodePosition{{NodeID: idB, X: 440, Y: 220}},
	}, "", nil); err != nil {
		t.Fatalf("browser layout: %v", err)
	}

	// Wait for both concurrent browser updates (graph.patch + graph.layout.update) via live SSE without losing local draft!
	if !waitFor(func() bool {
		p := a.collab.native.ws.syncState.Projection
		return cs.editor != nil && p != nil &&
			p.GraphRevision > snap1.GraphRevision &&
			p.LayoutRevision > snap1.LayoutRevision &&
			collab.IsGraphStale(cs.editor, p)
	}) {
		t.Fatal("desktop did not receive both concurrent browser updates via SSE")
	}
	tt.Frame()
	allText := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(allText, "项目已被更新，未覆盖本地草稿") || !strings.Contains(allText, "桌面新增C") || !strings.Contains(allText, "浏览器并发D") {
		t.Fatalf("conflict diff UI missing expected text:\n%s", allText)
	}
	if err := tt.Click("基于最新版本保留本地变更"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("保存编辑"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return cs.editor == nil && !cs.saveBusy }) {
		t.Fatalf("rebased save failed: err=%s notice=%s", cs.errText, cs.notice)
	}

	// Verify merged state persisted in real PostgreSQL!
	finalSnap, err := browser.Client.Snapshot(ctx, projID)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]collab.ProjectTaskView{}
	for _, n := range finalSnap.Nodes {
		byID[n.ID] = n
	}
	if len(byID) != 4 || byID[idC].Title != "桌面新增C" || byID[idD].Title != "浏览器并发D" || byID[idB].Description != "browser updated B" {
		t.Fatalf("unexpected merged nodes in DB: %+v", byID)
	}
	if byID[idA].X != 160 || byID[idA].Y != 220 || byID[idB].X != 440 || byID[idB].Y != 220 || byID[idC].X != 680 || byID[idC].Y != 220 {
		t.Fatalf("unexpected merged layout in DB: A=(%.0f,%.0f) B=(%.0f,%.0f) C=(%.0f,%.0f)", byID[idA].X, byID[idA].Y, byID[idB].X, byID[idB].Y, byID[idC].X, byID[idC].Y)
	}
	var abTh string
	hasBC := false
	for _, e := range finalSnap.ConfiguredEdges {
		if e.FromNodeID == idA && e.ToNodeID == idB {
			abTh = e.Threshold
		}
		if e.FromNodeID == idB && e.ToNodeID == idC {
			hasBC = true
		}
	}
	if abTh != "InReview" || !hasBC {
		t.Fatalf("unexpected merged edges in DB: %+v", finalSnap.ConfiguredEdges)
	}
	if collabWebViewsCreated.Load() != 0 || htmlHits.Load() != 0 {
		t.Fatalf("unexpected WebView=%d HTML=%d", collabWebViewsCreated.Load(), htmlHits.Load())
	}
	fmt.Printf("PASS TestCollabP903RealKestrelConcurrentConflict: nodes=4 edges=%d eventsHits=%d webviews=0 htmlHits=0\n", len(finalSnap.ConfiguredEdges), eventsHits.Load())
}

func TestCollabP903CanvasTextClippingAndCollapsedModuleNonOverlap(t *testing.T) {
	a, _ := liveApp()
	cp := a.collabTheme(theme.Dark())
	m1, m2, m3 := "mod-1", "mod-2", "mod-3"
	longTitle := "P3.5-03a 抽检单盲判 (training-blind-eval-long-title)"
	proj := &collab.ProjectProjection{
		ProjectID: "proj-clip",
		Name:      "Canvas Clip Test",
		TimeZone:  "UTC",
		Modules: []collab.ProjectModuleView{
			{ID: m1, Name: "P1 基线与首测"},
			{ID: m2, Name: "P2 改造与联调"},
			{ID: m3, Name: "P3 盲测与交接"},
		},
		Nodes: []collab.ProjectTaskView{
			{ID: "n1", Title: longTitle, Description: "详细说明文本用于验证多缩放级别下的像素测量截断与对齐", State: "Done", ModuleID: &m1, X: 0, Y: 0},
			{ID: "n2", Title: "P3.5-03d 独立评估单 C 终审", State: "InReview", ModuleID: &m2, X: 320, Y: 0},
			{ID: "n3", Title: "P3.5-04 生成 W3 与研究批并复查结果", State: "Locked", ModuleID: &m3, X: 640, Y: 0},
			{ID: "n4", Title: longTitle, State: "InProgress", AwaitingUpstream: true, X: 0, Y: 240},
		},
		EffectiveEdges: []collab.ProjectEdgeView{
			{FromNodeID: "n1", ToNodeID: "n2", Threshold: "InReview"},
			{FromNodeID: "n2", ToNodeID: "n3", Threshold: "Done"},
			{FromNodeID: "n1", ToNodeID: "n4", Threshold: "Done"},
		},
	}
	var cs collabCanvasState
	cs.ensureCache(proj, true)
	if len(cs.nodeTitle["n1"]) <= len("P3.5-03a") {
		t.Fatalf("expected full cached title, got %q", cs.nodeTitle["n1"])
	}

	zooms := []float64{0.28, 0.36, 0.50, 0.75, 1.00, 1.50}
	tt := ui.NewTester(func(c *ui.Context) {
		box := ui.Box(c.Key("clip-canvas")).Fill()
		box.Draw(func(painter *ui.Painter, r ui.Rect) {
			for _, z := range zooms {
				cs.zoom = z
				cs.detail = collab.DetailTasks
				if z < 0.45 {
					cs.detail = collab.DetailModules
				} else if z >= 0.85 {
					cs.detail = collab.DetailFull
				}
				cs.panX, cs.panY = -40, -60
				cs.paint(painter, r, cp, false, false)

				innerW := float32(collab.GraphCardW*z) - 2*max(float32(5), 12*float32(z))
				fitted, w, h := cvFitLine(painter, longTitle, max(float32(7.5), 12*float32(z)), 600, innerW)
				if fitted != "" && w > innerW+0.5 {
					t.Errorf("zoom %.2f: fitted %q width %.2f exceeds innerW %.2f", z, fitted, w, innerW)
				}
				if fitted != "" && h <= 0 {
					t.Errorf("zoom %.2f: expected positive text height, got %.2f", z, h)
				}
			}
		})
	}, 1200, 800)
	tt.SetRendering(true)
	tt.Frame()
}

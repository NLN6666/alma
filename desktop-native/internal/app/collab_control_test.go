package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabAccountSuggestions(t *testing.T) {
	var accounts []collab.ManagedAccountEntry
	for _, name := range []string{"陈甲", "老师甲", "助教甲", "师甲", "甲一", "二甲", "甲三", "丁甲", "甲四", "甲", "不匹配"} {
		accounts = append(accounts, collab.ManagedAccountEntry{UserName: name})
	}
	got := accountSuggestions(accounts, "甲")
	if len(got) != 8 || got[0].UserName != "甲" || got[3].UserName != "甲四" {
		t.Fatal(got)
	}
	if len(accountSuggestions(accounts, "  ")) > 0 {
		t.Fatal("empty search exposed the directory")
	}
}

func TestCollabTimelineEndAndConcurrentChange(t *testing.T) {
	start, due := "2027-03-10T12:00:00Z", "2027-03-13T12:00:00Z"
	node := collab.ProjectTaskView{ID: "build", Version: 5, PlannedStartAt: &start, DueAt: &due}
	axis := newPanelTimeline([]collab.ProjectTaskView{node}, panelInstant(&start), "UTC")
	ws := &collabWorkspaceState{timelineWidth: 500}
	axis.drag(ws, node, ui.InputEvent{Kind: ui.InputPointerDown, X: 399, Y: 7})
	axis.drag(ws, node, ui.InputEvent{Kind: ui.InputPointerUp, X: 299, Y: 7})
	if ws.timelineSel != node.ID || ws.timelineMoveStart || ws.timelineShiftDays != "-1" {
		t.Fatal("end handle must move only the deadline")
	}
	ws.timelineSel = ""
	axis.drag(ws, node, ui.InputEvent{Kind: ui.InputPointerDown, X: 170, Y: 7})
	node.Version++
	axis.drag(ws, node, ui.InputEvent{Kind: ui.InputPointerUp, X: 270, Y: 7})
	if ws.timelineSel != "" || ws.timelineNotice == "" {
		t.Fatal("concurrent change did not invalidate the drag")
	}
}

func TestCollabSchedulePreservesUnsavedDate(t *testing.T) {
	var ts collabTaskDrawerState
	due := "2027-03-14T07:30:00.125Z"
	node := collab.ProjectTaskView{DueAt: &due}
	if !ts.bindSchedule(&node, "America/New_York") || ts.dueLocal != "2027-03-14T03:30:00.125" {
		t.Fatal(ts.dueLocal)
	}
	ts.planLocal = "2027-03-12T09:00"
	node.DueAt = nil
	if !ts.bindSchedule(&node, "America/New_York") || ts.planLocal != "2027-03-12T09:00" || ts.dueLocal != "" {
		t.Fatal("another schedule field discarded the draft or retained a stale deadline")
	}
	if ts.bindSchedule(&node, "Invalid/Zone") {
		t.Fatal("allowed a save in an unknown zone")
	}
}

func TestCollabCourseRosterIsolation(t *testing.T) {
	const header = "\ufeff学号,姓名,班级,小组,项目角色\r\n"
	tpl := collab.WorkflowTemplateContent{Roles: []collab.WorkflowTemplateRole{{Key: "dev", Name: "研发"}}}
	groups, err := courseGroups([]byte(header+"001,\"甲,乙\",一班,Ａ,研发\r\n002,丙,一班,A,\r\n003,丁,一班,B,\r\n"), tpl)
	if err != nil || len(groups) != 2 || len(groups[0].rows) != 2 || groups[0].rows[0][1] != "甲,乙" || len(groups[1].rows) != 1 {
		t.Fatal(groups, err)
	}
	if _, err := courseGroups([]byte(header+"001,甲,一班,A,\r\n００１,乙,二班,B,\r\n"), tpl); err == nil {
		t.Fatal("same student assigned to two projects")
	}
}

func TestCollabPanelWriteScope(t *testing.T) {
	g := &panelGrant{panelAccess: panelAccess{token: "cpat_test", comment: true, start: true, check: true, submit: true}}
	d := collab.ProjectTaskDetail{ProjectID: "p", Task: collab.ProjectTaskView{ID: "n", Version: 9007199254740993, Checklist: []collab.TaskChecklistItem{{ID: "item"}}}, Capabilities: collab.TaskCapabilities{CanComment: true, CanCheckList: true, CanStart: true, CanSubmit: true}}
	yes := true
	q := panelCommand{Version: "9007199254740993", Action: "check", Item: "item", Checked: &yes}
	name, args := g.writeCommand(q, d)
	if name != "set_checklist_item" || args["taskId"] != "n" || args["checked"] != true {
		t.Fatal(name, args)
	}
	q.Item = "other"
	if name, _ := g.writeCommand(q, d); name != "" {
		t.Fatal("unknown checklist item")
	}
	q.Action = "comment"
	q.Text = "text"
	g.comment = false
	if name, _ := g.writeCommand(q, d); name != "" {
		t.Fatal("ungranted comment")
	}
	g.comment = true
	d.Capabilities.CanComment = false
	if name, _ := g.writeCommand(q, d); name != "" {
		t.Fatal("lost permission")
	}
	for _, op := range []string{"delete", "assign", "approve", "review", "manage"} {
		q.Action = op
		if name, _ := g.writeCommand(q, d); name != "" {
			t.Fatal(op)
		}
	}
	q.Action = "start"
	q.Version = "9007199254740992"
	if name, _ := g.writeCommand(q, d); name != "" {
		t.Fatal("stale task")
	}
}
func TestCollabBatchWallAndAuditDays(t *testing.T) {
	due := "2026-03-07T17:00:00Z"
	task := collab.ProjectBatchTask{TemplateNodeID: "a", NodeID: "b", DueAt: &due, Version: 3}
	g := collab.ProjectBatchGroup{ProjectID: "p", TimeZone: "America/New_York", Tasks: []collab.ProjectBatchTask{task}, GraphRevision: 7}
	archived := g
	archived.Archived = true
	done := g
	done.Tasks = []collab.ProjectBatchTask{task}
	done.Tasks[0].State = "Done"
	b := panelBatchPlan{batch: collab.ProjectBatchView{Groups: []collab.ProjectBatchGroup{g, archived, done}}, node: "a", days: "1", cascade: true}
	rows := b.dueRows()
	if rows[0].payload["localDueAt"] != "2026-03-08T12:00" || rows[0].payload["shiftDownstreamGraphRevision"] != collab.Int64(7) || rows[1].selected || rows[2].selected {
		t.Fatal(rows)
	}
	b.days = "366"
	if b.dueRows() != nil {
		t.Fatal("invalid shift accepted")
	}
	loc, err := time.LoadLocation(g.TimeZone)
	if err != nil {
		t.Fatal(err)
	}
	from, to, err := panelAuditRange("2026-03-08", "2026-03-08", loc)
	if err != nil || *from != "2026-03-08T05:00:00Z" || *to != "2026-03-09T04:00:00Z" {
		t.Fatal(from, to, err)
	}
}

func TestCollabVisibleAttachments(t *testing.T) {
	var d collab.ProjectTaskDetail
	if f, more := panelAttachments(&d, 32); f == nil || len(f) != 0 || more {
		t.Fatal("empty list must be explicit")
	}
	file := func(id string) []collab.AttachmentView {
		return []collab.AttachmentView{{FileID: id, Name: "same.pdf"}}
	}
	d.CurrentAttachments = file("a")
	d.Comments = []collab.TaskCommentView{{Attachments: file("b"), Body: "private body"}}
	d.History = []collab.TaskSubmissionView{{Attachments: file("a"), Review: &collab.TaskReviewView{Attachments: file("c")}}, {Attachments: file("d")}}
	d.MilestoneConfirmations = []collab.MilestoneConfirmationView{{Attachments: file("e")}}
	if f, more := panelAttachments(&d, 2); len(f) != 2 || !more {
		t.Fatal("truncated list reported complete")
	}
	f, more := panelAttachments(&d, 5)
	if more || len(f) != 5 || f[0].Source != "当前交付" || f[1].FileID != "b" || f[2].Source != "里程碑确认" || f[3].Source != "审核" || f[4].Source != "历史交付" {
		t.Fatal(f, more)
	}
	d.NextBefore = new(collab.Int64)
	v := panelTaskRead(&panelGrant{}, linkIdentity{}, d, collab.ProjectSnapshot{})["untrusted_data"].(map[string]any)
	if v["attachmentsMayHaveMore"] != true || len(v["attachments"].([]panelAttachment)) != 5 {
		t.Fatal("history pagination lost")
	}
}

// Recover a persisted binding through both send paths without calling a model.
func TestCollabSavedEdgeTurn(t *testing.T) {
	t.Setenv("ALMA_DATA_DIR", t.TempDir())
	const uid = "11111111-1111-4111-8111-111111111111"
	const project = "22222222-2222-4222-8222-222222222222"
	task := "33333333-3333-4333-8333-333333333333"
	version := "2"
	var restricted atomic.Bool
	node := collab.ProjectTaskView{ID: task, Title: "节点实测", Description: "校对本周样本", Version: 2, State: "InProgress", EffectiveJoin: "ALL", Deliverable: "Text"}
	panel := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		out := json.NewEncoder(w)
		switch r.URL.Path {
		case "/auth/providers":
			_ = out.Encode(collab.AuthProviders{})
		case "/auth/csrf":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Csrf", Value: "csrf", Secure: true, HttpOnly: true, Path: "/"})
			_ = out.Encode(map[string]string{"token": "csrf"})
		case "/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "session", Secure: true, HttpOnly: true, Path: "/"})
			w.WriteHeader(204)
		case "/api/session":
			_ = out.Encode(collab.SessionView{UserID: uid})
		case "/api/workspace-agent":
			var input struct {
				User, Project, Op string
				LocalOnly         bool
				Command           *struct {
					Type            string
					CurrentPassword string
					Payload         map[string]any
				}
			}
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.User != uid || input.LocalOnly {
				http.Error(w, "invalid workspace actor", 403)
				return
			}
			if input.Op == "projects" {
				_ = out.Encode([]map[string]string{{"projectId": "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "name": "Public sibling"}})
				return
			}
			if input.Project != "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" || input.Command == nil || input.Command.CurrentPassword != "" || input.Command.Type != "task.comment.add" {
				http.Error(w, "invalid command", 403)
				return
			}
			_ = out.Encode(map[string]bool{"ok": true})
			return
		case "/api/projects/" + project + "/association":
			if r.URL.Query().Get("task") == "" {
				_ = out.Encode(collab.ProjectAssociation{UserID: uid, ProjectID: project})
				return
			}
			_ = out.Encode(collab.ProjectAssociation{UserID: uid, ProjectID: project, TaskID: &task, TaskVersion: &version})
		case "/api/projects/" + project + "/tasks/" + task:
			_ = out.Encode(collab.ProjectTaskDetail{ProjectID: project, Task: node, DescriptionAttachments: []collab.AttachmentView{{FileID: "doc1", Name: "sample.pdf", Size: 459}}})
		case "/api/projects/" + project + "/learning":
			_ = out.Encode([]learningSnapshot{{User: uid, Project: project, Task: task, Version: version, Policy: learningPolicy{Revision: 1, Level: "restricted", LocalOnly: restricted.Load()}}})
		case "/api/snapshot":
			manifest := []collab.ProjectManifestEntry{{Key: "node:" + task, Fingerprint: strings.Repeat("A", 64)}, {Key: "project", Fingerprint: strings.Repeat("B", 64)}}
			_ = out.Encode(collab.ProjectSnapshot{ProjectProjection: collab.ProjectProjection{ProjectID: project, Name: "课程", GraphRevision: 1, LayoutRevision: 1, Seq: 1, StreamEpoch: "eeeeeeee-0000-4000-8000-000000000099", TimeZone: "UTC", PermissionVersion: collab.ProjectPermissionVersion{Global: 1, Project: 1}, Nodes: []collab.ProjectTaskView{node}, EffectiveEdges: []collab.ProjectEdgeView{}}, ContextID: "cccccccc-0000-4000-8000-000000000099", ProjectionSchemaVersion: collab.ProjectionSchemaVersion, ViewDigest: collab.ManifestDigest(manifest), ValidUntil: time.Now().Add(time.Minute).UTC().Format(time.RFC3339), BaselineProof: strings.Repeat("C", 64), Manifest: manifest})
		default:
			w.WriteHeader(404)
		}
	}))
	defer panel.Close()
	st, err := collab.LoginPassword(t.Context(), panel.URL, "", "alice", "pw", collab.ClientOptions{Transport: panel.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	registerCollabNativeClient(st.Base, uid, st.Client)
	defer unregisterCollabNativeClient(st.Base, uid, st.Client)
	defer st.Client.Close()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspace := "workspace"
	threads := []api.Thread{{ID: "bound", WorkspaceID: &workspace, Model: "test:m"}, {ID: "other", WorkspaceID: &workspace, Model: "test:m"}}
	wire := &ux34AgentRig{}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/workspaces":
			_ = json.NewEncoder(w).Encode([]api.Workspace{{ID: workspace, Path: root}})
		case "/api/threads":
			_ = json.NewEncoder(w).Encode(threads)
		case "/api/collab/model-policy":
			_ = json.NewEncoder(w).Encode(map[string]bool{"localOnly": false})
		case "/ws/threads":
			wire.serve(w, r)
		default:
			w.WriteHeader(404)
		}
	}))
	defer backend.Close()
	a, _, wait := newP9Harness(t)
	a.client = api.NewClient(backend.URL)
	a.threads = threads
	a.current = "bound"
	a.collab.shown = false
	a.collab.panel = st.Base
	a.collab.native.connected = true
	a.collab.native.session = st
	a.socket = &api.Socket{URL: a.client.WSURL("/ws/threads")}
	ctx, cancel := context.WithCancel(t.Context())
	go a.socket.Run(ctx)
	defer a.socket.Close()
	defer cancel()
	if !wait(func() bool { return a.socket.Session() != 0 }) {
		t.Fatal("no thread socket")
	}
	key := a.linkKey()
	book := linkBook{}
	tree := linkTree{Root: workspace, RootPath: root, Path: root}
	book.bind(workspace, tree.binding(linkIdentity{Project: project}, ""))
	book.attach(workspace, workspace, "bound", task, linkDigest(root))
	if !book.save(key) {
		t.Fatal("save")
	}
	a.cmpInit()
	a.cmpSend("bound", "generate_response", "现在呢", nil, nil)
	if !wait(func() bool { return len(wire.sent("generate_response", "bound")) == 1 }) {
		t.Fatal("missing send")
	}
	data := wire.sent("generate_response", "bound")[0]
	hint, _ := data["ephemeralContext"].(string)
	if !strings.Contains(hint, node.Title) || !strings.Contains(hint, node.Description) || !strings.Contains(hint, `"attachments":[`) || !strings.Contains(hint, "sample.pdf") || !strings.Contains(hint, "任务说明") {
		t.Fatal("no node in actual turn", hint)
	}
	delete(data, "ephemeralContext")
	saved, _ := json.Marshal(data)
	if strings.Contains(string(saved), "sample.pdf") || strings.Contains(string(saved), node.Title) || strings.Contains(string(saved), node.Description) || !strings.Contains(string(saved), "现在呢") {
		t.Fatal("node persisted in user message or metadata")
	}
	call := func(thread, action string, want int) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"thread": thread, "action": action, "version": version})
		status := make(chan int, 1)
		go func() { code, _ := a.brIabHandle(api.BrIabRequest{Op: "collab", Body: raw}); status <- code }()
		if !wait(func() bool { return len(status) > 0 }) {
			t.Fatal("no control result")
		}
		if got := <-status; got != want {
			t.Fatalf("%s got %d want %d", action, got, want)
		}
	}
	call("bound", "read", 200)
	call("other", "read", 403)
	call("bound", "comment", 403)
	call("bound", "review", 403)
	restricted.Store(true)
	a.generating["bound"] = false
	a.sendTo("bound", "仍在吗")
	if !wait(func() bool { return len(wire.sent("generate_response", "bound")) == 2 }) {
		t.Fatal("missing second send")
	}
	hint, _ = wire.sent("generate_response", "bound")[1]["ephemeralContext"].(string)
	if strings.Contains(hint, "sample.pdf") || strings.Contains(hint, node.Title) || !strings.Contains(hint, "本机推理") {
		t.Fatal("policy failure leaked data or hid the reason", hint)
	}
	restricted.Store(false)
	book.setPanelRead("bound", false)
	if !book.save(key) {
		t.Fatal("opt out")
	}
	a.collab.grant = nil
	call("bound", "read", 403)
	a.current = "other"
	if a.panelGrantFor("other") != nil {
		t.Fatal("missing workspace root inherited access")
	}
	a.sb.workspaces = []api.Workspace{{ID: workspace, Path: root}}
	controls := ui.NewTester(func(c *ui.Context) { a.linkReturn(c, theme.Light()) }, 420, 200)
	for _, label := range []string{"禁止此对话的 Agent 访问", "允许此对话的 Agent 访问"} {
		controls.Frame()
		if err := controls.Click(label); err != nil {
			t.Fatal(err)
		}
		controls.Frame()
		book, err = readLinks(key)
		if err != nil || !book.NoAgent["bound"] || book.NoAgent["other"] != (label == "禁止此对话的 Agent 访问") {
			t.Fatal("access must persist independently for each conversation")
		}
	}
	call("other", "read", 200)
	rawCmd, _ := json.Marshal(map[string]any{"thread": "other", "action": "workspace", "idempotencyKey": collab.NewUUID(), "workspace": map[string]any{"op": "command", "project": "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "operationType": "task.comment.add", "payload": map[string]string{"body": "Hello"}, "user": "forged", "currentPassword": "untrusted", "localOnly": true}})
	status := make(chan int, 1)
	go func() { code, _ := a.brIabHandle(api.BrIabRequest{Op: "collab", Body: rawCmd}); status <- code }()
	if !wait(func() bool { return len(status) > 0 }) || <-status != 200 {
		t.Fatal("workspace target or caller binding")
	}
	a.collab.native.session.Session.UserID = task
	call("other", "read", 403)
	a.collab.native.session.Session.UserID = uid
	book.bind(workspace, localBinding{})
	if !book.NoAgent["bound"] {
		t.Fatal("unbinding must not remove the chat-level opt-out")
	}
	if !book.save(key) {
		t.Fatal("unbind")
	}
	call("other", "read", 403)
}

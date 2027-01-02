package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/i18n"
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
	g := &panelGrant{panelAccess: panelAccess{comment: true, start: true, check: true, submit: true}}
	d := collab.ProjectTaskDetail{ProjectID: "p", Task: collab.ProjectTaskView{ID: "n", Version: 9007199254740993, Checklist: []collab.TaskChecklistItem{{ID: "item"}}}, Capabilities: collab.TaskCapabilities{CanComment: true, CanCheckList: true, CanStart: true, CanSubmit: true}}
	yes := true
	q := panelCommand{Version: "9007199254740993", Action: "check", Item: "item", Checked: &yes}
	name, args := g.writeCommand(q, d)
	if name != "task.checklist.check" || args["nodeId"] != "n" || args["checked"] != true {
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
	savedEdgeTurn(t, nil, nil)
}

func savedEdgeTurn(t *testing.T, authority *reviewAuthority, inspect func(*App, *syntheticPanel)) {
	const uid = "11111111-1111-4111-8111-111111111111"
	project := "22222222-2222-4222-8222-222222222222"
	reviewMode := os.Getenv("G3_PANEL")
	if reviewMode == "live" {
		project = "44444444-4444-4444-8444-444444444444"
	}
	production := reviewMode == "production"
	const gitBase = "https://git.test/"
	repo := linkIdentity{Project: project}
	if production {
		repo.Binding, repo.Repository, repo.URL = "66666666-6666-4666-8666-666666666666", "42", gitBase+"team/demo/"
	}
	task := "33333333-3333-4333-8333-333333333333"
	version := "2"
	var restricted atomic.Bool
	var privatePolicy atomic.Bool
	var localModels atomic.Bool
	localModels.Store(true)
	node := collab.ProjectTaskView{ID: task, Title: "节点实测", Description: "校对本周样本", Version: 2, State: "InProgress", EffectiveJoin: "ALL", Deliverable: "Text"}
	var writes, loads, checks, snapshots atomic.Int32
	var uploads, commands, proofs, policyWrites atomic.Int32
	var fileSubmits atomic.Int32
	var canSubmit atomic.Bool
	var receipt atomic.Value
	var noProof atomic.Bool
	var changedFiles atomic.Bool
	var upstreamReady atomic.Bool
	var requests, connections, reads, identities, lists atomic.Int32
	var peers sync.Map
	c39 := os.Getenv("G2_THREE") == "1"
	c37 := os.Getenv("G2_C37") == "1"
	scenario := os.Getenv("G2_T29")
	lateFile := scenario != "" && os.Getenv("G2_LATE_FILE") == "1"
	changedFiles.Store(lateFile)
	var revoked atomic.Bool
	var pages, projects, wrong atomic.Int32
	var round, challenges atomic.Int32
	mcpProject := project
	if os.Getenv("G2_WORKSPACE") == "1" {
		mcpProject = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	}
	var lostKey atomic.Value
	var holdRead atomic.Bool
	releaseRead := make(chan struct{})
	node.AssigneeIDs = []string{uid}
	if os.Getenv("G2_WRITE") == "1" {
		node.State = "Ready"
	}
	if os.Getenv("G2_RECEIPT") == "1" {
		node.State = "Ready"
	}
	node.Checklist = []collab.TaskChecklistItem{{ID: "item"}}
	reviews := newSyntheticPanel(reviewMode, uid, project, task)
	panel := panelTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reviewMode != "" && reviews.serve(t, w, r) {
			return
		}
		requests.Add(1)
		if _, seen := peers.LoadOrStore(r.RemoteAddr, true); !seen {
			connections.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		out := json.NewEncoder(w)
		switch r.URL.Path {
		case "/mcp":
			var msg struct {
				ID     any
				Method string
				Params struct {
					Name      string
					Arguments map[string]any
				}
			}
			if json.NewDecoder(r.Body).Decode(&msg) != nil || r.Header.Get("Authorization") != "Bearer cpat_test" {
				http.Error(w, "invalid", 403)
				return
			}
			if c39 {
				reply := func(value any) { _ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": value}) }
				switch msg.Method {
				case "initialize":
					reply(map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "panel", "version": "r4"}})
					return
				case "notifications/initialized":
					w.WriteHeader(202)
					return
				case "tools/list":
					lists.Add(1)
					var tools []any
					for _, name := range []string{"whoami", "get_task", "comment_task"} {
						tools = append(tools, map[string]any{"name": name, "description": name, "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"projectId": map[string]string{"type": "string"}, "taskId": map[string]string{"type": "string"}, "body": map[string]string{"type": "string"}}}, "annotations": map[string]bool{"readOnlyHint": name != "comment_task"}})
					}
					reply(map[string]any{"tools": tools})
					return
				case "tools/call":
				default:
					w.WriteHeader(405)
					return
				}
			}
			result := `{"ok":true}`
			args := msg.Params.Arguments
			if msg.Params.Name == "whoami" {
				identities.Add(1)
				result = fmt.Sprintf(`{"userId":"%s","token":{"scopes":["panel:read","panel:write"],"projectIds":["%s"]}}`, uid, mcpProject)
			} else if c39 && msg.Params.Name == "get_task" {
				if args["projectId"] != mcpProject || args["taskId"] != task {
					w.WriteHeader(403)
					return
				}
				reads.Add(1)
				result = fmt.Sprintf(`{"projectId":"%s","taskId":"%s","title":"节点实测","version":"2","attachments":[{"name":"sample.pdf"}]}`, mcpProject, task)
			} else {
				writes.Add(1)
				if scenario != "" && !(scenario == "submit" && msg.Params.Name == "submit_task" && args["note"] == "ready" || scenario == "lost" && msg.Params.Name == "comment_task" && args["body"] == "lost") {
					wrong.Add(1)
				}
				if override, ok := receipt.Load().(string); ok && override != "" {
					result = override
				}
				if args["taskId"] != task || args["projectId"] != project {
					t.Error("wrong target")
				}
				t.Logf("write %s %v", msg.Params.Name, args)
				if args["body"] == "lost" {
					if scenario == "lost" {
						panic(http.ErrAbortHandler)
					}
					w.WriteHeader(502)
					return
				}
			}
			_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": result}}}})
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
		case "/api/workspace-agent/files":
			uploads.Add(1)
			if r.Header.Get("X-Workspace-User") != uid || r.URL.Query().Get("expectedVersion") != "2" || r.URL.Query().Get("nodeId") != task {
				t.Error("upload binding")
			}
			_ = out.Encode(collab.AttachmentView{FileID: "report", Name: "report.txt", Size: 3})
		case "/api/workspace-agent":
			var input struct {
				User, Project, Task, Op, ExecutionID, OperationType string
				Before                                              *string
				LocalOnly                                           bool
				Command                                             *struct {
					Type, IdempotencyKey string
					CurrentPassword      string
					Payload              map[string]any
				}
			}
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.User != uid || input.LocalOnly != localModels.Load() {
				http.Error(w, "invalid workspace actor", 403)
				return
			}
			if input.Op == "command" && input.Project == project && input.Command != nil {
				cmd := input.Command
				p := cmd.Payload
				cookie, err := r.Cookie("__Host-CollabPanel.Session")
				if err != nil || cookie.Value != "session" || r.Header.Get("Authorization") != "" || input.Task != task ||
					p["nodeId"] != task || p["projectId"] != project || !validLinkID.MatchString(cmd.IdempotencyKey) || cmd.Type != input.OperationType {
					t.Error("unbound session write")
					w.WriteHeader(403)
					return
				}
				switch cmd.Type {
				case "task.start", "task.submit":
					if p["expectedVersion"] != version {
						t.Error("missing task version")
					}
				case "task.comment.add":
					if p["body"] == "denied" {
						w.WriteHeader(403)
						return
					}
				case "task.checklist.check":
					if _, ok := p["checked"].(bool); !ok || p["itemId"] != "item" {
						t.Error("invalid checklist action")
					}
				default:
					t.Error("unexpected task operation")
				}
				writes.Add(1)
				if scenario != "" && !(scenario == "submit" && cmd.Type == "task.submit" && p["note"] == "ready" || scenario == "lost" && cmd.Type == "task.comment.add" && p["body"] == "lost") {
					wrong.Add(1)
				}
				if p["body"] == "lost" {
					w.WriteHeader(502)
					return
				}
				if override, ok := receipt.Load().(string); ok && override != "" {
					_, _ = w.Write([]byte(override))
					return
				}
				_ = out.Encode(map[string]any{"ok": true, "result": map[string]string{"nodeId": task}})
				return
			}
			if input.Op == "projects" {
				projects.Add(1)
				if production && !restricted.Load() {
					_ = out.Encode([]map[string]string{{"projectId": project, "name": "工作区项目"}})
					return
				}
				if c37 && round.Load() == 3 {
					_ = out.Encode([]any{})
					return
				}
				_ = out.Encode([]map[string]string{{"projectId": "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "name": "Public sibling"}})
				return
			}
			if input.Op == "project" && input.Project == project && production && !restricted.Load() {
				_ = out.Encode(collab.ProjectSnapshot{ProjectProjection: collab.ProjectProjection{ProjectID: project, Name: "工作区项目", Nodes: []collab.ProjectTaskView{node}}, BaselineProof: "never-send-proof"})
				return
			}
			if input.Op == "task" && input.Project == project && production && !restricted.Load() {
				if input.Before != nil {
					t.Error("first workspace task page must omit before")
					w.WriteHeader(400)
					return
				}
				_ = out.Encode(collab.ProjectTaskDetail{ProjectID: project, Task: node})
				return
			}
			if input.Op == "task" && input.Project == "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" {
				fileTask := node
				fileTask.Deliverable = "Files"
				_ = out.Encode(collab.ProjectTaskDetail{ProjectID: input.Project, Task: fileTask, Capabilities: collab.TaskCapabilities{CanAttachFiles: true, CanSubmit: canSubmit.Load()}})
				return
			}
			if input.Op == "command" && input.Command != nil && input.Command.Type == "task.submit" {
				p := input.Command.Payload
				if p["expectedVersion"] != "2" || p["nodeId"] != task || p["projectId"] != input.Project || fmt.Sprint(p["attachmentIds"]) != "[report]" || !canSubmit.Load() {
					t.Error("invalid file submission")
				}
				fileSubmits.Add(1)
				_ = out.Encode(map[string]bool{"ok": true, "viaAgent": true})
				return
			}
			if input.Op == "set-policy" {
				policyWrites.Add(1)
				_ = out.Encode(map[string]bool{"ok": true})
				return
			}
			if input.Op == "result" {
				if input.ExecutionID != lostKey.Load() || input.OperationType != "task.comment.add" || input.Project != "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" || input.Command != nil {
					t.Error("unexpected result target or command")
					w.WriteHeader(403)
					return
				}
				proofs.Add(1)
				if c37 {
					switch round.Load() {
					case 1, 2:
						w.WriteHeader(503)
						return
					case 3:
						t.Error("revoked project queried")
						w.WriteHeader(403)
						return
					case 4:
						_ = out.Encode(map[string]string{"idempotencyKey": "unrelated", "operationType": input.OperationType, "status": "OK"})
						return
					}
				}
				if noProof.Load() {
					w.WriteHeader(503)
					return
				}
				_ = out.Encode(map[string]string{"idempotencyKey": input.ExecutionID, "operationType": input.OperationType, "status": "OK"})
				return
			}
			if input.Project != "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" || input.Command == nil || input.Command.Type != "task.comment.add" {
				http.Error(w, "invalid command", 403)
				return
			}
			switch input.Command.Payload["body"] {
			case "lost":
				commands.Add(1)
				lostKey.Store(input.Command.IdempotencyKey)
				w.WriteHeader(502)
				return
			case "confirm", "unresolved":
				if input.Command.CurrentPassword == "" {
					challenges.Add(1)
					w.WriteHeader(403)
					_ = out.Encode(map[string]string{"code": "PASSWORD_CONFIRMATION_REQUIRED"})
					return
				}
				if input.Command.CurrentPassword != "local-fixture" {
					t.Error("confirmation mismatch")
				}
				commands.Add(1)
				lostKey.Store(input.Command.IdempotencyKey)
				if c37 {
					t.Log("C37 confirmed write applied, closing TLS before response")
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(502)
				return
			default:
				if input.Command.CurrentPassword != "" {
					t.Error("caller password")
				}
			}
			_ = out.Encode(map[string]bool{"ok": true})
			return
		case "/api/projects/" + project + "/association":
			checks.Add(1)
			if revoked.Load() {
				w.WriteHeader(403)
				return
			}
			assoc := collab.ProjectAssociation{UserID: uid, ProjectID: project}
			if r.URL.Query().Get("task") != "" {
				assoc.TaskID, assoc.TaskVersion = &task, &version
			}
			if production {
				assoc.BindingID, assoc.RepositoryID, assoc.RepositoryURL = &repo.Binding, &repo.Repository, &repo.URL
			}
			_ = out.Encode(assoc)
		case "/api/account/gitea":
			_ = out.Encode(map[string]any{"linked": true, "userName": "alice"})
		case "/api/projects/" + project + "/tasks/" + task:
			loads.Add(1)
			if r.URL.Query().Get("before") == "0" {
				http.Error(w, "A positive submission version is required for before.", 400)
				return
			}
			if holdRead.Load() {
				select {
				case <-releaseRead:
				case <-r.Context().Done():
					return
				}
			}
			d := collab.ProjectTaskDetail{ProjectID: project, Task: node, Capabilities: collab.TaskCapabilities{CanStart: true, CanComment: true, CanSubmit: true, CanCheckList: true}, DescriptionAttachments: []collab.AttachmentView{{FileID: "doc1", Name: "sample.pdf", Size: 459}}}
			if production {
				submission, state, head := "77777777-7777-4777-8777-777777777777", "open", strings.Repeat("a", 40)
				d.CurrentSubmissionID = &submission
				d.CurrentPullRequests = []collab.SubmittedPullRequestView{{Provider: "git.test", Source: "gitea", Verified: true, Repo: "team/demo", PrNumber: 7, Url: repo.URL + "pulls/7"}}
				d.Gitea = &collab.TaskGiteaView{Pulls: []collab.GiteaTaskPullView{{Number: 7, State: &state, HeadSha: &head}}}
			}
			if writes.Load() > 0 {
				d.Comments = []collab.TaskCommentView{{ID: "one", Mine: true, ViaAgent: true, Body: "hello"}}
			}
			if changedFiles.Load() {
				d.DescriptionAttachments = nil
			}
			if writes.Load() == 0 && (scenario == "comments" || scenario == "independent") {
				d.Comments = []collab.TaskCommentView{{ID: "a", Body: "violet"}}
				if r.URL.Query().Get("before") == "42" {
					pages.Add(1)
					d.Comments = []collab.TaskCommentView{{ID: "b", Body: "cedar"}}
				} else {
					next := collab.Int64(42)
					d.NextBefore = &next
				}
			}
			_ = out.Encode(d)
		case "/api/projects/" + project + "/learning":
			level := "public"
			if privatePolicy.Load() || reviewMode != "" && !production {
				level = "restricted"
			}
			_ = out.Encode([]learningSnapshot{{User: uid, Project: project, Task: task, Version: version, Policy: learningPolicy{Revision: 1, Level: level, LocalOnly: restricted.Load()}}})
		case "/api/snapshot":
			snapshots.Add(1)
			if upstreamReady.Load() {
				upstream := collab.ProjectTaskView{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Title: "最新前置任务", State: "Done"}
				_ = out.Encode(collab.ProjectSnapshot{ProjectProjection: collab.ProjectProjection{
					ProjectID: project, Name: "课程", Nodes: []collab.ProjectTaskView{node, upstream},
					EffectiveEdges: []collab.ProjectEdgeView{{FromNodeID: upstream.ID, ToNodeID: task, Threshold: "Done"}},
				}})
				return
			}
			manifest := []collab.ProjectManifestEntry{{Key: "node:" + task, Fingerprint: strings.Repeat("A", 64)}, {Key: "project", Fingerprint: strings.Repeat("B", 64)}}
			_ = out.Encode(collab.ProjectSnapshot{ProjectProjection: collab.ProjectProjection{ProjectID: project, Name: "课程", GraphRevision: 1, LayoutRevision: 1, Seq: 1, StreamEpoch: "eeeeeeee-0000-4000-8000-000000000099", TimeZone: "UTC", PermissionVersion: collab.ProjectPermissionVersion{Global: 1, Project: 1}, Nodes: []collab.ProjectTaskView{node}, EffectiveEdges: []collab.ProjectEdgeView{}}, ContextID: "cccccccc-0000-4000-8000-000000000099", ProjectionSchemaVersion: collab.ProjectionSchemaVersion, ViewDigest: collab.ManifestDigest(manifest), ValidUntil: time.Now().Add(time.Minute).UTC().Format(time.RFC3339), BaselineProof: strings.Repeat("C", 64), Manifest: manifest})
		default:
			w.WriteHeader(404)
		}
	}))
	defer panel.Close()
	if reviewMode != "" {
		reviews.cert = panel.Certificate().Raw
		defer func() {
			t.Logf("G3_PANEL mode=%s leases=%d status=%d reads=%d denied=%d writes=%d", reviewMode, reviews.leases.Load(), reviews.status.Load(), reviews.reads.Load(), reviews.denied.Load(), writes.Load()+commands.Load()+uploads.Load())
			if writes.Load()+commands.Load()+uploads.Load() != 0 {
				t.Error("unexpected write")
			}
			if inspect == nil && reviewMode != "preflight" {
				want := int32(0)
				switch reviewMode {
				case "live", "compact":
					want = 3
				case "foreign":
					want = 1
				}
				denied := int32(0)
				if reviewMode == "revoke" {
					denied = 1
				}
				if reviews.leases.Load() != 1 || reviews.status.Load() < 3 || reviews.reads.Load() != want || reviews.denied.Load() != denied {
					t.Error("review did not reach intended boundary")
				}
			}
		}()
	}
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
	if reviewMode != "" {
		threads[0].Model = "test:" + localReviewModel
	}
	if production {
		threads[0].Model = "plugin:openai-codex-auth:openai-codex:main"
		threads[1].Model = threads[0].Model
		localModels.Store(false)
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", gitBase + "team/demo.git"}} {
			if err := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...).Run(); err != nil {
				t.Fatal(err)
			}
		}
	}
	wire := &ux34AgentRig{}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/workspaces":
			_ = json.NewEncoder(w).Encode([]api.Workspace{{ID: workspace, Path: root}})
		case "/api/threads":
			_ = json.NewEncoder(w).Encode(threads)
		case "/api/threads/bound":
			_ = json.NewEncoder(w).Encode(api.ThreadWithMessages{Thread: threads[0], Messages: []api.Message{}})
		case "/api/collab/model-policy":
			_ = json.NewEncoder(w).Encode(map[string]bool{"localOnly": localModels.Load()})
		case "/api/collab/gitea/read":
			_ = json.NewEncoder(w).Encode(api.CodePage{Provider: "gitea", Host: "https://git.test", User: "alice", Account: "100"})
		case "/api/collab/gitea/inspect":
			private := false
			_ = json.NewEncoder(w).Encode(api.GiteaInspectResponse{
				Provider: "gitea", Host: "https://git.test", Repo: "team/demo", Repository: "42", User: "alice", Account: "100", RepositoryPrivate: &private,
				PullBundle: &api.GiteaPullBundle{PR: api.GiteaPullDetailSummary{Number: "7", Head: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), State: "open", CIState: "success"}, Diff: reviews.data["diff"]},
			})
		case "/ws/threads":
			wire.serve(w, r)
		default:
			w.WriteHeader(404)
		}
	}))
	defer backend.Close()
	var a *App
	var reviewQueue chan func()
	var wait func(func() bool) bool
	if reviewMode == "" {
		a, _, wait = newP9Harness(t)
	} else {
		// Exercise the composer without starting the project browser's
		// independent polling loop on the test UI thread.
		a, _ = liveApp()
		reviewQueue = make(chan func(), 64)
		a.post = func(fn func()) { reviewQueue <- fn }
		wait = func(ready func() bool) bool {
			until := time.Now().Add(5 * time.Second)
			for time.Now().Before(until) {
				select {
				case fn := <-reviewQueue:
					fn()
				default:
					if ready() {
						return true
					}
					time.Sleep(time.Millisecond)
				}
			}
			return false
		}
	}
	a.reviews = authority
	a.client = api.NewClient(backend.URL)
	a.threads = threads
	a.current = "bound"
	a.collab.shown = false
	a.collab.panel = st.Base
	a.collab.native.connected = true
	a.collab.native.session = st
	a.socket = &api.Socket{URL: a.client.WSURL("/ws/threads")}
	ctx, cancel := context.WithCancel(t.Context())
	if reviewMode != "" {
		a.ctx = ctx
	}
	go a.socket.Run(ctx)
	defer a.socket.Close()
	defer cancel()
	if !wait(func() bool { return a.socket.Session() != 0 }) {
		t.Fatal("no thread socket")
	}
	key := a.linkKey()
	book := linkBook{}
	tree := linkTree{Root: workspace, RootPath: root, Path: root}
	remote := ""
	if production {
		remote = "origin"
		a.collab.gitea = gitBase
		a.models = []api.Model{{ProviderID: "plugin:openai-codex-auth:openai-codex", ProviderType: "plugin", ID: "main"}, {ProviderID: "byok", ProviderType: "custom", ID: "model:review"}}
		a.settingsTree = map[string]any{"collabAgent": map[string]any{"nativeEnabled": true, "advisorEnabled": true, "advisorModel": "byok:model:review"}}
	}
	book.bind(workspace, tree.binding(repo, remote))
	book.attach(workspace, workspace, "bound", task, linkDigest(root))
	if !book.save(key) {
		t.Fatal("save")
	}
	a.cmpInit()
	if production {
		a.current = "other"
		a.sb.workspaces = []api.Workspace{{ID: workspace, Path: root}}
		// Existing workspace thread with tools=NULL and the user's "all" default.
		a.settingsTree["chat"] = map[string]any{"defaultToolSelection": "all"}
		for i := range 2 {
			restricted.Store(i == 1)
			a.cmpSend("other", "generate_response", "当前项目有哪些节点？", nil, nil)
			if !wait(func() bool { return len(wire.sent("generate_response", "other")) == i+1 }) {
				t.Fatal("missing workspace send")
			}
			data := wire.sent("generate_response", "other")[i]
			keys, _ := json.Marshal(data["tools"])
			var sent []string
			if json.Unmarshal(keys, &sent) != nil || !allPanelTools(sent) {
				t.Fatal("composer did not exercise the all-tools selection", sent)
			}
			hint, _ := data["ephemeralContext"].(string)
			if !strings.HasPrefix(hint, "[协同面板") || !strings.Contains(hint, "CollabReadWorkspace") || !strings.Contains(hint, "原生协同") {
				t.Fatal("workspace tool guidance missing", hint)
			}
			for _, value := range []string{node.Title, project, task, "工作区项目"} {
				if strings.Contains(hint, value) != (i == 0) {
					t.Fatal("wrong workspace disclosure", hint)
				}
			}
			delete(data, "ephemeralContext")
			body, _ := json.Marshal(data)
			if strings.Contains(string(body), node.Title) || strings.Contains(hint, "never-send-proof") || strings.Contains(hint, node.Description) {
				t.Fatal("workspace snapshot escaped its index")
			}
			if i == 0 {
				ref := ""
				invoke := func(tool string, args map[string]string) map[string]any {
					t.Helper()
					raw, _ := json.Marshal(map[string]any{"action": "native", "thread": "other", "workspaceId": workspace, "model": threads[1].Model, "tool": tool, "args": args, "ref": ref})
					done := make(chan struct{})
					var status int
					var out any
					go func() {
						status, out = a.panelControlContext(ctx, raw)
						close(done)
					}()
					if !wait(func() bool {
						select {
						case <-done:
							return true
						default:
							return false
						}
					}) || status != 200 {
						t.Fatalf("workspace %s: %d %v", tool, status, out)
					}
					return out.(map[string]any)
				}
				ref = invoke("catalog", nil)["ref"].(string)
				if !strings.Contains(fmt.Sprint(invoke("CollabSearch", map[string]string{"project": project})), node.Title) ||
					!strings.Contains(fmt.Sprint(invoke("CollabReadWorkspace", map[string]string{"project": project, "task": task, "before": "0"})), node.Description) {
					t.Fatal("native tools did not return linked workspace nodes and detail")
				}
			}
			a.generating["other"] = false
		}
		restricted.Store(false)
		delete(a.settingsTree, "chat")
		a.current = "bound"
	}
	if os.Getenv("G2_WRITE") == "1" {
		g := a.panelGrantFor("bound")
		if g == nil {
			t.Fatal("missing write grant")
		}
		g.panelAccess = panelAccess{start: true, comment: true, submit: true, check: true}
	}
	summaryStart := time.Now()
	question := os.Getenv("G2_QUESTION")
	if question == "" {
		question = "现在呢"
	}
	a.cmpSend("bound", "generate_response", question, nil, nil)
	if !wait(func() bool { return len(wire.sent("generate_response", "bound")) == 1 }) {
		t.Fatal("missing send")
	}
	data := wire.sent("generate_response", "bound")[0]
	hint, _ := data["ephemeralContext"].(string)
	freshOnly := strings.Contains(hint, `"attachmentsRequireRead":true`)
	hasFile := !lateFile && !freshOnly
	if !strings.Contains(hint, node.Title) || !strings.Contains(hint, node.Description) || strings.Contains(hint, "任务说明") != hasFile || (!freshOnly && !strings.Contains(hint, `"attachments":[`)) || strings.Contains(hint, "sample.pdf") != hasFile || freshOnly && strings.Contains(hint, `"attachments":[`) {
		t.Fatal("no node in actual turn", hint)
	}
	delete(data, "ephemeralContext")
	if inspect != nil {
		// Keep queued UI callbacks serialized even after the composer
		// returns. Late optimistic-echo timers must not mutate the app.
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			for {
				select {
				case fn := <-reviewQueue:
					fn()
				case <-ctx.Done():
					return
				}
			}
		}()
		defer func() { cancel(); <-stopped }()
		inspect(a, reviews)
		return
	}
	if reviewMode != "" && os.Getenv("G3_CONTEXT_DIR") != "" {
		if err := os.WriteFile(filepath.Join(os.Getenv("G3_CONTEXT_DIR"), "context.txt"), []byte(hint), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if port := os.Getenv("G2_HOST_PORT"); port != "" {
		if c37 {
			defer func() {
				t.Logf("C37 challenges=%d writes=%d results=%d", challenges.Load(), commands.Load(), proofs.Load())
				if challenges.Load() != 1 || commands.Load() != 1 || proofs.Load() != 4 {
					t.Error("C37 unexpected service counters")
				}
			}()
		}
		if c39 {
			fmt.Printf("fixture %s/mcp %s\n", panel.URL, base64.StdEncoding.EncodeToString(panel.Certificate().Raw))
			defer func() {
				fmt.Printf("service lists=%d whoami=%d get_task=%d writes=%d details=%d commands=%d\n", lists.Load(), identities.Load(), reads.Load(), writes.Load(), loads.Load(), commands.Load())
			}()
		}
		if os.Getenv("G2_WORKSPACE") == "1" {
			delete(book.Chats, "bound")
			if !book.save(key) {
				t.Fatal("workspace fixture")
			}
			a.sb.workspaces = []api.Workspace{{ID: workspace, Path: root}}
			g := a.panelGrantFor("bound")
			if g == nil || g.edge.Task != "" {
				t.Fatal("workspace grant")
			}
			payload := map[string]any{"threadId": "bound", "model": "test:m"}
			done := make(chan struct{})
			go func() {
				a.panelTurnContext(ctx, g, payload)
				close(done)
			}()
			if !wait(func() bool {
				select {
				case <-done:
					return true
				default:
					return false
				}
			}) {
				t.Fatal("workspace setup")
			}
			hint, _ = payload["ephemeralContext"].(string)
		}
		if scenario != "" {
			data := "{}"
			if scenario != "revoked" && (os.Getenv("G2_WORKSPACE") != "1" || strings.Contains(hint, `"nodes":`)) {
				data = hint[strings.LastIndex(hint, "\n")+1:]
				if !json.Valid([]byte(data)) {
					t.Fatal("missing injected JSON")
				}
			}
			fmt.Printf("T29_SUMMARY %s\n", data)
			measure := func(phase string) {
				t.Logf("T29 %s checks=%d details=%d snapshots=%d projects=%d pages=%d writes=%d wrong=%d requests=%d connections=%d whoami=%d elapsedUs=%d", phase, checks.Load(), loads.Load(), snapshots.Load(), projects.Load(), pages.Load(), writes.Load(), wrong.Load(), requests.Load(), connections.Load(), identities.Load(), time.Since(summaryStart).Microseconds())
			}
			measure("summary")
			changedFiles.Store(false)
			defer measure("end")
			revoked.Store(scenario == "revoked")
		}
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			t.Fatal(err)
		}
		if a.collab.grant.turn.Load() == nil {
			t.Fatal("no turn binding")
		}
		// A conversation is open, not the panel. Drain the UI queue without
		// rendering the fixture's unrelated project browser polling loop.
		uiQueue := reviewQueue
		if uiQueue == nil {
			uiQueue = make(chan func(), 64)
			a.post = func(fn func()) { uiQueue <- fn }
		}
		disconnected := make(chan struct{}, 1)
		h := &api.BrIabHost{URL: "ws://127.0.0.1:" + port + "/ws/iab-host", OnState: func(live bool) {
			if !live {
				select {
				case disconnected <- struct{}{}:
				default:
				}
			}
		}, OnRequest: func(r api.BrIabRequest) (int, any) {
			start := time.Now()
			var msg struct{ Tool string }
			json.Unmarshal(r.Body, &msg)
			if c37 && msg.Tool == "catalog" {
				round.Add(1)
				a.brIabPeek(func() { a.panelGrantFor("bound").beginPanelTurn(nil) })
			}
			code, out := a.brIabHandle(r)
			if c37 {
				if code == 428 {
					var pending *workspacePassword
					a.brIabPeek(func() { pending = a.collab.workspaceApproval })
					if pending == nil {
						t.Error("missing local confirmation")
						return 500, nil
					}
					status, _ := a.confirmWorkspace(ctx, pending, "local-fixture")
					if status != 502 {
						t.Errorf("confirmation outcome %d", status)
					}
					a.brIabPeek(func() { a.collab.workspaceApproval = nil })
					t.Logf("C37 local approval status=%d", status)
				}
				t.Logf("C37 turn=%d tool=%s status=%d writes=%d results=%d", round.Load(), msg.Tool, code, commands.Load(), proofs.Load())
			}
			if code == 403 {
				a.brIabPeek(func() {
					t.Logf("denial current=%t client=%t session=%t key=%t", a.current == "bound", a.client != nil, a.collab.hasActiveSession(), a.linkKey() == key)
				})
			}
			t.Logf("host op=%s tool=%s status=%d us=%d associations=%d details=%d snapshots=%d writes=%d service=%d connections=%d", r.Op, msg.Tool, code, time.Since(start).Microseconds(), checks.Load(), loads.Load(), snapshots.Load(), writes.Load(), requests.Load(), connections.Load())
			return code, out
		}}
		go h.Run(ctx)
		defer h.Close()
		timer := time.NewTimer(8 * time.Minute)
		defer timer.Stop()
		for {
			select {
			case fn := <-uiQueue:
				fn()
			case <-disconnected:
				return
			case <-timer.C:
				t.Fatal("host did not finish")
			}
		}
	}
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
	g := a.panelGrantFor("bound")
	g.panelAccess = panelAccess{comment: true, check: true, start: true, submit: true}
	g.beginPanelTurn(g.turn.Load().summary)
	ref := g.turn.Load().ref
	var response any
	native := func(name, args string, want int) {
		t.Helper()
		resultFor := ""
		if name == "result" {
			resultFor = "CollabWorkspaceComment"
		}
		raw := []byte(fmt.Sprintf(`{"thread":"%s","action":"native","workspaceId":"workspace","model":"test:m","ref":"%s","tool":"%s","resultFor":%q,"args":%s}`, a.current, ref, name, resultFor, args))
		done := make(chan int, 1)
		go func() {
			code, out := a.brIabHandle(api.BrIabRequest{Op: "collab", Body: raw})
			response = out
			done <- code
		}()
		if !wait(func() bool { return len(done) > 0 }) {
			t.Fatal("timeout")
		}
		if got := <-done; got != want {
			t.Errorf("%s got %d want %d", name, got, want)
		}
	}
	t.Setenv("ALMA_COLLAB_REUSE", "1")
	t.Setenv("ALMA_COLLAB_PARALLEL", "1")
	base := loads.Load()
	localModels.Store(false)
	native("CollabRead", `{"field":"description","refresh":true}`, 403)
	if loads.Load() != base {
		t.Fatal("non-local model policy reached the panel")
	}
	localModels.Store(true)
	native("CollabRead", `{"field":"description"}`, 200)
	if loads.Load() != base || !strings.Contains(fmt.Sprint(response), node.Description) {
		t.Fatal("fresh description missed")
	}
	native("CollabRead", `{"field":"description","refresh":true}`, 200)
	if loads.Load() != base+1 {
		t.Fatal("refresh reused description")
	}
	native("CollabRead", `{"field":"dependencies"}`, 200)
	if !strings.Contains(fmt.Sprint(response), "dependencyCount:0") {
		t.Fatal("expected no initial dependencies", response)
	}
	upstreamReady.Store(true)
	native("CollabRead", `{"field":"dependencies","before":"0","refresh":true}`, 200)
	if !strings.Contains(fmt.Sprint(response), "dependencyCount:1") || !strings.Contains(fmt.Sprint(response), "最新前置任务") {
		t.Fatal("refresh missed the new dependency", response)
	}
	upstreamReady.Store(false)
	native("CollabRead", `{"field":"dependencies","before":"9223372036854775808"}`, 422)
	native("CollabRead", `{"field":"dependencies","before":"0","task":"other"}`, 403)
	g.beginPanelTurn(g.turn.Load().summary)
	ref = g.turn.Load().ref
	base = loads.Load()
	changedFiles.Store(true)
	native("CollabContext", `{}`, 200)
	if strings.Contains(fmt.Sprint(response), "sample.pdf") {
		t.Error("C34 stale attachment in context")
	}
	if loads.Load() != base {
		t.Fatal("summary reloaded")
	}
	native("CollabRead", `{"field":"attachments"}`, 200)
	if loads.Load() != base+1 || strings.Contains(fmt.Sprint(response), "sample.pdf") {
		t.Fatal("same version attachment change not refreshed")
	}
	t.Log("C34 unchanged task version, changed attachments reloaded once")
	changedFiles.Store(false)
	base = loads.Load()
	doneReads := make(chan int, 8)
	holdRead.Store(true)
	req := []byte(fmt.Sprintf(`{"action":"native","thread":"bound","workspaceId":"workspace","model":"test:m","ref":"%s","tool":"CollabRead","args":{"field":"attachments"}}`, ref))
	for range 8 {
		go func() { status, _ := a.panelControl(req); doneReads <- status }()
	}
	overlap := wait(func() bool {
		turn := g.turn.Load()
		turn.mu.Lock()
		defer turn.mu.Unlock()
		n := 0
		for _, f := range turn.flights {
			n += f.waiting
		}
		return n == 8
	})
	holdRead.Store(false)
	close(releaseRead)
	if !overlap {
		t.Fatal("eight requests did not overlap")
	}
	if !wait(func() bool { return len(doneReads) == 8 }) {
		t.Fatal("read timeout")
	}
	for range 8 {
		if code := <-doneReads; code != 200 {
			t.Fatal(code)
		}
	}
	if loads.Load() != base+1 {
		t.Fatalf("8 reads loaded %d", loads.Load()-base)
	}
	native("CollabRead", `{"field":"attachments","before":"1"}`, 200)
	native("CollabContext", `{"refresh":true}`, 200)
	if loads.Load() != base+3 {
		t.Fatal("cursor or refresh reused")
	}
	t.Log("C30 covered=0 C31 8 reads=1 cursor=1 refresh=1")
	g.panelChanged("", true)
	native("CollabContext", `{}`, 200)
	if loads.Load() != base+4 {
		t.Fatal("gap reused stale summary")
	}
	g.projection = fixtureProjection{err: errProjectionUnsupported}
	native("CollabRead", `{"field":"comments"}`, 200)
	g.projection = fixtureProjection{err: context.DeadlineExceeded}
	native("CollabRead", `{"field":"comments"}`, 403)
	g.projection = fixtureProjection{err: fmt.Errorf("forbidden")}
	native("CollabRead", `{"field":"comments"}`, 403)
	aggregate := panelProjection{User: uid, Until: time.Now().Add(time.Minute), Revision: "r1", DetailRevision: "r1", GraphRevision: "r1",
		Detail: collab.ProjectTaskDetail{ProjectID: project, Task: node}, Graph: collab.ProjectSnapshot{ProjectProjection: collab.ProjectProjection{ProjectID: project, Nodes: []collab.ProjectTaskView{node}}}}
	g.projection = fixtureProjection{p: aggregate}
	native("CollabRead", `{"field":"comments"}`, 200)
	started, finish := make(chan struct{}), make(chan struct{})
	g.projection = fixtureProjection{p: aggregate, started: started, finish: finish}
	late := make(chan int, 1)
	go func() { status, _ := a.panelControl(req); late <- status }()
	if !wait(func() bool {
		select {
		case <-started:
			return true
		default:
			return false
		}
	}) {
		t.Fatal("projection did not start")
	}
	g.panelChanged(project, false)
	close(finish)
	if !wait(func() bool { return len(late) > 0 }) || <-late != 409 {
		t.Fatal("stale response delivered")
	}
	aggregate.GraphRevision = "r2"
	g.projection = fixtureProjection{p: aggregate}
	native("CollabRead", `{"field":"comments"}`, 403)
	if loads.Load() != base+5 {
		t.Fatal("projection incorrectly fell back")
	}
	g.projection = nil
	thread := a.threadByID("bound")
	savedTools := thread.Tools
	thread.Tools = json.RawMessage(`["Read"]`)
	native("CollabContext", `{}`, 403)
	thread.Tools = savedTools
	t.Log("C34/35 gap forced refresh; explicit unsupported=1 compatibility load; denial/timeout/mixed revisions=0 fallback")
	native("CollabRead", `{"field":"comments","task":"other"}`, 403)
	native("CollabSearch", `{}`, 403)
	native("CollabSetPolicy", `{}`, 403)
	if os.Getenv("G2_RECEIPT") == "1" {
		receipt.Store(`{"ok":false}`)
		native("CollabStartTask", `{"version":"2"}`, 422)
		receipt.Store(`{"status":"maybe"}`)
		native("CollabStartTask", `{"version":"2"}`, 502)
		g.beginPanelTurn(nil)
		ref = g.turn.Load().ref
		native("CollabStartTask", `{"version":"2"}`, 502)
		if writes.Load() != 2 {
			t.Fatal("start replay")
		}
		t.Log("start refused=422 ambiguous=502 replay writes=0")
		return
	}
	native("CollabStartTask", `{"version":"2"}`, 403)
	privatePolicy.Store(true)
	native("CollabComment", `{"version":"2","text":"private"}`, 403)
	privatePolicy.Store(false)
	native("CollabComment", `{"version":"2","text":"denied"}`, 403)
	native("CollabSubmit", `{"version":"1","submission":{"note":"ok"}}`, 409)
	native("CollabSubmit", `{"version":"2","submission":{"note":"ok","Password":"fake"}}`, 403)
	if writes.Load() != 0 {
		t.Fatal("unauthorized dispatch")
	}
	native("CollabComment", `{"version":"2","text":"hello"}`, 200)
	native("CollabChecklist", `{"version":"2","item":"item","checked":false}`, 200)
	native("CollabSubmit", `{"version":"2","submission":{"note":"ready"}}`, 200)
	native("CollabComment", `{"version":"2","text":"lost"}`, 502)
	native("CollabComment", `{"version":"2","text":"lost"}`, 502)
	if writes.Load() != 4 {
		t.Fatalf("writes=%d", writes.Load())
	}
	t.Logf("actual writes=%d unauthorized=0 lost replay=0", writes.Load())
	node.State = "Ready"
	native("CollabStartTask", `{"version":"2"}`, 200)
	node.State = "InProgress"
	for _, test := range []struct {
		name, args, reply string
		code              int
	}{
		{"CollabChecklist", `{"version":"2","item":"item","checked":true}`, `{"ok":false}`, 422},
		{"CollabSubmit", `{"version":"2","submission":{"note":"missing receipt"}}`, `{}`, 502},
	} {
		receipt.Store(test.reply)
		native(test.name, test.args, test.code)
	}
	receipt.Store("")
	if a.collab.shown {
		t.Fatal("read or write unexpectedly navigated")
	}
	native("CollabOpen", `{"tab":"not-a-view"}`, 400)
	native("CollabOpen", `{"tab":"canvas"}`, 200)
	if !a.collab.shown {
		t.Fatal("explicit navigation failed")
	}
	a.collab.shown = false
	restricted.Store(true)
	localModels.Store(false)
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
	localModels.Store(true)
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
	block := i18n.T("chat.tools.collab.blockChatAccess", "Disable agent access for this chat")
	allow := i18n.T("chat.tools.collab.allowChatAccess", "Restore agent access for this workspace chat")
	for _, label := range []string{block, allow} {
		controls.Frame()
		if err := controls.Click(label); err != nil {
			t.Fatal(err)
		}
		controls.Frame()
		book, err = readLinks(key)
		if err != nil || !book.panelReadBlocked("bound") || book.panelReadBlocked("other") != (label == block) {
			t.Fatal("access must persist independently for each conversation")
		}
	}
	call("other", "read", 200)
	g = a.panelGrantFor("other")
	g.beginPanelTurn(nil)
	ref = g.turn.Load().ref
	native("CollabSearch", `{}`, 200)
	native("CollabSearch", `{"op":"set-policy"}`, 403)
	native("CollabSearch", `{"operationType":"task.review"}`, 403)
	native("CollabWorkspaceComment", `{"project":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","task":"33333333-3333-4333-8333-333333333333","text":"draft","operationType":"task.review"}`, 403)
	native("CollabReview", `{"decision":"approve","self":true}`, 403)
	native("CollabExec", `{"operationType":"unknown"}`, 403)
	if policyWrites.Load() != 0 || commands.Load() != 0 {
		t.Fatal("disallowed review, command or policy injection")
	}
	t.Log("C26 draft escalation, self approval, unregistered command and policy injection dispatched=0")
	native("CollabSetPolicy", `{"project":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","policy":"1","level":"restricted","localOnly":true}`, 200)
	if policyWrites.Load() != 1 {
		t.Fatal("missing policy")
	}
	target := fmt.Sprintf(`{"project":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","task":"%s",`, task)
	if err := os.WriteFile(filepath.Join(root, "report.txt"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	big, err := os.Create(filepath.Join(root, "limit.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := big.Truncate((50 << 20) + 1); err != nil {
		t.Fatal(err)
	}
	big.Close()
	for _, path := range []string{"../report.txt", "limit.txt"} {
		native("CollabUpload", target+`"version":"2","path":"`+path+`"}`, 400)
	}
	if uploads.Load() != 0 {
		t.Fatal("invalid upload")
	}
	upload := target + `"version":"2","path":"report.txt"}`
	native("CollabUpload", upload, 200)
	native("CollabSubmit", `{"version":"2","submission":{"note":"no grant"}}`, 403)
	fileSubmit := target + `"version":"2","fileId":"report"}`
	native("CollabWorkspaceSubmit", target+`"version":"2","fileId":"unrelated"}`, 403)
	native("CollabWorkspaceSubmit", fileSubmit, 409)
	g.beginPanelTurn(nil)
	ref = g.turn.Load().ref
	if fileSubmits.Load() != 0 {
		t.Fatal("file submission bypassed server permissions")
	}
	native("CollabUpload", upload, 200)
	if !strings.Contains(fmt.Sprint(response), "ALREADY_UPLOADED") || !strings.Contains(fmt.Sprint(response), "report") {
		t.Error("missing retained receipt")
	}
	g.beginPanelTurn(nil)
	ref = g.turn.Load().ref
	canSubmit.Store(true)
	native("CollabWorkspaceSubmit", fileSubmit, 200)
	if fileSubmits.Load() != 1 {
		t.Fatal("authorized file submission missing")
	}
	t.Log("C27 unauthorized file submissions=0 upload=1 submit=1")
	if uploads.Load() != 1 {
		t.Errorf("C27 duplicate upload count=%d", uploads.Load())
	}
	native("CollabWorkspaceComment", target+`"text":"lost"}`, 200)
	if commands.Load() != 1 || proofs.Load() != 1 {
		t.Fatal("readback")
	}
	native("CollabWorkspaceComment", target+`"text":"confirm"}`, 428)
	pending := a.collab.workspaceApproval
	if pending == nil || commands.Load() != 1 {
		t.Fatal("approval bypass")
	}
	confirm := func(want int) {
		t.Helper()
		ch := make(chan int, 1)
		go func() { code, _ := a.confirmWorkspace(ctx, pending, "local-fixture"); ch <- code }()
		if !wait(func() bool { return len(ch) > 0 }) {
			t.Fatal("approval timeout")
		}
		if code := <-ch; code != want {
			t.Errorf("approval got %d expected %d", code, want)
		}
	}
	a.collab.workspaceApproval = nil
	confirm(403)
	a.collab.workspaceApproval = pending
	exp := pending.expires
	pending.expires = time.Now().Add(-time.Second)
	confirm(403)
	pending.expires = exp
	savedPayload := pending.op.Payload
	pending.op.Payload = json.RawMessage(`{}`)
	confirm(403)
	pending.op.Payload = savedPayload
	a.collab.native.session.Session.UserID = task
	confirm(403)
	a.collab.native.session.Session.UserID = uid
	confirm(403)
	g = a.panelGrantFor("other")
	g.beginPanelTurn(nil)
	ref = g.turn.Load().ref
	native("CollabWorkspaceComment", target+`"text":"confirm"}`, 428)
	pending = a.collab.workspaceApproval
	if release := panelJobs.acquire(ctx, &panelJob{grant: g, project: pending.op.Project, write: true}); release == nil {
		t.Fatal("approval retained project slot")
	} else {
		release()
	}
	confirm(200)
	if commands.Load() != 2 {
		t.Fatal("approval count")
	}
	t.Logf("C26 policy=%d C27 uploads=%d C36/C37 commands=%d proofs=%d", policyWrites.Load(), uploads.Load(), commands.Load(), proofs.Load())
	if proofs.Load() != 2 {
		t.Error("C37 confirmed command not reconciled")
	}
	a.collab.workspaceApproval = nil
	noProof.Store(true)
	native("CollabWorkspaceComment", target+`"text":"unresolved"}`, 428)
	pending = a.collab.workspaceApproval
	confirm(502)
	a.collab.workspaceApproval = nil
	g.beginPanelTurn(nil)
	ref = g.turn.Load().ref
	native("CollabWorkspaceComment", target+`"text":"unresolved"}`, 502)
	if commands.Load() != 3 || a.collab.workspaceApproval != nil {
		t.Error("C37 unknown command reopened")
	}
	noProof.Store(false)
	native("result", target+`"text":"different"}`, 502)
	native("CollabWorkspaceComment", target+`"text":"unresolved"}`, 200)
	g.beginPanelTurn(nil)
	ref = g.turn.Load().ref
	native("result", target+`"text":"unresolved"}`, 502)
	if commands.Load() != 3 || proofs.Load() != 5 {
		t.Errorf("C37 commands=%d proofs=%d", commands.Load(), proofs.Load())
	}
	t.Logf("C37 confirmed disconnect including later turns commands=%d proofs=%d", commands.Load(), proofs.Load())
	localModels.Store(false) // The CLI caller cannot forge localOnly=true.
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
	if book.panelReadBlocked("bound") {
		t.Fatal("unbinding must remove the old task's access preference")
	}
	if !book.save(key) {
		t.Fatal("unbind")
	}
	call("other", "read", 403)
}

type fixtureProjection struct {
	started, finish chan struct{}
	p               panelProjection
	err             error
}

func (f fixtureProjection) Read(context.Context, linkIdentity, *collab.Int64) (panelProjection, error) {
	if f.started != nil {
		close(f.started)
		<-f.finish
	}
	return f.p, f.err
}

func TestCollabTaskProjectReads(t *testing.T) {
	t.Setenv("ALMA_DATA_DIR", t.TempDir())
	const uid = "11111111-1111-4111-8111-111111111111"
	const project = "22222222-2222-4222-8222-222222222222"
	const linked = "33333333-3333-4333-8333-333333333333"
	const sibling = "44444444-4444-4444-8444-444444444444"
	const foreign = "55555555-5555-4555-8555-555555555555"
	const colleague = "66666666-6666-4666-8666-666666666666"
	const other = "77777777-7777-4777-8777-777777777777"
	const version = "2"
	const model = "test:m"
	const thread = "bound"
	workspace := "workspace"
	primary := collab.ProjectTaskView{ID: linked, Title: "T31 current", Description: "linked task instructions",
		AssigneeIDs: []string{uid}, State: "InProgress", Version: 2}
	mine := collab.ProjectTaskView{ID: sibling, Title: "T42 Laya QA release", Description: "other task instructions",
		AssigneeIDs: []string{uid}, State: "Ready", Version: 1}
	notMine := collab.ProjectTaskView{ID: other, Title: "T43 Laya QA staging", AssigneeIDs: []string{colleague}, State: "Ready", Version: 1}
	graph := collab.ProjectSnapshot{ProjectProjection: collab.ProjectProjection{ProjectID: project, Name: "Course",
		GraphRevision: 1, Seq: 1, Nodes: []collab.ProjectTaskView{primary, mine, notMine}}, BaselineProof: "hidden-baseline"}
	var workspaceCalls atomic.Int32
	var revoked, policyRestricted, modelRestricted, localModels atomic.Bool
	panel := panelTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		case "/api/projects/" + project + "/association":
			if revoked.Load() || r.URL.Query().Get("task") != linked {
				w.WriteHeader(403)
				return
			}
			task, v := linked, version
			_ = out.Encode(collab.ProjectAssociation{UserID: uid, ProjectID: project, TaskID: &task, TaskVersion: &v})
		case "/api/projects/" + project + "/tasks/" + linked:
			_ = out.Encode(collab.ProjectTaskDetail{ProjectID: project, Task: primary})
		case "/api/projects/" + project + "/learning":
			_ = out.Encode([]learningSnapshot{{User: uid, Project: project, Task: linked, Version: version,
				Policy: learningPolicy{Revision: 1, Level: "public", LocalOnly: modelRestricted.Load()}}})
		case "/api/snapshot":
			_ = out.Encode(graph)
		case "/api/workspace-agent":
			workspaceCalls.Add(1)
			var q struct {
				Op, User, Project, Task string
				LocalOnly               bool
			}
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q.Project != project || q.User != uid ||
				q.LocalOnly != localModels.Load() || (q.Op != "project" && (q.Op != "task" || q.Task != sibling)) {
				t.Errorf("request escaped the linked project or session: %+v %v", q, err)
				w.WriteHeader(403)
				return
			}
			if policyRestricted.Load() || modelRestricted.Load() && !q.LocalOnly {
				w.WriteHeader(403)
				return
			}
			if q.Op == "project" {
				_ = out.Encode(graph)
			} else {
				_ = out.Encode(map[string]any{"projectId": project, "task": mine,
					"review": map[string]string{"body": "hidden-review"}, "leads": []string{"hidden-lead"}})
			}
		default:
			w.WriteHeader(404)
		}
	}))
	defer panel.Close()
	session, err := collab.LoginPassword(t.Context(), panel.URL, "", "alice", "pw", collab.ClientOptions{Transport: panel.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	registerCollabNativeClient(session.Base, uid, session.Client)
	defer unregisterCollabNativeClient(session.Base, uid, session.Client)
	defer session.Client.Close()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	threads := []api.Thread{{ID: thread, WorkspaceID: &workspace, Model: model}}
	wire := &ux34AgentRig{}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/workspaces":
			_ = json.NewEncoder(w).Encode([]api.Workspace{{ID: workspace, Path: root}})
		case "/api/threads":
			_ = json.NewEncoder(w).Encode(threads)
		case "/api/threads/" + thread:
			_ = json.NewEncoder(w).Encode(api.ThreadWithMessages{Thread: threads[0], Messages: []api.Message{}})
		case "/api/collab/model-policy":
			_ = json.NewEncoder(w).Encode(map[string]bool{"localOnly": localModels.Load()})
		case "/ws/threads":
			wire.serve(w, r)
		default:
			w.WriteHeader(404)
		}
	}))
	defer backend.Close()
	a, _, wait := newP9Harness(t)
	a.client = api.NewClient(backend.URL)
	a.threads, a.current = threads, thread
	a.collab.shown = false
	a.settingsTree = map[string]any{"collabAgent": map[string]any{"nativeEnabled": true}}
	a.collab.panel, a.collab.native.connected, a.collab.native.session = session.Base, true, session
	a.socket = &api.Socket{URL: a.client.WSURL("/ws/threads")}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go a.socket.Run(ctx)
	defer a.socket.Close()
	if !wait(func() bool { return a.socket.Session() != 0 }) {
		t.Fatal("no conversation socket")
	}
	book := linkBook{}
	tree := linkTree{Root: workspace, RootPath: root, Path: root}
	book.bind(workspace, tree.binding(linkIdentity{Project: project}, ""))
	book.attach(workspace, workspace, thread, linked, linkDigest(root))
	if !book.save(a.linkKey()) {
		t.Fatal("could not save task association")
	}
	a.cmpInit()
	a.cmpSend(thread, "generate_response", "本项目里 QA 任务有哪些是给我的？", nil, nil)
	if !wait(func() bool { return len(wire.sent("generate_response", thread)) == 1 }) {
		t.Fatal("no task conversation send")
	}
	data := wire.sent("generate_response", thread)[0]
	hint, _ := data["ephemeralContext"].(string)
	if !strings.Contains(hint, `"projectId":"`+project+`"`) || !strings.Contains(hint, "CollabSearch") ||
		!strings.Contains(hint, "CollabReadWorkspace") || !strings.Contains(hint, "assignedToMe") || strings.Contains(hint, mine.Title) {
		t.Fatal("missing same-project guidance or unrelated task injected before a read", hint)
	}

	ref := ""
	type result struct {
		status int
		out    any
	}
	start := func(tool string, args map[string]any) <-chan result {
		raw, _ := json.Marshal(map[string]any{"action": "native", "thread": thread, "workspaceId": workspace, "model": model,
			"tool": tool, "args": args, "ref": ref})
		done := make(chan result, 1)
		go func() {
			status, out := a.panelControlContext(ctx, raw)
			done <- result{status, out}
		}()
		return done
	}
	finish := func(tool string, done <-chan result, want int) map[string]any {
		t.Helper()
		if !wait(func() bool { return len(done) != 0 }) {
			t.Fatalf("%s did not finish", tool)
		}
		got := <-done
		if got.status != want {
			t.Fatalf("%s returned %d, want %d: %v", tool, got.status, want, got.out)
		}
		out, _ := got.out.(map[string]any)
		return out
	}
	invoke := func(tool string, args map[string]any, want int) map[string]any {
		t.Helper()
		return finish(tool, start(tool, args), want)
	}
	catalog := invoke("catalog", nil, 200)
	ref = catalog["ref"].(string)
	tools := fmt.Sprint(catalog["tools"])
	if !strings.Contains(tools, "CollabReadWorkspace") || !strings.Contains(tools, "CollabSearch") ||
		strings.Contains(tools, "CollabUpload") || strings.Contains(tools, "CollabWorkspaceComment") {
		t.Fatal("wrong task-turn tools", tools)
	}
	search := map[string]any{"query": " lAyA ", "assignedToMe": true}
	index := fmt.Sprint(invoke("CollabSearch", search, 200))
	if !strings.Contains(index, mine.Title) || strings.Contains(index, notMine.Title) || strings.Contains(index, primary.Title) ||
		strings.Contains(index, mine.Description) || strings.Contains(index, uid) || strings.Contains(index, "hidden-baseline") {
		t.Fatal("search did not return only the signed-in user's matching visible nodes", index)
	}
	firstPage := invoke("CollabSearch", map[string]any{
		"project": project, "query": "Laya", "assignedToMe": true, "refresh": true, "cursor": "0",
	}, 200)
	if got := fmt.Sprint(firstPage); got != index {
		t.Fatalf("zero cursor changed the visible first page: %s", got)
	}
	detailArgs := map[string]any{"project": project, "task": sibling, "before": "0"}
	detail := fmt.Sprint(invoke("CollabReadWorkspace", detailArgs, 200))
	if !strings.Contains(detail, mine.Description) || strings.Contains(detail, "hidden-review") || strings.Contains(detail, "hidden-lead") {
		t.Fatal("incorrect sibling disclosure", detail)
	}
	// Hold both refreshes at the scheduler boundary so they overlap even
	// when the production scheduler serializes the actual HTTP requests.
	for _, parallel := range []string{"0", "1"} {
		t.Setenv("ALMA_COLLAB_PARALLEL", parallel)
		t.Setenv("ALMA_COLLAB_REUSE", parallel)
		g := a.panelGrantFor(thread)
		release := panelJobs.acquire(ctx, &panelJob{grant: g, project: project, exclusive: true})
		read := start("CollabReadWorkspace", map[string]any{"project": project, "task": sibling, "before": "0", "refresh": true})
		find := start("CollabSearch", map[string]any{"project": project, "assignedToMe": true, "query": "Laya", "refresh": true})
		queued := wait(func() bool {
			panelJobs.mu.Lock()
			defer panelJobs.mu.Unlock()
			n := 0
			for _, j := range panelJobs.queue {
				if j.grant == g {
					n++
				}
			}
			return n == 2
		})
		release()
		if !queued {
			t.Fatal("search and detail did not overlap")
		}
		if got := fmt.Sprint(finish("CollabReadWorkspace", read, 200)); got != detail {
			t.Fatal("refresh lost task detail", got)
		}
		if got := fmt.Sprint(finish("CollabSearch", find, 200)); got != index {
			t.Fatal("refresh lost assigned tasks", got)
		}
	}
	if got := fmt.Sprint(invoke("CollabRead", map[string]any{"field": "description"}, 200)); !strings.Contains(got, primary.Description) {
		t.Fatal("linked task read was replaced", got)
	}
	before := workspaceCalls.Load()
	invoke("CollabSearch", map[string]any{"project": foreign, "query": "QA"}, 403)
	invoke("CollabSearch", map[string]any{"query": "QA", "assignee": colleague}, 403)
	invoke("CollabReadWorkspace", map[string]any{"project": foreign, "task": sibling}, 403)
	invoke("CollabWorkspaceComment", map[string]any{"project": project, "task": sibling, "text": "not allowed"}, 403)
	revoked.Store(true)
	invoke("CollabSearch", search, 403)
	if workspaceCalls.Load() != before {
		t.Fatal("cross-project, write or revoked-link request reached workspace endpoint")
	}
	revoked.Store(false)
	policyRestricted.Store(true)
	invoke("CollabSearch", search, 403)
	invoke("CollabReadWorkspace", detailArgs, 403)
	policyRestricted.Store(false)
	modelRestricted.Store(true)
	invoke("CollabSearch", search, 403)
	localModels.Store(true)
	invoke("CollabSearch", search, 200)
	if workspaceCalls.Load() != before+4 {
		t.Fatal("a current policy change did not trigger a recheck")
	}
	a.leadSetInfo(leadAlmaRef(thread), &api.LeadInfo{Active: true})
	invoke("CollabSearch", search, 403)
	if workspaceCalls.Load() != before+4 {
		t.Fatal("lead chat used the existing reference")
	}
	a.leadSetInfo(leadAlmaRef(thread), &api.LeadInfo{Active: false})
	a.generating[thread] = false
	a.cmpSend(thread, "generate_response", "请让 Advisor 审核当前 PR", nil, nil)
	if !wait(func() bool { return len(wire.sent("generate_response", thread)) == 2 }) {
		t.Fatal("no Advisor conversation send")
	}
	data = wire.sent("generate_response", thread)[1]
	hint, _ = data["ephemeralContext"].(string)
	if !strings.Contains(hint, "Advisor is unavailable") || strings.Contains(hint, "CollabSearch") {
		t.Fatal("project guidance leaked to a review request", hint)
	}
	ref = ""
	catalog = invoke("catalog", nil, 200)
	ref = catalog["ref"].(string)
	invoke("CollabSearch", search, 403)
}

package app

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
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

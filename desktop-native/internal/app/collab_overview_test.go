package app

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func overviewShot(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	dir := os.Getenv("ALMA_BOT_SHOTS")
	if dir == "" {
		return
	}
	file, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := png.Encode(file, tt.Image()); err != nil {
		t.Fatal(err)
	}
}

func TestCollabCanvasLostCapture(t *testing.T) {
	a, _ := liveApp()
	cs := &a.collab.native.ws.canvas
	cs.reset()
	cur := &collabNavEntry{}
	proj := &collab.ProjectProjection{}
	a.canvasHandleInput(ui.InputEvent{Kind: ui.InputPointerDown, Button: 0, X: 20, Y: 20}, proj, cur, false)
	a.canvasHandleInput(ui.InputEvent{Kind: ui.InputPointerMove, Button: 0, X: 40, Y: 30}, proj, cur, false)
	// No release was delivered (the view went away). A fresh hover must
	// cancel the capture rather than extend or commit it.
	a.canvasHandleInput(ui.InputEvent{Kind: ui.InputPointerMove, Button: -1, X: 120, Y: 130}, proj, cur, false)
	if cs.panX != -20 || cs.panY != -10 || cs.gesture != cvGestureNone {
		t.Fatalf("lost capture continued panning: %v %v", cs.panX, cs.panY)
	}
}

func TestCollabCanvasOverview(t *testing.T) {
	a, _ := liveApp()
	cs := &a.collab.native.ws.canvas
	cp := a.collabTheme(theme.Dark())
	m := "module"
	lead := "林晓"
	proj := &collab.ProjectProjection{ProjectID: "p", Modules: []collab.ProjectModuleView{{ID: m, Name: "P2 校验与交付", Leads: []collab.ProjectModuleLead{{UserName: &lead}}}}, Nodes: []collab.ProjectTaskView{
		{ID: "a", Title: "准备", ModuleID: &m, X: 80, Y: 120, State: "Done"},
		{ID: "b", Title: "复核", ModuleID: &m, X: 1000, Y: 600, State: "InReview"},
		{ID: "c", Title: "返工", ModuleID: &m, X: 600, Y: 360, State: "Done", AwaitingUpstream: true},
		{ID: "d", Title: "验收", ModuleID: &m, X: 800, Y: 360, State: "Locked"},
		{ID: "e", Title: "T34 独立复测", X: 1450, Y: 200, State: "InProgress"},
	}}
	cur := &collabNavEntry{Tab: "canvas"}
	cs.reset()
	cs.fittedProjID = proj.ProjectID
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() {
			a.collabProjectCanvas(c, cp.pal, proj, cur, func(k, label string, v btnVariant, disabled bool) bool {
				return mgBtn(c.Key(k), cp.pal, btnOpt{V: v, Label: label, Sm: true, Disabled: disabled}).Clicked()
			})
		})
	}, 850, 430)
	tt.SetRendering(true)
	for _, z := range []float64{.15, .20, .25, .48} {
		cs.zoom = z
		cs.detail = collab.DetailModules
		cs.invalidateCache()
		tt.Frame()
		tt.Frame()
		pic := tt.Image()
		check := func(x, y, w, h int) {
			t.Helper()
			ink := 0
			for j := y; j < y+h; j++ {
				for i := x; i < x+w; i++ {
					r, g, b, _ := pic.At(i, j).RGBA()
					if r > 0x7777 && g > 0x7777 && b > 0x7777 {
						ink++
					}
				}
			}
			if ink < 3 {
				t.Fatalf("empty title at %.2f (%d,%d)", z, x, y)
			}
		}
		check(int(cs.lastX)+int(60*z)+4, int(cs.lastY)+int(62*z)+3, 100, 30)
		check(int(cs.lastX)+int(1450*z)+4, int(cs.lastY)+int(200*z)+1, int(224*z)-6, int(98*z)-2)
		overviewShot(t, tt, fmt.Sprintf("overview-%02d", int(z*100)))
	}
	tt.Move(cs.lastX+100, cs.lastY+90)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	for _, want := range []string{"完成 1/4", "待审 1", "挂起 1", "未解锁 1", "林晓"} {
		if !strings.Contains(strings.Join(tt.Texts(), " "), want) {
			t.Fatal(want, tt.Texts())
		}
	}
	tt.ClickAt(cs.lastX+100, cs.lastY+90)
	tt.Frame()
	if cs.collapsed() || cs.zoom < .72 {
		t.Fatal("module click did not reveal tasks")
	}
}

func TestCollabDrawerSections(t *testing.T) {
	a, _ := liveApp()
	p := theme.Dark()
	ts := &a.collab.native.ws.task
	ts.resetForNode("t")
	ts.showAssign = true
	ts.showSchedule = false
	ts.showHistory = true
	ts.showActivity = true
	id, user, author := "submission", "a", "林晓"
	note := strings.Repeat("本轮已完成输入校验，并补充了测试结果与说明。", 14)
	review := "请补充异常分支的证据，并说明重试策略。"
	node := collab.ProjectTaskView{ID: "t", Title: "验收数据复核", State: "Done", Version: 3, AssigneeIDs: []string{user}, PrimaryAssigneeID: &user}
	proj := &collab.ProjectProjection{ProjectID: "p", TimeZone: "UTC", Nodes: []collab.ProjectTaskView{node}, Capabilities: collab.ProjectCapabilities{CanAssignTasks: true}, AssignableMembers: []collab.ProjectMemberView{{UserID: user, UserName: author}, {UserID: "b", UserName: "未指派成员"}}}
	ts.detail = &collab.ProjectTaskDetail{Task: node, ExecutionCycle: 1, Capabilities: collab.TaskCapabilities{CanComment: true, CanSetSigners: true}, CurrentSubmissionID: &id, CurrentNote: &note, CurrentAttachments: []collab.AttachmentView{{FileID: "f", Name: "边界条件验收数据.xlsx", Size: 24081}}, Reopen: &collab.TaskReopenPreview{AffectedNodeIDs: []string{"a", "b"}}, History: []collab.TaskSubmissionView{{ID: "1", ExecutionCycle: 1, SubmittedVersion: 3, Note: &note, Review: &collab.TaskReviewView{Verdict: "Approve", Reason: &review}}, {ID: "2", ExecutionCycle: 1, SubmittedVersion: 2, Note: &note, Review: &collab.TaskReviewView{Verdict: "Reject", Reason: &review}}}, Activity: []collab.TaskActivityView{{Seq: 122, Type: "task.started", At: "2026-12-28T03:50:00Z", ActorName: &author}}}
	ts.assignDraft[user] = true
	ts.assignPrimary = user
	cur := &collabNavEntry{TaskID: "t"}
	tt := ui.NewTester(func(c *ui.Context) {
		a.collabTaskDrawer(c, p, proj, cur, &node, 0, func(k, label string, v btnVariant, disabled bool) bool {
			return mgBtn(c.Key(k), p, btnOpt{V: v, Label: label, Sm: true, Disabled: disabled}).Clicked()
		})
	}, 380, 2450)
	tt.SetRendering(true)
	tt.Frame()
	tt.Frame()
	overviewShot(t, tt, "task-sections")
	if tt.HasText("未指派成员") || !tt.HasText("已通过") || !tt.HasText("已退回") {
		t.Fatal(tt.Texts())
	}
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err, tt.Texts())
		}
		tt.Frame()
		tt.Frame()
	}
	click("副负责人")
	if ts.assignPrimary != "" || !ts.assignDeputies[user] {
		t.Fatal("invalid deputy selection")
	}
	click("主负责人")
	if ts.assignPrimary != user || ts.assignDeputies[user] {
		t.Fatal("invalid primary selection")
	}
	before, ok := tt.Find("交付附件 · 1")
	if !ok {
		t.Fatal(tt.Texts())
	}
	click("展开全文 · 交付说明")
	after, _ := tt.Find("交付附件 · 1")
	if after.Y <= before.Y || len(tt.FindAll("收起全文")) != 1 {
		t.Fatal(before, after, tt.Texts())
	}
	click("收起全文 · 交付说明")
}

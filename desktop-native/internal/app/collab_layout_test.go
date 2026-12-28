package app

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabLayoutPeople(t *testing.T) {
	a, _ := liveApp()
	cp := a.collabTheme(theme.Dark())
	var ts collabTaskDrawerState
	d := collab.ProjectTaskDetail{IneligibleSigners: []string{"former"}}
	d.Task.Signoffs = []collab.TaskSignoff{{UserID: "former"}, {UserID: "00"}}
	for j := range 11 {
		id := fmt.Sprintf("%02d", j)
		d.SignerCandidates = append(d.SignerCandidates, collab.ProjectMemberView{UserID: id, UserName: "user" + id})
	}
	ts.openSigners(&d)
	var saved []string
	tt := ui.NewTester(func(c *ui.Context) { ts.signerPicker(c, cp, &d, false, func(ids []string) { saved = ids }) }, 346, 800)
	tt.Frame()
	tt.Frame()
	if tt.HasText("user01") || !tt.HasText("user00") {
		t.Fatal(tt.Texts())
	}
	for j := 1; j < 11; j++ {
		if err := tt.Click("搜索会签人"); err != nil {
			t.Fatal(err)
		}
		q := fmt.Sprintf("%02d", j)
		if j == 7 {
			q = "０７"
		}
		tt.Type(q)
		tt.Frame()
		tt.Frame()
		if err := tt.Click(fmt.Sprintf("添加 user%02d", j)); err != nil && j != 10 {
			t.Fatal(err, tt.Texts())
		}
		tt.Frame()
	}
	if len(ts.signersDraft) != 10 || ts.signersDraft["10"] || ts.signersDraft["former"] {
		t.Fatal(ts.signersDraft)
	}
	if !tt.HasText("user07") || !tt.HasText("user06") {
		t.Fatal(tt.Texts())
	}
	if err := tt.Click("保存会签人"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(saved) != 10 || !slices.Contains(saved, "00") {
		t.Fatal(saved)
	}
	ts.openSigners(&d)
	if len(ts.signersDraft) != 1 {
		t.Fatal("stale choices")
	}
}

func TestCollabPeopleSearch(t *testing.T) {
	name := "代家林"
	m := collab.ProjectMemberView{UserName: "2025091571", RosterName: &name}
	for _, s := range []string{"2025", "25", "家林", "DJL", "jl", "２５"} {
		if !cpMemberMatch(m, cpQuery(s)) {
			t.Fatal(s)
		}
	}
	if cpMemberMatch(m, "") || cpMemberMatch(m, "222") || !cpNameMatch("xx25xxxxx", "25") {
		t.Fatal("substring search")
	}
}

func TestCollabLayoutNewMemberSearch(t *testing.T) {
	a, _ := liveApp()
	p := theme.Dark()
	proj := collab.ProjectProjection{Capabilities: collab.ProjectCapabilities{CanAddMembers: true}}
	ad := &a.collab.native.ws.admin
	ad.memberSearch = "25"
	ad.memberResults = []collab.ProjectMemberView{{UserID: "1", UserName: "xx25xxxxx"}}
	ad.memberSearched = true
	tt := ui.NewTester(func(c *ui.Context) {
		a.collabSettingsMembers(c, p, &proj, func(key, label string, v btnVariant, disabled bool) bool {
			return sButton(c.Key(key), p, v, label, disabled).Clicked()
		})
	}, 490, 400)
	tt.Frame()
	tt.Frame()
	if !tt.HasText("xx25xxxxx") {
		t.Fatal(tt.Texts())
	}
	overviewShot(t, tt, "member-admission")
	if err := tt.Click("搜索新成员"); err != nil {
		t.Fatal(err)
	}
	tt.Type("8")
	tt.Frame()
	tt.Frame()
	if tt.HasText("xx25xxxxx") || ad.memberSearched {
		t.Fatal("stale add target after query changed", tt.Texts())
	}
}

func TestCollabLayoutReferences(t *testing.T) {
	a, _ := liveApp()
	cp := a.collabTheme(theme.Light())
	name, cls := "李晓", "二班"
	title, kind := "修正校验", "pull"
	scope := cpRefScope{members: []collab.ProjectMemberView{{UserID: "a", UserName: "alice", RosterName: &name, RosterClass: &cls}}, refs: []collab.GiteaReferenceView{{Kind: "number", Target: "42", URL: "https://git.example.test/team/repo/pulls/42", Title: &title, Type: &kind}}, nodes: []collab.ProjectTaskView{{ID: "t", Title: "12", State: "Done"}}}
	tokens := scope.tokens("a@alice.example @alice2 #12 #42 https://other.test/team/repo/pulls/42 @FILES:docs/intro.md")
	for _, tc := range []struct {
		text string
		want int
	}{{"请@alice，复核", 1}, {"@alice-dev", 0}, {"email@alice.com", 0}} {
		if got, ids := scope.tokens(tc.text), collab.ExtractMentions(tc.text, scope.members); len(got) != tc.want || len(ids) != tc.want {
			t.Fatal(tc.text, got, ids)
		}
	}
	if len(tokens) != 4 || tokens[0].task != "t" || !strings.Contains(tokens[1].info, title) || strings.Contains(tokens[2].info, title) || !strings.Contains(tokens[3].info, "仓库文件") {
		t.Fatal(tokens)
	}
	draft := ""
	cur := collabNavEntry{}
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).FillWidth().Padding(32).Gap(20).Children(func() {
			scope.note(c, cp, "查看 @alice 和 #42", 14, &cur)
			scope.editor(c, cp, "draft", &draft, "写评论", 4)
		})
	}, 420, 450)
	tt.Frame()
	tt.Frame()
	click := func(s string) {
		t.Helper()
		if err := tt.Click(s); err != nil {
			t.Fatal(err, tt.Texts())
		}
		tt.Frame()
		tt.Frame()
	}
	hover := func(x, y float32, want string) {
		t.Helper()
		tt.Move(x, y)
		tt.Frame()
		tt.Advance(time.Second)
		tt.Frame()
		if !strings.Contains(strings.Join(tt.Texts(), "|"), want) {
			t.Fatal(want, tt.Texts())
		}
	}
	box, ok := tt.Find("写评论")
	if !ok {
		t.Fatal(tt.Texts())
	}
	click("写评论")
	tt.Type("@李")
	tt.Frame()
	tt.Frame()
	click("插入 @alice")
	if draft != "@alice " {
		t.Fatal(draft)
	}
	tt.Type("#42")
	tt.Frame()
	tt.Frame()
	if draft != "@alice #42" {
		t.Fatal(draft)
	}
	hover(box.X+22, box.Y+14, "二班")
	// The dropdown now shows the title too. Only the hover card contains sync data.
	hover(box.X+62, box.Y+14, "协作摘要")
	tt.Move(box.X+220, box.Y+14)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	if strings.Contains(strings.Join(tt.Texts(), "|"), "协作摘要") {
		t.Fatal("trailing whitespace triggered PR")
	}
}

func TestCollabEditorSuggestions(t *testing.T) {
	srv := newP902MockServer(t)
	session, err := collab.LoginPassword(t.Context(), srv.server.URL, "", "alice", "pw", collab.ClientOptions{Transport: srv.server.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Client.Close()
	a, _ := liveApp()
	posted := make(chan func(), 10)
	a.post = func(f func()) { posted <- f }
	a.collab.native.session = session
	a.collab.native.ws.syncProjID = srv.projID
	name := "代家林"
	s := cpRefScope{app: a, project: srv.projID, members: []collab.ProjectMemberView{{UserID: "person", UserName: "2025091571", RosterName: &name}}}
	for i := range 12 {
		s.nodes = append(s.nodes, collab.ProjectTaskView{Title: fmt.Sprintf("节点%d", i)})
	}
	cp := a.collabTheme(theme.Dark())
	body := ""
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Background(cp.surface).Padding(18).Gap(5).Children(func() {
			s.editor(c, cp, "test-editor", &body, "交付说明", 4)
		})
	}, 380, 620)
	frame := func() { tt.Frame(); tt.Frame() }
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err, body, tt.Texts())
		}
		frame()
	}
	wait := func() {
		t.Helper()
		select {
		case fn := <-posted:
			fn()
			frame()
		case <-time.After(3 * time.Second):
			t.Fatal("no lookup", body, tt.Texts())
		}
	}
	frame()
	click("交付说明")
	tt.Type("请@djl")
	frame()
	click("插入 @2025091571")
	tt.Type("#")
	frame()
	wait()
	overviewShot(t, tt, "editor-gitea")
	const repo = "https://git.example.test/team/repo/"
	click("插入 " + repo + "pulls/42")
	tt.Type("#9")
	frame()
	wait()
	click("插入 " + repo + "issues/9")
	tt.Type("@f")
	frame()
	click("插入 @FILES:")
	wait()
	click("插入 @FILES:docs/")
	wait()
	click("插入 @FILES:docs/design.md")
	tt.Type("@folder:")
	frame()
	wait()
	if _, ok := tt.Find("插入 @FOLDER:README.md"); ok {
		t.Fatal("file offered as folder")
	}
	click("插入 @FOLDER:docs")
	tt.Type(repo + "pulls/43")
	frame()
	if !strings.Contains(body, "@FILES:docs/design.md @FOLDER:docs ") || !strings.Contains(body, repo+"issues/9") || !slices.Equal(collab.ExtractMentions(body, s.members), []string{"person"}) {
		t.Fatal(body)
	}
	if prs := collab.ExtractSubmissionPulls(body, "team/repo", repo); len(prs) != 2 || prs[0].PrNumber != 42 || prs[1].PrNumber != 43 {
		t.Fatal(prs, body)
	}
}

func TestCollabEditorNodeReopen(t *testing.T) {
	d := &collab.ProjectTaskDetail{Task: collab.ProjectTaskView{ID: "n", Title: "交付"}, Mentionable: []collab.ProjectMemberView{{UserID: "uid", UserName: "alice"}}, DescriptionAttachments: []collab.AttachmentView{{FileID: "old", Name: "old.txt"}}}
	cs := collabCanvasState{editor: collab.NewGraphSession(&collab.ProjectProjection{Nodes: []collab.ProjectTaskView{d.Task}})}
	reopen := func() { cs.nodeNote = &canvasNote{}; cs.nodeUploads = make(uploadQueues); cs.restoreCanvasNote(d) }
	reopen()
	const scope = "node-description"
	cs.nodeUploads.restore(scope, []collab.AttachmentView{{FileID: "new", Name: "docs.txt"}})
	op := collab.GraphOp{Type: "node.update", NodeID: "n", Title: "交付", Description: "@alice @FILES:docs/design.md"}
	cs.applyCanvasNote(&op)
	cs.editor.AddOps(op)
	reopen()
	if !slices.Equal(op.Mentions, []string{"uid"}) || !slices.Equal(cs.nodeUploads.ids(scope), []string{"new"}) || cs.nodeUploads[scope][0].fileName != "docs.txt" {
		t.Fatal(op, cs.nodeUploads)
	}
	cs.nodeUploads.restore(scope, nil)
	op.Description = ""
	cs.applyCanvasNote(&op)
	cs.editor.AddOps(op)
	reopen()
	if op.Mentions == nil || op.AttachmentIDs == nil || len(cs.nodeUploads[scope]) != 0 {
		t.Fatal(op, cs.nodeUploads)
	}
	cs.editor.Undo()
	reopen()
	if !slices.Equal(cs.nodeUploads.ids(scope), []string{"new"}) {
		t.Fatal("undo lost uploaded file")
	}
}

func TestCollabLayoutLearning(t *testing.T) {
	i, v := learningFixture(t)
	a, _ := liveApp()
	f := &linkFlow{target: i, learning: &learningRoom{view: v, index: learningBuild(i, v, "")}}
	for _, w := range []int{430, 1200} {
		tt := ui.NewTester(func(c *ui.Context) { a.learningView(c, theme.Dark(), f) }, w, 2200)
		tt.Frame()
		tt.Frame()
		left, ok := tt.Find("记录判断")
		right, found := tt.Find("任务证据")
		if !ok || !found || w < 500 && right.Y < left.Y+300 || w > 1000 && right.X < left.X+360 {
			t.Fatal(left, right, tt.Texts())
		}
		for _, label := range []string{"保存为项目私有记录", "重新查权并检索", "发布到任务证据区"} {
			r, ok := tt.Find(label)
			if !ok || r.X < 0 || r.X+r.W > float32(w) {
				t.Fatal(label, r)
			}
		}
	}
}

func TestCollabLayoutKnowledge(t *testing.T) {
	a, _ := liveApp()
	p := theme.Light()
	proj := collab.ProjectProjection{Nodes: []collab.ProjectTaskView{{ID: "t", Title: "样本核对", State: "Done"}}}
	cur := collabNavEntry{}
	ws := &a.collab.native.ws
	ws.know = &collab.ProjectKnowledge{Items: []collab.KnowledgeFile{
		{NodeID: "t", File: collab.AttachmentView{FileID: "a", Name: "报告.pdf", Size: 1024}},
		{NodeID: "t", File: collab.AttachmentView{FileID: "b", Name: "项目样本数据复核记录-验收及边界情况说明-最终修订版.xlsx", Size: 120045}},
		{NodeID: "t", File: collab.AttachmentView{FileID: "c", Name: "报告.pdf", Size: 48}, UploadedAt: "2026-12-20"},
	}}
	for _, width := range []int{368, 980} {
		ws.knowledgeHistory = ""
		tt := ui.NewTester(func(c *ui.Context) {
			ui.Column(c).FillWidth().Children(func() { a.collabProjectKnowledge(c, p, &proj, &cur, nil) })
		}, width, 900)
		tt.Frame()
		tt.Frame()
		file, ok := tt.Find("报告.pdf")
		title, found := tt.Find("样本核对")
		if !ok || !found || file.X != title.X {
			t.Fatal(file, title, tt.Texts())
		}
		if err := tt.Click("文件历史（1）"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		tt.Frame()
		buttons := tt.FindAll("下载")
		if len(buttons) != 3 || !tt.HasText("历史版本 · 2026-12-20") {
			t.Fatal(tt.Texts())
		}
		for _, b := range buttons {
			if b.X != buttons[0].X || b.X+b.W > float32(width) {
				t.Fatal(buttons)
			}
		}
	}
}

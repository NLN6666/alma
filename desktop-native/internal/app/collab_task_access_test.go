package app

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabTaskAccessPickerPersistence(t *testing.T) {
	a, book := cmpCollabFixture(t)
	thread := a.current
	user := a.collab.activeUserID()
	panel := a.collab.panel
	scope, _ := book.panelTaskScope(thread)
	other := a.threads[0]
	other.ID = "other-chat"
	a.threads = append(a.threads, other)
	book.attach(scope.Edge.Root, scope.Edge.Workspace, other.ID, scope.Edge.Task, scope.Edge.Directory)
	if !book.save(a.linkKey()) {
		t.Fatal("link second chat")
	}

	clicker := func(app *App) func(string) {
		tt := ui.NewTester(func(c *ui.Context) { app.panelAccessButton(c, theme.Light(), thread) }, 900, 260)
		tt.Frame()
		return func(label string) {
			t.Helper()
			if err := tt.Click(label); err != nil {
				t.Fatalf("click %q: %v; visible: %v", label, err, tt.Texts())
			}
			tt.Frame()
		}
	}
	click := clicker(a)
	g := a.panelGrantFor(thread)
	if g == nil {
		t.Fatal("the linked task did not provide read access")
	}
	g.beginPanelTurn(nil)
	turn := g.turn.Load()
	click("Task permissions")
	click("Start task")
	click("Cancel")
	if next := a.panelGrantFor(thread); next != g || next.start || !next.live(turn) {
		t.Fatal("cancel changed the current task authority")
	}
	click("Task permissions")
	for _, label := range []string{"Start task", "Post comment", "Update checklist", "Submit work"} {
		click(label)
	}
	if a.panelGrantFor(thread).writes() {
		t.Fatal("unconfirmed edits granted write authority")
	}
	click("Confirm permissions")
	if g.live(turn) {
		t.Fatal("confirmed edit left the old turn authorized")
	}

	restart := func(panel, user string) *App {
		t.Helper()
		LocalFlush()
		cvLocal.mu.Lock()
		cvLocal.loaded = false
		cvLocal.mu.Unlock()
		next, _ := liveApp()
		next.client = api.NewClient(a.client.Base)
		next.current, next.threads, next.settingsTree = thread, a.threads, a.settingsTree
		next.collab.panel, next.collab.native.connected = panel, true
		service, err := collab.NewClient(panel, collab.ClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		next.collab.native.session = &collab.SessionState{Client: service, Session: collab.SessionView{UserID: user}}
		return next
	}
	want := panelAccess{start: true, comment: true, check: true, submit: true}
	fresh := restart(panel, user)
	recovered := fresh.panelGrantFor(thread)
	if recovered == nil || recovered.panelAccess != want || recovered.turn.Load() != nil || recovered.service == g.service {
		t.Fatal("restart did not recover choices with a fresh session and no live turn")
	}
	fresh.current = other.ID
	if inherited := fresh.panelGrantFor(other.ID); inherited == nil || inherited.writes() {
		t.Fatal("the same task in a different chat inherited write authority")
	}
	fresh.current = thread
	if back := fresh.panelGrantFor(thread); back == nil || back.panelAccess != want {
		t.Fatal("returning to the original chat lost the chosen operations")
	}
	fresh.collab.native.connected = false
	if fresh.panelGrantFor(thread) != nil {
		t.Fatal("saved permissions granted access without a login")
	}
	for _, tc := range []struct{ panel, user string }{
		{panel, "different-account"},
		{"https://different-panel.invalid/", user},
	} {
		signedIn := restart(tc.panel, tc.user)
		sameTask := linkBook{}
		sameTask.bind(scope.Edge.Root, scope.Binding)
		sameTask.attach(scope.Edge.Root, scope.Edge.Workspace, thread, scope.Edge.Task, scope.Edge.Directory)
		if !sameTask.save(signedIn.linkKey()) {
			t.Fatal("first link under a different account or panel reused saved settings")
		}
		if isolated := signedIn.panelGrantFor(thread); isolated == nil || isolated.writes() {
			t.Fatal("saved write operations leaked to a different account or panel")
		}
	}

	fresh = restart(panel, user)
	g = fresh.panelGrantFor(thread)
	if g == nil || g.panelAccess != want {
		t.Fatal("returning to the original account did not restore its permissions")
	}
	g.beginPanelTurn(nil)
	turn = g.turn.Load()
	click = clicker(fresh)
	click("Task permissions")
	click("Disable agent access")
	click("Confirm permissions")
	if fresh.panelGrantFor(thread) != nil || g.live(turn) {
		t.Fatal("disabling access left a usable grant")
	}
	fresh = restart(panel, user)
	if fresh.panelGrantFor(thread) != nil {
		t.Fatal("restart restored a disabled grant")
	}
	click = clicker(fresh)
	click("Task permissions")
	click("Read only")
	fresh = restart(panel, user)
	if readOnly := fresh.panelGrantFor(thread); readOnly == nil || readOnly.writes() {
		t.Fatal("re-enabling read access restored the revoked writes")
	}
	click = clicker(fresh)
	click("Task permissions")
	click("Start task")
	rebound, err := readLinks(fresh.linkKey())
	if err != nil {
		t.Fatal(err)
	}
	rebound.attach(scope.Edge.Root, scope.Edge.Workspace, thread, "replacement-task", scope.Edge.Directory)
	if !rebound.save(fresh.linkKey()) {
		t.Fatal("replace the task while its old permission editor is open")
	}
	click("Confirm permissions")
	if current := fresh.panelGrantFor(thread); current == nil || current.edge.Task != "replacement-task" || current.writes() {
		t.Fatal("an old task permission draft authorized operations on the new task")
	}
}

func TestCollabTaskAccessLinkFlow(t *testing.T) {
	a, book := cmpCollabFixture(t)
	thread := a.current
	key := a.linkKey()
	edge := book.Chats[thread]
	tree := linkTree{Root: edge.Root, Workspace: edge.Workspace, RootPath: t.TempDir(), Path: t.TempDir()}
	target := linkIdentity{User: a.collab.activeUserID(), Project: book.Roots[edge.Root].Project, Task: edge.Task, Version: "2"}
	book.detach(thread)
	book.bind(tree.Root, tree.binding(target, ""))
	if !book.save(key) {
		t.Fatal("prepare to link task")
	}
	f := &linkFlow{key: key, book: book, target: target, tree: tree, chat: thread, workspace: edge.Workspace, chats: a.threads}
	apply := func(action string) linkBook {
		t.Helper()
		f.action = action
		// Resolve the link callback with synthetic data. In particular,
		// entering a chat must not make a localhost request in this test.
		client := a.client
		a.client = nil
		a.applyLinkResolved(f, target, true)
		a.client = client
		saved, err := readLinks(key)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	f.access = panelAccess{comment: true, check: true}
	saved := apply("attach")
	if g := a.panelGrantFor(thread); g == nil || g.panelAccess != f.access {
		t.Fatalf("attach did not save selected task operations: %v", saved.panelTaskAccess(thread))
	}
	f.access = panelAccess{off: true}
	opened := apply("open")
	if opened.Revision != saved.Revision || opened.panelTaskAccess(thread) != (panelAccess{comment: true, check: true}) {
		t.Fatal("opening the linked chat applied unrelated unsaved edits")
	}
	f.accessEdit = panelAccess{off: true}
	if saved := apply("permissions"); !saved.panelReadBlocked(thread) || a.panelGrantFor(thread) != nil {
		t.Fatal("editing an existing task link did not revoke agent access")
	}
	apply("detach")
	f.prepareTaskAccess(thread)
	apply("attach")
	if g := a.panelGrantFor(thread); g == nil || g.writes() {
		t.Fatal("relinking recovered a disabled or writable preference from the removed link")
	}
	book = apply("detach")
	book.setPanelRead(thread, false)
	if !book.save(key) {
		t.Fatal("disable workspace chat before linking a task")
	}
	f.book = book
	f.prepareTaskAccess(thread)
	if !f.access.off {
		t.Fatal("attach confirmation did not show the chat's existing opt-out")
	}
	if saved := apply("attach"); !saved.panelReadBlocked(thread) {
		t.Fatal("confirming the unchanged selection enabled the agent")
	}
	apply("detach")
	f.prepareTaskAccess(thread)
	f.access.off = false // Explicitly turn off the opt-out for the new task.
	if saved := apply("attach"); saved.panelReadBlocked(thread) {
		t.Fatal("confirming read-only did not override the opt-out for the linked task")
	}
	if saved := apply("detach"); !saved.panelReadBlocked(thread) {
		t.Fatal("the task override removed the independent workspace-chat opt-out")
	}
}

func TestCollabTaskAccessScopeChanges(t *testing.T) {
	original := localBinding{Project: "project", Binding: "association", Directory: "root-path"}
	for _, tc := range []struct {
		name   string
		change func(*linkBook)
	}{
		{"workspace", func(b *linkBook) { b.attach("root", "other", "chat", "task", "path") }},
		{"worktree path", func(b *linkBook) { b.attach("root", "workspace", "chat", "task", "other") }},
		{"task", func(b *linkBook) { b.attach("root", "workspace", "chat", "other", "path") }},
		{"project", func(b *linkBook) { b.bind("root", localBinding{Project: "other"}) }},
		{"repository binding", func(b *linkBook) { b.bind("root", localBinding{Project: "project", Binding: "other", Directory: "root-path"}) }},
		{"detach", func(b *linkBook) { b.detach("chat") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			book := linkBook{}
			book.bind("root", original)
			book.attach("root", "workspace", "chat", "task", "path")
			book.setPanelTaskAccess("chat", panelAccess{submit: true})
			tc.change(&book)
			if got := book.panelTaskAccess("chat"); got != (panelAccess{}) {
				t.Fatalf("old scope granted permissions after %s: %+v", tc.name, got)
			}
			book.bind("root", original)
			book.attach("root", "workspace", "chat", "task", "path")
			if got := book.panelTaskAccess("chat"); got != (panelAccess{}) {
				t.Fatalf("returning to the old scope reactivated permissions: %+v", got)
			}
		})
	}
}

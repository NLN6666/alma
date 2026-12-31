package app

import (
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabAlertSettingsUI(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))
	t.Cleanup(LocalFlush)
	a := &App{}
	n := &a.collab.native
	n.connected = true
	n.session = collabAlertTestSession("https://collab.test/team/", "alice")
	n.projects = []collab.ProjectSummary{
		{ProjectID: "a", Name: "项目甲"},
		{ProjectID: "b", Name: "项目乙"},
	}
	inboxOnly := collab.NotificationItem{ProjectID: "c", ProjectName: "新加入的项目", Kind: "task.assigned"}
	n.ws.notifPage.Items = []collab.NotificationItem{
		{ProjectID: "a", ProjectName: "项目甲旧名称", Kind: "task.assigned"},
		inboxOnly,
		{ProjectID: "c", ProjectName: "新加入的项目", Kind: "task.mentioned"},
		{Kind: "site.announcement"},
	}
	tt := ui.NewTester(func(c *ui.Context) {
		a.collabAlertSettings(c, theme.Light())
	}, 450, 1050)
	tt.Frame()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	assignedA := collab.NotificationItem{ProjectID: "a", Kind: "task.assigned"}
	assignedB := collab.NotificationItem{ProjectID: "b", Kind: "task.assigned"}
	mentionedB := collab.NotificationItem{ProjectID: "b", Kind: "task.mentioned"}
	site := collab.NotificationItem{Kind: "site.announcement"}
	want := func(item collab.NotificationItem, allowed bool) {
		t.Helper()
		if got := a.collabAlertAllowed(item); got != allowed {
			t.Fatalf("project %q kind %q: allowed = %v, want %v", item.ProjectID, item.Kind, got, allowed)
		}
	}

	want(assignedA, true)
	click("桌面提醒设置")
	if tt.HasText("项目甲旧名称") || len(tt.FindAll("新加入的项目")) != 1 {
		t.Fatal("project controls did not deduplicate the project list and inbox rows")
	}
	click("切换：新加入的项目")
	want(inboxOnly, false)
	click("项目甲")
	want(assignedA, false)
	want(assignedB, true)
	want(site, true)
	click("按类型")
	overviewShot(t, tt, "collab-notice-types")
	click("任务已指派给你")
	click("网站公告")
	want(assignedB, false)
	want(mentionedB, true)
	want(site, false)
	click("接收桌面提醒")
	want(mentionedB, false)
	if !tt.HasText("已关闭") {
		t.Fatal("closed switch did not update the settings heading")
	}
	click("接收桌面提醒")
	want(mentionedB, true)
	want(assignedA, false)
	want(assignedB, false)
	want(site, false)
	click("任务已指派给你")
	want(assignedB, true)
	want(assignedA, false)
	click("按项目")
	click("项目甲")
	want(assignedA, true)
}

func TestCollabAlertPrefsPersistByAccountAndInstance(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))
	t.Cleanup(LocalFlush)
	a := &App{}
	n := &a.collab.native
	n.connected = true

	const base = "https://collab.test/team/"
	n.session = collabAlertTestSession(base, "alice")
	mutedProject := collab.NotificationItem{ProjectID: "a", Kind: "task.assigned"}
	mutedKind := collab.NotificationItem{ProjectID: "b", Kind: "task.ready"}
	unmuted := collab.NotificationItem{ProjectID: "b", Kind: "task.assigned"}
	alice := a.collabLocalAlertPrefs()
	collabAlertToggleMute(&alice.MutedProjects, mutedProject.ProjectID)
	collabAlertToggleMute(&alice.MutedKinds, mutedKind.Kind)
	alice.save()
	n.session = collabAlertTestSession(base, "bob")
	bob := a.collabLocalAlertPrefs()
	bob.Disabled = true
	bob.save()
	LocalFlush()
	artPrefsMu.Lock()
	artPrefsData = nil
	artPrefsMu.Unlock()

	restarted := &App{}
	restarted.collab.native.connected = true
	for _, test := range []struct {
		name, base, user string
		project, kind    bool
		unmuted          bool
	}{
		{"original", "https://COLLAB.test:443/team", "alice", false, false, true},
		{"different-account", base, "bob", false, false, false},
		{"different-instance", "https://collab.test/sister/", "alice", true, true, true},
		{"original-again", base, "alice", false, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			restarted.collab.native.session = collabAlertTestSession(test.base, test.user)
			project := restarted.collabAlertAllowed(mutedProject)
			kind := restarted.collabAlertAllowed(mutedKind)
			other := restarted.collabAlertAllowed(unmuted)
			if project != test.project || kind != test.kind || other != test.unmuted {
				t.Fatalf("project, kind, unrelated = %v, %v, %v; want %v, %v, %v",
					project, kind, other, test.project, test.kind, test.unmuted)
			}
		})
	}
	restarted.collab.native.session = nil
	if restarted.collabAlertAllowed(unmuted) {
		t.Fatal("allowed an alert after sign-out")
	}
}

func collabAlertTestSession(base, user string) *collab.SessionState {
	return &collab.SessionState{Base: base, Session: collab.SessionView{UserID: user}}
}

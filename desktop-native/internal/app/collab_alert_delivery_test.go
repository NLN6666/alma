package app

import (
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

func collabAlertWindowsFixture(t *testing.T) *App {
	t.Helper()
	use, goos := hdnUseSystem, hdnGOOS
	windows, bottom, maxVisible := qwNtWindows, qwNtAtBottom, qwNtMaxVisible
	t.Cleanup(func() {
		qwNt = qwNtManager{}
		hdnUseSystem, hdnGOOS = use, goos
		qwNtWindows, qwNtAtBottom, qwNtMaxVisible = windows, bottom, maxVisible
	})
	qwNt = qwNtManager{}
	hdnUseSystem = func() bool { return false }
	hdnGOOS, qwNtAtBottom, qwNtMaxVisible = "windows", true, 1
	qwNtWindows = func(*App) bool { return false }

	a := New()
	a.settingsTree = map[string]any{"general": map[string]any{"notificationSound": false}}
	a.collab.host = a
	a.post = func(func()) {} // this test only follows the UI through navigation
	c, err := collab.NewClient("https://panel.invalid", collab.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c.Close() // navigating or logging out must never contact a real server
	n := &a.collab.native
	n.connected = true
	n.session = &collab.SessionState{Client: c, Base: c.Base(), Session: collab.SessionView{UserID: "fixture-user"}}
	n.ws.alertPrefs.key = collabAlertPrefPrefix + collabSessionKey(n.session.Base, n.session.Session.UserID)
	return a
}

func TestCollabAlertWindowsCardOpensNotice(t *testing.T) {
	a := collabAlertWindowsFixture(t)
	// Another window may already own the desktop notification panel.
	owner := New()
	owner.settingsTree = a.settingsTree
	owner.qwNtClaim()
	item := collab.NotificationItem{ID: "site:fixtures", Kind: "site.announcement", ProjectName: "网站公告", Title: "周五维护"}
	prefs := &a.collab.native.ws.alertPrefs
	prefs.MutedKinds = map[string]bool{"site.announcement": true}
	a.collabAlert(item)
	if qwNtTop() != nil {
		t.Fatal("muted notice appeared")
	}
	delete(prefs.MutedKinds, item.Kind)
	item.Read = true
	a.collabAlert(item)
	if qwNtTop() != nil {
		t.Fatal("read notice appeared")
	}
	item.Read = false
	a.collabAlert(item)
	// A repeated arrival must not pop again after the first card is clicked.
	a.collabAlert(item)
	it := qwNtTop()
	if it == nil {
		t.Fatal("unread announcement did not appear in the desktop panel")
	}
	w, h := qwNtWindowSize(mygo.Rectangle{Width: 1920, Height: 1040})
	tt := ui.NewTester(owner.qwNtPanelView, w, h)
	tt.Frame()
	tt.Advance(time.Second)
	overviewShot(t, tt, "collab-notice-card")
	r, ok := tt.Find(item.Title)
	if !ok {
		t.Fatalf("popup did not render the announcement: %v", tt.Texts())
	}
	tt.ClickAt(r.X+r.W/2, r.Y+r.H/2)
	tt.Advance(time.Second)
	if cur := a.collab.native.ws.current(); cur == nil || cur.Kind != routeAnnouncements || !a.collab.shown || owner.collab.shown {
		t.Fatal("click did not open collaboration announcements in the receiving window")
	}
	if qwNtTop() != nil {
		t.Fatal("the announcement was duplicated")
	}
	it.n.OnClick()
	if len(a.collab.native.ws.history) != 1 {
		t.Fatal("a late second click navigated again")
	}
}

func TestCollabAlertReadAndLogoutIgnoreStaleClicks(t *testing.T) {
	a := collabAlertWindowsFixture(t)
	hdnGOOS = "darwin" // exercise the Alma panel, not the Windows OS toast
	oldOnMain, oldNewWindow := qwNtOnMain, qwNtNewWindow
	t.Cleanup(func() { qwNtOnMain, qwNtNewWindow = oldOnMain, oldNewWindow })
	var openers []func()
	var windows int
	qwNtWindows = func(*App) bool { return true }
	qwNtOnMain = func(_ *App, fn func()) { openers = append(openers, fn) }
	qwNtNewWindow = func(mygo.WindowOptions) *mygo.Window { windows++; return nil }
	oldArea := qwNtWorkArea
	t.Cleanup(func() { qwNtWorkArea = oldArea })
	qwNtWorkArea = func() mygo.Rectangle { return mygo.Rectangle{Width: 1920, Height: 1040} }

	item := collab.NotificationItem{ID: "site:one", Kind: "site.announcement", Title: "旧公告"}
	a.collabAlert(item)
	top := qwNtTop()
	if top == nil {
		t.Fatal("no card before marking the notice read")
	}
	readClick := top.n.OnClick
	a.collabDismissAlert(item.ID)
	readClick()
	if a.collab.shown {
		t.Fatal("a delayed click opened a notice already marked read")
	}
	item.ID = "site:two"
	a.collabAlert(item)
	top = qwNtTop()
	if top == nil {
		t.Fatal("no card before logout")
	}
	logoutClick := top.n.OnClick
	a.qwNtNotify(qwNtNotification{Title: "A chat finished"})
	a.collabNativeLogout()
	for _, open := range openers {
		open()
	}
	if top := qwNtTop(); windows != 1 || top == nil || top.n.Title != "A chat finished" {
		t.Fatal("logout left a collaboration card or removed the unrelated chat popup")
	}
	n := &a.collab.native
	n.session = &collab.SessionState{Base: "https://panel.invalid/", Session: collab.SessionView{UserID: "another-user"}}
	n.ws.alertPrefs.key = collabAlertPrefPrefix + collabSessionKey(n.session.Base, n.session.Session.UserID)
	a.collabAlert(item)
	logoutClick()
	if a.collab.shown || n.ws.alerts[item.ID] == nil {
		t.Fatal("an old click navigated or dismissed the new session's notice with the same ID")
	}
	a.collabClearAlerts()
}

func TestCollabAlertSystemReadRemovesPopup(t *testing.T) {
	a := collabAlertWindowsFixture(t)
	show := collabPresentSystemAlert
	t.Cleanup(func() { collabPresentSystemAlert = show })
	qwNtWindows = func(*App) bool { return true }
	var click func()
	closed := 0
	collabPresentSystemAlert = func(_ *App, opts mygo.NotificationOptions, open, failed func()) func() {
		if opts.Title != "交付" || opts.Subtitle != "课程" || opts.Body != "任务已指派给你" || !opts.Silent {
			t.Fatalf("wrong system toast: %+v", opts)
		}
		click = open
		return func() { closed++ }
	}
	item := collab.NotificationItem{ID: "one", ProjectID: "p", Kind: "task.assigned", Title: "交付", ProjectName: "课程"}
	a.collabAlert(item)
	if click == nil || qwNtTop() != nil {
		t.Fatal("expected one OS toast, not an Alma overlay")
	}
	a.collabDismissAlert(item.ID)
	click()
	if closed != 1 || a.collab.shown {
		t.Fatal("read notice remained actionable")
	}
}

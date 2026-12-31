package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabNoticeCatchup(t *testing.T) {
	var mu sync.Mutex
	rows := []collab.NotificationItem{{ID: "old", CreatedAt: "2026-12-01T00:00:00Z"}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		mu.Lock()
		defer mu.Unlock()
		start := min((page-1)*2, len(rows))
		end := min(start+2, len(rows))
		_ = json.NewEncoder(w).Encode(collab.NotificationPage{Items: rows[start:end], HasMore: end < len(rows)})
	}))
	defer server.Close()
	client, err := collab.NewClient(server.URL, collab.ClientOptions{Transport: server.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	fetch := func(page int, cursor noticeCursor, active ...string) noticeBatch {
		t.Helper()
		pending := make(map[string]bool)
		for _, id := range active {
			pending[id] = true
		}
		batch, err := fetchNotices(t.Context(), client, page, cursor, pending)
		if err != nil {
			t.Fatal(err)
		}
		return batch
	}
	base := fetch(1, noticeCursor{})
	if len(base.fresh) != 0 || len(base.page.Items) != 1 {
		t.Fatal("historical rows must load silently")
	}
	mu.Lock()
	rows = append([]collab.NotificationItem{
		{ID: "read", CreatedAt: "2026-12-03T00:00:00Z", Read: true},
		{ID: "new", CreatedAt: "2026-12-03T00:00:00Z"},
		{ID: "another", CreatedAt: "2026-12-02T00:00:00Z"},
		{ID: "tie", CreatedAt: "2026-12-01T00:00:00Z"},
	}, rows...)
	mu.Unlock()
	second := fetch(2, base.cursor)
	var ids []string
	for _, item := range second.fresh {
		ids = append(ids, item.ID)
	}
	if !slices.Equal(ids, []string{"new", "another", "tie"}) || second.page.Items[0].ID != "another" {
		t.Fatalf("missed arrivals or displaced page two: %v %+v", ids, second.page)
	}
	if replay := fetch(1, second.cursor); len(replay.fresh) != 0 {
		t.Fatalf("replayed after reconnect: %+v", replay.fresh)
	}
	mu.Lock()
	rows = append([]collab.NotificationItem{
		{ID: "a", CreatedAt: "2026-12-04T00:00:00Z"},
		{ID: "b", CreatedAt: "2026-12-04T00:00:00Z"},
	}, rows...)
	mu.Unlock()
	newer := fetch(1, second.cursor)
	if refresh := fetch(1, newer.cursor, "tie"); !refresh.unread["tie"] || len(refresh.fresh) != 0 {
		t.Fatal("an older unread popup must survive a refresh past the arrival boundary")
	}
	mu.Lock()
	rows = rows[4:]
	mu.Unlock()
	if revoked := fetch(1, newer.cursor, "new"); len(revoked.fresh) != 0 || revoked.unread["new"] || !revoked.atEnd {
		t.Fatal("removing access must not resurrect an older alert")
	}
}

func TestCollabNoticeHiddenSyncAndRead(t *testing.T) {
	manager, use, platform, windows, chime, speak := qwNt, hdnUseSystem, hdnGOOS, qwNtWindows, qwNtChime, qwNtSpeak
	qwNt, hdnGOOS = qwNtManager{}, "windows"
	hdnUseSystem, qwNtWindows = func() bool { return false }, func(*App) bool { return false }
	qwNtChime, qwNtSpeak = func() {}, func(*App, string) {}
	t.Cleanup(func() {
		qwNt, hdnUseSystem, hdnGOOS, qwNtWindows, qwNtChime, qwNtSpeak = manager, use, platform, windows, chime, speak
	})
	panel := newP902MockServer(t)
	wake := make(chan string, 4)
	marked := make(chan string, 2)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/notifications/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			for {
				select {
				case <-r.Context().Done():
					return
				case event := <-wake:
					fmt.Fprintf(w, "event: %s\ndata: {}\n\n", event)
					w.(http.Flusher).Flush()
				}
			}
		case "/api/cmd":
			var cmd struct {
				Type    string
				Payload struct{ ProjectID, NotificationID string }
			}
			if json.NewDecoder(r.Body).Decode(&cmd) != nil || cmd.Type != "notification.mark_read" || cmd.Payload.ProjectID != panel.projID {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			panel.mu.Lock()
			panel.notifs = slices.Clone(panel.notifs)
			for i := range panel.notifs {
				if panel.notifs[i].ID == cmd.Payload.NotificationID {
					panel.notifs[i].Read = true
				}
			}
			panel.mu.Unlock()
			marked <- cmd.Payload.NotificationID
			w.WriteHeader(http.StatusNoContent)
		default:
			panel.serve(w, r)
		}
	}))
	t.Cleanup(server.Close)
	a, tt, wait := newP9Harness(t)
	n := &a.collab.native
	n.clientOpts = collab.ClientOptions{Transport: server.Client().Transport}
	n.panelInput = server.URL
	a.collabNativeConnect()
	if !wait(func() bool { return n.connected }) {
		t.Fatal("connection failed")
	}
	n.userName, n.password = "alice", "pw"
	a.collabNativeLoginPassword()
	if !wait(func() bool { return n.ws.notifLoaded && n.ws.notifPage.Unread == 25 }) {
		t.Fatalf("missing baseline: %s", n.ws.notifErr)
	}
	a.collab.hide()
	panel.mu.Lock()
	panel.notifs = slices.Clone(panel.notifs)
	panel.notifs[2].Read = true
	panel.mu.Unlock()
	wake <- "notifications.changed"
	if !wait(func() bool { return n.ws.notifPage.Unread == 24 }) || a.collab.shown {
		t.Fatal("remote read did not update the hidden panel")
	}
	sidebar := ui.NewTester(func(c *ui.Context) { a.collabSidebar(c, theme.Light()) }, 215, 52)
	sidebar.Frame()
	overviewShot(t, sidebar, "collab-notice-sidebar")
	if err := sidebar.Click("通知 (24)"); err != nil {
		t.Fatal(err)
	}
	if !wait(func() bool { return a.collab.shown && n.ws.current().Kind == routeNotifications }) {
		t.Fatal("badge did not open the notification center")
	}
	tt.Frame()
	overviewShot(t, tt, "collab-notice-center")
	if err := tt.Click("查看对象"); err != nil {
		t.Fatal(err)
	}
	if !wait(func() bool { return n.ws.current().TaskID == panel.taskID && n.ws.notifPage.Unread == 23 }) {
		t.Fatalf("target or read state not updated: %+v %s", n.ws.current(), n.ws.cmdErr)
	}
	if len(marked) != 1 || <-marked != "n1" {
		t.Fatal("expected a single mark_read for the opened row")
	}
	if qwNtTop() != nil {
		t.Fatal("login or read-only changes replayed historical alerts")
	}
	a.collab.hide()
	panel.mu.Lock()
	panel.notifs = append([]collab.NotificationItem{{
		ID: "latest", ProjectID: panel.projID, ProjectName: "课程项目", Kind: "project.announcement",
		Title: "新公告", CreatedAt: "2026-12-31T11:00:00Z",
	}}, panel.notifs...)
	panel.mu.Unlock()
	wake <- "notifications.changed"
	wake <- "notifications.changed"
	if !wait(func() bool { return qwNtTop() != nil && n.ws.notifPage.Unread == 24 }) || a.collab.shown {
		t.Fatal("new arrival did not notify in the background")
	}
	card := qwNtTop()
	if card.n.OnClick == nil || len(qwNt.queue) != 0 {
		t.Fatal("missing activation or duplicate alert")
	}
	card.n.OnClick()
	if !wait(func() bool { return a.collab.shown && n.ws.current().Tab == "overview" && n.ws.notifPage.Unread == 23 }) {
		t.Fatal("announcement click did not navigate and mark it read")
	}
	if len(marked) != 1 || <-marked != "latest" {
		t.Fatal("announcement click marked the wrong row")
	}
	wake <- "session.expired"
	if !wait(func() bool { return n.session == nil }) || n.ws.notifLoaded || n.ws.notifPage.Unread != 0 {
		t.Fatal("expired account retained inbox data")
	}
	sidebar.Frame()
	if _, ok := sidebar.Find("通知 (23)"); ok {
		t.Fatal("expired account retained badge")
	}
}

func TestCollabNoticeAnnouncementTarget(t *testing.T) {
	rows := []collab.ProjectAnnouncementView{{Title: "Same"}, {Title: "Other"}, {Title: "Same"}}
	if collabAnnouncementIndex(rows, "Other") != 1 || collabAnnouncementIndex(rows, "Same") != -1 || collabAnnouncementIndex(rows, "Removed") != -1 {
		t.Fatal("only an unambiguous announcement may be targeted")
	}
}

func TestCollabNoticeRestartCatchup(t *testing.T) {
	panel := newP902MockServer(t)
	prefs := filepath.Join(t.TempDir(), "prefs.json")
	show, windows, platform := collabPresentSystemAlert, qwNtWindows, hdnGOOS
	t.Cleanup(func() {
		collabPresentSystemAlert, qwNtWindows, hdnGOOS = show, windows, platform
	})
	qwNtWindows, hdnGOOS = func(*App) bool { return true }, "windows"
	var shown []string
	collabPresentSystemAlert = func(_ *App, opts mygo.NotificationOptions, click, failed func()) func() {
		shown = append(shown, opts.Title)
		return func() {}
	}
	var site collab.SiteAnnouncementList
	var mu sync.Mutex
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/announcements" {
			mu.Lock()
			defer mu.Unlock()
			_ = json.NewEncoder(w).Encode(site)
			return
		}
		panel.serve(w, r)
	}))
	t.Cleanup(server.Close)
	login := func(user string, want ...string) {
		t.Helper()
		a, _, wait := newP9Harness(t)
		t.Setenv("ALMA_NATIVE_PREFS", prefs)
		state, err := collab.LoginPassword(t.Context(), server.URL, "", "alice", "pw", collab.ClientOptions{Transport: server.Client().Transport})
		if err != nil {
			t.Fatal(err)
		}
		state.Session.UserID = user
		a.collab.host, a.collab.native.connected = a, true
		a.collabNativeCommitSession(state, "")
		ws := &a.collab.native.ws
		if !wait(func() bool { return ws.notifLoaded && ws.siteAnnLoaded }) {
			t.Fatalf("login failed: %s %s", ws.notifErr, ws.siteAnnErr)
		}
		slices.Sort(shown)
		if !slices.Equal(shown, want) {
			t.Fatalf("after restart for %s: got %v, want %v", user, shown, want)
		}
		shown = nil
		a.collab.close()
		LocalFlush()
		artPrefsMu.Lock()
		artPrefsData = nil
		artPrefsMu.Unlock()
	}
	login(panel.userID)
	panel.mu.Lock()
	panel.notifs = append([]collab.NotificationItem{
		{ID: "new", Kind: "task.ready", ProjectID: panel.projID, Title: "A task", CreatedAt: "2026-12-31T01:00:00Z"},
		{ID: "already-read", Kind: "task.ready", ProjectID: panel.projID, Title: "Ignored", CreatedAt: "2026-12-31T00:00:00Z", Read: true},
	}, panel.notifs...)
	panel.mu.Unlock()
	mu.Lock()
	id := "news"
	site = collab.SiteAnnouncementList{Unread: &id, Items: []collab.SiteAnnouncementView{{ID: id, Title: "Site news"}}}
	mu.Unlock()
	login("another-user")
	login(panel.userID, "A task", "Site news")
	login(panel.userID)
}

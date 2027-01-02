package app

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/delivery"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// The SSE stream carries invalidations, not notifications. Keep the arrival
// cursor independent of the page the user is reading.
type collabNoticeState struct {
	cursor      noticeCursor
	key         string
	siteIDs     []string
	cancel      context.CancelFunc
	queued      bool
	retry       *time.Timer
	siteRequest uint64
}

func (s *collabNoticeState) stop() {
	if s.cancel != nil {
		s.cancel()
	}
	if s.retry != nil {
		s.retry.Stop()
	}
	*s = collabNoticeState{}
}

// Several notifications can share a transaction timestamp. Remember all IDs
// at that boundary, not just the one that sorted first by UUID.
type noticeCursor struct {
	at  time.Time
	ids map[string]bool
}

// Only the high-water mark and IDs are device-local. No credentials, titles,
// project data or read flags survive logout. Restore after authenticated login.
type noticeCheckpoint struct {
	At      time.Time       `json:"at"`
	IDs     map[string]bool `json:"ids"`
	SiteIDs []string        `json:"siteIDs"`
}

func (s *collabNoticeState) restore(session *collab.SessionState) {
	if webBuild || session.Base == "" || session.Session.UserID == "" {
		return
	}
	s.key = "collab.notice-cursor." + collabSessionKey(session.Base, session.Session.UserID)
	var saved noticeCheckpoint
	if artPrefGet(s.key, &saved) {
		s.cursor = noticeCursor{at: saved.At, ids: saved.IDs}
		s.siteIDs = saved.SiteIDs
	}
}

func (s *collabNoticeState) save() {
	if s.key != "" {
		artPrefSet(s.key, noticeCheckpoint{At: s.cursor.at, IDs: s.cursor.ids, SiteIDs: s.siteIDs})
	}
}

func (s *collabNoticeState) advance(next noticeCursor) {
	if s.cursor.ids == nil || !s.cursor.at.Equal(next.at) || !maps.Equal(s.cursor.ids, next.ids) {
		s.cursor = next
		s.save()
	}
}

type noticeBatch struct {
	page   collab.NotificationPage
	cursor noticeCursor
	fresh  []collab.NotificationItem
	unread map[string]bool
	atEnd  bool
}

func fetchNotices(ctx context.Context, client *collab.Client, page int, prev noticeCursor, pending map[string]bool) (noticeBatch, error) {
	var batch noticeBatch
	batch.cursor.at = prev.at
	batch.cursor.ids = make(map[string]bool)
	batch.unread = make(map[string]bool)
	scanArrivals := true
	for i := 1; ; i++ {
		data, err := client.Notifications(ctx, i)
		if err != nil {
			return noticeBatch{}, err
		}
		if i == page {
			batch.page = data
		}
		batch.atEnd = !data.HasMore
		before := len(batch.unread)
		for _, item := range data.Items {
			if _, duplicate := batch.unread[item.ID]; duplicate {
				continue
			}
			batch.unread[item.ID] = !item.Read
			delete(pending, item.ID)
			if !scanArrivals {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, item.CreatedAt)
			if err != nil || at.Before(prev.at) {
				scanArrivals = false
				continue
			}
			if at.After(batch.cursor.at) {
				batch.cursor.at = at
				clear(batch.cursor.ids)
			}
			if at.Equal(batch.cursor.at) {
				batch.cursor.ids[item.ID] = true
			}
			if prev.ids != nil && !prev.ids[item.ID] && !item.Read {
				batch.fresh = append(batch.fresh, item)
			}
			// On first login only collect ties at the head. Historical unread
			// rows belong in the badge, never in a replay of desktop alerts.
			if prev.ids == nil && at.Before(batch.cursor.at) {
				scanArrivals = false
			}
		}
		// Older pages can still hold live popups from an earlier catch-up.
		// Absence only proves revocation after reaching the end of the inbox.
		if batch.atEnd || len(batch.unread) == before || (!scanArrivals && len(pending) == 0) {
			if page > i {
				batch.page, err = client.Notifications(ctx, page)
				if err != nil {
					return noticeBatch{}, err
				}
			}
			break
		}
	}
	if batch.cursor.at.Equal(prev.at) {
		for id := range prev.ids {
			batch.cursor.ids[id] = true
		}
	}
	return batch, nil
}

func (a *App) collabRefreshNotices() {
	page := 1
	if cur := a.collab.native.ws.current(); cur != nil && cur.Kind == routeNotifications {
		page = max(1, cur.Page)
	}
	a.collabLoadNotifications(page)
}

func (a *App) collabRetryNotices() {
	n := &a.collab.native
	s := &n.ws.notices
	if s.retry != nil || n.session == nil {
		return
	}
	gen := n.gen
	s.retry = time.AfterFunc(30*time.Second, func() {
		a.update(func() {
			if n.gen != gen || n.session == nil {
				return
			}
			s.retry = nil
			if n.ws.notifOffline || n.ws.notifErr != "" || n.ws.siteAnnErr != "" {
				a.collabRefreshNotices()
				a.collabLoadSiteAnnouncements()
				if n.ws.notifOffline {
					a.collabRetryNotices()
				}
			}
		})
	})
}

func (a *App) collabLoadNotifications(page int) {
	n := &a.collab.native
	ws := &n.ws
	s := &ws.notices
	if n.session == nil || n.session.Session.MustChangePassword {
		return
	}
	if s.cancel != nil {
		s.queued = true
		return
	}
	gen, client, prev := n.gen, n.session.Client, s.cursor
	pending := make(map[string]bool, len(ws.alerts))
	for id, alert := range ws.alerts {
		if alert.item.Kind != "site.announcement" {
			pending[id] = true
		}
	}
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 15*time.Second)
	s.cancel = cancel
	go func() {
		defer cancel()
		batch, err := fetchNotices(ctx, client, page, prev, pending)
		a.update(func() {
			if n.gen != gen || n.session == nil || n.session.Client != client || s.cancel == nil {
				return
			}
			s.cancel = nil
			queued := s.queued
			s.queued = false
			if collab.IsUnauthorized(err) {
				a.collabNativeRevoked()
				return
			}
			// A newer wakeup may revoke access or mark a row read. Never
			// surface an obsolete result, but retain the silent login baseline.
			if queued {
				if prev.ids == nil && err == nil {
					s.advance(batch.cursor)
				}
				a.collabRefreshNotices()
				return
			}
			if err != nil {
				ws.notifErr = err.Error()
				a.collabRetryNotices()
				return
			}
			ws.notifPage, ws.notifLoaded, ws.notifErr = batch.page, true, ""
			s.advance(batch.cursor)
			for id, alert := range ws.alerts {
				unread, found := batch.unread[id]
				if alert.item.Kind != "site.announcement" && !unread && (found || batch.atEnd) {
					a.collabDismissAlert(id)
				}
			}
			for _, item := range slices.Backward(batch.fresh) {
				a.collabAlert(item)
			}
		})
	}()
}

func (a *App) collabRevokeNotices(project string) {
	ws := &a.collab.native.ws
	for i := range ws.history {
		if ws.history[i].ProjectID == project {
			ws.history[i].noticeTitle = ""
			ws.history[i].noticeKind = ""
		}
	}
	for id, alert := range ws.alerts {
		if alert.item.ProjectID == project {
			a.collabDismissAlert(id)
		}
	}
	ws.notifPage.Items = slices.DeleteFunc(ws.notifPage.Items, func(it collab.NotificationItem) bool {
		return it.ProjectID == project
	})
	ws.notifLoaded = false
	a.collabRefreshNotices()
}

func (a *App) collabSyncSiteAlert(data collab.SiteAnnouncementList) {
	ws := &a.collab.native.ws
	s := &ws.notices
	previous := s.siteIDs
	ids := make([]string, len(data.Items))
	for i, item := range data.Items {
		ids[i] = item.ID
	}
	if previous == nil || !slices.Equal(previous, ids) {
		s.siteIDs = ids
		s.save()
	}
	if previous == nil {
		return
	}
	if old := ws.siteAnn.Unread; old != nil {
		if data.Unread != nil && *old == *data.Unread {
			return
		}
		a.collabDismissAlert("site:" + *old)
	}
	if data.Unread == nil || slices.Contains(previous, *data.Unread) {
		return
	}
	for _, it := range data.Items {
		if it.ID == *data.Unread {
			a.collabAlert(collab.NotificationItem{ID: "site:" + it.ID, ProjectName: "网站公告", Kind: "site.announcement", Title: it.Title, CreatedAt: it.CreatedAt})
			return
		}
	}
}

func (a *App) collabOpenNotice(item collab.NotificationItem) {
	n := &a.collab.native
	if !a.collabShowInboxTarget() {
		return
	}
	if item.Kind == "site.announcement" && item.ProjectID == "" {
		id := strings.TrimPrefix(item.ID, "site:")
		a.collabNavTo(collabNavEntry{Kind: routeAnnouncements, noticeKind: item.Kind, noticeTitle: id})
		if unread := n.ws.siteAnn.Unread; unread != nil && *unread == id {
			a.collabAckSiteAnnouncement(id)
		}
		return
	}
	entry := collabNavEntry{Kind: routeProject, ProjectID: item.ProjectID, Tab: "overview", noticeKind: item.Kind}
	if item.NodeID != nil && *item.NodeID != "" {
		entry.Tab, entry.TaskID = "tasks", *item.NodeID
	} else if strings.HasPrefix(item.Kind, "project.announcement") {
		entry.noticeTitle = item.Title
		n.ws.projAnn = nil
	}
	if !item.Read {
		a.collabMarkNotificationRead(item.ProjectID, item.ID)
	}
	a.collabNavTo(entry)
}

func (a *App) collabShowInboxTarget() bool {
	if !a.collab.hasActiveSession() {
		return false
	}
	a.collab.shown = true
	if a.collab.links.flow != nil || a.collab.native.ws.canvas.editor != nil {
		// Do not cancel a review or discard a graph draft from a toast click.
		a.collab.status = "请先结束当前操作，再从通知中心打开这条通知。"
		return false
	}
	return true
}

// The notification contract supplies the title but no announcement ID.
func collabAnnouncementIndex(items []collab.ProjectAnnouncementView, title string) int {
	match := -1
	for i, it := range items {
		if it.Title == title {
			if match >= 0 {
				return -1
			}
			match = i
		}
	}
	return match
}

func (a *App) collabSidebar(c *ui.Context, p *theme.Palette) {
	ws := &a.collab.native.ws
	ui.Row(c.Key("collab-entry")).FillWidth().AlignItems(ui.Center).Children(func() {
		if sButton(c.Key("collab"), p, btnGhost, "项目协作", false).Clicked() {
			a.collab.shown = true
			a.deliveryNoteForeground(true, delivery.LeaveReasonNone)
		}
		if !a.collab.hasActiveSession() || !ws.notifLoaded {
			return
		}
		ui.Box(c).Grow(1)
		label := fmt.Sprintf("通知 (%d)", ws.notifPage.Unread)
		if mgBtn(c.Key("collab-notices"), p, btnOpt{V: btnGhost, Sm: true, Label: label, Icon: cpIcBell}).Clicked() && a.collabShowInboxTarget() {
			if cur := ws.current(); cur == nil || cur.Kind != routeNotifications {
				a.collabNavTo(collabNavEntry{Kind: routeNotifications})
			}
		}
	})
}

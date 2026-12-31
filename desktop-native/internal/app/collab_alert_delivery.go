package app

import (
	"context"

	"github.com/egoist/mygo"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

type collabAlertDelivery struct {
	item  collab.NotificationItem
	close func()
}

// collabAlert is called on the UI thread, for newly observed unread notices.
// The inbox owns unread state; closing a popup alone does not change it.
func (a *App) collabAlert(item collab.NotificationItem) {
	if item.ID == "" || !a.collabAlertAllowed(item) {
		return
	}
	n := &a.collab.native
	ws := &n.ws
	id := item.ID
	if ws.alerts[id] != nil {
		return
	}
	delivery := &collabAlertDelivery{item: item}
	if ws.alerts == nil {
		ws.alerts = make(map[string]*collabAlertDelivery)
	}
	ws.alerts[id] = delivery
	gen, session := n.gen, n.session
	active := func() bool {
		return n.gen == gen && n.session == session && ws.alerts[id] == delivery && a.collab.hasActiveSession()
	}
	note := qwNtNotification{
		Title:    item.Title,
		Subtitle: item.ProjectName,
		Message:  collabNotifLabel(item),
		CTA:      "查看通知",
		OnClick: func() {
			if !active() {
				return
			}
			a.collabDismissAlert(id)
			a.collabOpenNotice(delivery.item)
			if w := a.win; w != nil && !w.IsDestroyed() {
				w.Show()
				w.Focus()
			}
		},
		OnDismiss: func() {
			if ws.alerts[id] == delivery {
				delete(ws.alerts, id)
			}
		},
	}
	// MyGo's Windows tray backend always supports notifications. Avoid a
	// synchronous main-loop round trip on every arrival there.
	if qwNtWindows(a) && (hdnGOOS == "windows" || (hdnUseSystem() || a.hdnSystemChosen()) && mygo.NotificationsSupported()) {
		delivery.close = a.collabShowSystemAlert(note, func() {
			if !active() {
				note.OnDismiss()
				return
			}
			// Like other Alma notifications, fall back to the panel if
			// the selected macOS backend refuses delivery.
			if a.hdnSystemChosen() && a.collabAlertAllowed(delivery.item) {
				delivery.close = a.collabShowPanelAlert(note)
			} else {
				note.OnDismiss()
			}
		})
		return
	}
	delivery.close = a.collabShowPanelAlert(note)
}

func (a *App) collabShowPanelAlert(note qwNtNotification) func() {
	// The notification panel owner can be another Alma window; the click opens
	// the collaboration session in the window that received the notice.
	owner := qwNt.owner
	if owner == nil {
		owner = a
	}
	note.cardOnly = true
	if cardID := owner.qwNtNotify(note); cardID != "" {
		return func() { owner.qwNtDismissID(cardID) }
	}
	note.OnDismiss()
	return nil
}

// Use a cancellable, individually removable system notification when Alma
// uses the desktop daemon/Notification Center. The system owns DND and plays
// any sound itself; an Alma chime would still ring when it hides the popup.
func (a *App) collabShowSystemAlert(note qwNtNotification, failed func()) func() {
	opts := hdnOptions(note, hdnSpec{Group: "collab"}, hdnGOOS)
	if hdnGOOS == "linux" && note.Subtitle != "" {
		opts.Body = note.Subtitle + " · " + opts.Body
	}
	opts.Silent = !a.d1NotificationSoundEnabled()
	return collabPresentSystemAlert(a, opts, note.OnClick, failed)
}

var collabPresentSystemAlert = func(a *App, opts mygo.NotificationOptions, click, failed func()) func() {
	sys := mygo.NewNotification(opts)
	open := func() { a.update(click) }
	sys.OnClick(open)
	sys.OnAction(func(id string) {
		if id == hdnCTAAction {
			open()
		}
	})
	ctx, cancel := context.WithCancel(a.collabNativeCtx())
	go func() {
		if err := sys.ShowContext(ctx); err != nil && ctx.Err() == nil {
			cancel()
			a.update(failed)
		}
	}()
	return func() {
		cancel()
		sys.Close()
	}
}

func (a *App) collabDismissAlert(id string) {
	alerts := a.collab.native.ws.alerts
	if delivery := alerts[id]; delivery != nil {
		delete(alerts, id)
		delivery.close()
	}
}

func (a *App) collabClearAlerts() {
	ws := &a.collab.native.ws
	alerts := ws.alerts
	ws.alerts = nil
	for _, delivery := range alerts {
		delivery.close()
	}
}

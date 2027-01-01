package app

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/i18n"
)

// A binding is opt-in per project, never inherited from a bot lease or a
// personal remote-access pairing. Only the profile survives process exit.
type centerBinding struct {
	Scope, Profile, Name, AlmaID, Device string
	Discoverable, Paused                 bool
}

type centerState struct {
	project, name, status, selected      string
	bound, connected, busy, discoverable bool
	view                                 centerView
	messages                             []centerMessage
	ui                                   centerUI
	drafts                               map[centerSeat]*centerDraft
	receipts                             map[centerSeat]*centerReceipts
	resources                            centerResources
	migration                            centerMigrationDraft
	pending                              *centerCommand
	binding                              centerBinding
	ctx                                  context.Context
	cancel                               context.CancelFunc
	timer                                *time.Timer
	liveCancel                           context.CancelFunc
	nextPulse                            time.Time
	liveAt                               time.Time
	registrationID                       string
	refresh                              bool
	background                           bool
	queued                               *centerQueuedAction
}

func centerKey(st *collab.SessionState, project string) string {
	return "alma.center.v1." + linkDigest(st.Base, st.Session.UserID, project)
}

func (a *App) centerFor(project string) *centerState {
	c := &a.collab
	st := c.native.session
	if webBuild || st == nil || st.Session.MustChangePassword || c.native.ws.preview.client != nil || !validLinkID.MatchString(project) {
		return nil
	}
	if s := c.centers[project]; s != nil {
		return s
	}
	for _, p := range c.native.projects {
		if p.ProjectID == project && p.ArchivedAt == nil {
			return a.newCenter(project)
		}
	}
	return nil
}

func (a *App) newCenter(project string) *centerState {
	c := &a.collab
	if c.centers == nil {
		c.centers = make(map[string]*centerState)
	}
	ctx, cancel := context.WithCancel(a.collabNativeCtx())
	s := &centerState{ctx: ctx, cancel: cancel, project: project}
	c.centers[project] = s
	return s
}

func (s *centerState) disconnect() {
	s.resources.reset()
	s.nextPulse, s.liveAt = time.Time{}, time.Time{}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	if s.liveCancel != nil {
		s.liveCancel()
		s.liveCancel = nil
	}
	s.connected, s.refresh = false, false
	s.receipts = nil
	s.drafts = nil
	s.migration = centerMigrationDraft{}
	s.view, s.messages, s.selected, s.ui = centerView{}, nil, "", centerUI{}
}

func (s *centerState) stop() {
	if s.cancel != nil {
		s.cancel()
	}
	s.disconnect()
	s.pending, s.queued, s.binding = nil, nil, centerBinding{}
}

func (c *collabState) stopCenters() {
	for _, s := range c.centers {
		s.stop()
	}
	c.centers = nil
}

func (a *App) restoreCenters(rows []collab.ProjectSummary) {
	c := &a.collab
	st := c.native.session
	if webBuild || st == nil || st.Session.MustChangePassword {
		return
	}
	visible := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.ArchivedAt != nil {
			continue
		}
		project := row.ProjectID
		visible[project] = true
		if c.centers[project] != nil {
			continue
		}
		key := centerKey(st, project)
		sealed, ok := cvLocalGet(key)
		if !ok {
			continue
		}
		s := a.newCenter(project)
		s.busy = true
		go func() {
			plain, err := clusterVault.unseal(sealed)
			var b centerBinding
			valid := err == nil && json.Unmarshal([]byte(plain), &b) == nil && b.Scope == key && validLinkID.MatchString(b.Profile)
			a.update(func() {
				if c.centers[project] != s || st != c.native.session {
					return
				}
				s.busy = false
				if !valid {
					s.status = i18n.T("center.vault", "Cannot open the secure device profile.")
					return
				}
				s.bound, s.binding, s.name, s.discoverable = true, b, b.Name, b.Discoverable
				if b.Paused {
					s.status = i18n.T("center.offline", "Disconnected. Reconnect to check status.")
					return
				}
				a.centerDo(s, s.registration())
			})
		}()
	}
	for id, s := range c.centers {
		if !visible[id] {
			s.stop()
			delete(c.centers, id)
		}
	}
}

func (s *centerState) registration() centerCommand {
	return centerCommand{Op: "register", Name: s.binding.Name, Discoverable: s.binding.Discoverable}
}

func (s *centerState) save(b centerBinding) bool {
	if s.binding == b {
		return true
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return false
	}
	sealed, err := clusterVault.seal(string(raw))
	if err != nil {
		s.status = i18n.T("center.vault", "Cannot open the secure device profile.")
		return false
	}
	cvLocalSet(b.Scope, sealed)
	s.binding, s.bound = b, true
	return true
}

func (s *centerState) cursor(t centerTeam) int64 {
	if len(s.messages) == 0 {
		return t.Start
	}
	return s.messages[len(s.messages)-1].Seq
}

func (a *App) centerDo(s *centerState, q centerCommand) {
	a.centerRequest(s, q, q.Op == "pulse" || q.Op == "read")
}

// Serialize requests per seat. A foreground action accepted while a passive
// exchange is on the wire runs once, with its original authority and intent.
func (a *App) centerRequest(s *centerState, q centerCommand, background bool) {
	st := a.collab.native.session
	if s == nil || st == nil || st.Session.MustChangePassword || a.collab.centers[s.project] != s {
		return
	}
	if s.busy {
		if q.Op == "pulse" {
			s.refresh = true
		} else if !background && !s.foregroundBusy() {
			s.queueAction(q)
		}
		return
	}
	switch q.Op {
	case "scanMigration", "migrate", "proveMigration", "confirmMigration", "announceMigration", "finishMigration":
		a.centerMigrate(s, q)
		return
	case "logoutAll":
		s.busy = true
		client := st.Client
		go func() {
			ctx, cancel := context.WithTimeout(s.ctx, 9*time.Second)
			defer cancel()
			err := client.LogoutAll(ctx)
			a.update(func() {
				if a.collab.centers[s.project] != s || st != a.collab.native.session {
					return
				}
				s.busy = false
				if err != nil && !collab.IsUnauthorized(err) {
					s.status = i18n.T("center.failed", "Center unavailable. Status unknown.")
					return
				}
				a.collabNativeRevoked()
				if err == nil {
					a.collab.native.errText = ""
					a.collab.native.status = i18n.T("center.signedOut", "Signed out on all devices.")
				}
			})
		}()
		return
	case "close":
		s.resources.reset()
		s.selected, s.messages, s.view.More = "", nil, false
		return
	case "select":
		t, ok := s.view.team(q.Team)
		if !ok {
			return
		}
		s.resources.reset()
		s.selected, s.messages, s.view.More = t.ID, nil, false
		q = centerCommand{Op: "sync", Team: t.ID, After: t.Start}
	case "retry":
		if s.pending == nil {
			return
		}
		q = *s.pending
		if q.Op == "finishMigration" || q.Op == "confirmMigration" {
			if _, ok := s.view.migrationByID(q.Invite); ok && s.connected {
				s.pending = nil
				a.centerMigrate(s, q)
				return
			}
			// Resolve a lost commit using the server's current membership, not
			// by uploading an old transcript after the offer disappeared.
			if s.connected {
				s.pending = nil
			}
			q = centerCommand{Op: "pulse"}
		}
	case "unbind":
		if s.view.Device == "" {
			cvLocalDel(centerKey(st, s.project))
			s.stop()
			delete(a.collab.centers, s.project)
			return
		}
		q = centerCommand{Op: "revoke", Target: s.view.Device}
	}
	if q.Op == "register" {
		b := s.binding
		if b.Profile == "" {
			b = centerBinding{Profile: qwPaUUID(), Scope: centerKey(st, s.project)}
		}
		if s.registrationID == "" || q.Name != b.Name || q.Discoverable != b.Discoverable {
			s.registrationID = qwPaUUID()
		}
		q.ClientMessageID = s.registrationID
		b.Name, b.Discoverable, b.Paused = q.Name, q.Discoverable, false
		if !s.save(b) {
			return
		}
		s.name, s.discoverable = b.Name, b.Discoverable
	} else if s.view.Presence == "" {
		return
	}
	q.User, q.Profile, q.Device, q.Presence = st.Session.UserID, s.binding.Profile, s.view.Device, s.view.Presence
	if q.Team != "" && q.Op != "accept" && q.Op != "decline" {
		t, ok := s.view.team(q.Team)
		if !ok || q.Generation != "" && q.Generation != t.Generation {
			return
		}
		q.Generation = t.Generation
		if q.scopesRevision() {
			if !s.view.Resources {
				s.status = centerUpgrade()
				return
			}
			if q.Revision == nil {
				q.Revision = &t.Revision
			}
		}
	}
	if q.Op == "sync" && q.Team != s.selected {
		return
	}
	switch q.Op {
	case "register", "invite", "send", "create":
		if q.ClientMessageID == "" {
			q.ClientMessageID = qwPaUUID()
		}
	}
	if s.pending != nil && q.Op != "pulse" && q.Op != "sync" && q.Op != "delivered" && q.Op != "register" && !q.endsSession() && q != *s.pending {
		return
	}
	s.background = background
	a.centerDispatch(s, st, q)
}

func (a *App) centerDispatch(s *centerState, st *collab.SessionState, q centerCommand) {
	if q.Op == "offline" {
		// User intent outlives this request, including a stale lease or logout.
		s.disconnect()
		b := s.binding
		b.Paused = true
		if !s.save(b) {
			cvLocalDel(b.Scope)
		}
	}
	if q.Op == "pulse" {
		s.refresh = false
		if !s.liveAt.IsZero() {
			s.liveAt = time.Time{}
			a.centerSchedule(s)
		}
	}
	s.busy = true
	client := st.Client
	go func() {
		var v centerView
		var err error
		if q.Guard != nil {
			guardCtx, stop := context.WithTimeout(s.ctx, 40*time.Second)
			err = (*q.Guard)(guardCtx)
			stop()
		}
		stale := err != nil
		if !stale {
			exchangeCtx, stop := context.WithTimeout(s.ctx, 9*time.Second)
			v, err = centerExchange(exchangeCtx, client, s.project, q)
			stop()
		}
		a.update(func() {
			if a.collab.centers[s.project] != s || st != a.collab.native.session || s.ctx.Err() != nil {
				return
			}
			s.busy, s.background = false, false
			if q.Op == "offline" {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
				} else if s.binding.Paused {
					s.status = i18n.T("center.offline", "Disconnected. Reconnect to check status.")
				}
				return
			}
			if err != nil {
				if stale {
					if s.pending != nil && *s.pending == q {
						s.pending = nil
					}
					s.status = centerUnavailable()
					a.centerSchedule(s)
					a.centerRunQueued(s)
					return
				}
				a.centerFailure(s, q, err)
				a.centerRunQueued(s)
				return
			}
			a.centerApply(s, q, v)
		})
	}()
}

func (a *App) centerSchedule(s *centerState) {
	if s.timer != nil {
		s.timer.Stop()
	}
	if s.nextPulse.IsZero() {
		s.nextPulse = time.Now().Add(15 * time.Second)
	}
	deadline := s.nextPulse
	if !s.liveAt.IsZero() && s.liveAt.Before(deadline) {
		deadline = s.liveAt
	}
	var timer *time.Timer
	timer = time.AfterFunc(max(time.Millisecond, time.Until(deadline)), func() {
		a.updateIf(func() bool {
			if a.collab.centers[s.project] != s || s.ctx.Err() != nil || s.timer != timer {
				return false
			}
			s.liveAt = time.Time{}
			if !deadline.Before(s.nextPulse) {
				s.nextPulse = time.Time{}
			}
			if s.busy {
				s.refresh = true
				a.centerSchedule(s)
				return false
			}
			if s.view.Presence == "" {
				a.centerDo(s, s.registration())
				return true
			}
			a.centerDo(s, centerCommand{Op: "pulse"})
			return false
		})
	})
	s.timer = timer
}

func (a *App) centerFailure(s *centerState, q centerCommand, err error) {
	s.resources.reset()
	if collab.IsUnauthorized(err) {
		a.collabNativeRevoked()
		return
	}
	var api *collab.APIError
	if errors.As(err, &api) && api.Status >= 400 && api.Status < 500 && api.Status != 429 && api.Status != 408 {
		if api.Code == "CENTER_PRESENCE_STALE" {
			s.registrationID = ""
			s.disconnect()
			s.status = i18n.T("center.failed", "Center unavailable. Status unknown.")
			a.centerSchedule(s)
			return
		}
		if api.Code == "CENTER_REVOKED" || api.Status == 404 || q.Op == "register" || q.Op == "pulse" {
			s.disconnect()
			s.pending = nil
			s.status = i18n.T("center.denied", "Access withdrawn or device revoked.")
			return
		}
		if s.pending != nil && *s.pending == q {
			s.pending = nil
		}
		s.selected, s.messages, s.ui = "", nil, centerUI{}
		if api.Status == 403 {
			s.receipts = nil
			s.drafts = nil
			s.view.Migrations, s.migration = nil, centerMigrationDraft{}
			s.view.Teams, s.view.Devices, s.view.Invites = nil, nil, nil
			s.connected = false
			s.nextPulse = time.Now().Add(time.Second)
		}
		s.status = i18n.T("center.rejected", "Request refused. Refresh and check permissions.")
		a.centerSchedule(s)
		return
	}
	s.connected = false
	s.status = i18n.T("center.failed", "Center unavailable. Status unknown.")
	switch q.Op {
	case "bindProject", "defaultProject", "unbindProject", "create", "send", "invite", "accept", "decline", "remove", "leave", "retract", "cancel", "visibility", "revoke", "revokeAll",
		"migrate", "confirmMigration", "finishMigration", "cancelMigration", "declineMigration":
		if q.Op == "finishMigration" || q.Op == "confirmMigration" {
			q.Migration = nil
		}
		s.pending = &q
		s.status = i18n.T("center.unknown", "Result unknown. Retry the same request.")
	}
	a.centerSchedule(s)
}

func (a *App) centerWatch(s *centerState, v centerView) {
	if s.liveCancel != nil {
		if v.Live && s.view.Presence == v.Presence && s.view.Device == v.Device {
			return
		}
		s.liveCancel()
		s.liveCancel = nil
	}
	if !v.Live {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.liveCancel = cancel
	st := a.collab.native.session
	go st.Client.WatchCenter(ctx, v.Project, "center", v.User, v.Device, v.Presence, func(h collab.LiveHint) {
		if h.Type != "ready" && h.Type != "refresh" {
			return
		}
		a.updateIf(func() bool {
			if ctx.Err() != nil || a.collab.native.session != st || a.collab.centers[s.project] != s {
				return false
			}
			if s.liveAt.IsZero() {
				// These hints also include our own writes. Collapse bursts into
				// one authorized refresh, without treating any hint as a receipt.
				s.liveAt = time.Now().Add(250 * time.Millisecond)
				a.centerSchedule(s)
			}
			return false
		})
	})
}

func (a *App) centerApply(s *centerState, q centerCommand, v centerView) {
	if q.endsSession() {
		cvLocalDel(s.binding.Scope)
		s.stop()
		delete(a.collab.centers, s.project)
		return
	}
	b := s.binding
	if (b.Device != "" && b.Device != v.Device) || (b.AlmaID != "" && b.AlmaID != v.AlmaID) || !validLinkID.MatchString(v.AlmaID) {
		s.disconnect()
		s.pending, s.queued = nil, nil
		s.status = i18n.T("center.denied", "Access withdrawn or device revoked.")
		return
	}
	s.connected, s.status = true, ""
	if q.Op == "register" || q.Op == "pulse" {
		s.nextPulse = time.Now().Add(min(15*time.Second, v.Until.Sub(v.Now)/2))
	}
	s.registrationID = ""
	b.Device, b.AlmaID = v.Device, v.AlmaID
	for _, d := range v.Devices {
		if d.Device == v.Device {
			b.Name, b.Discoverable = d.Name, d.Discoverable
			break
		}
	}
	if b != s.binding {
		s.name, s.discoverable = b.Name, b.Discoverable
		s.save(b)
	}
	if p := s.pending; p != nil {
		p.Presence = v.Presence
		t, ok := v.team(p.Team)
		if *p == q || p.Generation != "" && (!ok || t.Generation != p.Generation) {
			s.pending = nil
		}
	}
	if s.pending != nil {
		s.status = i18n.T("center.unknown", "Result unknown. Retry the same request.")
	}
	s.centerConfirmed(q)
	s.pruneDrafts(v)
	s.pruneReceipts(v)
	a.centerWatch(s, v)
	old, _ := s.view.team(s.selected)
	t, ok := v.team(s.selected)
	if !ok || !sameCenterScope(old, t) || v.Resources != s.view.Resources {
		s.resources.reset()
	}
	if !ok || t.Generation != old.Generation {
		if s.selected != "" {
			s.ui = centerUI{}
		}
		s.messages, s.selected = nil, ""
	} else {
		if old.Revision != t.Revision || old.Start != t.Start {
			s.messages = nil
		}
		if q.Op == "sync" && q.After == s.cursor(t) {
			s.messages = append(s.messages, v.Messages...)
		}
	}
	v.Messages = nil
	v.More = s.selected != "" && s.cursor(t) < t.Last
	s.view = v
	a.centerSchedule(s)
	a.centerMigrationApplied(s, q)
	a.centerRunQueued(s)
	if s.ctx.Err() != nil {
		return
	}
	a.centerBotUpdated(s, q)
	if s.busy {
		return
	}
	if s.selected != "" {
		cursor := s.cursor(t)
		if v.More && (q.Op != "sync" || cursor == t.Start) {
			a.centerRequest(s, centerCommand{Op: "sync", Team: t.ID, After: cursor}, true)
			return
		}
		for _, m := range t.Members {
			if m.Device == v.Device && cursor > m.Delivered && cursor > t.Start {
				a.centerRequest(s, centerCommand{Op: "delivered", Team: t.ID, Seq: cursor}, true)
				return
			}
		}
	}
	if s.refresh {
		s.refresh = false
		a.centerDo(s, centerCommand{Op: "pulse"})
	}
}

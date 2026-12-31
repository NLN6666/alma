package app

import "github.com/yetone/alma/desktop-native/internal/i18n"

type centerQueuedAction struct {
	command  centerCommand
	presence string
	pending  *centerCommand
}

func (s *centerState) foregroundBusy() bool {
	return s.queued != nil || s.busy && !s.background
}

func (q centerCommand) scopesRevision() bool {
	return q.Refs != nil || q.Op == "bindProject" || q.Op == "defaultProject" || q.Op == "unbindProject"
}

func (s *centerState) queueAction(q centerCommand) {
	if q.Team != "" && q.Op != "accept" && q.Op != "decline" {
		t, ok := s.view.team(q.Team)
		if !ok || q.Generation != "" && q.Generation != t.Generation {
			return
		}
		q.Generation = t.Generation
		if q.Revision == nil && q.scopesRevision() {
			q.Revision = &t.Revision
		}
	}
	s.queued = &centerQueuedAction{command: q, presence: s.view.Presence, pending: s.pending}
}

func (a *App) centerRunQueued(s *centerState) {
	item := s.queued
	if item == nil || s.busy {
		return
	}
	s.queued = nil
	if s.ctx.Err() != nil || a.collab.centers[s.project] != s {
		return
	}
	q := item.command
	t, found := s.view.team(q.Team)
	if (q.Op != "logoutAll" && item.presence != s.view.Presence) ||
		(q.Generation != "" && (!found || q.Generation != t.Generation)) ||
		(q.Op == "retry" && item.pending != s.pending) {
		if s.status == "" {
			s.status = i18n.T("center.rejected", "Request refused. Refresh and check permissions.")
		}
		return
	}
	a.centerDo(s, q)
}

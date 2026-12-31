package app

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// A project conversation is a page, not a local model thread. A history
// entry must never resolve to a new seat after logout, removal or rejoin.
const centerChatPrefix = "/project-team/"

func (s *centerState) chatRoute(t centerTeam) string {
	return centerChatPrefix + s.project + "/" + t.ID + "/" + linkDigest(s.binding.Scope, s.view.Device, t.Generation)
}

func (a *App) centerChatAllowed(s *centerState) bool {
	return !webBuild && s != nil && s.view.User != "" && s.view.User == a.collab.activeUserID() &&
		s.binding.Scope == centerKey(a.collab.native.session, s.project) && s.view.Device == s.binding.Device && !s.binding.Paused
}

func (a *App) openCenterChat(s *centerState, id string) {
	t, ok := s.view.team(id)
	if !ok || !a.centerChatAllowed(s) {
		return
	}
	a.collab.hide()
	if a.settingsOpen {
		a.d6OpenThread(s.chatRoute(t))
		return
	}
	a.navigate(s.chatRoute(t))
}

func (a *App) centerChatRows(c *ui.Context, p *theme.Palette) {
	for _, project := range a.collab.native.projects {
		s := a.collab.centers[project.ProjectID]
		if project.ArchivedAt != nil || !a.centerChatAllowed(s) {
			continue
		}
		for _, t := range s.view.Teams {
			route := s.chatRoute(t)
			active := a.cvRoute() == route && !a.collab.shown
			row := a.sbBotsRow(c, p, "sb-"+route, t.Name, active)
			if row.Clicked() {
				a.openCenterChat(s, t.ID)
			}
			row.Children(func() {
				ui.Icon(c, luHash).Size(13, 13).TextColor(p.MutedForeground)
				sbBotsRowText(c, p, t.Name, active)
				ui.Text(c, project.Name).FontSize(mgTextSub).TextColor(p.MutedForeground).MaxWidth(86).MaxLines(1).Ellipsis("…")
			})
		}
	}
}

func (a *App) centerChatPage(c *ui.Context, p *theme.Palette) {
	project, tail, _ := strings.Cut(strings.TrimPrefix(a.cv.page, centerChatPrefix), "/")
	id, _, _ := strings.Cut(tail, "/")
	s := a.collab.centers[project]
	if a.centerChatAllowed(s) {
		if t, ok := s.view.team(id); ok && s.chatRoute(t) == a.cv.page {
			a.centerConversation(c, p, s, t, func(q centerCommand) { a.centerDo(s, q) })
			return
		}
	}
	a.cvPageBack(c, p)
	centerHint(c, p, centerL("denied", "Access withdrawn or device revoked."))
}

func (a *App) centerConversation(c *ui.Context, p *theme.Palette, s *centerState, t centerTeam, dispatch func(centerCommand)) {
	s.resources.bots.discardRevoked()
	if s.selected == t.ID && s.resources.ctx == nil && s.ctx != nil {
		s.resources.ctx, s.resources.cancel = context.WithCancel(s.ctx)
	}
	ui.Row(c.Key("header")).FillWidth().AlignItems(ui.Center).Gap(10).Padding(10, 16).Children(func() {
		ui.Text(c, t.Name).FontWeight(600).TextColor(p.Foreground).Grow(1).MinWidth(0).MaxLines(1).Ellipsis("…")
		if s.view.Resources {
			if centerButton(c, p, "projects", centerL("teamManage", "Manage team"), btnOutline, s.selected != t.ID) {
				open := !s.resources.bindings
				s.closeTeamManagement()
				s.resources.bindings = open
				s.resources.detail = nil
			}
		} else {
			d6Xs(c, p, a.roomProjectName(s.project)).MaxLines(1).Ellipsis("…")
		}
		if centerButton(c, p, "refresh", centerL("refresh", "Refresh center"), btnGhost, s.foregroundBusy()) {
			dispatch(centerCommand{Op: "pulse"})
		}
	})
	if s.status != "" {
		centerHint(c, p, s.status)
	}
	if s.pending != nil && s.pending.Team == t.ID && centerButton(c, p, "retry", centerL("retry", "Retry the same request"), btnOutline, s.foregroundBusy()) {
		dispatch(centerCommand{Op: "retry"})
	}
	if s.selected != t.ID {
		// A background page must not undo a selection in the settings window.
		if !a.settingsOpen && !a.collab.shown && !s.foregroundBusy() && s.connected && s.pending == nil && s.status == "" {
			dispatch(centerCommand{Op: "select", Team: t.ID})
		}
		return
	}
	s.ui.selectTeam(t)
	v := centerControls{c: c, p: p, s: s, do: dispatch, devices: make(map[string]centerDevice, len(s.view.Devices))}
	for _, d := range s.view.Devices {
		v.devices[d.Device] = d
	}
	host := ui.Row(c.Key("team-workspace")).Grow(1).FillWidth().MinHeight(0)
	host.Children(func() {
		side := s.resources.detail != nil || s.resources.bindings
		narrow := host.Bounds().W > 0 && host.Bounds().W < 760
		if !side || !narrow {
			col := ui.Column(c.Key("conversation")).Grow(1).FillHeight().MinWidth(0).MinHeight(0).Gap(6).Padding(0, 0, 10, 0)
			cmpInColumnW(col, cgListPadR, a.ccwMaxW(), a.paneComposerW(col, side))
			if !webBuild && s.view.Resources {
				if paths := col.DroppedFiles(); len(paths) > 0 {
					a.centerDrop(s, t, paths)
				}
			}
			col.Children(func() { v.history(a, t) })
		}
		if side {
			pane := ui.Scroll(c.Key("team-detail")).FillHeight().MinHeight(0).Border(1, p.Border).Padding(12).Gap(8)
			if narrow {
				pane.FillWidth()
			} else {
				pane.Width(340).Shrink(0)
			}
			pane.Children(func() { v.resourcePanel(a, t) })
		}
	})
}

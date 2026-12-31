package app

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) roomProjects() []string {
	var ids []string
	for id, g := range a.collab.clusters {
		if a.sharedRoomOnline(g) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}
func (a *App) roomProjectName(id string) string {
	if name := a.collabProjectTitleByID(id); name != "" {
		return name
	}
	return "项目 " + cpShortID(id)
}
func (a *App) hasBotRooms() bool {
	if len(a.bots.rooms) != 0 {
		return true
	}
	for _, s := range a.collab.centers {
		if len(s.view.Teams) != 0 && a.centerChatAllowed(s) {
			return true
		}
	}
	for _, g := range a.collab.clusters {
		if len(g.view.Rooms) > 0 && a.sharedRoomOnline(g) {
			return true
		}
	}
	return false
}

// The original room forms own the title and local picks. Never send private
// bot IDs to the project, or a remote seat to the local room API.
func (a *App) roomScope(c *ui.Context, p *theme.Palette, pick **roomSelection, busy bool) {
	ids := a.roomProjects()
	s := *pick
	if s == nil && len(ids) == 0 {
		return
	}
	ui.Row(c).FillWidth().Wrap().Gap(5).Children(func() {
		option := func(key, label string, active bool) bool {
			style := btnOutline
			if active {
				style = btnPrimary
			}
			return d6SmButton(c.Key("scope-"+key), p, style, label, busy || s != nil && s.busy).Clicked()
		}
		if option("local", "本机", s == nil) {
			*pick = nil
		}
		for _, id := range ids {
			g := a.collab.clusters[id]
			if option(id, a.roomProjectName(id), s != nil && s.group == g) {
				*pick = &roomSelection{group: g, seat: g.view.selfSeat()}
			}
		}
	})
	if s = *pick; s != nil {
		if !a.sharedRoomOnline(s.group) || s.seat != s.group.view.selfSeat() {
			d6Xs(c, p, "项目已断开，请重新选择房间范围。")
			return
		}
		d6Xs(c, p, fmt.Sprintf("已选 %d/16 · 消息保存在协作服务器，所选设备可见。每次回复由对方批准。", len(s.bots))).Wrap().FillWidth()
		if s.err != "" {
			d6Xs(c, p, s.err).Wrap().FillWidth()
		}
	}
}
func (a *App) sharedRoomMembers(c *ui.Context, p *theme.Palette, s *roomSelection) {
	if !a.sharedRoomOnline(s.group) || s.seat != s.group.view.selfSeat() {
		return
	}
	seen := 0
	for _, n := range s.group.view.Nodes {
		if n.Seat == "" || n.Seat == swarmZero {
			continue
		}
		owner := n.Name + " · " + cpShortID(n.Seat)
		if n.Seat == s.seat {
			owner = "本机 · " + n.Name
		}
		for _, slug := range strings.Fields(n.Roster) {
			b := clusterRoomBot{n.Seat, slug}
			idx := slices.Index(s.bots, b)
			if idx >= 0 {
				seen++
			}
			if roomMemberRow(c, p, n.Seat+slug, "@"+slug+" · "+owner, slug, nil, "", idx >= 0) && !s.busy {
				if idx >= 0 {
					s.bots = slices.Delete(s.bots, idx, idx+1)
					seen--
				} else if len(s.bots) < 16 {
					s.bots = append(s.bots, b)
					seen++
				}
				s.err = ""
			}
		}
	}
	if seen < len(s.bots) {
		if d6SmButton(c.Key("clear-offline"), p, btnOutline, "成员已离线，重新选择", s.busy).Clicked() {
			s.bots = nil
		}
	}
}
func (a *App) sharedRoomRows(c *ui.Context, p *theme.Palette, settings bool) {
	for _, id := range a.roomProjects() {
		g := a.collab.clusters[id]
		for _, r := range g.view.Rooms {
			route := g.view.roomRoute(r.ID)
			detail := a.roomProjectName(id)
			if r.Pending > 0 {
				detail = fmt.Sprintf("%d 待批准", r.Pending)
			}
			if settings {
				ui.Row(c.Key(route)).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Children(func() { d6Sm(c, p, "# "+r.Title); d6Xs(c, p, detail) })
					if d6SmButton(c.Key("open"), p, btnOutline, i18n.T("settings.bots.open", "Open"), false).Clicked() {
						a.d6OpenThread(route)
					}
				})
				continue
			}
			active := a.cvRoute() == route && !a.collab.shown
			row := a.sbBotsRow(c, p, "sb-room-"+route, r.Title, active)
			if row.Clicked() {
				a.collab.hide()
				a.navigate(route)
			}
			row.Children(func() {
				ui.Icon(c, luHash).Size(13, 13).TextColor(p.MutedForeground)
				sbBotsRowText(c, p, r.Title, active)
				ui.Text(c, detail).FontSize(mgTextSub).TextColor(p.MutedForeground).MaxWidth(86).MaxLines(1).Ellipsis("…")
			})
		}
	}
}

func (a *App) activeSharedRoom() (*projectCluster, clusterRoomSummary) {
	if !strings.HasPrefix(a.cv.page, sharedRoomPrefix) {
		return nil, clusterRoomSummary{}
	}
	project, tail, _ := strings.Cut(strings.TrimPrefix(a.cv.page, sharedRoomPrefix), "/")
	seat, id, _ := strings.Cut(tail, "/")
	g := a.collab.clusters[project]
	if !a.sharedRoomOnline(g) || seat != g.view.selfSeat() {
		return nil, clusterRoomSummary{}
	}
	for _, room := range g.view.Rooms {
		if room.ID == id {
			return g, room
		}
	}
	return g, clusterRoomSummary{}
}

func (a *App) sharedRoomChat(c *ui.Context, p *theme.Palette) {
	g, summary := a.activeSharedRoom()
	if g == nil {
		d6Sm(c, p, "房间已断开，请用原账号登录并加入项目集群。")
		return
	}
	id := summary.ID
	if id == "" {
		d6Sm(c, p, "房间不在当前设备的列表中。")
		return
	}
	st := g.chatFor(id)
	refresh := func() { a.clusterTalk(g, clusterAction{Op: "read", Room: id}) }
	if !st.busy && st.notice == "" && st.current.Room.Revision < summary.Revision {
		refresh()
	}
	if st.notice != "" {
		d6Xs(c, p, st.notice).Wrap().FillWidth()
	}
	room := st.current.Room
	if room.ID != id {
		if st.busy {
			d6Xs(c, p, "正在读取消息…")
		} else if d6SmButton(c.Key("retry-read"), p, btnOutline, "重新加载房间", false).Clicked() {
			refresh()
		}
		return
	}
	a.sharedRoomIM(c, p, g, st, refresh)
}

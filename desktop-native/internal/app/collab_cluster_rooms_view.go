package app

import (
	"fmt"
	"slices"
	"strings"
	"time"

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

func (a *App) sharedRoomChat(c *ui.Context, p *theme.Palette) {
	project, tail, _ := strings.Cut(strings.TrimPrefix(a.cv.page, sharedRoomPrefix), "/")
	seat, id, _ := strings.Cut(tail, "/")
	g := a.collab.clusters[project]
	if !a.sharedRoomOnline(g) || seat != g.view.selfSeat() {
		d6Sm(c, p, "房间已断开，请用原账号登录并加入项目集群。")
		return
	}
	idx := slices.IndexFunc(g.view.Rooms, func(r clusterRoomSummary) bool { return r.ID == id })
	if idx < 0 {
		d6Sm(c, p, "房间不在当前设备的列表中。")
		return
	}
	summary := g.view.Rooms[idx]
	st := g.chatFor(id)
	refresh := func() { a.clusterTalk(g, clusterAction{Op: "read", Room: id}) }
	if !st.busy && st.notice == "" && st.current.Room.Revision < summary.Revision {
		refresh()
	}
	ui.Row(c).FillWidth().Padding(10, botIMPadX).AlignItems(ui.Center).Gap(8).BorderWidth(0, 0, 1, 0).BorderColor(p.Border).Children(func() {
		ui.Icon(c, luHash).Size(16, 16).TextColor(p.MutedForeground)
		ui.Text(c, summary.Title).FontSize(15).FontWeight(600).TextColor(p.Foreground).Grow(1).MinWidth(0).MaxLines(1).Ellipsis("…")
		d6Xs(c, p, a.roomProjectName(project))
		if d6SmButton(c.Key("refresh"), p, btnGhost, "刷新房间", st.busy).Clicked() {
			refresh()
		}
	})
	if st.notice != "" {
		d6Xs(c, p, st.notice).Wrap().FillWidth()
	}
	room := st.current.Room
	if room.ID != id {
		if st.busy {
			d6Xs(c, p, "正在读取消息…")
		}
		return
	}
	names := map[string]string{}
	counts := map[string]int{}
	for _, m := range room.Members {
		names[m.Seat] = m.Name + " · " + cpShortID(m.Seat)
		for _, s := range m.Slugs {
			counts[s]++
		}
	}
	if len(room.Posts) == 0 {
		ui.Column(c).FillWidth().Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() { d6Xs(c, p, "发消息开始讨论，或用 @all 邀请所有 Bot。") })
	} else {
		st.list.Key = func(j int) any {
			if j >= 0 && j < len(room.Posts) {
				return room.Posts[j].ID
			}
			return j
		}
		ui.List(c, &st.list, len(room.Posts), func(j int) {
			post := room.Posts[j]
			ui.Column(c.Key(post.ID)).FillWidth().Gap(6).Padding(8, 0).Children(func() {
				roomBubble(c, p, names[post.Author]+" · "+post.At.Local().Format("01-02 15:04"), post.Text, post.Author == seat)
				for _, r := range post.Replies {
					label := "@" + r.Slug + " · " + names[r.Seat]
					if r.Status == "done" {
						roomBubble(c, p, label, r.Text, false)
						continue
					}
					status := swarmLabels[r.Status]
					expired := g.view.Now.Sub(post.At) >= 5*time.Minute
					if expired && (r.Status == "pending" || r.Status == "running") {
						status = "已过期"
					}
					if status == "" {
						status = r.Status
					}
					d6Xs(c, p, label+" · "+status)
					if r.Seat == seat && !expired && r.Status == "pending" {
						ui.Row(c.Key(r.ID)).Wrap().Gap(6).Children(func() {
							if d6SmButton(c.Key("approve"), p, btnOutline, "批准 @"+r.Slug+" 回复", st.busy).Clicked() {
								a.clusterTalk(g, clusterAction{Room: id, Op: "claim", ID: r.ID})
							}
							if d6SmButton(c.Key("reject"), p, btnGhost, "拒绝", st.busy).Clicked() {
								a.clusterTalk(g, clusterAction{Room: id, Op: "reject", ID: r.ID})
							}
						})
					}
				}
			})
		}).FillWidth().Grow(1).MinHeight(0).Padding(8, botIMPadX)
	}
	ui.Column(c.Key("compose")).FillWidth().Shrink(0).Gap(8).Padding(10, botIMPadX).Children(func() {
		ui.Scroll(c.Key("mentions")).FillWidth().MaxHeight(80).Children(func() {
			ui.Row(c).Wrap().Gap(6).FillWidth().Children(func() {
				mention := func(tag, label string) {
					if d6SmButton(c.Key(tag), p, btnOutline, label, false).Clicked() {
						st.draft = strings.TrimSpace(strings.TrimSpace(st.draft)+" "+tag) + " "
					}
				}
				mention("@all", "@all")
				for _, m := range room.Members {
					for _, s := range m.Slugs {
						tag := "@" + s
						if s == "all" || counts[s] > 1 {
							tag += ":" + cpShortID(m.Seat)
						}
						mention(tag, tag+" · "+m.Name)
					}
				}
			})
		})
		send := func() {
			if !st.busy && strings.TrimSpace(st.draft) != "" {
				a.clusterTalk(g, clusterAction{Op: "post", Room: id, ID: qwPaUUID(), Text: st.draft})
			}
		}
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			artGInputSz(c.Key("draft"), p, &st.draft, "发消息，@名字 邀请 Bot 回复", 38, textSm, lhSm).Grow(1).MinWidth(0).OnSubmit(send)
			if d6SmButton(c.Key("send"), p, btnPrimary, "发送", st.busy || strings.TrimSpace(st.draft) == "").Clicked() {
				send()
			}
		})
	})
}

func roomBubble(c *ui.Context, p *theme.Palette, name, text string, self bool) {
	bg, fg := p.Card, p.Foreground
	if self {
		bg, fg = p.ChatUserBg, w3UserFg(p)
	}
	ui.Column(c).AlignSelf(botIMBubbleAlign(self)).MaxWidthPercent(78).Gap(4).Children(func() {
		d6Xs(c, p, name).AlignSelf(botIMBubbleAlign(self))
		ui.Column(c).Padding(8, 12).Background(bg).Radius(botIMBubbleR).Border(1, p.Border.Alpha(.5)).Selectable().Children(func() { ui.Text(c, text).FontSize(textSm).LineHeight(lhSm).TextColor(fg).Wrap() })
	})
}

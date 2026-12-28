package app

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) projectRoomSettings(c *ui.Context, p *theme.Palette) {
	if webBuild || !swarmEnabled() || a.collab.native.ws.preview.client != nil {
		return
	}
	var ids []string
	for id, g := range a.collab.clusters {
		if g.online() {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if len(ids) == 0 {
		d6Xs(c, p, "要邀请其他设备的 Bot，请先在协作面板的项目概览加入 Bot 集群。")
	}
	for _, id := range ids {
		ui.Column(c.Key("project-" + id)).FillWidth().Gap(8).Children(func() { a.clusterRoomsView(c, p, a.collab.clusters[id]) })
	}
	d6H3(c, p, "本机房间")
}
func (a *App) clusterRoomsView(c *ui.Context, p *theme.Palette, g *projectCluster) {
	st, v := &g.chat, g.view
	text := func(s string) { ui.Text(c, s).FontSize(13).TextColor(p.Foreground).Wrap().FillWidth() }
	hint := func(s string) { ui.Text(c, s).FontSize(13).TextColor(p.MutedForeground).Wrap().FillWidth() }
	btn := func(key, label string, disabled bool) bool {
		return mgBtn(c.Key(key), p, btnOpt{Label: label, V: btnOutline, Sm: true, Disabled: disabled || st.busy}).Clicked()
	}
	d6H3(c, p, "项目房间 · "+cpShortID(v.Project))
	if !v.SupportsRooms {
		hint("当前协作服务器只支持任务讨论。更新 CollabPanel 后可跨设备建房。")
		return
	}
	self := v.selfSeat()
	if self == "" {
		hint("正在同步本机 Bot…")
		return
	}
	if st.notice != "" {
		hint(st.notice)
	}
	if st.busy {
		hint("正在处理…")
	}
	ui.Row(c).Wrap().Gap(6).FillWidth().Children(func() {
		for _, summary := range v.Rooms {
			label := "# " + summary.Title
			if summary.Pending > 0 {
				label += fmt.Sprintf(" · %d 待批准", summary.Pending)
			}
			if btn(summary.ID, label, false) {
				a.clusterTalk(g, clusterAction{Room: summary.ID, Op: "read"})
			}
		}
		if btn("new", "新建项目房间", false) {
			st.selected = map[clusterRoomBot]bool{}
			st.title = ""
		}
	})
	if st.selected != nil {
		hint("选择本机或其他设备公开的 Bot。消息保存在协作服务器，所选设备可见最近 80 条。")
		g5Input(c.Key("room-name"), p, &st.title, "项目房间名称").Height(34).FillWidth()
		var chosen []clusterRoomBot
		for _, n := range v.Nodes {
			owner := n.Name + " · " + cpShortID(n.DeviceID)
			if n.Seat == self {
				owner += " · 本机"
			}
			if n.Roster == "" || n.Seat == swarmZero || n.Seat == "" {
				hint(owner + " · 尚未共享可用 Bot")
				continue
			}
			text(owner)
			ui.Row(c).Wrap().Gap(6).FillWidth().Children(func() {
				for _, slug := range strings.Fields(n.Roster) {
					b := clusterRoomBot{n.Seat, slug}
					label := "@" + slug
					if st.selected[b] {
						label = "已选 · " + label
					}
					if btn(n.Seat+slug, label, false) {
						st.selected[b] = !st.selected[b]
					}
					if st.selected[b] {
						chosen = append(chosen, b)
					}
				}
			})
		}
		ui.Row(c).Wrap().Gap(6).Children(func() {
			if btn("create", fmt.Sprintf("创建房间 · %d/16", len(chosen)), len(chosen) == 0 || len(chosen) > 16 || strings.TrimSpace(st.title) == "") {
				a.clusterTalk(g, clusterAction{Room: qwPaUUID(), Op: "create", Text: st.title, Bots: chosen})
			}
			if btn("cancel-room", "取消", false) {
				st.selected = nil
			}
		})
		return
	}
	room := st.current.Room
	if room.ID == "" {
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
	text("# " + room.Title)
	hint("点名后由对应设备批准，模型只收到这条消息。未点名时只发群消息。")
	ui.Row(c).Wrap().Gap(6).FillWidth().Children(func() {
		mention := func(tag, label string) {
			if btn("mention-"+tag, label, false) {
				st.draft = strings.TrimSpace(strings.TrimRight(st.draft, " \t")+" "+tag) + " "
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
	g5Input(c.Key("draft-"+room.ID), p, &st.draft, "写消息，用空格分隔 @名字 和正文").Height(36).FillWidth()
	ui.Row(c).Wrap().Gap(6).Children(func() {
		if btn("send", "发送", strings.TrimSpace(st.draft) == "") {
			a.clusterTalk(g, clusterAction{Room: room.ID, Op: "post", ID: qwPaUUID(), Text: st.draft})
		}
		if btn("refresh-room", "刷新房间", false) {
			a.clusterTalk(g, clusterAction{Room: room.ID, Op: "read"})
		}
	})
	if len(room.Posts) == 0 {
		hint("还没有消息。点击 @all 邀请所有已选 Bot。")
	}
	for j := len(room.Posts) - 1; j >= 0; j-- {
		post := room.Posts[j]
		hint(names[post.Author] + " · " + post.At.Local().Format("01-02 15:04"))
		text(post.Text)
		for _, r := range post.Replies {
			label := "@" + r.Slug + " · " + names[r.Seat]
			if r.Status == "done" {
				hint(label)
				text(r.Text)
				continue
			}
			status := map[string]string{"pending": "待批准", "offline": "离线，未派发", "running": "已批准，等待回复", "rejected": "已拒绝或停止"}[r.Status]
			expired := v.Now.Sub(post.At) >= 5*time.Minute
			if expired && (r.Status == "pending" || r.Status == "running") {
				status = "已过期"
			}
			hint(label + " · " + status)
			if r.Seat == self && !expired && r.Status == "pending" {
				ui.Row(c).Wrap().Gap(6).Children(func() {
					if btn("approve-"+r.ID, "批准 @"+r.Slug+" 回复", false) {
						a.clusterTalk(g, clusterAction{Room: room.ID, Op: "claim", ID: r.ID})
					}
					if btn("reject-"+r.ID, "拒绝", false) {
						a.clusterTalk(g, clusterAction{Room: room.ID, Op: "reject", ID: r.ID})
					}
				})
			}
		}
	}
}

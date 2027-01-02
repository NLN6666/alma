package app

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// A presentation snapshot, not an alma-server thread. The shared transcript
// never enters local history, the local bot dispatcher or the tool renderer.
type sharedRoomStream struct {
	revision   int
	room       api.BotRoom
	rows       []botIMRow
	entries    []sharedRoomEntry
	tags       map[string]string
	thinking   map[string]bool
	validUntil time.Time
}
type sharedRoomEntry struct {
	id, text string
	reply    *clusterReply
}

func (st *clusterChat) projectStream(now time.Time) {
	room := st.current.Room
	if st.stream.revision == room.Revision && st.stream.room.ThreadID == room.ID && (st.stream.validUntil.IsZero() || now.Before(st.stream.validUntil)) {
		return
	}
	s := sharedRoomStream{revision: room.Revision, room: api.BotRoom{ThreadID: room.ID, Title: room.Title, Mode: "group"}, tags: map[string]string{}, thinking: map[string]bool{}}
	names, counts := map[string]string{}, map[string]int{}
	qualified := map[string]string{}
	for _, m := range room.Members {
		counts["device:"+m.Name]++
		for _, slug := range m.Slugs {
			counts["@"+slug]++
		}
	}
	senders := map[string]botIMSender{}
	for _, m := range room.Members {
		owner := m.Name
		if counts["device:"+owner] > 1 {
			owner += " · " + cpShortID(m.Seat)
		}
		names[m.Seat] = owner
		for _, slug := range m.Slugs {
			key := m.Seat + "/" + slug
			tag := "@" + slug
			if slug == "all" || counts[tag] > 1 {
				tag += ":" + cpShortID(m.Seat)
				qualified[tag] = "@" + slug + "（" + owner + "）"
			}
			s.tags[key] = tag
			label := "@" + slug + " · " + owner
			color := botAvatarPalette[(botAvatarHash(key)>>16)%uint32(len(botAvatarPalette))].hex
			s.room.Members = append(s.room.Members, api.BotRoomMember{BotID: key, Name: label, Slug: key, Color: color, Enabled: true, Role: "member"})
			senders[key] = botIMSender{key: "bot:" + key, name: label, color: color}
		}
	}
	for j := range room.Posts {
		post := &room.Posts[j]
		at := post.At.Local()
		s.rows = append(s.rows, botIMRow{t: at, s: botIMSender{key: "user:" + post.Author, name: names[post.Author], self: post.Author == st.current.Seat}})
		s.entries = append(s.entries, sharedRoomEntry{id: post.ID, text: roomMentionDisplay(post.Text, qualified)})
		for k := range post.Replies {
			r := &post.Replies[k]
			key := r.Seat + "/" + r.Slug
			until := post.At.Add(5 * time.Minute)
			if r.Status == "running" && now.Before(until) {
				s.thinking[key] = true
				if s.validUntil.IsZero() || until.Before(s.validUntil) {
					s.validUntil = until
				}
			}
			s.rows = append(s.rows, botIMRow{t: at, s: senders[key]})
			s.entries = append(s.entries, sharedRoomEntry{id: r.ID, text: r.Text, reply: r})
		}
	}
	groupBotRows(s.rows)
	st.stream = s
	st.list.Key = func(j int) any {
		if j >= 0 && j < len(st.stream.entries) {
			return st.stream.entries[j].id
		}
		return j
	}
}

// Replace whole wire mentions only in the display copy. Keep the exact
// approved message intact for inference, including its seat-qualified tags.
func roomMentionDisplay(text string, qualified map[string]string) string {
	if len(qualified) == 0 || !strings.Contains(text, "@") {
		return text
	}
	var out strings.Builder
	pos, last := 0, 0
	for word := range strings.FieldsSeq(text) {
		start := pos + strings.Index(text[pos:], word)
		pos = start + len(word)
		if label, ok := qualified[word]; ok {
			out.WriteString(text[last:start])
			out.WriteString(label)
			last = pos
		}
	}
	if last == 0 {
		return text
	}
	out.WriteString(text[last:])
	return out.String()
}

func (a *App) sharedRoomIM(c *ui.Context, p *theme.Palette, g *projectCluster, st *clusterChat, refresh func()) {
	st.projectStream(g.view.Now)
	stream := &st.stream
	mention := func(tag string) {
		st.draft = strings.TrimSpace(strings.TrimSpace(st.draft)+" "+tag) + " "
		st.focus = true
	}
	a.roomBanner(c, p, &stream.room, stream.thinking, &sharedRoomControls{
		mention: func(m api.BotRoomMember) { mention(stream.tags[m.BotID]) },
		tools: func() {
			if d6SmButton(c.Key("refresh"), p, btnOutline, "刷新房间", st.busy).Clicked() {
				refresh()
			}
		},
	})
	if len(stream.rows) == 0 {
		ui.Column(c).FillWidth().Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() { d6Xs(c, p, "点击上方成员点名，或用 @all 邀请所有 Bot。") })
	} else {
		el, er := ccwExtra(st.width, a.ccwMaxW(), botIMPadX, botIMPadX)
		list := ui.List(c, st.list, len(stream.rows), func(j int) {
			row, e := &stream.rows[j], stream.entries[j]
			width := float32(botIMMaxPct)
			if e.reply != nil && botIMTableRe.MatchString(e.text) {
				width = 100
			}
			a.botIMRowFrame(c, p, row, e.id, width, false, botIMRowMenus{}, nil, func() {
				if r := e.reply; r != nil && r.Status != "done" {
					status := swarmLabels[r.Status]
					expired := g.view.Now.Sub(row.t) >= 5*time.Minute
					if expired && (r.Status == "pending" || r.Status == "running") {
						status = "已过期"
					}
					if r.Seat == st.current.Seat && !expired && r.Status == "pending" {
						ui.Row(c.Key(r.ID)).Wrap().Gap(6).Children(func() {
							if d6SmButton(c.Key("approve"), p, btnOutline, "批准 @"+r.Slug+" 回复", st.busy).Clicked() {
								a.clusterTalk(g, clusterAction{Room: stream.room.ThreadID, Op: "claim", ID: r.ID})
							}
							if d6SmButton(c.Key("reject"), p, btnGhost, "拒绝", st.busy).Clicked() {
								a.clusterTalk(g, clusterAction{Room: stream.room.ThreadID, Op: "reject", ID: r.ID})
							}
						})
					} else {
						d6Xs(c, p, status)
					}
					return
				}
				bubble, fg := botIMBubbleFrame(c, p, row)
				bubble.Children(func() {
					if e.reply != nil && botIMMarkdownRe.MatchString(e.text) {
						a.roomMarkdown(c, p, "im-md", e.text, 0, true)
					} else {
						a.botIMText(c, p, e.text, fg, row.s.self)
					}
				})
			})
		})
		if w := list.Bounds().W; w > 0 {
			st.width = w
		}
		list.FillWidth().Grow(1).MinHeight(0).Padding(9.75, botIMPadX+er, 13, botIMPadX+el)
	}
	col := ui.Column(c.Key("compose")).Shrink(0)
	cmpInColumnW(col, cgListPadR, a.ccwMaxW(), a.paneComposerW(col, false))
	col.Children(func() {
		form, _ := a.composerFrame(c, p, false)
		form.Background(p.Background)
		w3Composer(form)
		form.Children(func() {
			send := func(text string) {
				if !st.busy && strings.TrimSpace(text) != "" {
					a.clusterTalk(g, clusterAction{Op: "post", Room: stream.room.ThreadID, ID: qwPaUUID(), Text: text})
				}
			}
			key := a.composerSendKey()
			ta := ui.TextAreaBase(c.Key("draft"), &st.draft)
			composerTextField(ta, p, "发消息，点击成员或输入 @名字 邀请回复", false, 9.8).FillWidth().OnTextKey(func(k ui.TextKey) bool {
				if k.Composing() || kbSFormat(k.Mods, k.Key) != key {
					return false
				}
				send(k.Text())
				return true
			})
			w3Field(ta)
			if st.focus {
				st.focus = false
				ta.Focus().SetTextSelection(len(st.draft), len(st.draft))
			}
			a.composerToolbar(c).Children(func() {
				if d6SmButton(c.Key("all"), p, btnGhost, "@all", false).Clicked() {
					mention("@all")
				}
				d6Xs(c, p, a.roomProjectName(g.view.Project)).Grow(1).MinWidth(0).MaxLines(1).Ellipsis("…")
				status := "ready"
				if st.busy {
					status = "submitted"
				}
				a.cmpSubmitButton(c, p, status, st.busy || strings.TrimSpace(st.draft) == "", i18n.T("chat.sendMessage", "Send message"), func() { send(st.draft) })
			})
		})
	})
}

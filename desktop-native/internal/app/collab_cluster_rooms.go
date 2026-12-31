package app

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

type clusterRoomSummary struct {
	ID, Title         string
	Revision, Pending int
}
type clusterRoomBot struct {
	Seat string `json:"seat"`
	Slug string `json:"slug"`
}
type clusterRoomMember struct {
	Seat, User, Name string
	Slugs            []string
}
type clusterReply struct{ ID, Seat, Slug, Status, Text string }
type clusterPost struct {
	ID, Author, Text string
	At               time.Time
	Replies          []clusterReply
}
type clusterConversation struct {
	CreatorSeat string
	ID, Title   string
	Revision    int
	Members     []clusterRoomMember
	Posts       []clusterPost
}
type clusterResult struct {
	Project, Seat string
	LocalOnly     bool
	Room          clusterConversation
}
type clusterAction struct {
	User     string           `json:"user"`
	DeviceID string           `json:"deviceId"`
	Presence string           `json:"presence"`
	Room     string           `json:"room"`
	Op       string           `json:"op"`
	ID       string           `json:"id,omitempty"`
	Text     string           `json:"text,omitempty"`
	Bots     []clusterRoomBot `json:"bots,omitempty"`
}
type clusterChat struct {
	current       clusterResult
	draft, notice string
	busy          bool
	created       time.Time
	list          *ui.ListState
	stream        sharedRoomStream
	width         float32
	focus         bool
}

func (g *projectCluster) chatFor(id string) *clusterChat {
	if g.chats == nil {
		g.chats = make(map[string]*clusterChat)
	}
	if g.chats[id] == nil {
		g.chats[id] = &clusterChat{list: newBotIMList()}
	}
	return g.chats[id]
}

const sharedRoomPrefix = "/bot-room/"

func (v clusterView) roomRoute(id string) string {
	return sharedRoomPrefix + v.Project + "/" + v.selfSeat() + "/" + id
}

func (a *App) sharedRoomOnline(g *projectCluster) bool {
	return g != nil && g.online() && g.view.SupportsRooms && a.collab.activeUserID() == g.view.User && g.view.selfSeat() != "" && a.collab.clusters[g.view.Project] == g && swarmEnabled() && !webBuild
}

func (v clusterView) selfSeat() string {
	for _, n := range v.Nodes {
		if n.DeviceID == v.DeviceID && n.User == v.User && n.Seat != swarmZero {
			return n.Seat
		}
	}
	return ""
}
func (a *App) syncClusterChat(g *projectCluster, old []clusterRoomSummary, requestedAt time.Time) {
	// A pulse started before creation cannot remove the just-opened sidebar row.
	for _, prev := range old {
		if st := g.chats[prev.ID]; st != nil && st.created.After(requestedAt) && !slices.ContainsFunc(g.view.Rooms, func(r clusterRoomSummary) bool { return r.ID == prev.ID }) {
			g.view.Rooms = append([]clusterRoomSummary{prev}, g.view.Rooms...)
		}
	}
	if !slices.Equal(old, g.view.Rooms) {
		a.sbTouch()
	}
	for id, st := range g.chats {
		if !st.busy && st.draft == "" && !slices.ContainsFunc(g.view.Rooms, func(r clusterRoomSummary) bool { return r.ID == id }) {
			delete(g.chats, id)
		}
	}
	for _, r := range g.view.Rooms {
		pending := 0
		for _, prev := range old {
			if prev.ID == r.ID {
				pending = prev.Pending
				break
			}
		}
		if r.Pending > pending {
			a.pushToast(toastSuccess, "项目房间 · "+r.Title, "有 Bot 发言待批准，请在聊天侧栏打开房间。")
		}
		if st := g.chats[r.ID]; st != nil && a.cvRoute() == g.view.roomRoute(r.ID) && st.current.Room.Revision < r.Revision && !st.busy {
			a.clusterTalk(g, clusterAction{Op: "read", Room: r.ID})
		}
	}
}
func roomExchange(ctx context.Context, c *collab.Client, v clusterView, q clusterAction) (clusterResult, error) {
	q.User, q.DeviceID, q.Presence = v.User, v.DeviceID, v.Presence
	var out clusterResult
	err := c.PostProjectJSON(ctx, v.Project, "cluster-rooms", q, func(body io.Reader) error { return json.NewDecoder(io.LimitReader(body, 28<<20)).Decode(&out) })
	if err != nil || out.Project != v.Project || out.Room.ID != q.Room || out.Seat == "" || out.Seat != v.selfSeat() {
		return clusterResult{}, errSwarm
	}
	return out, nil
}
func (v clusterResult) pending(id, status string) (clusterPost, string, bool) {
	for _, post := range v.Room.Posts {
		for _, r := range post.Replies {
			if r.ID == id && r.Seat == v.Seat && r.Status == status {
				return post, r.Slug, true
			}
		}
	}
	return clusterPost{}, "", false
}
func (a *App) approveRoomBot(ctx context.Context, c *collab.Client, local *api.Client, v clusterView, p swarmPolicy, prior clusterResult, q clusterAction) (clusterResult, error) {
	post, slug, ok := prior.pending(q.ID, "pending")
	allowed := func() bool {
		return ctx.Err() == nil && swarmEnabled() && p.Enabled && p.Mode == "ask" && p.Project == v.Project && p.User == v.User && p.permitted(prior.LocalOnly) && (p.AllowAway || !swarmAway(a))
	}
	if !ok || !allowed() {
		return prior, errSwarm
	}
	bot := func() projectBot {
		board, err := projectRoster(ctx, local, p, linkIdentity{User: p.User, Project: p.Project}, false)
		if err == nil {
			for _, b := range board.Bots {
				if b.Slug == slug {
					return b
				}
			}
		}
		return projectBot{}
	}
	b := bot()
	if b.ID == "" {
		return prior, errSwarm
	}
	x := swarmItem{ID: q.ID, Root: post.ID, Text: post.Text, Purpose: "discuss", Limit: min(p.MaxOutput, 256)}
	for _, m := range prior.Room.Members {
		if m.Seat == post.Author {
			x.From = m.User
		}
	}
	if x.From == "" || x.Limit <= 0 {
		return prior, errSwarm
	}
	claimed, err := roomExchange(ctx, c, v, q)
	if err != nil {
		return prior, err
	}
	check := func(result clusterResult) bool {
		cur, name, found := result.pending(q.ID, "running")
		return found && name == slug && cur.ID == post.ID && cur.Text == post.Text && cur.Author == post.Author && result.LocalOnly == prior.LocalOnly && allowed()
	}
	reject := func() (clusterResult, error) {
		q.Op = "reject"
		result, e := roomExchange(ctx, c, v, q)
		if e != nil {
			return claimed, errSwarm
		}
		return result, errSwarm
	}
	day := time.Now().UTC().Format(time.DateOnly)
	if !check(claimed) || swarmBudget(p, x, day, -1) != nil {
		return reject()
	}
	refresh := func() bool {
		r, e := roomExchange(ctx, c, v, clusterAction{Op: "read", Room: q.Room})
		return e == nil && check(r) && bot() == b
	}
	if !refresh() {
		return reject()
	}
	text, used, err := swarmRoleInfer(ctx, local, p, x, "\nProject Bot @"+slug+" ("+b.Role+"): "+b.Brief)
	if err != nil || strings.TrimSpace(text) == "" || len(text) > 3200 || used > 0 && used <= x.Limit && swarmBudget(p, x, day, used) != nil || !refresh() {
		return reject()
	}
	q.Op, q.Text = "publish", text
	return roomExchange(ctx, c, v, q)
}

type roomSelection struct {
	group *projectCluster
	seat  string
	bots  []clusterRoomBot
	busy  bool
	err   string
}

func (s *roomSelection) names() []string {
	names := make([]string, len(s.bots))
	for j, b := range s.bots {
		names[j] = "@" + b.Slug
	}
	return names
}

func (a *App) canCreateSharedRoom(s *roomSelection) bool {
	if s.busy || len(s.bots) < botsNewRoomMin || len(s.bots) > 16 || !a.sharedRoomOnline(s.group) || s.group.view.selfSeat() != s.seat {
		return false
	}
	for _, b := range s.bots {
		if !slices.ContainsFunc(s.group.view.Nodes, func(n clusterNode) bool { return n.Seat == b.Seat && slices.Contains(strings.Fields(n.Roster), b.Slug) }) {
			return false
		}
	}
	return true
}

func (a *App) createSharedRoom(s *roomSelection, title string, open func(string)) {
	if !a.canCreateSharedRoom(s) {
		return
	}
	g := s.group
	v, policy, session := g.view, g.policy, a.collab.native.session
	title = strings.TrimSpace(title)
	if title == "" {
		title = botsNewRoomAutoTitle(s.names())
	}
	q := clusterAction{Op: "create", Room: qwPaUUID(), Text: title, Bots: slices.Clone(s.bots)}
	s.busy, s.err = true, ""
	go func() {
		ctx, cancel := context.WithTimeout(policy.ctx, 12*time.Second)
		defer cancel()
		out, err := roomExchange(ctx, session.Client, v, q)
		a.update(func() {
			s.busy = false
			if session != a.collab.native.session || policy != g.policy || !a.sharedRoomOnline(g) {
				return
			}
			if err != nil {
				s.err = "未确认建房成功。请先检查房间列表和成员在线状态。"
				return
			}
			st := g.chatFor(q.Room)
			st.created = time.Now()
			if st.current.Room.Revision <= out.Room.Revision {
				st.current = out
			}
			if !slices.ContainsFunc(g.view.Rooms, func(r clusterRoomSummary) bool { return r.ID == q.Room }) {
				g.view.Rooms = append([]clusterRoomSummary{{ID: q.Room, Title: out.Room.Title, Revision: out.Room.Revision}}, g.view.Rooms...)
			}
			a.sbTouch()
			if !a.sbBotsOpen("rooms") {
				a.sbBotsSetOpen("rooms", true)
			}
			open(v.roomRoute(q.Room))
		})
	}()
}

func (a *App) clusterTalk(g *projectCluster, q clusterAction) {
	session := a.collab.native.session
	if !a.sharedRoomOnline(g) || g.policy == nil {
		return
	}
	st := g.chatFor(q.Room)
	if st.busy {
		return
	}
	st.busy = true
	st.notice = ""
	v, policy, prior, local := g.view, g.policy, st.current, a.client
	go func() {
		ctx, cancel := context.WithTimeout(policy.ctx, 45*time.Second)
		defer cancel()
		var out clusterResult
		var err error
		if q.Op == "claim" {
			out, err = a.approveRoomBot(ctx, session.Client, local, v, policy.policy, prior, q)
		} else {
			out, err = roomExchange(ctx, session.Client, v, q)
		}
		a.update(func() {
			if a.collab.native.session != session || g.policy != policy || g.chats[q.Room] != st {
				return
			}
			st.busy = false
			if !a.sharedRoomOnline(g) {
				return
			}
			if err != nil {
				st.notice = "未确认操作成功。请刷新房间，检查在线状态、点名、模型策略和额度。"
				if out.Room.ID != "" {
					st.current = out
				}
				return
			}
			if out.Room.Revision < st.current.Room.Revision {
				return
			}
			if q.Op == "post" && q.Text == st.draft {
				st.draft = ""
				st.list.ScrollToEnd()
			}
			st.current = out
		})
	}()
}

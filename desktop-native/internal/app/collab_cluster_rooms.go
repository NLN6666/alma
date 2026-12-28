package app

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"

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
	ID, Title string
	Revision  int
	Members   []clusterRoomMember
	Posts     []clusterPost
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
	current              clusterResult
	selected             map[clusterRoomBot]bool
	title, draft, notice string
	busy                 bool
}

func (v clusterView) selfSeat() string {
	for _, n := range v.Nodes {
		if n.DeviceID == v.DeviceID && n.User == v.User && n.Seat != swarmZero {
			return n.Seat
		}
	}
	return ""
}
func (a *App) syncClusterChat(g *projectCluster, old []clusterRoomSummary) {
	for _, r := range g.view.Rooms {
		pending := 0
		for _, prev := range old {
			if prev.ID == r.ID {
				pending = prev.Pending
				break
			}
		}
		if r.Pending > pending {
			a.pushToast(toastSuccess, "项目房间 · "+r.Title, "有 Bot 发言待批准，请打开项目概览或协作房间。")
		}
		if open := g.chat.current.Room; open.ID == r.ID && open.Revision < r.Revision && !g.chat.busy {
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
	text, used, err := swarmRoleInfer(ctx, p, x, "\nProject Bot @"+slug+" ("+b.Role+"): "+b.Brief)
	if err != nil || strings.TrimSpace(text) == "" || len(text) > 3200 || used > 0 && used <= x.Limit && swarmBudget(p, x, day, used) != nil || !refresh() {
		return reject()
	}
	q.Op, q.Text = "publish", text
	return roomExchange(ctx, c, v, q)
}
func (a *App) clusterTalk(g *projectCluster, q clusterAction) {
	session := a.collab.native.session
	if session == nil || !g.online() || g.policy == nil || g.chat.busy || g.view.selfSeat() == "" {
		return
	}
	g.chat.busy = true
	g.chat.notice = ""
	v, policy, prior, local := g.view, g.policy, g.chat.current, a.client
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
			if a.collab.native.session != session || g.policy != policy || !g.online() {
				return
			}
			st := &g.chat
			st.busy = false
			if err != nil {
				st.notice = "未确认操作成功。请刷新房间，检查在线状态、点名、模型策略和额度。"
				if out.Room.ID != "" {
					st.current = out
				}
				return
			}
			if st.current.Room.ID != out.Room.ID || q.Op == "post" && q.Text == st.draft {
				st.draft = ""
			}
			st.current = out
			if q.Op == "create" {
				st.selected = nil
				st.title = ""
			}
		})
	}()
}

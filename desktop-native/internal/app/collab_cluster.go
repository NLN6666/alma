package app

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

type clusterNode struct {
	Seat, Roster, User, DeviceID, Name string
	Bots                               int
}
type clusterView struct {
	SupportsRooms, Live               bool
	Rooms                             []clusterRoomSummary
	User, Project, DeviceID, Presence string
	Now, Until                        time.Time
	Interval                          int
	Nodes                             []clusterNode
}
type clusterCommand struct {
	Profile  string `json:"profile,omitempty"`
	Roster   string `json:"roster,omitempty"`
	User     string `json:"user"`
	Op       string `json:"op"`
	DeviceID string `json:"deviceId"`
	Presence string `json:"presence,omitempty"`
	Name     string `json:"name,omitempty"`
	Bots     int    `json:"bots,omitempty"`
}

type projectCluster struct {
	chats        map[string]*clusterChat
	form         clusterForm
	hostForm     *teamHostForm
	view         clusterView
	policy       *clusterPolicy
	policyCancel context.CancelFunc
	replacing    *clusterReplacement
	cancel       context.CancelFunc
	ctx          context.Context
	live         *clusterLive
	liveReady    bool
	hostHandoff  bool
	notice, task string
}

type clusterReplacement struct {
	cancel context.CancelFunc
}

func clusterAddress(user, device string) string {
	if device == "" || device == swarmZero {
		return user
	}
	return user + "/" + device
}
func clusterKey(panel, user, project string) string {
	return "alma.cluster." + linkDigest(panel, user, project)
}

// Immutable snapshots for the task worker. Never grant ADE execution from a discussion profile.
type clusterPolicy struct {
	policy         swarmPolicy
	digest, device string
	ctx            context.Context
}

func (cfg *clusterPolicy) settings(panel string, i linkIdentity) (swarmPolicy, string, error) {
	if cfg != nil {
		if cfg.ctx.Err() != nil || cfg.policy.Panel != panel || cfg.policy.User != i.User || cfg.policy.Project != i.Project || !swarmEnabled() {
			return swarmPolicy{}, "", errSwarm
		}
		return cfg.policy, cfg.digest, nil
	}
	return swarmSettings(panel, i)
}
func (g *projectCluster) online() bool {
	return g.ctx != nil && g.ctx.Err() == nil && g.view.Presence != ""
}
func (g *projectCluster) status() string {
	if g.liveReady {
		return "项目实时通知已连接"
	}
	if g.view.Live {
		return "实时通知未连接，仍定期同步项目"
	}
	return "定期同步项目"
}
func (g *projectCluster) stop() {
	if g.replacing != nil {
		g.replacing.cancel()
		g.replacing = nil
	}
	if g.cancel != nil {
		g.cancel()
		g.cancel = nil
	}
	g.ctx = nil
	g.live, g.liveReady = nil, false
	g.hostHandoff = false
	g.view = clusterView{}
	g.chats = nil
	g.policy = nil
	g.policyCancel = nil
	g.task = ""
}
func (s *collabState) stopClusters() {
	for _, g := range s.clusters {
		g.stop()
	}
	s.clusters = nil
}
func clusterExchange(ctx context.Context, c *collab.Client, project string, q clusterCommand) (clusterView, error) {
	var v clusterView
	err := c.PostProjectJSON(ctx, project, "cluster", q, func(body io.Reader) error { return json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&v) })
	if err != nil {
		return clusterView{}, err
	}
	if !validClusterView(project, q, v) {
		return clusterView{}, errSwarm
	}
	return v, nil
}

func clusterRemoval(v clusterView) clusterCommand {
	return clusterCommand{User: v.User, Op: "remove", DeviceID: v.DeviceID, Presence: v.Presence}
}

func retireCluster(ctx context.Context, c *collab.Client, project string, q clusterCommand) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	_, err := clusterExchange(ctx, c, project, q)
	return err
}

func clusterID(s string) bool {
	return s != swarmZero && validLinkID.MatchString(s) && strings.ToLower(s) == s
}

func validClusterView(project string, q clusterCommand, v clusterView) bool {
	if v.User != q.User || v.Project != project || v.DeviceID != q.DeviceID {
		return false
	}
	if q.Op == "remove" {
		return true
	}
	if !clusterID(v.Presence) || q.Op != "join" && v.Presence != q.Presence || v.Interval < 1 || v.Interval > 60 || v.Now.IsZero() ||
		v.Until.Sub(v.Now) <= 0 || v.Until.Sub(v.Now) > 5*time.Minute || len(v.Nodes) > 33 {
		return false
	}
	nodes := make(map[[2]string]bool, len(v.Nodes))
	seats := make(map[string]bool, len(v.Nodes))
	self := false
	for _, node := range v.Nodes {
		key := [2]string{node.User, node.DeviceID}
		if !clusterID(node.User) || !clusterID(node.DeviceID) || node.Bots < 1 || node.Bots > 128 || nodes[key] {
			return false
		}
		nodes[key] = true
		if node.Seat != "" && node.Seat != swarmZero {
			if !clusterID(node.Seat) || seats[node.Seat] {
				return false
			}
			seats[node.Seat] = true
		}
		self = self || node.User == v.User && node.DeviceID == v.DeviceID
	}
	return self
}

type clusterLive struct {
	ctx     context.Context
	cancel  context.CancelFunc
	refresh chan struct{}
}

type clusterSchedule struct {
	deadline, pulseAt time.Time
}

func (s clusterSchedule) next(ctx context.Context, pulse clusterCommand, refresh <-chan struct{}) (clusterCommand, bool) {
	if wait := time.Until(s.pulseAt); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return clusterCommand{}, false
		case <-timer.C:
		case <-refresh:
			// A hint cannot hold the renewal deadline behind refresh traffic.
			if time.Now().Before(s.pulseAt) {
				return clusterCommand{User: pulse.User, Op: "sync", DeviceID: pulse.DeviceID, Presence: pulse.Presence}, true
			}
		}
	}
	return pulse, ctx.Err() == nil
}

func (s clusterSchedule) requestDeadline(start time.Time, op string) time.Time {
	limit := start.Add(10 * time.Second)
	if !s.deadline.IsZero() && s.deadline.Before(limit) {
		limit = s.deadline
	}
	if op == "sync" && s.pulseAt.Before(limit) {
		limit = s.pulseAt
	}
	return limit
}

func (s *clusterSchedule) observe(start, now time.Time, op string, v clusterView) bool {
	if op != "sync" {
		s.deadline = start.Add(v.Until.Sub(v.Now))
		s.pulseAt = now.Add(time.Duration(v.Interval) * time.Second)
		if s.deadline.Before(s.pulseAt) {
			s.pulseAt = s.deadline
		}
		if op == "join" && v.SupportsRooms {
			s.pulseAt = now // Register the independent room seat immediately.
		}
	}
	return now.Before(s.deadline)
}

// The live channel carries references, not authority. Read through the original
// authenticated device/session and only announce the exact, current revision.
func clusterTaskHint(ctx context.Context, v clusterView, h collab.LiveHint, call func(linkIdentity) swarmCall) (string, bool) {
	version, err := strconv.ParseInt(h.Version, 10, 64)
	if h.Type != "task" || !clusterID(h.Task) || !clusterID(h.ID) || err != nil || version < 1 ||
		strconv.FormatInt(version, 10) != h.Version || h.Revision < 1 {
		return "", false
	}
	i := linkIdentity{User: v.User, Project: v.Project, Task: h.Task, Version: h.Version}
	snap, err := call(i)(ctx, swarmRequest{Op: "sync", ID: h.ID})
	x := snap.find(h.ID)
	if err != nil || snap.Now.IsZero() || x.ID == "" || x.Version != h.Version || x.Revision != h.Revision {
		return "", false
	}
	switch x.Status {
	case "pending":
		return x.Status, x.Target == v.User && x.TargetDevice == v.DeviceID && x.Until.After(snap.Now)
	case "done", "rejected":
		return x.Status, x.From == v.User && x.FromDevice == v.DeviceID
	default:
		return "", false
	}
}

func (a *App) watchCluster(g *projectCluster, ws *clusterLive, client *collab.Client, v clusterView) {
	type receipt struct {
		key [2]string
		rev int
	}
	var history [128]receipt
	seen := make(map[[2]string]int, len(history))
	cursor := 0
	active := func() bool {
		return ws.ctx.Err() == nil && g.live == ws && g.online() && a.collab.clusters[v.Project] == g
	}
	client.WatchCenter(ws.ctx, v.Project, "cluster", v.User, v.DeviceID, v.Presence, func(h collab.LiveHint) {
		switch h.Type {
		case "ready", "offline":
			a.update(func() {
				if active() {
					g.liveReady = h.Type == "ready"
				}
			})
			if h.Type == "offline" {
				return
			}
			fallthrough
		case "refresh":
			select {
			case ws.refresh <- struct{}{}:
			default:
			}
		case "task":
			key := [2]string{h.Task, h.ID}
			if h.Revision <= seen[key] {
				return
			}
			ctx, cancel := context.WithTimeout(ws.ctx, 8*time.Second)
			status, ok := clusterTaskHint(ctx, v, h, func(i linkIdentity) swarmCall {
				return swarmClientCall(client, i, v.DeviceID, v.Presence)
			})
			cancel()
			if !ok {
				return
			}
			if old := history[cursor]; old.rev != 0 && seen[old.key] == old.rev {
				delete(seen, old.key)
			}
			history[cursor] = receipt{key, h.Revision}
			cursor = (cursor + 1) % len(history)
			seen[key] = h.Revision
			a.update(func() {
				if !active() {
					return
				}
				g.task = h.Task
				f := a.collab.links.flow
				if f != nil && f.swarm != nil && f.target.Project == v.Project && f.target.Task == h.Task &&
					f.target.Version == h.Version && a.linkActive(f) && !f.swarm.busy && !f.swarm.offline {
					// Cluster profiles require explicit approval. Sync cannot bind
					// or renew the discussion lease or claim the invitation.
					a.swarmSend(f, []swarmRequest{{Op: "sync"}}, nil)
				} else {
					a.pushToast(toastSuccess, "Bot 集群", "已核实 · 任务 "+cpShortID(h.Task)+" · "+swarmLabels[status])
				}
			})
		}
	})
}

func (a *App) installClusterPolicy(g *projectCluster, p swarmPolicy, v clusterView, remember bool) {
	if g.policyCancel != nil {
		g.policyCancel()
		for _, chat := range g.chats {
			chat.busy = false
		}
	}
	ctx, cancel := context.WithCancel(g.ctx)
	g.policyCancel = cancel
	id := clusterKey(p.Panel, p.User, p.Project)
	g.policy = &clusterPolicy{p, linkDigest(id, qwPaUUID(), v.DeviceID, v.Presence), v.DeviceID, ctx}
	if f := a.collab.links.flow; f != nil && f.target.Project == p.Project && f.swarm != nil {
		f.swarm.disconnect(errSwarm)
	}
	g.notice = ""
	if remember && !saveClusterProfile(id, p) {
		cvLocalDel(id)
		g.notice = "系统凭据库不可用，本次仅临时加入。"
	}
}

func (a *App) startCluster(g *projectCluster, p swarmPolicy, remember bool) {
	a.connectCluster(g, p, remember, false)
}

func (a *App) handoffCluster(ctx context.Context, g *projectCluster, pending *clusterReplacement, previous *clusterPolicy, p swarmPolicy, v clusterView, remember bool) ([]clusterRoomSummary, bool) {
	type result struct {
		rooms     []clusterRoomSummary
		committed bool
	}
	var decide sync.Once
	done := make(chan result, 1)
	stop := context.AfterFunc(ctx, func() {
		decide.Do(func() { done <- result{} })
	})
	defer stop()
	a.update(func() {
		decide.Do(func() {
			if ctx.Err() != nil || a.collab.clusters[p.Project] != g || g.replacing != pending || g.policy != previous || !g.online() {
				done <- result{}
				return
			}
			g.cancel()
			g.ctx, g.cancel, g.replacing = ctx, pending.cancel, nil
			g.live, g.liveReady = nil, false
			g.hostHandoff = v.SupportsRooms
			g.task = ""
			rooms := g.view.Rooms
			g.view = v
			a.installClusterPolicy(g, p, v, remember)
			a.sbTouch()
			done <- result{rooms: rooms, committed: true}
		})
	})
	// The UI commit and cancellation cannot both decide. Once committed, even
	// immediate cancellation must retire the old presence, not the new one.
	out := <-done
	return out.rooms, out.committed
}

func (a *App) connectCluster(g *projectCluster, p swarmPolicy, remember, replace bool) {
	s := &a.collab
	if webBuild || !swarmEnabled() || s.native.session == nil || g.replacing != nil || g.hostHandoff || !p.Enabled ||
		p.Mode != "ask" || !p.usesBots() || !p.destination() || p.User != s.native.session.Session.UserID || p.Panel != s.native.session.Base ||
		replace && (!g.online() || g.policy == nil) || !replace && g.cancel != nil {
		return
	}
	client := s.native.session.Client
	local := a.client
	var previous *clusterPolicy
	var retire clusterCommand
	if replace {
		previous = g.policy
		old := previous.policy
		p.RoomProfile = old.RoomProfile
		if old.Avatar == p.Avatar && old.BotID == p.BotID && old.RoomID == p.RoomID && maps.Equal(old.BotRoles, p.BotRoles) {
			// A provider change only renews the local approval, not the
			// server's device presence, roster, or room seat.
			a.installClusterPolicy(g, p, g.view, remember)
			return
		}
		retire = clusterRemoval(g.view)
	}
	if p.RoomProfile == "" {
		p.RoomProfile = qwPaUUID()
	}
	root := a.collabNativeCtx()
	ctx, cancel := context.WithCancel(root)
	var pending *clusterReplacement
	if replace {
		pending = &clusterReplacement{cancel: cancel}
		g.replacing = pending
		g.notice = centerL("hostUpdating", "Updating the project Bot host…")
	} else {
		g.cancel, g.ctx = cancel, ctx
		g.notice = "正在核实项目成员和设备…"
	}
	go func() {
		defer func() {
			a.update(func() {
				if s.clusters[p.Project] != g {
					return
				}
				if pending != nil && g.replacing == pending {
					g.replacing = nil
					g.notice = centerL("hostUpdateFailed", "The update could not be confirmed. The previous configuration was not replaced.")
					return
				}
				if g.ctx != ctx {
					return
				}
				policy := g.policy
				g.stop()
				g.notice = "连接已停止。请检查项目权限和网络，然后重新加入。"
				if f := s.links.flow; f != nil && f.swarm != nil && policy != nil && f.swarm.cluster == policy {
					f.swarm.disconnect(errSwarm)
				}
			})
		}()
		defer cancel()
		q := clusterCommand{User: p.User, Op: "join", DeviceID: qwPaUUID(), Name: p.Avatar, Bots: len(p.BotRoles)}
		var live *clusterLive
		var schedule clusterSchedule
		var oldRooms []clusterRoomSummary
		retiring := ""
		for ctx.Err() == nil {
			var refresh <-chan struct{}
			if live != nil {
				refresh = live.refresh
			}
			request, ok := schedule.next(ctx, q, refresh)
			if !ok {
				return
			}
			start := time.Now()
			req, end := context.WithDeadline(ctx, schedule.requestDeadline(start, request.Op))
			if request.Profile != "" {
				rosterCtx, done := context.WithTimeout(req, 3*time.Second)
				if board, e := projectRoster(rosterCtx, local, p, linkIdentity{User: p.User, Project: p.Project}, false); e == nil {
					var names []string
					for _, b := range board.Bots {
						if !strings.Contains(b.Slug, ":") {
							names = append(names, b.Slug)
						}
					}
					request.Roster = strings.Join(names, " ")
				}
				done()
			}
			v, err := clusterExchange(req, client, p.Project, request)
			end()
			if err != nil {
				if request.Op == "sync" {
					continue // The ordinary heartbeat remains authoritative.
				}
				return
			}
			if !schedule.observe(start, time.Now(), request.Op, v) {
				return
			}
			joining := request.Op == "join"
			if joining && pending != nil {
				// The old presence and its approvals stay live until the new
				// join has a verified receipt. Do not clear the sealed profile
				// or detach its durable room seat on a rejected join.
				var committed bool
				oldRooms, committed = a.handoffCluster(ctx, g, pending, previous, p, v, remember)
				if !committed {
					_ = retireCluster(root, client, p.Project, clusterRemoval(v))
					return
				}
				if retireCluster(root, client, p.Project, retire) != nil {
					// Keep the new presence alive, but don't try to claim a
					// durable room seat until the old presence has expired.
					retiring = retire.DeviceID
					schedule.pulseAt = time.Now()
				}
			}
			watch := v.Live && live == nil
			if watch {
				liveCtx, stop := context.WithCancel(ctx)
				live = &clusterLive{liveCtx, stop, make(chan struct{}, 1)}
			} else if !v.Live && live != nil {
				live.cancel()
				live = nil
			}
			ws := live
			syncRoomState := pending == nil || v.selfSeat() != "" || !v.SupportsRooms
			carriedRooms := oldRooms
			if syncRoomState {
				oldRooms = nil
			}
			a.update(func() {
				if ctx.Err() != nil || s.clusters[p.Project] != g {
					return
				}
				if joining && pending == nil {
					a.installClusterPolicy(g, p, v, remember)
				}
				old := g.view.Rooms
				if g.live != ws {
					g.live, g.liveReady = ws, false
				}
				g.view = v
				if syncRoomState {
					if g.hostHandoff {
						g.hostHandoff = false
						a.sbTouch()
					}
					if carriedRooms != nil {
						old = carriedRooms
					}
					a.syncClusterChat(g, old, start)
				}
			})
			if watch {
				go a.watchCluster(g, ws, client, v)
			}
			if request.Op != "sync" {
				q = clusterCommand{User: p.User, Op: "pulse", DeviceID: v.DeviceID, Presence: v.Presence}
				if retiring != "" && !slices.ContainsFunc(v.Nodes, func(n clusterNode) bool { return n.User == p.User && n.DeviceID == retiring }) {
					retiring = ""
					schedule.pulseAt = time.Now()
				}
				if v.SupportsRooms && retiring == "" {
					q.Profile = p.RoomProfile
				}
			}
		}
	}()
}

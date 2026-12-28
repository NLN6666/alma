package app

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

type clusterNode struct {
	Seat, Roster                    string
	User, DeviceID, Name, PublicKey string
	Bots                            int
}
type clusterView struct {
	SupportsRooms                                   bool
	Rooms                                           []clusterRoomSummary
	User, Project, DeviceID, Presence, Relay, Token string
	Now, Until                                      time.Time
	Interval                                        int
	Nodes                                           []clusterNode
}
type clusterCommand struct {
	Profile   string `json:"profile,omitempty"`
	Roster    string `json:"roster,omitempty"`
	User      string `json:"user"`
	Op        string `json:"op"`
	DeviceID  string `json:"deviceId"`
	Presence  string `json:"presence,omitempty"`
	Name      string `json:"name,omitempty"`
	PublicKey string `json:"publicKey,omitempty"`
	Bots      int    `json:"bots,omitempty"`
}

type projectCluster struct {
	chats        map[string]*clusterChat
	form         clusterForm
	view         clusterView
	peers        *projectPeers
	policy       *clusterPolicy
	cancel       context.CancelFunc
	ctx          context.Context
	notice, task string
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
func (g *projectCluster) online() bool { return g.peers != nil && g.peers.ctx.Err() == nil }
func (g *projectCluster) stop() {
	if g.cancel != nil {
		g.cancel()
		g.cancel = nil
	}
	g.ctx = nil
	if g.peers != nil {
		g.peers.cancel()
		g.peers = nil
	}
	g.view = clusterView{}
	g.chats = nil
	g.policy = nil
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
	if v.User != q.User || v.Project != project || v.DeviceID != q.DeviceID {
		return clusterView{}, errSwarm
	}
	if q.Op == "remove" {
		return v, nil
	}
	if !validLinkID.MatchString(v.Presence) || v.Presence == swarmZero || q.Op == "pulse" && q.Presence != v.Presence || v.Interval < 1 || v.Interval > 60 || v.Until.Sub(v.Now) <= 0 || v.Until.Sub(v.Now) > 5*time.Minute || collabBase(v.Relay) == "" || v.Token == "" || len(v.Nodes) > 33 {
		return clusterView{}, errSwarm
	}
	return v, nil
}

// Each endpoint generates an ephemeral key locally. CollabPanel authenticates the
// directory, but never sees the private key or the pairwise ECDH result.
func clusterLinks(ctx context.Context, panel string, v clusterView, key *ecdh.PrivateKey) (*projectPeers, error) {
	i := linkIdentity{User: v.User, Project: v.Project}
	links := map[string]*projectPeer{}
	self := false
	for _, node := range v.Nodes {
		if !validLinkID.MatchString(node.User) || !validLinkID.MatchString(node.DeviceID) || node.DeviceID == swarmZero {
			return nil, errSwarm
		}
		if node.User == v.User && node.DeviceID == v.DeviceID {
			if self || node.PublicKey != base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()) {
				return nil, errSwarm
			}
			self = true
			continue
		}
		address := clusterAddress(node.User, node.DeviceID)
		if links[address] != nil {
			return nil, errSwarm
		}
		raw, err := base64.StdEncoding.DecodeString(node.PublicKey)
		if err != nil {
			continue
		}
		pub, err := ecdh.X25519().NewPublicKey(raw)
		if err != nil {
			continue
		}
		secret, err := key.ECDH(pub)
		if err != nil {
			continue
		}
		links[address] = &projectPeer{in: pairedWire(secret, panel, i, node.User, node.DeviceID, v.User, v.DeviceID), out: pairedWire(secret, panel, i, v.User, v.DeviceID, node.User, node.DeviceID)}
	}
	if !self {
		return nil, errSwarm
	}
	ctx, cancel := context.WithCancel(ctx)
	ps := &projectPeers{ctx: ctx, cancel: cancel, identity: i, device: v.DeviceID, base: strings.TrimRight(v.Relay, "/"), http: &http.Client{CheckRedirect: swarmNoRedirect}, links: links, last: "等待邀请或回执"}
	ps.token.Store(v.Token)
	return ps, nil
}

func (a *App) clusterReceive(g *projectCluster, ps *projectPeers, node clusterNode, panel, presence string, e projectEvent) {
	if !validLinkID.MatchString(e.Task) || e.Version == "" || ps.ctx.Err() != nil {
		return
	}
	i := ps.identity
	i.Task, i.Version = e.Task, e.Version
	ctx, cancel := context.WithTimeout(ps.ctx, 8*time.Second)
	defer cancel()
	call := devicePanel(panel, i, ps.device, presence)
	snap, err := call(ctx, swarmRequest{Op: "sync", ID: e.ID})
	x := snap.find(e.ID)
	from, to := node.DeviceID, ps.device
	if e.Status != "pending" {
		from, to = to, from
	}
	if err != nil || x.Version != i.Version || x.FromDevice != from || x.TargetDevice != to || !e.matches(x, i.User, node.User) {
		return
	}
	a.update(func() {
		if g.peers != ps || !g.online() || a.collab.clusters[i.Project] != g {
			return
		}
		g.task = i.Task
		ps.last = "已核实 · 任务 " + cpShortID(i.Task) + " · " + swarmLabels[x.Status]
		f := a.collab.links.flow
		if f != nil && f.swarm != nil && f.target.Project == i.Project && f.target.Task == i.Task && f.target.Version == i.Version && a.linkActive(f) && !f.swarm.busy && !f.swarm.offline {
			a.swarmSend(f, []swarmRequest{{Op: "sync", ID: e.ID}}, nil)
		} else {
			a.pushToast(toastSuccess, "Bot 集群", ps.last)
		}
	})
}

func (a *App) startCluster(g *projectCluster, p swarmPolicy, remember bool) {
	s := &a.collab
	if webBuild || !swarmEnabled() || s.native.session == nil || g.cancel != nil || !p.usesBots() || !p.destination() || p.User != s.native.session.Session.UserID || p.Panel != s.native.session.Base {
		return
	}
	client := s.native.session.Client
	local := a.client
	if p.RoomProfile == "" {
		p.RoomProfile = qwPaUUID()
	}
	ctx, cancel := context.WithCancel(a.collabNativeCtx())
	g.cancel = cancel
	g.ctx = ctx
	g.notice = "正在核实项目成员和设备…"
	id := clusterKey(p.Panel, p.User, p.Project)
	go func() {
		defer func() {
			a.update(func() {
				if g.ctx != ctx || s.clusters[p.Project] != g {
					return
				}
				g.stop()
				g.notice = "连接已停止。请检查项目权限、网络和管理员的中继配置，然后重新加入。"
				if f := s.links.flow; f != nil && f.target.Project == p.Project && f.swarm != nil {
					f.swarm.disconnect(errSwarm)
				}
			})
		}()
		defer cancel()
		key, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return
		}
		q := clusterCommand{User: p.User, Op: "join", DeviceID: qwPaUUID(), Name: p.Avatar, Bots: len(p.BotRoles), PublicKey: base64.StdEncoding.EncodeToString(key.PublicKey().Bytes())}
		var previous clusterView
		var peers *projectPeers
		var deadline time.Time
		for ctx.Err() == nil {
			start := time.Now()
			limit := start.Add(10 * time.Second)
			if !deadline.IsZero() && deadline.Before(limit) {
				limit = deadline
			}
			req, end := context.WithDeadline(ctx, limit)
			if q.Profile != "" {
				rosterCtx, done := context.WithTimeout(req, 3*time.Second)
				q.Roster = ""
				if board, e := projectRoster(rosterCtx, local, p, linkIdentity{User: p.User, Project: p.Project}, false); e == nil {
					var names []string
					for _, b := range board.Bots {
						if !strings.Contains(b.Slug, ":") {
							names = append(names, b.Slug)
						}
					}
					q.Roster = strings.Join(names, " ")
				}
				done()
			}
			v, err := clusterExchange(req, client, p.Project, q)
			end()
			if err != nil {
				return
			}
			deadline = start.Add(v.Until.Sub(v.Now))
			if !time.Now().Before(deadline) {
				return
			}
			if peers == nil || previous.Relay != v.Relay || !slices.Equal(previous.Nodes, v.Nodes) {
				if peers != nil {
					peers.cancel()
				}
				peers, err = clusterLinks(ctx, p.Panel, v, key)
				if err != nil {
					return
				}
				ps := peers
				for _, n := range v.Nodes {
					if peer := ps.links[clusterAddress(n.User, n.DeviceID)]; peer != nil {
						go peer.listen(ps, "", func(e projectEvent) { a.clusterReceive(g, ps, n, p.Panel, v.Presence, e) })
					}
				}
			} else {
				peers.token.Store(v.Token)
			}
			v.Token = ""
			previous = v
			ps := peers
			joining := q.Op == "join"
			save := remember && joining
			a.update(func() {
				if ctx.Err() != nil || s.clusters[p.Project] != g {
					return
				}
				if g.peers == nil {
					g.notice = ""
					g.policy = &clusterPolicy{p, linkDigest(id, v.DeviceID, v.Presence), v.DeviceID, ctx}
					if f := s.links.flow; f != nil && f.target.Project == p.Project && f.swarm != nil {
						f.swarm.disconnect(errSwarm)
					}
				}
				old := g.view.Rooms
				g.peers, g.view = ps, v
				a.syncClusterChat(g, old, start)
				if save && !saveClusterProfile(id, p) {
					cvLocalDel(id)
					g.notice = "系统凭据库不可用，本次仅临时加入。"
				}
			})
			q = clusterCommand{User: p.User, Op: "pulse", DeviceID: v.DeviceID, Presence: v.Presence}
			if v.SupportsRooms {
				q.Profile = p.RoomProfile
				if joining {
					continue
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(min(time.Duration(v.Interval)*time.Second, time.Until(deadline))):
			}
		}
	}()
}

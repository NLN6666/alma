package app

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// Separate from phone and Team pairings: one narrow inbox per device pair.
// A relay cannot authorize an action, inject a prompt or proxy a local API.
type projectRelay struct {
	URL, RegistrationKey, Device string
	Peers                        []projectPair
}
type projectPair struct{ User, Device, Secret string }
type projectWire struct {
	code string
	box  cipher.AEAD
}
type projectEvent struct {
	ID, Status, Digest string
	Task, Version      string `json:",omitempty"`
	Revision           int
	Time               int64
}

const projectInbox = "/project/inbox/v1"
const projectHeader = "X-Alma-Project"

func pairedWire(key []byte, panel string, i linkIdentity, from, device, to, target string) projectWire {
	// Direction, both device identities and the full project scope bind both
	// keys. A routing code is not a decryption key or a phone pairing code.
	scope := linkDigest("alma-project-v1", panel, i.Project, i.Task, i.Version, from, device, to, target)
	material, _ := hkdf.Key(sha256.New, key, nil, scope, 64)
	block, _ := aes.NewCipher(material[:32])
	box, _ := cipher.NewGCMWithRandomNonce(block)
	return projectWire{base64.RawURLEncoding.EncodeToString(material[32:]), box}
}
func eventFor(x swarmItem) projectEvent {
	return projectEvent{ID: x.ID, Status: x.Status, Digest: linkDigest(x.ID, x.From, x.Target, x.Version, x.Purpose, x.Text, x.Result), Revision: x.Revision, Time: time.Now().Unix()}
}
func (w projectWire) encode(e projectEvent) string {
	raw, _ := json.Marshal(e)
	return base64.RawURLEncoding.EncodeToString(w.box.Seal(nil, nil, raw, nil))
}
func (w projectWire) decode(s string, now int64) (projectEvent, bool) {
	var e projectEvent
	if len(s) > 1024 {
		return e, false
	}
	data, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(data) < w.box.Overhead() {
		return e, false
	}
	raw, err := w.box.Open(nil, nil, data, nil)
	if err != nil || json.Unmarshal(raw, &e) != nil || !validLinkID.MatchString(e.ID) || len(e.Digest) != 64 || e.Revision < 1 || e.Time < now-90 || e.Time > now+15 {
		return e, false
	}
	return e, e.Status == "pending" || e.Status == "done" || e.Status == "rejected"
}
func (e projectEvent) matches(x swarmItem, user, peer string) bool {
	if e.Status == "pending" {
		user, peer = peer, user
	}
	return x.From == user && x.Target == peer && x.Status == e.Status && x.Revision == e.Revision && eventFor(x).Digest == e.Digest
}

type projectPeer struct {
	in, out projectWire
	online  atomic.Bool
}
type projectPeers struct {
	token               atomic.Value
	device              string
	http                *http.Client
	delivery            atomic.Int32
	ctx                 context.Context
	cancel              context.CancelFunc
	base, digest, lease string
	identity            linkIdentity
	links               map[string]*projectPeer
	last                string // UI thread only
}

func (r *swarmRoom) stopPeers() {
	if r.peers != nil {
		r.peers.cancel()
		r.peers = nil
	}
}
func (ps *projectPeers) status() string {
	online := 0
	for _, p := range ps.links {
		if p.online.Load() {
			online++
		}
	}
	status := fmt.Sprintf("Relay · 本机加密收件通道 %d/%d · %s", online, len(ps.links), ps.last)
	switch ps.delivery.Load() {
	case 1:
		status += " · 最近通知已送达通道，非业务确认"
	case -1:
		status += " · 最近通知未确认，请以项目记录为准"
	}
	return status
}
func newProjectPeers(ctx context.Context, cfg projectRelay, panel string, i linkIdentity, digest, lease string) (*projectPeers, error) {
	base := strings.TrimRight(cfg.URL, "/")
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || !validLinkID.MatchString(cfg.Device) || len(cfg.Peers) == 0 || len(cfg.Peers) > 32 {
		return nil, errSwarm
	}
	links := map[string]*projectPeer{}
	for _, pair := range cfg.Peers {
		key, err := base64.StdEncoding.DecodeString(pair.Secret)
		if err != nil || len(key) != 32 || pair.User == i.User || !validLinkID.MatchString(pair.User) || !validLinkID.MatchString(pair.Device) || pair.Device == cfg.Device || links[pair.User] != nil {
			return nil, errSwarm
		}
		links[pair.User] = &projectPeer{in: pairedWire(key, panel, i, pair.User, pair.Device, i.User, cfg.Device), out: pairedWire(key, panel, i, i.User, cfg.Device, pair.User, pair.Device)}
	}
	ctx, cancel := context.WithCancel(ctx)
	return &projectPeers{http: &http.Client{CheckRedirect: swarmNoRedirect}, ctx: ctx, cancel: cancel, base: base, digest: digest, lease: lease, identity: i, links: links, last: "等待邀请或回执"}, nil
}
func (a *App) observePeers(f *linkFlow, p swarmPolicy, d string, v swarmSnapshot) {
	r := f.swarm
	if p.Relay == nil || !p.Enabled || d != r.bindingDigest || !v.bound() || f.target.Archived || webBuild {
		r.stopPeers()
		return
	}
	if r.peers != nil && r.peers.digest == d && r.peers.lease == v.Lease {
		return
	}
	r.stopPeers()
	ps, err := newProjectPeers(a.ctx, *p.Relay, p.Panel, f.target, d, v.Lease)
	if err != nil {
		r.notice = "Relay 配置无效，未开启跨设备收件。"
		return
	}
	r.peers = ps
	for user, peer := range ps.links {
		go peer.listen(ps, p.Relay.RegistrationKey, func(e projectEvent) {
			a.update(func() {
				if f.swarm != r || r.peers != ps || !a.linkActive(f) || r.busy || r.offline || ps.ctx.Err() != nil {
					return
				}
				// Read from the member's own authenticated panel. Neither a
				// notification nor an HTTP response is a business receipt.
				ps.last = "正在核实对端通知"
				go func() {
					ctx, cancel := context.WithTimeout(ps.ctx, 8*time.Second)
					defer cancel()
					snap, err := swarmPanel(p.Panel, ps.identity)(ctx, swarmRequest{Op: "sync", Lease: ps.lease, ID: e.ID, Away: swarmAway(a)})
					a.update(func() {
						if f.swarm != r || r.peers != ps || !a.linkActive(f) || ps.ctx.Err() != nil {
							return
						}
						if err != nil || snap.Lease != ps.lease || !e.matches(snap.find(e.ID), ps.identity.User, user) {
							ps.last = "通知未核实，未派发"
							return
						}
						ps.last = "已核实 · " + cpShortID(e.ID) + " · " + swarmLabels[e.Status]
						if !r.busy && snap.Now.After(r.view.Now) {
							a.swarmObserve(f, snap, swarmPanel(p.Panel, ps.identity), func() bool { return swarmAway(a) })
						}
					})
				}()
			})
		})
	}
}
func (ps *projectPeers) send(x swarmItem) {
	ps.sendTask(x, "")
}

func (ps *projectPeers) sendTask(x swarmItem, task string) {
	user := x.From
	device := x.FromDevice
	if x.Status == "pending" && x.From == ps.identity.User {
		user = x.Target
		device = x.TargetDevice
	} else if x.Target != ps.identity.User || (x.Status != "done" && x.Status != "rejected") {
		return
	}
	if ps.device != "" {
		user = clusterAddress(user, device)
	} else if x.Version != ps.identity.Version {
		return
	}
	p := ps.links[user]
	if p == nil {
		return
	}
	e := eventFor(x)
	if ps.device != "" {
		e.Task, e.Version = task, x.Version
	}
	go func() {
		ctx, cancel := context.WithTimeout(ps.ctx, 6*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, "POST", ps.base+"/c/"+p.out.code+projectInbox, nil)
		if err != nil {
			return
		}
		req.Header.Set(projectHeader, p.out.encode(e))
		res, err := ps.http.Do(req)
		if err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusNoContent {
				ps.delivery.Store(1)
				return
			}
		}
		ps.delivery.Store(-1)
	}()
}

// Alma-relay protocol 1, bounded bodyless notifications only. Do not
// forward requests, WebSockets or arbitrary paths to the sidecar.
func (p *projectPeer) listen(ps *projectPeers, key string, receive func(projectEvent)) {
	ctx := ps.ctx
	seen := map[string]int64{}
	for ctx.Err() == nil {
		if token, ok := ps.token.Load().(string); ok {
			key = token
		}
		p.session(ps, key, seen, receive)
		p.online.Store(false)
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}
func (p *projectPeer) session(ps *projectPeers, key string, seen map[string]int64, receive func(projectEvent)) {
	ctx := ps.ctx
	hash := sha256.Sum256([]byte(p.in.code))
	th := hex.EncodeToString(hash[:])
	dial, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	ws, _, err := websocket.Dial(dial, "wss"+strings.TrimPrefix(ps.base, "https")+"/agent?th="+th, projectDialOptions(ps.http))
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(16 << 10)
	reg := map[string]any{"t": "register", "tokenHash": th, "proto": 1, "name": "Alma Project"}
	if key != "" {
		reg["key"] = key
	}
	var ack struct{ T string }
	if wsjson.Write(dial, ws, reg) != nil || wsjson.Read(dial, ws, &ack) != nil || ack.T != "registered" {
		return
	}
	p.online.Store(true)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				ping, end := context.WithTimeout(ctx, 8*time.Second)
				err := ws.Ping(ping)
				end()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	for {
		var frame struct {
			T, Method, Path string
			ID              json.RawMessage
			Headers         map[string]string
		}
		if wsjson.Read(ctx, ws, &frame) != nil || frame.T == "error" {
			return
		}
		if frame.T != "hreq" {
			continue
		}
		status := 403
		if frame.Method == "POST" && frame.Path == projectInbox {
			now := time.Now().Unix()
			for k, s := range frame.Headers {
				if !strings.EqualFold(k, projectHeader) {
					continue
				}
				e, ok := p.in.decode(s, now)
				if !ok {
					break
				}
				for id, until := range seen {
					if until < now {
						delete(seen, id)
					}
				}
				id := fmt.Sprintf("%s:%d", e.ID, e.Revision)
				if seen[id] == 0 && len(seen) < 128 {
					seen[id] = e.Time + 90
					receive(e)
					status = 204
				}
				break
			}
		}
		if wsjson.Write(ctx, ws, map[string]any{"t": "hres", "id": frame.ID, "status": status, "headers": map[string]string{}}) != nil || wsjson.Write(ctx, ws, map[string]any{"t": "hend", "id": frame.ID}) != nil {
			return
		}
	}
}

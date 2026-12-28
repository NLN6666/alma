//go:build !js

package app

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabClusterPairing(t *testing.T) {
	i, p, x := swarmFixture(t)
	var keys []*ecdh.PrivateKey
	var nodes []clusterNode
	for _, user := range []string{i.User, i.User, x.From} {
		k, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
		nodes = append(nodes, clusterNode{User: user, DeviceID: qwPaUUID(), PublicKey: base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())})
	}
	links := func(idx int, project string) *projectPeers {
		v := clusterView{User: nodes[idx].User, Project: project, DeviceID: nodes[idx].DeviceID, Nodes: nodes}
		ps, err := clusterLinks(t.Context(), p.Panel, v, keys[idx])
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ps.cancel)
		return ps
	}
	address := func(j int) string { return clusterAddress(nodes[j].User, nodes[j].DeviceID) }
	a, b, c := links(0, i.Project), links(1, i.Project), links(2, i.Project)
	e := eventFor(x)
	e.Task = i.Task
	e.Version = i.Version
	for j, dst := range []*projectPeers{b, c} {
		data := a.links[address(j+1)].out.encode(e)
		if got, ok := dst.links[address(0)].in.decode(data, e.Time); !ok || got != e {
			t.Fatal("pair did not exchange event")
		}
		if _, ok := links(j+1, qwPaUUID()).links[address(0)].in.decode(data, e.Time); ok {
			t.Fatal("cross-project replay")
		}
		if _, ok := dst.links[address(0)].out.decode(data, e.Time); ok {
			t.Fatal("reflection")
		}
	}
	x.From = i.User
	x.Chain = []string{i.User}
	x.FromDevice = nodes[0].DeviceID
	x.TargetDevice = nodes[1].DeviceID
	if p.decision(i, x, false, time.Now()) != "ask" {
		t.Fatal("sibling device must require approval")
	}
	x.TargetDevice = x.FromDevice
	if p.decision(i, x, false, time.Now()) != "deny" {
		t.Fatal("device self-invite")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cfg := clusterPolicy{p, "policy", nodes[1].DeviceID, ctx}
	cancel()
	if _, _, err := cfg.settings(p.Panel, i); err == nil {
		t.Fatal("session survived exit")
	}
}
func TestCollabClusterPresence(t *testing.T) {
	i, p, _ := swarmFixture(t)
	t.Setenv("ALMA_SWARM_FILE", "")
	p.BotID, p.BotRoles, p.Mode = "bot", map[string]string{"bot": "review"}, "ask"
	presence := qwPaUUID()
	revoked := make(chan struct{})
	panel := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		out := json.NewEncoder(w)
		switch r.URL.Path {
		case "/auth/providers":
			_ = out.Encode(collab.AuthProviders{})
		case "/auth/csrf":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Csrf", Value: "csrf", Secure: true, HttpOnly: true, Path: "/"})
			_ = out.Encode(map[string]string{"token": "csrf"})
		case "/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "session", Secure: true, HttpOnly: true, Path: "/"})
			w.WriteHeader(204)
		case "/api/session":
			_ = out.Encode(collab.SessionView{UserID: i.User})
		case "/api/projects/" + i.Project + "/cluster":
			var q clusterCommand
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			if q.Op == "pulse" && q.Presence == presence {
				close(revoked)
				w.WriteHeader(403)
				return
			}
			if q.Op != "join" || q.User != i.User || q.Name != p.Avatar || q.Bots != 1 || q.Presence != "" {
				t.Error("invalid device registration")
				w.WriteHeader(400)
				return
			}
			now := time.Now()
			_ = out.Encode(clusterView{User: q.User, DeviceID: q.DeviceID, Project: i.Project, Presence: presence, Relay: "https://relay.invalid", Token: "test", Now: now, Until: now.Add(4 * time.Second), Interval: 1, Nodes: []clusterNode{{User: q.User, DeviceID: q.DeviceID, Name: q.Name, PublicKey: q.PublicKey, Bots: 1}}})
		default:
			t.Error("unexpected request", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer panel.Close()
	st, err := collab.LoginPassword(t.Context(), panel.URL, "", "alice", "pw", collab.ClientOptions{Transport: panel.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Client.Close()
	p.Panel = st.Base
	a, _ := liveApp()
	a.ctx = t.Context()
	updates := make(chan func(), 4)
	a.post = func(fn func()) { updates <- fn }
	g := &projectCluster{}
	defer g.stop()
	a.collab.native.session = st
	a.collab.clusters = map[string]*projectCluster{i.Project: g}
	a.startCluster(g, p, false)
	step := func() {
		t.Helper()
		select {
		case fn := <-updates:
			fn()
		case <-time.After(4 * time.Second):
			t.Fatal("missing cluster update")
		}
	}
	step()
	if !g.online() || g.view.Presence != presence || g.view.Token != "" {
		t.Fatal("did not activate project channel", g.notice)
	}
	policy := g.policy
	a.collab.dropFlow()
	a.collab.hide()
	if !g.online() {
		t.Fatal("navigation stopped project presence")
	}
	step()
	select {
	case <-revoked:
	default:
		t.Fatal("no heartbeat")
	}
	if g.online() || len(g.view.Nodes) != 0 {
		t.Fatal("revoked directory still visible")
	}
	if _, _, err := policy.settings(st.Base, i); err == nil {
		t.Fatal("revoked policy retained")
	}
}

func TestCollabClusterNative(t *testing.T) {
	i, p, _ := swarmFixture(t)
	t.Setenv("ALMA_SWARM_FILE", "")
	a, _ := liveApp()
	a.collab.native.session = &collab.SessionState{Base: p.Panel, Session: collab.SessionView{UserID: i.User}}
	choices := clusterChoices([]api.BotProfile{{ID: "bot", Slug: "review", Enabled: true}, {ID: "off", Slug: "off"}}, []api.BotRoom{{ThreadID: "room", Title: "研发组", Members: []api.BotRoomMember{{BotID: "bot", Role: "reviewer", Enabled: true}}}})
	if len(choices) != 2 || choices[1].roles["bot"] == "" {
		t.Fatal(choices)
	}
	for _, width := range []int{430, 1024} {
		g := &projectCluster{form: clusterForm{open: true, choices: choices, selected: -1, name: "测试工作站", model: "local", endpoint: p.Endpoint}}
		a.collab.clusters = map[string]*projectCluster{i.Project: g}
		tt := ui.NewTester(func(c *ui.Context) {
			ui.Column(c).FillWidth().Children(func() { a.clusterView(c, theme.Light(), i.Project) })
		}, width, 650)
		tt.Frame()
		tt.Frame()
		if err := tt.Click(choices[1].title); err != nil {
			t.Fatal(err, tt.Texts())
		}
		tt.Frame()
		tt.Advance(time.Second)
		tt.Frame()
		box, ok := tt.Find("确认加入")
		if !ok || box.X+box.W > float32(width) || g.form.selected != 1 {
			t.Fatal(box, tt.Texts())
		}
		if dir := os.Getenv("ALMA_BOT_SHOTS"); dir != "" && width == 430 {
			file, err := os.Create(filepath.Join(dir, "cluster.png"))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if err = png.Encode(file, tt.Image()); err != nil {
				t.Fatal(err)
			}
		}
		if err := tt.Click("取消"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if g.form.open || g.cancel != nil {
			t.Fatal("cancel joined cluster")
		}
	}
}

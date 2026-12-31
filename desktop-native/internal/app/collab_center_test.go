//go:build !js

package app

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

// Invoked by CollabPanel's --center-pg with synthetic accounts and an
// ephemeral Kestrel certificate. Keep credentials out of flags and logs.
func TestCollabCenterPanel(t *testing.T) {
	if os.Getenv("ALMA_CENTER_PROBE") == "" {
		t.Skip("requires the isolated --center-pg host")
	}
	var cfg struct{ Base, Project, A, PasswordA, B, PasswordB, CertHash string }
	if json.NewDecoder(os.Stdin).Decode(&cfg) != nil {
		t.Fatal("missing center fixture")
	}
	u, err := url.Parse(cfg.Base)
	if err != nil || u.Scheme != "https" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1") {
		t.Fatal("only a loopback fixture is allowed")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error {
		pin := sha256.Sum256(cs.PeerCertificates[0].Raw)
		if !strings.EqualFold(hex.EncodeToString(pin[:]), cfg.CertHash) {
			return errors.New("wrong fixture certificate")
		}
		return nil
	}}}
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	type peer struct {
		st      *collab.SessionState
		profile string
		v       centerView
	}
	login := func(user, password string) *peer {
		st, err := collab.LoginPassword(ctx, cfg.Base, "", user, password, collab.ClientOptions{Transport: tr})
		if err != nil {
			t.Fatalf("center login: %v", err)
		}
		t.Cleanup(st.Client.Close)
		return &peer{st: st, profile: qwPaUUID()}
	}
	do := func(p *peer, q centerCommand) {
		t.Helper()
		q.User, q.Profile = p.st.Session.UserID, p.profile
		if q.Op != "register" {
			q.Device, q.Presence = p.v.Device, p.v.Presence
		}
		if team, ok := p.v.team(q.Team); ok {
			q.Generation = team.Generation
		}
		v, err := centerExchange(ctx, p.st.Client, cfg.Project, q)
		if err != nil {
			t.Fatalf("%s: %v", q.Op, err)
		}
		p.v = v
	}
	a, b := login(cfg.A, cfg.PasswordA), login(cfg.B, cfg.PasswordB)
	for _, p := range []*peer{a, b} {
		do(p, centerCommand{Op: "register", Name: "desktop", Discoverable: true, ClientMessageID: qwPaUUID()})
	}
	if relay := os.Getenv("ALMA_CENTER_TEST_RELAY"); relay != "" {
		testCenterRelay(t, relay, a.v, b.v)
	}
	if a.v.AlmaID == b.v.AlmaID || a.v.Device == b.v.Device {
		t.Fatal("identity collision")
	}
	do(a, centerCommand{Op: "create", ClientMessageID: qwPaUUID(), Name: "跨端验证"})
	if len(a.v.Teams) != 1 {
		t.Fatal("expected a clean fixture project")
	}
	team := a.v.Teams[0].ID
	do(a, centerCommand{Op: "invite", Team: team, Target: b.v.Device, ClientMessageID: qwPaUUID()})
	do(b, centerCommand{Op: "pulse"})
	if len(b.v.Invites) != 1 {
		t.Fatal("missing target invitation")
	}
	do(b, centerCommand{Op: "accept", Invite: b.v.Invites[0].ID})
	do(a, centerCommand{Op: "offline"})
	send := centerCommand{Op: "send", Team: team, Text: "组织者离线", ClientMessageID: qwPaUUID()}
	do(b, send)
	do(b, send)
	do(b, centerCommand{Op: "sync", Team: team})
	if len(b.v.Messages) != 1 || b.v.Messages[0].Text != send.Text || !b.v.Messages[0].CanRetract {
		t.Fatal("idempotent send or receipt failed")
	}
	for _, op := range []string{"delivered", "read", "retract"} {
		do(b, centerCommand{Op: op, Team: team, Seq: 1})
	}
	device := a.v.Device
	do(a, centerCommand{Op: "register", Name: "desktop", Discoverable: true, ClientMessageID: qwPaUUID()})
	if a.v.Device != device {
		t.Fatal("stable identity lost")
	}
	do(a, centerCommand{Op: "sync", Team: team})
	if len(a.v.Messages) != 1 || !a.v.Messages[0].Retracted || a.v.Messages[0].Text != "" {
		t.Fatal("offline tombstone missing")
	}
	legacy := legacyFixtureFor(t)
	start := legacy.begin(t, a.v, a.profile, b.v.Device)
	do(a, start)
	id := start.ClientMessageID
	req, ok := a.v.migrationByID(id)
	if !ok {
		t.Fatal("organizer cannot see its migration")
	}
	if _, err := oldTeamAction(ctx, legacy.host, req, centerCommand{Op: "announceMigration", Device: a.v.Device, Profile: a.profile}); err != nil {
		t.Fatal(err)
	}
	do(b, centerCommand{Op: "pulse"})
	req, ok = b.v.migrationByID(id)
	if !ok {
		t.Fatal("member not invited to migration")
	}
	proof := centerCommand{Op: "proveMigration", Device: b.v.Device, Invite: id}
	if _, err := oldTeamAction(ctx, legacy.member, req, proof); err != nil {
		t.Fatal(err)
	}
	proof.Op = "confirmMigration"
	proof.Migration, err = oldTeamAction(ctx, legacy.member, req, proof)
	if err != nil {
		t.Fatal(err)
	}
	do(b, proof)
	do(a, centerCommand{Op: "pulse"})
	req, ok = a.v.migrationByID(id)
	if !ok {
		t.Fatal("missing migration prior to commit")
	}
	finish := centerCommand{Op: "finishMigration", Device: a.v.Device, Profile: a.profile, Invite: id}
	finish.Migration, err = oldTeamAction(ctx, legacy.host, req, finish)
	if err != nil {
		t.Fatal(err)
	}
	do(a, finish)
	do(b, centerCommand{Op: "pulse"})
	if len(b.v.Teams) != 2 {
		t.Fatal("confirmed member did not receive migrated team")
	}
	for _, row := range b.v.Teams {
		if row.ID == team {
			continue
		}
		do(b, centerCommand{Op: "sync", Team: row.ID})
		if len(b.v.Messages) != 1 || b.v.Messages[0].Source == "" || b.v.Messages[0].Text != "Original message · 原频道" {
			t.Fatal("original message provenance or consent scope lost")
		}
	}
	do(a, centerCommand{Op: "offline"})
	do(b, centerCommand{Op: "offline"})
}

// Terminate TLS locally for the plain HTTP Node relay. The registration key
// is the actual short-lived panel response, never a test-synthesized token.
func testCenterRelay(t *testing.T, relay string, receiver, sender centerView) {
	t.Helper()
	target, err := url.Parse(relay)
	if err != nil || target.Scheme != "http" || target.Hostname() != "127.0.0.1" || target.User != nil {
		t.Fatal("expected a loopback relay")
	}
	proxy := httptest.NewTLSServer(httputil.NewSingleHostReverseProxy(target))
	defer proxy.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	ps := &projectPeers{ctx: ctx, base: proxy.URL, http: proxy.Client()}
	var dst, remote centerDevice
	for _, d := range receiver.Devices {
		if d.Device == receiver.Device {
			dst = d
		}
	}
	for _, d := range sender.Devices {
		if d.Device == receiver.Device {
			remote = d
		}
	}
	if dst.Route == "" || dst.Route != remote.Route || receiver.Token == "" {
		t.Fatal("missing per-presence route or registration token")
	}
	peer := &projectPeer{in: centerWire(receiver.Project, dst)}
	hash := sha256.Sum256([]byte(peer.in.code))
	th := hex.EncodeToString(hash[:])
	ws, _, err := websocket.Dial(ctx, "wss"+strings.TrimPrefix(proxy.URL, "https")+"/agent?th="+th, projectDialOptions(ps.http))
	if err != nil {
		t.Fatal("relay handshake failed")
	}
	defer ws.CloseNow()
	var ack struct{ T string }
	if wsjson.Write(ctx, ws, map[string]any{"t": "register", "tokenHash": th, "proto": 1, "key": "not-a-panel-token"}) != nil || wsjson.Read(ctx, ws, &ack) != nil || ack.T != "error" {
		t.Fatal("relay did not enforce the signed registration gate")
	}
	got := make(chan projectEvent, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		peer.session(ps, receiver.Token, map[string]int64{}, func(e projectEvent) { got <- e })
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !peer.online.Load() {
		select {
		case <-done:
			t.Fatal("relay refused the panel token")
		case <-ctx.Done():
			t.Fatal("registration deadline")
		case <-tick.C:
		}
	}
	centerWake(ps, sender.Project, remote)
	select {
	case e := <-got:
		if e.Digest != linkDigest("center", receiver.Project, receiver.Device) {
			t.Fatal("wake reached the wrong device")
		}
	case <-ctx.Done():
		t.Fatal("no authenticated relay wake")
	}
	cancel()
	<-done
	t.Log("signed relay registration, invalid-token rejection and routed wake passed")
}

func TestCollabCenterNativeLifecycle(t *testing.T) {
	chIsolateLocal(t)
	clusterVault.mu.Lock()
	old := clusterVault.key
	clusterVault.key = make([]byte, 32)
	clusterVault.mu.Unlock()
	t.Cleanup(func() { clusterVault.mu.Lock(); clusterVault.key = old; clusterVault.mu.Unlock() })
	i, _, _ := swarmFixture(t)
	var profile, firstSend string
	team := centerTeam{ID: qwPaUUID(), Name: "A", Generation: qwPaUUID()}
	v := centerView{User: i.User, Project: i.Project, AlmaID: qwPaUUID(), Device: qwPaUUID(), Presence: qwPaUUID(), Now: time.Now()}
	v.Until = v.Now.Add(45 * time.Second)
	team.Members = []centerMember{{User: i.User, Device: v.Device}}
	v.Devices = []centerDevice{{User: i.User, Device: v.Device, Name: "A", Online: true}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := json.NewEncoder(w)
		switch r.URL.Path {
		case "/auth/providers":
			out.Encode(collab.AuthProviders{})
		case "/auth/csrf":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Csrf", Value: "csrf", Secure: true, HttpOnly: true, Path: "/"})
			out.Encode(map[string]string{"token": "csrf"})
		case "/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "session", Secure: true, HttpOnly: true, Path: "/"})
			w.WriteHeader(204)
		case "/api/session":
			out.Encode(collab.SessionView{UserID: i.User})
		case "/api/projects/" + i.Project + "/center":
			var q centerCommand
			if json.NewDecoder(r.Body).Decode(&q) != nil || q.User != i.User || q.Profile == "" {
				t.Error("unbound request")
				w.WriteHeader(400)
				return
			}
			v.Messages = nil
			switch q.Op {
			case "register":
				if profile != "" && profile != q.Profile {
					t.Error("restored another device")
				}
				profile = q.Profile
			case "send":
				if q.Generation != team.Generation || q.ClientMessageID == "" {
					t.Error("missing scoped send identity")
				}
				if firstSend == "" {
					firstSend = q.ClientMessageID
					w.WriteHeader(503)
					return
				}
				if firstSend != q.ClientMessageID {
					t.Error("new identity on retry")
				}
				team.Last = 1
			case "sync":
				if team.Last > 0 {
					m := centerMessage{Seq: 1, Text: "private", ClientMessageID: firstSend}
					if team.Revision > 0 {
						m.Text = ""
						m.Retracted = true
					}
					v.Messages = []centerMessage{m}
				}
			case "delivered":
				team.Members[0].Delivered = q.Seq
			case "pulse":
				team.Revision++
			case "offline":
				w.WriteHeader(409)
				out.Encode(map[string]string{"code": "CENTER_PRESENCE_STALE"})
				return
			case "read":
				w.WriteHeader(403)
				return
			default:
				t.Error("unexpected action", q.Op)
				w.WriteHeader(400)
				return
			}
			v.Teams = []centerTeam{team}
			out.Encode(v)
		case "/auth/logout-all":
			w.WriteHeader(204)
		default:
			t.Error("unexpected path", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	st, err := collab.LoginPassword(t.Context(), server.URL, "", "a", "pw", collab.ClientOptions{Transport: server.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Client.Close()
	a, _ := liveApp()
	a.ctx = t.Context()
	a.collab.native.projects = []collab.ProjectSummary{{ProjectID: i.Project}}
	if a.centerFor(i.Project) != nil {
		t.Fatal("local mode opened directory")
	}
	a.collab.native.session = st
	defer a.collab.stopCenters()
	events := make(chan func(), 16)
	a.post = func(f func()) { events <- f }
	step := func() {
		t.Helper()
		select {
		case f := <-events:
			f()
		case <-time.After(4 * time.Second):
			t.Fatal("center request did not complete")
		}
	}
	s := a.centerFor(i.Project)
	do := func(q centerCommand) {
		t.Helper()
		a.centerDo(s, q)
		for s.busy {
			step()
		}
	}
	do(centerCommand{Op: "register", Name: "A"})
	if !s.connected || !s.bound {
		t.Fatal(s.status)
	}
	sealed, _ := cvLocalGet(centerKey(st, i.Project))
	if sealed == "" || strings.Contains(sealed, profile) {
		t.Fatal("profile not sealed")
	}
	a.collab.stopCenters()
	a.restoreCenters(a.collab.native.projects)
	s = a.centerFor(i.Project)
	for s.busy {
		step()
	}
	if !s.connected || s.binding.Profile != profile {
		t.Fatal("restore failed")
	}
	do(centerCommand{Op: "offline"})
	if s.connected || !s.binding.Paused || s.timer != nil {
		t.Fatal("expired lease scheduled a reconnect after explicit disconnect")
	}
	a.collab.stopCenters()
	a.restoreCenters(a.collab.native.projects)
	s = a.centerFor(i.Project)
	for s.busy {
		step()
	}
	if s.connected || !s.binding.Paused || s.timer != nil {
		t.Fatal("login ignored the saved disconnect")
	}
	do(s.registration())
	do(centerCommand{Op: "select", Team: team.ID})
	do(centerCommand{Op: "send", Team: team.ID, Text: "private"})
	if s.connected || s.pending == nil || len(s.messages) != 0 {
		t.Fatal("unacknowledged write shown as received")
	}
	do(centerCommand{Op: "retry"})
	if s.pending != nil || len(s.messages) != 1 || s.messages[0].Text != "private" || s.view.Teams[0].Members[0].Delivered != 1 {
		t.Fatal("missing delivery")
	}
	a.collab.hide()
	do(centerCommand{Op: "pulse"})
	if len(s.messages) != 1 || !s.messages[0].Retracted || s.messages[0].Text != "" {
		t.Fatal("cached withdrawn message")
	}
	do(centerCommand{Op: "read", Team: team.ID, Seq: 1})
	if s.connected || s.selected != "" || len(s.view.Devices) != 0 || len(s.messages) != 0 {
		t.Fatal("revoked device retained data")
	}
	a.centerDo(s, centerCommand{Op: "logoutAll"})
	step()
	if a.collab.native.session != nil || len(a.collab.centers) > 0 || st.Client.HasSession() {
		t.Fatal("logout left a live binding")
	}
}

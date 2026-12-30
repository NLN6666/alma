//go:build !js

package app

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabClusterRoomsNative(t *testing.T) {
	i, _, x := swarmFixture(t)
	a, _ := liveApp()
	local, remote := qwPaUUID(), qwPaUUID()
	v := clusterView{SupportsRooms: true, Project: i.Project, User: i.User, DeviceID: qwPaUUID(), Now: time.Now()}
	v.Nodes = []clusterNode{{User: i.User, Name: "工作站", DeviceID: v.DeviceID, Seat: local, Roster: "lead"}, {User: x.From, Name: "远端", DeviceID: qwPaUUID(), Seat: remote, Roster: "review"}}
	g := &projectCluster{view: v, peers: &projectPeers{ctx: t.Context()}, policy: &clusterPolicy{ctx: t.Context()}}
	a.collab.clusters = map[string]*projectCluster{i.Project: g}
	a.collab.native.connected = true
	a.collab.native.session = &collab.SessionState{Session: collab.SessionView{UserID: i.User}}
	settings := &botsSettingsState{}
	settings.ensureDefaults()
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).FillWidth().Gap(8).Children(func() { a.botsRoomsSection(c, theme.Light(), settings) })
	}, 430, 680)
	click := func(label string) {
		t.Helper()
		tt.Frame()
		tt.Frame()
		if err := tt.Click(label); err != nil {
			t.Fatal(err, tt.Texts())
		}
		tt.Frame()
	}
	click(i18n.T("settings.bots.newRoom", "New room"))
	click("项目 " + cpShortID(i.Project))
	click("@lead · 本机 · 工作站")
	click("@review · 远端 · " + cpShortID(remote))
	if !a.canCreateSharedRoom(settings.roomProject) || len(settings.roomProject.bots) != 2 {
		t.Fatal(tt.Texts())
	}
	shot := func(name string) {
		if dir := os.Getenv("ALMA_BOT_SHOTS"); dir != "" {
			file, err := os.Create(filepath.Join(dir, name+".png"))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if err = png.Encode(file, tt.Image()); err != nil {
				t.Fatal(err)
			}
		}
	}
	tt.Advance(time.Second)
	tt.Frame()
	shot("picker")
	id := qwPaUUID()
	g.view.Rooms = []clusterRoomSummary{{ID: id, Title: "设计讨论", Revision: 1}}
	st := g.chatFor(id)
	st.current = clusterResult{Seat: local, Room: clusterConversation{ID: id, Revision: 1, Title: "设计讨论", Members: []clusterRoomMember{{local, i.User, "工作站", []string{"lead"}}, {remote, x.From, "远端", []string{"review"}}}, Posts: []clusterPost{{ID: qwPaUUID(), Author: remote, At: v.Now, Text: "@all 看看方案", Replies: []clusterReply{{ID: x.ID, Seat: local, Slug: "lead", Status: "pending"}, {ID: qwPaUUID(), Seat: remote, Slug: "review", Status: "pending"}}}}}}
	a.cv.page = v.roomRoute(id)
	st.current.Room.Posts = append(st.current.Room.Posts, clusterPost{ID: qwPaUUID(), Author: local, At: v.Now, Text: "确认方案", Replies: []clusterReply{{ID: qwPaUUID(), Seat: remote, Slug: "review", Status: "done", Text: "我来检查跨主机消息。"}}})
	tt = ui.NewTester(func(c *ui.Context) {
		ui.Column(c).FillWidth().FillHeight().Children(func() { a.cvPage(c, theme.Light()) })
	}, 430, 680)
	click("@review · 远端")
	click("@all")
	if st.draft != "@review @all " {
		t.Fatal(st.draft)
	}
	if _, found := tt.Find("批准 @review 回复"); found {
		t.Fatal("foreign approval")
	}
	if _, found := tt.Find("批准 @lead 回复"); !found {
		t.Fatal(tt.Texts())
	}
	tt.Advance(time.Second)
	tt.Frame()
	shot("chat")
	left, lok := tt.Find("我来检查跨主机消息。")
	right, rok := tt.Find("确认方案")
	if !lok || !rok || left.X >= right.X || right.X+right.W > 430 {
		t.Fatal("incorrect bubble alignment", left, right, tt.Texts())
	}
	st.current.Room.Revision++
	st.current.Room.Members[1].Slugs = []string{"all"}
	st.draft = ""
	tag := "@all:" + cpShortID(remote)
	click("@all · 远端")
	if st.draft != tag+" " {
		t.Fatal("single Bot mention expanded to broadcast", st.draft)
	}
	st.current.Room.Revision++
	st.current.Room.Members[1].Slugs = []string{"lead"}
	st.current.Room.Posts[0].Replies[1].Slug = "lead"
	st.current.Room.Posts[1].Replies[0].Slug = "lead"
	wire := "@lead:" + cpShortID(remote) + "  确认方案"
	st.current.Room.Posts[1].Text = wire
	st.current.Room.Posts[1].Replies[0].Text = "**已收到**，我来检查跨主机消息。"
	st.draft = ""
	tt = ui.NewTester(func(c *ui.Context) {
		ui.Column(c).FillWidth().FillHeight().Background(theme.Dark().Background).Children(func() { a.cvPage(c, theme.Dark()) })
	}, 1050, 680)
	click("@lead · 远端")
	if st.stream.entries[3].text != "@lead（远端）  确认方案" || st.current.Room.Posts[1].Text != wire {
		t.Fatal("qualified mention display changed the submitted message")
	}
	if st.draft != "@lead:"+cpShortID(remote)+" " {
		t.Fatal("wrong seat", st.draft)
	}
	tt.Advance(time.Second)
	tt.Frame()
	shot("chat-wide")
	if len(clusterChoices([]api.BotProfile{{ID: "bot", Slug: "all", Enabled: true}}, nil)) != 1 {
		t.Fatal("valid Bot excluded from cluster")
	}
	r := &swarmRoom{selected: map[string]bool{}, purpose: "discuss", view: swarmSnapshot{User: i.User, DeviceID: v.DeviceID, Now: v.Now, Cards: []swarmCard{{User: x.From, DeviceID: v.Nodes[1].DeviceID, Name: "林晓", Avatar: "远端", Status: "ask", Person: "online", Device: "online"}, {User: qwPaUUID(), Name: "普通成员", Person: "online"}}}}
	f := &linkFlow{target: i, swarm: r}
	tt = ui.NewTester(func(c *ui.Context) { a.swarmView(c, theme.Light(), f) }, 1100, 880)
	tt.Frame()
	tt.Frame()
	shot("devices")
	if _, found := tt.Find("普通成员"); found {
		t.Fatal("ordinary people should remain search-only")
	}
	click("添加 林晓 · 远端")
	if !r.selected[clusterAddress(x.From, v.Nodes[1].DeviceID)] {
		t.Fatal(tt.Texts())
	}
}

func TestCollabClusterRoomSidebar(t *testing.T) {
	prev := i18n.Language()
	i18n.SetLanguage("en")
	defer i18n.SetLanguage(prev)
	i, _, x := swarmFixture(t)
	a, tt, pump, created := nrApp(t)
	seat, other := qwPaUUID(), qwPaUUID()
	v := clusterView{User: i.User, Project: i.Project, DeviceID: qwPaUUID(), Presence: qwPaUUID(), SupportsRooms: true, Now: time.Now()}
	v.Nodes = []clusterNode{{User: i.User, DeviceID: v.DeviceID, Seat: seat, Name: "Desk", Roster: "lead"}, {User: x.From, DeviceID: qwPaUUID(), Seat: other, Name: "Peer", Roster: "review"}}
	var revision atomic.Int32
	var reads atomic.Int32
	panel := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		out := json.NewEncoder(w)
		switch r.URL.Path {
		case "/auth/providers":
			out.Encode(collab.AuthProviders{})
		case "/auth/csrf":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Csrf", Value: "test", Secure: true, HttpOnly: true, Path: "/"})
			out.Encode(map[string]string{"token": "test"})
		case "/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "test", Secure: true, HttpOnly: true, Path: "/"})
			w.WriteHeader(204)
		case "/api/session":
			out.Encode(collab.SessionView{UserID: i.User})
		case "/api/projects/" + i.Project + "/cluster-rooms":
			var q clusterAction
			if json.NewDecoder(r.Body).Decode(&q) != nil || q.Presence != v.Presence {
				t.Error("bad session")
				w.WriteHeader(400)
				return
			}
			room := clusterConversation{ID: q.Room, Title: "Team", Revision: 1, Members: []clusterRoomMember{{seat, i.User, "Desk", []string{"lead"}}, {other, x.From, "Peer", []string{"review"}}}}
			switch q.Op {
			case "create":
				if len(q.Bots) != 2 || q.Bots[1].Seat != other || q.Text != "Team" {
					t.Error("bad selection", q.Bots, q.Text)
				}
			case "post":
				room.Revision += int(revision.Add(1))
				room.Posts = []clusterPost{{ID: q.ID, Author: seat, At: v.Now, Text: q.Text}}
			case "read":
				if reads.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				room.Title = "Invited"
				room.Posts = []clusterPost{{ID: x.ID, Author: other, At: v.Now, Text: "From peer"}}
			default:
				t.Error(q.Op)
			}
			out.Encode(clusterResult{Seat: seat, Project: i.Project, Room: room})
		default:
			w.WriteHeader(404)
		}
	}))
	defer panel.Close()
	session, err := collab.LoginPassword(t.Context(), panel.URL, "", "alice", "pw", collab.ClientOptions{Transport: panel.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Client.Close()
	g := &projectCluster{view: v, peers: &projectPeers{ctx: t.Context()}, policy: &clusterPolicy{ctx: t.Context()}}
	a.collab.native.connected = true
	a.collab.native.session = session
	a.collab.clusters = map[string]*projectCluster{i.Project: g}
	a.botsNewRoomOpen("bots", "b-designer")
	for range 20 {
		tt.Advance(16 * time.Millisecond)
		tt.Frame()
	}
	nrClickLast(t, tt, "项目 "+cpShortID(i.Project))
	nrClickLast(t, tt, "@lead · 本机 · Desk")
	nrClickLast(t, tt, "@review · Peer · "+cpShortID(other))
	a.bots.newRoom.title = "Team"
	tt.Frame()
	if _, ok := a.botsNewRoomBody(); ok {
		t.Fatal("project selection became a local room")
	}
	if err := tt.Click("Create room"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	pump(func() bool { return !a.bots.newRoom.open })
	if len(g.view.Rooms) != 1 || !tt.HasText("Rooms") || !tt.HasText("Team") || len(created()) != 0 {
		t.Fatal(tt.Texts())
	}
	a.sidebarShown = false
	for range 20 {
		tt.Advance(50 * time.Millisecond)
		tt.Frame()
	}
	if title, ok := tt.Find("Team"); !ok || title.Y > 60 || title.X < 300 || a.current != "" {
		t.Fatal("missing room title with sidebar hidden", title, tt.Texts())
	}
	a.sidebarShown = true
	for range 20 {
		tt.Advance(50 * time.Millisecond)
		tt.Frame()
	}
	id := g.view.Rooms[0].ID
	st := g.chats[id]
	if a.cvRoute() != v.roomRoute(id) {
		t.Fatal(a.cvRoute())
	}
	st.draft = "hello team"
	tt.Frame()
	tt.Frame()
	if err := tt.Click(i18n.T("chat.sendMessage", "Send message")); err != nil {
		t.Fatal(err, tt.Texts())
	}
	pump(func() bool { return !st.busy })
	if !tt.HasText("hello team") || st.draft != "" {
		t.Fatal(tt.Texts())
	}
	st.draft = "keyboard send"
	tt.Frame()
	if err := tt.Click(cmpFieldName(false)); err != nil {
		t.Fatal(err, tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	pump(func() bool { return !st.busy })
	if !tt.HasText("keyboard send") || st.draft != "" || len(created()) != 0 {
		t.Fatal(tt.Texts())
	}
	st.draft = "private draft"
	old := g.view.Rooms
	g.chatFor("evicted")
	g.chatFor("unsent").draft = "keep"
	g.view.Rooms = nil
	a.syncClusterChat(g, old, st.created.Add(-time.Second))
	if g.chats["evicted"] != nil || g.chats["unsent"] == nil {
		t.Fatal("incorrect draft retention")
	}
	if len(g.view.Rooms) != 1 {
		t.Fatal("stale heartbeat removed new room")
	}
	invite := qwPaUUID()
	old = g.view.Rooms
	g.view.Rooms = append(old, clusterRoomSummary{ID: invite, Title: "Invited", Revision: 1})
	a.syncClusterChat(g, old, time.Now())
	tt.Frame()
	tt.Frame()
	if err := tt.Click("Invited"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	tt.Frame()
	pump(func() bool { return g.chats[invite] != nil && !g.chats[invite].busy })
	if err := tt.Click("重新加载房间"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	pump(func() bool { return !g.chats[invite].busy })
	if !tt.HasText("From peer") || g.chats[invite].draft != "" || len(created()) != 0 {
		t.Fatal(tt.Texts())
	}
	if err := tt.Click("Team"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.cvRoute() != v.roomRoute(id) || st.draft != "private draft" {
		t.Fatal("lost original room draft")
	}
	a.collab.native.connected = false
	tt.Frame()
	tt.Frame()
	if tt.HasText("keyboard send") || tt.HasText("Invited") {
		t.Fatal("room survived logout")
	}
}

func TestCollabClusterRoomApproval(t *testing.T) {
	i, p, x := swarmFixture(t)
	p.Mode, p.BotID, p.AllowAway = "ask", "b1", true
	p.BotRoles = map[string]string{"b1": "Review design"}
	seat, author := qwPaUUID(), qwPaUUID()
	v := clusterView{Project: i.Project, User: i.User, DeviceID: qwPaUUID(), Presence: qwPaUUID()}
	v.Nodes = []clusterNode{{Seat: seat, DeviceID: v.DeviceID, User: v.User}}
	room := qwPaUUID()
	result := func(status, text string) clusterResult {
		return clusterResult{Project: i.Project, Seat: seat, LocalOnly: true, Room: clusterConversation{ID: room, Members: []clusterRoomMember{{Seat: author, User: x.From}}, Posts: []clusterPost{{Text: "PRIVATE history"}, {ID: x.Root, Author: author, Text: "@review check", Replies: []clusterReply{{ID: x.ID, Seat: seat, Slug: "review", Status: status, Text: text}}}}}}
	}
	var runs atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/bots":
			io.WriteString(w, `{"bots":[{"id":"b1","slug":"review","enabled":true,"soul":"PRIVATE"}]}`)
		case "/api/providers":
			json.NewEncoder(w).Encode([]api.ProvConfig{{ID: "saved", Name: "Local", Type: "custom", Enabled: true, BaseURL: "http://" + r.Host + "/v1", APIKey: "fixture", Models: []string{"model:tag"}}})
		case "/v1/chat/completions":
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), "@review check") || strings.Contains(string(raw), "PRIVATE") || !strings.Contains(string(raw), `"model":"model:tag"`) || r.Header.Get("Authorization") != "Bearer fixture" {
				t.Error("wrong inference scope")
			}
			runs.Add(1)
			io.WriteString(w, `{"choices":[{"message":{"content":"approved"}}],"usage":{"completion_tokens":3}}`)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer local.Close()
	panel := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		out := json.NewEncoder(w)
		switch r.URL.Path {
		case "/auth/providers":
			out.Encode(collab.AuthProviders{})
		case "/auth/csrf":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Csrf", Value: "test", Path: "/", Secure: true, HttpOnly: true})
			out.Encode(map[string]string{"token": "test"})
		case "/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "test", Path: "/", Secure: true, HttpOnly: true})
			w.WriteHeader(204)
		case "/api/session":
			out.Encode(collab.SessionView{UserID: i.User})
		case "/api/projects/" + i.Project + "/cluster-rooms":
			var q clusterAction
			if json.NewDecoder(r.Body).Decode(&q) != nil || q.Presence != v.Presence || q.DeviceID != v.DeviceID || q.Room != room {
				t.Error("missing room binding")
				w.WriteHeader(400)
				return
			}
			switch q.Op {
			case "claim", "read":
				out.Encode(result("running", ""))
			case "publish":
				out.Encode(result("done", q.Text))
			default:
				t.Error(q.Op)
				w.WriteHeader(400)
			}
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer panel.Close()
	st, err := collab.LoginPassword(t.Context(), panel.URL, "", "alice", "pw", collab.ClientOptions{Transport: panel.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Client.Close()
	a, _ := liveApp()
	p.Panel = st.Base
	q := clusterAction{Op: "claim", Room: room, ID: x.ID}
	approve := func() (clusterResult, error) {
		return a.approveRoomBot(t.Context(), st.Client, api.NewClient(local.URL), v, p, result("pending", ""), q)
	}
	p.Endpoint = "https://invalid.example/infer"
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "")
	if _, err = approve(); err == nil {
		t.Fatal("project local-only policy bypassed")
	}
	p.ProviderID, p.Model, p.Endpoint = "saved", "model:tag", local.URL+"/v1/chat/completions"
	got, err := approve()
	if err != nil || runs.Load() != 1 || got.Room.Posts[1].Replies[0].Text != "approved" {
		t.Fatal(err, runs.Load())
	}
}

func TestCollabClusterProviderRecheck(t *testing.T) {
	i, p, x := swarmFixture(t)
	var calls atomic.Int32
	var current atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/providers" {
			json.NewEncoder(w).Encode([]api.ProvConfig{current.Load().(api.ProvConfig)})
			return
		}
		calls.Add(1)
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer rotated" || r.Header.Get("X-Tenant") != "demo" || body["max_completion_tokens"] != float64(x.Limit) || body["max_tokens"] != nil {
			t.Error("lost provider settings or token cap")
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"completion_tokens":3}}`)
	}))
	defer server.Close()
	local := api.NewClient(server.URL)
	config := api.ProvConfig{ID: "saved", Enabled: true, Type: "custom", APIKey: "before", CustomHeaders: `{"X-Tenant":"demo"}`, UseMaxCompletionTokens: true, Models: []string{p.Model}, BaseURL: server.URL + "/v1/"}
	p.ProviderID, p.Endpoint = config.ID, server.URL+"/v1/chat/completions"
	raw, _ := json.Marshal([]swarmPolicy{p})
	if err := os.WriteFile(os.Getenv("ALMA_SWARM_FILE"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := swarmSettings(p.Panel, i); err == nil {
		t.Fatal("external profile gained access to provider")
	}
	run := func(c api.ProvConfig) error {
		current.Store(c)
		_, _, err := swarmRoleInfer(t.Context(), local, p, x, "")
		return err
	}
	for _, change := range []func(*api.ProvConfig){
		func(c *api.ProvConfig) { c.Enabled = false },
		func(c *api.ProvConfig) { c.BaseURL = server.URL + "/other" },
		func(c *api.ProvConfig) { c.APIFormat = "anthropic" },
		func(c *api.ProvConfig) { c.Models = nil },
		func(c *api.ProvConfig) { c.KeyRoutes = []api.ProvKeyRoute{{HasKey: true}} },
		func(c *api.ProvConfig) { c.ID = "replacement" },
	} {
		c := config
		change(&c)
		if run(c) == nil || calls.Load() != 0 {
			t.Fatal("changed provider received task data")
		}
	}
	config.APIKey = "rotated"
	if err := run(config); err != nil || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
}

func TestCollabClusterProviderFormats(t *testing.T) {
	_, p, x := swarmFixture(t)
	for _, tc := range []struct{ format, path, header, limit, response string }{
		{"openai-responses", "/v1/responses", "Authorization", "max_output_tokens", `{"output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}],"usage":{"output_tokens":4}}`},
		{"anthropic", "/v1/messages", "x-api-key", "max_tokens", `{"content":[{"type":"thinking","text":"private"},{"type":"text","text":"ok"}],"usage":{"output_tokens":4}}`},
		{"google", "/v1/models/counter:generateContent", "x-goog-api-key", "maxOutputTokens", `{"candidates":[{"content":{"parts":[{"thought":true,"text":"private"},{"text":"ok"}]}}],"usageMetadata":{"candidatesTokenCount":4}}`},
	} {
		t.Run(tc.format, func(t *testing.T) {
			config := api.ProvConfig{ID: "configured", Enabled: true, Type: "custom", APIFormat: tc.format, APIKey: "synthetic", BaseURL: "http://localhost:8080/v1"}
			var format string
			p.Endpoint, format = clusterEndpoint(config, p.Model, false)
			v := clusterProvider{format: format, key: config.APIKey}
			req, err := v.request(t.Context(), p, "system", x)
			if err != nil {
				t.Fatal(err)
			}
			defer req.Body.Close()
			data, _ := io.ReadAll(req.Body)
			if req.URL.Path != tc.path || req.Header.Get(tc.header) == "" || !strings.Contains(string(data), `"`+tc.limit+`":128`) || !strings.Contains(string(data), x.Text) {
				t.Fatal("incorrect model request")
			}
			if text, n := v.answer(strings.NewReader(tc.response)); text != "ok" || n != 4 {
				t.Fatal(text, n)
			}
		})
	}
}

func TestCollabClusterGatewayModel(t *testing.T) {
	_, p, x := swarmFixture(t)
	var calls atomic.Int32
	config := api.ProvConfig{ID: "gateway", Enabled: true, Type: "custom", APIFormat: "openai-chat",
		Models: []string{"chat", "gpt"}, AvailableModels: []map[string]any{{"id": "gpt", "apiFormat": "openai-responses"}}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/providers":
			json.NewEncoder(w).Encode([]api.ProvConfig{config})
		case "/v1/responses":
			calls.Add(1)
			io.WriteString(w, `{"output":[{"type":"message","content":[{"type":"output_text","text":"reply"}]}]}`)
		default:
			t.Error("wrong model destination", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	config.BaseURL = srv.URL + "/v1"
	models := clusterModels([]api.ProvConfig{config})
	if len(models) != 2 || models[0].Endpoint != config.BaseURL+"/chat/completions" || models[1].Endpoint != config.BaseURL+"/responses" {
		t.Fatal(models)
	}
	p.ProviderID, p.Model, p.Endpoint = config.ID, "gpt", models[1].Endpoint
	text, _, err := swarmRoleInfer(t.Context(), api.NewClient(srv.URL), p, x, "")
	if err != nil || text != "reply" || calls.Load() != 1 {
		t.Fatal(text, err, calls.Load())
	}
}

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
		g.form.setModels(clusterModels([]api.ProvConfig{
			{ID: "one", Name: "Local A", Type: "custom", Enabled: true, BaseURL: "http://localhost:1234/v1", Models: []string{"chat:7b"}},
			{ID: "two", Name: "Local B", Type: "custom", Enabled: true, BaseURL: "http://localhost:4321/v1", Models: []string{"chat:7b"}},
		}))
		a.collab.clusters = map[string]*projectCluster{i.Project: g}
		tt := ui.NewTester(func(c *ui.Context) {
			ui.Column(c).FillWidth().Children(func() { a.clusterView(c, theme.Light(), i.Project) })
		}, width, 650)
		tt.Frame()
		tt.Frame()
		if err := tt.Click(choices[1].title); err != nil {
			t.Fatal(err, tt.Texts())
		}
		for _, label := range []string{"选择 Provider 和模型", "Local B · chat:7b"} {
			tt.Frame()
			tt.Advance(time.Second)
			tt.Frame()
			if err := tt.Click(label); err != nil {
				t.Fatal(err, tt.Texts())
			}
		}
		if target := g.form.target(); target.ProviderID != "two" || target.Endpoint != "http://localhost:4321/v1/chat/completions" {
			t.Fatal(target, tt.Texts())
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
		for _, label := range []string{"Local B · chat:7b", "手动填写接口和密钥"} {
			tt.Frame()
			tt.Advance(time.Second)
			tt.Frame()
			if err := tt.Click(label); err != nil {
				t.Fatal(err, tt.Texts())
			}
		}
		if target := g.form.target(); target.ProviderID != "" || target.Endpoint != p.Endpoint || target.Model != "local" {
			t.Fatal(target)
		}
		tt.Frame()
		if err := tt.Click("取消"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if g.form.open || g.cancel != nil {
			t.Fatal("cancel joined cluster")
		}
	}
}

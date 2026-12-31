package app

import (
	"context"
	"encoding/json"
	"errors"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func swarmFixture(t *testing.T) (linkIdentity, swarmPolicy, swarmItem) {
	t.Helper()
	t.Setenv("ALMA_SWARM_FILE", filepath.Join(t.TempDir(), "local.json"))
	t.Setenv("ALMA_DISABLE_SWARM", "")
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "1")
	i := linkIdentity{User: qwPaUUID(), Project: qwPaUUID(), Task: qwPaUUID(), Version: "9007199254740993"}
	from, id := qwPaUUID(), qwPaUUID()
	x := swarmItem{ID: id, Root: id, Parent: swarmZero, From: from, Target: i.User, Agent: swarmZero, Version: i.Version, Chain: []string{from}, Purpose: "challenge", Text: "Selected excerpt", Status: "pending", Revision: 1, Limit: 128, Until: time.Now().Add(time.Minute)}
	p := swarmPolicy{Panel: "https://panel.invalid/", Project: i.Project, User: i.User, Enabled: true, Avatar: "B", Endpoint: "http://127.0.0.1:1", Model: "counter", Mode: "auto", Daily: 128, ProjectDaily: 128, MemberDaily: 128, ChainLimit: 128, MaxOutput: 128, Purposes: []string{"challenge"}, Rules: []swarmRule{{Member: from, Task: i.Task, Mode: "auto"}, {Member: from, Agent: "*", Mode: "ask"}}}
	return i, p, x
}
func swarmSave(t *testing.T, p swarmPolicy) string {
	t.Helper()
	data, _ := json.Marshal([]swarmPolicy{p})
	if err := os.WriteFile(os.Getenv("ALMA_SWARM_FILE"), data, 0600); err != nil {
		t.Fatal(err)
	}
	_, d, err := swarmSettings(p.Panel, linkIdentity{User: p.User, Project: p.Project})
	if err != nil {
		t.Fatal(err)
	}
	return d
}
func TestCollabSwarmRejectsLegacyRelay(t *testing.T) {
	i, p, _ := swarmFixture(t)
	p.RoomID = "room"
	p.GoalTasks = map[string]string{i.Task: "goal-task"}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	withRelay := func(raw []byte, relay string) string {
		return string(raw[:len(raw)-1]) + `,"Relay":` + relay + `}`
	}
	save := func(profiles string) {
		t.Helper()
		if err := os.WriteFile(os.Getenv("ALMA_SWARM_FILE"), []byte("["+profiles+"]"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save(withRelay(raw, `{"URL":"https://legacy.invalid","RegistrationKey":"synthetic"}`))
	if _, digest, err := swarmSettings(p.Panel, i); digest != "" || !errors.Is(err, errSwarmLegacyRelay) {
		t.Fatal("legacy endpoint was not rejected with the configuration notice", err)
	}
	grant := avatarGrant{Panel: p.Panel}
	if err := grant.checkProjectBot(t.Context(), nil, i); !errors.Is(err, errSwarmLegacyRelay) {
		t.Fatal("legacy mapped task bypassed the Bot owner approval gate", err)
	}
	other := p
	other.Project = qwPaUUID()
	otherRaw, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	save(withRelay(raw, "null") + "," + withRelay(otherRaw, `{}`))
	if _, _, err := swarmSettings(p.Panel, i); err != nil {
		t.Fatal("legacy null on this project or explicit config on another blocked ordinary discussion", err)
	}
	if grant.checkProjectBot(t.Context(), nil, i) == nil {
		t.Fatal("removing legacy Relay did not restore the mapped-task owner check")
	}
}
func TestCollabSwarmCounter(t *testing.T) {
	i, p, x := swarmFixture(t)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 3 || body["tools"] != nil || body["max_tokens"] != float64(128) || r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Error("unexpected model payload")
		}
		out, _ := json.Marshal(body)
		if !strings.Contains(string(out), x.Text) || strings.Contains(string(out), x.From) {
			t.Error("wrong material scope")
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"opinion"}}],"usage":{"completion_tokens":11}}`))
	}))
	defer server.Close()
	p.Endpoint = server.URL
	p.Key = "synthetic"
	p.Rules[1].Agent = qwPaUUID()
	p.Rules[1].Mode = "deny"
	lease := qwPaUUID()
	d := swarmSave(t, p)
	ap := swarmApproval{item: x, digest: d, lease: lease, automatic: true}
	ctx := context.Background()
	run := func(ap swarmApproval, away bool, mutate func(*swarmItem), revoke bool) error {
		call := func(_ context.Context, q swarmRequest) (swarmSnapshot, error) {
			row := x
			row.Status = "running"
			row.Revision++
			if mutate != nil {
				mutate(&row)
			}
			if q.Op == "claim" && revoke {
				off := p
				off.Enabled = false
				swarmSave(t, off)
			}
			if q.Op == "publish" {
				if q.Text != "opinion" || q.Revision != 2 {
					t.Fatal("receipt mismatch")
				}
				row.Status = "done"
			}
			return swarmSnapshot{Lease: lease, Items: []swarmItem{row}, Now: time.Now()}, nil
		}
		_, err := ap.run(ctx, p.Panel, i, call, func() bool { return away })
		return err
	}
	for _, change := range []func(*swarmItem){func(v *swarmItem) { v.Agent = p.Rules[1].Agent }, func(v *swarmItem) { v.Until = time.Now().Add(-time.Second) }, func(v *swarmItem) { v.Version = "1" }, func(v *swarmItem) { v.Purpose = "shell" }, func(v *swarmItem) { v.Purpose = "review" }, func(v *swarmItem) { v.Purpose = "read_file" }, func(v *swarmItem) { v.Chain = []string{i.User, v.From} }} {
		bad := ap
		change(&bad.item)
		if run(bad, false, nil, false) == nil {
			t.Fatal("invalid grant")
		}
	}
	if run(ap, true, nil, false) == nil || run(ap, false, func(v *swarmItem) { v.Text = "different" }, false) == nil || run(ap, false, nil, true) == nil || hits.Load() != 0 {
		t.Fatal("unauthorized inference", hits.Load())
	}
	swarmSave(t, p)
	if err := run(ap, false, nil, false); err != nil {
		t.Fatal(err)
	}
	if run(ap, false, nil, false) == nil || hits.Load() != 1 {
		t.Fatal("repeat spent twice")
	}
	cloud := p
	cloud.Endpoint = "https://example.invalid/v1/chat/completions"
	if cloud.destination() {
		t.Fatal("local-only mode ignored")
	}
}
func TestCollabSwarmReservation(t *testing.T) {
	_, p, x := swarmFixture(t)
	win := make(chan bool, 2)
	for range 2 {
		y := x
		y.ID = qwPaUUID()
		go func() { win <- swarmBudget(p, y, "day", -1) == nil }()
	}
	if (<-win) == (<-win) {
		t.Fatal("must reserve last allowance once")
	}
}
func TestCollabSwarmNative(t *testing.T) {
	i, p, x := swarmFixture(t)
	p.AllowAway = true
	p.Mode = "ask"
	digest := swarmSave(t, p)
	a, _ := liveApp()
	a.collab.panel = p.Panel
	room := &swarmRoom{selected: map[string]bool{}, purpose: "discuss", view: swarmSnapshot{User: i.User, Lease: qwPaUUID(), Now: time.Now(), Items: []swarmItem{x}, Cards: []swarmCard{{User: x.From, Name: "Alice", Person: "online"}}}}
	room.policy, room.digest, room.bindingDigest = p, digest, digest
	f := &linkFlow{target: i, swarm: room}
	tt := ui.NewTester(func(c *ui.Context) {
		if f.swarm != nil {
			a.swarmView(c, theme.Light(), f)
		}
	}, 1050, 950)
	tt.Frame()
	tt.Frame()
	if err := tt.Click("检查请求和费用"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("仅允许本次并发布建议"); !ok || room.approval == nil {
		t.Fatal(tt.Texts())
	}
	if err := tt.Click("返回讨论"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if room.approval != nil {
		t.Fatal("grant survived cancellation")
	}
}

func TestCollabSwarmInviteRecovery(t *testing.T) {
	i, _, x := swarmFixture(t)
	i.Version = "3"
	view := swarmSnapshot{User: i.User, Project: i.Project, Task: i.Task, Version: i.Version, Interval: 60, Now: time.Now(),
		Cards: []swarmCard{{User: x.From, Name: "林晓", Person: "online", Avatar: "审阅助手", Status: "ask", Device: "online"},
			{User: qwPaUUID(), Name: "陈宁", Person: "away"}, {User: i.User, Name: "江帆", Person: "online"}, {User: qwPaUUID(), Name: "周远", Person: "offline"}}}
	// The panel records the invitation, but the acknowledgement is lost.
	// Reconciliation must look up that request rather than send another one.
	calls := make(chan swarmRequest, 6)
	panel := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		out := json.NewEncoder(w)
		switch req.URL.Path {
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
		case "/api/projects/" + i.Project + "/swarm":
			var q swarmRequest
			if json.NewDecoder(req.Body).Decode(&q) != nil {
				w.WriteHeader(400)
				return
			}
			calls <- q
			if q.Op == "invite" {
				w.WriteHeader(503)
				return
			}
			snapshot := view
			status := "pending"
			if q.Op == "cancel" {
				status = "cancelled"
			}
			snapshot.Items = []swarmItem{{ID: q.ID, From: i.User, Target: x.From, Agent: swarmZero, Purpose: "evidence", Version: i.Version, Text: "复核第一组数据", Status: status, Revision: 2}}
			_ = out.Encode(snapshot)
		default:
			w.WriteHeader(404)
		}
	}))
	defer panel.Close()
	st, err := collab.LoginPassword(t.Context(), panel.URL, "", "alice", "pw", collab.ClientOptions{Transport: panel.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Client.Close()
	registerCollabNativeClient(st.Base, i.User, st.Client)
	defer unregisterCollabNativeClient(st.Base, i.User, st.Client)
	a, _ := liveApp()
	updates := make(chan func(), 4)
	a.ctx = t.Context()
	a.post = func(fn func()) { updates <- fn }
	a.collab.panel, a.collab.shown = st.Base, true
	a.collab.native.connected, a.collab.native.session = true, st
	r := &swarmRoom{selected: map[string]bool{}, purpose: "discuss", view: view}
	defer r.stop()
	f := &linkFlow{key: linkStoreKey("http://127.0.0.1:23001", st.Base, i.User), current: a.current, target: i, swarm: r, directFromTask: true}
	a.collab.links.flow = f
	render := func(w, h int, p *theme.Palette, name string) *ui.Tester {
		tt := ui.NewTester(func(c *ui.Context) { a.swarmView(c, p, f) }, w, h)
		tt.Frame()
		tt.Frame()
		left, ok := tt.Find("成员与设备 · 4")
		right, found := tt.Find("发起讨论")
		if !ok || !found || w > 1000 && right.X <= left.X+200 || w < 500 && right.Y <= left.Y+100 {
			t.Fatal(left, right, tt.Texts())
		}
		for _, label := range []string{"起草子任务答复", "允许接收者另行申请转委托", "隐藏分身"} {
			box, ok := tt.Find(label)
			if !ok || box.X < 0 || box.X+box.W > float32(w) {
				t.Fatal(label, box)
			}
		}
		if dir := os.Getenv("ALMA_BOT_SHOTS"); dir != "" {
			file, err := os.Create(filepath.Join(dir, "swarm-"+name+".png"))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if err := png.Encode(file, tt.Image()); err != nil {
				t.Fatal(err)
			}
		}
		return tt
	}
	render(430, 1350, theme.Light(), "light")
	tt := render(1568, 886, theme.Dark(), "dark")
	click := func(s string) {
		t.Helper()
		if err := tt.Click(s); err != nil {
			t.Fatal(err, tt.Texts())
		}
		tt.Frame()
		tt.Frame()
	}
	complete := func() swarmRequest {
		t.Helper()
		select {
		case fn := <-updates:
			fn()
		case <-time.After(3 * time.Second):
			t.Fatal("missing completion", r.notice)
		}
		tt.Frame()
		tt.Frame()
		select {
		case q := <-calls:
			return q
		default:
			t.Fatal("no panel request", r.notice)
			return swarmRequest{}
		}
	}
	for _, pair := range [][2]string{{"lx", "林晓"}, {"cn", "陈宁"}} {
		click("搜索邀请成员")
		tt.Type(pair[0])
		tt.Frame()
		tt.Frame()
		click("添加 " + pair[1])
	}
	if _, ok := tt.Find("邀请 2 人"); !ok {
		t.Fatal(tt.Texts())
	}
	click("移除 陈宁")
	click("补充证据")
	click("允许接收者另行申请转委托")
	for _, invalid := range []string{"  ", strings.Repeat("文", 1199) + "𠀀"} {
		r.excerpt = invalid
		tt.Frame()
		tt.Frame()
		click("邀请 1 人")
		if r.busy || r.excerpt != invalid {
			t.Fatal("invalid excerpt sent")
		}
	}
	r.excerpt = ""
	tt.Frame()
	tt.Frame()
	click("个人意见或资料摘录")
	tt.Type("复核第一组数据")
	tt.Frame()
	tt.Frame()
	click("邀请 1 人")
	q := complete()
	if q.Op != "invite" || q.ID == "" || q.Target != x.From || q.Text != "复核第一组数据" || !q.Delegate || q.Purpose != "evidence" || q.Limit != 256 || !r.offline {
		t.Fatal(q, r.notice)
	}
	click("核实远端记录")
	if sync := complete(); sync.Op != "sync" || sync.ID != q.ID || r.offline {
		t.Fatal(sync, r.notice)
	}
	click("取消请求")
	if cancel := complete(); cancel.Op != "cancel" || cancel.ID != q.ID || cancel.Revision != 2 {
		t.Fatal(cancel)
	}
	if _, ok := tt.Find("已取消"); !ok || len(calls) != 0 {
		t.Fatal(tt.Texts())
	}
}

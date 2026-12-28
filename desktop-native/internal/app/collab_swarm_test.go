package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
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

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

type reviewRig struct {
	app       *App
	grants    sync.Map
	reads     atomic.Int32
	intercept func(string, *reviewTarget)
}

func newReviewRig(t *testing.T) *reviewRig {
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "1")
	for k, v := range map[string]string{"ALMA_MCP_SEARCH": "local", "ALMA_MCP_POLICY": "on", "ALMA_COLLAB_NATIVE": "1", "ALMA_ADVISOR_DELEGATE": "1", "ALMA_ADVISOR_LIVE": "1"} {
		t.Setenv(k, v)
	}
	f := &reviewRig{app: &App{}}
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("G3_PORT") != "" {
		root, err = os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
	}
	if !f.app.installReviews(root, func(id, op, result string, sent bool) {
		t.Logf("action=%s result=%s dispatched=%t", op, result, sent)
	}) {
		t.Fatal("approval missing")
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.reads.Add(1)
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer child-")
		item, ok := f.grants.Load(key)
		g, _ := item.(reviewGrant)
		kind := strings.TrimPrefix(r.URL.Path, "/evidence/")
		if !ok || r.Method != "GET" || r.URL.RawQuery != "" || !g.permits(kind) || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "Bearer "+g.Credential {
			t.Error("unauthorized dispatch")
			w.WriteHeader(403)
			return
		}
		if f.intercept != nil {
			f.intercept(key, &g.Target)
		}
		json.NewEncoder(w).Encode(map[string]any{"target": g.Target, "kind": kind, "excerpt": g.Target.Project + "_ONLY " + kind, "private": "hidden-history"})
	}))
	t.Cleanup(srv.Close)
	for _, id := range []string{"snapshot", "A", "B", "sibling", "empty"} {
		project := "A"
		if id == "B" {
			project = "B"
		}
		g := reviewGrant{Target: reviewTarget{"user", "work", project, "repo", "T102", "128", "h1", "v1", "src/a.go", "ci", advisorPolicy, "offline-script"}, Expires: time.Now().Add(2 * time.Minute), User: readKinds, Parent: readKinds, Task: readKinds, Service: readKinds, Endpoint: srv.URL, Certificate: srv.Certificate().Raw, Credential: "child-" + id}
		if id == "snapshot" || id == "empty" {
			g.Endpoint = ""
			g.Credential = ""
		}
		if id == "snapshot" {
			g.Snapshot = map[string]string{"code": "A_ONLY code", "diff": "A_ONLY diff", "ci": "A_ONLY ci", "history": "merge_pr"}
		}
		f.grants.Store(id, g)
		f.app.reviews.grants.Store(id, reviewLease{g, t.Context(), t.Context()})
	}
	return f
}
func (f *reviewRig) call(ticket, action string) (int, map[string]any) {
	b, _ := json.Marshal(map[string]string{"ticket": ticket, "action": action, "destination": "offline-script"})
	status, out := f.app.brIabHandle(api.BrIabRequest{Context: context.Background(), Op: "review-evidence", Body: b})
	m, _ := out.(map[string]any)
	return status, m
}

func TestAdvisorSnapshot(t *testing.T) {
	f := newReviewRig(t)
	t.Setenv("ALMA_ADVISOR_LIVE", "0")
	for _, id := range []string{"snapshot", "empty"} {
		ticket := f.app.reviews.issue(id)
		code, m := f.call(ticket, "begin")
		if code != 200 || ticket == "" {
			t.Fatal(code)
		}
		input := m["input"].(map[string]any)
		if len(input["active"].([]string)) != 0 || strings.Contains(fmt.Sprint(input), "merge_pr") {
			t.Fatal(input)
		}
		if code, _ := f.call(ticket, "begin"); code == 200 {
			t.Fatal("ticket replay")
		}
		code, out := f.call(m["ticket"].(string), "finish")
		if code != 200 || (out["conclusion"] == "inconclusive") != (id == "empty") || f.reads.Load() != 0 {
			t.Fatal(out)
		}
	}
}

// The only test-specific transport is the out-of-band delivery of initial
// one-time tickets to the parent. Model calls use the real host socket.
func TestAdvisorSocket(t *testing.T) {
	port := os.Getenv("G3_PORT")
	if port == "" {
		t.Skip("parent harness only")
	}
	f := newReviewRig(t)
	tickets := map[string]string{}
	// Change the trusted state between the first response and the next
	// model step. The client receives no test-only control operation.
	revokeCtx, revoke := context.WithCancel(t.Context())
	defer revoke()
	snap, _ := f.app.reviews.current("snapshot")
	revokeID, revoked := f.app.reviews.delegate(t.Context(), revokeCtx, snap)
	headID, changed := f.app.reviews.delegate(t.Context(), t.Context(), snap)
	tickets["revoked"], tickets["changed"] = revoked, changed
	authority := f.app.reviews
	audit := authority.audit
	authority.audit = func(id, op, result string, sent bool) {
		audit(id, op, result, sent)
		if op != "begin" {
			return
		}
		switch id {
		case revokeID:
			revoke()
		case headID:
			item, _ := authority.grants.Load(id)
			lease := item.(reviewLease)
			lease.grant.Target.Head = "h2"
			authority.grants.Store(id, lease)
		}
	}
	for _, op := range []string{"Bash", "script", "proxy", "delegate", "http", "foreign"} {
		g, _ := f.app.reviews.current("sibling")
		g.Credential = "child-" + op
		f.grants.Store(op, g)
		_, tickets[op] = f.app.reviews.delegate(t.Context(), t.Context(), g)
	}
	for _, id := range []string{"snapshot", "A", "B", "empty", "sibling"} {
		g, _ := f.app.reviews.current(id)
		_, tickets[id] = f.app.reviews.delegate(t.Context(), t.Context(), g)
		if tickets[id] == "" {
			t.Fatal("gate closed")
		}
	}
	done := make(chan struct{}, 1)
	h := &api.BrIabHost{URL: "ws://127.0.0.1:" + port + "/ws/iab-host", OnRequest: f.app.brIabHandle, OnState: func(on bool) {
		if !on {
			select {
			case done <- struct{}{}:
			default:
			}
		}
	}}
	go h.Run(t.Context())
	defer h.Close()
	raw, _ := json.Marshal(tickets)
	fmt.Println("tickets", string(raw))
	select {
	case <-done:
	case <-time.After(45 * time.Second):
		t.Fatal("socket timeout")
	}
	if f.reads.Load() != 6 {
		t.Fatalf("unexpected read count %d", f.reads.Load())
	}
}

func TestAdvisorBoundary(t *testing.T) {
	f := newReviewRig(t)
	a := f.app.reviews
	begin := func(id string) string {
		c, m := f.call(a.issue(id), "begin")
		if c != 200 {
			t.Fatal(c)
		}
		return m["ticket"].(string)
	}
	for _, op := range []string{"merge_pr", "Bash", "script", "proxy", "delegate", "http://localhost", "navigate", "upload", "comment", "claim", "submit", "rerun", "ci?project=B", "history", "begin"} {
		if c, _ := f.call(begin("A"), op); c != 403 {
			t.Fatal(op)
		}
	}
	g, _ := a.current("A")
	g.Denied = []string{"ci"}
	a.grants.Store("A", reviewLease{g, t.Context(), t.Context()})
	if c, _ := f.call(begin("A"), "ci"); c != 403 || f.reads.Load() != 0 {
		t.Fatal(c)
	}
	g.Denied = nil
	for _, mutate := range []func(*reviewGrant){
		func(x *reviewGrant) { x.Target.Path = "../secret" }, func(x *reviewGrant) { x.Target.Destination = "cloud" }, func(x *reviewGrant) { x.Expires = time.Now() }, func(x *reviewGrant) { x.Target.Policy = "old" },
	} {
		x := g
		mutate(&x)
		a.grants.Store("A", reviewLease{x, t.Context(), t.Context()})
		if a.issue("A") != "" {
			t.Fatal("invalid grant")
		}
	}
	a.grants.Store("A", reviewLease{g, t.Context(), t.Context()})
	for _, field := range []string{"thread", "workspace", "password", "project", "url", "role", "principal", "args"} {
		b, _ := json.Marshal(map[string]string{"ticket": begin("A"), "action": "diff", "destination": "offline-script", field: "B_ONLY"})
		if code, _ := f.app.brIabHandle(api.BrIabRequest{Context: t.Context(), Op: "review-evidence", Body: b}); code != 403 {
			t.Fatal(field)
		}
	}
	if f.reads.Load() != 0 {
		t.Fatal("forbidden dispatch")
	}
	f.intercept = func(_ string, target *reviewTarget) { target.Project = "B" }
	if c, m := f.call(begin("A"), "diff"); c == 200 || strings.Contains(fmt.Sprint(m), "B_ONLY") {
		t.Fatal(c)
	}
}

func TestAdvisorConcurrent(t *testing.T) {
	f := newReviewRig(t)
	a := f.app.reviews
	entered, release := make(chan struct{}), make(chan struct{})
	f.intercept = func(k string, _ *reviewTarget) {
		if k == "A" {
			close(entered)
			<-release
		}
	}
	run := func(k string) int {
		c, m := f.call(a.issue(k), "begin")
		if c != 200 {
			return c
		}
		c, _ = f.call(m["ticket"].(string), "ci")
		return c
	}
	result := make(chan int, 1)
	go func() { result <- run("A") }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("no read")
	}
	a.grants.Delete("A")
	f.app.current = "other"
	b, s := run("B"), run("sibling")
	close(release)
	if <-result != 409 || b != 200 || s != 200 || f.reads.Load() != 3 {
		t.Fatal("revocation leaked")
	}
}

func TestAdvisorRollback(t *testing.T) {
	f := newReviewRig(t)
	a := f.app.reviews
	for _, item := range []struct{ k, v string }{{"ALMA_LOCAL_MODELS_ONLY", "0"}, {"ALMA_MCP_SEARCH", "legacy"}, {"ALMA_MCP_POLICY", "off"}, {"ALMA_COLLAB_NATIVE", "0"}, {"ALMA_ADVISOR_DELEGATE", "0"}} {
		t.Run(item.k, func(t *testing.T) {
			_, m := f.call(a.issue("A"), "begin")
			t.Setenv(item.k, item.v)
			if a.issue("A") != "" {
				t.Fatal("admission")
			}
			if c, _ := f.call(m["ticket"].(string), "code"); c != 409 {
				t.Fatal(c)
			}
		})
	}
	_, m := f.call(a.issue("snapshot"), "begin")
	g, _ := a.current("snapshot")
	g.Target.Head = "h2"
	a.grants.Store("snapshot", reviewLease{g, t.Context(), t.Context()})
	if c, _ := f.call(m["ticket"].(string), "finish"); c != 409 {
		t.Fatal(c)
	}
	_, m = f.call(a.issue("A"), "begin")
	t.Setenv("ALMA_ADVISOR_LIVE", "0")
	if c, _ := f.call(m["ticket"].(string), "ci"); c != 403 || f.reads.Load() != 0 {
		t.Fatal(c)
	}
}

func copyReviewRecords(t *testing.T, source string) (string, []string) {
	root := t.TempDir()
	const record = "shared/mcp-g2/r8/g2-record.json"
	const approval = "shared/mcp-g2/r8-pass.json"
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	var g2 struct{ Artifacts map[string]string }
	if json.Unmarshal(read(record), &g2) != nil {
		t.Fatal(record)
	}
	write := func(name string, data []byte) {
		path := filepath.Join(root, name)
		if os.MkdirAll(filepath.Dir(path), 0700) != nil || os.WriteFile(path, data, 0600) != nil {
			t.Fatal(name)
		}
	}
	for name := range g2.Artifacts {
		write(name, read(name))
	}
	write(record, read(record))
	write(approval, read(approval))
	const migration = "shared/mcp-g3/dev-migration.json"
	write(migration, read(migration))
	const original = "shared/mcp-p0/g1-pass.json"
	var g1 struct{ Artifacts map[string]string }
	if json.Unmarshal(read(original), &g1) != nil {
		t.Fatal(original)
	}
	write(original, read(original))
	names := []string{approval, record, "shared/mcp-g2/r8-g1/shared/mcp-p0/g1-record.json", "shared/mcp-g2/r8/normal.jsonl", original, migration, "bin/alma", "electron/mcp-g1-replay.sh"}
	for name := range g1.Artifacts {
		if _, shared := g2.Artifacts[name]; !shared {
			names = append(names, name)
			write(name, read(name))
		}
	}
	if len(names) != 14 {
		t.Fatal(names)
	}
	return root, names
}
func TestAdvisorRecordLoss(t *testing.T) {
	f := newReviewRig(t)
	a := f.app.reviews
	root, names := copyReviewRecords(t, a.root)
	a.root = root
	for _, name := range names {
		path := filepath.Join(root, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		write := func(b []byte) {
			if err := os.WriteFile(path, b, 0600); err != nil {
				t.Fatal(err)
			}
		}
		for _, change := range []string{"missing", "failed", "rollback", "version"} {
			code, m := f.call(a.issue("A"), "begin")
			if code != 200 {
				t.Fatal("positive control", name)
			}
			switch change {
			case "missing":
				if err := os.Remove(filepath.Join(root, name)); err != nil {
					t.Fatal(err)
				}
			case "failed":
				write([]byte(`{"status":"failed"}`))
			case "rollback":
				write([]byte(strings.ReplaceAll(string(data), `"rolledBack": false`, `"rolledBack": true`) + " "))
			case "version":
				write([]byte(strings.ReplaceAll(string(data), advisorPolicy, "different") + " "))
			}
			if a.issue("A") != "" {
				t.Fatal(name, change)
			}
			if code, _ := f.call(m["ticket"].(string), "ci"); code != 409 || f.reads.Load() != 0 {
				t.Fatal(name, change, code)
			}
			write(data)
		}
	}
}

func TestAdvisorParentAndService(t *testing.T) {
	f := newReviewRig(t)
	a := f.app.reviews
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	tickets := []string{}
	for _, id := range []string{"A", "sibling"} {
		g, _ := a.current(id)
		_, ticket := a.delegate(parent, t.Context(), g)
		if _, second := a.delegate(parent, t.Context(), g); second != "" {
			t.Fatal("shared live credential")
		}
		c, m := f.call(ticket, "begin")
		if c != 200 {
			t.Fatal(c)
		}
		tickets = append(tickets, m["ticket"].(string))
	}
	cancel()
	for _, ticket := range tickets {
		if c, _ := f.call(ticket, "ci"); c != 409 || f.reads.Load() != 0 {
			t.Fatal(c)
		}
	}
	g, _ := a.current("B")
	g.Certificate = []byte("invalid fixture trust")
	_, ticket := a.delegate(t.Context(), t.Context(), g)
	c, m := f.call(ticket, "begin")
	if c != 200 {
		t.Fatal(c)
	}
	if c, _ = f.call(m["ticket"].(string), "diff"); c == 200 || f.reads.Load() != 0 {
		t.Fatal(c)
	}
	g.Endpoint = ""
	g.Credential = ""
	g.Snapshot = map[string]string{"code": "B_ONLY"}
	_, ticket = a.delegate(t.Context(), t.Context(), g)
	c, m = f.call(ticket, "begin")
	if c != 200 || len(m["input"].(map[string]any)["active"].([]string)) != 0 {
		t.Fatal(c)
	}
	if c, m = f.call(m["ticket"].(string), "finish"); c != 200 || m["conclusion"] != "inconclusive" {
		t.Fatal(c)
	}
}

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/yetone/alma/server-go/internal/iabhost"
	"github.com/yetone/alma/server-go/internal/mcpclient"
	"github.com/yetone/alma/server-go/internal/paneltools"
)

func TestG2PanelScope(t *testing.T) {
	endpoint := sha256.Sum256([]byte("https://panel.invalid/mcp"))
	b := &paneltools.Binding{Account: "user", Workspace: "w", Scope: "workspace", Projects: []string{"A"}, Endpoint: hex.EncodeToString(endpoint[:])}
	a := mcpclient.Authority{AccountID: "user", WorkspaceID: "w", ProjectIDs: []string{"A"}, Endpoint: endpoint}
	if !samePanelScope(b, &a) || samePanelScope(b, nil) {
		t.Fatal("C39 exact authority required")
	}
	b.Scope, b.Project, b.Task = "node", "A", "T"
	if samePanelScope(b, &a) {
		t.Fatal("node grant removed a project capability")
	}
	b.Scope = "workspace"
	for _, change := range []func(*mcpclient.Authority){
		func(a *mcpclient.Authority) { a.AccountID = "other" },
		func(a *mcpclient.Authority) { a.WorkspaceID = "other" },
		func(a *mcpclient.Authority) { a.ProjectIDs = []string{"B"} },
		func(a *mcpclient.Authority) { a.ProjectIDs = []string{"A", "B"} },
		func(a *mcpclient.Authority) { a.Endpoint[0] ^= 1 },
	} {
		other := a
		change(&other)
		if samePanelScope(b, &other) {
			t.Fatal("C39 distinct scope collapsed")
		}
	}
}

func startPanelRunner(t *testing.T, extra ...string) *g1FixtureHost {
	t.Helper()
	if os.Getenv("G2_DESKTOP") != "1" {
		t.Skip("requires locally built desktop test executable")
	}
	f := newG1Host(t)
	t.Setenv("ALMA_COLLAB_NATIVE", "1")
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "1")
	t.Setenv("ALMA_G1_GATE_EVIDENCE", "../../../shared/mcp-p0/g1-pass.json")
	for _, stmt := range []string{"UPDATE chat_threads SET id='bound', workspace_id='workspace', model='test:m'", "UPDATE workspaces SET id='workspace'", "UPDATE providers SET id='test'"} {
		if _, err := f.s.DB().Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	h := iabhost.New(iabhost.Config{Idle: func() bool { return true }})
	f.s.Iab = h
	srv := httptest.NewServer(http.HandlerFunc(h.ServeHost))
	t.Cleanup(srv.Close)
	timeout := 45 * time.Second
	if os.Getenv("G3_PANEL") != "" {
		timeout = 135 * time.Second
	}
	lifetime, stop := context.WithTimeout(context.Background(), timeout)
	t.Cleanup(stop)
	cmd := exec.CommandContext(lifetime, "../../../g2-host.test.exe", "-test.run=^TestCollabSavedEdgeTurn$", "-test.v")
	cmd.Env = append(os.Environ(), "G2_WRITE=1", "G2_HOST_PORT="+strings.TrimPrefix(srv.URL, "http://127.0.0.1:"))
	cmd.Env = append(cmd.Env, extra...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+iabhost.HostPath, nil)
		if err == nil {
			c.CloseNow()
		}
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for !h.Connected() {
		if time.Now().After(deadline) {
			t.Fatal("host unavailable")
		}
		time.Sleep(time.Millisecond)
	}
	return f
}

func TestG2PublicProjects(t *testing.T) {
	f := startPanelRunner(t, "G2_WORKSPACE=1", "G2_T29=projects", "G2_QUESTION=列出公开项目")
	out, cards := f.run(t, nil, "panel", g1Call{"CollabSearch", `{}`})
	if cards != 0 || len(out) != 2 || !strings.Contains(out[0], `"name":"CollabSearch"`) || !strings.Contains(out[1], "Public sibling") {
		t.Fatal("authorized workspace list missing")
	}
}

func TestG2DirectRead(t *testing.T) {
	f := startPanelRunner(t, "G2_QUESTION=查看当前任务的评论和依赖", "G2_T29=comments")
	first, cards := f.run(t, nil, "panel", g1Call{"CollabRead", `{"field":"comments"}`})
	if cards != 0 || len(first) != 2 || !strings.Contains(first[0], `"name":"CollabRead"`) || strings.Contains(first[0], `"name":"CollabContext"`) || strings.Contains(first[0], `"name":"CollabSubmit"`) || !strings.Contains(first[1], "nextBefore") || !strings.Contains(first[1], "violet") {
		t.Fatal("initial activation or cursor")
	}
	for _, q := range []struct{ arg, want string }{{`{"field":"comments","before":"42"}`, "cedar"}, {`{"field":"dependencies"}`, "dependencyCount"}} {
		out, n := f.run(t, nil, "panel", g1Call{"CollabRead", q.arg})
		if n != 0 || len(out) != 2 || !strings.Contains(out[1], q.want) {
			t.Fatal("scoped detail missing")
		}
	}
	for _, chosen := range [][]string{{"Read"}, {}} {
		out, _ := f.run(t, chosen, "panel")
		if strings.Contains(out[0], `"name":"CollabRead"`) {
			t.Fatal("manual expanded")
		}
	}
}

func TestG2C37Recovery(t *testing.T) {
	f := startPanelRunner(t, "G2_C37=1", "G2_WORKSPACE=1")
	for i, want := range []string{"APPROVAL_REQUIRED", "OUTCOME_UNKNOWN", "SCOPE_DENIED", "OUTCOME_UNKNOWN", "reconciled"} {
		bodies, cards := f.run(t, nil, "panel", g1Call{"ToolSearch", `{"query":"CollabWorkspaceComment","type":"builtin"}`}, g1Call{"CollabWorkspaceComment", `{"project":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","task":"33333333-3333-4333-8333-333333333333","text":"unresolved"}`})
		if len(bodies) != 3 || !strings.Contains(bodies[2], want) || strings.Contains(bodies[2], "idempotencyKey") || strings.Contains(bodies[2], "local-fixture") || i >= 2 && cards != 0 || i < 2 && cards != 1 {
			t.Errorf("C37 turn %d missing %s or unexpected approval/disclosure, cards=%d", i+1, want, cards)
		} else {
			t.Logf("C37 turn %d matched=%s cards=%d", i+1, want, cards)
		}
	}
}

func TestG2CommentIntent(t *testing.T) {
	f := startPanelRunner(t, "G2_QUESTION=发表一条评论")
	out, cards := f.run(t, nil, "deny", g1Call{"ToolSearch", `{"query":"CollabComment","type":"builtin"}`}, g1Call{"CollabComment", `{"version":"2","text":"hello"}`})
	if len(out) != 3 || cards != 1 || strings.Contains(out[0], `"name":"CollabComment"`) || !strings.Contains(out[1], `"name":"CollabComment"`) || strings.Contains(out[2], "comment_task") {
		t.Fatal("comment discovery or approval")
	}
}

func TestG2PanelTurn(t *testing.T) {
	f := startPanelRunner(t)
	bodies, cards := f.run(t, nil, "panel", g1Call{"ToolSearch", `{"query":"CollabRead","type":"builtin"}`}, g1Call{"CollabRead", `{"field":"attachments"}`})
	if len(bodies) != 3 || cards != 0 || !strings.Contains(bodies[0], "CollabContext") || strings.Contains(bodies[0], `"name":"CollabRead"`) || !strings.Contains(bodies[2], "sample.pdf") {
		t.Fatal("missing panel result")
	}
	f.run(t, []string{"Read"}, "stage", g1Call{"CollabRead", `{"field":"attachments"}`})
	for _, test := range []struct{ name, input, operation string }{
		{"CollabStartTask", `{"version":"2"}`, "start_task"},
		{"CollabComment", `{"version":"2","text":"hello"}`, "comment_task"},
		{"CollabChecklist", `{"version":"2","item":"item","checked":true}`, "set_checklist_item"},
		{"CollabSubmit", `{"version":"2","submission":{"note":"ready"}}`, "submit_task"},
	} {
		search := g1Call{"ToolSearch", fmt.Sprintf(`{"query":%q,"type":"builtin"}`, test.name)}
		if test.name == "CollabComment" {
			denied, n := f.run(t, nil, "deny", search, g1Call{test.name, test.input})
			if n != 1 || strings.Contains(denied[2], test.operation) {
				t.Fatal("approval denial")
			}
		}
		out, n := f.run(t, nil, "panel", search, g1Call{test.name, test.input})
		if n != 1 || !strings.Contains(out[2], test.operation) || !strings.Contains(out[2], "viaAgent") {
			t.Fatalf("%s missing receipt", test.name)
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		out, n := f.run(t, nil, "panel", g1Call{"ToolSearch", `{"query":"CollabComment","type":"builtin"}`}, g1Call{"CollabComment", `{"version":"2","text":"lost"}`})
		if n != 1-attempt || !strings.Contains(out[2], "OUTCOME_UNKNOWN") {
			t.Fatalf("ambiguous attempt %d cards=%d", attempt, n)
		}
		t.Logf("C37 MCP attempt=%d OUTCOME_UNKNOWN cards=%d", attempt, n)
	}
	t.Setenv("ALMA_COLLAB_NATIVE", "0")
	f.run(t, nil, "stage", g1Call{"CollabContext", `{}`})
}

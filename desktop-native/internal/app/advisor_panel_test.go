package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type syntheticPanel struct {
	onStatus                      func(int32)
	restrict                      func(*reviewAssignment)
	mode, key                     string
	target                        reviewTarget
	cert                          []byte
	data                          map[string]string
	leases, status, reads, denied atomic.Int32
}

func newSyntheticPanel(mode, user, project, task string) *syntheticPanel {
	target := reviewTarget{user, "workspace", project, "orchard", task, "128", "h1", "2", "src/bounds.go", "synthetic-review", advisorPolicy, localReviewModel}
	if mode == "live" {
		target.Repo = "lagoon"
		target.Head = "h2"
	}
	return &syntheticPanel{mode: mode, key: rand.Text(), target: target, data: map[string]string{
		"code": "func valid(i, n int) bool { return i >= 0 && i <= n }",
		"diff": "- return i >= 0 && i < n\n+ return i >= 0 && i <= n",
		"ci":   "FAIL TestUpperBound: index n must be rejected",
	}}
}

func (p *syntheticPanel) serve(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	deny := func() bool { p.denied.Add(1); w.WriteHeader(403); return true }
	out := json.NewEncoder(w)
	if r.URL.Path == "/api/projects/"+p.target.Project+"/review-lease" {
		cookie, err := r.Cookie("__Host-CollabPanel.Session")
		var q map[string]string
		if err != nil || cookie.Value != "session" || r.Method != "POST" || json.NewDecoder(r.Body).Decode(&q) != nil || len(q) != 5 || q["task"] != p.target.Task || q["workspace"] != p.target.Workspace || q["policy"] != advisorPolicy || q["destination"] != localReviewModel || q["revision"] != "2" || p.leases.Add(1) != 1 {
			return deny()
		}
		a := reviewAssignment{Target: p.target, UserReads: []string{"ci", "diff", "code"}, Delegable: []string{"code", "ci", "diff"}, TaskReads: []string{"code", "diff", "ci"}, ServiceReads: []string{"diff", "ci", "code"}, Credential: p.key, Certificate: p.cert, Expires: time.Now().Add(3 * time.Minute)}
		if p.mode == "snapshot" {
			a.Snapshot = p.data
		}
		if p.restrict != nil {
			p.restrict(&a)
		}
		out.Encode(a)
		return true
	}
	if !strings.HasPrefix(r.URL.Path, "/evidence/") {
		return false
	}
	if r.Method != "GET" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer "+p.key || r.Header.Get("Cookie") != "" || p.leases.Load() != 1 {
		t.Error("bad child request")
		return deny()
	}
	kind := strings.TrimPrefix(r.URL.Path, "/evidence/")
	value := p.data[kind]
	target := p.target
	if kind == "status" {
		value = "current"
		n := p.status.Add(1)
		if p.onStatus != nil {
			p.onStatus(n)
		}
		if n >= 3 {
			switch p.mode {
			case "revoke":
				return deny()
			case "rollback":
				os.Setenv("ALMA_ADVISOR_LIVE", "0")
			case "head":
				target.Head = "h3"
			}
		}
	} else {
		if value == "" || p.mode == "snapshot" {
			t.Error("unauthorized read")
			return deny()
		}
		p.reads.Add(1)
		if p.mode == "foreign" {
			target.Project = "foreign"
			value = "FOREIGN_ONLY"
		}
	}
	out.Encode(map[string]any{"target": target, "kind": kind, "excerpt": value, "private": "PRIVATE_ONLY"})
	return true
}

func TestLocalPanelPilot(t *testing.T) {
	g := &panelGrant{model: "test:m", panel: "https://127.0.0.1:12345"}
	if !g.localPilot() {
		t.Fatal("local fixture rejected")
	}
	for _, panel := range []string{"https://panel.invalid:12345", "http://127.0.0.1:12345", "https://127.0.0.1", "https://user@127.0.0.1:12345"} {
		g.panel = panel
		if g.localPilot() {
			t.Fatal(panel)
		}
	}
	g.panel, g.model = "https://127.0.0.1:12345", "cloud:m"
	if g.localPilot() {
		t.Fatal("non-pilot model admitted")
	}
}

func TestAdvisorForeground(t *testing.T) {
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "1")
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"ALMA_DATA_DIR": t.TempDir(), "G3_PANEL": "live", "G2_QUESTION": "Ask the read-only Advisor to review the assigned PR.", "ALMA_G3_ROOT": root, "ALMA_MCP_SEARCH": "local", "ALMA_MCP_POLICY": "on", "ALMA_COLLAB_NATIVE": "1", "ALMA_ADVISOR_DELEGATE": "1", "ALMA_ADVISOR_LIVE": "1"} {
		t.Setenv(k, v)
	}
	// Two independently foreground windows register with the same desktop
	// ticket authority. Neither window can borrow the other's panel grant.
	host := &App{}
	if !host.installReviews(root, func(_, op, result string, sent bool) { t.Log(op, result, sent) }) {
		t.Fatal("gate")
	}
	invoke := func(ctx context.Context, ticket, action string) (int, map[string]any) {
		raw, _ := json.Marshal(map[string]string{"ticket": ticket, "destination": localReviewModel, "action": action})
		code, out := host.reviews.handle(ctx, raw)
		m, _ := out.(map[string]any)
		return code, m
	}
	start := func(t *testing.T, a *App, p *syntheticPanel) string {
		g := a.panelGrantFor("bound")
		if g == nil || g.turn.Load() == nil {
			t.Fatal("no bound turn")
		}
		raw, _ := json.Marshal(nativeRequest{Tool: "CollabReview", WorkspaceID: g.edge.Workspace, Model: g.model, Ref: g.turn.Load().ref, Args: map[string]json.RawMessage{}})
		code, out := a.nativePanel(t.Context(), g, raw)
		if code != 200 {
			t.Fatal("issuance", code, p.leases.Load())
		}
		code, input := invoke(t.Context(), out.(map[string]string)["ticket"], "begin")
		if code != 200 || input["input"].(map[string]any)["project"] != p.target.Project {
			t.Fatal("begin", code)
		}
		return input["ticket"].(string)
	}
	for _, mode := range []string{"manual", "disabled", "account", "workspace", "switch", "stop", "expired", "subset", "concurrent", "originalG1"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "originalG1" {
				copyRoot, _ := copyReviewRecords(t, root)
				t.Setenv("ALMA_G3_ROOT", copyRoot)
				host.reviews.root = copyRoot
				defer func() { host.reviews.root = root }()
			}
			savedEdgeTurn(t, host.reviews, func(a *App, p *syntheticPanel) {
				g := a.collab.grant
				if mode == "subset" {
					p.restrict = func(x *reviewAssignment) { x.Delegable = []string{"code", "diff"}; x.Denied = []string{"diff"} }
				}
				if mode == "expired" {
					p.restrict = func(x *reviewAssignment) { x.Expires = time.Now().Add(time.Second) }
				}
				entered, release := make(chan struct{}), make(chan struct{})
				p.onStatus = func(n int32) {
					if n == 3 && mode != "subset" {
						close(entered)
						<-release
					}
				}
				ticket := start(t, a, p)
				if mode == "subset" {
					if c, _ := invoke(t.Context(), ticket, "ci"); c == 200 || p.reads.Load() != 0 {
						t.Fatal("delegable scope")
					}
					return
				}
				done := make(chan int, 1)
				go func() { c, _ := invoke(t.Context(), ticket, "code"); done <- c }()
				select {
				case <-entered:
				case <-time.After(4 * time.Second):
					close(release)
					t.Fatal("no status")
				}
				switch mode {
				case "originalG1":
					if err := os.WriteFile(filepath.Join(host.reviews.root, "shared/mcp-p0/ts-timing.json"), []byte("{}"), 0600); err != nil {
						close(release)
						t.Fatal(err)
					}
				case "manual":
					a.threadByID("bound").Tools = json.RawMessage(`["Read"]`)
				case "disabled":
					a.cmp.tools["bound"] = &cmpSel{}
				case "account":
					a.collab.native.session.Session.UserID = "changed"
				case "workspace":
					a.threadByID("bound").WorkspaceID = nil
				case "switch":
					a.current = "other"
				case "stop":
					g.clearTurn()
				case "expired":
					time.Sleep(time.Second)
				case "concurrent":
					t.Setenv("G3_PANEL", "other")
					func() {
						defer close(release)
						savedEdgeTurn(t, host.reviews, func(b *App, q *syntheticPanel) {
							if q.target.Project == p.target.Project {
								t.Fatal("same project")
							}
							other := start(t, b, q)
							g.clearTurn()
							code, m := invoke(t.Context(), other, "ci")
							if code != 200 || q.reads.Load() != 1 || m["input"].(map[string]any)["project"] != q.target.Project {
								t.Fatal("sibling", code)
							}
							if c, report := invoke(t.Context(), m["ticket"].(string), "finish"); c != 200 || !strings.HasPrefix(report["locations"].([]string)[0], q.target.Project+"/") {
								t.Fatal("sibling report")
							}
						})
					}()
				}
				if mode != "concurrent" {
					close(release)
				}
				if c := <-done; c == 200 || p.reads.Load() != 0 {
					t.Fatal("stale read", c, p.reads.Load())
				}
			})
		})
	}
}

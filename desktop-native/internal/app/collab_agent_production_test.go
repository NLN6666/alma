package app

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestCollabProductionToolSelection(t *testing.T) {
	g := &panelGrant{agent: panelAgentConfig{native: true}}
	for _, keys := range [][]string{cmpAllToolKeys, append([]string{"files__read"}, cmpAllToolKeys...), cmpAllToolKeys[1:], {}, {"Bash", "ToolSearch"}} {
		raw, _ := json.Marshal(keys)
		want := len(keys) >= len(cmpAllToolKeys)
		if g.allowsPanelTools(keys) != want || g.allowsPanelTools(json.RawMessage(raw)) != want {
			t.Fatal("live and saved selections disagree", keys)
		}
	}
	g.agent.native = false
	if g.allowsPanelTools(cmpAllToolKeys) {
		t.Fatal("non-native grant widened")
	}
}

func TestCollabProductionForeground(t *testing.T) {
	for _, key := range []string{"ALMA_COLLAB_NATIVE", "ALMA_G3_ROOT", "ALMA_G1_GATE_EVIDENCE"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ALMA_DATA_DIR", t.TempDir())
	t.Setenv("G3_PANEL", "production")
	t.Setenv("G2_QUESTION", "让 Advisor 审查当前 PR")
	savedEdgeTurn(t, nil, func(a *App, p *syntheticPanel) {
		g := a.collab.grant
		if g == nil || !g.agent.native || g.turn.Load() == nil || g.turn.Load().initial != "CollabReview" {
			t.Fatal("review missing from linked send")
		}
		ref := g.turn.Load().ref
		call := func(tool string, args map[string]string, want int) map[string]any {
			t.Helper()
			r := map[string]any{"thread": g.thread, "action": "native", "workspaceId": g.edge.Workspace, "model": g.model, "tool": tool, "args": args}
			if tool != "catalog" {
				r["ref"] = ref
			}
			raw, _ := json.Marshal(r)
			code, out := a.panelControlContext(t.Context(), raw)
			if code != want {
				t.Fatalf("%s: got %d, want %d", tool, code, want)
			}
			body, _ := json.Marshal(out)
			var result map[string]any
			json.Unmarshal(body, &result)
			return result
		}
		catalog := call("catalog", nil, 200)
		if catalog["production"] != true || catalog["advisorModel"] != "byok:model:review" || catalog["ref"] != ref {
			t.Fatal("independent model selection lost", catalog)
		}
		report := func(ticket, name string, want int) {
			t.Helper()
			raw, _ := json.Marshal(map[string]any{
				"thread": g.thread, "action": "native", "workspaceId": g.edge.Workspace, "model": g.model,
				"ref": ticket, "tool": "request-tools", "wireTools": []string{name},
			})
			if code, _ := a.panelControlContext(t.Context(), raw); code != want {
				t.Fatalf("request report %s: got %d want %d", name, code, want)
			}
		}
		report(ref, "CollabReview", 200)
		report("stale", "CollabRead", 403)
		report(ref, "CollabComment", 403)
		if names, ok := a.panelWireStatus(g.thread); !ok || len(names) != 1 || names[0] != "CollabReview" {
			t.Fatal("stale or ungranted report displaced the last request")
		}
		start := func() map[string]string {
			out := call("CollabReview", map[string]string{}, 200)
			if out["advisorModel"] != catalog["advisorModel"] || !strings.Contains(out["evidence"].(string), p.data["diff"][:10]) || p.leases.Load() != 0 {
				t.Fatal("review not bound to production PR evidence")
			}
			return map[string]string{"ticket": out["ticket"].(string), "phase": "before"}
		}
		args := start()
		call("CollabReview", map[string]string{}, 403)
		call("review-check", args, 200)
		call("review-check", args, 403)
		args["phase"] = "after"
		call("review-check", args, 200)
		call("review-check", args, 403)
		g.startBoundTurn(t.Context(), g.turn.Load().summary, "CollabReview")
		ref = g.turn.Load().ref
		args = start()
		call("review-check", args, 200)
		args["phase"] = "after"
		p.data["diff"] += "\n+ changed"
		call("review-check", args, 409)
		call("review-check", args, 403)
		a.brIabPeek(func() { a.settingsTree["collabAgent"].(map[string]any)["advisorEnabled"] = false })
		call("catalog", nil, 403)
		if g.live(g.turn.Load()) {
			t.Fatal("old turn survived disabling Advisor")
		}
	})
}

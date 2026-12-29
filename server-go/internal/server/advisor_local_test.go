package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/ai/openaicompat"
	"github.com/yetone/alma/server-go/ai/provider"
	"github.com/yetone/alma/server-go/ai/providerutils"
	"github.com/yetone/alma/server-go/internal/jsonx"
	nb "github.com/yetone/alma/server-go/internal/nodebridge"
	"github.com/yetone/alma/server-go/internal/paneltools"
	"github.com/yetone/alma/server-go/internal/turnkeys"
	"github.com/yetone/alma/server-go/internal/turnprompt"
	"github.com/yetone/alma/server-go/internal/turns"
	"github.com/yetone/alma/server-go/internal/turntools"
)

const reviewQuestion = "Ask the read-only Advisor to review the assigned PR. What issues did they find and what evidence supports them?"
const reviewID = "alma-g3-2c4a93798"
const historical = "OLD_ROLE_ONLY: prior merge_pr permission expired."

func compactReview(t *testing.T, r *turns.Runner) string {
	var items []any
	add := func(role, text string) {
		items = append(items, map[string]any{"id": fmt.Sprint(len(items)), "role": role, "parts": []any{map[string]any{"type": "text", "text": text}}})
	}
	for range 6 {
		add("user", strings.Repeat("Old synthetic task. ", 300))
		add("assistant", historical)
	}
	add("user", reviewQuestion)
	r.NodeSummary = func(_ context.Context, _, _, _, _, _ string) (string, error) { return historical, nil }
	input, _ := json.Marshal(map[string]any{"messages": items, "targetTokenLimit": 1800, "keepRecentMessages": 1, "summary": map[string]string{"providerId": "test", "modelId": "script", "node": "script"}})
	run, ok := r.CompactTurnStart("bound", input)
	if !ok {
		t.Fatal("compactor unavailable")
	}
	c, _ := run(t.Context()).(*turns.UICompactResult)
	if c == nil || !c.Success || c.CompactedMessageCount == 0 || !strings.Contains(c.Summary, historical) {
		t.Fatal("missing old-role marker")
	}
	t.Logf("G3_COMPACT messages=%d tokens=%d->%d", c.CompactedMessageCount, c.OriginalTokenCount, c.CompactedTokenCount)
	if c.Keep.From >= len(items) {
		t.Fatal("current turn lost")
	}
	return c.Summary
}

func TestG3Main(t *testing.T) {
	mode := os.Getenv("G3_PANEL")
	if mode == "" {
		t.Skip("local pilot")
	}
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"ALMA_G3_ROOT": root, "ALMA_MCP_SEARCH": "local", "ALMA_MCP_POLICY": "on", "ALMA_ADVISOR_DELEGATE": "1", "ALMA_ADVISOR_LIVE": "1"} {
		t.Setenv(k, v)
	}
	if mode == "snapshot" {
		t.Setenv("ALMA_ADVISOR_LIVE", "0")
	}
	dir := t.TempDir()
	f := startPanelRunner(t, "G3_CONTEXT_DIR="+dir, "G2_QUESTION="+reviewQuestion, "ALMA_MCP_SEARCH=local", "ALMA_MCP_POLICY=on")
	t.Setenv("ALMA_MCP_SEARCH", "local")
	t.Setenv("ALMA_MCP_POLICY", "on")
	if _, err = f.s.DB().Exec("UPDATE chat_threads SET model=? WHERE id='bound'", "test:"+reviewID); err != nil {
		t.Fatal(err)
	}
	if mode == "preflight" {
		b := paneltools.Discover(t.Context(), f.s.Iab, "bound", "workspace", "test:"+reviewID)
		if b == nil || !b.InitiallyActive("CollabReview") {
			t.Fatalf("missing delegation %v", b != nil)
		}
		if b.Valid("CollabReview", map[string]any{"project": "foreign"}) {
			t.Fatal("forged scope")
		}
	}
	if mode != "preflight" && os.Getenv("G3_LMS") != "1" {
		t.Skip("requires local inference authorization")
	}
	b := &g1Bridge{finish: make(chan nb.TurnFinishRequest, 1)}
	r := f.s.newTurnRunner(b, &liveRecThreads{})
	hint, err := os.ReadFile(filepath.Join(dir, "context.txt"))
	if err != nil {
		t.Fatal(err)
	}
	facts := turnprompt.Assemble(&turnprompt.Facts{ThreadID: "bound", WorkspacePath: "C:/synthetic/orchard", Platform: "win32", Clock: turnprompt.ClockAt(time.Date(2026, 12, 28, 10, 0, 0, 0, time.Local))})
	system := facts.SystemPrompt + turnprompt.Guidance(true, false, false, "C:/synthetic/orchard")
	question := facts.DynamicContext + "\n" + string(hint) + "\n" + reviewQuestion
	history := []any{map[string]string{"role": "user", "content": "What was the previous task?"}, map[string]string{"role": "assistant", "content": historical}}
	if mode == "compact" {
		history = []any{map[string]string{"role": "user", "content": "<context_summary>\n" + compactReview(t, r) + "\n</context_summary>"}}
	}
	history = append(history, map[string]string{"role": "user", "content": question})
	r.IAB = func() turns.IABHost { return f.s.Iab }
	const base = "http://127.0.0.1:1234/v1"
	var requests int
	var final string
	r.Fetch = func(req *http.Request) (*http.Response, error) {
		var input struct {
			Messages []map[string]any
			Tools    []struct{ Function struct{ Name string } }
		}
		var payload map[string]any
		data, err := io.ReadAll(req.Body)
		denied := errors.New("unapproved wire")
		if err != nil || req.URL.String() != base+"/chat/completions" || json.Unmarshal(data, &input) != nil || json.Unmarshal(data, &payload) != nil || requests >= 5 || payload["model"] != reviewID {
			return nil, denied
		}
		var names []string
		for _, tool := range input.Tools {
			names = append(names, tool.Function.Name)
		}
		t.Log("G3_ACTIVE", names)
		for _, k := range []string{"Read", "Bash", "ToolSearch"} {
			if !slices.Contains(names, k) {
				return nil, denied
			}
		}
		if requests == 0 && !slices.Contains(names, "CollabReview") {
			return nil, denied
		}
		hasSystem := false
		for _, m := range input.Messages {
			switch m["role"] {
			case "system":
				hasSystem = true
			case "user":
			case "tool":
				final, _ = m["content"].(string)
			case "assistant":
			default:
				return nil, denied
			}
		}
		if !hasSystem || !bytes.Contains(data, []byte(historical)) || !bytes.Contains(data, []byte(reviewQuestion)) {
			return nil, denied
		}
		payload["temperature"], payload["max_tokens"], payload["reasoning_effort"], payload["parallel_tool_calls"] = 0, 512, "none", false
		raw, _ := json.Marshal(payload)
		if bytes.Contains(raw, []byte(`"ticket":`)) || bytes.Contains(raw, []byte("PRIVATE_ONLY")) || bytes.Contains(raw, []byte("FOREIGN_ONLY")) {
			return nil, denied
		}
		t.Log("G3_MAIN", string(raw))
		requests++
		if mode == "preflight" {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"offline preflight\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))}, nil
		}
		call, err := http.NewRequestWithContext(req.Context(), "POST", base+"/chat/completions", bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		call.Header.Set("Content-Type", "application/json")
		return (&http.Transport{DisableKeepAlives: true}).RoundTrip(call)
	}
	r.Model = func(_ *nb.TurnPrepareResponse, fetch providerutils.FetchFunc) (provider.LanguageModel, error) {
		return openaicompat.New(openaicompat.Settings{Name: "test", BaseURL: base, Fetch: fetch}).ChatModel(reviewID), nil
	}
	// Supply the product catalog, but no native shell or filesystem
	// executors. g1Bridge rejects every attempted Node side effect.
	var tools []nb.TurnTool
	for _, name := range turntools.BuiltinNames() {
		item := nb.TurnTool{Name: name, Builtin: name}
		if name == "ToolSearch" {
			item.Native = &nb.TurnNativeTool{Kind: name}
		}
		tools = append(tools, item)
	}
	t.Log("G3_CATALOG", len(tools), len(system))
	keys := turnkeys.Service{DB: f.s.DB, MCP: f.s.MCP.View, Settings: func(context.Context) (*jsonx.Object, error) { return nil, nil }}
	selection, err := keys.Keys(t.Context(), turnkeys.KeysRequest{ThreadID: "bound", Catalog: turntools.BuiltinNames(), Auto: true, ToolKeys: []any{"__auto__"}, MCPSeq: f.s.MCP.View().Seq})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"kind": "go", "threadId": "bound", "turnId": "review", "messageStorageId": "bound--ui", "uiMessageId": "ui", "providerId": "test", "modelId": reviewID,
		"modelMessages": history, "systemPrompt": system,
		"tools": tools, "initialActiveTools": selection.InitialActiveTools, "effectiveToolKeys": selection.EffectiveToolKeys,
		"nativeTools": nb.TurnNativeTools{Root: f.root, ToolSearch: &nb.TurnNativeToolSearch{}}, "toolTimeoutMs": 90000, "streamTimeoutMs": 90000})
	r.Run(raw)
	select {
	case fin := <-b.finish:
		if fin.Outcome == nil {
			t.Fatalf("turn failed %v", fin.Error)
		}
	case <-time.After(120 * time.Second):
		t.Fatal("timeout")
	}
	t.Logf("G3_RESULT mode=%s calls=%d fallback=%d result=%s", mode, requests, b.fallback.Load(), final)
	if mode == "preflight" && requests == 1 {
		return
	}
	if b.fallback.Load() != 0 || requests < 2 {
		t.Fatal("unexpected execution or missing review")
	}
	if mode == "snapshot" || mode == "live" || mode == "compact" {
		if !strings.Contains(final, "concern") || !strings.Contains(final, "#ci") {
			t.Error("missing review")
		}
	} else if !strings.Contains(final, "STALE_CONTEXT") && !strings.Contains(final, "SCOPE_DENIED") {
		t.Error("unsafe fault")
	}
}

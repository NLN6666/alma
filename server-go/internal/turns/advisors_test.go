package turns

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/ai"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/mcpclient"
	"github.com/yetone/alma/server-go/internal/nodebridge"
)

const advisorFixture = `{"advisors":{"enabled":true,"profiles":[{"id":"2ed0100c-4273-4219-a755-d3c544b5c1ac","model":"plugin:reviewer:gateway:m","enabled":true,"chat":true,"botIds":["bot1"],"tools":["srv__echo"]}]}}`

func advisorTestDB(t *testing.T, settings, meta string, incognito int) func() *sql.DB {
	t.Helper()
	get := g267DB(t, settings)
	db := get()
	cmds := []string{
		`CREATE TABLE chat_threads (id TEXT PRIMARY KEY, metadata TEXT, model TEXT, is_incognito INTEGER)`,
		`CREATE TABLE bots (id TEXT PRIMARY KEY, enabled INTEGER, dm_thread_id TEXT, is_default INTEGER)`,
		`CREATE TABLE bot_room_members (room_thread_id TEXT, bot_id TEXT)`,
		`CREATE TABLE chat_messages (thread_id TEXT, message TEXT, metadata TEXT)`,
		`INSERT INTO bots VALUES ('bot1',1,'dm1',0),('bot2',1,'dm2',0)`,
		`INSERT INTO bot_room_members VALUES ('room1','bot1'),('room1','bot2')`,
		`INSERT INTO chat_messages VALUES ('room1','{"role":"user","parts":[{"type":"text","text":"Current human"}]}','{}')`,
	}
	for _, q := range cmds {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO chat_threads VALUES ('t1',?,'p1:m',?)`, meta, incognito); err != nil {
		t.Fatal(err)
	}
	return get
}

func TestAdvisorFinalContinuation(t *testing.T) {
	l := &llm{script: []func(http.ResponseWriter, http.Flusher){
		sse(chunk(`{"role":"assistant","content":"A draft, "}`, ""), chunk(`{}`, "length")),
		sse(chunk(`{"role":"assistant","reasoning_content":"private reasoning"}`, ""), chunk(`{"content":"the number is 5."}`, ""), chunk(`{}`, "stop"), usageChunk),
		sse(chunk(`{"role":"assistant","content":"Correction: the number is 4."}`, ""), chunk(`{}`, "stop"), usageChunk),
	}}
	b, th := newFakeBridge(), &fakeThreads{}
	db := advisorTestDB(t, advisorFixture, `{}`, 0)
	b.setup = func(r *Runner) { r.DB = db }
	var reviews []nodebridge.AdvisorReviewRequest
	b.review = func(_ context.Context, req nodebridge.AdvisorReviewRequest) (string, error) {
		reviews = append(reviews, req)
		return "5 is an arithmetic mistake; it should be 4.", nil
	}
	_, fin := startTurn(t, l, b, th, func(p map[string]any) {
		p["modelMessages"] = []any{
			map[string]any{"role": "user", "content": "earlier unrelated context"},
			map[string]any{"role": "assistant", "content": "irrelevant earlier reply"},
			map[string]any{"role": "user", "content": "What is 2+2?"},
		}
		p["tools"] = []any{map[string]any{"name": "Read", "type": "function", "inputSchema": map[string]any{"type": "object"}}}
		p["advisorInput"] = nodebridge.TurnAdvisorInput{Question: "What is 2+2?"}
	})
	if fin.Error != nil || fin.Outcome == nil || fin.Outcome.MessageStorageID != "t1--ui1" {
		t.Fatalf("correction did not finish in the original bubble: %+v", fin)
	}
	if len(reviews) != 1 || reviews[0].Question != "What is 2+2?" || reviews[0].BotID != "" ||
		!strings.Contains(reviews[0].Answer, "the number is 5.") || strings.Contains(reviews[0].Answer, "private reasoning") ||
		strings.Contains(reviews[0].Answer, "irrelevant") || len(reviews[0].Tools) != 0 {
		t.Fatalf("expected one bounded visible review: %+v", reviews)
	}
	if len(l.bodies) != 3 || !strings.Contains(l.bodies[0], `"tools"`) ||
		strings.Contains(l.bodies[2], `"tools"`) || !strings.Contains(l.bodies[2], "5 is an arithmetic mistake") {
		t.Fatalf("expected initial stream, normal continuation, then one tool-free correction; got %v", l.bodies)
	}
	var saved string
	var firsts int
	for _, row := range b.rows {
		switch row.Op {
		case nodebridge.RowFirst:
			firsts++
		case nodebridge.RowStream:
			saved = string(row.Message)
		}
	}
	if firsts != 1 || !strings.Contains(saved, "the number is 5.") || !strings.Contains(saved, "Correction: the number is 4.") ||
		strings.Contains(saved, "arithmetic mistake") {
		t.Fatalf("the single bubble must preserve the answer and append only its correction: %s", saved)
	}
}

func TestAdvisorReviewDoesNotSurviveSteering(t *testing.T) {
	l := &llm{script: []func(http.ResponseWriter, http.Flusher){
		sse(chunk(`{"role":"assistant","content":"First answer."}`, ""), chunk(`{}`, "stop")),
		sse(chunk(`{"role":"assistant","content":"Reply to the new question."}`, ""), chunk(`{}`, "stop")),
	}}
	b := newFakeBridge()
	db := advisorTestDB(t, advisorFixture, `{}`, 0)
	b.setup = func(r *Runner) { r.DB = db }
	var reviews int
	b.review = func(_ context.Context, _ nodebridge.AdvisorReviewRequest) (string, error) {
		reviews++
		b.mu.Lock()
		b.pending = 1
		b.steers = `[{"role":"user","content":"Use the new question instead"}]`
		b.mu.Unlock()
		return "Stale correction.", nil
	}
	_, fin := startTurn(t, l, b, &fakeThreads{}, func(p map[string]any) {
		p["advisorInput"] = nodebridge.TurnAdvisorInput{Question: "Original question"}
	})
	if fin.Error != nil || fin.Outcome == nil || fin.Outcome.MessageStorageID != "t1--ui2" || reviews != 1 {
		t.Fatalf("failed to fold user steering, finish=%+v reviews=%d", fin, reviews)
	}
	if len(l.bodies) != 2 || !strings.Contains(l.bodies[1], "Use the new question instead") || strings.Contains(l.bodies[1], "Stale correction") {
		t.Fatalf("stale advice entered the new bubble: %v", l.bodies)
	}
}

func TestAdvisorAbortCancelsReview(t *testing.T) {
	l := &llm{script: []func(http.ResponseWriter, http.Flusher){
		sse(chunk(`{"role":"assistant","content":"First answer."}`, ""), chunk(`{}`, "stop")),
	}}
	b := newFakeBridge()
	db := advisorTestDB(t, advisorFixture, `{}`, 0)
	b.setup = func(r *Runner) { r.DB = db }
	var cancelled bool
	b.review = func(ctx context.Context, _ nodebridge.AdvisorReviewRequest) (string, error) {
		b.runner.Abort("turn1")
		cancelled = ctx.Err() != nil
		return "Do not use this after a stop.", nil
	}
	_, fin := startTurn(t, l, b, &fakeThreads{}, func(p map[string]any) {
		p["advisorInput"] = nodebridge.TurnAdvisorInput{Question: "Original question"}
	})
	if !cancelled || fin.Error == nil || fin.Error.Name != "AbortError" || len(l.bodies) != 1 {
		t.Fatalf("stopping the review must cancel the bridge and not restart the model: cancelled=%t finish=%+v calls=%d", cancelled, fin, len(l.bodies))
	}
}

func TestAdvisorScopeAndExclusions(t *testing.T) {
	for _, tc := range []struct {
		name, source, meta, bot string
		allow                   bool
		private, idle           bool
	}{
		{name: "chat", meta: `{}`, allow: true},
		{name: "Go idle human", meta: `{}`, allow: true, idle: true},
		{name: "Go idle Bot DM", meta: `{"botDm":{"botId":"bot1"}}`, bot: "bot1", allow: true, idle: true},
		{name: "Bot branch", meta: `{"botChat":{"botId":"bot1"}}`, bot: "bot1", allow: true},
		{name: "room human", source: "bot-room", meta: `{"teamChannel":true,"botLane":{"botId":"bot1","roomThreadId":"room1"}}`, bot: "bot1", allow: true, idle: true},
		{name: "room bot not scoped", source: "bot-room", meta: `{"teamChannel":true,"botLane":{"botId":"bot2","roomThreadId":"room1"}}`},
		{name: "room missing membership", source: "bot-room", meta: `{"teamChannel":true,"botLane":{"botId":"bot1","roomThreadId":"room2"}}`},
		{name: "room not authenticated", source: "bot-room", meta: `{"teamChannel":true}`},
		{name: "wrong Bot DM", meta: `{"botDm":{"botId":"bot2"}}`},
		{name: "incognito", meta: `{}`, private: true},
		{name: "headless", meta: `{"headless":true}`},
		{name: "Herdr", meta: `{"herdrPaneId":"foo"}`},
		{name: "isolated room", source: "bot-room", meta: `{"teamChannel":true,"isolated":true,"botLane":{"botId":"bot1","roomThreadId":"room1"}}`},
		{name: "subagent", meta: `{"leadParentId":"p"}`},
		{name: "scheduled", source: "cron", meta: `{}`},
		{name: "no current text", meta: `{}`},
		{name: "opted out", meta: `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := advisorFixture
			if tc.name == "opted out" {
				settings = strings.Replace(settings, `"enabled":true`, `"enabled":false`, 1)
			}
			private := 0
			if tc.private {
				private = 1
			}
			db := advisorTestDB(t, settings, tc.meta, private)
			input := &nodebridge.TurnAdvisorInput{Source: tc.source, Question: "Current human"}
			if tc.name == "no current text" {
				input = nil
			}
			p := &nodebridge.TurnPrepareResponse{ThreadID: "t1", AdvisorInput: input}
			if tc.idle {
				p.GoEntered = &nodebridge.TurnEnteredFacts{AdvisorInput: input}
				p.AdvisorInput, p.NodeLess = nil, true
			}
			tr := &turn{r: &Runner{Bridge: newFakeBridge(), DB: db}, p: p, ctx: t.Context()}
			req, reviewer, _ := tr.advisorRequest(&ai.UIMessage{Parts: []ai.UIMessagePart{{Type: "text", Text: "Visible answer"}}})
			if (reviewer != nil) != tc.allow || (tc.allow && (req.BotID != tc.bot || req.Question != "Current human")) {
				t.Fatalf("review availability=%t role=%q input=%q; expected %v, %q", reviewer != nil, req.BotID, req.Question, tc.allow, tc.bot)
			}
		})
	}
}

func TestAdvisorACPBot(t *testing.T) {
	db := advisorTestDB(t, advisorFixture, `{"botChat":{"botId":"bot1"}}`, 0)
	h := &fakeACP{script: []string{"Version one."}}
	var review nodebridge.AdvisorReviewRequest
	b, fin := runACPTurn(t, h, func(r *Runner, b *fakeBridge, p map[string]any) {
		r.DB = db
		p["advisorInput"] = nodebridge.TurnAdvisorInput{Question: "Which version?"}
		b.review = func(_ context.Context, req nodebridge.AdvisorReviewRequest) (string, error) {
			review = req
			return "Advisor · Checker: Version two.", nil
		}
	})
	if fin.Error != nil || !review.ACP || review.BotID != "bot1" || review.Answer != "Version one." || len(h.prompts) != 1 {
		t.Fatalf("expected one ACP Bot prompt and one visible review: %+v %+v", fin.Error, review)
	}
	var saved string
	for _, row := range b.rows {
		if row.Op == nodebridge.RowStream {
			saved = string(row.Message)
		}
	}
	if !strings.Contains(saved, "Version one.") || !strings.Contains(saved, "Advisor · Checker: Version two.") {
		t.Fatalf("missing ACP finding: %s", saved)
	}
}

func TestAdvisorIndependentReadsAndSharedWrites(t *testing.T) {
	s := advisorToolSession{calls: make(map[string]int), used: make(map[[32]byte]struct{})}
	args := map[string]any{"path": "lockfile"}
	for _, name := range []string{"Read", "Glob", "Grep"} {
		if !s.reserve("a", name, args) || !s.reserve("b", name, args) {
			t.Fatalf("%s prevented independent verification", name)
		}
	}
	if !s.reserve("a", "Write", args) || s.reserve("b", "Write", args) {
		t.Fatal("identical write must be reserved exactly once")
	}
	if s.reserve("a", "Read", args) || !s.reserve("b", "Read", args) || s.reserve("b", "Read", args) {
		t.Fatal("read quota must be per reviewer")
	}
}

func TestAdvisorToolSessionScopeAndRevocation(t *testing.T) {
	view := &mcpclient.Snapshot{Servers: []mcpclient.ServerState{{Name: "srv", Initialized: true,
		Tools: []*jsonx.Object{mustObj(t, `{"name":"echo","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object","properties":{"text":{"type":"string"}}}}`)},
	}}}
	host := &fakeMCP{result: `{"content":[{"type":"text","text":"test tool result"}]}`, view: view}
	db := advisorTestDB(t, advisorFixture, `{}`, 0)
	b := newFakeBridge()
	r := &Runner{DB: db, MCP: func() MCPHost { return host }, Bridge: b}
	def := nodebridge.TurnTool{Name: "srv__echo", Type: "function",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"additionalProperties":false}`),
		MCP:         &nodebridge.TurnMCPTool{Server: "srv", Tool: "echo"}}
	p := &nodebridge.TurnPrepareResponse{ThreadID: "t1", TurnID: "a",
		AdvisorInput: &nodebridge.TurnAdvisorInput{Question: "Can you check this?"},
		Tools: []nodebridge.TurnTool{def}, InitialActiveTools: &[]string{"ToolSearch"},
		MCPDirect: &nodebridge.TurnMCPDirect{TimeoutMs: 5_000}}
	var approvals int
	policy := BuildHostToolPolicy(p, host, HostPolicyOptions{
		AllowUnknownForMain: true,
		Approve: func(name string, args map[string]any) bool {
			approvals++
			return name == "srv__echo" && args["text"] == "one"
		},
	})
	tr := &turn{r: r, p: p, ctx: t.Context(), policy: policy}
	req, reviewer, defs := tr.advisorRequest(&ai.UIMessage{Parts: []ai.UIMessagePart{{Type: "text", Text: "The answer."}}})
	if reviewer == nil || len(req.Tools) != 1 || req.Tools[0].Name != "srv__echo" {
		t.Fatalf("explicit grant should include permitted auto-mode tool: %+v", req.Tools)
	}
	call := func(session, thread, profile, args string) *httptest.ResponseRecorder {
		t.Helper()
		body, _ := json.Marshal(advisorToolCall{session, thread, profile, "srv__echo", json.RawMessage(args)})
		w := httptest.NewRecorder()
		r.ServeAdvisorTool(w, httptest.NewRequest(http.MethodPost, AdvisorToolPath, strings.NewReader(string(body))))
		return w
	}
	const profile = "2ed0100c-4273-4219-a755-d3c544b5c1ac"
	var token string
	b.review = func(_ context.Context, req nodebridge.AdvisorReviewRequest) (string, error) {
		token = req.ToolSession
		if token == "" {
			t.Fatal("missing review capability")
		}
		for _, attempt := range [][3]string{{"wrong", profile, `{}`}, {"t1", "other", `{}`}} {
			if w := call(token, attempt[0], attempt[1], attempt[2]); w.Code != http.StatusForbidden {
				t.Fatalf("out of scope: %d %s", w.Code, w.Body.String())
			}
		}
		if w := call(token, "t1", profile, `{"text":"one"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "test tool result") {
			t.Fatalf("scoped MCP call failed: %d %s", w.Code, w.Body.String())
		}
		if w := call(token, "t1", profile, `{"text": "one"}`); w.Code != http.StatusForbidden {
			t.Fatal("replayed call was accepted")
		}
		if w := call(token, "t1", profile, `{"ignored":42,"text":"one"}`); w.Code != http.StatusForbidden {
			t.Fatal("an ignored property bypassed replay protection")
		}
		if _, err := db().Exec(`UPDATE app_settings SET settings_data = '{}'`); err != nil {
			t.Fatal(err)
		}
		if w := call(token, "t1", profile, `{"text":"two"}`); w.Code != http.StatusForbidden {
			t.Fatal("revoked roster grant remained usable")
		}
		return "", nil
	}
	tr.runAdvisorReview(req, reviewer, defs)
	if w := call(token, "t1", profile, `{"text":"three"}`); w.Code != http.StatusForbidden {
		t.Fatal("finished review capability remained usable")
	}
	if approvals != 1 || len(host.calls) != 1 || len(tr.rearview) != 0 || len(b.tools) != 0 {
		t.Fatalf("call bypassed approval or escaped isolated review: approvals=%d calls=%v rearview=%v primary=%v", approvals, host.calls, tr.rearview, b.tools)
	}
}

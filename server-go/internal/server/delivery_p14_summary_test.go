package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/yetone/alma/server-go/internal/bots"
	"github.com/yetone/alma/server-go/internal/clusterserver"
	"github.com/yetone/alma/server-go/internal/deliveryauth"
)

func TestP14BotsAndRealSummaryEndToEnd(t *testing.T) {
	ctx := context.Background()

	// 1. Panel auth mock for real alma-center exchange.
	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/auth/whoami" {
			_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-1", "userId": "u-1"})
			return
		}
		http.NotFound(w, r)
	}))
	defer panelSrv.Close()

	// 2. Real shared alma-center instance backed by isolated SQLite.
	centerDB := openTestSQLite(t, filepath.Join(t.TempDir(), "center.db"))
	defer centerDB.Close()
	cSrv, err := clusterserver.New(ctx, centerDB, clusterserver.WithPanelAuthURL(panelSrv.URL))
	if err != nil {
		t.Fatal(err)
	}
	centerHTTP := httptest.NewServer(cSrv)
	defer centerHTTP.Close()

	exBody, _ := json.Marshal(map[string]any{"panelToken": "pt", "deviceId": "dev-1"})
	exResp, err := http.Post(centerHTTP.URL+"/v1/auth/exchange", "application/json", bytes.NewReader(exBody))
	if err != nil {
		t.Fatal(err)
	}
	var exDoc struct {
		SessionTok string `json:"sessionTok"`
	}
	_ = json.NewDecoder(exResp.Body).Decode(&exDoc)
	_ = exResp.Body.Close()

	postCenter := func(path string, body any) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, centerHTTP.URL+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+exDoc.SessionTok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("center %s failed (%d): %v", path, resp.StatusCode, out)
		}
		return out
	}

	// Seed group membership & two messages (one will be revoked before summary!).
	postCenter("/v1/invites", map[string]any{"groupId": "grp-1", "inviteeUserId": "u-2", "inviteeDeviceId": "dev-2"})
	postCenter("/v1/messages", map[string]any{"groupId": "grp-1", "clientMsgId": "m-1", "body": "Ship baseline metrics v1"})
	revMsg := postCenter("/v1/messages", map[string]any{"groupId": "grp-1", "clientMsgId": "m-2", "body": "SECRET_REVOKED_PAYLOAD"})
	postCenter("/v1/messages/revoke", map[string]any{"groupId": "grp-1", "seq": revMsg["seq"]})

	// 3. Loopback BYOK model mock with call counter & captured payload check.
	var modelCalls atomic.Int32
	var returnBadUsage atomic.Bool
	var mu sync.Mutex
	var lastModelBody string
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastModelBody = string(raw)
		mu.Unlock()
		if returnBadUsage.Load() {
			// Missing usageMicroUsd must freeze budget as unknown_hold!
			_ = json.NewEncoder(w).Encode(map[string]any{"summary": "Should not be posted"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"summary":       "Summary: Ship baseline metrics v1",
			"usageMicroUsd": 120,
		})
	}))
	defer modelSrv.Close()

	// 4. Isolated server DB + REAL production bots.Registry.
	dataDir := t.TempDir()
	db := openTestSQLite(t, filepath.Join(dataDir, "alma.db"))
	defer db.Close()
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS workspaces (id TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '');
		CREATE TABLE IF NOT EXISTS chat_threads (id TEXT PRIMARY KEY, title TEXT NOT NULL, metadata TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
	`); err != nil {
		t.Fatal(err)
	}
	reg := bots.NewRegistry(func() *sql.DB { return db }, dataDir)
	ownedBot, err := reg.CreateBot(ctx, bots.CreateBotInput{
		ID:      "bot-owned",
		Name:    "Owned Bot",
		Routing: map[string]any{"ownerUserId": "u-1", "projectId": "proj-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	otherBot, err := reg.CreateBot(ctx, bots.CreateBotInput{
		ID:      "bot-other",
		Name:    "Spoofed Routing Bot",
		Routing: map[string]any{"ownerUserId": "u-1", "projectId": "proj-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	wrongProjBot, err := reg.CreateBot(ctx, bots.CreateBotInput{
		ID:      "bot-proj2",
		Name:    "Other Project Bot",
		Routing: map[string]any{"ownerUserId": "u-1", "projectId": "proj-2"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Write trusted read-only host manifest (same path production startup uses — NO BindBotOwner call!).
	manifestPath := filepath.Join(t.TempDir(), "bot-bindings.json")
	manifestJSON, _ := json.Marshal(map[string]any{
		"bindings": []map[string]any{
			{
				"instanceId": "inst-1",
				"userId":     "u-1",
				"projectId":  "proj-1",
				"botId":      ownedBot.ID,
				"boundBy":    "host-owner",
			},
		},
	})
	if err := os.WriteFile(manifestPath, manifestJSON, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ALMA_P14_BOT_BINDINGS_FILE", manifestPath)

	// Start server with BYOK enabled via env (NO manual verifier stubbing).
	t.Setenv("ALMA_CENTER_URL", centerHTTP.URL)
	t.Setenv("ALMA_BYOK_ENABLED", "1")
	t.Setenv("ALMA_BYOK_PROVIDER", "byok_http")
	t.Setenv("ALMA_BYOK_MODEL_ENDPOINT", modelSrv.URL)
	t.Setenv("ALMA_BYOK_MODEL_API_KEY", "sk-synthetic-byok-secret")
	t.Setenv("ALMA_BYOK_MODEL_NAME", "synthetic-summary-1")
	t.Setenv("ALMA_BYOK_MAX_COST_MICRO_USD", "500")

	s := New(Config{PublicPort: 0, Routes: "delivery", DataDir: dataDir, DeliveryControlToken: testControlToken})
	s.db = db
	s.Delivery.SetBots(reg)
	s.Delivery.Start(ctx, db)

	// Verify BYOK secret was scrubbed from process env immediately so NO child process can inherit it.
	if got := os.Getenv("ALMA_BYOK_MODEL_API_KEY"); got != "" {
		t.Fatalf("expected ALMA_BYOK_MODEL_API_KEY to be scrubbed from process env, got non-empty value")
	}

	k := deliveryauth.ScopeKey{InstanceID: "inst-1", UserID: "u-1", ProjectID: "proj-1", DeviceID: "dev-1", MemberEpoch: 1}
	if _, err := s.Delivery.auth.RegisterScope(k, "g-sum", deliveryauth.ModeObserve, deliveryauth.LeavePause, false, false); err != nil {
		t.Fatal(err)
	}
	centerHdr := map[string]string{"X-Alma-Center-Token": exDoc.SessionTok}

	// A. GET /api/room-avatar/bots: missing center token rejected (401).
	if rec := doDeliveryReq(t, s, http.MethodGet, "/api/room-avatar/bots?instanceId=inst-1&userId=u-1&projectId=proj-1&deviceId=dev-1&groupId=grp-1&memberEpoch=1", testControlToken, "127.0.0.1:50000", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without X-Alma-Center-Token, got %d %s", rec.Code, rec.Body.String())
	}
	// B. GET /api/room-avatar/bots: returns ownedBot, excludes otherBot and wrongProjBot.
	botsRec := doDeliveryReq(t, s, http.MethodGet, "/api/room-avatar/bots?instanceId=inst-1&userId=u-1&projectId=proj-1&deviceId=dev-1&groupId=grp-1&memberEpoch=1", testControlToken, "127.0.0.1:50000", centerHdr, nil)
	if botsRec.Code != http.StatusOK {
		t.Fatalf("expected 200 listing bots, got %d %s", botsRec.Code, botsRec.Body.String())
	}
	botsJSON := botsRec.Body.String()
	if !strings.Contains(botsJSON, ownedBot.ID) || strings.Contains(botsJSON, otherBot.ID) || strings.Contains(botsJSON, wrongProjBot.ID) {
		t.Fatalf("unexpected bots list filtering: %s", botsJSON)
	}

	// C. POST /api/room-avatar/summary rejects caller-injected unknown fields (400).
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/summary", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": ownedBot.ID, "topicId": "t-1", "rootEventId": "ev-1",
		"centerToken": exDoc.SessionTok, "operationId": "op-bad-field",
		"apiKey": "attacker-key",
	}); rec.Code != http.StatusBadRequest || modelCalls.Load() != 0 {
		t.Fatalf("expected 400 rejecting unknown field apiKey, got %d calls=%d %s", rec.Code, modelCalls.Load(), rec.Body.String())
	}

	// D. Missing room policy rejects (403, 0 model calls).
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/summary", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": ownedBot.ID, "topicId": "t-1", "rootEventId": "ev-1",
		"centerToken": exDoc.SessionTok, "operationId": "op-no-pol",
	}); rec.Code != http.StatusForbidden || modelCalls.Load() != 0 {
		t.Fatalf("expected 403 without room policy, got %d calls=%d %s", rec.Code, modelCalls.Load(), rec.Body.String())
	}

	// Persist enabled room policy with hard daily/per-request caps.
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/policy", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "centerToken": exDoc.SessionTok,
		"allowMention": true, "dailyBudgetMicroUsd": 2000, "maxRequestMicroUsd": 400,
	}); rec.Code != http.StatusOK {
		t.Fatalf("policy save failed: %d %s", rec.Code, rec.Body.String())
	}

	// E. Unowned bot rejected (403, 0 model calls).
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/summary", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": otherBot.ID, "topicId": "t-1", "rootEventId": "ev-1",
		"centerToken": exDoc.SessionTok, "operationId": "op-other-bot",
	}); rec.Code != http.StatusForbidden || modelCalls.Load() != 0 {
		t.Fatalf("expected 403 for unowned bot, got %d calls=%d %s", rec.Code, modelCalls.Load(), rec.Body.String())
	}

	// F. Happy path: 1 model call, revoked message stripped, summary sent back to center, receipt returned.
	okRec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/summary", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": ownedBot.ID, "topicId": "t-1", "rootEventId": "ev-1",
		"centerToken": exDoc.SessionTok, "operationId": "op-ok-1",
	})
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 summary success, got %d %s", okRec.Code, okRec.Body.String())
	}
	var okDoc struct {
		Status        string `json:"status"`
		Summary       string `json:"summary"`
		Receipt       string `json:"receipt"`
		UsageMicroUsd int64  `json:"usageMicroUsd"`
	}
	_ = json.Unmarshal(okRec.Body.Bytes(), &okDoc)
	if okDoc.Status != "completed" || okDoc.Summary != "Summary: Ship baseline metrics v1" ||
		!strings.HasPrefix(okDoc.Receipt, "msg:inst-1:grp-1:") || okDoc.UsageMicroUsd != 120 {
		t.Fatalf("unexpected summary response: %+v", okDoc)
	}
	if modelCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 model call, got %d", modelCalls.Load())
	}
	mu.Lock()
	captured := lastModelBody
	mu.Unlock()
	if strings.Contains(captured, "SECRET_REVOKED_PAYLOAD") || !strings.Contains(captured, "Ship baseline metrics v1") {
		t.Fatalf("model payload leaked revoked body or missed valid message: %s", captured)
	}

	// G. Duplicate operationId MUST NOT double-call model or double-charge for authorized caller.
	dupRec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/summary", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": ownedBot.ID, "topicId": "t-1", "rootEventId": "ev-1",
		"centerToken": exDoc.SessionTok, "operationId": "op-ok-1",
	})
	if dupRec.Code != http.StatusOK || !strings.Contains(dupRec.Body.String(), `"duplicate":true`) || modelCalls.Load() != 1 {
		t.Fatalf("expected duplicate replay without extra model call, got %d calls=%d %s", dupRec.Code, modelCalls.Load(), dupRec.Body.String())
	}

	// G2. Different user replaying same operationId MUST be rejected BEFORE dedup replay (no leak of summary/receipt/usage).
	kEve := deliveryauth.ScopeKey{InstanceID: "inst-1", UserID: "u-eve", ProjectID: "proj-1", DeviceID: "dev-e", MemberEpoch: 1}
	eveRec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/summary", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": kEve, "groupId": "grp-1", "botId": ownedBot.ID, "topicId": "t-1", "rootEventId": "ev-1",
		"centerToken": exDoc.SessionTok, "operationId": "op-ok-1",
	})
	if eveRec.Code != http.StatusForbidden || strings.Contains(eveRec.Body.String(), "Ship baseline metrics v1") || strings.Contains(eveRec.Body.String(), okDoc.Receipt) {
		t.Fatalf("expected 403 blocking cross-subject replay of op-ok-1, got %d %s", eveRec.Code, eveRec.Body.String())
	}

	// G3. Source revoked -> same caller replaying op-ok-1 MUST be rejected (403, no cached summary leak).
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/sources/revoke", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"sourceRef": "msg:inst-1:grp-1:1",
	}); rec.Code != http.StatusOK {
		t.Fatalf("source revoke failed: %d %s", rec.Code, rec.Body.String())
	}
	revReplay := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/summary", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": ownedBot.ID, "topicId": "t-1", "rootEventId": "ev-1",
		"centerToken": exDoc.SessionTok, "operationId": "op-ok-1",
	})
	if revReplay.Code != http.StatusForbidden || strings.Contains(revReplay.Body.String(), "Ship baseline metrics v1") {
		t.Fatalf("expected 403 blocking revoked summary replay of op-ok-1, got %d %s", revReplay.Code, revReplay.Body.String())
	}

	// Verify summary message actually landed in center group history.
	catch := postCenter("/v1/messages/catchup", map[string]any{"groupId": "grp-1", "afterSeq": 0, "limit": 50})
	catchJSON, _ := json.Marshal(catch)
	if !strings.Contains(string(catchJSON), "Summary: Ship baseline metrics v1") {
		t.Fatalf("expected summary posted back to center group, got %s", string(catchJSON))
	}

	// H. Unsupported provider fails closed (503, no extra model call).
	s.Delivery.p14.mu.Lock()
	origCfg := *s.Delivery.p14.summaryModel
	s.Delivery.p14.summaryModel.Provider = "unsupported_subscription"
	s.Delivery.p14.mu.Unlock()
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/summary", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": ownedBot.ID, "topicId": "t-unsp", "rootEventId": "ev-unsp",
		"centerToken": exDoc.SessionTok, "operationId": "op-unsp",
	}); rec.Code != http.StatusServiceUnavailable || modelCalls.Load() != 1 {
		t.Fatalf("expected 503 for unsupported provider, got %d calls=%d %s", rec.Code, modelCalls.Load(), rec.Body.String())
	}
	s.Delivery.p14.mu.Lock()
	*s.Delivery.p14.summaryModel = origCfg
	s.Delivery.p14.mu.Unlock()

	// I. Missing usageMicroUsd freezes reservation as unknown_hold and blocks subsequent requests!
	postCenter("/v1/messages", map[string]any{"groupId": "grp-1", "clientMsgId": "m-3", "body": "Fresh message for unknown hold check"})
	returnBadUsage.Store(true)
	unkRec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/summary", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": ownedBot.ID, "topicId": "t-unk", "rootEventId": "ev-unk",
		"centerToken": exDoc.SessionTok, "operationId": "op-unk",
	})
	if unkRec.Code != http.StatusConflict || !strings.Contains(unkRec.Body.String(), `"status":"unknown_hold"`) || modelCalls.Load() != 2 {
		t.Fatalf("expected 409 unknown_hold on missing usageMicroUsd, got %d calls=%d %s", unkRec.Code, modelCalls.Load(), unkRec.Body.String())
	}
	returnBadUsage.Store(false)
	blockedRec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/summary", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": ownedBot.ID, "topicId": "t-after", "rootEventId": "ev-after",
		"centerToken": exDoc.SessionTok, "operationId": "op-after",
	})
	if blockedRec.Code != http.StatusConflict || !strings.Contains(blockedRec.Body.String(), `"status":"unknown_hold"`) || modelCalls.Load() != 2 {
		t.Fatalf("expected 409 unknown_hold freeze blocking next request with 0 model calls, got %d calls=%d %s", blockedRec.Code, modelCalls.Load(), blockedRec.Body.String())
	}

	// J. Remove binding from manifest & restart against SAME DB: old binding MUST stay revoked (never resurrect!).
	emptyManifest := filepath.Join(t.TempDir(), "bot-bindings-empty.json")
	if err := os.WriteFile(emptyManifest, []byte(`{"bindings":[]}`), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ALMA_P14_BOT_BINDINGS_FILE", emptyManifest)
	s2 := New(Config{PublicPort: 0, Routes: "delivery", DataDir: dataDir, DeliveryControlToken: testControlToken})
	s2.db = db
	s2.Delivery.SetBots(reg)
	s2.Delivery.Start(ctx, db)
	botsAfter := doDeliveryReq(t, s2, http.MethodGet, "/api/room-avatar/bots?instanceId=inst-1&userId=u-1&projectId=proj-1&deviceId=dev-1&groupId=grp-1&memberEpoch=1", testControlToken, "127.0.0.1:50000", centerHdr, nil)
	if botsAfter.Code != http.StatusOK || strings.Contains(botsAfter.Body.String(), ownedBot.ID) {
		t.Fatalf("expected removed bot binding to stay revoked after restart, got %d %s", botsAfter.Code, botsAfter.Body.String())
	}
	sumAfter := doDeliveryReq(t, s2, http.MethodPost, "/api/room-avatar/summary", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": ownedBot.ID, "topicId": "t-rev-bind", "rootEventId": "ev-rev-bind",
		"centerToken": exDoc.SessionTok, "operationId": "op-after-bind-revoke",
	})
	if sumAfter.Code != http.StatusForbidden || !strings.Contains(sumAfter.Body.String(), "binding_revoked") || modelCalls.Load() != 2 {
		t.Fatalf("expected 403 binding_revoked after removing from manifest & restart, got %d calls=%d %s", sumAfter.Code, modelCalls.Load(), sumAfter.Body.String())
	}
}

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/deliveryauth"
	"github.com/yetone/alma/server-go/internal/deliveryhost"
)

func TestDeliveryP12EventsRoomAndBotRoutesWithRealWorker(t *testing.T) {
	workerSrc := strings.TrimSpace(os.Getenv("ALMA_TEST_DELIVERY_BIN"))
	if workerSrc == "" {
		t.Skip("ALMA_TEST_DELIVERY_BIN not set")
	}

	sseDone := make(chan struct{})
	sseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/events" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Cookie") != "" {
			http.Error(w, "cookie forbidden", http.StatusBadRequest)
			return
		}
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "event: task.updated\nid: ev-1\ndata: {\"type\":\"task.updated\",\"taskId\":\"t-1\",\"cursor\":\"ev-1\",\"snapshotVersion\":5}\n\n")
		flusher.Flush()
		select {
		case <-r.Context().Done():
		case <-sseDone:
		}
	}))
	defer func() {
		close(sseDone)
		sseSrv.CloseClientConnections()
		sseSrv.Close()
	}()

	dataDir := t.TempDir()
	db := openTestSQLite(t, filepath.Join(dataDir, "alma.db"))
	s := New(Config{
		PublicPort:           0,
		Routes:               "delivery,native-power",
		DataDir:              dataDir,
		DeliveryControlToken: testControlToken,
	})
	s.db = db
	s.Delivery.host = deliveryhost.NewWithBinaryForTest(deliveryhost.Config{
		Enabled:          true,
		UserRef:          "u-p12",
		ProfileRef:       "p-p12",
		DataDir:          dataDir,
		LockDir:          filepath.Join(dataDir, "delivery-locks"),
		InitialGen:       1,
		HandshakeTimeout: 5 * time.Second,
		StopTimeout:      3 * time.Second,
	}, workerSrc)
	t.Cleanup(s.Delivery.Stop)
	s.Delivery.Start(context.Background(), db)

	if !s.Delivery.host.Ready() || !s.Delivery.reconciled {
		t.Fatalf("expected worker ready & reconciled, got ready=%v reconciled=%v", s.Delivery.host.Ready(), s.Delivery.reconciled)
	}

	kA := map[string]any{"instanceId": "inst-p12", "userId": "u-p12", "projectId": "proj-a", "deviceId": "dev-p12", "memberEpoch": 1}
	kB := map[string]any{"instanceId": "inst-p12", "userId": "u-p12", "projectId": "proj-b", "deviceId": "dev-p12", "memberEpoch": 1}

	for _, sc := range []map[string]any{
		{"key": kA, "grantRef": "g-a", "mode": "observe", "leavePolicy": "pause_on_leave"},
		{"key": kB, "grantRef": "g-b", "mode": "observe", "leavePolicy": "pause_on_leave"},
	} {
		rec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes", testControlToken, "127.0.0.1:50000", nil, sc)
		if rec.Code != http.StatusOK {
			t.Fatalf("register scope failed: %d %s", rec.Code, rec.Body.String())
		}
	}

	// 1. Reject MCP token, cookie, and non-loopback plain HTTP on SSE proxy.
	for _, bad := range []map[string]any{
		{"key": kA, "panelUrl": sseSrv.URL, "credentialKind": "mcp_token", "sessionToken": "tok-a"},
		{"key": kA, "panelUrl": sseSrv.URL, "credentialKind": "cookie", "sessionToken": "tok-a"},
		{"key": kA, "panelUrl": "http://panel.example.com", "credentialKind": "project_session", "sessionToken": "tok-a"},
	} {
		rec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/events/subscribe", testControlToken, "127.0.0.1:50000", nil, bad)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for bad SSE subscribe %+v, got %d %s", bad, rec.Code, rec.Body.String())
		}
	}

	// 2. Subscribe both projects via trusted loopback HTTPS/HTTP proxy.
	for _, k := range []map[string]any{kA, kB} {
		rec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/events/subscribe", testControlToken, "127.0.0.1:50000", nil, map[string]any{
			"key": k, "panelUrl": sseSrv.URL, "credentialKind": "project_session", "sessionToken": "tok-ok", "leaseSeconds": 300,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("SSE subscribe failed: %d %s", rec.Code, rec.Body.String())
		}
	}
	time.Sleep(100 * time.Millisecond)

	evStatus := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/events/status?instanceId=inst-p12&userId=u-p12&deviceId=dev-p12", testControlToken, "127.0.0.1:50000", nil, nil)
	if evStatus.Code != http.StatusOK || !strings.Contains(evStatus.Body.String(), `"proj-a"`) || !strings.Contains(evStatus.Body.String(), `"proj-b"`) || !strings.Contains(evStatus.Body.String(), `"ev-1"`) {
		t.Fatalf("unexpected SSE status: %d %s", evStatus.Code, evStatus.Body.String())
	}

	// 3. Main Bot priority, overview, and pause.
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/bot/priority", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": kA, "priority": 90,
	}); rec.Code != http.StatusOK {
		t.Fatalf("bot priority A failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/bot/priority", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": kA, "priority": 101,
	}); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for invalid priority 101, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/bot/pause", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": kB, "paused": true, "reason": "bot_pause",
	}); rec.Code != http.StatusOK {
		t.Fatalf("bot pause B failed: %d %s", rec.Code, rec.Body.String())
	}
	ov := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/bot/overview?instanceId=inst-p12&userId=u-p12&deviceId=dev-p12", testControlToken, "127.0.0.1:50000", nil, nil)
	if ov.Code != http.StatusOK || !strings.Contains(ov.Body.String(), `"priority":90`) || !strings.Contains(ov.Body.String(), `"paused":true`) {
		t.Fatalf("unexpected bot overview: %d %s", ov.Code, ov.Body.String())
	}

	// Revoke B -> must disappear from bot overview and SSE status, and priority must reject with 403.
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes/revoke", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": kB, "reason": "revoked_b",
	}); rec.Code != http.StatusOK {
		t.Fatalf("revoke B failed: %d %s", rec.Code, rec.Body.String())
	}
	ovAfter := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/bot/overview?instanceId=inst-p12&userId=u-p12&deviceId=dev-p12", testControlToken, "127.0.0.1:50000", nil, nil)
	if strings.Contains(ovAfter.Body.String(), `"proj-b"`) || !strings.Contains(ovAfter.Body.String(), `"proj-a"`) {
		t.Fatalf("revoked proj-b leaked or proj-a missing in bot overview: %s", ovAfter.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/bot/priority", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": kB, "priority": 80,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 setting priority on revoked scope, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. Authoritative same-cycle Done Room goal completion (ephemeral X-Alma-Delivery-Completion).
	s.Delivery.completionToken = "test-ephemeral-completion-token"
	compPath := "/api/delivery/rooms/room-1/goal/tasks/gt-1/project-completion"
	doComp := func(tok string, body map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, compPath, strings.NewReader(string(raw)))
		req.Host = "127.0.0.1:0"
		req.RemoteAddr = "127.0.0.1:50000"
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.Header.Set(DeliveryCompletionHeader, tok)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}
	// Reject global control token on completion route (secret separation).
	if rec := doDeliveryReq(t, s, http.MethodPost, compPath, testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": kA, "receipt": "rcpt_1", "goal": "goal-1", "owner": "bot-1", "version": "v1", "cycle": 2,
		"panelStatus": "Done", "taskId": "task-1", "executionId": "exec-1",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when global control token is used on completion route, got %d %s", rec.Code, rec.Body.String())
	}
	// Reject non-Done panelStatus.
	if rec := doComp(s.Delivery.completionToken, map[string]any{
		"key": kA, "receipt": "rcpt_1", "goal": "goal-1", "owner": "bot-1", "version": "v1", "cycle": 2,
		"panelStatus": "PRMerged", "taskId": "task-1", "executionId": "exec-1",
	}); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for non-Done panelStatus PRMerged, got %d %s", rec.Code, rec.Body.String())
	}
	// Without authoritative verifier: must NOT report success (503 pending_verify).
	if rec := doComp(s.Delivery.completionToken, map[string]any{
		"key": kA, "receipt": "rcpt_1", "goal": "goal-1", "owner": "bot-1", "version": "v1", "cycle": 2,
		"panelStatus": "Done", "taskId": "task-1", "executionId": "exec-1",
	}); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"status":"pending_verify"`) {
		t.Fatalf("expected 503 pending_verify without verifier, got %d %s", rec.Code, rec.Body.String())
	}
	// Attach authoritative verifier simulating real same-cycle Done verification & advancement.
	s.Delivery.roomCompletions.setVerifier(func(_ context.Context, req RoomCompletionRequest) error {
		if req.TaskID != "task-1" || req.Cycle != 2 || req.PanelStatus != "Done" {
			return fmt.Errorf("unexpected verifier request")
		}
		return nil
	})
	okRec := doComp(s.Delivery.completionToken, map[string]any{
		"key": kA, "receipt": "rcpt_1", "goal": "goal-1", "owner": "bot-1", "version": "v1", "cycle": 2,
		"panelStatus": "Done", "taskId": "task-1", "executionId": "exec-1",
	})
	if okRec.Code != http.StatusOK || !strings.Contains(okRec.Body.String(), `"status":"applied"`) {
		t.Fatalf("expected applied completion 200, got %d %s", okRec.Code, okRec.Body.String())
	}
	dupRec := doComp(s.Delivery.completionToken, map[string]any{
		"key": kA, "receipt": "rcpt_1", "goal": "goal-1", "owner": "bot-1", "version": "v1", "cycle": 2,
		"panelStatus": "Done", "taskId": "task-1", "executionId": "exec-1",
	})
	if dupRec.Code != http.StatusOK || !strings.Contains(dupRec.Body.String(), `"duplicate":true`) {
		t.Fatalf("expected replay Done completion duplicate=true, got %d %s", dupRec.Code, dupRec.Body.String())
	}
	confRec := doComp(s.Delivery.completionToken, map[string]any{
		"key": kA, "receipt": "rcpt_other", "goal": "goal-1", "owner": "bot-1", "version": "v1", "cycle": 2,
		"panelStatus": "Done", "taskId": "task-1", "executionId": "exec-1",
	})
	if confRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for conflicting receipt on same cycle, got %d %s", confRec.Code, confRec.Body.String())
	}
	// Verify revoked scope cannot record completion.
	if rec := doComp(s.Delivery.completionToken, map[string]any{
		"key": kB, "receipt": "rcpt_b", "goal": "goal-1", "owner": "bot-1", "version": "v1", "cycle": 3,
		"panelStatus": "Done", "taskId": "task-b", "executionId": "exec-b",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for revoked scope completion, got %d %s", rec.Code, rec.Body.String())
	}
	// Sanity-check unused import stays meaningful.
	var parsed struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &parsed); err != nil || !parsed.OK {
		t.Fatalf("bad completion response JSON: %v %s", err, okRec.Body.String())
	}
	if _, err := deliveryauth.OpenController(filepath.Join(dataDir, "delivery-auth.json"), nil); err != nil {
		t.Fatalf("reopen persisted delivery-auth.json failed: %v", err)
	}
}

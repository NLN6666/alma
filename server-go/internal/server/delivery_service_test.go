package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/deliveryauth"
	"github.com/yetone/alma/server-go/internal/deliveryhost"
	"github.com/yetone/alma/server-go/internal/nodebridge"
	"github.com/yetone/alma/server-go/internal/store"
)

const testControlToken = "test-native-control-token-isolated"

func openTestSQLite(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func doDeliveryReq(t *testing.T, h http.Handler, method, path, token, remoteAddr string, headers map[string]string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "http://127.0.0.1"+path, &buf)
	req.Host = "127.0.0.1"
	req.RemoteAddr = remoteAddr
	if token != "" {
		req.Header.Set(DeliveryControlHeader, token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestDeliveryProductionWiringAuthPowerAndPersistence(t *testing.T) {
	t.Setenv("ALMA_DELIVERY_HOST", "")
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "chat_threads.db")
	db := openTestSQLite(t, dbPath)

	s := New(Config{
		PublicPort:           0,
		Routes:               "delivery,native-power",
		DataDir:              dataDir,
		DeliveryControlToken: testControlToken,
	})
	s.db = db
	if err := s.Delivery.init(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Delivery.Stop)

	// 1. Strict auth separation: missing token, wrong token, Node's internal
	//    s.Secret, non-loopback, browser Origin, and Cookie are ALL rejected.
	if rec := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status", "", "127.0.0.1:50000", nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("missing token: got %d, want 403", rec.Code)
	}
	if rec := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status", "wrong-token", "127.0.0.1:50000", nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("wrong token: got %d, want 403", rec.Code)
	}
	if rec := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status", "", "127.0.0.1:50000", map[string]string{nodebridge.SecretHeader: s.Secret}, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("Node bridge secret must NOT unlock delivery control: got %d, want 403", rec.Code)
	}
	if rec := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status", testControlToken, "198.51.100.1:50000", nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback: got %d, want 403", rec.Code)
	}
	if rec := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status", testControlToken, "127.0.0.1:50000", map[string]string{"Origin": "https://evil.example"}, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("browser Origin: got %d, want 403", rec.Code)
	}
	if rec := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status", testControlToken, "127.0.0.1:50000", map[string]string{"Cookie": "session=abc"}, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("Cookie header: got %d, want 403", rec.Code)
	}

	// Missing control token fails closed with 503.
	sNoTok := New(Config{PublicPort: 0, Routes: "delivery", DataDir: t.TempDir()})
	if err := sNoTok.Delivery.init(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if rec := doDeliveryReq(t, sNoTok, http.MethodGet, "/api/delivery/status", "anything", "127.0.0.1:50000", nil, nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured token must fail closed 503, got %d", rec.Code)
	}

	// 2. Default-off host status via dedicated native-control token.
	rec := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status", testControlToken, "127.0.0.1:50000", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Missing identity rejected.
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key":      map[string]any{"instanceId": "inst-1"},
		"grantRef": "g-bad",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing identity must return 400, got %d", rec.Code)
	}

	// 4. Forged lock_screen, power_event, approve_outbound, reject_outbound, away_mark_read, register_grant, set_mode rejected.
	for _, action := range []string{"lock_screen", "power_event", "approve_outbound", "reject_outbound", "away_mark_read", "register_grant", "set_mode"} {
		if rec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
			"command": map[string]any{
				"v": 1, "kind": "command", "commandId": "forge-" + action, "scopeRef": "global",
				"expectedGeneration": 1, "expectedGrantVersion": 0, "action": action,
			},
		}); rec.Code != http.StatusForbidden {
			t.Fatalf("forged action %s must return 403, got %d", action, rec.Code)
		}
	}

	// 5. NativePower events flow through real s.NativePower.Observe into deliveryhost.
	s.NativePower.Observe("lock-screen")
	if !s.Delivery.host.Locked() {
		t.Fatal("lock-screen did not lock deliveryhost")
	}
	s.NativePower.Observe("unlock-screen")
	if s.Delivery.host.Locked() {
		t.Fatal("unlock-screen did not unlock deliveryhost")
	}
	genBefore := s.Delivery.host.Generation()
	s.NativePower.Observe("suspend")
	if !s.Delivery.host.Suspended() || s.Delivery.host.Generation() != genBefore+1 {
		t.Fatal("suspend did not freeze deliveryhost and bump generation")
	}
	s.NativePower.Observe("resume")

	// 6. First-time non-observe mode without confirmSummary is rejected.
	scopeKeyNew := map[string]any{
		"instanceId": "inst-new", "userId": "user-new", "projectId": "proj-new", "deviceId": "dev-new", "memberEpoch": 1,
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKeyNew, "grantRef": "grant-new", "mode": "Assisted", "userConfirmed": false,
	}); rec.Code != http.StatusConflict {
		t.Fatalf("first-time Assisted without confirm must return 409, got %d %s", rec.Code, rec.Body.String())
	}

	// Scope registration defaults to observe/pause and requires confirmSummary for upgrade.
	scopeKey := map[string]any{
		"instanceId": "inst-1", "userId": "user-1", "projectId": "proj-1", "deviceId": "dev-1", "memberEpoch": 1,
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey, "grantRef": "grant-1",
	}); rec.Code != http.StatusOK {
		t.Fatalf("register scope: %d %s", rec.Code, rec.Body.String())
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey, "grantRef": "grant-1", "mode": "Assisted", "userConfirmed": true,
	}); rec.Code != http.StatusConflict {
		t.Fatalf("upgrade without confirmSummary must return 409, got %d", rec.Code)
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey, "grantRef": "grant-1", "mode": "Assisted", "leavePolicy": "AcceptNewTasks",
		"userConfirmed": true, "confirmSummary": "confirm:assist",
	}); rec.Code != http.StatusOK {
		t.Fatalf("confirmed upgrade failed: %d %s", rec.Code, rec.Body.String())
	}

	// MCP token cannot get SSE stream mode.
	rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes/session", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey,
		"session": map[string]any{
			"sessionRef": "mcp-1", "kind": "mcp_token_only", "allowSse": true, "allowRead": true,
			"expiresAt": time.Now().Add(time.Hour).Format(time.RFC3339),
		},
	})
	var bindOut struct {
		Generation int64  `json:"generation"`
		StreamMode string `json:"streamMode"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &bindOut)
	if bindOut.StreamMode != "degraded_polling" {
		t.Fatalf("MCP token must degrade to polling, got %s", bindOut.StreamMode)
	}

	// Disabled service returns 503 with zero side effects.
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey,
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "cmd-1", "scopeRef": "global",
			"expectedGeneration": bindOut.Generation, "expectedGrantVersion": 2, "action": "status",
		},
	}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled worker command must return 503, got %d %s", rec.Code, rec.Body.String())
	}

	// Offline revoke persists.
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes/revoke", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey, "reason": "offline_revoke_test",
	}); rec.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body.String())
	}

	// GET /api/delivery/status requires full scope identity (bare userId hides scopes);
	// full match returns only that scope and redacts grantRef when revoked.
	rec = doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status", testControlToken, "127.0.0.1:50000", nil, nil)
	if strings.Contains(rec.Body.String(), `"proj-1"`) {
		t.Fatalf("status without identity must not leak scopes: %s", rec.Body.String())
	}
	rec = doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status?userId=user-1", testControlToken, "127.0.0.1:50000", nil, nil)
	if strings.Contains(rec.Body.String(), `"proj-1"`) {
		t.Fatalf("status with bare userId must not leak scopes: %s", rec.Body.String())
	}
	rec = doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status?instanceId=inst-1&userId=user-1&projectId=proj-1&deviceId=dev-1", testControlToken, "127.0.0.1:50000", nil, nil)
	if !strings.Contains(rec.Body.String(), `"proj-1"`) || strings.Contains(rec.Body.String(), `"grant-1"`) {
		t.Fatalf("revoked scope status should show proj-1 and redact grantRef: %s", rec.Body.String())
	}

	// Cluster + RoomAvatar persistence across fresh reopen + candidate pre-approval stripping.
	falseVal := false
	_ = doDeliveryReq(t, s, http.MethodPost, "/api/cluster/health", testControlToken, "127.0.0.1:50000", nil, map[string]any{"localOnly": &falseVal, "health": "online"})
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/cluster/bindings", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"op": "bind", "binding": map[string]any{"AlmaUserID": "a1", "PanelInstance": "p1", "PanelUserID": "u1", "PanelUsername": "alice"},
	}); rec.Code != http.StatusOK {
		t.Fatalf("cluster bind failed: %d %s", rec.Code, rec.Body.String())
	}
	// Register candidate with pre-approved flags: server MUST strip them AND promote is default-closed (503).
	_ = doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/candidates", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"op": "register", "candidate": map[string]any{"CandidateID": "c-forge", "SourceRefs": []string{"msg:g1:2"}, "IndependentlyPassed": true, "ProjectApproved": true, "UserApproved": true},
	})
	_ = doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/candidates", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"op": "register", "candidate": map[string]any{"CandidateID": "c-other-grp", "SourceRefs": []string{"msg:g2:2"}},
	})
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/candidates", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"op": "promote", "candidate": map[string]any{"CandidateID": "c-forge"},
	}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("promote must be default-closed 503, got %d %s", rec.Code, rec.Body.String())
	}
	// P14 route aliases: /policy is now SQLite-backed and rejects missing identity (400), /wake-check enforces group/owner/epoch, /memory promote is default-closed 503.
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/policy", testControlToken, "127.0.0.1:50000", nil, map[string]any{}); rec.Code != http.StatusBadRequest {
		t.Fatalf("/api/room-avatar/policy without identity must return 400, got %d %s", rec.Code, rec.Body.String())
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/wake-check", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"binding": map[string]any{}, "expectedEpoch": 0,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("/api/room-avatar/wake-check without group/owner/epoch must return 403, got %d %s", rec.Code, rec.Body.String())
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/memory", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"op": "promote", "candidate": map[string]any{"CandidateID": "c-forge"},
	}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/api/room-avatar/memory promote must be default-closed 503, got %d %s", rec.Code, rec.Body.String())
	}
	// Formal draft confirm is default-closed (503).
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/drafts/confirm", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"draftId": "d1", "expectedVersion": 1, "idempotencyKey": "k1", "formalTaskId": "fake-task",
	}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("draft confirm must be default-closed 503, got %d %s", rec.Code, rec.Body.String())
	}
	// check-wake without groupId/ownerUserId/expectedEpoch must be rejected (403).
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/check-wake", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"binding": map[string]any{}, "expectedEpoch": 0,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("check-wake without group/owner/epoch must return 403, got %d %s", rec.Code, rec.Body.String())
	}
	// Cluster append without memberEpoch must be rejected (403).
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/cluster/messages", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"op": "append", "GroupID": "g1", "SenderUserID": "u1", "SenderDeviceID": "d1", "ClientMessageID": "cm1", "Body": "hi",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("append without memberEpoch must return 403, got %d %s", rec.Code, rec.Body.String())
	}
	// Cluster recall uses group-scoped msg:<groupID>:<seq> so g2:2 is NOT affected.
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/cluster/messages", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"op": "recall", "GroupID": "g1", "Seq": 2,
	}); rec.Code != http.StatusOK {
		t.Fatalf("cluster recall failed: %d %s", rec.Code, rec.Body.String())
	}
	if !s.Delivery.avatar.IsBlocked("c-forge") {
		t.Fatal("cluster recall did not propagate invalidation to roomavatar candidate")
	}
	if s.Delivery.avatar.IsBlocked("c-other-grp") {
		t.Fatal("cluster recall collided across groups (g1:2 invalidated g2:2)")
	}
	_ = doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/candidates", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"op": "register", "candidate": map[string]any{"CandidateID": "c1", "SourceRefs": []string{"msg:1"}, "IndependentlyPassed": true, "ProjectApproved": true, "UserApproved": true, "DerivedIDs": []string{"skill:1"}},
	})
	_ = doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/revoke-source", testControlToken, "127.0.0.1:50000", nil, map[string]any{"sourceRef": "msg:1"})

	d2 := newDeliveryService(dataDir, testControlToken)
	if err := d2.init(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if sc := d2.auth.ListScopes(); len(sc) != 1 || !sc[0].Revoked || !sc[0].RemotePending {
		t.Fatalf("revoked scope did not persist: %+v", sc)
	}
	if d2.cluster.Status()["bindingCount"] != 1 || !d2.avatar.IsBlocked("c1") || !d2.avatar.IsBlocked("skill:1") {
		t.Fatal("SQLite state did not persist across reopen")
	}
}

// TestDeliveryServerRoutesWithRealCompiledWorker drives a freshly compiled
// alma-delivery.exe STRICTLY through server.New HTTP routes (not calling Host
// directly) to verify zero split-brain across status/register_grant/authorize/revoke.
func TestDeliveryServerRoutesWithRealCompiledWorker(t *testing.T) {
	bin := strings.TrimSpace(os.Getenv("ALMA_TEST_DELIVERY_BIN"))
	if bin == "" {
		t.Skip("ALMA_TEST_DELIVERY_BIN not set")
	}
	dataDir := t.TempDir()
	db := openTestSQLite(t, filepath.Join(dataDir, "chat_threads.db"))
	// Copy worker into a temp dir only to verify clean execution from isolated path.
	workerCopy := filepath.Join(dataDir, "alma-delivery-test.exe")
	inFile, err := os.Open(bin)
	if err != nil {
		t.Fatal(err)
	}
	outFile, err := os.Create(workerCopy)
	if err != nil {
		_ = inFile.Close()
		t.Fatal(err)
	}
	_, err = io.Copy(outFile, inFile)
	_ = inFile.Close()
	_ = outFile.Close()
	if err != nil {
		t.Fatal(err)
	}

	s := New(Config{
		PublicPort:           0,
		Routes:               "delivery,native-power",
		DataDir:              dataDir,
		DeliveryControlToken: testControlToken,
	})
	s.db = db
	s.Delivery.host = deliveryhost.New(deliveryhost.Config{
		Enabled:          true,
		UserRef:          "u-route-test",
		ProfileRef:       "p-route-test",
		DataDir:          dataDir,
		LockDir:          filepath.Join(dataDir, "delivery-locks"),
		InitialGen:       1,
		HandshakeTimeout: 5 * time.Second,
		StopTimeout:      3 * time.Second,
	})
	// Use server's own Start path by pointing env? Override unexported test binary via helper.
	if err := s.Delivery.init(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Delivery.Stop)
	// Start the real worker via DeliveryService using the copied binary.
	t.Setenv("ALMA_DELIVERY_HOST", "1")
	s.Delivery.host = deliveryhost.NewWithBinaryForTest(deliveryhost.Config{
		Enabled:          true,
		UserRef:          "u-route-test",
		ProfileRef:       "p-route-test",
		DataDir:          dataDir,
		LockDir:          filepath.Join(dataDir, "delivery-locks"),
		InitialGen:       1,
		HandshakeTimeout: 5 * time.Second,
		StopTimeout:      3 * time.Second,
	}, workerCopy)
	s.Delivery.Start(context.Background(), db)

	// 1. status via HTTP route confirms real worker is ready.
	rec := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status", testControlToken, "127.0.0.1:50000", nil, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ready":true`) {
		t.Fatalf("expected worker ready via HTTP status, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. Register scope via HTTP route -> MUST sync register_grant into real worker (zero split-brain).
	scopeKey := map[string]any{
		"instanceId": "inst-r", "userId": "u-route-test", "projectId": "proj-r", "deviceId": "dev-r", "memberEpoch": 1,
	}
	rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey, "grantRef": "grant-r", "mode": "Observe", "leavePolicy": "PauseOnLeave",
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"workerSynced":true`) {
		t.Fatalf("expected workerSynced=true on register scope, got %d %s", rec.Code, rec.Body.String())
	}

	// 2b. Register a second project for u-route-test and a project for a different account.
	scopeKey2 := map[string]any{
		"instanceId": "inst-r", "userId": "u-route-test", "projectId": "proj-r2", "deviceId": "dev-r", "memberEpoch": 1,
	}
	scopeKeyOther := map[string]any{
		"instanceId": "inst-r", "userId": "u-other", "projectId": "proj-other", "deviceId": "dev-other", "memberEpoch": 1,
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey2, "grantRef": "grant-r2", "mode": "Observe", "leavePolicy": "PauseOnLeave",
	}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"workerSynced":true`) {
		t.Fatalf("register proj-r2 failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKeyOther, "grantRef": "grant-other", "mode": "Observe", "leavePolicy": "PauseOnLeave",
	}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"workerSynced":true`) {
		t.Fatalf("register proj-other failed: %d %s", rec.Code, rec.Body.String())
	}

	// Read-only summary with (instanceId, userId, deviceId) and empty projectId matches Charlie's deliveryFetchWithClient.
	rec = doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status?instanceId=inst-r&userId=u-route-test&deviceId=dev-r", testControlToken, "127.0.0.1:50000", nil, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"proj-r"`) || !strings.Contains(rec.Body.String(), `"proj-r2"`) || strings.Contains(rec.Body.String(), `"proj-other"`) {
		t.Fatalf("summary status must include proj-r & proj-r2 only, got %d %s", rec.Code, rec.Body.String())
	}

	// Read-only command status intersects caller allowedProjects against authoritative scopes (never leaks proj-other or unrequested proj-r2).
	summaryKey := map[string]any{"instanceId": "inst-r", "userId": "u-route-test", "deviceId": "dev-r"}
	rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": summaryKey,
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "rt-status-intersect", "scopeRef": "global",
			"expectedGeneration": 1, "expectedGrantVersion": 0, "action": "status",
			"payload": map[string]any{"panel": "inst-r", "user": "u-route-test", "allowedProjects": []string{"proj-r", "proj-other"}},
		},
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"proj-r"`) || strings.Contains(rec.Body.String(), `"proj-other"`) || strings.Contains(rec.Body.String(), `"proj-r2"`) {
		t.Fatalf("intersected status leaked unauthorized project: %d %s", rec.Code, rec.Body.String())
	}

	// Explicit empty allowedProjects: [] MUST return zero scopes (never expanded to all scopes).
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": summaryKey,
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "rt-status-empty-allow", "scopeRef": "global",
			"expectedGeneration": 1, "expectedGrantVersion": 0, "action": "status",
			"payload": map[string]any{"panel": "inst-r", "user": "u-route-test", "allowedProjects": []string{}},
		},
	}); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"proj-r"`) || strings.Contains(rec.Body.String(), `"proj-r2"`) {
		t.Fatalf("explicit empty allowedProjects must return zero scopes: %d %s", rec.Code, rec.Body.String())
	}

	// Register single-task scope via taskId + panelGrantVersion.
	scopeKeyTask := map[string]any{
		"instanceId": "inst-r", "userId": "u-route-test", "projectId": "proj-task", "deviceId": "dev-r", "memberEpoch": 1,
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKeyTask, "taskId": "task-only-a", "panelGrantVersion": 7, "grantRef": "grant-t", "mode": "Observe", "leavePolicy": "PauseOnLeave",
	}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"taskId":"task-only-a"`) || !strings.Contains(rec.Body.String(), `"panelGrantVersion":7`) {
		t.Fatalf("single-task register with taskId/panelGrantVersion failed: %d %s", rec.Code, rec.Body.String())
	}

	// Unknown identity on read-only status must fail with 403.
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": map[string]any{"instanceId": "inst-r", "userId": "u-nobody", "deviceId": "dev-r"},
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "rt-status-nobody", "scopeRef": "global",
			"expectedGeneration": 1, "expectedGrantVersion": 0, "action": "status",
		},
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("unknown identity status must return 403, got %d %s", rec.Code, rec.Body.String())
	}

	// Mutating operation (pause) MUST still reject empty projectId (400).
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes/pause", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": summaryKey, "paused": true, "reason": "missing_proj",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("pause with empty projectId must return 400, got %d %s", rec.Code, rec.Body.String())
	}

	// 3. Query real worker status through HTTP /api/delivery/command -> confirms worker has the scope!
	rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey,
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "rt-status-1", "scopeRef": "global",
			"expectedGeneration": 1, "expectedGrantVersion": 0, "action": "status", "payload": map[string]any{"user": "u-route-test"},
		},
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"inst-r|u-route-test|proj-r"`) {
		t.Fatalf("worker missing registered scope (split-brain!): %d %s", rec.Code, rec.Body.String())
	}

	// 4. Charlie-shaped client payloads: away_recap requires verified key (empty key -> 403).
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": map[string]any{},
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "rt-recap-empty", "scopeRef": "global",
			"expectedGeneration": 1, "expectedGrantVersion": 0, "action": "away_recap",
		},
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("away_recap without verified key must return 403, got %d %s", rec.Code, rec.Body.String())
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey,
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "rt-recap-1", "scopeRef": "global",
			"expectedGeneration": 1, "expectedGrantVersion": 0, "action": "away_recap",
			"payload": map[string]any{"user": "u-route-test", "allowedProjects": []string{"proj-r"}, "offline": true},
		},
	}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"confirmed"`) {
		t.Fatalf("away_recap failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes/foreground", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey, "windowRef": "win-1", "active": false, "leaseSeconds": 45, "reason": "switch_chat",
	}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"workerSynced":true`) {
		t.Fatalf("foreground update must sync to worker: %d %s", rec.Code, rec.Body.String())
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes/recap-read", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": summaryKey,
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "rt-recap-read-1", "scopeRef": "global",
			"expectedGeneration": 1, "expectedGrantVersion": 0, "action": "away_mark_read",
			"payload": map[string]any{"panel": "inst-r", "user": "u-route-test", "allowedProjects": []string{"proj-r"}},
		},
	}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"confirmed"`) {
		t.Fatalf("recap-read failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes/approval", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey,
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "rt-approve-bad", "scopeRef": "inst-r|u-route-test|proj-r",
			"expectedGeneration": 1, "expectedGrantVersion": 1, "action": "approve_outbound",
			"payload": map[string]any{"approvalId": "", "expectedFingerprint": ""},
		},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("approval without approvalId/fingerprint must return 400, got %d %s", rec.Code, rec.Body.String())
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes/pause", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey, "paused": true, "reason": "ui_pause_test",
	}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"workerSynced":true`) {
		t.Fatalf("pause sync failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey,
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "rt-reverify-mismatch", "scopeRef": "other|user|proj",
			"expectedGeneration": 1, "expectedGrantVersion": 0, "action": "reverify",
		},
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("mismatched scopeRef must return 403, got %d %s", rec.Code, rec.Body.String())
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey,
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "rt-reverify-1", "scopeRef": "inst-r|u-route-test|proj-r",
			"expectedGeneration": 1, "expectedGrantVersion": 0, "action": "reverify",
			"payload": map[string]any{"taskId": "t1", "reason": "sync.batch"},
		},
	}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"accepted"`) {
		t.Fatalf("reverify failed: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Revoke via HTTP route -> MUST revoke BOTH deliveryauth AND real worker!
	rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes/revoke", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey, "reason": "route_revoke_test",
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"workerRevoked":true`) {
		t.Fatalf("expected workerRevoked=true, got %d %s", rec.Code, rec.Body.String())
	}

	// 6. After revoke, authorize AND command execution are BOTH denied (403).
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes/authorize", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey, "expectedGeneration": 2, "action": "local_write", "taskId": "t1",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("authorize after revoke must return 403, got %d %s", rec.Code, rec.Body.String())
	}
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": scopeKey,
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "rt-after-rev", "scopeRef": "inst-r|u-route-test|proj-r",
			"expectedGeneration": 1, "expectedGrantVersion": 1, "action": "event_hint",
		},
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("event_hint after revoke must return 403, got %d %s", rec.Code, rec.Body.String())
	}
}

// TestDeliveryColdStartReconcileAndFailClosed proves that a cold boot through
// the real DeliveryService.Start path sends v1 reconcile_done after syncing
// persisted scopes (active/paused/revoked) so the worker scheduler actually
// starts with zero UI/foreground/resume/reverify/event_hint triggers, while
// blocking external reconcile_done and staying stopped when disabled.
func TestDeliveryColdStartReconcileAndFailClosed(t *testing.T) {
	bin := strings.TrimSpace(os.Getenv("ALMA_TEST_DELIVERY_BIN"))
	if bin == "" {
		t.Skip("ALMA_TEST_DELIVERY_BIN not set")
	}

	// 1. Disabled host does not start or mark reconciled.
	t.Setenv("ALMA_DELIVERY_HOST", "")
	disDir := t.TempDir()
	disDB := openTestSQLite(t, filepath.Join(disDir, "chat_threads.db"))
	sDis := New(Config{PublicPort: 0, Routes: "delivery", DataDir: disDir, DeliveryControlToken: testControlToken})
	sDis.db = disDB
	sDis.Delivery.Start(context.Background(), disDB)
	t.Cleanup(sDis.Delivery.Stop)
	if sDis.Delivery.host.Ready() || sDis.Delivery.reconciled {
		t.Fatal("disabled host must remain stopped and unreconciled")
	}

	// 2. Enabled cold boot with persisted active, paused, and revoked scopes.
	dataDir := t.TempDir()
	db := openTestSQLite(t, filepath.Join(dataDir, "chat_threads.db"))
	workerCopy := filepath.Join(dataDir, "alma-delivery-cold.exe")
	inFile, err := os.Open(bin)
	if err != nil {
		t.Fatal(err)
	}
	outFile, err := os.Create(workerCopy)
	if err != nil {
		_ = inFile.Close()
		t.Fatal(err)
	}
	_, err = io.Copy(outFile, inFile)
	_ = inFile.Close()
	_ = outFile.Close()
	if err != nil {
		t.Fatal(err)
	}

	ctrl, err := deliveryauth.OpenController(filepath.Join(dataDir, "delivery-auth.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	kActive := deliveryauth.ScopeKey{InstanceID: "inst-c", UserID: "u-cold", ProjectID: "p-active", DeviceID: "dev-c", MemberEpoch: 1}
	kPaused := deliveryauth.ScopeKey{InstanceID: "inst-c", UserID: "u-cold", ProjectID: "p-paused", DeviceID: "dev-c", MemberEpoch: 1}
	kRevoked := deliveryauth.ScopeKey{InstanceID: "inst-c", UserID: "u-cold", ProjectID: "p-revoked", DeviceID: "dev-c", MemberEpoch: 1}
	if _, err := ctrl.RegisterScope(kActive, "g-active", deliveryauth.ModeObserve, deliveryauth.LeavePause, false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.RegisterScope(kPaused, "g-paused", deliveryauth.ModeObserve, deliveryauth.LeavePause, false, false); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.SetPaused(kPaused, true); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.RegisterScope(kRevoked, "g-revoked", deliveryauth.ModeObserve, deliveryauth.LeavePause, false, false); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.RevokeLocal(kRevoked, "cold_boot_revoked"); err != nil {
		t.Fatal(err)
	}

	s := New(Config{
		PublicPort:           0,
		Routes:               "delivery,native-power",
		DataDir:              dataDir,
		DeliveryControlToken: testControlToken,
	})
	s.db = db
	s.Delivery.host = deliveryhost.NewWithBinaryForTest(deliveryhost.Config{
		Enabled:          true,
		UserRef:          "u-cold",
		ProfileRef:       "p-cold",
		DataDir:          dataDir,
		LockDir:          filepath.Join(dataDir, "delivery-locks"),
		InitialGen:       3,
		HandshakeTimeout: 5 * time.Second,
		StopTimeout:      3 * time.Second,
	}, workerCopy)
	t.Cleanup(s.Delivery.Stop)

	// Cold start: ZERO foreground_changed, resume, reverify, or event_hint calls!
	s.Delivery.Start(context.Background(), db)
	if !s.Delivery.host.Ready() || !s.Delivery.reconciled {
		t.Fatalf("expected cold boot reconciled & ready, got ready=%v reconciled=%v", s.Delivery.host.Ready(), s.Delivery.reconciled)
	}

	// HTTP /api/delivery/status must report reconciled=true.
	rec := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status?instanceId=inst-c&userId=u-cold&deviceId=dev-c", testControlToken, "127.0.0.1:50000", nil, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"reconciled":true`) {
		t.Fatalf("expected reconciled=true in status, got %d %s", rec.Code, rec.Body.String())
	}

	// Worker snapshot MUST show running=true AND preserve paused & revoked scopes!
	rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": map[string]any{"instanceId": "inst-c", "userId": "u-cold", "deviceId": "dev-c"},
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "cold-status-check", "scopeRef": "global",
			"expectedGeneration": 3, "expectedGrantVersion": 0, "action": "status",
			"payload": map[string]any{"panel": "inst-c", "user": "u-cold", "allowedProjects": []string{"p-active", "p-paused"}},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("cold status check failed: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"running":true`) {
		t.Fatalf("worker scheduler did NOT start on cold boot without triggers: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"authState":"paused"`) {
		t.Fatalf("paused scope was not reconciled as paused: %s", rec.Body.String())
	}

	// External caller MUST NOT be able to invoke reconcile_done directly.
	if rec = doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": map[string]any{"instanceId": "inst-c", "userId": "u-cold", "deviceId": "dev-c"},
		"command": map[string]any{
			"v": 1, "kind": "command", "commandId": "ext-reconcile-done", "scopeRef": "global",
			"expectedGeneration": 3, "expectedGrantVersion": 0, "action": "reconcile_done",
		},
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("external reconcile_done must return 403, got %d %s", rec.Code, rec.Body.String())
	}

	// Confirm revoked scope in real worker directly via host check has authState=revoked.
	revRes, err := s.Delivery.host.Send(context.Background(), deliveryhost.Command{
		V: 1, Kind: deliveryhost.KindCommand, CommandID: "cold-rev-verify",
		ScopeRef: "global", ExpectedGeneration: 3, ExpectedGrantVersion: 0,
		Action: "status", Payload: json.RawMessage(`{"user":"u-cold"}`),
	})
	if err != nil || !strings.Contains(string(revRes.Data), `"p-revoked"`) || !strings.Contains(string(revRes.Data), `"authState":"revoked"`) {
		t.Fatalf("revoked scope not reconciled as revoked in worker: err=%v data=%s", err, string(revRes.Data))
	}

	// Explicit Stop must clear both host.ready and host.reconciled.
	s.Delivery.Stop()
	stopRec := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status?instanceId=inst-c&userId=u-cold&deviceId=dev-c", testControlToken, "127.0.0.1:50000", nil, nil)
	if stopRec.Code != http.StatusOK {
		t.Fatalf("status after Stop failed: %d %s", stopRec.Code, stopRec.Body.String())
	}
	if !strings.Contains(stopRec.Body.String(), `"ready":false`) || !strings.Contains(stopRec.Body.String(), `"reconciled":false`) {
		t.Fatalf("expected ready=false and reconciled=false after Stop, got %s", stopRec.Body.String())
	}
}

func buildControlledFakeWorker(t *testing.T) string {
	t.Helper()
	srcDir := t.TempDir()
	src := `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

type handshake struct {
	V          int    ` + "`json:\"v\"`" + `
	Kind       string ` + "`json:\"kind\"`" + `
	UserRef    string ` + "`json:\"userRef\"`" + `
	ProfileRef string ` + "`json:\"profileRef\"`" + `
	Generation int64  ` + "`json:\"generation\"`" + `
	Nonce      string ` + "`json:\"nonce\"`" + `
}

type command struct {
	V         int    ` + "`json:\"v\"`" + `
	Kind      string ` + "`json:\"kind\"`" + `
	CommandID string ` + "`json:\"commandId\"`" + `
	ScopeRef  string ` + "`json:\"scopeRef\"`" + `
	Action    string ` + "`json:\"action\"`" + `
}

type result struct {
	V         int             ` + "`json:\"v\"`" + `
	Kind      string          ` + "`json:\"kind\"`" + `
	CommandID string          ` + "`json:\"commandId\"`" + `
	Status    string          ` + "`json:\"status\"`" + `
	Data      json.RawMessage ` + "`json:\"data,omitempty\"`" + `
}

func main() {
	mode := os.Getenv("ALMA_FAKE_WORKER_MODE")
	logPath := os.Getenv("ALMA_FAKE_WORKER_LOG")
	pidPath := os.Getenv("ALMA_FAKE_WORKER_PID")
	if pidPath != "" {
		_ = os.WriteFile(pidPath, []byte(fmt.Sprintf("%d", os.Getpid())), 0o600)
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	if !sc.Scan() {
		return
	}
	var hs handshake
	if err := json.Unmarshal(sc.Bytes(), &hs); err != nil {
		os.Exit(2)
	}
	hs.Kind = "ready"
	b, _ := json.Marshal(hs)
	fmt.Println(string(b))

	var logFile *os.File
	if logPath != "" {
		logFile, _ = os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		defer logFile.Close()
	}
	for sc.Scan() {
		line := sc.Bytes()
		if logFile != nil {
			_, _ = logFile.Write(append(append([]byte{}, line...), '\n'))
		}
		var cmd command
		if err := json.Unmarshal(line, &cmd); err != nil {
			os.Exit(3)
		}
		res := result{V: 1, Kind: "result", CommandID: cmd.CommandID, Status: "confirmed"}
		switch cmd.Action {
		case "register_grant":
			if mode == "reject_register" {
				res.Status = "rejected"
			}
		case "pause":
			if mode == "pause_accepted_only" {
				res.Status = "accepted"
				res.Data = json.RawMessage(` + "`{\"paused\":false}`" + `)
			} else {
				res.Data = json.RawMessage(` + "`{\"paused\":true}`" + `)
			}
		case "revoke":
			if mode == "revoke_pending_not_effective" {
				res.Status = "pending_verify"
				res.Data = json.RawMessage(` + "`{\"revoked\":false,\"remoteConfirmed\":false}`" + `)
			} else if mode == "revoke_pending_effective" {
				res.Status = "pending_verify"
				res.Data = json.RawMessage(` + "`{\"revoked\":true,\"remoteConfirmed\":false}`" + `)
			} else {
				res.Data = json.RawMessage(` + "`{\"revoked\":true,\"remoteConfirmed\":true}`" + `)
			}
		case "reconcile_done":
			if mode == "reject_reconcile_done" {
				res.Status = "rejected"
				res.Data = json.RawMessage(` + "`{\"reconciled\":false,\"running\":false}`" + `)
			} else if mode == "reconcile_done_not_running" {
				res.Status = "confirmed"
				res.Data = json.RawMessage(` + "`{\"reconciled\":true,\"running\":false}`" + `)
			} else {
				res.Data = json.RawMessage(` + "`{\"reconciled\":true,\"running\":true}`" + `)
			}
		}
		out, _ := json.Marshal(res)
		fmt.Println(string(out))
	}
}
`
	srcFile := filepath.Join(srcDir, "main.go")
	if err := os.WriteFile(srcFile, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(srcDir, "fake-alma-delivery.exe")
	cmd := exec.Command("go", "build", "-o", bin, srcFile)
	cmd.Dir = srcDir
	cmd.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build controlled fake worker: %v\n%s", err, string(out))
	}
	return bin
}

func TestDeliveryColdStartFailureStopsWorkerAndReleasesLock(t *testing.T) {
	fakeBin := buildControlledFakeWorker(t)

	cases := []struct {
		name               string
		mode               string
		pausedScope        bool
		revokedScope       bool
		wantRegisterSeen   bool
		wantReconcileSeen  bool
		wantReconcileNever bool
	}{
		{
			name:               "register_grant_rejected_never_sends_reconcile_done",
			mode:               "reject_register",
			wantRegisterSeen:   true,
			wantReconcileNever: true,
		},
		{
			name:               "pause_accepted_only_stops_worker_and_never_sends_reconcile_done",
			mode:               "pause_accepted_only",
			pausedScope:        true,
			wantRegisterSeen:   true,
			wantReconcileNever: true,
		},
		{
			name:               "revoke_pending_not_effective_stops_worker_and_never_sends_reconcile_done",
			mode:               "revoke_pending_not_effective",
			revokedScope:       true,
			wantRegisterSeen:   true,
			wantReconcileNever: true,
		},
		{
			name:              "reconcile_done_rejected_stops_worker",
			mode:              "reject_reconcile_done",
			wantRegisterSeen:  true,
			wantReconcileSeen: true,
		},
		{
			name:              "reconcile_done_not_running_stops_worker",
			mode:              "reconcile_done_not_running",
			wantRegisterSeen:  true,
			wantReconcileSeen: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			logPath := filepath.Join(dataDir, "cmds.log")
			pidPath := filepath.Join(dataDir, "worker.pid")
			t.Setenv("ALMA_FAKE_WORKER_MODE", tc.mode)
			t.Setenv("ALMA_FAKE_WORKER_LOG", logPath)
			t.Setenv("ALMA_FAKE_WORKER_PID", pidPath)

			authPath := filepath.Join(dataDir, "delivery-auth.json")
			ctrl, err := deliveryauth.OpenController(authPath, nil)
			if err != nil {
				t.Fatal(err)
			}
			k := deliveryauth.ScopeKey{InstanceID: "inst-f", UserID: "u-fail", ProjectID: "p-fail", DeviceID: "dev-f", MemberEpoch: 1}
			if _, err := ctrl.RegisterScope(k, "g-fail", deliveryauth.ModeObserve, deliveryauth.LeavePause, false, false); err != nil {
				t.Fatal(err)
			}
			if tc.pausedScope {
				if err := ctrl.SetPaused(k, true); err != nil {
					t.Fatal(err)
				}
			}
			if tc.revokedScope {
				if err := ctrl.RevokeLocal(k, "cold_boot_revoke"); err != nil {
					t.Fatal(err)
				}
			}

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
				UserRef:          "u-fail",
				ProfileRef:       "p-fail",
				DataDir:          dataDir,
				LockDir:          filepath.Join(dataDir, "delivery-locks"),
				InitialGen:       5,
				HandshakeTimeout: 5 * time.Second,
				StopTimeout:      3 * time.Second,
			}, fakeBin)
			t.Cleanup(s.Delivery.Stop)

			s.Delivery.Start(context.Background(), db)

			if s.Delivery.host.Ready() {
				t.Fatalf("expected host.Ready()=false after failure mode %s", tc.mode)
			}
			if s.Delivery.reconciled {
				t.Fatalf("expected reconciled=false after failure mode %s", tc.mode)
			}
			if !s.Delivery.host.Suspended() {
				t.Fatalf("expected host.Suspended()=true after failure mode %s", tc.mode)
			}

			// HTTP status must report ready=false and reconciled=false.
			rec := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/status?instanceId=inst-f&userId=u-fail&deviceId=dev-f", testControlToken, "127.0.0.1:50000", nil, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status request failed: %d %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `"ready":false`) || !strings.Contains(rec.Body.String(), `"reconciled":false`) {
				t.Fatalf("expected ready=false and reconciled=false in HTTP status, got %s", rec.Body.String())
			}

			// Dispatch via HTTP and direct Host.Send must both be blocked.
			cmdRec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
				"key": map[string]any{"instanceId": "inst-f", "userId": "u-fail", "deviceId": "dev-f"},
				"command": map[string]any{
					"v": 1, "kind": "command", "commandId": "after-fail-status", "scopeRef": "global",
					"expectedGeneration": s.Delivery.host.Generation(), "expectedGrantVersion": 0, "action": "status",
				},
			})
			if cmdRec.Code == http.StatusOK {
				t.Fatalf("command dispatch must fail after stopped worker, got 200 %s", cmdRec.Body.String())
			}
			if _, sendErr := s.Delivery.host.Send(context.Background(), deliveryhost.Command{
				V: 1, Kind: deliveryhost.KindCommand, CommandID: "after-fail-direct",
				ScopeRef: "global", ExpectedGeneration: s.Delivery.host.Generation(), ExpectedGrantVersion: 0,
				Action: "status",
			}); !errors.Is(sendErr, deliveryhost.ErrStopped) {
				t.Fatalf("expected ErrStopped on direct Send after reconcile failure, got %v", sendErr)
			}

			// Check recorded commands sent to the subprocess.
			logBytes, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatalf("read fake worker command log: %v", err)
			}
			logText := string(logBytes)
			if tc.wantRegisterSeen && !strings.Contains(logText, `"action":"register_grant"`) {
				t.Fatalf("expected register_grant in log, got %s", logText)
			}
			if tc.wantReconcileNever && strings.Contains(logText, `"action":"reconcile_done"`) {
				t.Fatalf("reconcile_done MUST NOT be sent when register_grant fails; log=%s", logText)
			}
			if tc.wantReconcileSeen && !strings.Contains(logText, `"action":"reconcile_done"`) {
				t.Fatalf("expected reconcile_done in log, got %s", logText)
			}

			// Confirm the recorded subprocess PID is readable and no stale lock blocks a new Host.
			pidBytes, err := os.ReadFile(pidPath)
			if err != nil {
				t.Fatalf("read fake worker pid: %v", err)
			}
			if pid, perr := strconv.Atoi(strings.TrimSpace(string(pidBytes))); perr != nil || pid <= 0 {
				t.Fatalf("invalid fake worker pid %q: %v", string(pidBytes), perr)
			}

			t.Setenv("ALMA_FAKE_WORKER_MODE", "normal")
			t.Setenv("ALMA_FAKE_WORKER_LOG", "")
			t.Setenv("ALMA_FAKE_WORKER_PID", "")
			lockCheck := deliveryhost.NewWithBinaryForTest(deliveryhost.Config{
				Enabled:          true,
				UserRef:          "u-fail",
				ProfileRef:       "p-fail",
				DataDir:          dataDir,
				LockDir:          filepath.Join(dataDir, "delivery-locks"),
				InitialGen:       6,
				HandshakeTimeout: 5 * time.Second,
				StopTimeout:      3 * time.Second,
			}, fakeBin)
			if err := lockCheck.Start(context.Background()); err != nil {
				t.Fatalf("expected single-instance lock to be released after Stop, got: %v", err)
			}
			lockCheck.Stop()
		})
	}

	t.Run("revoke_pending_verify_with_local_revoked_allows_boot", func(t *testing.T) {
		dataDir := t.TempDir()
		logPath := filepath.Join(dataDir, "cmds.log")
		t.Setenv("ALMA_FAKE_WORKER_MODE", "revoke_pending_effective")
		t.Setenv("ALMA_FAKE_WORKER_LOG", logPath)
		t.Setenv("ALMA_FAKE_WORKER_PID", "")

		authPath := filepath.Join(dataDir, "delivery-auth.json")
		ctrl, err := deliveryauth.OpenController(authPath, nil)
		if err != nil {
			t.Fatal(err)
		}
		k := deliveryauth.ScopeKey{InstanceID: "inst-f", UserID: "u-ok", ProjectID: "p-rev", DeviceID: "dev-f", MemberEpoch: 1}
		if _, err := ctrl.RegisterScope(k, "g-rev", deliveryauth.ModeObserve, deliveryauth.LeavePause, false, false); err != nil {
			t.Fatal(err)
		}
		if err := ctrl.RevokeLocal(k, "offline_revoke"); err != nil {
			t.Fatal(err)
		}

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
			UserRef:          "u-ok",
			ProfileRef:       "p-rev",
			DataDir:          dataDir,
			LockDir:          filepath.Join(dataDir, "delivery-locks"),
			InitialGen:       7,
			HandshakeTimeout: 5 * time.Second,
			StopTimeout:      3 * time.Second,
		}, fakeBin)
		t.Cleanup(s.Delivery.Stop)

		s.Delivery.Start(context.Background(), db)
		if !s.Delivery.host.Ready() || !s.Delivery.reconciled {
			t.Fatalf("expected boot to succeed when pending_verify revoke has revoked=true; ready=%v reconciled=%v", s.Delivery.host.Ready(), s.Delivery.reconciled)
		}
		logBytes, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		logText := string(logBytes)
		bid := s.Delivery.bootID
		if len(bid) != 16 {
			t.Fatalf("expected 16-hex bootID, got %q", bid)
		}
		for _, want := range []string{
			`"srv-boot-reg-` + bid + `-g7-1"`,
			`"srv-boot-rev-op-` + bid + `-g7-2"`,
			`"srv-boot-rev-` + bid + `-g7-3"`,
			`"srv-boot-reconcile-done-` + bid + `-g7-4"`,
		} {
			if !strings.Contains(logText, want) {
				t.Fatalf("expected boot-scoped monotonic command ID %s in log, got %s", want, logText)
			}
		}
		if other := newDeliveryService(dataDir, testControlToken); other.bootID == bid {
			t.Fatalf("expected distinct bootID across restarts, both got %q", bid)
		}
	})
}

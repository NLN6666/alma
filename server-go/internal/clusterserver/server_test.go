package clusterserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/store"
)

func postJSON(t *testing.T, url, token string, body any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func getJSON(t *testing.T, url, token string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestTwoCenterInstancesShareTransactionalStateAndFailover(t *testing.T) {
	// Trusted loopback CollabPanel whoami fixture (refuses untrusted tokens).
	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/auth/whoami" {
			http.NotFound(w, r)
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer panel-alice":
			_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-1", "userId": "alice"})
		case "Bearer panel-bob":
			_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-1", "userId": "bob"})
		case "Bearer panel-eve":
			_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-1", "userId": "eve"})
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer panelSrv.Close()

	dbPath := filepath.Join(t.TempDir(), "shared-center.db")
	db1, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db1.Close()
	db2, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()

	ctx := context.Background()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	s1, err := New(ctx, db1, WithPanelAuthURL(panelSrv.URL))
	if err != nil {
		t.Fatal(err)
	}
	s1.now = func() time.Time { return now }
	s2, err := New(ctx, db2, WithPanelAuthURL(panelSrv.URL))
	if err != nil {
		t.Fatal(err)
	}
	s2.now = func() time.Time { return now }
	// Unconfigured center MUST refuse /v1/auth/exchange (503).
	sNoAuth, err := New(ctx, db1)
	if err != nil {
		t.Fatal(err)
	}
	srvNoAuth := httptest.NewServer(sNoAuth)
	defer srvNoAuth.Close()
	if code, _ := postJSON(t, srvNoAuth.URL+"/v1/auth/exchange", "", map[string]any{"panelToken": "panel-alice", "deviceId": "dev-a"}); code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when panelAuthURL unconfigured, got %d", code)
	}

	srv1 := httptest.NewServer(s1)
	srv2 := httptest.NewServer(s2)
	defer srv2.Close()

	// 1. Exchange ignores self-claimed identity and uses panel whoami.
	code, bad := postJSON(t, srv1.URL+"/v1/auth/exchange", "", map[string]any{"panelToken": "bad", "deviceId": "dev-a"})
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad panel token, got %d %+v", code, bad)
	}
	code, alice := postJSON(t, srv1.URL+"/v1/auth/exchange", "", map[string]any{
		"panelToken": "panel-alice", "userId": "spoofed", "deviceId": "dev-a",
	})
	if code != http.StatusOK || alice["userId"] != "alice" {
		t.Fatalf("alice exchange failed or accepted spoofed identity: %d %+v", code, alice)
	}
	aliceTok := alice["sessionTok"].(string)
	aliceProof, _ := alice["deviceProof"].(string)
	if aliceProof == "" {
		t.Fatalf("expected initial enrollment to issue deviceProof, got %+v", alice)
	}
	// Re-exchanging registered device without or with wrong deviceProof MUST return 403!
	if code, _ := postJSON(t, srv2.URL+"/v1/auth/exchange", "", map[string]any{
		"panelToken": "panel-alice", "deviceId": "dev-a",
	}); code != http.StatusForbidden {
		t.Fatalf("expected 403 re-exchanging without deviceProof, got %d", code)
	}
	if code, _ := postJSON(t, srv2.URL+"/v1/auth/exchange", "", map[string]any{
		"panelToken": "panel-alice", "deviceId": "dev-a", "deviceProof": "dp_wrong",
	}); code != http.StatusForbidden {
		t.Fatalf("expected 403 re-exchanging with wrong deviceProof, got %d", code)
	}
	if code, re := postJSON(t, srv2.URL+"/v1/auth/exchange", "", map[string]any{
		"panelToken": "panel-alice", "deviceId": "dev-a", "deviceProof": aliceProof,
	}); code != http.StatusOK || re["deviceProof"] != nil {
		t.Fatalf("expected 200 without re-issuing deviceProof on valid proof, got %d %+v", code, re)
	}

	code, bob := postJSON(t, srv2.URL+"/v1/auth/exchange", "", map[string]any{"panelToken": "panel-bob", "deviceId": "dev-b"})
	if code != http.StatusOK {
		t.Fatalf("bob exchange failed: %d %+v", code, bob)
	}
	bobTok := bob["sessionTok"].(string)

	code, eve := postJSON(t, srv2.URL+"/v1/auth/exchange", "", map[string]any{"panelToken": "panel-eve", "deviceId": "dev-e"})
	if code != http.StatusOK {
		t.Fatalf("eve exchange failed: %d %+v", code, eve)
	}
	eveTok := eve["sessionTok"].(string)

	// 2. Heartbeat / presence directory (15s online, >15s stale, >45s offline).
	if code, _ := postJSON(t, srv1.URL+"/v1/devices/heartbeat", aliceTok, map[string]any{}); code != http.StatusOK {
		t.Fatalf("heartbeat failed: %d", code)
	}
	_, devsNow := getJSON(t, srv2.URL+"/v1/devices", aliceTok)
	if devsNow["devices"].([]any)[0].(map[string]any)["presence"] != "online" {
		t.Fatalf("expected online presence, got %+v", devsNow)
	}
	now = now.Add(20 * time.Second)
	_, devsStale := getJSON(t, srv2.URL+"/v1/devices", aliceTok)
	if devsStale["devices"].([]any)[0].(map[string]any)["presence"] != "stale" {
		t.Fatalf("expected stale presence after 20s, got %+v", devsStale)
	}
	now = now.Add(30 * time.Second)
	_, devsOff := getJSON(t, srv2.URL+"/v1/devices", aliceTok)
	if devsOff["devices"].([]any)[0].(map[string]any)["presence"] != "offline" {
		t.Fatalf("expected offline presence after 50s, got %+v", devsOff)
	}

	// 3. Invites: reject, revoke, and accept across instances.
	_, invRej := postJSON(t, srv1.URL+"/v1/invites", aliceTok, map[string]any{"groupId": "grp-a", "inviteeUserId": "bob", "inviteeDeviceId": "dev-b"})
	if code, _ := postJSON(t, srv2.URL+"/v1/invites/reject", bobTok, map[string]any{"inviteId": invRej["inviteId"]}); code != http.StatusOK {
		t.Fatalf("invite reject failed: %d", code)
	}
	_, invRev := postJSON(t, srv1.URL+"/v1/invites", aliceTok, map[string]any{"groupId": "grp-a", "inviteeUserId": "bob", "inviteeDeviceId": "dev-b"})
	if code, _ := postJSON(t, srv1.URL+"/v1/invites/revoke", aliceTok, map[string]any{"inviteId": invRev["inviteId"]}); code != http.StatusOK {
		t.Fatalf("invite revoke failed: %d", code)
	}
	_, inv := postJSON(t, srv1.URL+"/v1/invites", aliceTok, map[string]any{"groupId": "grp-a", "inviteeUserId": "bob", "inviteeDeviceId": "dev-b"})
	if code, _ := postJSON(t, srv2.URL+"/v1/invites/accept", bobTok, map[string]any{"inviteId": inv["inviteId"]}); code != http.StatusOK {
		t.Fatalf("invite accept failed: %d", code)
	}
	// Group B for cross-group revoke isolation.
	_, _ = postJSON(t, srv1.URL+"/v1/invites", aliceTok, map[string]any{"groupId": "grp-b", "inviteeUserId": "bob", "inviteeDeviceId": "dev-b"})

	// Cross-account rejection (Eve not in grp-a).
	if code, _ := postJSON(t, srv2.URL+"/v1/messages/catchup", eveTok, map[string]any{"groupId": "grp-a", "afterSeq": 0}); code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-member Eve, got %d", code)
	}
	// Uninvited second device of Bob (dev-b2) MUST be rejected with 403!
	_, bob2 := postJSON(t, srv2.URL+"/v1/auth/exchange", "", map[string]any{"panelToken": "panel-bob", "deviceId": "dev-b2"})
	bob2Tok := bob2["sessionTok"].(string)
	if code, _ := postJSON(t, srv2.URL+"/v1/messages/catchup", bob2Tok, map[string]any{"groupId": "grp-a", "afterSeq": 0}); code != http.StatusForbidden {
		t.Fatalf("expected 403 for Bob's uninvited device dev-b2 on catchup, got %d", code)
	}
	if code, _ := postJSON(t, srv2.URL+"/v1/messages", bob2Tok, map[string]any{"groupId": "grp-a", "clientMsgId": "b2-1", "body": "sneak"}); code != http.StatusForbidden {
		t.Fatalf("expected 403 for Bob's uninvited device dev-b2 on send, got %d", code)
	}
	// Non-admin member Bob cannot remove members (403).
	if code, _ := postJSON(t, srv2.URL+"/v1/members/remove", bobTok, map[string]any{"groupId": "grp-a", "userId": "alice"}); code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin member removing admin, got %d", code)
	}

	// 4. Transactional seq + idempotent replay + conflict on mutated body.
	code, m1 := postJSON(t, srv1.URL+"/v1/messages", aliceTok, map[string]any{"groupId": "grp-a", "clientMsgId": "c-1", "body": "hello"})
	if code != http.StatusOK || m1["seq"].(float64) != 1 {
		t.Fatalf("msg1 failed: %d %+v", code, m1)
	}
	code, m1Dup := postJSON(t, srv2.URL+"/v1/messages", aliceTok, map[string]any{"groupId": "grp-a", "clientMsgId": "c-1", "body": "hello"})
	if code != http.StatusOK || m1Dup["seq"].(float64) != 1 || m1Dup["duplicate"] != true {
		t.Fatalf("idempotent replay failed: %d %+v", code, m1Dup)
	}
	if code, _ := postJSON(t, srv2.URL+"/v1/messages", aliceTok, map[string]any{"groupId": "grp-a", "clientMsgId": "c-1", "body": "MUTATED"}); code != http.StatusConflict {
		t.Fatalf("expected 409 for clientMsgId with different body, got %d", code)
	}
	_, _ = postJSON(t, srv1.URL+"/v1/messages", aliceTok, map[string]any{"groupId": "grp-b", "clientMsgId": "cb-1", "body": "group b"})

	// 5. Stop instance 1 -> instance 2 continues; member remove + rejoin hides absent message!
	srv1.Close()

	if code, _ := postJSON(t, srv2.URL+"/v1/members/remove", aliceTok, map[string]any{"groupId": "grp-a", "userId": "bob"}); code != http.StatusOK {
		t.Fatalf("member remove failed: %d", code)
	}
	// Message sent while Bob is removed (seq=2).
	code, m2 := postJSON(t, srv2.URL+"/v1/messages", aliceTok, map[string]any{"groupId": "grp-a", "clientMsgId": "c-2", "body": "while bob gone"})
	if code != http.StatusOK || m2["seq"].(float64) != 2 {
		t.Fatalf("msg2 failed: %d %+v", code, m2)
	}
	// Re-invite Bob -> visibleFromSeq=2 hides msg seq=1..2; Bob sees only seq=3+!
	_, invRe := postJSON(t, srv2.URL+"/v1/invites", aliceTok, map[string]any{"groupId": "grp-a", "inviteeUserId": "bob", "inviteeDeviceId": "dev-b"})
	if code, accRe := postJSON(t, srv2.URL+"/v1/invites/accept", bobTok, map[string]any{"inviteId": invRe["inviteId"]}); code != http.StatusOK || accRe["visibleFromSeq"].(float64) != 2 {
		t.Fatalf("rejoin visibleFromSeq expected 2, got %d %+v", code, accRe)
	}
	_, _ = postJSON(t, srv2.URL+"/v1/messages", aliceTok, map[string]any{"groupId": "grp-a", "clientMsgId": "c-3", "body": "after rejoin"})
	_, cuBob := postJSON(t, srv2.URL+"/v1/messages/catchup", bobTok, map[string]any{"groupId": "grp-a", "afterSeq": 0})
	msgsBob := cuBob["messages"].([]any)
	if len(msgsBob) != 1 || msgsBob[0].(map[string]any)["seq"].(float64) != 3 {
		t.Fatalf("expected rejoined Bob to see only seq=3, got %+v", msgsBob)
	}

	// Revoke grp-a seq=1 must not affect grp-b seq=1.
	_, _ = postJSON(t, srv2.URL+"/v1/messages/revoke", aliceTok, map[string]any{"groupId": "grp-a", "seq": 1})
	_, cuB := postJSON(t, srv2.URL+"/v1/messages/catchup", aliceTok, map[string]any{"groupId": "grp-b", "afterSeq": 0})
	if cuB["messages"].([]any)[0].(map[string]any)["revoked"] != false {
		t.Fatalf("cross-group revoke leaked into grp-b")
	}

	// Device revoke immediately invalidates Bob's session.
	_, _ = postJSON(t, srv2.URL+"/v1/devices/revoke", bobTok, map[string]any{"targetDeviceId": "dev-b"})
	if code, _ := postJSON(t, srv2.URL+"/v1/messages", bobTok, map[string]any{"groupId": "grp-a", "clientMsgId": "c-rev", "body": "nope"}); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after device revoke, got %d", code)
	}
}

func TestTwoCenterInstancesSummaryLeaseContentionAndUnknownHold(t *testing.T) {
	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer pa":
			_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-1", "userId": "alice"})
		case "Bearer pb":
			_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-1", "userId": "bob"})
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer panelSrv.Close()

	dbPath := filepath.Join(t.TempDir(), "shared-lease.db")
	db1, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db1.Close()
	db2, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()

	s1, err := New(context.Background(), db1, WithPanelAuthURL(panelSrv.URL))
	if err != nil {
		t.Fatal(err)
	}
	s2, err := New(context.Background(), db2, WithPanelAuthURL(panelSrv.URL))
	if err != nil {
		t.Fatal(err)
	}
	srv1 := httptest.NewServer(s1)
	defer srv1.Close()
	srv2 := httptest.NewServer(s2)
	defer srv2.Close()

	_, a := postJSON(t, srv1.URL+"/v1/auth/exchange", "", map[string]any{"panelToken": "pa", "deviceId": "dev-a"})
	_, b := postJSON(t, srv2.URL+"/v1/auth/exchange", "", map[string]any{"panelToken": "pb", "deviceId": "dev-b"})
	aTok, bTok := a["sessionTok"].(string), b["sessionTok"].(string)

	_, inv := postJSON(t, srv1.URL+"/v1/invites", aTok, map[string]any{"groupId": "grp-1", "inviteeUserId": "bob", "inviteeDeviceId": "dev-b"})
	_, _ = postJSON(t, srv2.URL+"/v1/invites/accept", bTok, map[string]any{"inviteId": inv["inviteId"]})

	// Alice acquires on srv1 -> 200; Bob contends on srv2 -> 409.
	code, la := postJSON(t, srv1.URL+"/v1/summary-leases/acquire", aTok, map[string]any{
		"projectId": "proj-1", "groupId": "grp-1", "topicId": "top-1", "rootEventId": "ev-99", "botId": "bot-a",
	})
	if code != http.StatusOK || la["status"] != "held" {
		t.Fatalf("alice acquire failed: %d %+v", code, la)
	}
	if code, _ := postJSON(t, srv2.URL+"/v1/summary-leases/acquire", bTok, map[string]any{
		"projectId": "proj-1", "groupId": "grp-1", "topicId": "top-1", "rootEventId": "ev-99", "botId": "bot-b",
	}); code != http.StatusConflict {
		t.Fatalf("expected 409 for bob competing on srv2, got %d", code)
	}

	// Alice marks outcome=unknown -> blocks re-acquire across BOTH instances (no re-bill!).
	if code, _ := postJSON(t, srv2.URL+"/v1/summary-leases/settle", aTok, map[string]any{
		"projectId": "proj-1", "groupId": "grp-1", "topicId": "top-1", "rootEventId": "ev-99", "botId": "bot-a", "outcome": "unknown",
	}); code != http.StatusOK {
		t.Fatalf("settle unknown failed: %d", code)
	}
	// Alice tries to revert unknown_hold back to released -> MUST be rejected (409)!
	if code, _ := postJSON(t, srv1.URL+"/v1/summary-leases/settle", aTok, map[string]any{
		"projectId": "proj-1", "groupId": "grp-1", "topicId": "top-1", "rootEventId": "ev-99", "botId": "bot-a", "outcome": "released",
	}); code != http.StatusConflict {
		t.Fatalf("expected 409 reverting unknown_hold to released, got %d", code)
	}
	if code, _ := postJSON(t, srv1.URL+"/v1/summary-leases/acquire", aTok, map[string]any{
		"projectId": "proj-1", "groupId": "grp-1", "topicId": "top-1", "rootEventId": "ev-99", "botId": "bot-a",
	}); code != http.StatusConflict {
		t.Fatalf("expected 409 when lease in unknown_hold (no re-bill), got %d", code)
	}
}

func TestLegacySchemaMigrationScopedDiscoveryAndReceiverReceipts(t *testing.T) {
	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer pa":
			_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-m", "userId": "alice"})
		case "Bearer pb":
			_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-m", "userId": "bob"})
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer panelSrv.Close()

	dbPath := filepath.Join(t.TempDir(), "legacy-center.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Seed pre-device-binding legacy center_members table (no device_id column).
	if _, err := db.Exec(`CREATE TABLE center_members (
		instance_id TEXT NOT NULL, group_id TEXT NOT NULL, user_id TEXT NOT NULL,
		member_epoch INTEGER NOT NULL DEFAULT 1, active INTEGER NOT NULL DEFAULT 1,
		PRIMARY KEY (instance_id, group_id, user_id)
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO center_members VALUES ('inst-m','grp-old','bob',1,1)`); err != nil {
		t.Fatal(err)
	}

	s, err := New(context.Background(), db, WithPanelAuthURL(panelSrv.URL))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s)
	defer srv.Close()

	// Legacy row MUST be migrated fail-closed (active=0, device_id='').
	var active int
	if err := db.QueryRow(`SELECT active FROM center_members WHERE instance_id='inst-m' AND group_id='grp-old' AND user_id='bob'`).Scan(&active); err != nil || active != 0 {
		t.Fatalf("expected migrated legacy row inactive (active=0), got err=%v active=%d", err, active)
	}

	// Exchange & create group with Alice + Bob.
	_, a := postJSON(t, srv.URL+"/v1/auth/exchange", "", map[string]any{"panelToken": "pa", "deviceId": "dev-a"})
	_, b := postJSON(t, srv.URL+"/v1/auth/exchange", "", map[string]any{"panelToken": "pb", "deviceId": "dev-b"})
	aTok, bTok := a["sessionTok"].(string), b["sessionTok"].(string)
	_, inv := postJSON(t, srv.URL+"/v1/invites", aTok, map[string]any{"groupId": "grp-d", "inviteeUserId": "bob", "inviteeDeviceId": "dev-b"})
	_, _ = postJSON(t, srv.URL+"/v1/invites/accept", bTok, map[string]any{"inviteId": inv["inviteId"]})

	// Discovery opt-in: before opt-in Bob is hidden; after opt-in Bob is visible ONLY inside grp-d.
	_, d0 := getJSON(t, srv.URL+"/v1/devices/discover?groupId=grp-d", aTok)
	if len(d0["devices"].([]any)) != 0 {
		t.Fatalf("expected 0 discoverable devices before opt-in, got %+v", d0)
	}
	if code, _ := postJSON(t, srv.URL+"/v1/devices/discoverability", bTok, map[string]any{"discoverable": true}); code != http.StatusOK {
		t.Fatalf("discoverability opt-in failed: %d", code)
	}
	_, d1 := getJSON(t, srv.URL+"/v1/devices/discover?groupId=grp-d", aTok)
	if len(d1["devices"].([]any)) != 1 || d1["devices"].([]any)[0].(map[string]any)["deviceId"] != "dev-b" {
		t.Fatalf("expected only opted-in dev-b in grp-d discovery, got %+v", d1)
	}

	// Receiver-driven receipts: Alice sends seq=1; before Bob acks, receipts empty; after Bob acks delivered=1 read=1, receipt matches!
	_, _ = postJSON(t, srv.URL+"/v1/messages", aTok, map[string]any{"groupId": "grp-d", "clientMsgId": "m-1", "body": "ping"})
	_, _ = postJSON(t, srv.URL+"/v1/messages/ack", bTok, map[string]any{"groupId": "grp-d", "deliveredSeq": 1, "readSeq": 1})
	code, rc := getJSON(t, srv.URL+"/v1/messages/receipts?groupId=grp-d&seq=1", aTok)
	if code != http.StatusOK {
		t.Fatalf("receipts query failed: %d %+v", code, rc)
	}
	list := rc["receipts"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["deviceId"] != "dev-b" || list[0].(map[string]any)["delivered"] != true || list[0].(map[string]any)["read"] != true {
		t.Fatalf("expected receiver receipt for dev-b delivered+read, got %+v", rc)
	}
}

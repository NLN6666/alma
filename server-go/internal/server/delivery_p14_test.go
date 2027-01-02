package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yetone/alma/server-go/internal/clusterserver"
	"github.com/yetone/alma/server-go/internal/deliveryauth"
)

func TestP12PanelRoomVerifierAndCompensationProjectsOnce(t *testing.T) {
	var panelStatus atomic.Value
	var panelCycle atomic.Int64
	panelStatus.Store("InReview")
	panelCycle.Store(1)

	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/projects/proj-a/tasks/task-1" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "task-1",
			"status":      panelStatus.Load().(string),
			"cycle":       panelCycle.Load(),
			"version":     "v1",
			"executionId": "exec-1",
			"receipt":     "rcpt_v1",
		})
	}))
	defer panelSrv.Close()

	dataDir := t.TempDir()
	db := openTestSQLite(t, filepath.Join(dataDir, "alma.db"))
	s := New(Config{PublicPort: 0, Routes: "delivery", DataDir: dataDir, DeliveryControlToken: testControlToken})
	s.db = db
	s.Delivery.Start(context.Background(), db)
	s.Delivery.completionToken = "comp-tok-p12"

	k := deliveryauth.ScopeKey{InstanceID: "inst-1", UserID: "u-1", ProjectID: "proj-a", DeviceID: "dev-1", MemberEpoch: 1}
	if _, err := s.Delivery.auth.RegisterScope(k, "g-1", deliveryauth.ModeObserve, deliveryauth.LeavePause, false, false); err != nil {
		t.Fatal(err)
	}

	var advanceCalls atomic.Int32
	verifier, err := NewPanelRoomCompletionVerifier(panelSrv.URL, nil, func(_ context.Context, _ RoomCompletionRequest) error {
		if advanceCalls.Add(1) == 1 {
			return errors.New("simulated lost reply")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s.Delivery.roomCompletions.setVerifier(verifier)

	compPath := "/api/delivery/rooms/room-1/goal/tasks/gt-1/project-completion"
	call := func() *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{
			"key": k, "receipt": "rcpt_v1", "goal": "goal-1", "owner": "bot-1",
			"version": "v1", "cycle": 2, "panelStatus": "Done", "taskId": "task-1", "executionId": "exec-1",
		})
		req := httptest.NewRequest(http.MethodPost, compPath, strings.NewReader(string(raw)))
		req.Host = "127.0.0.1:0"
		req.RemoteAddr = "127.0.0.1:50000"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(DeliveryCompletionHeader, "comp-tok-p12")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}

	if rec := call(); rec.Code != http.StatusConflict || advanceCalls.Load() != 0 {
		t.Fatalf("expected 409 & 0 advances for InReview, got %d %s", rec.Code, rec.Body.String())
	}
	panelStatus.Store("Done")
	if rec := call(); rec.Code != http.StatusConflict || advanceCalls.Load() != 0 {
		t.Fatalf("expected 409 & 0 advances for wrong cycle, got %d %s", rec.Code, rec.Body.String())
	}
	panelCycle.Store(2)
	if rec := call(); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"pending_verify"`) || advanceCalls.Load() != 1 {
		t.Fatalf("expected pending_verify after lost reply, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"applied"`) || advanceCalls.Load() != 2 {
		t.Fatalf("expected compensation applied on retry, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"duplicate":true`) || advanceCalls.Load() != 2 {
		t.Fatalf("expected duplicate=true without re-advancing, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestP14ProductionRoutesSummaryBudgetDispatchDualApprovalAndRevoke(t *testing.T) {
	var dispatchHits atomic.Int32
	var lookupHits atomic.Int32
	var returnIncompleteAck atomic.Bool
	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/auth/whoami" {
			_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-1", "userId": "u-1"})
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/projects/proj-1/tasks" {
			dispatchHits.Add(1)
			var reqBody struct {
				DraftID string `json:"draftId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			if returnIncompleteAck.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{"formalTaskId": "ft-bad", "receipt": "dsp_rcpt_bad"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"formalTaskId":   "ft-9001",
				"receipt":        "dsp_rcpt_9001",
				"projectId":      "proj-1",
				"draftId":        reqBody.DraftID,
				"idempotencyKey": r.Header.Get("Idempotency-Key"),
			})
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/projects/proj-1/tasks" && r.URL.Query().Get("draftId") == "dr-unk" {
			lookupHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"formalTaskId": "ft-unk", "receipt": "dsp_rcpt_unk"})
			return
		}
		http.NotFound(w, r)
	}))
	defer panelSrv.Close()

	// Real shared center service for summary lease contention (no local fallback!).
	centerDB := openTestSQLite(t, filepath.Join(t.TempDir(), "center.db"))
	defer centerDB.Close()
	cSrv, err := clusterserver.New(context.Background(), centerDB, clusterserver.WithPanelAuthURL(panelSrv.URL))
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

	// Seed grp-1 membership via invite creation on center.
	invBody, _ := json.Marshal(map[string]any{"groupId": "grp-1", "inviteeUserId": "u-2", "inviteeDeviceId": "dev-2"})
	invReq, _ := http.NewRequest(http.MethodPost, centerHTTP.URL+"/v1/invites", bytes.NewReader(invBody))
	invReq.Header.Set("Content-Type", "application/json")
	invReq.Header.Set("Authorization", "Bearer "+exDoc.SessionTok)
	invResp, _ := http.DefaultClient.Do(invReq)
	_ = invResp.Body.Close()

	dataDir := t.TempDir()
	t.Setenv("ALMA_PANEL_URL", panelSrv.URL)
	t.Setenv("ALMA_CENTER_URL", centerHTTP.URL)
	dbPath := filepath.Join(dataDir, "alma.db")
	db := openTestSQLite(t, dbPath)
	s := New(Config{PublicPort: 0, Routes: "delivery", DataDir: dataDir, DeliveryControlToken: testControlToken})
	s.db = db
	s.Delivery.Start(context.Background(), db)

	k := map[string]any{"instanceId": "inst-1", "userId": "u-1", "projectId": "proj-1", "deviceId": "dev-1", "memberEpoch": 1}
	kAdmin := map[string]any{"instanceId": "inst-1", "userId": "u-admin", "projectId": "proj-1", "deviceId": "dev-a", "memberEpoch": 1}

	// 1. Center-backed summary lease (bot-a acquires 200, bot-b gets 409).
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/summary-lease", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"projectId": "proj-1", "groupId": "grp-1", "topicId": "t-1", "rootEventId": "ev-1",
		"botId": "bot-a", "sourceRef": "msg:grp-1:10", "centerSessionToken": exDoc.SessionTok,
	}); rec.Code != http.StatusOK {
		t.Fatalf("center summary lease bot-a failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/summary-lease", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"projectId": "proj-1", "groupId": "grp-1", "topicId": "t-1", "rootEventId": "ev-1",
		"botId": "bot-b", "sourceRef": "msg:grp-1:10", "centerSessionToken": exDoc.SessionTok,
	}); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for competing summary bot on center, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. Per-reservation unknown hold: settling op-b MUST NOT clear op-1's hold, and reserve cannot raise daily limit or pick past/future budgetDate!
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/budget/reserve", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "opId": "op-past", "budgetDate": "2020-01-01", "dailyLimitMicroUsd": 1000, "amountMicroUsd": 100,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for past budgetDate, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/budget/reserve", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "opId": "op-future", "budgetDate": "2099-12-31", "dailyLimitMicroUsd": 1000, "amountMicroUsd": 100,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for future budgetDate, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/budget/reserve", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "opId": "op-1", "dailyLimitMicroUsd": 1000, "amountMicroUsd": 400,
	}); rec.Code != http.StatusOK {
		t.Fatalf("budget reserve op-1 failed: %d %s", rec.Code, rec.Body.String())
	}
	// Reusing same opId across different amount or scope MUST return 409!
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/budget/reserve", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "opId": "op-1", "amountMicroUsd": 999,
	}); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 reusing opId with different amount, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/budget/reserve", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "opId": "op-b", "dailyLimitMicroUsd": 5000, "amountMicroUsd": 100,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 trying to raise daily limit via reserve, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/budget/reserve", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "opId": "op-b", "amountMicroUsd": 100,
	}); rec.Code != http.StatusOK {
		t.Fatalf("budget reserve op-b failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/budget/settle", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"opId": "op-1", "outcome": "unknown",
	}); rec.Code != http.StatusOK {
		t.Fatalf("budget unknown mark failed: %d %s", rec.Code, rec.Body.String())
	}
	// Settling op-b MUST NOT clear op-1's unknown_hold!
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/budget/settle", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"opId": "op-b", "outcome": "settled", "actualMicroUsd": 100,
	}); rec.Code != http.StatusOK {
		t.Fatalf("budget settle op-b failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/budget/reserve", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "opId": "op-2", "amountMicroUsd": 100,
	}); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 while op-1 unknown hold remains active after settling op-b, got %d %s", rec.Code, rec.Body.String())
	}

	// 3. Draft preview -> formal dispatch confirm via real panel HTTP + unknown GET re-read!
	// Preview without centerToken MUST fail closed (401)!
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/dispatch/preview", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": "bot-a", "draftId": "dr-noauth", "title": "No auth", "sourceRef": "msg:grp-1:10",
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when centerToken missing on preview, got %d %s", rec.Code, rec.Body.String())
	}
	prev := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/dispatch/preview", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": "bot-a", "centerToken": exDoc.SessionTok,
		"draftId": "dr-1", "title": "Add macro_f1 metric", "sourceRef": "msg:grp-1:10",
	})
	if prev.Code != http.StatusOK {
		t.Fatalf("dispatch preview failed: %d %s", prev.Code, prev.Body.String())
	}
	var prevDoc struct {
		PreviewHash string `json:"previewHash"`
	}
	_ = json.Unmarshal(prev.Body.Bytes(), &prevDoc)
	// Missing key MUST fail closed (400)!
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/dispatch/confirm", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"draftId": "dr-1", "previewHash": prevDoc.PreviewHash, "panelSessionToken": "psess_disp_1", "centerToken": exDoc.SessionTok,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when key missing on confirm, got %d %s", rec.Code, rec.Body.String())
	}
	// Missing panelSessionToken MUST fail closed (401)!
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/dispatch/confirm", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"draftId": "dr-1", "previewHash": prevDoc.PreviewHash, "key": k, "centerToken": exDoc.SessionTok,
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when panelSessionToken missing on confirm, got %d %s", rec.Code, rec.Body.String())
	}
	// Missing centerToken MUST fail closed (401)!
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/dispatch/confirm", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"draftId": "dr-1", "previewHash": prevDoc.PreviewHash, "key": k, "panelSessionToken": "psess_disp_1",
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when centerToken missing on confirm, got %d %s", rec.Code, rec.Body.String())
	}
	conf := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/dispatch/confirm", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"draftId": "dr-1", "previewHash": prevDoc.PreviewHash, "key": k, "centerToken": exDoc.SessionTok, "panelSessionToken": "psess_disp_1",
	})
	if conf.Code != http.StatusOK || !strings.Contains(conf.Body.String(), `"formalTaskId":"ft-9001"`) || dispatchHits.Load() != 1 {
		t.Fatalf("formal dispatch failed: %d hits=%d %s", conf.Code, dispatchHits.Load(), conf.Body.String())
	}

	// Panel response missing projectId/draftId/idempotencyKey MUST persist unknown & return 409 pending_verify!
	prevBad := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/dispatch/preview", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": "bot-a", "centerToken": exDoc.SessionTok,
		"draftId": "dr-bad-ack", "title": "Incomplete ack test", "sourceRef": "msg:grp-1:12",
	})
	var badDoc struct {
		PreviewHash string `json:"previewHash"`
	}
	_ = json.Unmarshal(prevBad.Body.Bytes(), &badDoc)
	returnIncompleteAck.Store(true)
	badConf := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/dispatch/confirm", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"draftId": "dr-bad-ack", "previewHash": badDoc.PreviewHash, "key": k, "centerToken": exDoc.SessionTok, "panelSessionToken": "psess_disp_1",
	})
	returnIncompleteAck.Store(false)
	if badConf.Code != http.StatusConflict || !strings.Contains(badConf.Body.String(), `"status":"pending_verify"`) {
		t.Fatalf("expected 409 pending_verify for incomplete panel ack, got %d %s", badConf.Code, badConf.Body.String())
	}

	// Unknown draft must GET re-read instead of issuing duplicate POST.
	prevUnk := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/dispatch/preview", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": "bot-a", "centerToken": exDoc.SessionTok,
		"draftId": "dr-unk", "title": "Unknown test", "sourceRef": "msg:grp-1:11",
	})
	var unkDoc struct {
		PreviewHash string `json:"previewHash"`
	}
	_ = json.Unmarshal(prevUnk.Body.Bytes(), &unkDoc)
	_, _ = db.Exec(`UPDATE p14_dispatch_drafts SET status='unknown' WHERE draft_id='dr-unk'`)
	dr := s.Delivery.p14.drafts["dr-unk"]
	dr.Status = "unknown"
	s.Delivery.p14.drafts["dr-unk"] = dr
	unkConf := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/dispatch/confirm", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"draftId": "dr-unk", "previewHash": unkDoc.PreviewHash, "key": k, "centerToken": exDoc.SessionTok, "panelSessionToken": "psess_disp_1",
	})
	if unkConf.Code != http.StatusOK || lookupHits.Load() != 1 || dispatchHits.Load() != 2 || !strings.Contains(unkConf.Body.String(), `"reconciled":true`) {
		t.Fatalf("expected GET re-read reconcile without extra POST, got %d lookup=%d post=%d %s", unkConf.Code, lookupHits.Load(), dispatchHits.Load(), unkConf.Body.String())
	}

	// 4. Persisted two-step P8 dual approval:
	//    Without authoritative P8 verifier, forged key/bool/evidenceRef/IDs MUST return 503!
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/candidates/approve-project", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": kAdmin, "candidateId": "cand-1", "sourceRef": "msg:grp-1:10",
		"abstractedMethod":        "Check field manifest and version before exporting metrics",
		"verificationEvidenceRef": "ev-check-42", "independentlyPassed": true,
	}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when authoritative P8 verifier unconfigured, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/candidates/approve", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"candidateId": "cand-1", "projectApproverRef": "u-admin", "ownerApproverRef": "u-1",
		"independentlyPassed": true, "verificationEvidenceRef": "ev-fake",
	}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 promoting without authoritative P8 verifier, got %d %s", rec.Code, rec.Body.String())
	}
	// Configure authoritative P8 verifier (simulating verified role & evidence source).
	s.Delivery.p14.setP8Verifier(func(_ context.Context, stage, _ string, key deliveryauth.ScopeKey, evidenceRef string) (string, error) {
		if stage == "project_approve" && evidenceRef != "ev-check-42" {
			return "", errors.New("unverified evidence")
		}
		return key.UserID, nil
	})
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/candidates/approve", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"candidateId": "cand-1", "projectApproverRef": "u-admin", "ownerApproverRef": "u-1",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when caller tries to self-claim P8 approvals, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/candidates/approve-project", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": kAdmin, "candidateId": "cand-1", "sourceRef": "msg:grp-1:10",
		"abstractedMethod":        "Check field manifest and version before exporting metrics",
		"verificationEvidenceRef": "ev-forged", "independentlyPassed": true,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on unverified evidence ref, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/candidates/approve-project", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": kAdmin, "candidateId": "cand-1", "sourceRef": "msg:grp-1:10",
		"abstractedMethod":        "Check field manifest and version before exporting metrics",
		"verificationEvidenceRef": "ev-check-42", "independentlyPassed": true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("project approval failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/candidates/approve-owner", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": kAdmin, "candidateId": "cand-1",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on owner self-approval, got %d", rec.Code)
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/candidates/approve-owner", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "candidateId": "cand-1",
	}); rec.Code != http.StatusOK {
		t.Fatalf("owner approval failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/candidates/approve", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"candidateId": "cand-1",
	}); rec.Code != http.StatusOK {
		t.Fatalf("persisted dual-approved promote failed: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Source revocation propagates to summary + skill while preserving confirmed formal task!
	rev := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/sources/revoke", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"sourceRef": "msg:grp-1:10",
	})
	if rev.Code != http.StatusOK || !strings.Contains(rev.Body.String(), `"revokedArtifacts":2`) || !strings.Contains(rev.Body.String(), `"preservedFormalTasks":1`) {
		t.Fatalf("unexpected source revoke propagation: %d %s", rev.Code, rev.Body.String())
	}

	// 6. Real persistent /api/room-avatar/policy & scoped GET /api/room-avatar/state while center is UP.
	if _, err := s.Delivery.auth.RegisterScope(deliveryauth.ScopeKey{
		InstanceID: "inst-1", UserID: "u-1", ProjectID: "proj-1", DeviceID: "dev-1", MemberEpoch: 1,
	}, "g-pol", deliveryauth.ModeObserve, deliveryauth.LeavePause, false, false); err != nil {
		t.Fatal(err)
	}
	// Missing centerToken MUST fail closed (401)!
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/policy", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "allowMention": true, "allowProactive": false, "dailyBudgetMicroUsd": 2000,
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for policy without centerToken, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/policy", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "centerToken": exDoc.SessionTok, "allowMention": true, "allowProactive": false, "dailyBudgetMicroUsd": 2000,
	}); rec.Code != http.StatusOK {
		t.Fatalf("expected persistent /api/room-avatar/policy 200, got %d %s", rec.Code, rec.Body.String())
	}
	centerHdr := map[string]string{"X-Alma-Center-Token": exDoc.SessionTok}
	// Missing X-Alma-Center-Token MUST fail closed (401)!
	if rec := doDeliveryReq(t, s, http.MethodGet, "/api/room-avatar/state?instanceId=inst-1&userId=u-1&projectId=proj-1&deviceId=dev-1&roomId=grp-1&memberEpoch=1", testControlToken, "127.0.0.1:50000", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for state without X-Alma-Center-Token, got %d %s", rec.Code, rec.Body.String())
	}
	// Different room, different device, stale epoch MUST fail closed (403)!
	if rec := doDeliveryReq(t, s, http.MethodGet, "/api/room-avatar/state?instanceId=inst-1&userId=u-1&projectId=proj-1&deviceId=dev-1&roomId=grp-other&memberEpoch=1", testControlToken, "127.0.0.1:50000", centerHdr, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized room, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodGet, "/api/room-avatar/state?instanceId=inst-1&userId=u-1&projectId=proj-1&deviceId=dev-other&roomId=grp-1&memberEpoch=1", testControlToken, "127.0.0.1:50000", centerHdr, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized device, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodGet, "/api/room-avatar/state?instanceId=inst-1&userId=u-1&projectId=proj-1&deviceId=dev-1&roomId=grp-1&memberEpoch=99", testControlToken, "127.0.0.1:50000", centerHdr, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for stale memberEpoch, got %d %s", rec.Code, rec.Body.String())
	}
	// GET /api/room-avatar/state hydrates scoped policy & drafts for verified identity only.
	stRec := doDeliveryReq(t, s, http.MethodGet, "/api/room-avatar/state?instanceId=inst-1&userId=u-1&projectId=proj-1&deviceId=dev-1&roomId=grp-1&memberEpoch=1", testControlToken, "127.0.0.1:50000", centerHdr, nil)
	if stRec.Code != http.StatusOK || !strings.Contains(stRec.Body.String(), `"dailyBudgetMicroUsd":2000`) || !strings.Contains(stRec.Body.String(), `"dr-1"`) {
		t.Fatalf("expected scoped state hydration with policy & draft, got %d %s", stRec.Code, stRec.Body.String())
	}
	if other := doDeliveryReq(t, s, http.MethodGet, "/api/room-avatar/state?instanceId=inst-1&userId=u-eve&projectId=proj-1&deviceId=dev-e&roomId=grp-1&memberEpoch=1", testControlToken, "127.0.0.1:50000", centerHdr, nil); other.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized user reading room-avatar state, got %d %s", other.Code, other.Body.String())
	}

	// 7. Center down MUST return 503 with NO local fallback!
	centerHTTP.Close()
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/room-avatar/summary-lease", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"projectId": "proj-1", "groupId": "grp-1", "topicId": "t-2", "rootEventId": "ev-2",
		"botId": "bot-a", "centerSessionToken": exDoc.SessionTok,
	}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when center down (no local fallback), got %d %s", rec.Code, rec.Body.String())
	}

	// 8. Restart persistence against same SQLite DB file.
	_ = db.Close()
	db2 := openTestSQLite(t, dbPath)
	defer db2.Close()
	s2 := New(Config{PublicPort: 0, Routes: "delivery", DataDir: dataDir, DeliveryControlToken: testControlToken})
	s2.db = db2
	s2.Delivery.Start(context.Background(), db2)
	if rec := doDeliveryReq(t, s2, http.MethodPost, "/api/room-avatar/budget/reserve", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "opId": "op-after-restart", "amountMicroUsd": 50,
	}); rec.Code != http.StatusConflict {
		t.Fatalf("expected unknown_hold to survive restart (409), got %d", rec.Code)
	}
	if rec := doDeliveryReq(t, s2, http.MethodPost, "/api/room-avatar/dispatch/preview", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": k, "groupId": "grp-1", "botId": "bot-a", "centerToken": exDoc.SessionTok,
		"draftId": "dr-3", "title": "After revoke", "sourceRef": "msg:grp-1:10",
	}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 after restart with center down, got %d %s", rec.Code, rec.Body.String())
	}
	if !s2.Delivery.p14.revokedSources["msg:grp-1:10"] {
		t.Fatalf("expected revoked source to survive restart in p14 state")
	}
}

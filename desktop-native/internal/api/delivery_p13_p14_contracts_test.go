package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestP13CenterDiscoverabilityDiscoverReceiptsAndPagination verifies Charlie's
// CenterClient aligns 1:1 with Echo's clusterserver routes:
//   - POST /v1/devices/discoverability
//   - GET  /v1/devices/discover?groupId=...
//   - GET  /v1/messages/receipts?groupId=...&seq=...
//   - POST /v1/messages/catchup (paginated hasMore + nextAfterSeq)
func TestP13CenterDiscoverabilityDiscoverReceiptsAndPagination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ctr_tok_1" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/devices/discoverability":
			var in struct {
				Discoverable bool `json:"discoverable"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "discoverable": in.Discoverable})
		case "/v1/devices/discover":
			gid := r.URL.Query().Get("groupId")
			if gid != "grp-1" {
				http.Error(w, "wrong groupId", http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"groupId": gid,
				"devices": []map[string]any{
					{"userId": "bob", "deviceId": "dev-bob-A", "lastSeenAt": "2026-12-30T10:00:00Z"},
				},
			})
		case "/v1/messages/receipts":
			if r.URL.Query().Get("groupId") != "grp-1" || r.URL.Query().Get("seq") != "7" {
				http.Error(w, "bad query", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"groupId": "grp-1",
				"seq":     7,
				"receipts": []map[string]any{
					{"userId": "bob", "deviceId": "dev-bob-A", "memberEpoch": 2, "delivered": true, "read": false},
				},
			})
		case "/v1/messages/catchup":
			var in struct {
				GroupID  string `json:"groupId"`
				AfterSeq int64  `json:"afterSeq"`
				Limit    int    `json:"limit"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.AfterSeq == 0 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true, "hasMore": true, "nextAfterSeq": 2,
					"messages": []map[string]any{
						{"seq": 1, "clientMsgId": "m1", "senderUser": "alice", "body": "a"},
						{"seq": 2, "clientMsgId": "m2", "senderUser": "alice", "body": "b"},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "hasMore": false, "nextAfterSeq": 3,
				"messages": []map[string]any{
					{"seq": 3, "clientMsgId": "m3", "senderUser": "bob", "body": "c"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cc, err := NewCenterClient([]string{srv.URL}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	cc.SetSession(&CenterSession{InstanceID: "inst-1", UserID: "alice", DeviceID: "dev-alice", SessionTok: "ctr_tok_1", MemberEpoch: 1})

	if okVal, err := cc.SetDiscoverability(context.Background(), true); err != nil || !okVal {
		t.Fatalf("SetDiscoverability failed: val=%v err=%v", okVal, err)
	}
	if _, err := cc.DiscoverGroupDevices(context.Background(), ""); err == nil {
		t.Fatal("DiscoverGroupDevices must reject empty groupId")
	}
	devs, err := cc.DiscoverGroupDevices(context.Background(), "grp-1")
	if err != nil || len(devs) != 1 || devs[0].UserID != "bob" || devs[0].DeviceID != "dev-bob-A" {
		t.Fatalf("DiscoverGroupDevices mismatch: devs=%+v err=%v", devs, err)
	}
	rcpts, err := cc.MessageReceipts(context.Background(), "grp-1", 7)
	if err != nil || len(rcpts) != 1 || !rcpts[0].Delivered || rcpts[0].Read || rcpts[0].MemberEpoch != 2 {
		t.Fatalf("MessageReceipts mismatch: rcpts=%+v err=%v", rcpts, err)
	}
	p1, err := cc.CatchUpPage(context.Background(), "grp-1", 0, 2)
	if err != nil || !p1.HasMore || p1.NextAfterSeq != 2 || len(p1.Messages) != 2 {
		t.Fatalf("CatchUpPage page 1 mismatch: %+v err=%v", p1, err)
	}
	p2, err := cc.CatchUpPage(context.Background(), "grp-1", p1.NextAfterSeq, 2)
	if err != nil || p2.HasMore || p2.NextAfterSeq != 3 || len(p2.Messages) != 1 {
		t.Fatalf("CatchUpPage page 2 mismatch: %+v err=%v", p2, err)
	}
}

// TestP14ServerGoStatePolicyDispatchAndP8VerifierFailClosed verifies Charlie's
// native delivery API client aligns 1:1 with Echo's server-go P12/P14 routes:
//   - POST /api/delivery/scopes (panelGrantVersion, dependsOnGroup, preparingCheckpoint)
//   - POST /api/room-avatar/policy
//   - GET  /api/room-avatar/state?instanceId=...&userId=...&deviceId=...&roomId=...
//   - POST /api/room-avatar/dispatch/preview (extended metadata fields)
//   - POST /api/room-avatar/candidates/approve-project (verificationEvidenceRef + 503 p8Verifier fail-closed)
func TestP14ServerGoStatePolicyDispatchAndP8VerifierFailClosed(t *testing.T) {
	var sawExtendedPreview bool
	var sawEvidenceRef string
	var sawRegFields bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(DeliveryControlHeader) != "ctrl-tok-p14" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/delivery/scopes":
			var req DeliveryRegisterScopeReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			sawRegFields = req.PanelGrantVersion == 5 && req.DependsOnGroup && !req.PreparingCheckpoint
			_ = json.NewEncoder(w).Encode(DeliveryRegisterScopeResp{WorkerSynced: true})
		case "/api/room-avatar/policy":
			var req P14RoomPolicyReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.GroupID != "room-1" || req.DailyBudgetMicroUSD != 2000000 || req.CenterToken != "ctr-tok-1" {
				http.Error(w, "bad policy body", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(P14RoomPolicyResp{OK: true, InstanceID: req.Key.InstanceID, GroupID: req.GroupID, Paused: req.Paused, UpdatedAt: "2026-12-30T10:00:00Z"})
		case "/api/room-avatar/state":
			if r.URL.Query().Get("roomId") != "room-1" || r.URL.Query().Get("userId") != "alice" ||
				r.URL.Query().Get("projectId") != "proj-1" || r.Header.Get("X-Alma-Center-Token") != "ctr-tok-1" {
				http.Error(w, "bad state query or missing center token", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(P14StateResp{
				OK:     true,
				RoomID: "room-1",
				Policy: &P14StatePolicyView{AllowMention: true, DailyBudgetMicroUSD: 2000000, MaxRequestMicroUSD: 500000, UpdatedAt: "2026-12-30T10:00:00Z"},
				Drafts: []P14StateDraftView{{DraftID: "dr-1", ProjectID: "proj-1", GroupID: "room-1", BotID: "bot-1", Title: "Ship metric", PreviewHash: "abc123", Status: "preview"}},
			})
		case "/api/room-avatar/dispatch/preview":
			var req P14DispatchPreviewReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			sawExtendedPreview = req.GroupID == "room-1" && req.BotID == "bot-1" && req.CenterToken == "ctr-tok-1" &&
				req.Assignee == "bob" && len(req.Dependencies) == 2 && req.DueAt == "2026-12-31T00:00:00Z" &&
				req.AcceptanceCriteria == "all tests green" && len(req.Attachments) == 1
			_ = json.NewEncoder(w).Encode(P14DispatchPreviewResp{OK: true, DraftID: req.DraftID, PreviewHash: "hash-ext-1"})
		case "/api/room-avatar/dispatch/confirm":
			var req P14DispatchConfirmReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.PanelSessionToken != "psess-1" || req.CenterToken != "ctr-tok-1" || req.GroupID != "room-1" || req.BotID != "bot-1" {
				http.Error(w, "missing confirm auth/scope fields", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(P14DispatchConfirmResp{OK: true, FormalTaskID: "ft-1", Receipt: "rcpt-1"})
		case "/api/room-avatar/candidates/approve-project":
			var req P14CandidateApproveProjectReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			sawEvidenceRef = req.VerificationEvidenceRef
			// Simulate backend p8Verifier not configured -> MUST return 503 and client MUST refuse!
			http.Error(w, "authoritative P8 approval verifier not configured", http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cl := &Client{
		Base:                 srv.URL,
		DeliveryControlToken: "ctrl-tok-p14",
		DeliveryControlBase:  srv.URL,
		HTTP:                 srv.Client(),
	}
	key := DeliveryScopeKey{InstanceID: "inst-1", UserID: "alice", ProjectID: "proj-1", DeviceID: "dev-1", MemberEpoch: 1}

	if _, err := cl.DeliveryRegisterScope(context.Background(), DeliveryRegisterScopeReq{
		Key: key, PanelGrantVersion: 5, DependsOnGroup: true, PreparingCheckpoint: false,
		GrantRef: "g.json", Mode: "assist", LeavePolicy: "accept_new",
	}); err != nil || !sawRegFields {
		t.Fatalf("DeliveryRegisterScope contract failed: saw=%v err=%v", sawRegFields, err)
	}

	polResp, err := cl.RoomAvatarSetPolicy(context.Background(), P14RoomPolicyReq{
		Key: key, GroupID: "room-1", CenterToken: "ctr-tok-1", AllowListen: true, AllowMention: true,
		DailyBudgetMicroUSD: 2000000, MaxRequestMicroUSD: 500000,
	})
	if err != nil || !polResp.OK || polResp.GroupID != "room-1" {
		t.Fatalf("RoomAvatarSetPolicy failed: %+v err=%v", polResp, err)
	}

	stResp, err := cl.RoomAvatarState(context.Background(), key, "room-1", "ctr-tok-1")
	if err != nil || !stResp.OK || stResp.Policy == nil || !stResp.Policy.AllowMention || len(stResp.Drafts) != 1 || stResp.Drafts[0].GroupID != "room-1" {
		t.Fatalf("RoomAvatarState failed: %+v err=%v", stResp, err)
	}

	prevResp, err := cl.RoomAvatarDispatchPreview(context.Background(), P14DispatchPreviewReq{
		Key: key, GroupID: "room-1", BotID: "bot-1", CenterToken: "ctr-tok-1",
		DraftID: "dr-1", Title: "Ship metric", SourceRef: "msg:room-1:5",
		Assignee: "bob", Dependencies: []string{"t1", "t2"}, DueAt: "2026-12-31T00:00:00Z",
		Acceptance: "all tests green", AcceptanceCriteria: "all tests green", Attachments: []string{"spec.md"},
	})
	if err != nil || !sawExtendedPreview || prevResp.PreviewHash != "hash-ext-1" {
		t.Fatalf("RoomAvatarDispatchPreview extended fields failed: saw=%v resp=%+v err=%v", sawExtendedPreview, prevResp, err)
	}

	confResp, err := cl.RoomAvatarDispatchConfirm(context.Background(), P14DispatchConfirmReq{
		DraftID: "dr-1", PreviewHash: prevResp.PreviewHash, Key: key, GroupID: "room-1", BotID: "bot-1",
		MemberEpoch: 1, CenterToken: "ctr-tok-1", PanelSessionToken: "psess-1",
	})
	if err != nil || !confResp.OK || confResp.FormalTaskID != "ft-1" || confResp.Receipt != "rcpt-1" {
		t.Fatalf("RoomAvatarDispatchConfirm failed: %+v err=%v", confResp, err)
	}

	passed := true
	_, err = cl.RoomAvatarCandidateApproveProject(context.Background(), P14CandidateApproveProjectReq{
		Key: key, CandidateID: "c1", SourceRef: "msg:room-1:5", AbstractedMethod: "Check schema manifest",
		VerificationEvidenceRef: "p8:proj-1:t1:v1:rec:r1:rev2:grant:g1:method:roots",
		IndependentlyPassed:     &passed,
	})
	if err == nil || !errors.Is(err, ErrDeliveryWorkerUnavailable) || !strings.Contains(sawEvidenceRef, "grant:g1") {
		t.Fatalf("p8Verifier unconfigured 503 MUST fail closed and transmit verificationEvidenceRef: ev=%q err=%v", sawEvidenceRef, err)
	}
}

// TestP14BotsRegistryAndStrictSummaryContract verifies Charlie's API client aligns 1:1
// with Echo's GET /api/room-avatar/bots and POST /api/room-avatar/summary contracts:
//   - GET /api/room-avatar/bots sends X-Alma-Delivery-Token + X-Alma-Center-Token + groupId
//   - POST /api/room-avatar/summary sends ONLY {key, groupId, botId, topicId, rootEventId, centerToken, operationId}
//     (strictly verified with json.Decoder.DisallowUnknownFields()).
func TestP14BotsRegistryAndStrictSummaryContract(t *testing.T) {
	var sawBotsQuery, sawSummaryStrict bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(DeliveryControlHeader) != "ctrl-tok-bots" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/room-avatar/bots":
			q := r.URL.Query()
			sawBotsQuery = q.Get("groupId") == "grp-1" && q.Get("userId") == "alice" &&
				q.Get("projectId") == "proj-1" && r.Header.Get("X-Alma-Center-Token") == "ctr-tok-1"
			bud := 2.5
			unsup := false
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"bots": []map[string]any{
					{"id": "alma", "slug": "alma", "name": "Alma Main", "model": "local-byok", "isDefault": true, "enabled": true, "dailyBudgetUsd": bud, "spentTodayUsd": 0.1},
					{"id": "sub-bot", "slug": "sub", "name": "Unadapted", "enabled": true, "providerSupported": unsup, "unsupportedReason": "subscription_not_adapted"},
				},
			})
		case "/api/room-avatar/summary":
			var strict struct {
				Key         DeliveryScopeKey `json:"key"`
				GroupID     string           `json:"groupId"`
				BotID       string           `json:"botId"`
				TopicID     string           `json:"topicId"`
				RootEventID string           `json:"rootEventId"`
				CenterToken string           `json:"centerToken"`
				OperationID string           `json:"operationId"`
			}
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&strict); err != nil {
				http.Error(w, "unknown or bad field: "+err.Error(), http.StatusBadRequest)
				return
			}
			sawSummaryStrict = strict.GroupID == "grp-1" && strict.BotID == "alma" &&
				strict.TopicID == "top-1" && strict.RootEventID == "ev-1" &&
				strict.CenterToken == "ctr-tok-1" && strict.OperationID == "op-sum-1"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":        "completed",
				"summary":       "Decision: add macro_f1 to evaluation pipeline.",
				"receipt":       "msg:inst-1:grp-1:9",
				"usageMicroUsd": 1500,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cl := &Client{
		Base:                 srv.URL,
		DeliveryControlToken: "ctrl-tok-bots",
		DeliveryControlBase:  srv.URL,
		HTTP:                 srv.Client(),
	}
	key := DeliveryScopeKey{InstanceID: "inst-1", UserID: "alice", ProjectID: "proj-1", DeviceID: "dev-1", MemberEpoch: 1}
	botsResp, err := cl.RoomAvatarListBots(context.Background(), key, "grp-1", "ctr-tok-1")
	if err != nil || !sawBotsQuery || len(botsResp.Bots) != 2 || !botsResp.Bots[0].IsProviderSupported() || botsResp.Bots[1].IsProviderSupported() {
		t.Fatalf("RoomAvatarListBots mismatch: saw=%v resp=%+v err=%v", sawBotsQuery, botsResp, err)
	}
	if botsResp.Bots[0].EffectiveDailyBudgetMicros() != 2_500_000 {
		t.Fatalf("expected EffectiveDailyBudgetMicros=2500000, got %d", botsResp.Bots[0].EffectiveDailyBudgetMicros())
	}

	sumResp, err := cl.RoomAvatarRunSummary(context.Background(), P14SummaryReq{
		Key: key, GroupID: "grp-1", BotID: "alma", TopicID: "top-1", RootEventID: "ev-1",
		CenterToken: "ctr-tok-1", OperationID: "op-sum-1",
	})
	if err != nil || !sawSummaryStrict || sumResp.Status != "completed" || sumResp.Receipt != "msg:inst-1:grp-1:9" || sumResp.UsageMicroUSD != 1500 {
		t.Fatalf("RoomAvatarRunSummary mismatch: saw=%v resp=%+v err=%v", sawSummaryStrict, sumResp, err)
	}
}

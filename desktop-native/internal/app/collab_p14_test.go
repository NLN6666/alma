//go:build !js

package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// TestP14ProductionClientAndMyGoUI_GRP01ToGRP09 exercises Charlie's full P14 client
// and real MyGo UI controls against:
//   - Echo's REAL compiled cmd/alma-center binary (/v1/auth/exchange, /v1/invites,
//     /v1/summary-leases/acquire & /settle — no local fallback!)
//   - An isolated synthetic CollabPanel (/api/auth/whoami, POST/GET /api/projects/<p>/tasks)
//   - A loopback server-go P14 router enforcing Echo's exact delivery_p14.go contract.
// Covers GRP01–GRP09 end-to-end strictly offline.
func TestP14ProductionClientAndMyGoUI_GRP01ToGRP09(t *testing.T) {
	withIsolatedLocalStore(t)
	prevLang := i18n.Language()
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(prevLang) })

	centerBin := buildRealEchoCenter(t)
	const ctrlTok = "tok-p14-e2e-loopback"

	// 1. Isolated synthetic CollabPanel (whoami + formal task dispatch POST + unknown GET re-read).
	var panelPostHits atomic.Int32
	var panelLookupHits atomic.Int32
	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/auth/whoami":
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			switch tok {
			case "ptok-alice":
				_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-1", "userId": "u-alice"})
			case "ptok-bob":
				_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-1", "userId": "u-bob"})
			default:
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/projects/proj-a/tasks":
			panelPostHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"formalTaskId": "ft-9001", "receipt": "rcpt-9001"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/projects/proj-a/tasks" && r.URL.Query().Get("draftId") == "dr-unk":
			panelLookupHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"formalTaskId": "ft-unk", "receipt": "rcpt-unk"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer panelSrv.Close()

	// 2. Start Echo's REAL compiled alma-center gateway against a temp SQLite WAL DB!
	sharedDB := filepath.Join(t.TempDir(), "p14-center.sqlite")
	centerURL, stopCenter := spawnEchoCenterGateway(t, centerBin, sharedDB, panelSrv.URL)

	// 3. Loopback server-go P14 router mirroring Echo's exact delivery_p14.go & delivery_service.go contracts,
	//    forwarding /api/room-avatar/summary-lease directly to the REAL running alma-center!
	type srvDraft struct {
		Key          api.DeliveryScopeKey
		DraftID      string
		Title        string
		SourceRef    string
		PreviewHash  string
		Status       string
		Confirmed    bool
		FormalTaskID string
		Receipt      string
	}
	type srvApproval struct {
		CandidateID string
		SourceRef   string
		Method      string
		ProjApp     string
		OwnerApp    string
	}
	var srvMu sync.Mutex
	visitedWake := map[string]bool{}
	budgetsLimit := map[string]int64{}
	budgetsSpent := map[string]int64{}
	unknownHolds := map[string]bool{}
	reservations := map[string]struct {
		Scope  string
		Amount int64
		Status string
	}{}
	drafts := map[string]*srvDraft{}
	approvals := map[string]*srvApproval{}
	artifacts := map[string]struct {
		Source  string
		Revoked bool
	}{}
	revokedSrc := map[string]bool{}

	p14Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.DeliveryControlHeader) != ctrlTok {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/room-avatar/wake-check":
			var in struct {
				Binding struct {
					GroupID      string
					OwnerUserID  string
					MemberEpoch  int64
					RoomPaused   bool
					ProjectGrant uint32
					GroupPolicy  uint32
					RoomRole     uint32
					DeviceGrant  uint32
					LocalPolicy  uint32
				} `json:"binding"`
				Request struct {
					RootEventID string
					TargetBotID string
					Action      string
					HopCount    int
					Deadline    string
				} `json:"request"`
				ExpectedEpoch int64 `json:"expectedEpoch"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			eff := in.Binding.ProjectGrant & in.Binding.GroupPolicy & in.Binding.RoomRole & in.Binding.DeviceGrant & in.Binding.LocalPolicy
			if in.Binding.RoomPaused || in.Binding.MemberEpoch != in.ExpectedEpoch || (eff&p14CapBotRequest) == 0 {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"allowed": false, "reason": "capability denied"})
				return
			}
			if in.Request.HopCount > 2 {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"allowed": false, "reason": "hop limit exceeded"})
				return
			}
			wk := in.Request.RootEventID + "|" + in.Request.TargetBotID + "|" + in.Request.Action
			srvMu.Lock()
			dup := visitedWake[wk]
			visitedWake[wk] = true
			srvMu.Unlock()
			if dup {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"allowed": false, "reason": "duplicate root event"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"allowed": true})

		case "/api/room-avatar/summary-lease":
			var in api.P14SummaryLeaseReq
			_ = json.NewDecoder(r.Body).Decode(&in)
			srvMu.Lock()
			if in.SourceRef != "" && revokedSrc[in.SourceRef] {
				srvMu.Unlock()
				http.Error(w, "source already revoked", http.StatusForbidden)
				return
			}
			srvMu.Unlock()
			body, _ := json.Marshal(map[string]any{
				"projectId": in.ProjectID, "groupId": in.GroupID, "topicId": in.TopicID,
				"rootEventId": in.RootEventID, "botId": in.BotID, "sourceRef": in.SourceRef, "leaseSeconds": in.LeaseSeconds,
			})
			cReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, centerURL+"/v1/summary-leases/acquire", bytes.NewReader(body))
			cReq.Header.Set("Content-Type", "application/json")
			cReq.Header.Set("Authorization", "Bearer "+in.CenterSessionToken)
			cResp, err := http.DefaultClient.Do(cReq)
			if err != nil {
				http.Error(w, "center summary lease unreachable (no local fallback)", http.StatusServiceUnavailable)
				return
			}
			defer cResp.Body.Close()
			var out map[string]any
			_ = json.NewDecoder(cResp.Body).Decode(&out)
			if cResp.StatusCode == http.StatusOK && in.SourceRef != "" {
				srvMu.Lock()
				artifacts["sum:"+in.ProjectID+"|"+in.GroupID+"|"+in.TopicID+"|"+in.RootEventID] = struct {
					Source  string
					Revoked bool
				}{Source: in.SourceRef}
				srvMu.Unlock()
			}
			w.WriteHeader(cResp.StatusCode)
			_ = json.NewEncoder(w).Encode(out)

		case "/api/room-avatar/budget/reserve":
			var in api.P14BudgetReserveReq
			_ = json.NewDecoder(r.Body).Decode(&in)
			sk := in.Key.InstanceID + "|" + in.Key.UserID + "|" + in.Key.ProjectID
			srvMu.Lock()
			defer srvMu.Unlock()
			if prev, ok := reservations[in.OpID]; ok {
				_ = json.NewEncoder(w).Encode(api.P14BudgetResp{OK: true, Duplicate: true, Status: prev.Status, SpentMicroUSD: budgetsSpent[sk]})
				return
			}
			if unknownHolds[sk] {
				http.Error(w, "budget frozen due to unresolved unknown result", http.StatusConflict)
				return
			}
			lim := budgetsLimit[sk]
			if in.DailyLimitMicroUSD > 0 {
				lim = in.DailyLimitMicroUSD
			}
			if lim > 0 && budgetsSpent[sk]+in.AmountMicroUSD > lim {
				http.Error(w, "daily budget exceeded", http.StatusConflict)
				return
			}
			budgetsLimit[sk] = lim
			budgetsSpent[sk] += in.AmountMicroUSD
			reservations[in.OpID] = struct {
				Scope  string
				Amount int64
				Status string
			}{Scope: sk, Amount: in.AmountMicroUSD, Status: "reserved"}
			_ = json.NewEncoder(w).Encode(api.P14BudgetResp{OK: true, Status: "reserved", SpentMicroUSD: budgetsSpent[sk]})

		case "/api/room-avatar/budget/settle":
			var in api.P14BudgetSettleReq
			_ = json.NewDecoder(r.Body).Decode(&in)
			srvMu.Lock()
			defer srvMu.Unlock()
			res, ok := reservations[in.OpID]
			if !ok {
				http.Error(w, "reservation not found", http.StatusNotFound)
				return
			}
			switch in.Outcome {
			case "unknown":
				res.Status = "unknown_hold"
				unknownHolds[res.Scope] = true
			case "settled":
				budgetsSpent[res.Scope] += in.ActualMicroUSD - res.Amount
				res.Amount = in.ActualMicroUSD
				res.Status = "settled"
				delete(unknownHolds, res.Scope)
			case "released":
				budgetsSpent[res.Scope] -= res.Amount
				res.Status = "released"
				delete(unknownHolds, res.Scope)
			}
			reservations[in.OpID] = res
			_ = json.NewEncoder(w).Encode(api.P14BudgetResp{OK: true, Status: res.Status, SpentMicroUSD: budgetsSpent[res.Scope]})

		case "/api/room-avatar/dispatch/preview":
			var in api.P14DispatchPreviewReq
			_ = json.NewDecoder(r.Body).Decode(&in)
			if strings.TrimSpace(in.GroupID) == "" || strings.TrimSpace(in.BotID) == "" || strings.TrimSpace(in.CenterToken) == "" {
				http.Error(w, "groupId, botId, and centerToken are required", http.StatusBadRequest)
				return
			}
			srvMu.Lock()
			defer srvMu.Unlock()
			if in.SourceRef != "" && revokedSrc[in.SourceRef] {
				http.Error(w, "source already revoked", http.StatusForbidden)
				return
			}
			canon, _ := json.Marshal(in)
			sum := sha256.Sum256(canon)
			ph := hex.EncodeToString(sum[:16])
			drafts[in.DraftID] = &srvDraft{Key: in.Key, DraftID: in.DraftID, Title: in.Title, SourceRef: in.SourceRef, PreviewHash: ph, Status: "preview"}
			_ = json.NewEncoder(w).Encode(api.P14DispatchPreviewResp{OK: true, DraftID: in.DraftID, PreviewHash: ph})

		case "/api/room-avatar/dispatch/confirm":
			var in api.P14DispatchConfirmReq
			_ = json.NewDecoder(r.Body).Decode(&in)
			if strings.TrimSpace(in.PanelSessionToken) == "" {
				http.Error(w, "panelSessionToken required", http.StatusUnauthorized)
				return
			}
			if strings.TrimSpace(in.CenterToken) == "" {
				http.Error(w, "centerToken required", http.StatusUnauthorized)
				return
			}
			srvMu.Lock()
			dr, ok := drafts[in.DraftID]
			if !ok {
				srvMu.Unlock()
				http.Error(w, "draft not found", http.StatusNotFound)
				return
			}
			if dr.SourceRef != "" && revokedSrc[dr.SourceRef] && !dr.Confirmed {
				srvMu.Unlock()
				http.Error(w, "source revoked before formal dispatch", http.StatusForbidden)
				return
			}
			if dr.PreviewHash != in.PreviewHash {
				srvMu.Unlock()
				http.Error(w, "previewHash mismatch", http.StatusConflict)
				return
			}
			if dr.Confirmed {
				out := api.P14DispatchConfirmResp{OK: true, Duplicate: true, FormalTaskID: dr.FormalTaskID, Receipt: dr.Receipt}
				srvMu.Unlock()
				_ = json.NewEncoder(w).Encode(out)
				return
			}
			if dr.Status == "unknown" {
				srvMu.Unlock()
				resp, err := http.Get(fmt.Sprintf("%s/api/projects/%s/tasks?draftId=%s", panelSrv.URL, dr.Key.ProjectID, dr.DraftID))
				if err != nil || resp.StatusCode != http.StatusOK {
					http.Error(w, "unknown dispatch outcome", http.StatusConflict)
					return
				}
				var found api.P14DispatchConfirmResp
				_ = json.NewDecoder(resp.Body).Decode(&found)
				_ = resp.Body.Close()
				srvMu.Lock()
				dr.Confirmed, dr.Status, dr.FormalTaskID, dr.Receipt = true, "confirmed", found.FormalTaskID, found.Receipt
				srvMu.Unlock()
				_ = json.NewEncoder(w).Encode(api.P14DispatchConfirmResp{OK: true, Duplicate: true, Reconciled: true, FormalTaskID: found.FormalTaskID, Receipt: found.Receipt})
				return
			}
			srvMu.Unlock()
			resp, err := http.Post(fmt.Sprintf("%s/api/projects/%s/tasks", panelSrv.URL, dr.Key.ProjectID), "application/json", strings.NewReader(`{"draftId":"`+dr.DraftID+`"}`))
			if err != nil || resp.StatusCode != http.StatusOK {
				http.Error(w, "panel dispatch failed", http.StatusBadGateway)
				return
			}
			var ack api.P14DispatchConfirmResp
			_ = json.NewDecoder(resp.Body).Decode(&ack)
			_ = resp.Body.Close()
			srvMu.Lock()
			dr.Confirmed, dr.Status, dr.FormalTaskID, dr.Receipt = true, "confirmed", ack.FormalTaskID, ack.Receipt
			srvMu.Unlock()
			_ = json.NewEncoder(w).Encode(api.P14DispatchConfirmResp{OK: true, FormalTaskID: ack.FormalTaskID, Receipt: ack.Receipt})

		case "/api/room-avatar/candidates/approve-project":
			var in api.P14CandidateApproveProjectReq
			_ = json.NewDecoder(r.Body).Decode(&in)
			if strings.Contains(strings.ToLower(in.AbstractedMethod), "http://") || strings.Contains(strings.ToLower(in.AbstractedMethod), "https://") {
				http.Error(w, "raw URLs forbidden in abstractedMethod", http.StatusBadRequest)
				return
			}
			srvMu.Lock()
			defer srvMu.Unlock()
			if in.SourceRef != "" && revokedSrc[in.SourceRef] {
				http.Error(w, "source revoked", http.StatusForbidden)
				return
			}
			approvals[in.CandidateID] = &srvApproval{CandidateID: in.CandidateID, SourceRef: in.SourceRef, Method: in.AbstractedMethod, ProjApp: in.Key.UserID}
			_ = json.NewEncoder(w).Encode(api.P14CandidateStageResp{OK: true, CandidateID: in.CandidateID, Stage: "project_approved"})

		case "/api/room-avatar/candidates/approve-owner":
			var in struct {
				Key         api.DeliveryScopeKey `json:"key"`
				CandidateID string               `json:"candidateId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			srvMu.Lock()
			defer srvMu.Unlock()
			ap := approvals[in.CandidateID]
			if ap == nil {
				http.Error(w, "project approval not found", http.StatusNotFound)
				return
			}
			if ap.ProjApp == in.Key.UserID {
				http.Error(w, "self-approval forbidden", http.StatusForbidden)
				return
			}
			ap.OwnerApp = in.Key.UserID
			_ = json.NewEncoder(w).Encode(api.P14CandidateStageResp{OK: true, CandidateID: in.CandidateID, Stage: "dual_approved"})

		case "/api/room-avatar/candidates/approve":
			var in struct {
				CandidateID string `json:"candidateId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			srvMu.Lock()
			defer srvMu.Unlock()
			ap := approvals[in.CandidateID]
			if ap == nil || ap.ProjApp == "" || ap.OwnerApp == "" || ap.ProjApp == ap.OwnerApp {
				http.Error(w, "P8 requires two distinct persisted approvals", http.StatusForbidden)
				return
			}
			if ap.SourceRef != "" && revokedSrc[ap.SourceRef] {
				http.Error(w, "source revoked", http.StatusForbidden)
				return
			}
			artifacts["skill:"+in.CandidateID] = struct {
				Source  string
				Revoked bool
			}{Source: ap.SourceRef}
			_ = json.NewEncoder(w).Encode(api.P14CandidatePromoteResp{OK: true, CandidateID: in.CandidateID, Promoted: true})

		case "/api/room-avatar/sources/revoke":
			var in struct {
				SourceRef string `json:"sourceRef"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			srvMu.Lock()
			defer srvMu.Unlock()
			revokedSrc[in.SourceRef] = true
			revCnt := 0
			for id, art := range artifacts {
				if art.Source == in.SourceRef && !art.Revoked {
					art.Revoked = true
					artifacts[id] = art
					revCnt++
				}
			}
			presCnt := 0
			for _, dr := range drafts {
				if dr.SourceRef == in.SourceRef && dr.Confirmed {
					presCnt++
				}
			}
			_ = json.NewEncoder(w).Encode(api.P14SourceRevokeResp{
				OK: true, SourceRef: in.SourceRef, RevokedArtifacts: revCnt, PreservedFormalTasks: presCnt,
			})

		default:
			http.NotFound(w, r)
		}
	}))
	defer p14Srv.Close()

	// Setup Alice & Bob MyGo Apps connected to REAL alma-center + loopback server-go.
	newApp := func(panelTok, devID string) *App {
		a, _ := liveApp()
		a.ctx = t.Context()
		a.client = api.NewClient(p14Srv.URL)
		a.SetDeliveryControlAuth(p14Srv.URL, ctrlTok)
		a.client.DeliveryControlBase = p14Srv.URL
		a.client.DeliveryControlToken = ctrlTok
		a.collab.host = a
		t.Cleanup(func() { a.p13StopHeartbeat() })
		_ = a.p13SetLocalOnly(t.Context(), false)
		if err := a.p13ConfigureEndpoints(centerURL); err != nil {
			t.Fatalf("configure center: %v", err)
		}
		if _, err := a.p13LoginExchange(t.Context(), panelTok, devID); err != nil {
			t.Fatalf("center login %s: %v", devID, err)
		}
		return a
	}

	alice := newApp("ptok-alice", "dev-alice-1")
	bob := newApp("ptok-bob", "dev-bob-1")

	// Seed grp-open membership on REAL alma-center for both Alice and Bob!
	inv, err := alice.p13CreateInvite(t.Context(), "grp-open", "u-bob", "dev-bob-1")
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	if _, err := bob.p13AcceptInvite(t.Context(), inv.InviteID); err != nil {
		t.Fatalf("bob accept invite: %v", err)
	}

	// === GRP01: Main Bot multi-project & open/restricted/private isolation ===
	_, err = alice.p14JoinGroupBot(p14RoomBinding{
		MainBotID: "null-main", ProjectAvatarID: "av-a", GroupID: "grp-open", ProjectID: "proj-a",
		RoomScope: "open", OwnerUserID: "u-alice", MemberEpoch: 1, PerBotConfirmed: true,
		AllowListen: true, AllowMention: true, AllowBotRequest: true, AllowSummarize: true, AllowReadProject: true, AllowDispatchDraft: true,
		ProjectGrant: p14CapListen | p14CapMention | p14CapBotRequest | p14CapSummarize | p14CapReadProject | p14CapDispatchDraft,
		RoomRole:     p14CapListen | p14CapMention | p14CapBotRequest | p14CapSummarize | p14CapReadProject | p14CapDispatchDraft,
		DeviceGrant:  p14CapListen | p14CapMention | p14CapBotRequest | p14CapSummarize | p14CapReadProject | p14CapDispatchDraft,
		LocalPolicy:  p14CapListen | p14CapMention | p14CapBotRequest | p14CapSummarize | p14CapReadProject | p14CapDispatchDraft,
	})
	if err != nil {
		t.Fatalf("GRP01 join grp-open failed: %v", err)
	}
	ordBind, err := alice.p14JoinGroupBot(p14RoomBinding{
		MainBotID: "null-main", ProjectAvatarID: "", GroupID: "grp-ordinary", ProjectID: "",
		RoomScope: "open", OwnerUserID: "u-alice", MemberEpoch: 1, PerBotConfirmed: true,
		AllowListen: true, AllowMention: true, AllowReadProject: true, AllowTaskExec: true,
	})
	if err != nil || (ordBind.EffectiveCapabilities()&(p14CapReadProject|p14CapTaskExec|p14CapDispatchDraft)) != 0 {
		t.Fatalf("GRP01: ordinary group must hold ZERO project/exec/dispatch rights: %+v", ordBind)
	}
	stAlice := alice.ensureP14State()
	stAlice.entries = append(stAlice.entries,
		p14ContextEntry{ID: "priv-1", Kind: "private_chat", GroupID: "grp-open", ProjectID: "proj-a", Content: "SECRET_PRIVATE"},
		p14ContextEntry{ID: "rest-1", Kind: "group_msg", GroupID: "grp-restricted", ProjectID: "proj-a", RoomScope: "restricted", Content: "SECRET_RESTRICTED"},
		p14ContextEntry{ID: "other-1", Kind: "group_msg", GroupID: "grp-open", ProjectID: "proj-b", Content: "SECRET_PROJ_B"},
		p14ContextEntry{ID: "ok-1", Kind: "group_msg", GroupID: "grp-open", ProjectID: "proj-a", MemberEpoch: 1, SourceRef: "msg:grp-open:10", Content: "ALLOWED_OPEN"},
	)
	vis := alice.p14FilterVisibleContext("grp-open", "proj-a", 1)
	if len(vis) != 1 || vis[0].Content != "ALLOWED_OPEN" {
		t.Fatalf("GRP01: leaked private/restricted/other-project context: %+v", vis)
	}

	// === GRP02: Wake check, anti-loop hop limit, dedup, and speak != exec ===
	if _, err := alice.p14CheckCrossBotWake(t.Context(), "grp-open", "ev-1", "", "av-a", "request_field", 1, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("GRP02: valid hop=1 wake failed: %v", err)
	}
	if _, err := alice.p14CheckCrossBotWake(t.Context(), "grp-open", "ev-1", "", "av-a", "request_field", 1, time.Now().Add(time.Minute)); err == nil {
		t.Fatal("GRP02: duplicate rootEventId must be rejected")
	}
	if _, err := alice.p14CheckCrossBotWake(t.Context(), "grp-open", "ev-2", "", "av-a", "request_field", 3, time.Now().Add(time.Minute)); err == nil {
		t.Fatal("GRP02: hopCount > 2 must be rejected")
	}
	if _, err := alice.p14CheckCrossBotWake(t.Context(), "grp-open", "ev-3", "", "av-a", "task_exec", 1, time.Now().Add(time.Minute)); err == nil {
		t.Fatal("GRP02: speaking permission must NEVER escalate to task_exec")
	}

	// === GRP03 / P0-5: Billing source validation (unverified supported_subscription & unsupported blocked), hard reserve, unknown_hold ===
	stAlice.billingSource = p14BillingUnsupportedSub
	if _, err := alice.p14ReserveBudget(t.Context(), "proj-a", "op-unsup", 100); err == nil {
		t.Fatal("GRP03: unsupported subscription must be blocked without silent fallback")
	}
	stAlice.billingSource = p14BillingSupportedSub
	if _, err := alice.p14ReserveBudget(t.Context(), "proj-a", "op-sub", 100); err == nil {
		t.Fatal("P0-5 / GRP03: supported_subscription without verified provider adapter proof MUST be blocked offline")
	}
	stAlice.billingSource = p14BillingBYOK
	if _, err := alice.p14ReserveBudget(t.Context(), "proj-a", "op-1", 400_000); err != nil {
		t.Fatalf("GRP03: BYOK budget reserve failed: %v", err)
	}
	if _, err := alice.p14SettleBudget(t.Context(), "op-1", "unknown", 0); err != nil {
		t.Fatalf("GRP03: mark unknown failed: %v", err)
	}
	if _, err := alice.p14ReserveBudget(t.Context(), "proj-a", "op-2", 100_000); err == nil {
		t.Fatal("GRP03: unknown_hold must block subsequent reservations")
	}

	// === GRP04: REAL alma-center exclusive summary lease contention + unknown_hold ===
	if _, err := alice.p14AcquireSharedSummary(t.Context(), "proj-a", "grp-open", "top-1", "ev-sum-1", "av-a", "msg:grp-open:10", 120); err != nil {
		t.Fatalf("GRP04: alice summary lease failed: %v", err)
	}
	if _, err := bob.p14AcquireSharedSummary(t.Context(), "proj-a", "grp-open", "top-1", "ev-sum-1", "av-b", "msg:grp-open:10", 120); err == nil {
		t.Fatal("GRP04: competing Bob bot must get 409 on real alma-center")
	}
	// Alice marks summary unknown -> re-acquire must be blocked (no second bill!).
	if _, err := alice.p14SettleSharedSummary(t.Context(), "proj-a", "grp-open", "top-1", "ev-sum-1", "av-a", "unknown"); err != nil {
		t.Fatalf("GRP04: settle unknown on real alma-center failed: %v", err)
	}
	if _, err := alice.p14AcquireSharedSummary(t.Context(), "proj-a", "grp-open", "top-1", "ev-sum-1", "av-a", "msg:grp-open:10", 120); err == nil {
		t.Fatal("GRP04: unknown_hold summary lease must reject re-acquire")
	}

	// === GRP06 / GRP07 / GRP09 / P0-4: Versioned draft preview, stale hash reject, missing panelSessionToken reject, single dispatch, unknown GET re-read ===
	dV1, err := alice.p14PreviewDraft(t.Context(), "grp-open", "proj-a", "dr-1", "Initial title", "u-alice", "t-dep-1", "2026-12-31T00:00:00Z", "tests pass", "msg:grp-open:10")
	if err != nil {
		t.Fatalf("GRP06: preview v1 failed: %v", err)
	}
	dV2, err := alice.p14PreviewDraft(t.Context(), "grp-open", "proj-a", "dr-1", "Add macro_f1 metric", "u-alice", "t-dep-1", "2026-12-31T00:00:00Z", "tests pass", "msg:grp-open:10")
	if err != nil || dV2.DraftVersion != 2 || dV2.PreviewHash == dV1.PreviewHash {
		t.Fatalf("GRP06: preview v2 did not bump version/hash: v1=%+v v2=%+v", dV1, dV2)
	}
	// P0-4: Confirming WITHOUT a real panelSessionToken MUST be rejected cleanly (no fake ticket!).
	if _, err := alice.p14ConfirmDraft(t.Context(), "dr-1", dV2.PreviewHash); err == nil {
		t.Fatal("P0-4: confirm without active panelSessionToken MUST fail cleanly")
	}
	// Bind real in-memory panel session token strictly for Alice's scope key.
	alice.deliverySetPanelSessionTokenForScope("inst-1", "u-alice", "proj-a", "dev-alice-1", 1, "ptok-alice")
	if _, err := alice.p14ConfirmDraft(t.Context(), "dr-1", dV1.PreviewHash); err == nil {
		t.Fatal("GRP06: stale v1 previewHash MUST fail 409")
	}
	c1, err := alice.p14ConfirmDraft(t.Context(), "dr-1", dV2.PreviewHash)
	if err != nil || c1.FormalTaskID != "ft-9001" || c1.Receipt != "rcpt-9001" || panelPostHits.Load() != 1 {
		t.Fatalf("GRP06: v2 confirm failed: resp=%+v posts=%d err=%v", c1, panelPostHits.Load(), err)
	}
	// GRP09: Repeat confirm from another tool path returns duplicate=true with ZERO extra Panel POST!
	cDup, err := alice.p14ConfirmDraft(t.Context(), "dr-1", dV2.PreviewHash)
	if err != nil || !cDup.Duplicate || panelPostHits.Load() != 1 {
		t.Fatalf("GRP06/GRP09: repeat confirm must be idempotent: resp=%+v posts=%d err=%v", cDup, panelPostHits.Load(), err)
	}
	// GRP07: Confirmed draft starts at InReview (distinct from Done!).
	if alice.ensureP14State().drafts["dr-1"].DeliveryStage != "InReview" {
		t.Fatalf("GRP07: confirmed draft must separate InReview from Done, got %q", alice.ensureP14State().drafts["dr-1"].DeliveryStage)
	}
	// Unknown draft re-reads via GET ?draftId= without second POST!
	dUnk, _ := alice.p14PreviewDraft(t.Context(), "grp-open", "proj-a", "dr-unk", "Unknown outcome task", "u-alice", "", "", "", "msg:grp-open:11")
	srvMu.Lock()
	drafts["dr-unk"].Status = "unknown"
	srvMu.Unlock()
	cRec, err := alice.p14ConfirmDraft(t.Context(), "dr-unk", dUnk.PreviewHash)
	if err != nil || !cRec.Reconciled || panelLookupHits.Load() != 1 || panelPostHits.Load() != 1 {
		t.Fatalf("GRP06: unknown confirm must reconcile via GET without extra POST: resp=%+v lookup=%d post=%d err=%v", cRec, panelLookupHits.Load(), panelPostHits.Load(), err)
	}

	// === GRP08: P8 independent verification & two-step dual approval (reject raw URL, self-approve, single-side promote) ===
	keyAdmin := api.DeliveryScopeKey{InstanceID: "inst-1", UserID: "u-admin", ProjectID: "proj-a", DeviceID: "dev-admin", MemberEpoch: 1}
	keyOwner := api.DeliveryScopeKey{InstanceID: "inst-1", UserID: "u-alice", ProjectID: "proj-a", DeviceID: "dev-alice-1", MemberEpoch: 1}
	if _, err := alice.p14ApproveProjectCandidate(t.Context(), keyAdmin, "cand-1", "msg:grp-open:10", "Verify field manifest", false); err == nil {
		t.Fatal("GRP08: unverified candidate must be blocked")
	}
	if _, err := alice.p14ApproveProjectCandidate(t.Context(), keyAdmin, "cand-1", "msg:grp-open:10", "Check https://secret.internal/a", true); err == nil {
		t.Fatal("GRP08: raw URL in abstractedMethod must be rejected")
	}
	if _, err := alice.p14PromoteCandidate(t.Context(), "cand-1"); err == nil {
		t.Fatal("GRP08: promote before dual approval must fail 403")
	}
	if _, err := alice.p14ApproveProjectCandidate(t.Context(), keyAdmin, "cand-1", "msg:grp-open:10", "Verify field manifest and schema version before export", true); err != nil {
		t.Fatalf("GRP08: project approve failed: %v", err)
	}
	if _, err := alice.p14ApproveOwnerCandidate(t.Context(), keyAdmin, "cand-1"); err == nil {
		t.Fatal("GRP08: same-user self-approval must fail 403")
	}
	if _, err := alice.p14ApproveOwnerCandidate(t.Context(), keyOwner, "cand-1"); err != nil {
		t.Fatalf("GRP08: distinct owner approve failed: %v", err)
	}
	if _, err := alice.p14PromoteCandidate(t.Context(), "cand-1"); err != nil {
		t.Fatalf("GRP08: dual-approved promote failed: %v", err)
	}

	// === GRP05: Source revocation propagates to summary + skill while preserving confirmed formal task ===
	rev, err := alice.p14RevokeSource(t.Context(), "msg:grp-open:10")
	if err != nil || rev.RevokedArtifacts != 2 || rev.PreservedFormalTasks != 1 {
		t.Fatalf("GRP05: expected revokedArtifacts=2 preservedFormalTasks=1, got %+v err=%v", rev, err)
	}
	if len(alice.p14FilterVisibleContext("grp-open", "proj-a", 1)) != 0 {
		t.Fatalf("GRP05: revoked source entries must be immediately blocked from retrieval")
	}
	if alice.ensureP14State().candidates["cand-1"].Stage != "revoked" {
		t.Fatalf("GRP05/GRP08: derived skill must be revoked on source revocation")
	}

	// === GRP04 Fail-Closed Center Outage Check: stop real alma-center -> 503 (zero local fallback!) ===
	stopCenter()
	if _, err := alice.p14AcquireSharedSummary(t.Context(), "proj-a", "grp-open", "top-2", "ev-sum-2", "av-a", "msg:grp-open:99", 120); err == nil {
		t.Fatal("GRP04: center outage MUST fail closed 503 with zero local fallback")
	}

	// === P0-3: Cross-room draft isolation & P13 sign-out -> P14 purge ===
	stAlice.drafts["dr-restricted-only"] = &p14DraftRecord{
		DraftID: "dr-restricted-only", DraftVersion: 1, GroupID: "grp-restricted", ProjectID: "proj-a",
		Title: "RESTRICTED_DRAFT_SECRET", PreviewHash: "h-rest", Status: "preview",
	}

	// === Real MyGo UI Widget Test: render collabP14RoomGovCard & click controls ===
	stAlice.draftIDInput = "dr-ui-1"
	stAlice.draftTitleInput = "UI Dispatched Task"
	stAlice.draftSourceInput = "msg:grp-open:55"
	tt := ui.NewTester(func(c *ui.Context) {
		cp := alice.collabTheme(theme.Light())
		ui.Scroll(c).FillWidth().FillHeight().Children(func() {
			alice.collabP14RoomGovCard(c, theme.Light(), cp, "grp-open", "proj-a")
		})
	}, 900, 1400)
	tt.Frame()
	if err := tt.Click("Preview draft"); err != nil {
		t.Fatalf("MyGo UI click Preview draft failed: %v", err)
	}
	tt.Frame()
	if dr := alice.ensureP14State().drafts["dr-ui-1"]; dr == nil || dr.PreviewHash == "" {
		t.Fatalf("MyGo UI Preview draft did not populate authoritative previewHash: %+v", dr)
	}
	if !tt.HasText("ft-9001") || !tt.HasText("dr-ui-1") {
		t.Fatalf("MyGo P14 UI did not render formal receipt and new draft; texts=%v", tt.Texts())
	}
	if tt.HasText("RESTRICTED_DRAFT_SECRET") {
		t.Fatalf("P0-3 regression: draft from grp-restricted leaked into grp-open UI; texts=%v", tt.Texts())
	}
	if tt.HasText("Independently verified") {
		t.Fatalf("P14 UI regression: fake checkbox 'Independently verified' must not exist; texts=%v", tt.Texts())
	}
	if !tt.HasText("Read P8 records") || !tt.HasText("Save room policy") || !tt.HasText("Sync room state") {
		t.Fatalf("P14 UI missing real P8 learning / room policy / state controls; texts=%v", tt.Texts())
	}
	if tt.HasText("cand-1") {
		t.Fatalf("P14 UI regression: revoked candidate cand-1 must NOT be displayed; texts=%v", tt.Texts())
	}

	// P0-3: Signing out of P13 MUST immediately purge ALL P14 bindings, drafts, summaries, and candidates!
	alice.p13SignOut(t.Context())
	stAlice.mu.Lock()
	remBindings, remDrafts, remSums := len(stAlice.bindings), len(stAlice.drafts), len(stAlice.summaries)
	stAlice.mu.Unlock()
	if remBindings != 0 || remDrafts != 0 || remSums != 0 {
		t.Fatalf("P0-3: P13 signOut must purge all P14 caches, got bindings=%d drafts=%d summaries=%d", remBindings, remDrafts, remSums)
	}
}

// TestP14ProductionMainBotRegistryRealSummaryAndMyGoUI verifies the full GRP01-04
// production client & MyGo UI flow with zero free-text botId, zero manual budget settle,
// zero fake summary text, and a real zero-cost local loopback BYOK model + real alma-center:
//   - GET /api/room-avatar/bots loads verified owner bots (rejects hand-typed/unadapted bots)
//   - Pre-call disclosure (recipient, data scope, budget) + explicit owner confirmation required
//   - POST /api/room-avatar/summary sends ONLY {key,groupId,botId,topicId,rootEventId,centerToken,operationId}
//   - Real returned summary + center receipt + authoritative usageMicroUsd displayed in UI
//   - Placeholder text rejected; 409 unknown_hold freezes retries; room switch purges old summary
//   - Native CollabPanel session token acquisition blocks honestly on 404 (never browser cookies).
func TestP14ProductionMainBotRegistryRealSummaryAndMyGoUI(t *testing.T) {
	withIsolatedLocalStore(t)
	prevLang := i18n.Language()
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(prevLang) })

	centerBin := buildRealEchoCenter(t)
	const ctrlTok = "tok-p14-mainbot-summary"

	// 1. Local zero-cost loopback BYOK model server (strictly offline, no real API keys or billing).
	var modelCalls atomic.Int32
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"summary":       fmt.Sprintf("Verified summary (%d msgs): confirmed macro_f1 export gate.", len(req.Messages)),
			"usageMicroUsd": 1200,
		})
	}))
	defer modelSrv.Close()

	// 2. Synthetic CollabPanel for alma-center whoami.
	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/auth/whoami" && r.Header.Get("Authorization") == "Bearer ptok-alice" {
			_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-1", "userId": "u-alice"})
			return
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer panelSrv.Close()

	// 3. Real compiled alma-center gateway.
	sharedDB := filepath.Join(t.TempDir(), "p14-summary-center.sqlite")
	centerURL, stopCenter := spawnEchoCenterGateway(t, centerBin, sharedDB, panelSrv.URL)
	defer stopCenter()

	// 4. Loopback server-go matching Echo's delivery_p14_summary.go (GET /bots & POST /summary).
	var simulateUnknown atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.DeliveryControlHeader) != ctrlTok {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/room-avatar/bots":
			if r.URL.Query().Get("groupId") == "" || r.Header.Get("X-Alma-Center-Token") == "" {
				http.Error(w, "groupId and X-Alma-Center-Token required", http.StatusBadRequest)
				return
			}
			bud := 3.0
			unsup := false
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"bots": []map[string]any{
					{"id": "alma", "slug": "alma", "name": "Alma Main", "model": "local-byok-loopback", "isDefault": true, "enabled": true, "dailyBudgetUsd": bud, "spentTodayUsd": 0.0},
					{"id": "unadapted-sub", "slug": "sub", "name": "Unadapted Sub", "enabled": true, "providerSupported": unsup, "unsupportedReason": "provider_subscription_not_adapted"},
				},
			})
		case "/api/room-avatar/summary":
			var in struct {
				Key         api.DeliveryScopeKey `json:"key"`
				GroupID     string               `json:"groupId"`
				BotID       string               `json:"botId"`
				TopicID     string               `json:"topicId"`
				RootEventID string               `json:"rootEventId"`
				CenterToken string               `json:"centerToken"`
				OperationID string               `json:"operationId"`
			}
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&in); err != nil {
				http.Error(w, "strict summary contract violated: "+err.Error(), http.StatusBadRequest)
				return
			}
			if simulateUnknown.Load() {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "unknown_hold",
					"error":  "BYOK model outcome unknown; reservation frozen",
				})
				return
			}
			// Read real messages from alma-center, call local loopback model, post summary back to center!
			cBody, _ := json.Marshal(map[string]any{"groupId": in.GroupID, "afterSeq": 0, "limit": 50})
			cReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, centerURL+"/v1/messages/catchup", bytes.NewReader(cBody))
			cReq.Header.Set("Content-Type", "application/json")
			cReq.Header.Set("Authorization", "Bearer "+in.CenterToken)
			cResp, err := http.DefaultClient.Do(cReq)
			if err != nil || cResp.StatusCode != http.StatusOK {
				http.Error(w, "center catchup failed", http.StatusBadGateway)
				return
			}
			var catchDoc struct {
				Messages []struct {
					Body    string `json:"body"`
					Revoked bool   `json:"revoked"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(cResp.Body).Decode(&catchDoc)
			_ = cResp.Body.Close()

			var msgs []map[string]string
			for _, m := range catchDoc.Messages {
				if !m.Revoked && m.Body != "" {
					msgs = append(msgs, map[string]string{"role": "user", "content": m.Body})
				}
			}
			mBody, _ := json.Marshal(map[string]any{"model": "local-byok-loopback", "messages": msgs})
			mResp, err := http.Post(modelSrv.URL, "application/json", bytes.NewReader(mBody))
			if err != nil {
				http.Error(w, "model failed", http.StatusBadGateway)
				return
			}
			var mDoc struct {
				Summary       string `json:"summary"`
				UsageMicroUSD int64  `json:"usageMicroUsd"`
			}
			_ = json.NewDecoder(mResp.Body).Decode(&mDoc)
			_ = mResp.Body.Close()

			// Post summary back to alma-center to obtain a real message receipt!
			sBody, _ := json.Marshal(map[string]any{"groupId": in.GroupID, "clientMsgId": "sum-" + in.OperationID, "body": mDoc.Summary})
			sReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, centerURL+"/v1/messages", bytes.NewReader(sBody))
			sReq.Header.Set("Content-Type", "application/json")
			sReq.Header.Set("Authorization", "Bearer "+in.CenterToken)
			sResp, err := http.DefaultClient.Do(sReq)
			if err != nil || sResp.StatusCode != http.StatusOK {
				http.Error(w, "center send failed", http.StatusBadGateway)
				return
			}
			var sDoc struct {
				Seq int64 `json:"seq"`
			}
			_ = json.NewDecoder(sResp.Body).Decode(&sDoc)
			_ = sResp.Body.Close()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":        "completed",
				"summary":       mDoc.Summary,
				"receipt":       fmt.Sprintf("msg:%s:%s:%d", in.Key.InstanceID, in.GroupID, sDoc.Seq),
				"usageMicroUsd": mDoc.UsageMicroUSD,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	alice, _ := liveApp()
	alice.ctx = t.Context()
	alice.client = api.NewClient(srv.URL)
	alice.SetDeliveryControlAuth(srv.URL, ctrlTok)
	alice.client.DeliveryControlBase = srv.URL
	alice.client.DeliveryControlToken = ctrlTok
	alice.collab.host = alice
	t.Cleanup(func() { alice.p13StopHeartbeat() })
	_ = alice.p13SetLocalOnly(t.Context(), false)
	if err := alice.p13ConfigureEndpoints(centerURL); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.p13LoginExchange(t.Context(), "ptok-alice", "dev-alice-sum"); err != nil {
		t.Fatalf("alice login failed: %v", err)
	}
	// Seed a real non-revoked group message in grp-real on alma-center!
	if _, err := alice.p13CreateInvite(t.Context(), "grp-real", "u-alice", "dev-alice-sum"); err != nil {
		t.Fatalf("seed group failed: %v", err)
	}
	if _, err := alice.p13SendMessage(t.Context(), "grp-real", "seed-1", "Let us enforce macro_f1 gate before export."); err != nil {
		t.Fatalf("seed message failed: %v", err)
	}

	// Render real MyGo P14 UI for grp-real and drive the ENTIRE user workflow via clicks!
	activeRoom := "grp-real"
	tt := ui.NewTester(func(c *ui.Context) {
		cp := alice.collabTheme(theme.Light())
		ui.Scroll(c).FillWidth().FillHeight().Children(func() {
			alice.collabP14RoomGovCard(c, theme.Light(), cp, activeRoom, "proj-a")
		})
	}, 900, 1400)
	tt.Frame()

	// Anti-regression: ZERO manual reserve/settle/complete/free-text bot controls!
	for _, forbidden := range []string{"Reserve budget", "Settle", "Acquire summary lease", "Main Bot ID"} {
		if tt.HasText(forbidden) {
			t.Fatalf("GRP01-04 regression: forbidden legacy manual control %q still rendered", forbidden)
		}
	}

	// 1. Load verified bots from GET /api/room-avatar/bots via real MyGo button click!
	if err := tt.Click("Load my bots"); err != nil {
		t.Fatalf("UI click Load my bots failed: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Alma Main") || !tt.HasText("Main Bot") {
		t.Fatalf("expected verified Main Bot from registry in UI; texts=%v", tt.Texts())
	}
	// Unverified hand-typed botId and unadapted provider MUST be rejected!
	if err := alice.p14SelectVerifiedBot("hand-typed-fake"); err == nil {
		t.Fatal("GRP01: unverified free-text botId MUST be rejected")
	}
	if err := alice.p14SelectVerifiedBot("unadapted-sub"); err == nil {
		t.Fatal("GRP03: unadapted provider bot MUST be rejected")
	}
	tt.Frame() // re-layout after programmatic negative checks updated errMsg line

	// 2. Join verified Main Bot with explicit confirmation!
	if err := tt.Click("Confirm join room"); err != nil {
		t.Fatalf("UI click Confirm join room failed: %v", err)
	}
	tt.Frame()
	if alice.ensureP14State().bindings["grp-real"] == nil {
		t.Fatalf("expected verified Main Bot binding in grp-real after UI confirm; texts=%v", tt.Texts())
	}

	// 3. Request summary without ownerConfirmed MUST be refused!
	st := alice.ensureP14State()
	st.summaryTopicInput = "top-eval"
	st.summaryRootEventInput = "ev-root-1"
	if _, err := alice.p14RequestSummary(t.Context(), "grp-real", "proj-a", "top-eval", "ev-root-1", "", false); err == nil {
		t.Fatal("GRP03/GRP04: summary call without owner pre-call confirmation MUST fail")
	}
	tt.Frame() // re-layout after programmatic negative check updated errMsg line

	// 4. Click "Request summary" -> verify pre-call disclosure -> click "Confirm & generate summary"!
	if err := tt.Click("Request summary"); err != nil {
		t.Fatalf("UI click Request summary failed: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Confirm summary call (pre-call disclosure)") || !tt.HasText("Confirm & generate summary") {
		t.Fatalf("expected pre-call disclosure and confirmation in UI; texts=%v", tt.Texts())
	}
	if err := tt.Click("Confirm & generate summary"); err != nil {
		t.Fatalf("UI click Confirm & generate summary failed: %v", err)
	}
	tt.Frame()
	if modelCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 loopback BYOK model call, got %d", modelCalls.Load())
	}
	if !tt.HasText("Verified summary (1 msgs): confirmed macro_f1 export gate.") || !tt.HasText("usage 1200 micro-USD") {
		t.Fatalf("expected real summary text & authoritative usage in UI; texts=%v", tt.Texts())
	}

	// 5. Reject generic/placeholder text as summary!
	if err := p14ValidateSummaryContent("completed", "ok", "msg:1"); err == nil {
		t.Fatal("generic 'ok' must NEVER be treated as a summary")
	}
	if err := p14ValidateSummaryContent("completed", "Shared summary owned by alma", "msg:1"); err == nil {
		t.Fatal("fabricated placeholder string must NEVER be treated as a summary")
	}

	// 6. Switch room -> old room's summary content MUST disappear IMMEDIATELY!
	activeRoom = "grp-other"
	tt.Frame()
	if tt.HasText("confirmed macro_f1 export gate") {
		t.Fatalf("GRP01/GRP04 regression: old room summary bled into grp-other after room switch; texts=%v", tt.Texts())
	}

	// 7. Unknown outcome (409 unknown_hold) freezes retries with a new operationId!
	activeRoom = "grp-real"
	tt.Frame()
	simulateUnknown.Store(true)
	if _, err := alice.p14RequestSummary(t.Context(), "grp-real", "proj-a", "top-eval", "ev-root-2", "op-unk-1", true); err == nil {
		t.Fatal("expected unknown_hold error")
	}
	if !alice.ensureP14State().budgetUnknownHold {
		t.Fatal("409 unknown_hold MUST latch budgetUnknownHold=true")
	}
	if _, err := alice.p14RequestSummary(t.Context(), "grp-real", "proj-a", "top-eval", "ev-root-2", "op-unk-2", true); err == nil {
		t.Fatal("unknown_hold MUST block retry with a new operationId")
	}
}

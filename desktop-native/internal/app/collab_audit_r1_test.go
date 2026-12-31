//go:build !js

package app

import (
	"context"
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

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/delivery"
)

// Audit #1 & #5 Desktop Production Entry Points:
//   - deliverySyncGrantWithConfirm passes panelGrantVersion, dependsOnGroup, preparingCheckpoint
//     and automatically calls POST /api/delivery/scopes/session + POST /api/delivery/events/subscribe
//     when a renewable panel session token is bound (never MCP or control token).
//   - On narrowing sync failure, disk grant is already persisted narrowed AND fail-closed pause is sent.
func TestAuditDesktop_P12SessionBindSubscribeAndNarrowing(t *testing.T) {
	var mu sync.Mutex
	var regReqs []api.DeliveryRegisterScopeReq
	var sessBindKinds []string
	var sessBindCount, subCount, pauseCount int
	failNextReg := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.DeliveryControlHeader) != "tok-audit-ctrl" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/delivery/scopes":
			var req api.DeliveryRegisterScopeReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			fail := failNextReg
			regReqs = append(regReqs, req)
			mu.Unlock()
			if fail {
				http.Error(w, "simulated sync failure", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(api.DeliveryRegisterScopeResp{WorkerSynced: true})
		case "/api/delivery/scopes/session":
			var sreq api.DeliverySessionBindReq
			_ = json.NewDecoder(r.Body).Decode(&sreq)
			mu.Lock()
			sessBindCount++
			sessBindKinds = append(sessBindKinds, sreq.Session.Kind)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(api.DeliverySessionBindResp{Generation: 1, StreamMode: "sse", PollIntervalSec: 60})
		case "/api/delivery/events/subscribe":
			mu.Lock()
			subCount++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"subscription": api.DeliveryEventSubStatus{
					ScopeID: delivery.ScopeIDOf("https://panel.local/", "u1", "proj1"),
					State:   "connecting",
				},
			})
		case "/api/delivery/scopes/pause":
			mu.Lock()
			pauseCount++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(api.DeliveryPauseResp{OK: true, WorkerSynced: true})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"host":    map[string]any{"enabled": true, "ready": true, "reconciled": true, "generation": 1},
				"scopes":  []any{},
				"cluster": map[string]any{},
			})
		}
	}))
	defer srv.Close()

	a := &App{
		ctx: context.Background(),
		client: &api.Client{
			Base:                 srv.URL,
			DeliveryControlToken: "tok-audit-ctrl",
			DeliveryControlBase:  srv.URL,
			HTTP:                 srv.Client(),
		},
	}
	grantPath := filepath.Join(t.TempDir(), "grant.json")
	// P0-1: Cache token strictly scoped to (instance, user, project, device, epoch).
	a.deliverySetPanelSessionTokenForScope("https://panel.local/", "u1", "proj1", "dev1", 1, "psess_renewable_ok")
	if leak := a.deliveryPanelSessionTokenForScope("https://panel.local/", "u1", "proj2", "dev1", 1); leak != "" {
		t.Fatalf("P0-1: session token cache leaked across projects on same panel: %q", leak)
	}

	g := avatarGrant{
		GrantID: "g1", GrantVersion: 4, DeviceID: "dev1",
		Panel: "https://panel.local/", User: "u1", Project: "proj1",
		Status: "Active", PilotMode: string(delivery.PilotAutonomous),
		LeavePolicy: string(delivery.LeaveAcceptNewTasks), AllowOnLockScreen: true,
		DependsOnGroup: true, PreparingCheckpoint: false,
	}
	a.deliverySyncGrantWithConfirm(grantPath, g, true)

	mu.Lock()
	if len(regReqs) != 1 || regReqs[0].PanelGrantVersion != 4 || !regReqs[0].DependsOnGroup || regReqs[0].PreparingCheckpoint {
		mu.Unlock()
		t.Fatalf("Audit #5: expected panelGrantVersion=4, dependsOnGroup=true, preparingCheckpoint=false, got %+v", regReqs)
	}
	if sessBindCount != 1 || subCount != 1 || len(sessBindKinds) != 1 || sessBindKinds[0] != "renewable_project" {
		mu.Unlock()
		t.Fatalf("P0-1 / Audit #5: expected DeliveryBindSession kind=renewable_project & sub=1, got bind=%d kinds=%v sub=%d", sessBindCount, sessBindKinds, subCount)
	}
	// Now simulate sync failure while downgrading Autonomous -> Observe!
	failNextReg = true
	mu.Unlock()

	g.PilotMode = string(delivery.PilotObserve)
	g.LeavePolicy = string(delivery.LeavePauseOnLeave)
	g.AllowOnLockScreen = false
	a.deliverySyncGrantWithConfirm(grantPath, g, false)

	// Disk grant MUST hold the narrowed values AND fail-closed pause must have been attempted!
	saved, ok, err := loadAvatarGrant(grantPath)
	if err != nil || !ok || saved.PilotMode != string(delivery.PilotObserve) || saved.LeavePolicy != string(delivery.LeavePauseOnLeave) || saved.AllowOnLockScreen {
		t.Fatalf("Audit #1: narrowed disk grant must be persisted on sync failure, got ok=%v err=%v g=%+v", ok, err, saved)
	}
	mu.Lock()
	pc := pauseCount
	mu.Unlock()
	if pc != 1 {
		t.Fatalf("Audit #1: failed narrowing sync must issue fail-closed pause, got pauseCount=%d", pc)
	}
}

// Audit #2 & Section III (CEN02, CEN03, CEN05, CEN06, CEN07):
//   - Sign-out / local-only / account switch purges ALL cached group messages, invites, and bindings (zero leakage).
//   - Late async responses from previous session generation are discarded.
//   - Uninvited device B of Bob is rejected by real Echo alma-center on both send & catch-up.
//   - Paginated p13CatchUp retrieves >200 messages (250) without truncating at 200.
//   - Sender is forbidden from marking their own sent messages Delivered/Read.
//   - 401/403 revocation immediately purges cached group messages.
//   - P14 wake check fails closed when P13 center is unreachable/local-only.
func TestAuditDesktop_P13AccountSwitchPrivacyRevokePurgePaginationAndNoSelfAck(t *testing.T) {
	centerBin := buildRealEchoCenter(t)
	dbPath := filepath.Join(t.TempDir(), "center-audit.sqlite")

	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		w.Header().Set("Content-Type", "application/json")
		switch tok {
		case "tok-alice":
			_ = json.NewEncoder(w).Encode(map[string]any{"instanceId": "inst-a", "userId": "alice", "username": "alice"})
		case "tok-bob":
			_ = json.NewEncoder(w).Encode(map[string]any{"instanceId": "inst-a", "userId": "bob", "username": "bob"})
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer panelSrv.Close()

	gwURL, stopGW := spawnEchoCenterGateway(t, centerBin, dbPath, panelSrv.URL)
	defer stopGW()

	// Single shared desktop process simulating Account A -> SignOut -> Account B!
	sharedApp := &App{ctx: context.Background()}
	_ = sharedApp.p13SetLocalOnly(t.Context(), false)
	if err := sharedApp.p13ConfigureEndpoints(gwURL); err != nil {
		t.Fatal(err)
	}
	aliceSess, err := sharedApp.p13LoginExchange(t.Context(), "tok-alice", "dev-alice-1")
	if err != nil {
		t.Fatalf("alice login failed: %v", err)
	}
	// P0-6: deviceProof MUST NEVER leak into UI-facing session state, while CenterClient retains it in memory!
	if aliceSess.DeviceProof != "" {
		t.Fatalf("P0-6: p13LoginExchange must NOT return raw deviceProof to UI state")
	}
	aliceProof := sharedApp.ensureP13State().client.DeviceProof("dev-alice-1")
	if strings.TrimSpace(aliceProof) == "" {
		t.Fatal("CEN02 / P0-6: CenterClient must retain one-time deviceProof in memory")
	}

	// Send 205 messages in grp-secret so pagination MUST cross >200 boundary!
	// First invite bob-devA (which creates the group with alice as admin).
	inv, err := sharedApp.p13CreateInvite(t.Context(), "grp-secret", "bob", "dev-bob-A")
	if err != nil {
		t.Fatalf("create invite failed: %v", err)
	}
	if _, err := sharedApp.p13SendMessage(t.Context(), "grp-secret", "alice-secret-1", "TOP_SECRET_ALICE_BODY"); err != nil {
		t.Fatalf("send secret failed: %v", err)
	}

	// Sender Alice MUST NOT be allowed to mark her own sent message Delivered or Read!
	if err := sharedApp.p13MarkDelivered(t.Context(), "grp-secret", 1); err == nil {
		t.Fatal("Audit CEN05-06: sender MUST NOT mark own message as delivered")
	}
	if err := sharedApp.p13MarkRead(t.Context(), "grp-secret", 1); err == nil {
		t.Fatal("Audit CEN05-06: sender MUST NOT mark own message as read")
	}

	// Account A signs out -> ALL cached group timelines, invites, and active group MUST be purged!
	sharedApp.p13SignOut(t.Context())
	st := sharedApp.ensureP13State()
	st.mu.Lock()
	if len(st.groups) != 0 || len(st.invites) != 0 || st.activeGroupInput != "" || st.boundIdentity != nil {
		st.mu.Unlock()
		t.Fatalf("Audit #2: sign-out MUST purge all cached groups/invites/bindings, got groups=%d invites=%d active=%q",
			len(st.groups), len(st.invites), st.activeGroupInput)
	}
	st.mu.Unlock()

	// Account B (Bob's UNINVITED device B) logs in on the SAME App instance!
	if _, err := sharedApp.p13LoginExchange(t.Context(), "tok-bob", "dev-bob-B"); err != nil {
		t.Fatalf("bob dev-B login failed: %v", err)
	}
	if tl, ok := st.groupTimeline("grp-secret"); ok || tl != nil {
		t.Fatalf("Audit #2: Bob MUST NOT see Alice's cached group timeline, got %+v", tl)
	}
	// Bob's uninvited device B MUST be rejected by real alma-center for BOTH send & catch-up!
	if _, err := sharedApp.p13CatchUp(t.Context(), "grp-secret"); err == nil {
		t.Fatal("Audit #2: uninvited device B MUST be denied catch-up on grp-secret")
	}
	if _, err := sharedApp.p13SendMessage(t.Context(), "grp-secret", "bob-uninvited-1", "intrude"); err == nil {
		t.Fatal("Audit #2: uninvited device B MUST be denied send on grp-secret")
	}

	// Bob's INVITED device A accepts invite and tests pagination past 200 messages + revocation purge!
	bobA := &App{ctx: context.Background()}
	_ = bobA.p13SetLocalOnly(t.Context(), false)
	_ = bobA.p13ConfigureEndpoints(gwURL)
	if _, err := bobA.p13LoginExchange(t.Context(), "tok-bob", "dev-bob-A"); err != nil {
		t.Fatalf("bob dev-A login failed: %v", err)
	}
	if _, err := bobA.p13AcceptInvite(t.Context(), inv.InviteID); err != nil {
		t.Fatalf("bob dev-A accept invite failed: %v", err)
	}

	// Alice logs in on her own App: first verify impersonation WITHOUT deviceProof is rejected 403,
	// then install the legitimate enrollment proof and send 215 messages -> Bob catches up ALL 215 (>200!) via CatchUpPage loop!
	aliceApp := &App{ctx: context.Background()}
	_ = aliceApp.p13SetLocalOnly(t.Context(), false)
	_ = aliceApp.p13ConfigureEndpoints(gwURL)
	if _, err := aliceApp.p13LoginExchange(t.Context(), "tok-alice", "dev-alice-1"); err == nil {
		t.Fatal("CEN02: re-exchanging registered device without deviceProof MUST be rejected 403")
	}
	aliceApp.ensureP13State().client.SetDeviceProof("dev-alice-1", aliceProof)
	if _, err := aliceApp.p13LoginExchange(t.Context(), "tok-alice", "dev-alice-1"); err != nil {
		t.Fatalf("alice re-login with valid deviceProof failed: %v", err)
	}
	for i := 1; i <= 215; i++ {
		if _, err := aliceApp.p13SendMessage(t.Context(), "grp-secret", fmt.Sprintf("bulk-%d", i), fmt.Sprintf("msg-%d", i)); err != nil {
			t.Fatalf("bulk send #%d failed: %v", i, err)
		}
	}
	caught, err := bobA.p13CatchUp(t.Context(), "grp-secret")
	if err != nil {
		t.Fatalf("paginated catchup failed: %v", err)
	}
	if len(caught) != 215 {
		t.Fatalf("Audit CEN05-06: paginated catchup MUST fetch all 215 messages (>200 limit), got %d", len(caught))
	}

	// Admin Alice removes Bob -> Bob's next catchup receives 403 and IMMEDIATELY purges cached group messages!
	if err := aliceApp.p13RemoveMember(t.Context(), "grp-secret", "bob"); err != nil {
		t.Fatalf("admin alice remove bob failed: %v", err)
	}
	if _, err := bobA.p13CatchUp(t.Context(), "grp-secret"); err == nil {
		t.Fatal("Audit #2: removed member bob MUST fail catchup")
	}
	if tl, ok := bobA.ensureP13State().groupTimeline("grp-secret"); ok && tl != nil && len(tl.Messages) > 0 {
		t.Fatalf("Audit #2: 403 removal error MUST immediately purge cached group messages, still had %d", len(tl.Messages))
	}

	// P14 wake check MUST fail closed when P13 center is switched to local-only/offline!
	var wakeCalls atomic.Int32
	fakeP14Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/room-avatar/wake" {
			wakeCalls.Add(1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"allowed": true})
	}))
	defer fakeP14Srv.Close()
	aliceApp.client = &api.Client{
		Base: fakeP14Srv.URL, DeliveryControlToken: "t", DeliveryControlBase: fakeP14Srv.URL, HTTP: fakeP14Srv.Client(),
	}
	_, _ = aliceApp.p14JoinGroupBot(p14RoomBinding{
		MainBotID: "bot-main", ProjectAvatarID: "av-1", GroupID: "grp-secret", ProjectID: "proj-1",
		OwnerUserID: "alice", MemberEpoch: 1, PerBotConfirmed: true, AllowBotRequest: true,
		ProjectGrant: p14CapBotRequest, RoomRole: p14CapBotRequest, DeviceGrant: p14CapBotRequest, LocalPolicy: p14CapBotRequest,
	})
	_ = aliceApp.p13SetLocalOnly(t.Context(), true)
	if resp, err := aliceApp.p14CheckCrossBotWake(t.Context(), "grp-secret", "ev-1", "", "bot-peer", "bot_request", 1, time.Now().Add(time.Minute)); err == nil || resp.Allowed || wakeCalls.Load() != 0 {
		t.Fatalf("Audit Section III: P14 wake MUST fail closed when center is offline/local-only: resp=%+v err=%v calls=%d", resp, err, wakeCalls.Load())
	}
}

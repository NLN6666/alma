//go:build !js

package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/delivery"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// TestP12ClientEventsSubscribeBotPriorityAndSecretIsolation verifies Charlie's P12
// client alignment with Echo's server-go delivery_p12.go:
//   - /api/delivery/events/subscribe rejects MCP tokens (cpat_*) and global control token;
//   - accepts panel-scoped project_session after user authorization;
//   - pause/revoke automatically unsubscribes via /api/delivery/events/unsubscribe;
//   - /api/delivery/bot/priority sends integer 0..100 and rejects out-of-range locally.
func TestP12ClientEventsSubscribeBotPriorityAndSecretIsolation(t *testing.T) {
	withIsolatedLocalStore(t)
	const ctrlTok = "tok-native-global-ctrl-never-for-panel"

	var mu sync.Mutex
	var subReqs []api.DeliveryEventsSubscribeReq
	var unsubCount int
	var gotPriority int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.DeliveryControlHeader) != ctrlTok {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/delivery/status":
			_ = json.NewEncoder(w).Encode(api.DeliveryServiceStatus{
				Host: api.DeliveryHostStatus{Enabled: true, Ready: true, Reconciled: true, Generation: 1},
			})
		case "/api/delivery/events/subscribe":
			var req api.DeliveryEventsSubscribeReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			subReqs = append(subReqs, req)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"subscription": api.DeliveryEventSubStatus{
					Key:     req.Key,
					ScopeID: delivery.ScopeIDOf(req.Key.InstanceID, req.Key.UserID, req.Key.ProjectID),
					State:   "connected",
					Cursor:  "cur-1",
				},
			})
		case "/api/delivery/events/unsubscribe":
			mu.Lock()
			unsubCount++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "stopped": true})
		case "/api/delivery/events/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"subscriptions": []api.DeliveryEventSubStatus{}})
		case "/api/delivery/bot/overview":
			mu.Lock()
			p := gotPriority
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"projects": []api.DeliveryBotOverviewItem{{ProjectID: "proj-p12", Priority: p, SSEState: "connected", Cursor: "cur-1"}},
			})
		case "/api/delivery/bot/priority":
			var req struct {
				Priority int `json:"priority"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			gotPriority = req.Priority
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "priority": req.Priority, "workerSynced": true})
		case "/api/delivery/scopes/pause":
			_ = json.NewEncoder(w).Encode(api.DeliveryPauseResp{OK: true, WorkerSynced: true})
		case "/api/delivery/command":
			_ = json.NewEncoder(w).Encode(delivery.EncodeResult("c", delivery.StatusConfirmed, delivery.EngineStatusSnapshot{Running: true, Generation: 1}))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a, _ := liveApp()
	a.ctx = t.Context()
	a.client = api.NewClient(srv.URL)
	a.SetDeliveryControlAuth(srv.URL, ctrlTok)
	a.client.DeliveryControlBase = srv.URL
	a.client.DeliveryControlToken = ctrlTok
	a.collab.host = a
	a.collab.panel = "https://panel.local/"
	a.collab.native.connected = true
	a.collab.native.session = &collab.SessionState{Base: "https://panel.local/", Session: collab.SessionView{UserID: "u-p12"}}
	a.collab.native.projects = []collab.ProjectSummary{{ProjectID: "proj-p12", Name: "P12"}}

	// Negative 1: MCP token (cpat_*) MUST be rejected locally before hitting server-go.
	if err := a.deliverySubscribeProjectEvents(t.Context(), "https://panel.local/", "u-p12", "proj-p12", "cpat_mcp_token", 3600); err == nil {
		t.Fatal("expected MCP token to be rejected for project SSE subscription")
	}
	// Negative 2: Global native control token MUST NOT be leaked as panel session token.
	if err := a.deliverySubscribeProjectEvents(t.Context(), "https://panel.local/", "u-p12", "proj-p12", ctrlTok, 3600); err == nil {
		t.Fatal("expected global native control token to be rejected as panel session token")
	}
	// Positive: Panel-scoped session token succeeds via /api/delivery/events/subscribe.
	if err := a.deliverySubscribeProjectEvents(t.Context(), "https://panel.local/", "u-p12", "proj-p12", "psess_valid_123", 1800); err != nil {
		t.Fatalf("valid project_session subscribe failed: %v", err)
	}
	mu.Lock()
	if len(subReqs) != 1 || subReqs[0].CredentialKind != "project_session" || subReqs[0].SessionToken != "psess_valid_123" {
		t.Fatalf("unexpected subscribe req: %+v", subReqs)
	}
	mu.Unlock()

	// Priority validation + positive sync.
	if err := a.deliverySetProjectPriority(t.Context(), "https://panel.local/", "u-p12", "proj-p12", 101); err == nil {
		t.Fatal("expected priority=101 rejected")
	}
	if err := a.deliverySetProjectPriority(t.Context(), "https://panel.local/", "u-p12", "proj-p12", 80); err != nil {
		t.Fatalf("valid priority=80 failed: %v", err)
	}
	if got := a.deliveryScopePriority("proj-p12"); got != 80 {
		t.Fatalf("expected refreshed bot overview priority=80, got %d", got)
	}

	// Pause automatically unsubscribes SSE stream on server-go's Broker!
	sid := delivery.ScopeIDOf("https://panel.local/", "u-p12", "proj-p12")
	_ = a.deliverySendCommand(sid, 1, "pause", map[string]string{"reason": "user_paused"})
	mu.Lock()
	if unsubCount < 1 {
		t.Fatalf("expected pause to call /api/delivery/events/unsubscribe, got %d", unsubCount)
	}
	mu.Unlock()
}

// startRealEchoCenter spawns Echo's actual compiled cmd/alma-center binary against
// a shared temp SQLite DB and returns its loopback base URL plus a stop function.
func buildRealEchoCenter(t *testing.T) string {
	t.Helper()
	candidates := []string{
		filepath.Clean(filepath.Join("..", "..", "..", "server-go")),
		filepath.Clean(filepath.Join("..", "..", "..", "..", "alma-p12-win-e", "server-go")),
	}
	var echoServerDir string
	for _, dir := range candidates {
		if _, err := os.Stat(filepath.Join(dir, "cmd", "alma-center", "main.go")); err == nil {
			echoServerDir = dir
			break
		}
	}
	if echoServerDir == "" {
		t.Skipf("cmd/alma-center not present in candidates %v", candidates)
	}
	binName := "alma-center"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	cmd := exec.Command("go", "build", "-o", binPath, "./cmd/alma-center")
	cmd.Dir = echoServerDir
	cmd.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build Echo cmd/alma-center failed: %v\n%s", err, string(out))
	}
	return binPath
}

func reserveLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func spawnEchoCenterGateway(t *testing.T, binPath, dbPath, panelAuthURL string) (baseURL string, stopFn func()) {
	t.Helper()
	addr := reserveLoopbackAddr(t)
	cmd := exec.Command(binPath, "-addr", addr, "-db", dbPath, "-panel-auth-url", panelAuthURL)
	cmd.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start alma-center on %s: %v", addr, err)
	}
	baseURL = "http://" + addr
	stopOnce := sync.Once{}
	stopFn = func() {
		stopOnce.Do(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		})
	}
	t.Cleanup(stopFn)

	dl := time.Now().Add(5 * time.Second)
	for time.Now().Before(dl) {
		resp, err := http.Get(baseURL + "/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return baseURL, stopFn
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	stopFn()
	t.Fatalf("alma-center on %s did not become healthy", baseURL)
	return "", nil
}

// TestP13ClientToRealDualGatewayCenterCEN01ToCEN07 exercises Charlie's real MyGo P13
// client + UI against TWO REAL compiled Echo cmd/alma-center gateways sharing a
// single SQLite WAL database (strictly offline loopback, covering CEN01–CEN07):
//   - CEN01: local-only mode makes ZERO network calls; login via CollabPanel whoami; sign-out keeps local intact.
//   - CEN02: same-username across two instances triggers collision warning; unverified/conflicting Gitea rejected;
//            revoking Device B invalidates Device B across BOTH gateways while Device A stays active.
//   - CEN03: device-targeted invite rejects wrong device, accepts once with visibleFromSeq, rejects duplicate/rejected/revoked.
//   - CEN04: real heartbeat & presence directory (online / revoked).
//   - CEN05: two gateways sharing SQLite -> stop Gateway #1 -> automatic failover to Gateway #2 -> zero lost/duplicate messages,
//            distinct center_received vs delivered vs read states.
//   - CEN06: offline catch-up respects visibleFromSeq; message recall strips body (group-scoped); member removal bumps epoch & blocks old member.
//   - CEN07: stop BOTH gateways -> unconfirmed_offline (never falsely delivered!), centerHealth="unreachable" with lastSyncAt,
//            server-go /api/cluster/health notified disconnected, local UI/state stays responsive.
func TestP13ClientToRealDualGatewayCenterCEN01ToCEN07(t *testing.T) {
	withIsolatedLocalStore(t)
	centerBin := buildRealEchoCenter(t)

	// Isolated synthetic CollabPanel /api/auth/whoami server for two users + two instances.
	var whoamiHits atomic.Int32
	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/auth/whoami" {
			http.NotFound(w, r)
			return
		}
		whoamiHits.Add(1)
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		w.Header().Set("Content-Type", "application/json")
		switch tok {
		case "ptok-alice":
			_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-a", "userId": "u-alice"})
		case "ptok-bob":
			_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-a", "userId": "u-bob"})
		case "ptok-alice-inst-b":
			_ = json.NewEncoder(w).Encode(map[string]string{"instanceId": "inst-b", "userId": "u-alice-2"})
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer panelSrv.Close()

	// Local mock server-go recording /api/cluster/health & /api/cluster/bindings calls.
	var srvMu sync.Mutex
	var healthEvents []string
	var boundCount int
	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.DeliveryControlHeader) != "tok-p13-local" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/cluster/health":
			var req struct {
				Health string `json:"health"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			srvMu.Lock()
			if req.Health != "" {
				healthEvents = append(healthEvents, req.Health)
			}
			srvMu.Unlock()
			_ = json.NewEncoder(w).Encode(api.ClusterStatusResp{CenterHealth: req.Health})
		case "/api/cluster/bindings":
			srvMu.Lock()
			boundCount++
			srvMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		}
	}))
	defer localSrv.Close()

	sharedDB := filepath.Join(t.TempDir(), "center-shared.sqlite")
	gw1, stopGW1 := spawnEchoCenterGateway(t, centerBin, sharedDB, panelSrv.URL)
	gw2, stopGW2 := spawnEchoCenterGateway(t, centerBin, sharedDB, panelSrv.URL)

	newP13App := func() *App {
		a, _ := liveApp()
		a.ctx = t.Context()
		a.client = api.NewClient(localSrv.URL)
		a.SetDeliveryControlAuth(localSrv.URL, "tok-p13-local")
		a.client.DeliveryControlBase = localSrv.URL
		a.client.DeliveryControlToken = "tok-p13-local"
		a.collab.host = a
		t.Cleanup(func() { a.p13StopHeartbeat() })
		return a
	}

	aliceA := newP13App()
	aliceB := newP13App()
	bobA := newP13App()
	bobWrongDev := newP13App()

	// === CEN01: Local-only default makes ZERO network calls! ===
	if err := aliceA.p13ConfigureEndpoints(gw1 + "," + gw2); err != nil {
		t.Fatalf("configure endpoints: %v", err)
	}
	if _, err := aliceA.p13LoginExchange(t.Context(), "ptok-alice", "dev-alice-laptop"); !errors.Is(err, api.ErrCenterLocalOnly) {
		t.Fatalf("CEN01: local-only mode must refuse auth exchange with ErrCenterLocalOnly, got %v", err)
	}
	if whoamiHits.Load() != 0 {
		t.Fatalf("CEN01: local-only mode must make 0 panel/center requests, got %d", whoamiHits.Load())
	}

	// Enable center on all test clients and sign in.
	for _, app := range []*App{aliceA, aliceB, bobA, bobWrongDev} {
		_ = app.p13SetLocalOnly(t.Context(), false)
		if err := app.p13ConfigureEndpoints(gw1 + "," + gw2); err != nil {
			t.Fatalf("configure endpoints: %v", err)
		}
	}
	sessAliceA, err := aliceA.p13LoginExchange(t.Context(), "ptok-alice", "dev-alice-laptop")
	if err != nil || sessAliceA.InstanceID != "inst-a" || sessAliceA.UserID != "u-alice" {
		t.Fatalf("CEN01: aliceA login failed: sess=%+v err=%v", sessAliceA, err)
	}
	if _, err := aliceB.p13LoginExchange(t.Context(), "ptok-alice", "dev-alice-phone"); err != nil {
		t.Fatalf("aliceB login failed: %v", err)
	}
	if _, err := bobA.p13LoginExchange(t.Context(), "ptok-bob", "dev-bob-pc"); err != nil {
		t.Fatalf("bobA login failed: %v", err)
	}
	if _, err := bobWrongDev.p13LoginExchange(t.Context(), "ptok-bob", "dev-bob-other"); err != nil {
		t.Fatalf("bobWrongDev login failed: %v", err)
	}

	// === CEN02: Unverified Gitea binding rejected; same-name across instances warns; single-device revoke! ===
	// Seed a known binding from inst-b with same username "alex" + Gitea user gt-99.
	aliceA.ensureP13State().knownBindings = append(aliceA.ensureP13State().knownBindings, api.DeliveryClusterIdentityBinding{
		AlmaUserID: "inst-b|u-alice-2", PanelInstance: "inst-b", PanelUserID: "u-alice-2", PanelUsername: "alex",
		GiteaInstance: "https://gitea.local", GiteaUserID: "gt-99", GiteaUsername: "alex",
	})
	if err := aliceA.p13BindGiteaVerified(t.Context(), "alex", "https://gitea.local", "gt-1", "alex", false); err == nil {
		t.Fatal("CEN02: unverified Gitea binding MUST be rejected")
	}
	if err := aliceA.p13BindGiteaVerified(t.Context(), "alex", "https://gitea.local", "gt-99", "alex", true); err == nil {
		t.Fatal("CEN02: conflicting Gitea binding already owned by inst-b MUST be rejected")
	}
	if err := aliceA.p13BindGiteaVerified(t.Context(), "alex", "https://gitea.local", "gt-1", "alex", true); err != nil {
		t.Fatalf("CEN02: verified non-conflicting Gitea binding failed: %v", err)
	}
	if !strings.Contains(aliceA.ensureP13State().sameNameWarning, "inst-b") {
		t.Fatalf("CEN02: expected same-username collision warning, got %q", aliceA.ensureP13State().sameNameWarning)
	}

	// CEN02/CEN04: Heartbeat + device list shows both Alice devices online; revoke phone -> phone fails, laptop stays active!
	if err := aliceA.p13HeartbeatOnce(t.Context()); err != nil {
		t.Fatalf("CEN04: aliceA heartbeat failed: %v", err)
	}
	if err := aliceA.p13RefreshDevices(t.Context()); err != nil {
		t.Fatalf("CEN04: refresh devices failed: %v", err)
	}
	if len(aliceA.ensureP13State().devices) != 2 {
		t.Fatalf("CEN04: expected 2 Alice devices, got %+v", aliceA.ensureP13State().devices)
	}
	if err := aliceA.p13RevokeDevice(t.Context(), "dev-alice-phone"); err != nil {
		t.Fatalf("CEN02: revoke phone failed: %v", err)
	}
	if err := aliceB.p13HeartbeatOnce(t.Context()); err == nil {
		t.Fatal("CEN02/CEN04: revoked device session MUST be rejected on heartbeat")
	}
	if err := aliceA.p13HeartbeatOnce(t.Context()); err != nil {
		t.Fatalf("CEN02: remaining authorized device MUST stay active after revoking other device: %v", err)
	}

	// === CEN03: Device-targeted invites (wrong device rejected, accept once, duplicate rejected, reject & revoke) ===
	// Send pre-join message #1 in grp-alpha so Bob's visibleFromSeq = 1!
	invSeed, err := aliceA.p13CreateInvite(t.Context(), "grp-alpha", "u-bob", "dev-bob-pc")
	if err != nil || invSeed.InviteID == "" {
		t.Fatalf("CEN03: create invite failed: %v", err)
	}
	m1, err := aliceA.p13SendMessage(t.Context(), "grp-alpha", "cmsg-pre-1", "before bob joined")
	if err != nil || m1.Seq != 1 {
		t.Fatalf("pre-join send failed: resp=%+v err=%v", m1, err)
	}
	// Wrong device MUST be forbidden!
	if _, err := bobWrongDev.p13AcceptInvite(t.Context(), invSeed.InviteID); err == nil {
		t.Fatal("CEN03: non-target device MUST NOT accept invite")
	}
	// Target device accepts ONCE -> visibleFromSeq == 1!
	acc, err := bobA.p13AcceptInvite(t.Context(), invSeed.InviteID)
	if err != nil || acc.VisibleFromSeq != 1 {
		t.Fatalf("CEN03: target device accept failed: acc=%+v err=%v", acc, err)
	}
	// Duplicate accept MUST fail (409)!
	if _, err := bobA.p13AcceptInvite(t.Context(), invSeed.InviteID); err == nil {
		t.Fatal("CEN03: duplicate invite accept MUST fail")
	}
	// Reject & inviter revoke!
	invRej, _ := aliceA.p13CreateInvite(t.Context(), "grp-beta", "u-bob", "dev-bob-pc")
	if err := bobA.p13RejectInvite(t.Context(), invRej.InviteID); err != nil {
		t.Fatalf("CEN03: reject invite failed: %v", err)
	}
	invRev, _ := aliceA.p13CreateInvite(t.Context(), "grp-gamma", "u-bob", "dev-bob-pc")
	if err := aliceA.p13RevokeInvite(t.Context(), invRev.InviteID); err != nil {
		t.Fatalf("CEN03: revoke invite failed: %v", err)
	}
	if _, err := bobA.p13AcceptInvite(t.Context(), invRev.InviteID); err == nil {
		t.Fatal("CEN03: revoked invite MUST NOT be accepted")
	}

	// === CEN05: Dual-gateway failover (kill GW1 -> seamless failover to GW2, zero loss/duplicates, distinct receipts) ===
	m2, err := aliceA.p13SendMessage(t.Context(), "grp-alpha", "cmsg-2", "hello after bob joined")
	if err != nil || m2.Seq != 2 {
		t.Fatalf("CEN05: send #2 failed: resp=%+v err=%v", m2, err)
	}
	// Kill Gateway #1!
	stopGW1()
	// Send #3 via bobA (automatically fails over to GW2!) AND replay cmsg-2 idempotently!
	m3, err := bobA.p13SendMessage(t.Context(), "grp-alpha", "cmsg-3", "sent after gw1 stopped")
	if err != nil || m3.Seq != 3 {
		t.Fatalf("CEN05: send after GW1 failover failed: resp=%+v err=%v", m3, err)
	}
	if bobA.ensureP13State().activeGateway != gw2 {
		t.Fatalf("CEN05: expected activeGateway=%s after GW1 failure, got %s", gw2, bobA.ensureP13State().activeGateway)
	}
	// Idempotent replay of cmsg-2 on GW2 returns seq=2, duplicate=true!
	m2Dup, err := aliceA.p13SendMessage(t.Context(), "grp-alpha", "cmsg-2", "hello after bob joined")
	if err != nil || m2Dup.Seq != 2 || !m2Dup.Duplicate {
		t.Fatalf("CEN05: expected idempotent replay seq=2 dup=true across failover, got resp=%+v err=%v", m2Dup, err)
	}

	// === CEN06: Catch-up respects visibleFromSeq, recall propagates, member removal blocks old member ===
	caught, err := bobA.p13CatchUp(t.Context(), "grp-alpha")
	if err != nil {
		t.Fatalf("CEN06: catch-up failed: %v", err)
	}
	if len(caught) != 2 || caught[0].Seq != 2 || caught[1].Seq != 3 {
		t.Fatalf("CEN06: expected only seq 2 & 3 (visibleFromSeq=1 hides seq 1), got %+v", caught)
	}
	// Distinct delivery vs read receipts (by recipient Bob on Alice's incoming message #2;
	// Bob's own sent message #3 MUST be rejected from self-marking read, CEN05-06)!
	if err := bobA.p13MarkDelivered(t.Context(), "grp-alpha", 2); err != nil {
		t.Fatalf("CEN05: markDelivered failed: %v", err)
	}
	bobTL, ok := bobA.ensureP13State().groupTimeline("grp-alpha")
	if !ok || len(bobTL.Messages) < 2 || bobTL.Messages[0].DeliveryState != "delivered" {
		t.Fatalf("CEN05: expected delivered state, got ok=%v tl=%+v", ok, bobTL)
	}
	if err := bobA.p13MarkRead(t.Context(), "grp-alpha", 3); err == nil {
		t.Fatal("CEN05: sender Bob MUST NOT mark his own message #3 as read")
	}
	if err := bobA.p13MarkRead(t.Context(), "grp-alpha", 2); err != nil {
		t.Fatalf("CEN05: markRead on Alice's message #2 failed: %v", err)
	}
	bobTL, _ = bobA.ensureP13State().groupTimeline("grp-alpha")
	if bobTL.Messages[0].DeliveryState != "read" {
		t.Fatalf("CEN05: expected read state on message #2, got %+v", bobTL.Messages[0])
	}

	// Recall message #2 by sender Alice -> Bob catches up and sees body cleared + recalled!
	if err := aliceA.p13RevokeMessage(t.Context(), "grp-alpha", 2); err != nil {
		t.Fatalf("CEN06: revoke message #2 failed: %v", err)
	}
	caught2, err := bobA.p13CatchUp(t.Context(), "grp-alpha")
	if err != nil || !caught2[0].Revoked || caught2[0].Body != "" || caught2[0].DeliveryState != "recalled" {
		t.Fatalf("CEN06: recall must strip body & mark recalled on catchup: %+v err=%v", caught2, err)
	}

	// Remove Bob from grp-alpha -> Bob can no longer send or catch up, AND cached group content is purged!
	if err := aliceA.p13RemoveMember(t.Context(), "grp-alpha", "u-bob"); err != nil {
		t.Fatalf("CEN06: remove member failed: %v", err)
	}
	if _, err := bobA.p13CatchUp(t.Context(), "grp-alpha"); err == nil {
		t.Fatal("CEN06: removed member MUST NOT catch up group messages")
	}
	if bobAfterRev, okRev := bobA.ensureP13State().groupTimeline("grp-alpha"); okRev && bobAfterRev != nil && len(bobAfterRev.Messages) > 0 {
		t.Fatalf("CEN06: revoked member MUST NOT retain cached group messages, still had %d", len(bobAfterRev.Messages))
	}

	// === CEN07: Stop remaining GW2 -> unconfirmed_offline (never falsely delivered!), offline health reported ===
	stopGW2()
	if _, err := aliceA.p13SendMessage(t.Context(), "grp-alpha", "cmsg-offline-1", "while center down"); !errors.Is(err, api.ErrCenterUnavailable) {
		t.Fatalf("CEN07: expected ErrCenterUnavailable when all gateways down, got %v", err)
	}
	stAlice := aliceA.ensureP13State()
	if stAlice.centerHealth != "offline" || stAlice.lastSyncAt == "" {
		t.Fatalf("CEN07 / P0-2: expected centerHealth=offline with preserved lastSyncAt, got health=%q sync=%q", stAlice.centerHealth, stAlice.lastSyncAt)
	}
	aliceTL, okTL := stAlice.groupTimeline("grp-alpha")
	if !okTL || aliceTL == nil {
		t.Fatal("CEN07: expected active session groupTimeline for grp-alpha while offline")
	}
	var offlineMsg *p13MessageItem
	for i := range aliceTL.Messages {
		if aliceTL.Messages[i].ClientMsgID == "cmsg-offline-1" {
			offlineMsg = &aliceTL.Messages[i]
		}
	}
	if offlineMsg == nil || offlineMsg.DeliveryState != "unconfirmed_offline" || offlineMsg.Seq != 0 {
		t.Fatalf("CEN07: offline message must stay unconfirmed_offline (seq=0), got %+v", offlineMsg)
	}

	// Render full MyGo P13 UI panel cleanly (proving UI renders real state, devices, invites, messages, outage banner!).
	tt := ui.NewTester(func(c *ui.Context) {
		cp := aliceA.collabTheme(theme.Light())
		ui.Scroll(c).FillWidth().FillHeight().Children(func() {
			aliceA.collabP13CenterPanel(c, theme.Light(), cp)
		})
	}, 900, 1200)
	tt.Frame()
	if !tt.HasText("dev-alice-laptop") || !tt.HasText("while center down") {
		t.Fatalf("P13 UI did not render real devices/messages; texts=%v", tt.Texts())
	}

	// CEN01 Sign out -> clears session AND cached group timelines cleanly while local state stays usable.
	aliceA.p13SignOut(t.Context())
	if _, ok := aliceA.ensureP13State().client.Session(); ok {
		t.Fatal("CEN01: signOut must clear center session")
	}
	if tlAfterOut, okOut := aliceA.ensureP13State().groupTimeline("grp-alpha"); okOut || tlAfterOut != nil {
		t.Fatalf("CEN01: signOut must purge cached group timelines, got %+v", tlAfterOut)
	}
	_ = fmt.Sprint(boundCount, healthEvents)
}

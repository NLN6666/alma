//go:build !js

package app

import (
	"encoding/json"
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
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/delivery"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func withIsolatedLocalStore(t *testing.T) {
	t.Helper()
	old := cvLocalPath
	local := filepath.Join(t.TempDir(), "local.json")
	cvLocalPath = func() string { return local }
	t.Cleanup(func() { cvLocalPath = old })
}

type syntheticForegroundCall struct {
	ProjectID string
	Active    bool
}

type syntheticServerControls struct {
	hostReady      atomic.Bool
	workerSynced   atomic.Bool
	approvalHits   atomic.Int32
	recapReadHits  atomic.Int32
	fgMu           sync.Mutex
	fgCalls        []syntheticForegroundCall
}

// newSyntheticServerGoDelivery mirrors Echo's server-go/internal/server/delivery_service.go
// + unified commander contract (/api/delivery/scopes/approval, /api/delivery/scopes/recap-read,
// health-only anonymous /api/delivery/status, workerSynced on pause/register, X-Alma-Delivery-Token).
func newSyntheticServerGoDelivery(t *testing.T, token string) (*httptest.Server, *delivery.Engine, *delivery.Store, *syntheticServerControls) {
	t.Helper()
	st, err := delivery.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng, err := delivery.NewEngine(delivery.EngineConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	ctrl := &syntheticServerControls{}
	ctrl.hostReady.Store(true)
	ctrl.workerSynced.Store(true)
	scopeVersions := make(map[string]int64)

	mux := http.NewServeMux()
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Origin") != "" || r.Header.Get("Cookie") != "" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"browser headers forbidden"}`))
			return false
		}
		if r.Header.Get(api.DeliveryControlHeader) != token {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"delivery control auth required"}`))
			return false
		}
		return true
	}
	mux.HandleFunc("/api/delivery/status", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		ready := ctrl.hostReady.Load()
		userQ := strings.TrimSpace(r.URL.Query().Get("userId"))
		instQ := strings.TrimSpace(r.URL.Query().Get("instanceId"))
		var scopes []api.DeliveryAuthScope
		// P0-5: Anonymous /api/delivery/status returns health-only!
		if userQ != "" {
			snap := eng.StatusSnapshotForIdentity(instQ, userQ)
			for _, sc := range snap.Scopes {
				fgCount := 0
				if sc.InForeground {
					fgCount = 1
				}
				scopes = append(scopes, api.DeliveryAuthScope{
					Key:             api.DeliveryScopeKey{InstanceID: sc.Panel, UserID: sc.User, ProjectID: sc.Project, DeviceID: sc.DeviceID, MemberEpoch: 1},
					GrantVersion:    sc.GrantVersion,
					Generation:      sc.Generation,
					Mode:            string(sc.PilotMode),
					LeavePolicy:     string(sc.LeavePolicy),
					LockScreenAllow: sc.AllowOnLockScreen,
					ManualPaused:    sc.ExplicitlyPaused,
					Revoked:         sc.AuthState == "revoked",
					RemotePending:   sc.PendingRevokeSync,
					ForegroundCount: fgCount,
				})
			}
		}
		_ = json.NewEncoder(w).Encode(api.DeliveryServiceStatus{
			Host:   api.DeliveryHostStatus{Enabled: ready, Ready: ready, Generation: eng.Generation()},
			Scopes: scopes,
			Cluster: api.ClusterStatusResp{
				LocalOnly:    false,
				CenterHealth: "connected",
				LastSyncAt:   "2026-12-30T12:00:00Z",
				BindingCount: 0,
				DeviceCount:  1,
				InviteCount:  0,
				MemberCount:  2,
			},
		})
	})
	mux.HandleFunc("/api/delivery/scopes", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		var req api.DeliveryRegisterScopeReq
		_ = json.NewDecoder(r.Body).Decode(&req)
		sid := delivery.ScopeIDOf(req.Key.InstanceID, req.Key.UserID, req.Key.ProjectID)
		target := delivery.NormalizePilotMode(req.Mode)
		confirmed := req.UserConfirmed && strings.TrimSpace(req.ConfirmSummary) == "confirm:"+req.Mode
		if prev, ok := st.Snapshot().Scopes[sid]; ok {
			if delivery.PilotModeRank(target) > delivery.PilotModeRank(prev.PilotMode) && !confirmed {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"mode upgrade requires userConfirmed=true and matching confirmSummary"}`))
				return
			}
		} else if (target == delivery.PilotAssisted || target == delivery.PilotAutonomous) && !confirmed {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"initial non-observe mode requires confirmation"}`))
			return
		}
		ctrl.fgMu.Lock()
		ver := scopeVersions[sid] + 1
		scopeVersions[sid] = ver
		ctrl.fgMu.Unlock()
		saved, err := eng.RegisterScope(delivery.ScopeRecord{
			ScopeID:           sid,
			Panel:             req.Key.InstanceID,
			User:              req.Key.UserID,
			Project:           req.Key.ProjectID,
			Task:              req.TaskID,
			DeviceID:          req.Key.DeviceID,
			GrantRef:          req.GrantRef,
			GrantVersion:      ver,
			PilotMode:         target,
			LeavePolicy:       delivery.NormalizeLeavePolicy(req.LeavePolicy),
			AllowOnLockScreen: req.LockScreenAllow,
		})
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(api.DeliveryRegisterScopeResp{
			Scope: api.DeliveryAuthScope{
				Key: req.Key, TaskID: req.TaskID, GrantRef: req.GrantRef, GrantVersion: saved.GrantVersion, Generation: saved.Generation,
				Mode: string(saved.PilotMode), LeavePolicy: string(saved.LeavePolicy),
			},
			WorkerSynced: ctrl.workerSynced.Load(),
		})
	})
	mux.HandleFunc("/api/delivery/scopes/foreground", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		var req api.DeliveryForegroundReq
		_ = json.NewDecoder(r.Body).Decode(&req)
		ctrl.fgMu.Lock()
		ctrl.fgCalls = append(ctrl.fgCalls, syntheticForegroundCall{ProjectID: req.Key.ProjectID, Active: req.Active})
		ctrl.fgMu.Unlock()
		sid := delivery.ScopeIDOf(req.Key.InstanceID, req.Key.UserID, req.Key.ProjectID)
		reason := delivery.LeaveReasonNone
		if !req.Active {
			reason = delivery.LeaveReasonSwitchChat
		}
		_ = eng.OnForegroundChanged(r.Context(), req.WindowRef, req.Key.UserID, sid, req.Active, 0, reason)
		_ = json.NewEncoder(w).Encode(api.DeliveryForegroundResp{OK: true, WorkerSynced: ctrl.workerSynced.Load()})
	})
	mux.HandleFunc("/api/delivery/scopes/pause", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		var req struct {
			Key    api.DeliveryScopeKey `json:"key"`
			Paused bool                 `json:"paused"`
			Reason string               `json:"reason"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		sid := delivery.ScopeIDOf(req.Key.InstanceID, req.Key.UserID, req.Key.ProjectID)
		if ctrl.workerSynced.Load() {
			if req.Paused {
				_ = eng.PauseScope(sid, "", req.Reason)
			} else {
				_ = eng.ResumeScope(sid, "")
			}
		}
		_ = json.NewEncoder(w).Encode(api.DeliveryPauseResp{OK: true, WorkerSynced: ctrl.workerSynced.Load()})
	})
	mux.HandleFunc("/api/delivery/scopes/revoke", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		var req struct {
			Key    api.DeliveryScopeKey `json:"key"`
			Reason string               `json:"reason"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		sid := delivery.ScopeIDOf(req.Key.InstanceID, req.Key.UserID, req.Key.ProjectID)
		confirmed, _ := eng.RevokeScope(r.Context(), sid, "srv-rev-op", req.Reason)
		_ = json.NewEncoder(w).Encode(api.DeliveryRevokeResp{
			Revoked:         true,
			RemotePending:   !confirmed,
			WorkerRevoked:   ctrl.workerSynced.Load(),
			RemoteConfirmed: confirmed,
		})
	})
	mux.HandleFunc("/api/delivery/scopes/approval", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		ctrl.approvalHits.Add(1)
		var req struct {
			Key     api.DeliveryScopeKey `json:"key"`
			Command delivery.Command     `json:"command"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		res := eng.HandleCommand(r.Context(), req.Command)
		_ = json.NewEncoder(w).Encode(res)
	})
	mux.HandleFunc("/api/delivery/scopes/recap-read", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		ctrl.recapReadHits.Add(1)
		var req struct {
			Key     api.DeliveryScopeKey `json:"key"`
			Command delivery.Command     `json:"command"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		res := eng.HandleCommand(r.Context(), req.Command)
		_ = json.NewEncoder(w).Encode(res)
	})
	mux.HandleFunc("/api/delivery/command", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		var req struct {
			Key     api.DeliveryScopeKey `json:"key"`
			TaskID  string               `json:"taskId"`
			Command delivery.Command     `json:"command"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Command.Action {
		case "lock_screen", "power_event", "approve_outbound", "register_grant", "set_mode":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"action cannot be invoked directly via /api/delivery/command"}`))
			return
		}
		res := eng.HandleCommand(r.Context(), req.Command)
		_ = json.NewEncoder(w).Encode(res)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, eng, st, ctrl
}

// Verifies single-writer HTTP wiring, safe P1-1 handoff (token alone does not disable
// before host.Ready), P0-2 workerSynced=false -> pending_verify, P0-5 logout purge,
// project switching, and transient-disconnect single-writer guard.
func TestCollabDeliveryTrayLeaveAndSidebarWiring(t *testing.T) {
	withIsolatedLocalStore(t)
	prevLang := i18n.Language()
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(prevLang) })

	srv, eng, _, ctrl := newSyntheticServerGoDelivery(t, "test-delivery-token-64hex")

	a, _ := liveApp()
	a.ctx = t.Context()
	a.client = api.NewClient(srv.URL)
	a.collab.host = a
	a.collab.panel = "https://panel.invalid/"
	a.collab.native.connected = true
	a.collab.native.session = &collab.SessionState{
		Base:    "https://panel.invalid/",
		Session: collab.SessionView{UserID: "u-tray"},
	}
	a.collab.native.projects = []collab.ProjectSummary{{ProjectID: "proj-bg", Name: "BG"}, {ProjectID: "proj-2", Name: "P2"}}
	a.collab.native.ws.syncProjID = "proj-bg"

	// Without X-Alma-Delivery-Token -> auth failure.
	if err := a.deliveryRefreshSync(t.Context()); err == nil {
		t.Fatal("expected auth failure when X-Alma-Delivery-Token is missing")
	}

	// Bind per-launch control token.
	a.SetDeliveryControlAuth(srv.URL, "test-delivery-token-64hex")
	a.client.DeliveryControlBase = srv.URL
	a.client.DeliveryControlToken = "test-delivery-token-64hex"

	// P1-1: While host is disabled (!Ready), deliveryManagedBySidecar() MUST be false!
	ctrl.hostReady.Store(false)
	_ = a.deliveryRefreshSync(t.Context())
	if a.deliveryManagedBySidecar() {
		t.Fatal("P1-1: deliveryManagedBySidecar must remain false while deliveryhost is disabled")
	}
	// Enable host -> ownership handoff latches true!
	ctrl.hostReady.Store(true)
	if err := a.deliveryRefreshSync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !a.deliveryManagedBySidecar() {
		t.Fatal("expected deliveryManagedBySidecar=true once host.Enabled && host.Ready")
	}

	// Baseline: zero scopes -> exact 8 items in tray menu.
	baseItems := a.menusTrayItems("Activity Recorder", "Start recording")
	if len(baseItems) != 8 {
		t.Fatalf("expected 8 baseline tray items when no delivery scopes exist, got %d", len(baseItems))
	}

	// Register active background scope & verify disk persistence.
	grantFile := filepath.Join(avatarStoreDir(), "g.json")
	g := defaultAvatarGrant("https://panel.invalid/", linkIdentity{User: "u-tray", Project: "proj-bg"}, "dev-1")
	g.Status = "Active"
	g.PilotMode = string(delivery.PilotAssisted)
	g.LeavePolicy = string(delivery.LeaveAcceptNewTasks)
	a.deliverySyncGrantWithConfirm(grantFile, g, true)
	a.deliveryNoteForeground(true, delivery.LeaveReasonNone)

	diskGrant, ok, err := loadAvatarGrant(grantFile)
	if err != nil || !ok || delivery.NormalizePilotMode(diskGrant.PilotMode) != delivery.PilotAssisted {
		t.Fatalf("expected grant persisted to disk, got ok=%v err=%v grant=%+v", ok, err, diskGrant)
	}

	// Single-writer guard: legacy wakeAvatar stands down.
	a.collab.shown = true
	a.collab.native.ws.syncState.Phase = collab.SyncLive
	a.wakeAvatar()
	if a.collab.delivery != nil {
		t.Fatal("legacy wakeAvatar must stand down when sole worker owns delivery")
	}

	// Tray menu now exposes Background delivery submenu and Quit and stop background.
	activeItems := a.menusTrayItems("Activity Recorder", "Start recording")
	foundBG, foundQuitStop := false, false
	for _, it := range activeItems {
		if strings.Contains(it.Label, "Background delivery") {
			foundBG = true
		}
		if it.Label == "Quit and stop background" {
			foundQuitStop = true
		}
	}
	if !foundBG || !foundQuitStop {
		t.Fatalf("expected background delivery and quit-stop tray items, foundBG=%v foundQuitStop=%v", foundBG, foundQuitStop)
	}

	// Leaving collaboration pane sends leave over HTTP without stopping worker.
	a.collab.hide()
	st := eng.StatusSnapshot("u-tray")
	if len(st.Scopes) != 1 || st.Scopes[0].InForeground || st.Scopes[0].AuthState != "active" {
		t.Fatalf("collab.hide() should emit leave while keeping scope active: %+v", st.Scopes)
	}

	// Project switch emits leave(proj-bg) and enter(proj-2).
	a.collab.shown = true
	a.collab.native.ws.syncProjID = "proj-bg"
	a.collabReconcileProjectSync("proj-2")
	ctrl.fgMu.Lock()
	var sawLeaveOld, sawEnterNew bool
	for _, call := range ctrl.fgCalls {
		if call.ProjectID == "proj-bg" && !call.Active {
			sawLeaveOld = true
		}
		if call.ProjectID == "proj-2" && call.Active {
			sawEnterNew = true
		}
	}
	ctrl.fgMu.Unlock()
	if !sawLeaveOld || !sawEnterNew {
		t.Fatalf("project switch should emit leave(proj-bg) and enter(proj-2), calls=%+v", ctrl.fgCalls)
	}

	// P0-2: When workerSynced=false, pause MUST return StatusPendingVerify (never confirmed)!
	ctrl.workerSynced.Store(false)
	sid := delivery.ScopeIDOf("https://panel.invalid/", "u-tray", "proj-bg")
	pRes := a.deliverySendCommand(sid, 1, "pause", map[string]string{"reason": "unsynced_test"})
	if pRes.Status != delivery.StatusPendingVerify {
		t.Fatalf("P0-2: pause with workerSynced=false MUST return pending_verify, got %s", pRes.Status)
	}
	ctrl.workerSynced.Store(true)
	a.deliveryPauseAll("test_pause")
	if !eng.StatusSnapshot("u-tray").Scopes[0].ExplicitlyPaused {
		t.Fatal("expected deliveryPauseAll to pause sole worker scope via HTTP")
	}

	// P0-5: Logout / reset purges cached status & scopes immediately!
	a.collab.reset("")
	if len(a.deliveryStatus().Scopes) != 0 {
		t.Fatal("P0-5: logout/reset must immediately clear cached delivery scopes")
	}

	// Transient disconnect after handoff MUST NOT resurrect legacy wakeAvatar!
	srv.Close()
	_ = a.deliveryRefreshSync(t.Context())
	a.wakeAvatar()
	if a.collab.delivery != nil {
		t.Fatal("transient disconnect must NOT spawn competing in-process writer")
	}
}

// Verifies P0-5 & P1-2: Unlogged user sees ZERO away recap; logged-in verified user sees
// recap, clicking "Review" does NOT auto-approve, clicking "Mark reviewed" hits
// POST /api/delivery/scopes/recap-read ({key, command}).
func TestCollabDeliveryHomeAwayRecapUI(t *testing.T) {
	withIsolatedLocalStore(t)
	prevLang := i18n.Language()
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(prevLang) })

	srv, _, st, ctrl := newSyntheticServerGoDelivery(t, "test-recap-token")

	a, _ := liveApp()
	a.ctx = t.Context()
	a.client = api.NewClient(srv.URL)
	a.SetDeliveryControlAuth(srv.URL, "test-recap-token")
	a.client.DeliveryControlBase = srv.URL
	a.client.DeliveryControlToken = "test-recap-token"
	a.collab.host = a
	a.collab.panel = "https://panel.invalid/"

	t0 := time.Now().UTC().Add(-10 * time.Minute)
	sid := delivery.ScopeIDOf("https://panel.invalid/", "u-recap", "proj-r")
	_ = st.Update(func(snap *delivery.StoreSnapshot) error {
		snap.Recap.MarkAway("u-recap", t0)
		snap.Scopes[sid] = delivery.ScopeRecord{
			ScopeID: sid, Panel: "https://panel.invalid/", User: "u-recap", Project: "proj-r", ProjectName: "YT-Aqua",
			AuthState: "active", PilotMode: delivery.PilotAssisted, GrantVersion: 1,
			PendingApproval: &delivery.OutboundApprovalBinding{
				ApprovalID: "appr-ui-1", ScopeID: sid, TaskID: "task-9", ExecutionID: "exec-9", ExecutionCycle: 1,
				Target: "origin/alma/task-9", ArtifactDigest: "sha-999", Actions: []string{"git_push"}, Status: "pending",
			},
		}
		snap.Recap.RecordApprovedTask(delivery.RecapApprovedTask{
			Panel: "https://panel.invalid/", User: "u-recap", ProjectID: "proj-r", ProjectName: "YT-Aqua",
			TaskID: "task-1", ExecutionCycle: 1, ReceiptID: "rcpt-1", OccurredAt: time.Now().UTC().Format(time.RFC3339),
		})
		return nil
	})

	// P0-5: While unlogged, away recap MUST stay completely hidden (never infer user from scopes!).
	a.collab.native.connected = false
	a.collab.native.session = nil
	if err := a.deliveryRefreshSync(t.Context()); err != nil {
		t.Fatalf("anonymous status check failed: %v", err)
	}
	if a.deliveryAwayRecap().HasChanges {
		t.Fatal("P0-5: unlogged client MUST NOT display away recap inferred from persisted scopes")
	}

	// Now log in as verified u-recap with allowed project proj-r.
	a.collab.native.connected = true
	a.collab.native.session = &collab.SessionState{
		Base:    "https://panel.invalid/",
		Session: collab.SessionView{UserID: "u-recap"},
	}
	a.collab.native.projects = []collab.ProjectSummary{{ProjectID: "proj-r", Name: "YT-Aqua"}}
	if err := a.deliveryRefreshSync(t.Context()); err != nil {
		t.Fatalf("verified recap refresh failed: %v", err)
	}
	if !a.deliveryAwayRecap().HasChanges {
		t.Fatal("expected away recap once verified user & allowedProjects are present")
	}

	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).FillWidth().FillHeight().Children(func() {
			a.homeAwayRecap(c, theme.Light())
		})
	}, 900, 900)
	tt.Frame()
	tt.Frame()
	if err := tt.Click("Review"); err != nil {
		t.Fatalf("expected Review button in away recap: %v", err)
	}
	tt.Frame()
	if !a.collab.shown {
		t.Fatal("clicking Review should open collaboration view")
	}
	pa := st.Snapshot().Scopes[sid].PendingApproval
	if pa == nil || pa.Status != "pending" {
		t.Fatalf("opening recap approval must NOT approve it automatically: %+v", pa)
	}

	// Clicking "Mark reviewed" routes strictly to POST /api/delivery/scopes/recap-read ({key, command})!
	if err := tt.Click("Mark reviewed"); err != nil {
		t.Fatalf("expected Mark reviewed button: %v", err)
	}
	tt.Frame()
	if ctrl.recapReadHits.Load() != 1 {
		t.Fatalf("P1-2: expected POST /api/delivery/scopes/recap-read hit=1, got %d", ctrl.recapReadHits.Load())
	}
}

// Verifies P12-09a mode upgrade confirmation, P1-2 dedicated /scopes/approval route
// (NEVER /command), disk persistence, and real P13 ClusterStatusResp without guessing Gitea ID.
func TestCollabDeliverySettingsModeUpgradeConfirmationUI(t *testing.T) {
	withIsolatedLocalStore(t)
	prevLang := i18n.Language()
	i18n.SetLanguage("zh")
	t.Cleanup(func() { i18n.SetLanguage(prevLang) })

	srv, eng, st, ctrl := newSyntheticServerGoDelivery(t, "test-mode-token")

	a, _ := liveApp()
	a.ctx = t.Context()
	a.client = api.NewClient(srv.URL)
	a.SetDeliveryControlAuth(srv.URL, "test-mode-token")
	a.client.DeliveryControlBase = srv.URL
	a.client.DeliveryControlToken = "test-mode-token"
	a.collab.host = a
	a.collab.panel = "https://panel.invalid/"
	a.collab.native.connected = true
	a.collab.native.session = &collab.SessionState{
		Base:    "https://panel.invalid/",
		Session: collab.SessionView{UserID: "u-mode"},
	}
	a.collab.native.projects = []collab.ProjectSummary{{ProjectID: "proj-m", Name: "M"}}

	id := linkIdentity{User: "u-mode", Project: "proj-m", Task: "task-m"}
	g := defaultAvatarGrant("https://panel.invalid/", id, "dev-m")
	g.Status = "Active"
	g.GrantVersion = 1
	d := &avatarDesk{loaded: true, grant: g}
	f := &linkFlow{key: "k-m", target: id, avatar: d}
	grantPath := avatarGrantPath(avatarStoreDir(), f.key, f.target.Project)
	a.deliverySyncGrant(grantPath, g)

	tt := ui.NewTester(func(c *ui.Context) {
		cp := a.collabTheme(theme.Light())
		ui.Scroll(c).FillWidth().FillHeight().Children(func() {
			a.avatarDeliveryControlsView(c, theme.Light(), cp, f)
			a.collabP13IdentityCard(c, theme.Light(), cp)
		})
	}, 900, 1100)
	tt.Frame()
	tt.Frame()

	// Click "辅助" -> requires explicit confirmation!
	if err := tt.Click("辅助"); err != nil {
		t.Fatalf("click 辅助 failed: %v", err)
	}
	tt.Frame()
	if delivery.NormalizePilotMode(f.avatar.grant.PilotMode) != delivery.PilotObserve {
		t.Fatalf("mode must remain Observe until explicitly confirmed, got %q", f.avatar.grant.PilotMode)
	}
	if err := tt.Click("确认升级模式"); err != nil {
		t.Fatalf("expected explicit upgrade confirmation button: %v", err)
	}
	tt.Frame()
	if delivery.NormalizePilotMode(f.avatar.grant.PilotMode) != delivery.PilotAssisted {
		t.Fatalf("mode should upgrade to Assisted after explicit confirmation, got %q", f.avatar.grant.PilotMode)
	}
	if eng.StatusSnapshot("u-mode").Scopes[0].PilotMode != delivery.PilotAssisted {
		t.Fatalf("sole worker mode was not upgraded via HTTP: %+v", eng.StatusSnapshot("u-mode").Scopes[0])
	}
	persisted, ok, err := loadAvatarGrant(grantPath)
	if err != nil || !ok || delivery.NormalizePilotMode(persisted.PilotMode) != delivery.PilotAssisted {
		t.Fatalf("expected upgraded mode persisted to disk, got ok=%v err=%v grant=%+v", ok, err, persisted)
	}

	// P1-2: Clicking "确认外发" routes strictly to POST /api/delivery/scopes/approval ({key, command})!
	sid := delivery.ScopeIDOf("https://panel.invalid/", "u-mode", "proj-m")
	_ = st.Update(func(snap *delivery.StoreSnapshot) error {
		sc := snap.Scopes[sid]
		sc.PendingApproval = &delivery.OutboundApprovalBinding{
			ApprovalID: "appr-m-1", ScopeID: sid, TaskID: "task-m", ExecutionID: "exec-m", ExecutionCycle: 1,
			Target: "origin/alma/m", ArtifactDigest: "sha-m-1", Actions: []string{"git_push"}, Status: "pending",
		}
		snap.Scopes[sid] = sc
		return nil
	})
	_ = a.deliveryRefreshSync(t.Context())
	tt.Frame()
	if err := tt.Click("确认外发"); err != nil {
		t.Fatalf("expected 确认外发 button: %v", err)
	}
	tt.Frame()
	if ctrl.approvalHits.Load() != 1 {
		t.Fatalf("P1-2: expected POST /api/delivery/scopes/approval hit=1, got %d", ctrl.approvalHits.Load())
	}
	if pa := st.Snapshot().Scopes[sid].PendingApproval; pa == nil || pa.Status != "approved" {
		t.Fatalf("expected approval confirmed via dedicated route, got %+v", pa)
	}

	cs, seen := a.deliveryClusterStatus()
	if !seen || cs.CenterHealth != "connected" || cs.BindingCount != 0 {
		t.Fatalf("expected real server-go ClusterStatusResp with zero guessed bindings, got seen=%v cs=%+v", seen, cs)
	}
}

// Round-2 #1: Even when background host is OFF/disabled, legacy pollAvatar & ReconcileAndStep
// MUST NEVER bypass Assisted outbound approval (0 pushes, 0 PRs, 0 post_file, 0 submit_execution).
func TestR2_1LegacyAutoScheduleAndRunnerNeverBypassAssistedApproval(t *testing.T) {
	tmp := t.TempDir()
	var outboundWrites atomic.Int32
	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		v := map[string]any{}
		switch req.Params.Name {
		case "whoami":
			v = map[string]any{"userId": "u1", "token": map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{"p1"}}}
		case "get_delivery_policy":
			v = map[string]any{
				"schemaVersion": 1, "projectId": "p1", "taskId": "t1", "taskVersion": "1", "assignmentVersion": "1",
				"deliverable": "PullRequest", "executionEnabled": true,
				"policy": map[string]any{
					"mode": "Agent", "policyVersion": "1", "assignmentVersion": "1",
					"executorMemberId": "u1", "deliverable": "PullRequest", "timing": "ChecksPassed",
					"allowedActions": []string{"read_context", "git_push", "create_or_reuse_pr", "submit_review"},
				},
			}
		case "get_task_execution":
			v = map[string]any{
				"schemaVersion": 1, "projectId": "p1", "taskId": "t1", "taskVersion": "1",
				"taskState": "InProgress", "currentExecutionCycle": "1",
				"execution": map[string]any{
					"executionId": "exec-1", "executionCycle": "1", "executionVersion": "1",
					"memberId": "u1", "deviceId": "dev-1", "leaseGeneration": "1",
					"leaseExpiresAt": time.Now().UTC().Add(120 * time.Second).Format(time.RFC3339), "state": "Publishing",
				},
				"serverTime": time.Now().UTC().Format(time.RFC3339),
			}
		case "bind_execution_pull", "submit_execution", "post_file":
			outboundWrites.Add(1)
		}
		raw, _ := json.Marshal(v)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(raw)}}}})
	}))
	defer panelSrv.Close()

	panelURL := panelSrv.URL + "/"
	id := linkIdentity{User: "u1", Project: "p1", Task: "t1"}
	mcpFile := writeTestMCPFile(t, tmp, panelURL, "u1", "p1", "cpat_test_assisted_guard")
	grantPath := filepath.Join(tmp, "grant-assisted.json")
	g := defaultAvatarGrant(panelURL, id, "dev-1")
	g.Status = "Active"
	g.Automatic = true
	g.PilotMode = string(delivery.PilotAssisted)
	g.PreauthorizedActions["git_push"] = true
	g.PreauthorizedActions["create_or_reuse_pr"] = true
	g.PreauthorizedActions["submit_review"] = true
	if err := saveAvatarGrant(grantPath, g); err != nil {
		t.Fatal(err)
	}

	runner := &avatarRunner{
		StoreDir: tmp, DeviceID: "dev-1", MCPFile: mcpFile, HTTPClient: panelSrv.Client(),
		TrustChecker: func(string) bool { return true },
	}
	// Persist a run ready to Publish so any bypass would immediately attempt push/PR/bind!
	_ = saveAvatarRun(runner.runPath(panelURL, id), avatarRunRecord{
		GrantID: g.GrantID, Panel: panelURL, User: "u1", Project: "p1", Task: "t1", DeviceID: "dev-1",
		LocalState: "Publishing", ExecutionID: "exec-1", ExecutionCycle: 1, ExecutionVersion: 1, LeaseGeneration: 1,
		TestPassed: true, TestedSnapshotDigest: "snap-1",
	})

	// 1. pollAvatar MUST refuse advancing Assisted mode!
	sPoll, err := runner.pollAvatar(t.Context(), grantPath, g)
	if err != nil || sPoll.State != "WaitingOutboundApproval" || !sPoll.Stopped {
		t.Fatalf("pollAvatar must stop Assisted mode at WaitingOutboundApproval, got %+v err=%v", sPoll, err)
	}
	// 2. Direct ReconcileAndStep at Publishing MUST stop at WaitingOutboundApproval with ZERO outbound writes!
	sStep, err := runner.ReconcileAndStep(t.Context(), panelURL, id, grantPath)
	if err != nil || sStep.State != "WaitingOutboundApproval" || sStep.Blocked != "assisted_outbound_confirmation_required" {
		t.Fatalf("ReconcileAndStep must block Assisted Publishing without approval, got %+v err=%v", sStep, err)
	}
	if outboundWrites.Load() != 0 {
		t.Fatalf("Assisted mode leaked %d unconfirmed outbound writes!", outboundWrites.Load())
	}
}

// TestCollabDeliveryClientLeaveReturnOfflineRevoke verifies real MyGo client wiring:
//   - foreground transitions forward Reason + LeaseSeconds=45;
//   - LeaveReasonDrawerClosed makes ZERO HTTP requests;
//   - locally revoked grant NEVER re-registers as active and reports pending remote revoke honestly.
func TestCollabDeliveryClientLeaveReturnOfflineRevoke(t *testing.T) {
	t.Setenv("ALMA_DATA_DIR", t.TempDir())
	var mu sync.Mutex
	var fgReqs []api.DeliveryForegroundReq
	var registerHits, revokeHits int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.DeliveryControlHeader) != "tok-leave-revoke" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/delivery/status":
			_ = json.NewEncoder(w).Encode(api.DeliveryServiceStatus{
				Host: api.DeliveryHostStatus{Enabled: true, Ready: true, Reconciled: true, Generation: 1},
			})
		case "/api/delivery/scopes/foreground":
			var req api.DeliveryForegroundReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			fgReqs = append(fgReqs, req)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(api.DeliveryForegroundResp{OK: true, WorkerSynced: true})
		case "/api/delivery/scopes":
			mu.Lock()
			registerHits++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(api.DeliveryRegisterScopeResp{WorkerSynced: true})
		case "/api/delivery/scopes/revoke":
			mu.Lock()
			revokeHits++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(api.DeliveryRevokeResp{Revoked: true, RemotePending: true, WorkerRevoked: true, RemoteConfirmed: false})
		case "/api/delivery/command":
			_ = json.NewEncoder(w).Encode(delivery.EncodeResult("cmd", delivery.StatusConfirmed, delivery.EngineStatusSnapshot{Running: true, Generation: 1}))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a, _ := liveApp()
	a.ctx = t.Context()
	a.client = api.NewClient(srv.URL)
	a.SetDeliveryControlAuth(srv.URL, "tok-leave-revoke")
	a.client.DeliveryControlBase = srv.URL
	a.client.DeliveryControlToken = "tok-leave-revoke"
	a.collab.host = a
	a.collab.panel = "https://panel.local/"
	a.collab.native.connected = true
	a.collab.native.session = &collab.SessionState{
		Base:    "https://panel.local/",
		Session: collab.SessionView{UserID: "u-lr"},
	}
	a.collab.native.projects = []collab.ProjectSummary{{ProjectID: "proj-lr", Name: "LR"}}
	a.collab.native.ws.syncProjID = "proj-lr"
	defer a.deliveryStopForegroundHeartbeat()

	// 1. Drawer close MUST NOT trigger leave policy or HTTP request (BG01).
	a.deliveryNoteForegroundForProject("proj-lr", false, delivery.LeaveReasonDrawerClosed)
	mu.Lock()
	if len(fgReqs) != 0 {
		t.Fatalf("LeaveReasonDrawerClosed must send 0 requests, got %d", len(fgReqs))
	}
	mu.Unlock()

	// 2. Enter foreground -> Leave to private chat -> verify Reason & LeaseSeconds=45!
	a.deliveryNoteForegroundForProject("proj-lr", true, delivery.LeaveReasonNone)
	a.deliveryNoteForegroundForProject("proj-lr", false, delivery.LeaveReasonSwitchChat)
	mu.Lock()
	if len(fgReqs) != 2 {
		t.Fatalf("expected 2 foreground requests, got %d", len(fgReqs))
	}
	if !fgReqs[0].Active || fgReqs[0].LeaseSeconds != 45 {
		t.Fatalf("enter foreground must send Active=true LeaseSeconds=45, got %+v", fgReqs[0])
	}
	if fgReqs[1].Active || fgReqs[1].Reason != string(delivery.LeaveReasonSwitchChat) || fgReqs[1].LeaseSeconds != 45 {
		t.Fatalf("leave foreground must send Active=false Reason=switch_chat LeaseSeconds=45, got %+v", fgReqs[1])
	}
	mu.Unlock()

	// 3. Offline revoke safety: syncing a locally Revoked grant MUST call /revoke (NEVER /scopes register)!
	id := linkIdentity{User: "u-lr", Project: "proj-lr", Task: "task-lr"}
	g := defaultAvatarGrant("https://panel.local/", id, "dev-lr")
	g.Status = "Revoked"
	g.PendingSyncOp = "revoke"
	g.PendingOperationID = "op-rev-offline-1"
	grantPath := avatarGrantPath(avatarStoreDir(), "k-lr", "proj-lr")
	a.deliverySyncGrantWithConfirm(grantPath, g, false)

	mu.Lock()
	reg, rev := registerHits, revokeHits
	mu.Unlock()
	if reg != 0 || rev != 1 {
		t.Fatalf("revoked grant must route strictly to /revoke (register=%d revoke=%d)", reg, rev)
	}
	if !strings.Contains(a.deliveryLastError(), "远端撤权待确认") {
		t.Fatalf("expected pending remote revoke notice, got %q", a.deliveryLastError())
	}
}

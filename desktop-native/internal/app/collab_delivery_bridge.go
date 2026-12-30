//go:build !js

package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/delivery"
)

// deliveryController is the desktop UI's single-writer-safe HTTP client and
// read-only view cache talking exclusively to server-go's authenticated
// /api/delivery/*, /api/cluster/*, and /api/room-avatar/* routes via
// X-Alma-Delivery-Token.
//
// Desktop NEVER instantiates a competing delivery.Store or delivery.Engine writer:
// server-go -> alma-delivery.exe --stdio-v1 is the SOLE writer.
type deliveryController struct {
	mu            sync.Mutex
	windowID      string
	host          api.DeliveryHostStatus
	hostHandedOff bool // latched true ONLY after host.Enabled && host.Ready (P1-1 safe handoff)
	boundPanel    string
	boundUser     string
	status        delivery.EngineStatusSnapshot
	cluster       api.ClusterStatusResp
	clusterSeen   bool
	recap         delivery.AwayRecapSnapshot
	lastSyncAt    time.Time
	lastErr       string
	refreshing    bool
	modeUpgrade   map[string]delivery.PilotMode // scopeId -> pending human confirmation
}

func (a *App) ensureDeliveryController() *deliveryController {
	s := &a.collab
	if s.bg != nil {
		return s.bg
	}
	dc := &deliveryController{
		windowID:    "main-" + qwPaUUID()[:8],
		modeUpgrade: make(map[string]delivery.PilotMode),
	}
	s.bg = dc
	return dc
}

func echoModeString(m delivery.PilotMode) string {
	switch delivery.NormalizePilotMode(string(m)) {
	case delivery.PilotAssisted:
		return "assist"
	case delivery.PilotAutonomous:
		return "auto"
	default:
		return "observe"
	}
}

func echoLeavePolicyString(lp delivery.LeavePolicy) string {
	switch delivery.NormalizeLeavePolicy(string(lp)) {
	case delivery.LeaveContinueClaimedOnly:
		return "continue_claimed"
	case delivery.LeaveAcceptNewTasks:
		return "accept_new"
	default:
		return "pause"
	}
}

func (a *App) deliveryScopeKeyFor(panel, user, project, deviceID string) api.DeliveryScopeKey {
	if deviceID == "" {
		if d, err := loadOrCreateDeviceID(avatarStoreDir()); err == nil {
			deviceID = d
		}
	}
	return api.DeliveryScopeKey{
		InstanceID:  strings.TrimSpace(panel),
		UserID:      strings.TrimSpace(user),
		ProjectID:   strings.TrimSpace(project),
		DeviceID:    strings.TrimSpace(deviceID),
		MemberEpoch: 1,
	}
}

func (a *App) deliveryCtx() (context.Context, context.CancelFunc) {
	base := a.ctx
	if base == nil {
		base = context.Background()
	}
	return context.WithTimeout(base, 5*time.Second)
}

// deliveryManagedBySidecar reports whether ownership has ACTUALLY been handed off
// to a ready Go sidecar delivery host.
//
// P1-1 fix: Having a launch token alone does NOT disable legacy scheduling while
// deliveryhost is default-off; once host.Enabled && host.Ready is observed,
// hostHandedOff latches true so transient HTTP disconnects never resurrect a second writer.
func (a *App) deliveryManagedBySidecar() bool {
	if a.collab.bg == nil {
		return false
	}
	dc := a.collab.bg
	dc.mu.Lock()
	defer dc.mu.Unlock()
	return dc.hostHandedOff || (dc.host.Enabled && dc.host.Ready)
}

// deliveryClearSessionCache immediately purges cached status, scopes, and recap on
// logout, account switch, or revocation so zero cross-account / post-revoke data lingers (P0-5).
func (a *App) deliveryClearSessionCache() {
	if a.collab.bg == nil {
		return
	}
	dc := a.collab.bg
	dc.mu.Lock()
	dc.boundPanel = ""
	dc.boundUser = ""
	dc.status = delivery.EngineStatusSnapshot{Running: dc.host.Enabled && dc.host.Ready, Generation: dc.host.Generation}
	dc.recap = delivery.AwayRecapSnapshot{}
	dc.modeUpgrade = make(map[string]delivery.PilotMode)
	dc.mu.Unlock()
}

var deliveryRefreshTrayHook func(*App)

func init() {
	deliveryRefreshTrayHook = func(a *App) { a.menusTrayMenu() }
}

func (a *App) deliveryRefreshTray() {
	if deliveryRefreshTrayHook != nil {
		deliveryRefreshTrayHook(a)
	}
}

func (a *App) deliveryVerifiedIdentity() (panel, user string, allowedProjects []string, ok bool) {
	if !a.collab.native.connected || a.collab.native.session == nil {
		return "", "", nil, false
	}
	panel = strings.TrimSpace(a.collab.panel)
	user = strings.TrimSpace(a.collab.activeUserID())
	if panel == "" || user == "" {
		return "", "", nil, false
	}
	// Always initialize a non-nil slice so downstream filters never treat empty as "allow all".
	allowedProjects = make([]string, 0, len(a.collab.native.projects))
	for _, pr := range a.collab.native.projects {
		if pr.ArchivedAt == nil && pr.ProjectID != "" {
			allowedProjects = append(allowedProjects, pr.ProjectID)
		}
	}
	return panel, user, allowedProjects, true
}

// deliveryRefresh queries GET /api/delivery/status and (ONLY for a verified logged-in
// panel+user identity when worker is ready) fetches the scoped worker snapshot & away recap.
func (a *App) deliveryRefresh(force bool) {
	dc := a.ensureDeliveryController()
	if dc == nil || a.client == nil {
		return
	}
	dc.mu.Lock()
	if dc.refreshing || (!force && time.Since(dc.lastSyncAt) < 2*time.Second) {
		dc.mu.Unlock()
		return
	}
	dc.refreshing = true
	dc.mu.Unlock()

	cl := a.client
	panel, user, allowedProjects, verified := a.deliveryVerifiedIdentity()

	go func() {
		ctx, cancel := a.deliveryCtx()
		defer cancel()
		err := a.deliveryFetchWithClient(ctx, cl, dc, panel, user, allowedProjects, verified)
		dc.mu.Lock()
		dc.refreshing = false
		if err != nil {
			dc.lastErr = formatDeliveryClientErr(err)
			dc.lastSyncAt = time.Now()
			// P0-5: never retain stale recap or cross-account scopes across refresh failures.
			dc.recap = delivery.AwayRecapSnapshot{}
		}
		dc.mu.Unlock()
		a.update(func() { a.deliveryRefreshTray() })
	}()
}

// deliveryRefreshSync performs a synchronous refresh for deterministic post-action sync & tests.
func (a *App) deliveryRefreshSync(ctx context.Context) error {
	dc := a.ensureDeliveryController()
	if dc == nil || a.client == nil {
		return api.ErrDeliveryWorkerUnavailable
	}
	panel, user, allowedProjects, verified := a.deliveryVerifiedIdentity()
	err := a.deliveryFetchWithClient(ctx, a.client, dc, panel, user, allowedProjects, verified)
	if err != nil {
		dc.mu.Lock()
		dc.lastErr = formatDeliveryClientErr(err)
		dc.lastSyncAt = time.Now()
		// P0-5: never retain stale recap across refresh failures.
		dc.recap = delivery.AwayRecapSnapshot{}
		dc.mu.Unlock()
	}
	return err
}

func (a *App) deliveryFetchWithClient(ctx context.Context, cl *api.Client, dc *deliveryController, panel, user string, allowedProjects []string, verified bool) error {
	// P0-5: Anonymous / unlogged queries only receive host health, NEVER scopes or recap!
	var svcSt api.DeliveryServiceStatus
	var err error
	if verified {
		key := a.deliveryScopeKeyFor(panel, user, "", "")
		svcSt, err = cl.DeliveryStatusForKey(ctx, key)
	} else {
		svcSt, err = cl.DeliveryStatus(ctx)
	}
	if err != nil {
		return err
	}

	if !verified {
		dc.mu.Lock()
		dc.host = svcSt.Host
		if svcSt.Host.Enabled && svcSt.Host.Ready {
			dc.hostHandedOff = true
		}
		dc.boundPanel = ""
		dc.boundUser = ""
		dc.status = delivery.EngineStatusSnapshot{
			Running:         svcSt.Host.Enabled && svcSt.Host.Ready,
			Generation:      max(svcSt.Host.Generation, 1),
			ScreenLocked:    svcSt.Host.Locked,
			SystemSuspended: svcSt.Host.Suspended,
			MaxSlots:        delivery.DefaultMaxWorkerSlots,
		}
		dc.recap = delivery.AwayRecapSnapshot{}
		dc.cluster = svcSt.Cluster
		dc.clusterSeen = true
		dc.lastErr = ""
		dc.lastSyncAt = time.Now()
		dc.mu.Unlock()
		return nil
	}

	viewSnap := mapAuthScopesToSnapshot(svcSt, panel, user, allowedProjects)
	var recapSnap delivery.AwayRecapSnapshot
	var cmdErr string

	if svcSt.Host.Enabled && svcSt.Host.Ready {
		gen := max(svcSt.Host.Generation, 1)
		identityKey := a.deliveryScopeKeyFor(panel, user, "", "")
		stPayload, _ := json.Marshal(map[string]string{"panel": panel, "user": user})
		res, cerr := cl.DeliveryCommand(ctx, identityKey, "", delivery.Command{
			V:                    delivery.ProtocolVersion,
			Kind:                 delivery.KindCommand,
			CommandID:            "ui-st-" + qwPaUUID(),
			ScopeRef:             "global",
			ExpectedGeneration:   gen,
			ExpectedGrantVersion: 0,
			Action:               "status",
			Payload:              stPayload,
		})
		if cerr == nil && res.Status == delivery.StatusConfirmed && len(res.Data) > 0 {
			var workerSnap delivery.EngineStatusSnapshot
			if json.Unmarshal(res.Data, &workerSnap) == nil {
				viewSnap = filterSnapshotForIdentity(workerSnap, panel, user, allowedProjects)
			}
		} else if cerr != nil {
			cmdErr = formatDeliveryClientErr(cerr)
		}

		// P0-5: NEVER infer user from persisted scopes when unlogged.
		// Only fetch away recap when verified panel+user and allowedProjects snapshot exist.
		rcPayload, _ := json.Marshal(map[string]any{
			"panel":           panel,
			"user":            user,
			"allowedProjects": allowedProjects,
			"offline":         false,
		})
		rres, rerr := cl.DeliveryCommand(ctx, identityKey, "", delivery.Command{
			V:                    delivery.ProtocolVersion,
			Kind:                 delivery.KindCommand,
			CommandID:            "ui-rc-" + qwPaUUID(),
			ScopeRef:             "global",
			ExpectedGeneration:   gen,
			ExpectedGrantVersion: 0,
			Action:               "away_recap",
			Payload:              rcPayload,
		})
		if rerr == nil && rres.Status == delivery.StatusConfirmed && len(rres.Data) > 0 {
			var rc delivery.AwayRecapSnapshot
			if json.Unmarshal(rres.Data, &rc) == nil && rc.User == user {
				recapSnap = rc
			}
		}
	}

	dc.mu.Lock()
	dc.host = svcSt.Host
	if svcSt.Host.Enabled && svcSt.Host.Ready {
		dc.hostHandedOff = true
	}
	dc.boundPanel = panel
	dc.boundUser = user
	dc.status = viewSnap
	dc.cluster = svcSt.Cluster
	dc.clusterSeen = true
	dc.recap = recapSnap
	dc.lastErr = cmdErr
	dc.lastSyncAt = time.Now()
	dc.mu.Unlock()
	return nil
}

func projectAllowedSet(allowedProjects []string) map[string]bool {
	m := make(map[string]bool, len(allowedProjects))
	for _, p := range allowedProjects {
		if p != "" {
			m[p] = true
		}
	}
	return m
}

func filterSnapshotForIdentity(snap delivery.EngineStatusSnapshot, panel, user string, allowedProjects []string) delivery.EngineStatusSnapshot {
	allowed := projectAllowedSet(allowedProjects)
	out := snap
	out.Scopes = nil
	out.Notifications = nil
	for _, sc := range snap.Scopes {
		if sc.Panel != panel || sc.User != user {
			continue
		}
		if len(allowedProjects) > 0 && !allowed[sc.Project] {
			continue
		}
		if sc.AuthState == "revoked" {
			sc.WorktreePath = ""
			sc.ModelRecipient = ""
			sc.LastPRNumber = ""
			sc.LastPRHeadSHA = ""
			sc.PendingApproval = nil
			sc.PreviewPlans = nil
			sc.Runs = nil
		}
		out.Scopes = append(out.Scopes, sc)
	}
	for _, ev := range snap.Notifications {
		if len(allowedProjects) > 0 && !allowed[ev.ProjectID] {
			continue
		}
		out.Notifications = append(out.Notifications, ev)
	}
	return out
}

func mapAuthScopesToSnapshot(svc api.DeliveryServiceStatus, panelFilter, userFilter string, allowedProjects []string) delivery.EngineStatusSnapshot {
	out := delivery.EngineStatusSnapshot{
		Running:         svc.Host.Enabled && svc.Host.Ready,
		Generation:      max(svc.Host.Generation, 1),
		ScreenLocked:    svc.Host.Locked,
		SystemSuspended: svc.Host.Suspended,
		MaxSlots:        delivery.DefaultMaxWorkerSlots,
	}
	if panelFilter == "" || userFilter == "" {
		return out
	}
	allowed := projectAllowedSet(allowedProjects)
	for _, sc := range svc.Scopes {
		if sc.Key.InstanceID != panelFilter || sc.Key.UserID != userFilter {
			continue
		}
		if len(allowedProjects) > 0 && !allowed[sc.Key.ProjectID] {
			continue
		}
		authState := "active"
		if sc.Revoked {
			authState = "revoked"
		} else if sc.ManualPaused {
			authState = "paused"
		} else if sc.SessionExpired && sc.SessionKind != "" {
			authState = "expired"
		}
		out.Scopes = append(out.Scopes, delivery.ScopeStatusView{
			ScopeID:           delivery.ScopeIDOf(sc.Key.InstanceID, sc.Key.UserID, sc.Key.ProjectID),
			Panel:             sc.Key.InstanceID,
			User:              sc.Key.UserID,
			Project:           sc.Key.ProjectID,
			ProjectName:       sc.Key.ProjectID,
			DeviceID:          sc.Key.DeviceID,
			PilotMode:         delivery.NormalizePilotMode(sc.Mode),
			LeavePolicy:       delivery.NormalizeLeavePolicy(sc.LeavePolicy),
			AllowOnLockScreen: sc.LockScreenAllow,
			AuthState:         authState,
			Generation:        sc.Generation,
			GrantVersion:      sc.GrantVersion,
			ExplicitlyPaused:  sc.ManualPaused,
			InForeground:      sc.ForegroundCount > 0,
			PendingRevokeSync: sc.RemotePending,
		})
	}
	return out
}

func formatDeliveryClientErr(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, api.ErrDeliveryControlTokenMissing):
		return "缺少本机后台控制令牌（X-Alma-Delivery-Token），后台交付保持关闭。"
	case errors.Is(err, api.ErrDeliveryControlBaseMismatch), errors.Is(err, api.ErrDeliveryControlLoopbackOnly):
		return "仅允许向本机启动的 Go sidecar 回环地址发送后台控制请求。"
	case errors.Is(err, api.ErrDeliveryWorkerUnavailable):
		return "后台交付工作进程未启用（默认关闭，需由 server-go 显式开启）。"
	default:
		return err.Error()
	}
}

func (a *App) deliveryStatus() delivery.EngineStatusSnapshot {
	if a.collab.bg == nil {
		return delivery.EngineStatusSnapshot{}
	}
	panel, user, _, verified := a.deliveryVerifiedIdentity()
	dc := a.collab.bg
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if !verified || dc.boundPanel != panel || dc.boundUser != user {
		return delivery.EngineStatusSnapshot{
			Running:         dc.host.Enabled && dc.host.Ready,
			Generation:      dc.host.Generation,
			ScreenLocked:    dc.host.Locked,
			SystemSuspended: dc.host.Suspended,
		}
	}
	return dc.status
}

func (a *App) deliveryClusterStatus() (api.ClusterStatusResp, bool) {
	if a.collab.bg == nil {
		return api.ClusterStatusResp{}, false
	}
	dc := a.collab.bg
	dc.mu.Lock()
	defer dc.mu.Unlock()
	return dc.cluster, dc.clusterSeen
}

func (a *App) deliveryLastError() string {
	if a.collab.bg == nil {
		return ""
	}
	dc := a.collab.bg
	dc.mu.Lock()
	defer dc.mu.Unlock()
	return dc.lastErr
}

func (a *App) deliveryHasScopes() bool {
	st := a.deliveryStatus()
	return len(st.Scopes) > 0
}

func (a *App) deliveryHasActiveBackground() bool {
	st := a.deliveryStatus()
	if st.ExplicitStopAll || !st.Running {
		return false
	}
	for _, sc := range st.Scopes {
		if sc.AuthState == "active" && !sc.ExplicitlyPaused && sc.LeavePolicy != delivery.LeavePauseOnLeave && sc.PilotMode != delivery.PilotObserve {
			return true
		}
	}
	return false
}

// deliverySyncGrant persists the grant file and registers/updates scope authority
// through server-go's POST /api/delivery/scopes (carrying single-task TaskID and
// checking workerSynced honestly).
func (a *App) deliverySyncGrant(grantPath string, g avatarGrant) {
	a.deliverySyncGrantWithConfirm(grantPath, g, false)
}

func (a *App) deliverySyncGrantWithConfirm(grantPath string, g avatarGrant, userConfirmed bool) {
	dc := a.ensureDeliveryController()
	if dc == nil || g.Panel == "" || g.User == "" || g.Project == "" {
		return
	}
	// Persist updated grant (PilotMode / LeavePolicy / AllowOnLockScreen) to disk for cold-start recovery.
	if grantPath != "" {
		_ = saveAvatarGrant(grantPath, g)
	}
	if a.client == nil {
		return
	}
	key := a.deliveryScopeKeyFor(g.Panel, g.User, g.Project, g.DeviceID)
	echoMode := echoModeString(delivery.NormalizePilotMode(g.PilotMode))
	echoLeave := echoLeavePolicyString(delivery.NormalizeLeavePolicy(g.LeavePolicy))
	confirmSummary := ""
	if userConfirmed {
		confirmSummary = "confirm:" + echoMode
	}

	ctx, cancel := a.deliveryCtx()
	defer cancel()
	resp, err := a.client.DeliveryRegisterScope(ctx, api.DeliveryRegisterScopeReq{
		Key:               key,
		TaskID:            g.Task,
		PanelGrantVersion: g.GrantVersion,
		GrantRef:          grantPath,
		Mode:              echoMode,
		LeavePolicy:       echoLeave,
		LockScreenAllow:   g.AllowOnLockScreen,
		UserConfirmed:     userConfirmed,
		ConfirmSummary:    confirmSummary,
	})
	if err != nil {
		dc.mu.Lock()
		dc.lastErr = formatDeliveryClientErr(err)
		dc.mu.Unlock()
		return
	}
	_ = a.deliveryRefreshSync(ctx)
	if resp.WorkerStopped || resp.PendingSync || !resp.WorkerSynced {
		dc.mu.Lock()
		if resp.WorkerStopped {
			dc.lastErr = "降档同步失败：服务端已停机后台 worker，状态待核实（workerStopped=true）。"
		} else {
			dc.lastErr = "策略已写入服务端，但后台 worker 同步待核实（workerSynced=false）。"
		}
		dc.mu.Unlock()
	}
	a.menusTrayMenu()
}

// deliveryNoteForeground forwards named foreground/leave transitions for the current project.
func (a *App) deliveryNoteForeground(inForeground bool, reason delivery.LeaveReason) {
	a.deliveryNoteForegroundForProject(a.collab.native.ws.syncProjID, inForeground, reason)
}

// deliveryNoteForegroundForProject notifies server-go's /api/delivery/scopes/foreground
// when switching projects, switching to private chat, or minimizing/closing to tray.
// Closing the settings drawer (LeaveReasonDrawerClosed) is strictly ignored.
func (a *App) deliveryNoteForegroundForProject(projectID string, inForeground bool, reason delivery.LeaveReason) {
	if a.client == nil || reason == delivery.LeaveReasonDrawerClosed {
		return
	}
	dc := a.ensureDeliveryController()
	user := a.collab.activeUserID()
	if dc == nil || a.collab.panel == "" || user == "" || projectID == "" {
		return
	}
	key := a.deliveryScopeKeyFor(a.collab.panel, user, projectID, "")
	ctx, cancel := a.deliveryCtx()
	defer cancel()
	resp, err := a.client.DeliveryUpdateForeground(ctx, api.DeliveryForegroundReq{
		Key:       key,
		WindowRef: dc.windowID,
		Active:    inForeground,
	})
	if err != nil {
		dc.mu.Lock()
		dc.lastErr = formatDeliveryClientErr(err)
		dc.mu.Unlock()
	} else if !resp.WorkerSynced && dc.hostHandedOff {
		dc.mu.Lock()
		dc.lastErr = "前台状态已记录，但后台 worker 同步待核实。"
		dc.mu.Unlock()
	}
	_ = a.deliveryRefreshSync(ctx)
}

// deliveryExplicitStopAll sends stop to the sole alma-delivery worker via server-go.
func (a *App) deliveryExplicitStopAll() {
	if a.client == nil {
		return
	}
	ctx, cancel := a.deliveryCtx()
	defer cancel()
	_, _ = a.deliverySendCommandForKey(ctx, api.DeliveryScopeKey{}, "", "global", 0, "stop", nil)
	_ = a.deliveryRefreshSync(ctx)
	a.menusTrayMenu()
}

// deliveryIngestProjectEvent forwards SSE/Gitea/revoke/session hints via server-go.
func (a *App) deliveryIngestProjectEvent(projectID, eventType, taskID, reason string) {
	if a.client == nil {
		return
	}
	user := a.collab.activeUserID()
	if a.collab.panel == "" || user == "" || projectID == "" {
		return
	}
	key := a.deliveryScopeKeyFor(a.collab.panel, user, projectID, "")
	sid := delivery.ScopeIDOf(a.collab.panel, user, projectID)
	go func() {
		ctx, cancel := a.deliveryCtx()
		defer cancel()
		switch eventType {
		case "view.revoked":
			_, _ = a.client.DeliveryRevokeScope(ctx, key, firstNonEmptyUI(reason, "view_revoked"))
		case "session.expired":
			_, _ = a.client.DeliveryPauseScope(ctx, key, true, firstNonEmptyUI(reason, "session_expired"))
		default:
			_, _ = a.deliverySendCommandForKey(ctx, key, taskID, sid, 0, "reverify", map[string]string{
				"taskId": taskID,
				"reason": firstNonEmptyUI(reason, eventType),
			})
		}
	}()
}

// deliveryPauseAll pauses every active scope via server-go's POST /api/delivery/scopes/pause
// and reports pending_verify if any scope reports workerSynced=false (P0-2).
func (a *App) deliveryPauseAll(reason string) {
	if a.client == nil {
		return
	}
	dc := a.ensureDeliveryController()
	st := a.deliveryStatus()
	ctx, cancel := a.deliveryCtx()
	defer cancel()
	unsynced := false
	for _, sc := range st.Scopes {
		if sc.AuthState != "revoked" && !sc.ExplicitlyPaused {
			key := a.deliveryScopeKeyFor(sc.Panel, sc.User, sc.Project, sc.DeviceID)
			resp, err := a.client.DeliveryPauseScope(ctx, key, true, reason)
			if err != nil || !resp.WorkerSynced {
				unsynced = true
			}
		}
	}
	_ = a.deliveryRefreshSync(ctx)
	if unsynced && dc != nil {
		dc.mu.Lock()
		dc.lastErr = "暂停意图已落盘，但部分项目 worker 同步待核实。"
		dc.mu.Unlock()
	}
	a.menusTrayMenu()
}

// deliveryAwayRecap returns the cached away recap ONLY if current verified identity matches (P0-5).
func (a *App) deliveryAwayRecap() delivery.AwayRecapSnapshot {
	panel, user, _, verified := a.deliveryVerifiedIdentity()
	if !verified {
		return delivery.AwayRecapSnapshot{}
	}
	dc := a.ensureDeliveryController()
	if dc == nil {
		return delivery.AwayRecapSnapshot{}
	}
	a.deliveryRefresh(false)
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if dc.boundPanel != panel || dc.boundUser != user || dc.recap.User != user {
		return delivery.AwayRecapSnapshot{}
	}
	return dc.recap
}

// deliverySendCommand routes control actions cleanly to Echo's dedicated HTTP endpoints:
// - pause/resume -> /api/delivery/scopes/pause (checking workerSynced -> pending_verify if false)
// - revoke -> /api/delivery/scopes/revoke (checking workerRevoked && remoteConfirmed)
// - approve_outbound/reject_outbound -> /api/delivery/scopes/approval ({key, command})
// - away_mark_read -> /api/delivery/scopes/recap-read ({key, command})
// - safe worker commands -> /api/delivery/command
func (a *App) deliverySendCommand(scopeID string, grantVersion int64, action string, payload any) delivery.Result {
	ctx, cancel := a.deliveryCtx()
	defer cancel()
	var key api.DeliveryScopeKey
	for _, sc := range a.deliveryStatus().Scopes {
		if sc.ScopeID == scopeID {
			key = a.deliveryScopeKeyFor(sc.Panel, sc.User, sc.Project, sc.DeviceID)
			break
		}
	}
	if key.InstanceID == "" {
		if panel, user, _, ok := a.deliveryVerifiedIdentity(); ok {
			key = a.deliveryScopeKeyFor(panel, user, a.collab.native.ws.syncProjID, "")
		}
	}
	res, err := a.deliverySendCommandForKey(ctx, key, "", scopeID, grantVersion, action, payload)
	if err != nil {
		if dc := a.ensureDeliveryController(); dc != nil {
			dc.mu.Lock()
			dc.lastErr = formatDeliveryClientErr(err)
			dc.mu.Unlock()
		}
		return delivery.EncodeResult("", delivery.StatusRejected, map[string]string{"error": err.Error()})
	}
	_ = a.deliveryRefreshSync(ctx)
	if res.Status == delivery.StatusPendingVerify {
		if dc := a.ensureDeliveryController(); dc != nil {
			dc.mu.Lock()
			dc.lastErr = "控制操作已落盘，但后台 worker 或远端同步待核实。"
			dc.mu.Unlock()
		}
	}
	a.menusTrayMenu()
	return res
}

func (a *App) deliverySendCommandForKey(ctx context.Context, key api.DeliveryScopeKey, taskID, scopeID string, grantVersion int64, action string, payload any) (delivery.Result, error) {
	dc := a.ensureDeliveryController()
	if dc == nil || a.client == nil {
		return delivery.Result{}, api.ErrDeliveryWorkerUnavailable
	}
	dc.mu.Lock()
	gen := max(dc.host.Generation, 1)
	dc.mu.Unlock()

	buildCmd := func() delivery.Command {
		var raw json.RawMessage
		if payload != nil {
			raw, _ = json.Marshal(payload)
		}
		return delivery.Command{
			V:                    delivery.ProtocolVersion,
			Kind:                 delivery.KindCommand,
			CommandID:            "ui-" + qwPaUUID(),
			ScopeRef:             scopeID,
			ExpectedGeneration:   gen,
			ExpectedGrantVersion: grantVersion,
			Action:               action,
			Payload:              raw,
		}
	}

	switch action {
	case "pause":
		reason := "user_paused"
		if m, ok := payload.(map[string]string); ok && m["reason"] != "" {
			reason = m["reason"]
		}
		resp, err := a.client.DeliveryPauseScope(ctx, key, true, reason)
		if err != nil {
			return delivery.Result{}, err
		}
		// P0-2: NEVER report confirmed when workerSynced is false!
		st := delivery.StatusPendingVerify
		if resp.WorkerSynced {
			st = delivery.StatusConfirmed
		}
		return delivery.EncodeResult("", st, resp), nil
	case "resume":
		resp, err := a.client.DeliveryPauseScope(ctx, key, false, "user_resumed")
		if err != nil {
			return delivery.Result{}, err
		}
		st := delivery.StatusPendingVerify
		if resp.WorkerSynced {
			st = delivery.StatusConfirmed
		}
		return delivery.EncodeResult("", st, resp), nil
	case "revoke":
		reason := "member_revoked_local"
		if m, ok := payload.(map[string]string); ok && m["reason"] != "" {
			reason = m["reason"]
		}
		resp, err := a.client.DeliveryRevokeScope(ctx, key, reason)
		if err != nil {
			return delivery.Result{}, err
		}
		// P0-2: Confirmed ONLY when BOTH worker and remote confirm; otherwise pending_verify.
		st := delivery.StatusPendingVerify
		if resp.WorkerRevoked && resp.RemoteConfirmed {
			st = delivery.StatusConfirmed
		}
		return delivery.EncodeResult("", st, resp), nil
	case "approve_outbound", "reject_outbound":
		// P1-2 unified contract: POST /api/delivery/scopes/approval {key, command}.
		return a.client.DeliveryApproval(ctx, key, buildCmd())
	case "away_mark_read":
		// P1-2 unified contract: POST /api/delivery/scopes/recap-read {key, command}.
		return a.client.DeliveryRecapRead(ctx, key, buildCmd())
	}

	return a.client.DeliveryCommand(ctx, key, taskID, buildCmd())
}

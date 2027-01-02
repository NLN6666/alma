//go:build !js

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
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
	mu                 sync.Mutex
	windowID           string
	host               api.DeliveryHostStatus
	hostHandedOff      bool // latched true ONLY after host.Enabled && host.Ready (P1-1 safe handoff)
	boundPanel         string
	boundUser          string
	fgProject          string
	fgHeartbeatStop    context.CancelFunc
	status             delivery.EngineStatusSnapshot
	sseSubs            map[string]api.DeliveryEventSubStatus
	botOverview        map[string]api.DeliveryBotOverviewItem
	cluster            api.ClusterStatusResp
	clusterSeen        bool
	recap              delivery.AwayRecapSnapshot
	lastSyncAt         time.Time
	lastErr            string
	refreshing         bool
	modeUpgrade            map[string]delivery.PilotMode // scopeId -> pending human confirmation
	sessionTokenInput      string                        // transient UI input buffer, wiped immediately after bind
	panelSessionTokens     map[string]string             // in-memory only (five-tuple -> renewable session token); NEVER persisted
	sessionGrantBlocked    bool                          // true when CollabPanel lacks /api/projects/{id}/delivery-session issuance
	sessionGrantBlockedMsg string                        // explicit blocked reason surfaced in UI
}

func (a *App) ensureDeliveryController() *deliveryController {
	s := &a.collab
	if s.bg != nil {
		return s.bg
	}
	dc := &deliveryController{
		windowID:           "main-" + qwPaUUID()[:8],
		modeUpgrade:        make(map[string]delivery.PilotMode),
		panelSessionTokens: make(map[string]string),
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
	stopHB := dc.fgHeartbeatStop
	dc.fgHeartbeatStop = nil
	dc.fgProject = ""
	dc.boundPanel = ""
	dc.boundUser = ""
	dc.status = delivery.EngineStatusSnapshot{Running: dc.host.Enabled && dc.host.Ready, Generation: dc.host.Generation}
	dc.sseSubs = nil
	dc.botOverview = nil
	dc.recap = delivery.AwayRecapSnapshot{}
	dc.modeUpgrade = make(map[string]delivery.PilotMode)
	dc.sessionTokenInput = ""
	dc.panelSessionTokens = make(map[string]string)
	dc.sessionGrantBlocked = false
	dc.sessionGrantBlockedMsg = ""
	dc.mu.Unlock()
	if stopHB != nil {
		stopHB()
	}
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
	sseMap := make(map[string]api.DeliveryEventSubStatus)
	botMap := make(map[string]api.DeliveryBotOverviewItem)

	identityKey := a.deliveryScopeKeyFor(panel, user, "", "")
	if subs, serr := cl.DeliveryEventsStatus(ctx, identityKey); serr == nil {
		for _, sub := range subs {
			sseMap[sub.ScopeID] = sub
		}
	}
	if items, berr := cl.DeliveryBotOverview(ctx, identityKey); berr == nil {
		for _, it := range items {
			botMap[it.ProjectID] = it
		}
	}

	if svcSt.Host.Enabled && svcSt.Host.Ready {
		gen := max(svcSt.Host.Generation, 1)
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
	dc.sseSubs = sseMap
	dc.botOverview = botMap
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

func (a *App) deliverySetLastError(msg string) {
	dc := a.ensureDeliveryController()
	if dc == nil {
		return
	}
	dc.mu.Lock()
	dc.lastErr = msg
	dc.mu.Unlock()
}

func (a *App) deliveryScopeEventStatus(scopeID string) (api.DeliveryEventSubStatus, bool) {
	if a.collab.bg == nil || scopeID == "" {
		return api.DeliveryEventSubStatus{}, false
	}
	dc := a.collab.bg
	dc.mu.Lock()
	defer dc.mu.Unlock()
	sub, ok := dc.sseSubs[scopeID]
	return sub, ok
}

func (a *App) deliveryScopePriority(projectID string) int {
	if a.collab.bg == nil || projectID == "" {
		return 50
	}
	dc := a.collab.bg
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if it, ok := dc.botOverview[projectID]; ok {
		return it.Priority
	}
	return 50
}

// deliverySubscribeProjectEvents registers an explicitly user-authorized project SSE
// stream on server-go's sole deliveryevents.Broker (/api/delivery/events/subscribe).
// Refuses empty tokens, MCP tokens (cpat_*), and the native global control token.
func (a *App) deliverySubscribeProjectEvents(ctx context.Context, panel, user, project, panelSessionToken string, leaseSec int) error {
	if a.client == nil {
		return api.ErrDeliveryWorkerUnavailable
	}
	tok := strings.TrimSpace(panelSessionToken)
	if tok == "" {
		return errors.New("delivery: panel-scoped session token is required to subscribe to project SSE")
	}
	if strings.HasPrefix(strings.ToLower(tok), "cpat_") {
		return errors.New("delivery: MCP tokens are forbidden for project SSE subscriptions")
	}
	if ctrlTok := strings.TrimSpace(a.client.DeliveryControlToken); ctrlTok != "" && tok == ctrlTok {
		return errors.New("delivery: refusing to pass global native control token as panel session token")
	}
	key := a.deliveryScopeKeyFor(panel, user, project, "")
	if leaseSec <= 0 {
		leaseSec = 3600
	}
	sub, err := a.client.DeliveryEventsSubscribe(ctx, api.DeliveryEventsSubscribeReq{
		Key:            key,
		PanelURL:       strings.TrimRight(strings.TrimSpace(panel), "/"),
		CredentialKind: "project_session",
		SessionToken:   tok,
		LeaseSeconds:   leaseSec,
	})
	if err != nil {
		a.deliverySetLastError(formatDeliveryClientErr(err))
		return err
	}
	if dc := a.ensureDeliveryController(); dc != nil {
		dc.mu.Lock()
		if dc.sseSubs == nil {
			dc.sseSubs = make(map[string]api.DeliveryEventSubStatus)
		}
		dc.sseSubs[sub.ScopeID] = sub
		dc.mu.Unlock()
	}
	return nil
}

// deliveryUnsubscribeProjectEvents stops the project SSE stream on server-go's Broker.
func (a *App) deliveryUnsubscribeProjectEvents(ctx context.Context, panel, user, project string) error {
	if a.client == nil {
		return api.ErrDeliveryWorkerUnavailable
	}
	key := a.deliveryScopeKeyFor(panel, user, project, "")
	if _, err := a.client.DeliveryEventsUnsubscribe(ctx, key); err != nil {
		a.deliverySetLastError(formatDeliveryClientErr(err))
		return err
	}
	sid := delivery.ScopeIDOf(panel, user, project)
	if dc := a.collab.bg; dc != nil {
		dc.mu.Lock()
		delete(dc.sseSubs, sid)
		dc.mu.Unlock()
	}
	return nil
}

// deliverySetProjectPriority updates background project priority (0..100) via
// server-go POST /api/delivery/bot/priority (which forwards action=set_priority to worker).
func (a *App) deliverySetProjectPriority(ctx context.Context, panel, user, project string, priority int) error {
	if a.client == nil {
		return api.ErrDeliveryWorkerUnavailable
	}
	if priority < 0 || priority > 100 {
		return errors.New("delivery: priority must be within 0..100")
	}
	key := a.deliveryScopeKeyFor(panel, user, project, "")
	synced, err := a.client.DeliveryBotPriority(ctx, key, priority)
	if err != nil {
		a.deliverySetLastError(formatDeliveryClientErr(err))
		return err
	}
	_ = a.deliveryRefreshSync(ctx)
	if !synced && a.deliveryManagedBySidecar() {
		a.deliverySetLastError("优先级已保存，但后台 worker 同步待核实。")
	}
	return nil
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

func deliverySessionCacheKey(panel, user, project, deviceID string, memberEpoch int64) string {
	if memberEpoch <= 0 {
		memberEpoch = 1
	}
	return strings.Join([]string{
		strings.TrimRight(strings.TrimSpace(panel), "/"),
		strings.TrimSpace(user),
		strings.TrimSpace(project),
		strings.TrimSpace(deviceID),
		fmt.Sprint(memberEpoch),
	}, "\x00")
}

// deliveryBindAndSubscribeProject binds a real, renewable CollabPanel project session
// on server-go (POST /api/delivery/scopes/session, kind="renewable_project") and subscribes
// to server-go's sole deliveryevents.Broker (POST /api/delivery/events/subscribe) from the
// real desktop authorization flow (P0-1 / B07-B09). Refuses empty, MCP (cpat_*), or control tokens.
func (a *App) deliveryBindAndSubscribeProject(ctx context.Context, g avatarGrant, panelSessionToken string, leaseSec int) error {
	if a.client == nil {
		return api.ErrDeliveryWorkerUnavailable
	}
	tok := strings.TrimSpace(panelSessionToken)
	if tok == "" {
		return errors.New("delivery: renewable panel project session token is required (not bound)")
	}
	if strings.HasPrefix(strings.ToLower(tok), "cpat_") {
		return errors.New("delivery: MCP tokens are forbidden for project SSE subscriptions")
	}
	if ctrlTok := strings.TrimSpace(a.client.DeliveryControlToken); ctrlTok != "" && tok == ctrlTok {
		return errors.New("delivery: refusing to pass global native control token as panel session token")
	}
	if strings.TrimSpace(g.Panel) == "" || strings.TrimSpace(g.User) == "" || strings.TrimSpace(g.Project) == "" {
		return errors.New("delivery: verified panel, user, and project identity are required to bind project session")
	}
	if leaseSec <= 0 {
		leaseSec = 3600
	}
	key := a.deliveryScopeKeyFor(g.Panel, g.User, g.Project, g.DeviceID)
	if key.DeviceID == "" {
		return errors.New("delivery: verified deviceId is required to bind project session")
	}
	var bindReq api.DeliverySessionBindReq
	bindReq.Key = key
	bindReq.Session.SessionRef = "sess:" + delivery.ScopeIDOf(g.Panel, g.User, g.Project)
	bindReq.Session.Kind = "renewable_project"
	bindReq.Session.Scope = key
	bindReq.Session.AllowSSE = true
	bindReq.Session.AllowRead = true
	bindReq.Session.AllowWrite = true
	bindReq.Session.Renewable = true
	bindReq.Session.ExpiresAt = time.Now().UTC().Add(time.Duration(leaseSec) * time.Second).Format(time.RFC3339)
	bindReq.Session.SessionEpoch = 1
	bindReq.TTLSec = int64(leaseSec)
	if _, err := a.client.DeliveryBindSession(ctx, bindReq); err != nil {
		a.deliverySetLastError(formatDeliveryClientErr(err))
		return err
	}
	if err := a.deliverySubscribeProjectEvents(ctx, g.Panel, g.User, g.Project, tok, leaseSec); err != nil {
		return err
	}
	a.deliverySetPanelSessionTokenForScope(key.InstanceID, key.UserID, key.ProjectID, key.DeviceID, key.MemberEpoch, tok)
	return nil
}

// deliverySetPanelSessionTokenForScope caches a real in-memory renewable session token
// strictly scoped to (instance, user, project, device, memberEpoch) so different projects
// or users on the same panel instance NEVER reuse the wrong project session (P0-1).
func (a *App) deliverySetPanelSessionTokenForScope(panel, user, project, deviceID string, memberEpoch int64, token string) {
	dc := a.ensureDeliveryController()
	if dc == nil {
		return
	}
	k := deliverySessionCacheKey(panel, user, project, deviceID, memberEpoch)
	tok := strings.TrimSpace(token)
	dc.mu.Lock()
	if dc.panelSessionTokens == nil {
		dc.panelSessionTokens = make(map[string]string)
	}
	if tok == "" {
		delete(dc.panelSessionTokens, k)
	} else {
		dc.panelSessionTokens[k] = tok
	}
	dc.mu.Unlock()
}

func (a *App) deliveryPanelSessionTokenForScope(panel, user, project, deviceID string, memberEpoch int64) string {
	if a.collab.bg == nil {
		return ""
	}
	k := deliverySessionCacheKey(panel, user, project, deviceID, memberEpoch)
	dc := a.collab.bg
	dc.mu.Lock()
	defer dc.mu.Unlock()
	return dc.panelSessionTokens[k]
}

// deliverySessionGrantStatus reports whether CollabPanel lacked project-scoped renewable
// session issuance (/api/projects/{id}/delivery-session) on the last attempt.
func (a *App) deliverySessionGrantStatus() (blocked bool, msg string) {
	if a.collab.bg == nil {
		return false, ""
	}
	dc := a.collab.bg
	dc.mu.Lock()
	defer dc.mu.Unlock()
	return dc.sessionGrantBlocked, dc.sessionGrantBlockedMsg
}

// deliveryAcquireProjectSessionToken obtains a short-lived project-scoped renewable token
// preferentially from the already logged-in authorized native CollabPanel session
// (POST /api/projects/{projectID}/delivery-session) — NEVER reusing browser cookies or MCP tokens.
// When the panel lacks session issuance capability, marks the capability explicitly blocked.
func (a *App) deliveryAcquireProjectSessionToken(ctx context.Context, panel, user, project, deviceID string, memberEpoch int64) (string, int, error) {
	if memberEpoch <= 0 {
		memberEpoch = 1
	}
	if tok := a.deliveryPanelSessionTokenForScope(panel, user, project, deviceID, memberEpoch); tok != "" {
		return tok, 3600, nil
	}
	dc := a.ensureDeliveryController()
	if !a.collab.native.connected || a.collab.native.session == nil || a.collab.native.session.Client == nil {
		return "", 0, errors.New("delivery: sign in to native CollabPanel session to acquire a project-scoped renewable token")
	}
	if strings.TrimSpace(a.collab.native.session.Session.UserID) != strings.TrimSpace(user) {
		return "", 0, errors.New("delivery: logged-in native CollabPanel user does not match requested scope user")
	}
	if normPanel := strings.TrimRight(strings.TrimSpace(panel), "/"); normPanel != "" && strings.HasPrefix(strings.ToLower(normPanel), "http") {
		sessBase := strings.TrimRight(strings.TrimSpace(a.collab.native.session.Base), "/")
		if sessBase != "" && !strings.EqualFold(sessBase, normPanel) {
			return "", 0, errors.New("delivery: logged-in native CollabPanel instance does not match requested scope panel")
		}
	}
	grant, err := a.collab.native.session.Client.IssueProjectSessionToken(ctx, project, deviceID)
	if err != nil {
		if errors.Is(err, collab.ErrProjectSessionGrantUnsupported) {
			if dc != nil {
				dc.mu.Lock()
				dc.sessionGrantBlocked = true
				dc.sessionGrantBlockedMsg = err.Error()
				dc.mu.Unlock()
			}
		}
		return "", 0, err
	}
	if dc != nil {
		dc.mu.Lock()
		dc.sessionGrantBlocked = false
		dc.sessionGrantBlockedMsg = ""
		dc.mu.Unlock()
	}
	a.deliverySetPanelSessionTokenForScope(panel, user, project, deviceID, memberEpoch, grant.Token)
	return grant.Token, grant.TTLSec, nil
}

// deliverySyncGrant persists the grant file and registers/updates scope authority
// through server-go's POST /api/delivery/scopes (carrying single-task TaskID,
// panelGrantVersion, dependsOnGroup, preparingCheckpoint, and checking workerSynced honestly).
func (a *App) deliverySyncGrant(grantPath string, g avatarGrant) {
	a.deliverySyncGrantWithConfirm(grantPath, g, false)
}

func (a *App) deliverySyncGrantWithConfirm(grantPath string, g avatarGrant, userConfirmed bool) {
	dc := a.ensureDeliveryController()
	if dc == nil || g.Panel == "" || g.User == "" || g.Project == "" {
		return
	}
	// Detect narrowing vs previous on-disk grant so we bump PolicyGeneration and fail closed on sync error (#1).
	narrowed := false
	if grantPath != "" {
		if prev, ok, perr := loadAvatarGrant(grantPath); perr == nil && ok {
			if delivery.PilotModeRank(delivery.NormalizePilotMode(g.PilotMode)) < delivery.PilotModeRank(delivery.NormalizePilotMode(prev.PilotMode)) ||
				delivery.LeavePolicyRank(delivery.NormalizeLeavePolicy(g.LeavePolicy)) < delivery.LeavePolicyRank(delivery.NormalizeLeavePolicy(prev.LeavePolicy)) ||
				(prev.AllowOnLockScreen && !g.AllowOnLockScreen) ||
				(g.Task != "" && g.Task != prev.Task) {
				narrowed = true
			}
			if g.PolicyGeneration <= prev.PolicyGeneration {
				g.PolicyGeneration = prev.PolicyGeneration + 1
			}
		} else if g.PolicyGeneration <= 0 {
			g.PolicyGeneration = 1
		}
		// Persist updated grant (PilotMode / LeavePolicy / AllowOnLockScreen / PolicyGeneration) to disk FIRST
		// so even if server-go is unreachable, the worker's strict disk-grant intersection takes effect immediately.
		if err := saveAvatarGrant(grantPath, g); err != nil {
			dc.mu.Lock()
			dc.lastErr = "本机授权文件写入失败：" + err.Error()
			dc.mu.Unlock()
			return
		}
	}
	if a.client == nil {
		return
	}
	key := a.deliveryScopeKeyFor(g.Panel, g.User, g.Project, g.DeviceID)
	ctx, cancel := a.deliveryCtx()
	defer cancel()

	// Never re-register a locally revoked grant as active! Route directly to revoke and unsubscribe SSE.
	if g.Status == "Revoked" || g.PendingSyncOp == "revoke" {
		_ = a.deliveryUnsubscribeProjectEvents(ctx, g.Panel, g.User, g.Project)
		resp, err := a.client.DeliveryRevokeScope(ctx, key, firstNonEmptyUI(g.PendingOperationID, "member_revoked_local"))
		_ = a.deliveryRefreshSync(ctx)
		if err != nil {
			dc.mu.Lock()
			dc.lastErr = "本机已撤销，远端撤权待确认：" + formatDeliveryClientErr(err)
			dc.mu.Unlock()
		} else if resp.RemotePending || !resp.WorkerRevoked {
			dc.mu.Lock()
			dc.lastErr = "本机已撤销，远端撤权待确认。"
			dc.mu.Unlock()
		}
		a.menusTrayMenu()
		return
	}

	echoMode := echoModeString(delivery.NormalizePilotMode(g.PilotMode))
	echoLeave := echoLeavePolicyString(delivery.NormalizeLeavePolicy(g.LeavePolicy))
	confirmSummary := ""
	if userConfirmed {
		confirmSummary = "confirm:" + echoMode
	}

	resp, err := a.client.DeliveryRegisterScope(ctx, api.DeliveryRegisterScopeReq{
		Key:                 key,
		TaskID:              g.Task,
		PanelGrantVersion:   g.GrantVersion,
		DependsOnGroup:      g.DependsOnGroup,
		PreparingCheckpoint: g.PreparingCheckpoint,
		GrantRef:            grantPath,
		Mode:                echoMode,
		LeavePolicy:         echoLeave,
		LockScreenAllow:     g.AllowOnLockScreen,
		UserConfirmed:       userConfirmed,
		ConfirmSummary:      confirmSummary,
	})
	if err != nil {
		if narrowed {
			// Defense-in-depth on failed narrowing/downgrade sync: attempt pause on server-go
			// while the already-persisted disk grant enforces strict intersection in the worker.
			_, _ = a.client.DeliveryPauseScope(ctx, key, true, "narrowing_sync_failed")
			dc.mu.Lock()
			dc.lastErr = "权限收窄已落盘生效，但服务端同步失败（待核实）：" + formatDeliveryClientErr(err)
			dc.mu.Unlock()
			return
		}
		dc.mu.Lock()
		dc.lastErr = formatDeliveryClientErr(err)
		dc.mu.Unlock()
		return
	}
	if g.Status == "Paused" {
		if pResp, pErr := a.client.DeliveryPauseScope(ctx, key, true, "grant_paused"); pErr != nil || !pResp.WorkerSynced {
			dc.mu.Lock()
			dc.lastErr = "暂停状态已落盘，但后台 worker 同步待核实。"
			dc.mu.Unlock()
		}
	} else if g.Status == "Active" && delivery.NormalizeLeavePolicy(g.LeavePolicy) != delivery.LeavePauseOnLeave {
		// P0-1 / B07-B09: Acquire renewable project-scoped token preferentially from the
		// already logged-in authorized native CollabPanel session (never browser cookies or MCP tokens).
		tok, ttlSec, aerr := a.deliveryAcquireProjectSessionToken(ctx, key.InstanceID, key.UserID, key.ProjectID, key.DeviceID, key.MemberEpoch)
		if tok != "" {
			if serr := a.deliveryBindAndSubscribeProject(ctx, g, tok, ttlSec); serr != nil {
				dc.mu.Lock()
				dc.lastErr = "后台事件订阅未就绪（已降级待核实）：" + formatDeliveryClientErr(serr)
				dc.mu.Unlock()
			}
		} else if errors.Is(aerr, collab.ErrProjectSessionGrantUnsupported) {
			dc.mu.Lock()
			dc.lastErr = "面板不支持项目限定会话签发（/api/projects/{id}/delivery-session），事件订阅已阻断（禁止复用浏览器 Cookie）。"
			dc.mu.Unlock()
		} else {
			dc.mu.Lock()
			dc.lastErr = "已保存后台策略，但尚未取得可续期项目会话，事件订阅未开启。"
			dc.mu.Unlock()
		}
	}
	if rerr := a.deliveryRefreshSync(ctx); rerr != nil {
		dc.mu.Lock()
		dc.lastErr = formatDeliveryClientErr(rerr)
		dc.mu.Unlock()
	}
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

// deliveryStopForegroundHeartbeat stops any active foreground lease renewal ticker.
func (a *App) deliveryStopForegroundHeartbeat() {
	if a.collab.bg == nil {
		return
	}
	dc := a.collab.bg
	dc.mu.Lock()
	stop := dc.fgHeartbeatStop
	dc.fgHeartbeatStop = nil
	dc.fgProject = ""
	dc.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// deliveryStartForegroundHeartbeat renews the 45s foreground lease every 20s while
// the user stays on the project page so foreground presence never expires spuriously.
func (a *App) deliveryStartForegroundHeartbeat(key api.DeliveryScopeKey, windowID string) {
	dc := a.ensureDeliveryController()
	if dc == nil || a.client == nil || key.ProjectID == "" {
		return
	}
	cl := a.client
	baseCtx := a.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	dc.mu.Lock()
	if dc.fgProject == key.ProjectID && dc.fgHeartbeatStop != nil {
		dc.mu.Unlock()
		return
	}
	oldStop := dc.fgHeartbeatStop
	hbCtx, cancel := context.WithCancel(baseCtx)
	dc.fgProject = key.ProjectID
	dc.fgHeartbeatStop = cancel
	dc.mu.Unlock()
	if oldStop != nil {
		oldStop()
	}
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				reqCtx, reqCancel := context.WithTimeout(hbCtx, 4*time.Second)
				_, _ = cl.DeliveryUpdateForeground(reqCtx, api.DeliveryForegroundReq{
					Key:          key,
					WindowRef:    windowID,
					Active:       true,
					LeaseSeconds: 45,
					Reason:       string(delivery.LeaveReasonNone),
				})
				reqCancel()
			}
		}
	}()
}

// deliveryClaimedTaskIDsForScope collects confirmed active non-completed task IDs
// for ContinueClaimedOnly handoff when leaving a project page.
func (a *App) deliveryClaimedTaskIDsForScope(panel, user, projectID string) []string {
	st := a.deliveryStatus()
	sid := delivery.ScopeIDOf(panel, user, projectID)
	var out []string
	for _, sc := range st.Scopes {
		if sc.ScopeID != sid {
			continue
		}
		for _, r := range sc.Runs {
			if r.ExecutionID != "" && r.Cycle > 0 && r.LocalState != "Completed" && r.PendingOpType != "task.execution.claim" && r.TaskID != "" {
				out = append(out, r.TaskID)
			}
		}
	}
	return out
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
		if !inForeground {
			a.deliveryStopForegroundHeartbeat()
		}
		return
	}
	key := a.deliveryScopeKeyFor(a.collab.panel, user, projectID, "")
	req := api.DeliveryForegroundReq{
		Key:          key,
		WindowRef:    dc.windowID,
		Active:       inForeground,
		LeaseSeconds: 45,
		Reason:       string(reason),
	}
	if !inForeground {
		a.deliveryStopForegroundHeartbeat()
		req.ClaimedNow = a.deliveryClaimedTaskIDsForScope(a.collab.panel, user, projectID)
	}
	ctx, cancel := a.deliveryCtx()
	defer cancel()
	resp, err := a.client.DeliveryUpdateForeground(ctx, req)
	if err != nil {
		dc.mu.Lock()
		dc.lastErr = formatDeliveryClientErr(err)
		dc.mu.Unlock()
	} else {
		if !resp.WorkerSynced && dc.hostHandedOff {
			dc.mu.Lock()
			dc.lastErr = "前台状态已记录，但后台 worker 同步待核实。"
			dc.mu.Unlock()
		}
		if inForeground {
			a.deliveryStartForegroundHeartbeat(key, dc.windowID)
		}
	}
	_ = a.deliveryRefreshSync(ctx)
}

// deliveryExplicitStopAll sends stop to the sole alma-delivery worker via server-go.
func (a *App) deliveryExplicitStopAll() {
	a.deliveryStopForegroundHeartbeat()
	if a.client == nil {
		return
	}
	dc := a.ensureDeliveryController()
	ctx, cancel := a.deliveryCtx()
	defer cancel()
	if _, err := a.deliverySendCommandForKey(ctx, api.DeliveryScopeKey{}, "", "global", 0, "stop", nil); err != nil && dc != nil {
		dc.mu.Lock()
		dc.lastErr = formatDeliveryClientErr(err)
		dc.mu.Unlock()
	}
	_ = a.deliveryRefreshSync(ctx)
	a.menusTrayMenu()
}

// deliveryIngestProjectEvent forwards SSE/Gitea/revoke/session hints via server-go.
func (a *App) deliveryIngestProjectEvent(projectID, eventType, taskID, reason string) {
	if a.client == nil {
		return
	}
	dc := a.ensureDeliveryController()
	user := a.collab.activeUserID()
	if a.collab.panel == "" || user == "" || projectID == "" {
		return
	}
	key := a.deliveryScopeKeyFor(a.collab.panel, user, projectID, "")
	sid := delivery.ScopeIDOf(a.collab.panel, user, projectID)
	go func() {
		ctx, cancel := a.deliveryCtx()
		defer cancel()
		var err error
		switch eventType {
		case "view.revoked":
			_, err = a.client.DeliveryRevokeScope(ctx, key, firstNonEmptyUI(reason, "view_revoked"))
		case "session.expired":
			_, err = a.client.DeliveryPauseScope(ctx, key, true, firstNonEmptyUI(reason, "session_expired"))
		default:
			_, err = a.deliverySendCommandForKey(ctx, key, taskID, sid, 0, "reverify", map[string]string{
				"taskId": taskID,
				"reason": firstNonEmptyUI(reason, eventType),
			})
		}
		if err != nil && dc != nil {
			dc.mu.Lock()
			dc.lastErr = formatDeliveryClientErr(err)
			dc.mu.Unlock()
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
		_, _ = a.client.DeliveryEventsUnsubscribe(ctx, key)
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
		_, _ = a.client.DeliveryEventsUnsubscribe(ctx, key)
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

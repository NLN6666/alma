//go:build !js

package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

type p13InviteEntry struct {
	InviteID       string
	GroupID        string
	InviteeUserID  string
	InviteeDevID   string
	Status         string // pending | accepted | rejected | revoked
	ExpiresAt      string
	VisibleFromSeq int64
}

type p13MessageItem struct {
	Seq           int64
	ClientMsgID   string
	SenderUser    string
	SenderDevice  string
	MemberEpoch   int64
	Body          string
	Revoked       bool
	DeliveryState string // local_pending | center_received | delivered | read | recalled | unconfirmed_offline
	CreatedAt     string
}

type p13GroupTimeline struct {
	GroupID        string
	VisibleFromSeq int64
	LastSeq        int64
	DeliveredSeq   int64
	ReadSeq        int64
	Messages       []p13MessageItem
	PeerReceipts   map[int64][]api.CenterMessageReceipt // seq -> real receiver-side receipts from GET /v1/messages/receipts
}

type p13State struct {
	mu sync.Mutex

	// Monotonic session generation incremented on every login, sign-out, local-only switch,
	// or device revocation so late responses from a previous account/session are ALWAYS dropped (#2 CEN02/CEN06).
	sessionGen uint64

	// CEN01: default safe local-only mode (zero registration/discovery/upload).
	localOnly bool

	// Trusted center gateways (comma-separated URLs for CEN05 failover).
	endpointsInput string
	client         *api.CenterClient
	activeGateway  string
	centerHealth   string // local_only | online | degraded | offline
	lastSyncAt     string

	// In-memory panel token input for /v1/auth/exchange (never persisted to disk or logs).
	panelTokenInput string
	session         *api.CenterSession

	// CEN02: explicit verified Gitea binding + same-name collision detection.
	panelUsernameInput string
	giteaInstanceInput string
	giteaUserIDInput   string
	giteaUsernameInput string
	giteaVerified      bool
	boundIdentity      *api.DeliveryClusterIdentityBinding
	knownBindings      []api.DeliveryClusterIdentityBinding
	sameNameWarning    string

	// CEN02/CEN04: device directory, opt-in discoverability, group-scoped discovery & presence heartbeat.
	devices           []api.CenterDevice
	discoverable      bool
	discoveredDevices []api.CenterDiscoverableDevice
	discoveredGroupID string
	heartbeatCancel   context.CancelFunc

	// CEN03: device-targeted invites.
	inviteGroupInput    string
	inviteUserInput     string
	inviteDeviceInput   string
	inviteActionIDInput string
	invites             []p13InviteEntry

	// CEN05/CEN06/CEN07: center group timelines, delivery/read cursors, recall & removal.
	activeGroupInput      string
	composeInput          string
	removeMemberUserInput string
	groups                map[string]*p13GroupTimeline

	lastErr string
	notice  string
}

func (a *App) ensureP13State() *p13State {
	if a.collab.p13 != nil {
		return a.collab.p13
	}
	cl, _ := api.NewCenterClient(nil, nil)
	cl.SetLocalOnly(true)
	st := &p13State{
		localOnly:    true,
		client:       cl,
		centerHealth: "local_only",
		groups:       make(map[string]*p13GroupTimeline),
	}
	a.collab.p13 = st
	return st
}

func (a *App) p13StopHeartbeat() {
	if a.collab.p13 == nil {
		return
	}
	st := a.collab.p13
	st.mu.Lock()
	cancel := st.heartbeatCancel
	st.heartbeatCancel = nil
	st.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *App) p13StartHeartbeat() {
	st := a.ensureP13State()
	baseCtx := a.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	st.mu.Lock()
	old := st.heartbeatCancel
	hbCtx, cancel := context.WithCancel(baseCtx)
	st.heartbeatCancel = cancel
	st.mu.Unlock()
	if old != nil {
		old()
	}
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				reqCtx, reqCancel := context.WithTimeout(hbCtx, 5*time.Second)
				_ = a.p13HeartbeatOnce(reqCtx)
				reqCancel()
			}
		}
	}()
}

func (a *App) p13SyncServerHealth(ctx context.Context, localOnly *bool, health string) {
	if a.client == nil {
		return
	}
	_, _ = a.client.ClusterSetHealth(ctx, localOnly, health)
}

// purgeUserDataLocked wipes ALL account/device/group-scoped caches and form buffers
// on sign-out, local-only switch, account switch, or device revocation (#2 CEN02/CEN06).
func (st *p13State) purgeUserDataLocked() {
	st.sessionGen++
	st.session = nil
	st.devices = nil
	st.discoverable = false
	st.discoveredDevices = nil
	st.discoveredGroupID = ""
	st.invites = nil
	st.groups = make(map[string]*p13GroupTimeline)
	st.boundIdentity = nil
	st.sameNameWarning = ""
	st.giteaVerified = false
	st.panelTokenInput = ""
	st.panelUsernameInput = ""
	st.giteaInstanceInput = ""
	st.giteaUserIDInput = ""
	st.giteaUsernameInput = ""
	st.inviteGroupInput = ""
	st.inviteUserInput = ""
	st.inviteDeviceInput = ""
	st.inviteActionIDInput = ""
	st.activeGroupInput = ""
	st.composeInput = ""
	st.removeMemberUserInput = ""
}

// groupKeyLocked scopes cached timelines to (instanceId, userId, deviceId, groupId) so
// two accounts or devices in the same process NEVER share a cache slot (#2 CEN02/CEN06).
func (st *p13State) groupKeyLocked(groupID string) string {
	gid := strings.TrimSpace(groupID)
	if st.session == nil {
		return "\x00anon\x00" + gid
	}
	return st.session.InstanceID + "\x00" + st.session.UserID + "\x00" + st.session.DeviceID + "\x00" + gid
}

// groupTimeline returns the active session's cached timeline for groupID (read-only lookup).
func (st *p13State) groupTimeline(groupID string) (*p13GroupTimeline, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.session == nil {
		return nil, false
	}
	tl, ok := st.groups[st.groupKeyLocked(groupID)]
	return tl, ok
}

// p13SetLocalOnly switches between CEN01 local-only mode and center-enabled mode.
// Turning on local-only stops heartbeats, purges ALL center session/group/invite/identity caches,
// and keeps local chats untouched.
func (a *App) p13SetLocalOnly(ctx context.Context, localOnly bool) error {
	st := a.ensureP13State()
	if localOnly {
		a.p13StopHeartbeat()
	}
	st.mu.Lock()
	st.localOnly = localOnly
	st.client.SetLocalOnly(localOnly)
	if localOnly {
		st.client.SignOut()
		st.purgeUserDataLocked()
		st.centerHealth = "local_only"
		st.activeGateway = ""
		st.lastErr = ""
		st.notice = "Local-only mode active: zero device registration or local history upload."
	} else {
		st.centerHealth = "offline"
		st.notice = "Center collaboration enabled. Sign in via CollabPanel token exchange to connect."
	}
	health := st.centerHealth
	st.mu.Unlock()
	if localOnly {
		a.p14PurgeUserData()
	}
	a.p13SyncServerHealth(ctx, &localOnly, health)
	return nil
}

// p13ConfigureEndpoints validates and installs one or more center gateway URLs (CSV).
func (a *App) p13ConfigureEndpoints(rawCSV string) error {
	st := a.ensureP13State()
	parts := strings.Split(rawCSV, ",")
	var eps []string
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			eps = append(eps, s)
		}
	}
	if err := st.client.SetEndpoints(eps); err != nil {
		st.mu.Lock()
		st.lastErr = err.Error()
		st.mu.Unlock()
		return err
	}
	st.mu.Lock()
	st.endpointsInput = strings.Join(st.client.Endpoints(), ", ")
	st.activeGateway = st.client.ActiveEndpoint()
	st.lastErr = ""
	st.mu.Unlock()
	return nil
}

// p13LoginExchange authenticates against clusterserver POST /v1/auth/exchange using
// a CollabPanel token (verified by center via /api/auth/whoami) and starts 15s heartbeats.
func (a *App) p13LoginExchange(ctx context.Context, panelToken, deviceID string) (api.CenterSession, error) {
	st := a.ensureP13State()
	if strings.TrimSpace(deviceID) == "" {
		if d, err := loadOrCreateDeviceID(avatarStoreDir()); err == nil {
			deviceID = d
		}
	}
	sess, err := st.client.AuthExchange(ctx, panelToken, deviceID, 24*3600)
	if err != nil {
		a.p13RecordCenterError(ctx, err)
		return api.CenterSession{}, err
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	st.mu.Lock()
	// Switching or starting a new session purges any previous user/device's cached groups/invites/bindings (#2 / P0-3).
	switched := st.session == nil || st.session.InstanceID != sess.InstanceID || st.session.UserID != sess.UserID || st.session.DeviceID != sess.DeviceID
	if switched {
		st.purgeUserDataLocked()
	} else {
		st.sessionGen++
	}
	cp := sess
	cp.DeviceProof = "" // P0-6: keep deviceProof strictly inside CenterClient memory, never in UI state or logs
	st.session = &cp
	st.panelTokenInput = "" // wipe transient token input from UI buffer immediately
	st.centerHealth = "online"
	st.activeGateway = st.client.ActiveEndpoint()
	st.lastSyncAt = nowStr
	st.lastErr = ""
	st.notice = fmt.Sprintf("Signed in to center (%s / %s, epoch %d).", sess.InstanceID, sess.UserID, sess.MemberEpoch)
	st.mu.Unlock()
	if switched {
		a.p14PurgeUserData()
	}
	localFalse := false
	a.p13SyncServerHealth(ctx, &localFalse, "online")
	a.p13StartHeartbeat()
	_ = a.p13RefreshDevices(ctx)
	return cp, nil
}

// p13SignOut purges ALL center session/group/invite/identity caches and stops heartbeats
// while leaving local chats/files intact (CEN01 / #2).
func (a *App) p13SignOut(ctx context.Context) {
	a.p13StopHeartbeat()
	st := a.ensureP13State()
	st.mu.Lock()
	st.client.SignOut()
	st.purgeUserDataLocked()
	if st.localOnly {
		st.centerHealth = "local_only"
	} else {
		st.centerHealth = "offline"
	}
	health := st.centerHealth
	st.lastErr = ""
	st.notice = "Signed out of center; local conversations and files remain available."
	st.mu.Unlock()
	a.p14PurgeUserData()
	a.p13SyncServerHealth(ctx, nil, health)
}

// p13BindGiteaVerified binds an explicitly verified CollabPanel + Gitea identity via server-go
// /api/cluster/bindings (CEN02). NEVER guesses Gitea identity from CollabPanel username or ID;
// flags same-username collisions across instances and rejects unverified Gitea bindings.
func (a *App) p13BindGiteaVerified(ctx context.Context, panelUsername, giteaInstance, giteaUserID, giteaUsername string, verifiedByServer bool) error {
	st := a.ensureP13State()
	st.mu.Lock()
	sess := st.session
	known := append([]api.DeliveryClusterIdentityBinding(nil), st.knownBindings...)
	st.mu.Unlock()
	if sess == nil {
		err := errors.New("sign in to center before binding identity")
		st.mu.Lock()
		st.lastErr = err.Error()
		st.mu.Unlock()
		return err
	}
	giteaInstance = strings.TrimSpace(giteaInstance)
	giteaUserID = strings.TrimSpace(giteaUserID)
	giteaUsername = strings.TrimSpace(giteaUsername)
	panelUsername = strings.TrimSpace(panelUsername)

	// CEN02: Unverified Gitea binding MUST NOT be treated as valid!
	if (giteaInstance != "" || giteaUserID != "" || giteaUsername != "") && !verifiedByServer {
		err := errors.New("Gitea identity must be explicitly verified with stable user ID before binding (guessing from panel username/ID is forbidden)")
		st.mu.Lock()
		st.lastErr = err.Error()
		st.mu.Unlock()
		return err
	}
	if verifiedByServer && (giteaInstance == "" || giteaUserID == "") {
		err := errors.New("verified Gitea binding requires both Gitea instance URL and stable Gitea user ID")
		st.mu.Lock()
		st.lastErr = err.Error()
		st.mu.Unlock()
		return err
	}

	// CEN02: Detect BOTH Gitea binding conflicts (hard reject) AND same-username collisions (warning).
	var collision string
	for _, b := range known {
		if giteaInstance != "" && giteaUserID != "" &&
			b.GiteaInstance == giteaInstance && b.GiteaUserID == giteaUserID &&
			(b.PanelInstance != sess.InstanceID || b.PanelUserID != sess.UserID) {
			err := fmt.Errorf("Gitea binding conflict: %s/%s is already bound to %s (%s)",
				giteaInstance, giteaUserID, b.PanelInstance, b.PanelUserID)
			st.mu.Lock()
			st.lastErr = err.Error()
			st.mu.Unlock()
			return err
		}
		if collision == "" && panelUsername != "" && strings.EqualFold(b.PanelUsername, panelUsername) &&
			(b.PanelInstance != sess.InstanceID || b.PanelUserID != sess.UserID) {
			collision = fmt.Sprintf("Same username %q exists on %s (%s); verify stable ID %s before continuing.",
				panelUsername, b.PanelInstance, b.PanelUserID, sess.UserID)
		}
	}

	binding := api.DeliveryClusterIdentityBinding{
		AlmaUserID:    sess.InstanceID + "|" + sess.UserID,
		PanelInstance: sess.InstanceID,
		PanelUserID:   sess.UserID,
		PanelUsername: panelUsername,
		GiteaInstance: giteaInstance,
		GiteaUserID:   giteaUserID,
		GiteaUsername: giteaUsername,
	}
	if a.client != nil {
		if err := a.client.ClusterBind(ctx, "bind", binding, nil); err != nil {
			st.mu.Lock()
			st.lastErr = err.Error()
			st.mu.Unlock()
			return err
		}
	}

	st.mu.Lock()
	cp := binding
	st.boundIdentity = &cp
	st.sameNameWarning = collision
	updated := false
	for i := range st.knownBindings {
		if st.knownBindings[i].PanelInstance == binding.PanelInstance && st.knownBindings[i].PanelUserID == binding.PanelUserID {
			st.knownBindings[i] = binding
			updated = true
			break
		}
	}
	if !updated {
		st.knownBindings = append(st.knownBindings, binding)
	}
	st.lastErr = ""
	st.notice = "Verified identity binding saved."
	st.mu.Unlock()
	return nil
}

func (a *App) p13UnbindIdentity(ctx context.Context) error {
	st := a.ensureP13State()
	st.mu.Lock()
	b := st.boundIdentity
	st.mu.Unlock()
	if b == nil {
		return nil
	}
	if a.client != nil {
		if err := a.client.ClusterBind(ctx, "unbind", *b, nil); err != nil {
			st.mu.Lock()
			st.lastErr = err.Error()
			st.mu.Unlock()
			return err
		}
	}
	st.mu.Lock()
	st.boundIdentity = nil
	st.sameNameWarning = ""
	st.lastErr = ""
	st.notice = "Identity binding removed."
	st.mu.Unlock()
	return nil
}

func (a *App) p13HeartbeatOnce(ctx context.Context) error {
	st := a.ensureP13State()
	st.mu.Lock()
	reqGen := st.sessionGen
	st.mu.Unlock()
	resp, err := st.client.Heartbeat(ctx)
	if err != nil {
		a.p13RecordCenterErrorForGroup(ctx, "", reqGen, err)
		return err
	}
	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return nil
	}
	prevHealth := st.centerHealth
	st.centerHealth = "online"
	st.activeGateway = st.client.ActiveEndpoint()
	st.lastSyncAt = resp.LastSeenAt
	st.lastErr = ""
	st.mu.Unlock()
	if prevHealth != "online" {
		localFalse := false
		a.p13SyncServerHealth(ctx, &localFalse, "online")
	}
	return nil
}

func (a *App) p13RefreshDevices(ctx context.Context) error {
	st := a.ensureP13State()
	st.mu.Lock()
	reqGen := st.sessionGen
	st.mu.Unlock()
	devs, err := st.client.ListDevices(ctx)
	if err != nil {
		a.p13RecordCenterErrorForGroup(ctx, "", reqGen, err)
		return err
	}
	sort.Slice(devs, func(i, j int) bool { return devs[i].DeviceID < devs[j].DeviceID })
	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return nil
	}
	st.devices = devs
	prevHealth := st.centerHealth
	st.centerHealth = "online"
	st.activeGateway = st.client.ActiveEndpoint()
	st.lastSyncAt = time.Now().UTC().Format(time.RFC3339)
	st.lastErr = ""
	st.mu.Unlock()
	if prevHealth != "online" {
		localFalse := false
		a.p13SyncServerHealth(ctx, &localFalse, "online")
	}
	return nil
}

// p13SetDiscoverability updates opt-in discoverability on center POST /v1/devices/discoverability (CEN02/CEN04).
func (a *App) p13SetDiscoverability(ctx context.Context, discoverable bool) error {
	st := a.ensureP13State()
	st.mu.Lock()
	reqGen := st.sessionGen
	st.mu.Unlock()
	val, err := st.client.SetDiscoverability(ctx, discoverable)
	if err != nil {
		a.p13RecordCenterErrorForGroup(ctx, "", reqGen, err)
		return err
	}
	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return nil
	}
	st.discoverable = val
	st.lastErr = ""
	if val {
		st.notice = "Device opted in to group-scoped discovery."
	} else {
		st.notice = "Device hidden from group discovery."
	}
	st.mu.Unlock()
	return nil
}

// p13DiscoverGroupDevices fetches opted-in active member devices for groupID via
// GET /v1/devices/discover?groupId=... (CEN02/CEN04).
func (a *App) p13DiscoverGroupDevices(ctx context.Context, groupID string) ([]api.CenterDiscoverableDevice, error) {
	st := a.ensureP13State()
	gid := strings.TrimSpace(groupID)
	st.mu.Lock()
	reqGen := st.sessionGen
	st.mu.Unlock()
	devs, err := st.client.DiscoverGroupDevices(ctx, gid)
	if err != nil {
		a.p13RecordCenterErrorForGroup(ctx, gid, reqGen, err)
		return nil, err
	}
	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return nil, errors.New("center session changed during discovery; stale response discarded")
	}
	st.discoveredDevices = devs
	st.discoveredGroupID = gid
	st.lastErr = ""
	st.notice = fmt.Sprintf("Discovered %d opted-in device(s) in group %s.", len(devs), gid)
	st.mu.Unlock()
	return devs, nil
}

// p13RefreshMessageReceipts queries real receiver-side delivery/read receipts from
// GET /v1/messages/receipts?groupId=...&seq=... (never sender self-report, CEN05-06).
func (a *App) p13RefreshMessageReceipts(ctx context.Context, groupID string, seq int64) ([]api.CenterMessageReceipt, error) {
	st := a.ensureP13State()
	gid := strings.TrimSpace(groupID)
	st.mu.Lock()
	if st.session == nil {
		st.mu.Unlock()
		return nil, api.ErrCenterNoSession
	}
	reqGen := st.sessionGen
	st.mu.Unlock()
	rcpts, err := st.client.MessageReceipts(ctx, gid, seq)
	if err != nil {
		a.p13RecordCenterErrorForGroup(ctx, gid, reqGen, err)
		return nil, err
	}
	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return nil, errors.New("center session changed during receipt fetch; stale response discarded")
	}
	tl := st.ensureGroupLocked(gid)
	if tl.PeerReceipts == nil {
		tl.PeerReceipts = make(map[int64][]api.CenterMessageReceipt)
	}
	tl.PeerReceipts[seq] = append([]api.CenterMessageReceipt(nil), rcpts...)
	// Update sender's view strictly from authoritative peer receipts (never self-report, P0-6).
	// When multiple peers exist, never display global "read" just because one peer read it.
	deliveredCnt, readCnt := 0, 0
	for _, r := range rcpts {
		if r.Delivered {
			deliveredCnt++
		}
		if r.Read {
			readCnt++
		}
	}
	totalPeers := len(rcpts)
	for i := range tl.Messages {
		if tl.Messages[i].Seq == seq && !tl.Messages[i].Revoked && totalPeers > 0 {
			switch {
			case readCnt == totalPeers:
				tl.Messages[i].DeliveryState = "read"
			case readCnt > 0:
				tl.Messages[i].DeliveryState = fmt.Sprintf("read (%d/%d)", readCnt, totalPeers)
			case deliveredCnt == totalPeers:
				tl.Messages[i].DeliveryState = "delivered"
			case deliveredCnt > 0 && tl.Messages[i].DeliveryState == "center_received":
				tl.Messages[i].DeliveryState = fmt.Sprintf("delivered (%d/%d)", deliveredCnt, totalPeers)
			}
		}
	}
	st.lastErr = ""
	st.mu.Unlock()
	return rcpts, nil
}

func (a *App) p13RevokeDevice(ctx context.Context, targetDeviceID string) error {
	st := a.ensureP13State()
	st.mu.Lock()
	reqGen := st.sessionGen
	st.mu.Unlock()
	revokedID, err := st.client.RevokeDevice(ctx, targetDeviceID)
	if err != nil {
		a.p13RecordCenterErrorForGroup(ctx, "", reqGen, err)
		return err
	}
	st.mu.Lock()
	selfRevoked := st.session != nil && (targetDeviceID == "" || revokedID == st.session.DeviceID)
	if selfRevoked {
		st.purgeUserDataLocked()
		st.centerHealth = "offline"
		st.notice = "Current device revoked; center session and cached group content cleared."
	} else {
		st.notice = fmt.Sprintf("Device %s revoked; remaining devices stay active.", revokedID)
	}
	st.lastErr = ""
	st.mu.Unlock()
	if selfRevoked {
		a.p13StopHeartbeat()
		a.p14PurgeUserData()
		a.p13SyncServerHealth(ctx, nil, "offline")
		return nil
	}
	_ = a.p13RefreshDevices(ctx)
	return nil
}

func (a *App) p13CreateInvite(ctx context.Context, groupID, inviteeUser, inviteeDev string) (api.CenterInviteCreated, error) {
	st := a.ensureP13State()
	res, err := st.client.CreateInvite(ctx, groupID, inviteeUser, inviteeDev, 24*3600)
	if err != nil {
		a.p13RecordCenterError(ctx, err)
		return api.CenterInviteCreated{}, err
	}
	st.mu.Lock()
	st.invites = append(st.invites, p13InviteEntry{
		InviteID:      res.InviteID,
		GroupID:       strings.TrimSpace(groupID),
		InviteeUserID: strings.TrimSpace(inviteeUser),
		InviteeDevID:  strings.TrimSpace(inviteeDev),
		Status:        "pending",
		ExpiresAt:     res.ExpiresAt,
	})
	st.inviteActionIDInput = res.InviteID
	st.activeGroupInput = strings.TrimSpace(groupID)
	st.lastErr = ""
	st.notice = fmt.Sprintf("Invite %s created for device %s.", res.InviteID, inviteeDev)
	st.mu.Unlock()
	return res, nil
}

func (a *App) p13AcceptInvite(ctx context.Context, inviteID string) (api.CenterInviteAccepted, error) {
	st := a.ensureP13State()
	res, err := st.client.AcceptInvite(ctx, inviteID)
	if err != nil {
		a.p13RecordCenterError(ctx, err)
		return api.CenterInviteAccepted{}, err
	}
	st.mu.Lock()
	updated := false
	for i := range st.invites {
		if st.invites[i].InviteID == inviteID {
			st.invites[i].Status = "accepted"
			st.invites[i].VisibleFromSeq = res.VisibleFromSeq
			updated = true
		}
	}
	if !updated {
		st.invites = append(st.invites, p13InviteEntry{
			InviteID:       inviteID,
			GroupID:        res.GroupID,
			Status:         "accepted",
			VisibleFromSeq: res.VisibleFromSeq,
		})
	}
	// P0-6: Rebuild timeline from scratch on join/re-join so pre-removal messages never linger.
	delete(st.groups, st.groupKeyLocked(res.GroupID))
	tl := st.ensureGroupLocked(res.GroupID)
	tl.VisibleFromSeq = res.VisibleFromSeq
	st.activeGroupInput = res.GroupID
	st.lastErr = ""
	st.notice = fmt.Sprintf("Joined group %s (visible from seq %d).", res.GroupID, res.VisibleFromSeq)
	st.mu.Unlock()
	return res, nil
}

func (a *App) p13RejectInvite(ctx context.Context, inviteID string) error {
	st := a.ensureP13State()
	if err := st.client.RejectInvite(ctx, inviteID); err != nil {
		a.p13RecordCenterError(ctx, err)
		return err
	}
	st.mu.Lock()
	for i := range st.invites {
		if st.invites[i].InviteID == inviteID {
			st.invites[i].Status = "rejected"
		}
	}
	st.lastErr = ""
	st.notice = fmt.Sprintf("Invite %s rejected.", inviteID)
	st.mu.Unlock()
	return nil
}

func (a *App) p13RevokeInvite(ctx context.Context, inviteID string) error {
	st := a.ensureP13State()
	if err := st.client.RevokeInvite(ctx, inviteID); err != nil {
		a.p13RecordCenterError(ctx, err)
		return err
	}
	st.mu.Lock()
	for i := range st.invites {
		if st.invites[i].InviteID == inviteID {
			st.invites[i].Status = "revoked"
		}
	}
	st.lastErr = ""
	st.notice = fmt.Sprintf("Invite %s revoked.", inviteID)
	st.mu.Unlock()
	return nil
}

func (a *App) p13RemoveMember(ctx context.Context, groupID, userID string) error {
	st := a.ensureP13State()
	if err := st.client.RemoveMember(ctx, groupID, userID); err != nil {
		a.p13RecordCenterError(ctx, err)
		return err
	}
	st.mu.Lock()
	st.lastErr = ""
	st.notice = fmt.Sprintf("Removed member %s from group %s (epoch incremented).", userID, groupID)
	st.mu.Unlock()
	return nil
}

// p13SendMessage sends a group message with deterministic clientMsgId idempotency.
// Distinguishes local_pending -> center_received (#seq) -> delivered -> read, and
// NEVER falsely marks a message delivered when the center is unreachable (CEN05/CEN07).
func (a *App) p13SendMessage(ctx context.Context, groupID, clientMsgID, body string) (api.CenterMessageSendResp, error) {
	st := a.ensureP13State()
	groupID = strings.TrimSpace(groupID)
	if strings.TrimSpace(clientMsgID) == "" {
		clientMsgID = "msg-" + qwPaUUID()
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)

	st.mu.Lock()
	reqGen := st.sessionGen
	st.activeGroupInput = groupID
	tl := st.ensureGroupLocked(groupID)
	senderUser, senderDev := "", ""
	var epoch int64
	if st.session != nil {
		senderUser = st.session.UserID
		senderDev = st.session.DeviceID
		epoch = st.session.MemberEpoch
	}
	tl.upsertLocalPending(p13MessageItem{
		ClientMsgID:   clientMsgID,
		SenderUser:    senderUser,
		SenderDevice:  senderDev,
		MemberEpoch:   epoch,
		Body:          body,
		DeliveryState: "local_pending",
		CreatedAt:     nowStr,
	})
	st.mu.Unlock()

	resp, err := st.client.SendMessage(ctx, groupID, clientMsgID, body)
	if err != nil {
		st.mu.Lock()
		if st.sessionGen == reqGen {
			tl := st.ensureGroupLocked(groupID)
			tl.markUnconfirmed(clientMsgID)
		}
		st.mu.Unlock()
		a.p13RecordCenterErrorForGroup(ctx, groupID, reqGen, err)
		return api.CenterMessageSendResp{}, err
	}

	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return resp, nil
	}
	tl = st.ensureGroupLocked(groupID)
	tl.confirmCenterReceived(clientMsgID, resp.Seq)
	prevHealth := st.centerHealth
	st.centerHealth = "online"
	st.activeGateway = st.client.ActiveEndpoint()
	st.lastSyncAt = time.Now().UTC().Format(time.RFC3339)
	st.lastErr = ""
	st.notice = fmt.Sprintf("Center received message #%d.", resp.Seq)
	st.mu.Unlock()
	if prevHealth != "online" {
		localFalse := false
		a.p13SyncServerHealth(ctx, &localFalse, "online")
	}
	return resp, nil
}

// p13CatchUp pulls ALL missed messages via paginated CatchUpPage (past 200 items, CEN05-06),
// respecting visibleFromSeq, propagating recalls, purging on 401/403 revocation, and dropping
// late responses if the user signed out or switched accounts mid-flight (#2 CEN06).
func (a *App) p13CatchUp(ctx context.Context, groupID string) ([]p13MessageItem, error) {
	st := a.ensureP13State()
	groupID = strings.TrimSpace(groupID)
	st.mu.Lock()
	if st.session == nil {
		st.mu.Unlock()
		return nil, api.ErrCenterNoSession
	}
	reqGen := st.sessionGen
	st.activeGroupInput = groupID
	tl := st.ensureGroupLocked(groupID)
	afterSeq := tl.VisibleFromSeq
	st.mu.Unlock()

	const pageSize = 200
	const maxPages = 50
	var allMsgs []api.CenterMessage
	cursor := afterSeq
	for pageNum := 0; pageNum < maxPages; pageNum++ {
		page, err := st.client.CatchUpPage(ctx, groupID, cursor, pageSize)
		if err != nil {
			a.p13RecordCenterErrorForGroup(ctx, groupID, reqGen, err)
			return nil, err
		}
		allMsgs = append(allMsgs, page.Messages...)
		if !page.HasMore || len(page.Messages) == 0 {
			break
		}
		nextCursor := page.NextAfterSeq
		if nextCursor <= cursor {
			nextCursor = page.Messages[len(page.Messages)-1].Seq
		}
		if nextCursor <= cursor {
			break
		}
		cursor = nextCursor
	}

	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return nil, errors.New("center session changed while catching up; stale response discarded")
	}
	tl = st.ensureGroupLocked(groupID)
	for _, m := range allMsgs {
		tl.mergeServerMessage(m)
	}
	out := append([]p13MessageItem(nil), tl.Messages...)
	prevHealth := st.centerHealth
	st.centerHealth = "online"
	st.activeGateway = st.client.ActiveEndpoint()
	st.lastSyncAt = time.Now().UTC().Format(time.RFC3339)
	st.lastErr = ""
	st.mu.Unlock()
	if prevHealth != "online" {
		localFalse := false
		a.p13SyncServerHealth(ctx, &localFalse, "online")
	}
	return out, nil
}

// p13MarkDelivered records THIS device's own delivery receipt cursor for incoming messages
// from OTHER members. Senders are strictly forbidden from marking their own sent messages
// as delivered (CEN05-06).
func (a *App) p13MarkDelivered(ctx context.Context, groupID string, seq int64) error {
	st := a.ensureP13State()
	st.mu.Lock()
	if st.session == nil {
		st.mu.Unlock()
		return api.ErrCenterNoSession
	}
	reqGen := st.sessionGen
	curUser := st.session.UserID
	if tl, ok := st.groups[st.groupKeyLocked(groupID)]; ok {
		for _, m := range tl.Messages {
			if m.Seq == seq && m.SenderUser == curUser {
				st.mu.Unlock()
				return errors.New("sender cannot mark their own message as delivered; peer receipt required")
			}
		}
	}
	st.mu.Unlock()

	if err := st.client.AckMessage(ctx, groupID, seq, 0); err != nil {
		a.p13RecordCenterErrorForGroup(ctx, groupID, reqGen, err)
		return err
	}
	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return nil
	}
	st.activeGroupInput = groupID
	tl := st.ensureGroupLocked(groupID)
	if seq > tl.DeliveredSeq {
		tl.DeliveredSeq = seq
	}
	for i := range tl.Messages {
		if tl.Messages[i].Seq > 0 && tl.Messages[i].Seq <= tl.DeliveredSeq &&
			tl.Messages[i].SenderUser != curUser && tl.Messages[i].DeliveryState == "center_received" {
			tl.Messages[i].DeliveryState = "delivered"
		}
	}
	st.lastErr = ""
	st.mu.Unlock()
	return nil
}

// p13MarkRead records THIS device's own read cursor for incoming messages from OTHER members.
// Senders are strictly forbidden from marking their own sent messages as read (CEN05-06).
func (a *App) p13MarkRead(ctx context.Context, groupID string, seq int64) error {
	st := a.ensureP13State()
	st.mu.Lock()
	if st.session == nil {
		st.mu.Unlock()
		return api.ErrCenterNoSession
	}
	reqGen := st.sessionGen
	curUser := st.session.UserID
	if tl, ok := st.groups[st.groupKeyLocked(groupID)]; ok {
		for _, m := range tl.Messages {
			if m.Seq == seq && m.SenderUser == curUser {
				st.mu.Unlock()
				return errors.New("sender cannot mark their own message as read; peer receipt required")
			}
		}
	}
	st.mu.Unlock()

	if err := st.client.AckMessage(ctx, groupID, seq, seq); err != nil {
		a.p13RecordCenterErrorForGroup(ctx, groupID, reqGen, err)
		return err
	}
	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return nil
	}
	st.activeGroupInput = groupID
	tl := st.ensureGroupLocked(groupID)
	if seq > tl.DeliveredSeq {
		tl.DeliveredSeq = seq
	}
	if seq > tl.ReadSeq {
		tl.ReadSeq = seq
	}
	for i := range tl.Messages {
		if tl.Messages[i].Seq > 0 && tl.Messages[i].Seq <= tl.ReadSeq &&
			tl.Messages[i].SenderUser != curUser && !tl.Messages[i].Revoked {
			tl.Messages[i].DeliveryState = "read"
		}
	}
	st.lastErr = ""
	st.mu.Unlock()
	return nil
}

func (a *App) p13RevokeMessage(ctx context.Context, groupID string, seq int64) error {
	st := a.ensureP13State()
	st.mu.Lock()
	reqGen := st.sessionGen
	st.mu.Unlock()
	if err := st.client.RevokeMessage(ctx, groupID, seq); err != nil {
		a.p13RecordCenterErrorForGroup(ctx, groupID, reqGen, err)
		return err
	}
	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return nil
	}
	st.activeGroupInput = groupID
	tl := st.ensureGroupLocked(groupID)
	for i := range tl.Messages {
		if tl.Messages[i].Seq == seq {
			tl.Messages[i].Revoked = true
			tl.Messages[i].Body = ""
			tl.Messages[i].DeliveryState = "recalled"
		}
	}
	st.lastErr = ""
	st.notice = fmt.Sprintf("Message #%d recalled in group %s.", seq, groupID)
	st.mu.Unlock()
	// P1-3: Propagate center message recall automatically into P14 derived artifacts & P8 memory.
	a.p14OnSourceRevokedLocal(ctx, fmt.Sprintf("msg:%s:%d", strings.TrimSpace(groupID), seq))
	return nil
}

func (a *App) p13RecordCenterError(ctx context.Context, err error) {
	st := a.ensureP13State()
	st.mu.Lock()
	reqGen := st.sessionGen
	st.mu.Unlock()
	a.p13RecordCenterErrorForGroup(ctx, "", reqGen, err)
}

func (a *App) p13RecordCenterErrorForGroup(ctx context.Context, groupID string, reqGen uint64, err error) {
	st := a.ensureP13State()
	var apiErr *api.Error
	isUnauthorized := errors.As(err, &apiErr) && apiErr.Status == 401
	isForbidden := errors.As(err, &apiErr) && apiErr.Status == 403
	unreachable := errors.Is(err, api.ErrCenterUnavailable)

	st.mu.Lock()
	if reqGen > 0 && st.sessionGen != reqGen {
		st.mu.Unlock()
		return
	}
	st.lastErr = err.Error()
	if isUnauthorized {
		// Session/device revoked: immediately purge ALL cached group content & session state (#2 CEN06 / P0-3).
		st.client.SignOut()
		st.purgeUserDataLocked()
		st.centerHealth = "offline"
		st.notice = "Session revoked or expired; cached group content purged."
	} else if isForbidden && strings.TrimSpace(groupID) != "" {
		// Removed from group or device not authorized for group: purge this group's cached timeline (#2 CEN06).
		delete(st.groups, st.groupKeyLocked(groupID))
		if strings.TrimSpace(st.activeGroupInput) == strings.TrimSpace(groupID) {
			st.activeGroupInput = ""
		}
	} else if unreachable {
		st.centerHealth = "offline"
	}
	st.mu.Unlock()
	if isUnauthorized {
		a.p13StopHeartbeat()
		a.p14PurgeUserData()
		a.p13SyncServerHealth(ctx, nil, "offline")
	} else if unreachable {
		a.p13SyncServerHealth(ctx, nil, "offline")
	}
}

func (st *p13State) ensureGroupLocked(groupID string) *p13GroupTimeline {
	if st.groups == nil {
		st.groups = make(map[string]*p13GroupTimeline)
	}
	key := st.groupKeyLocked(groupID)
	tl, ok := st.groups[key]
	if !ok {
		tl = &p13GroupTimeline{GroupID: strings.TrimSpace(groupID)}
		st.groups[key] = tl
	}
	return tl
}

func (tl *p13GroupTimeline) upsertLocalPending(msg p13MessageItem) {
	for i := range tl.Messages {
		if tl.Messages[i].ClientMsgID == msg.ClientMsgID {
			tl.Messages[i] = msg
			return
		}
	}
	tl.Messages = append(tl.Messages, msg)
}

func (tl *p13GroupTimeline) markUnconfirmed(clientMsgID string) {
	for i := range tl.Messages {
		if tl.Messages[i].ClientMsgID == clientMsgID && tl.Messages[i].Seq == 0 {
			tl.Messages[i].DeliveryState = "unconfirmed_offline"
			return
		}
	}
}

func (tl *p13GroupTimeline) confirmCenterReceived(clientMsgID string, seq int64) {
	if seq > tl.LastSeq {
		tl.LastSeq = seq
	}
	for i := range tl.Messages {
		if tl.Messages[i].ClientMsgID == clientMsgID {
			tl.Messages[i].Seq = seq
			if tl.Messages[i].DeliveryState == "local_pending" || tl.Messages[i].DeliveryState == "unconfirmed_offline" {
				tl.Messages[i].DeliveryState = "center_received"
			}
			tl.sortMessages()
			return
		}
	}
}

func (tl *p13GroupTimeline) mergeServerMessage(m api.CenterMessage) {
	if m.Seq > tl.LastSeq {
		tl.LastSeq = m.Seq
	}
	state := "center_received"
	if m.Revoked {
		state = "recalled"
	} else if m.Seq <= tl.ReadSeq {
		state = "read"
	} else if m.Seq <= tl.DeliveredSeq {
		state = "delivered"
	}
	item := p13MessageItem{
		Seq:           m.Seq,
		ClientMsgID:   m.ClientMsgID,
		SenderUser:    m.SenderUser,
		SenderDevice:  m.SenderDevice,
		MemberEpoch:   m.MemberEpoch,
		Body:          m.Body,
		Revoked:       m.Revoked,
		DeliveryState: state,
		CreatedAt:     m.CreatedAt,
	}
	for i := range tl.Messages {
		if (tl.Messages[i].Seq > 0 && tl.Messages[i].Seq == m.Seq) ||
			(m.ClientMsgID != "" && tl.Messages[i].ClientMsgID == m.ClientMsgID) {
			tl.Messages[i] = item
			tl.sortMessages()
			return
		}
	}
	tl.Messages = append(tl.Messages, item)
	tl.sortMessages()
}

func (tl *p13GroupTimeline) sortMessages() {
	sort.SliceStable(tl.Messages, func(i, j int) bool {
		a, b := tl.Messages[i], tl.Messages[j]
		if a.Seq > 0 && b.Seq > 0 {
			return a.Seq < b.Seq
		}
		if a.Seq > 0 {
			return true
		}
		if b.Seq > 0 {
			return false
		}
		return a.CreatedAt < b.CreatedAt
	})
}

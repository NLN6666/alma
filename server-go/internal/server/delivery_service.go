package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yetone/alma/server-go/internal/bots"
	"github.com/yetone/alma/server-go/internal/clusterstate"
	"github.com/yetone/alma/server-go/internal/deliveryauth"
	"github.com/yetone/alma/server-go/internal/deliveryevents"
	"github.com/yetone/alma/server-go/internal/deliveryhost"
	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/roomavatar"
	"github.com/yetone/alma/server-go/internal/router"
)

// deliveryGroup is the kill-switch route group for P12/P13/P14 native control routes.
const deliveryGroup = "delivery"

// DeliveryControlHeader carries the dedicated MyGo->alma-server native-control
// token (from ALMA_DELIVERY_CONTROL_TOKEN). It is completely separate from
// Node's internal bridge secret (X-Alma-Go-Secret).
const DeliveryControlHeader = "X-Alma-Delivery-Token"

// DeliveryService owns the optional alma-delivery stdio-v1 host, the
// persistent P12 authorization/budget controller, the SQLite-backed P13
// clusterstate store, and the SQLite-backed P14 roomavatar engine.
type DeliveryService struct {
	mu           sync.Mutex
	dataDir      string
	controlToken string

	host            *deliveryhost.Host
	auth            *deliveryauth.Controller
	cluster         *clusterstate.Store
	avatar          *roomavatar.Engine
	events          *deliveryevents.Broker
	roomCompletions *roomCompletionStore
	roomAdvancer    GoalTaskAdvancer
	bots            *bots.Registry
	p14             *p14RuntimeState
	completionToken string
	serverLoopback  string
	sessionEpochs   map[string]int64
	inited          bool
	reconciled      bool
	bootID          string
	cmdSeq          atomic.Uint64
}

func newRandomTokenHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err == nil {
		return hex.EncodeToString(b)
	}
	return fmt.Sprintf("t%d", time.Now().UTC().UnixNano())
}

func newBootID() string {
	return newRandomTokenHex(8)
}

func sanitizeLoopbackServerURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return ""
	}
	h := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if h != "localhost" {
		ip := net.ParseIP(h)
		if ip == nil || !ip.IsLoopback() {
			return ""
		}
	}
	return strings.TrimRight(raw, "/")
}

func newDeliveryService(dataDir, controlToken string) *DeliveryService {
	enabled := deliveryhost.EnabledFromEnv()
	userRef := strings.TrimSpace(os.Getenv("ALMA_DELIVERY_USER_REF"))
	profileRef := strings.TrimSpace(os.Getenv("ALMA_DELIVERY_PROFILE_REF"))
	lockDir := ""
	if dataDir != "" {
		lockDir = filepath.Join(dataDir, "delivery-locks")
	}
	loopbackURL := sanitizeLoopbackServerURL(os.Getenv("ALMA_SERVER_URL"))
	compTok := newRandomTokenHex(32)
	var extraEnv []string
	if loopbackURL != "" {
		extraEnv = []string{
			"ALMA_DELIVERY_COMPLETION_TOKEN=" + compTok,
			"ALMA_SERVER_URL=" + loopbackURL,
		}
	} else {
		compTok = "" // disabled when host loopback URL is unavailable
	}
	d := &DeliveryService{
		dataDir:         dataDir,
		controlToken:    strings.TrimSpace(controlToken),
		completionToken: compTok,
		serverLoopback:  loopbackURL,
		sessionEpochs:   make(map[string]int64),
		bootID:          newBootID(),
		host: deliveryhost.New(deliveryhost.Config{
			Enabled:    enabled,
			UserRef:    userRef,
			ProfileRef: profileRef,
			DataDir:    dataDir,
			LockDir:    lockDir,
			ExtraEnv:   extraEnv,
		}),
		cluster:         clusterstate.NewStore(nil),
		avatar:          roomavatar.NewEngine(nil),
		roomCompletions: newRoomCompletionStore(),
		p14:             newP14RuntimeState(),
	}
	d.events = deliveryevents.NewBroker(deliveryevents.Config{
		OnEventAck: d.forwardBrokerEvent,
	})
	return d
}

func (d *DeliveryService) init(ctx context.Context, db *sql.DB) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.inited {
		return nil
	}
	authPath := ""
	if d.dataDir != "" {
		authPath = filepath.Join(d.dataDir, "delivery-auth.json")
	}
	ctrl, err := deliveryauth.OpenController(authPath, nil)
	if err != nil {
		return err
	}
	d.auth = ctrl
	if db != nil {
		if err := d.cluster.AttachDB(ctx, db); err != nil {
			return err
		}
		if err := d.avatar.AttachDB(ctx, db); err != nil {
			return err
		}
		if err := d.roomCompletions.attachDB(ctx, db); err != nil {
			return err
		}
		if err := d.p14.attachDB(ctx, db); err != nil {
			return err
		}
		if err := d.syncP14BotBindingsFromEnv(ctx); err != nil {
			log.Printf("[alma-server] delivery P14 bot bindings sync failed closed: %v", err)
		}
	}
	if centerURL := strings.TrimSpace(os.Getenv("ALMA_CENTER_URL")); centerURL != "" {
		if err := d.p14.setCenterURL(centerURL); err != nil {
			log.Printf("[alma-server] delivery P14 center URL rejected: %v", err)
		}
	}
	if panelURL := strings.TrimSpace(os.Getenv("ALMA_PANEL_URL")); panelURL != "" {
		if err := d.p14.setPanelURL(panelURL); err != nil {
			log.Printf("[alma-server] delivery P14 panel URL rejected: %v", err)
		} else if d.roomAdvancer != nil {
			if v, verr := NewPanelRoomCompletionVerifier(panelURL, nil, d.roomAdvancer); verr == nil {
				d.roomCompletions.setVerifier(v)
			} else {
				log.Printf("[alma-server] delivery room completion verifier rejected: %v", verr)
			}
		}
	}
	d.inited = true
	return nil
}

// SetRoomAdvancer injects the real Room goal-task advancement callback (e.g.
// s.Bots.CompleteProjectTask) before Start runs.
func (d *DeliveryService) SetRoomAdvancer(fn GoalTaskAdvancer) {
	d.mu.Lock()
	d.roomAdvancer = fn
	d.mu.Unlock()
}

// SetLoopbackServerURL configures the actual loopback listener URL from server.go
// when ALMA_SERVER_URL was not provided via environment, generating a scoped
// ephemeral completion token for the worker child environment.
func (d *DeliveryService) SetLoopbackServerURL(raw string) {
	clean := sanitizeLoopbackServerURL(raw)
	if clean == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.serverLoopback != "" {
		return
	}
	d.serverLoopback = clean
	if d.completionToken == "" {
		d.completionToken = newRandomTokenHex(32)
	}
	d.host.SetExtraEnv([]string{
		"ALMA_DELIVERY_COMPLETION_TOKEN=" + d.completionToken,
		"ALMA_SERVER_URL=" + d.serverLoopback,
	})
}

// Start initializes persistent stores and starts the sibling alma-delivery
// worker ONLY when explicitly enabled via ALMA_DELIVERY_HOST=1/true.
// Before serving, it reconciles all persisted revoked/paused/observe scopes
// into the worker; if reconciliation fails, the worker is stopped immediately
// so it can never resume an old task under stale state.
func (d *DeliveryService) Start(ctx context.Context, db *sql.DB) {
	if err := d.init(ctx, db); err != nil {
		log.Printf("[alma-server] delivery init failed (keeping disabled): %v", err)
		return
	}
	if !d.host.Enabled() {
		return
	}
	if err := d.host.Start(ctx); err != nil {
		log.Printf("[alma-server] delivery host did not start (stays disabled): %v", err)
		return
	}
	if err := d.reconcileWorker(ctx); err != nil {
		log.Printf("[alma-server] delivery reconcile failed (stopping worker): %v", err)
		d.mu.Lock()
		d.reconciled = false
		d.mu.Unlock()
		d.host.Suspend()
		d.host.Stop()
		return
	}
	d.mu.Lock()
	d.reconciled = true
	d.mu.Unlock()
	if d.events != nil {
		d.events.Start(ctx)
	}
}

func (d *DeliveryService) reconcileWorker(ctx context.Context) error {
	gen := d.host.Generation()
	if gen <= 0 {
		return fmt.Errorf("invalid host generation %d", gen)
	}
	cmdID := func(prefix string) string {
		return fmt.Sprintf("%s-%s-g%d-%d", prefix, d.bootID, gen, d.cmdSeq.Add(1))
	}
	for _, sc := range d.auth.ListScopes() {
		scopeID := workerScopeID(sc.Key)
		// Always sync the authoritative local mode/leave/task snapshot first
		// so the worker never starts executing under a stale mode.
		regPayload := map[string]any{
			"scopeId":           scopeID,
			"panel":             sc.Key.InstanceID,
			"user":              sc.Key.UserID,
			"project":           sc.Key.ProjectID,
			"projectName":       sc.Key.ProjectID,
			"deviceId":          sc.Key.DeviceID,
			"grantRef":            sc.GrantRef,
			"grantVersion":        sc.GrantVersion,
			"panelGrantVersion":   sc.PanelGrantVersion,
			"dependsOnGroup":      sc.DependsOnGroup,
			"preparingCheckpoint": sc.PreparingCheckpoint,
			"pilotMode":           workerPilotMode(sc.Mode),
			"leavePolicy":       workerLeavePolicy(sc.LeavePolicy),
			"allowOnLockScreen": sc.LockScreenAllow,
			"authState":         "active",
		}
		if sc.TaskID != "" {
			regPayload["task"] = sc.TaskID
		}
		if sc.Revoked {
			regPayload["authState"] = "revoked"
		} else if sc.ManualPaused {
			regPayload["authState"] = "paused"
		} else if sc.SessionKind != "" && sc.SessionExpired {
			regPayload["authState"] = "expired"
		}
		rp, _ := json.Marshal(regPayload)
		rres, rerr := d.host.Send(ctx, deliveryhost.Command{
			V:                    deliveryhost.ProtocolVersion,
			Kind:                 deliveryhost.KindCommand,
			CommandID:            cmdID("srv-boot-reg"),
			ScopeRef:             scopeID,
			ExpectedGeneration:   gen,
			ExpectedGrantVersion: sc.GrantVersion,
			Action:               "register_grant",
			Payload:              rp,
		})
		if rerr != nil || rres.Status != deliveryhost.StatusConfirmed {
			return fmt.Errorf("reconcile grant %s: err=%v status=%s", scopeID, rerr, rres.Status)
		}
		if sc.Revoked {
			opID := cmdID("srv-boot-rev-op")
			payload, _ := json.Marshal(map[string]any{"remoteOperationId": opID, "reason": sc.RevokeReason})
			res, err := d.host.Send(ctx, deliveryhost.Command{
				V:                    deliveryhost.ProtocolVersion,
				Kind:                 deliveryhost.KindCommand,
				CommandID:            cmdID("srv-boot-rev"),
				ScopeRef:             scopeID,
				ExpectedGeneration:   gen,
				ExpectedGrantVersion: sc.GrantVersion,
				Action:               "revoke",
				Payload:              payload,
			})
			if err != nil || (res.Status != deliveryhost.StatusConfirmed && res.Status != deliveryhost.StatusPendingVerify) {
				return fmt.Errorf("reconcile revoke %s: err=%v status=%s", scopeID, err, res.Status)
			}
			var revAck struct {
				Revoked bool `json:"revoked"`
			}
			if jerr := json.Unmarshal(res.Data, &revAck); jerr != nil || !revAck.Revoked {
				return fmt.Errorf("reconcile revoke %s not locally effective: err=%v revoked=%v dataLen=%d", scopeID, jerr, revAck.Revoked, len(res.Data))
			}
			continue
		}
		if sc.ManualPaused {
			payload, _ := json.Marshal(map[string]any{"reason": "persisted_pause"})
			res, err := d.host.Send(ctx, deliveryhost.Command{
				V:                    deliveryhost.ProtocolVersion,
				Kind:                 deliveryhost.KindCommand,
				CommandID:            cmdID("srv-boot-pause"),
				ScopeRef:             scopeID,
				ExpectedGeneration:   gen,
				ExpectedGrantVersion: sc.GrantVersion,
				Action:               "pause",
				Payload:              payload,
			})
			if err != nil || res.Status != deliveryhost.StatusConfirmed {
				return fmt.Errorf("reconcile pause %s: err=%v status=%s", scopeID, err, res.Status)
			}
			var pauseAck struct {
				Paused bool `json:"paused"`
			}
			if jerr := json.Unmarshal(res.Data, &pauseAck); jerr != nil || !pauseAck.Paused {
				return fmt.Errorf("reconcile pause %s not locally effective: err=%v paused=%v dataLen=%d", scopeID, jerr, pauseAck.Paused, len(res.Data))
			}
		}
	}
	// Verify generation did not shift mid-reconcile before releasing the boot barrier.
	if d.host.Generation() != gen {
		return fmt.Errorf("host generation changed during reconcile: %d -> %d", gen, d.host.Generation())
	}
	recRes, recErr := d.host.Send(ctx, deliveryhost.Command{
		V:                    deliveryhost.ProtocolVersion,
		Kind:                 deliveryhost.KindCommand,
		CommandID:            cmdID("srv-boot-reconcile-done"),
		ScopeRef:             "global",
		ExpectedGeneration:   gen,
		ExpectedGrantVersion: 0,
		Action:               "reconcile_done",
	})
	if recErr != nil || recRes.Status != deliveryhost.StatusConfirmed {
		return fmt.Errorf("reconcile_done failed: err=%v status=%s", recErr, recRes.Status)
	}
	var ack struct {
		Reconciled bool `json:"reconciled"`
		Running    bool `json:"running"`
	}
	if err := json.Unmarshal(recRes.Data, &ack); err != nil || !ack.Reconciled || !ack.Running {
		return fmt.Errorf("reconcile_done invalid ack: err=%v reconciled=%v running=%v dataLen=%d", err, ack.Reconciled, ack.Running, len(recRes.Data))
	}
	return nil
}

// Stop shuts down the delivery worker gracefully, clears reconciled state, and
// releases its lock.
func (d *DeliveryService) Stop() {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.reconciled = false
	d.mu.Unlock()
	if d.events != nil {
		d.events.Stop()
	}
	d.host.Stop()
}

// PowerEvent connects nativepower events (lock-screen, unlock-screen, suspend,
// resume, shutdown) directly to the delivery host lifecycle.
func (d *DeliveryService) PowerEvent(event string) {
	if d == nil || d.host == nil {
		return
	}
	switch event {
	case "lock-screen":
		d.host.SetLocked(true)
		if d.host.Ready() {
			_, _ = d.host.Send(context.Background(), deliveryhost.Command{
				CommandID:            "host-lock-" + time.Now().UTC().Format("20060102T150405.000000000Z"),
				ScopeRef:             "global",
				ExpectedGeneration:   d.host.Generation(),
				ExpectedGrantVersion: 0,
				Action:               "lock_screen",
				Payload:              json.RawMessage(`{"locked":true}`),
			})
		}
	case "unlock-screen":
		d.host.SetLocked(false)
		if d.host.Ready() {
			_, _ = d.host.Send(context.Background(), deliveryhost.Command{
				CommandID:            "host-unlock-" + time.Now().UTC().Format("20060102T150405.000000000Z"),
				ScopeRef:             "global",
				ExpectedGeneration:   d.host.Generation(),
				ExpectedGrantVersion: 0,
				Action:               "lock_screen",
				Payload:              json.RawMessage(`{"locked":false}`),
			})
		}
	case "suspend":
		if d.host.Ready() {
			_, _ = d.host.Send(context.Background(), deliveryhost.Command{
				CommandID:            "host-sleep-" + time.Now().UTC().Format("20060102T150405.000000000Z"),
				ScopeRef:             "global",
				ExpectedGeneration:   d.host.Generation(),
				ExpectedGrantVersion: 0,
				Action:               "power_event",
				Payload:              json.RawMessage(`{"event":"sleep"}`),
			})
		}
		d.host.Suspend()
	case "resume":
		d.host.Resume()
		if d.host.Ready() {
			_, _ = d.host.Send(context.Background(), deliveryhost.Command{
				CommandID:            "host-wake-" + time.Now().UTC().Format("20060102T150405.000000000Z"),
				ScopeRef:             "global",
				ExpectedGeneration:   d.host.Generation(),
				ExpectedGrantVersion: 0,
				Action:               "power_event",
				Payload:              json.RawMessage(`{"event":"wake"}`),
			})
		}
	case "shutdown":
		d.host.Stop()
	}
}

func (d *DeliveryService) register(r *router.Registry) {
	r.Handle(http.MethodGet, "/api/delivery/status", deliveryGroup, true, d.handleStatus)
	r.Handle(http.MethodPost, "/api/delivery/scopes", deliveryGroup, true, d.handleRegisterScope)
	r.Handle(http.MethodPost, "/api/delivery/scopes/session", deliveryGroup, true, d.handleBindSession)
	r.Handle(http.MethodPost, "/api/delivery/scopes/foreground", deliveryGroup, true, d.handleForeground)
	r.Handle(http.MethodPost, "/api/delivery/scopes/pause", deliveryGroup, true, d.handlePause)
	r.Handle(http.MethodPost, "/api/delivery/scopes/revoke", deliveryGroup, true, d.handleRevoke)
	r.Handle(http.MethodPost, "/api/delivery/scopes/authorize", deliveryGroup, true, d.handleAuthorize)
	r.Handle(http.MethodPost, "/api/delivery/scopes/approval", deliveryGroup, true, d.handleApproval)
	r.Handle(http.MethodPost, "/api/delivery/scopes/recap-read", deliveryGroup, true, d.handleRecapRead)
	r.Handle(http.MethodPost, "/api/delivery/budget", deliveryGroup, true, d.handleBudget)
	r.Handle(http.MethodPost, "/api/delivery/command", deliveryGroup, true, d.handleCommand)

	r.Handle(http.MethodGet, "/api/cluster/status", deliveryGroup, true, d.handleClusterStatus)
	r.Handle(http.MethodPost, "/api/cluster/health", deliveryGroup, true, d.handleClusterHealth)
	r.Handle(http.MethodPost, "/api/cluster/bindings", deliveryGroup, true, d.handleClusterBind)
	r.Handle(http.MethodPost, "/api/cluster/devices", deliveryGroup, true, d.handleClusterDevice)
	r.Handle(http.MethodPost, "/api/cluster/invites", deliveryGroup, true, d.handleClusterInvite)
	r.Handle(http.MethodPost, "/api/cluster/messages", deliveryGroup, true, d.handleClusterMessage)
	r.Handle(http.MethodPost, "/api/cluster/catchup", deliveryGroup, true, d.handleClusterCatchUp)

	r.Handle(http.MethodPost, "/api/room-avatar/policy", deliveryGroup, true, d.handleAvatarPolicy)
	r.Handle(http.MethodPost, "/api/room-avatar/wake-check", deliveryGroup, true, d.handleAvatarWake)
	r.Handle(http.MethodPost, "/api/room-avatar/check-wake", deliveryGroup, true, d.handleAvatarWake)
	r.Handle(http.MethodPost, "/api/room-avatar/memory", deliveryGroup, true, d.handleAvatarCandidate)
	r.Handle(http.MethodPost, "/api/room-avatar/drafts", deliveryGroup, true, d.handleAvatarDraft)
	r.Handle(http.MethodPost, "/api/room-avatar/drafts/confirm", deliveryGroup, true, d.handleAvatarConfirm)
	r.Handle(http.MethodPost, "/api/room-avatar/candidates", deliveryGroup, true, d.handleAvatarCandidate)
	r.Handle(http.MethodPost, "/api/room-avatar/revoke-source", deliveryGroup, true, d.handleAvatarRevokeSource)

	d.registerP12Routes(r)
	d.registerP14Routes(r)
}

func isLoopbackAddr(remoteAddr string) bool {
	h, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// requireNativeAuth restricts every delivery/cluster/room-avatar endpoint to:
//  1. loopback RemoteAddr only;
//  2. no browser Origin, Cookie, or cross-site Sec-Fetch-Site headers;
//  3. constant-time match against the dedicated ALMA_DELIVERY_CONTROL_TOKEN
//     header (X-Alma-Delivery-Token), NEVER Node's internal s.Secret.
func (d *DeliveryService) requireNativeAuth(w http.ResponseWriter, r *http.Request) bool {
	if !isLoopbackAddr(r.RemoteAddr) {
		httpx.Error(w, r, http.StatusForbidden, "loopback only")
		return false
	}
	if r.Header.Get("Origin") != "" || r.Header.Get("Cookie") != "" {
		httpx.Error(w, r, http.StatusForbidden, "browser origin and cookies are rejected")
		return false
	}
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "none" {
		httpx.Error(w, r, http.StatusForbidden, "browser fetch context rejected")
		return false
	}
	if d.controlToken == "" {
		httpx.Error(w, r, http.StatusServiceUnavailable, "delivery control token not configured")
		return false
	}
	got := r.Header.Get(DeliveryControlHeader)
	if len(got) != len(d.controlToken) || subtle.ConstantTimeCompare([]byte(got), []byte(d.controlToken)) != 1 {
		httpx.Error(w, r, http.StatusForbidden, "native control auth required")
		return false
	}
	d.mu.Lock()
	ready := d.auth != nil
	d.mu.Unlock()
	if !ready {
		httpx.Error(w, r, http.StatusServiceUnavailable, "delivery service not initialized")
		return false
	}
	return true
}

func validateScopeIdentity(k deliveryauth.ScopeKey) error {
	if strings.TrimSpace(k.InstanceID) == "" || strings.TrimSpace(k.UserID) == "" ||
		strings.TrimSpace(k.ProjectID) == "" || strings.TrimSpace(k.DeviceID) == "" {
		return errors.New("instanceId, userId, projectId, and deviceId are required")
	}
	return nil
}

func validateReadIdentity(k deliveryauth.ScopeKey) error {
	if strings.TrimSpace(k.InstanceID) == "" || strings.TrimSpace(k.UserID) == "" ||
		strings.TrimSpace(k.DeviceID) == "" {
		return errors.New("instanceId, userId, and deviceId are required")
	}
	return nil
}

// authoritativeProjects returns the active (non-revoked) project set for the
// exact (instanceId, userId, deviceId) tuple from deliveryauth.
func (d *DeliveryService) authoritativeProjects(k deliveryauth.ScopeKey) map[string]bool {
	out := make(map[string]bool)
	for _, sc := range d.auth.ListScopes() {
		if sc.Key.InstanceID != k.InstanceID || sc.Key.UserID != k.UserID || sc.Key.DeviceID != k.DeviceID {
			continue
		}
		if sc.Revoked {
			continue
		}
		if k.ProjectID != "" && sc.Key.ProjectID != k.ProjectID {
			continue
		}
		out[sc.Key.ProjectID] = true
	}
	return out
}

func intersectProjects(authSet map[string]bool, requested []string, hasExplicit bool) []string {
	if len(authSet) == 0 {
		return []string{}
	}
	// Distinguish omitted allowedProjects from an explicit empty list [].
	if hasExplicit && len(requested) == 0 {
		return []string{}
	}
	if !hasExplicit {
		out := make([]string, 0, len(authSet))
		for p := range authSet {
			out = append(out, p)
		}
		return out
	}
	seen := make(map[string]bool, len(requested))
	out := make([]string, 0, len(requested))
	for _, p := range requested {
		p = strings.TrimSpace(p)
		if p != "" && authSet[p] && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func filterWorkerStatusPayload(raw json.RawMessage, k deliveryauth.ScopeKey, allowed map[string]bool) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return raw
	}
	scopesRaw, ok := obj["scopes"]
	if !ok {
		return raw
	}
	var scopes []map[string]any
	if json.Unmarshal(scopesRaw, &scopes) != nil {
		return raw
	}
	kept := make([]map[string]any, 0, len(scopes))
	for _, sc := range scopes {
		panel, _ := sc["panel"].(string)
		user, _ := sc["user"].(string)
		proj, _ := sc["project"].(string)
		if panel != k.InstanceID || user != k.UserID || !allowed[proj] {
			continue
		}
		kept = append(kept, sc)
	}
	b, err := json.Marshal(kept)
	if err != nil {
		return raw
	}
	obj["scopes"] = b
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}

func workerScopeID(k deliveryauth.ScopeKey) string {
	return strings.TrimSpace(k.InstanceID) + "|" + strings.TrimSpace(k.UserID) + "|" + strings.TrimSpace(k.ProjectID)
}

func workerPilotMode(m deliveryauth.TrialMode) string {
	switch deliveryauth.NormalizeMode(m) {
	case deliveryauth.ModeAssist:
		return "Assisted"
	case deliveryauth.ModeAuto:
		return "Autonomous"
	default:
		return "Observe"
	}
}

func workerLeavePolicy(p deliveryauth.LeavePolicy) string {
	switch deliveryauth.NormalizeLeavePolicy(p) {
	case deliveryauth.LeaveContinueClaimed:
		return "ContinueClaimedOnly"
	case deliveryauth.LeaveAcceptNew:
		return "AcceptNewTasks"
	default:
		return "PauseOnLeave"
	}
}

func (d *DeliveryService) isReconciled() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reconciled
}

func (d *DeliveryService) workerCmdID(prefix string) string {
	return fmt.Sprintf("%s-%s-g%d-%d", prefix, d.bootID, d.host.Generation(), d.cmdSeq.Add(1))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (d *DeliveryService) handleStatus(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	q := r.URL.Query()
	instFilter := strings.TrimSpace(q.Get("instanceId"))
	userFilter := strings.TrimSpace(q.Get("userId"))
	projFilter := strings.TrimSpace(q.Get("projectId"))
	devFilter := strings.TrimSpace(q.Get("deviceId"))
	filtered := make([]deliveryauth.ScopeSummary, 0)
	// Read-only summary allows (instanceId, userId, deviceId) with optional
	// projectId narrowing; bare userId or missing identity returns empty scopes.
	if instFilter != "" && userFilter != "" && devFilter != "" {
		for _, sc := range d.auth.ListScopes() {
			if sc.Key.InstanceID != instFilter || sc.Key.UserID != userFilter || sc.Key.DeviceID != devFilter {
				continue
			}
			if projFilter != "" && sc.Key.ProjectID != projFilter {
				continue
			}
			if sc.Revoked {
				sc.GrantRef = "" // hide sensitive ref after revocation
			}
			filtered = append(filtered, sc)
		}
	}
	d.mu.Lock()
	reconciled := d.reconciled
	d.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"host": map[string]any{
			"enabled":    d.host.Enabled(),
			"ready":      d.host.Ready(),
			"reconciled": reconciled,
			"locked":     d.host.Locked(),
			"suspended":  d.host.Suspended(),
			"generation": d.host.Generation(),
		},
		"scopes":  filtered,
		"cluster": d.cluster.Status(),
	})
	return nil
}

func (d *DeliveryService) handleRegisterScope(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key               deliveryauth.ScopeKey    `json:"key"`
		TaskID            string                   `json:"taskId"`
		Task              string                   `json:"task"`
		PanelGrantVersion int64                    `json:"panelGrantVersion"`
		DependsOnGroup    bool                     `json:"dependsOnGroup"`
		GrantRef          string                   `json:"grantRef"`
		Mode              deliveryauth.TrialMode   `json:"mode"`
		LeavePolicy       deliveryauth.LeavePolicy `json:"leavePolicy"`
		LockScreenAllow   bool                     `json:"lockScreenAllow"`
		UserConfirmed     bool                     `json:"userConfirmed"`
		ConfirmSummary    string                   `json:"confirmSummary"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	task := strings.TrimSpace(in.TaskID)
	if task == "" {
		task = strings.TrimSpace(in.Task)
	}
	// Require explicit human confirm summary in addition to boolean flag for
	// BOTH first-time non-observe registration and any mode upgrade.
	targetMode := deliveryauth.NormalizeMode(in.Mode)
	confirmed := in.UserConfirmed && strings.TrimSpace(in.ConfirmSummary) == "confirm:"+string(targetMode)
	isDowngrade := false
	leavePolicyRank := func(p deliveryauth.LeavePolicy) int {
		switch deliveryauth.NormalizeLeavePolicy(p) {
		case deliveryauth.LeaveAcceptNew:
			return 2
		case deliveryauth.LeaveContinueClaimed:
			return 1
		default:
			return 0
		}
	}
	targetLeave := deliveryauth.NormalizeLeavePolicy(in.LeavePolicy)
	if prev, err := d.auth.GetScope(in.Key); err == nil {
		if deliveryauth.ModeRank(targetMode) > deliveryauth.ModeRank(prev.Mode) && !confirmed {
			httpx.Error(w, r, http.StatusConflict, "mode upgrade requires userConfirmed=true and matching confirmSummary")
			return nil
		}
		// Treat ANY authority narrowing (mode downgrade, leave-policy narrowing,
		// lock-screen disable, or task-scope narrowing) as fail-closed.
		if deliveryauth.ModeRank(targetMode) < deliveryauth.ModeRank(prev.Mode) ||
			leavePolicyRank(targetLeave) < leavePolicyRank(prev.LeavePolicy) ||
			(prev.LockScreenAllow && !in.LockScreenAllow) ||
			(prev.TaskID == "" && task != "") ||
			(prev.TaskID != "" && task != "" && prev.TaskID != task) {
			isDowngrade = true
		}
	} else if (targetMode == deliveryauth.ModeAssist || targetMode == deliveryauth.ModeAuto) && !confirmed {
		httpx.Error(w, r, http.StatusConflict, "initial non-observe mode requires userConfirmed=true and matching confirmSummary")
		return nil
	}
	st, err := d.auth.RegisterScope(in.Key, in.GrantRef, in.Mode, in.LeavePolicy, in.LockScreenAllow, confirmed)
	if err != nil {
		httpx.Error(w, r, http.StatusConflict, err.Error())
		return nil
	}
	if err := d.auth.SetScopeMeta(in.Key, task, in.PanelGrantVersion); err == nil {
		st.TaskID = task
		if in.PanelGrantVersion > 0 {
			st.PanelGrantVersion = in.PanelGrantVersion
		}
	}
	if err := d.auth.SetScopeDependsOnGroup(in.Key, in.DependsOnGroup); err == nil {
		st.DependsOnGroup = in.DependsOnGroup
	}
	workerSynced := false
	workerStopped := false
	pendingSync := false
	if d.host.Ready() {
		regPayload := map[string]any{
			"scopeId":           workerScopeID(in.Key),
			"panel":             in.Key.InstanceID,
			"user":              in.Key.UserID,
			"project":           in.Key.ProjectID,
			"projectName":       in.Key.ProjectID,
			"deviceId":          in.Key.DeviceID,
			"grantRef":            st.GrantRef,
			"grantVersion":        st.GrantVersion,
			"panelGrantVersion":   st.PanelGrantVersion,
			"dependsOnGroup":      st.DependsOnGroup,
			"preparingCheckpoint": st.PreparingCheckpoint,
			"pilotMode":           workerPilotMode(st.Mode),
			"leavePolicy":       workerLeavePolicy(st.LeavePolicy),
			"allowOnLockScreen": st.LockScreenAllow,
			"authState":         "active",
		}
		if task != "" {
			regPayload["task"] = task
		}
		payload, _ := json.Marshal(regPayload)
		res, serr := d.host.Send(r.Context(), deliveryhost.Command{
			CommandID:            d.workerCmdID("srv-reg"),
			ScopeRef:             workerScopeID(in.Key),
			ExpectedGeneration:   d.host.Generation(),
			ExpectedGrantVersion: st.GrantVersion,
			Action:               "register_grant",
			Payload:              payload,
		})
		if serr != nil || res.Status != deliveryhost.StatusConfirmed {
			if isDowngrade {
				// Never leave an unsynced worker executing under the old grant.
				d.host.Suspend()
				d.host.Stop()
				workerStopped = true
				pendingSync = true
			} else {
				httpx.Error(w, r, http.StatusConflict, fmt.Sprintf("worker register_grant sync failed: err=%v status=%s", serr, res.Status))
				return nil
			}
		} else {
			workerSynced = true
		}
	} else if isDowngrade {
		pendingSync = true
	}
	writeJSON(w, http.StatusOK, map[string]any{"scope": st, "workerSynced": workerSynced, "workerStopped": workerStopped, "pendingSync": pendingSync})
	return nil
}

func (d *DeliveryService) handleBindSession(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key     deliveryauth.ScopeKey       `json:"key"`
		Session deliveryauth.ProjectSession `json:"session"`
		Renew   bool                        `json:"renew"`
		TTLSec  int64                       `json:"ttlSec"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	if in.Renew {
		if in.TTLSec <= 0 {
			in.TTLSec = 3600
		}
		sess, err := d.auth.RenewSession(in.Key, time.Now().Add(time.Duration(in.TTLSec)*time.Second))
		if err != nil {
			httpx.Error(w, r, http.StatusConflict, err.Error())
			return nil
		}
		mode, interval := deliveryauth.DecideStreamMode(sess, true, time.Now())
		writeJSON(w, http.StatusOK, map[string]any{"session": sess, "streamMode": mode, "pollIntervalSec": int64(interval.Seconds())})
		return nil
	}
	gen, err := d.auth.BindSession(in.Key, in.Session)
	if err != nil {
		httpx.Error(w, r, http.StatusConflict, err.Error())
		return nil
	}
	mode, interval := deliveryauth.DecideStreamMode(in.Session, true, time.Now())
	writeJSON(w, http.StatusOK, map[string]any{"generation": gen, "streamMode": mode, "pollIntervalSec": int64(interval.Seconds())})
	return nil
}

func (d *DeliveryService) handleForeground(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key          deliveryauth.ScopeKey `json:"key"`
		WindowRef    string                `json:"windowRef"`
		Active       bool                  `json:"active"`
		LeaseSeconds int                   `json:"leaseSeconds"`
		Reason       string                `json:"reason"`
		ClaimedNow   []string              `json:"claimedNow"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	if err := d.auth.UpdateForeground(in.Key, in.WindowRef, in.Active, in.ClaimedNow); err != nil {
		httpx.Error(w, r, http.StatusConflict, err.Error())
		return nil
	}
	workerSynced := false
	if d.host.Ready() && d.isReconciled() {
		sc, _ := d.auth.GetScope(in.Key)
		lease := in.LeaseSeconds
		if lease <= 0 {
			lease = 45
		}
		payload, _ := json.Marshal(map[string]any{
			"windowId":     in.WindowRef,
			"user":         in.Key.UserID,
			"inForeground": in.Active,
			"leaseSeconds": lease,
			"reason":       in.Reason,
		})
		res, serr := d.host.Send(r.Context(), deliveryhost.Command{
			CommandID:            d.workerCmdID("srv-fg"),
			ScopeRef:             workerScopeID(in.Key),
			ExpectedGeneration:   d.host.Generation(),
			ExpectedGrantVersion: sc.GrantVersion,
			Action:               "foreground_changed",
			Payload:              payload,
		})
		workerSynced = serr == nil && (res.Status == deliveryhost.StatusAccepted || res.Status == deliveryhost.StatusConfirmed)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "workerSynced": workerSynced})
	return nil
}

func (d *DeliveryService) handlePause(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key    deliveryauth.ScopeKey `json:"key"`
		Paused bool                  `json:"paused"`
		Reason string                `json:"reason"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	if err := d.auth.SetPaused(in.Key, in.Paused); err != nil {
		httpx.Error(w, r, http.StatusConflict, err.Error())
		return nil
	}
	if in.Paused && d.events != nil {
		d.events.Unsubscribe(toEventScopeKey(in.Key))
	}
	workerSynced := false
	workerStopped := false
	pendingSync := false
	if d.host.Ready() && (in.Paused || d.isReconciled()) {
		sc, _ := d.auth.GetScope(in.Key)
		action := "pause"
		payload, _ := json.Marshal(map[string]any{"reason": in.Reason})
		if !in.Paused {
			action = "resume"
			payload = json.RawMessage(`{}`)
		}
		res, serr := d.host.Send(r.Context(), deliveryhost.Command{
			CommandID:            d.workerCmdID("srv-" + action),
			ScopeRef:             workerScopeID(in.Key),
			ExpectedGeneration:   d.host.Generation(),
			ExpectedGrantVersion: sc.GrantVersion,
			Action:               action,
			Payload:              payload,
		})
		workerSynced = serr == nil && (res.Status == deliveryhost.StatusConfirmed || res.Status == deliveryhost.StatusAccepted)
		pendingSync = !workerSynced
		if !workerSynced && in.Paused {
			// Pause sync failed: fence generation and stop the worker so old execution stops.
			d.host.Suspend()
			d.host.Stop()
			workerStopped = true
		}
	} else {
		pendingSync = true
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "workerSynced": workerSynced, "workerStopped": workerStopped, "pendingSync": pendingSync})
	return nil
}

func (d *DeliveryService) handleRevoke(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key    deliveryauth.ScopeKey `json:"key"`
		Reason string                `json:"reason"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	if err := d.auth.RevokeLocal(in.Key, in.Reason); err != nil {
		httpx.Error(w, r, http.StatusConflict, err.Error())
		return nil
	}
	if d.events != nil {
		d.events.Revoke(toEventScopeKey(in.Key))
	}
	workerRevoked := false
	workerStopped := false
	remoteConfirmed := false
	if d.host.Ready() {
		sc, _ := d.auth.GetScope(in.Key)
		opID := d.workerCmdID("srv-rev-op")
		payload, _ := json.Marshal(map[string]any{"remoteOperationId": opID, "reason": in.Reason})
		res, serr := d.host.Send(r.Context(), deliveryhost.Command{
			CommandID:            d.workerCmdID("srv-revoke"),
			ScopeRef:             workerScopeID(in.Key),
			ExpectedGeneration:   d.host.Generation(),
			ExpectedGrantVersion: sc.GrantVersion,
			Action:               "revoke",
			Payload:              payload,
		})
		var revAck struct {
			Revoked bool `json:"revoked"`
		}
		if serr == nil && (res.Status == deliveryhost.StatusConfirmed || res.Status == deliveryhost.StatusPendingVerify) &&
			json.Unmarshal(res.Data, &revAck) == nil && revAck.Revoked {
			workerRevoked = true
			remoteConfirmed = res.Status == deliveryhost.StatusConfirmed
		} else {
			// Revoke sync failed: fence generation and stop the worker immediately.
			d.host.Suspend()
			d.host.Stop()
			workerStopped = true
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"revoked":         true,
		"remotePending":   !remoteConfirmed,
		"workerRevoked":   workerRevoked,
		"workerStopped":   workerStopped,
		"remoteConfirmed": remoteConfirmed,
	})
	return nil
}

func (d *DeliveryService) handleAuthorize(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key                deliveryauth.ScopeKey `json:"key"`
		ExpectedGeneration int64                 `json:"expectedGeneration"`
		Action             string                `json:"action"`
		TaskID             string                `json:"taskId"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	if err := d.auth.AuthorizeAction(in.Key, in.ExpectedGeneration, in.Action, in.TaskID, d.host.Locked()); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"allowed": false, "reason": err.Error()})
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"allowed": true})
	return nil
}

func (d *DeliveryService) handleBudget(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Op          string `json:"op"` // set | reserve | unknown | settle
		OperationID string `json:"operationId"`
		Owner       string `json:"owner"`
		Provider    string `json:"provider"`
		Period      string `json:"period"`
		Amount      int64  `json:"amount"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	var err error
	switch in.Op {
	case "set":
		err = d.auth.SetBudget(in.Owner, in.Provider, in.Period, in.Amount)
	case "reserve":
		err = d.auth.Reserve(in.OperationID, in.Owner, in.Provider, in.Period, in.Amount)
	case "unknown":
		err = d.auth.MarkCostUnknown(in.OperationID)
	case "settle":
		err = d.auth.Settle(in.OperationID, in.Amount)
	default:
		httpx.Error(w, r, http.StatusBadRequest, "unknown budget op")
		return nil
	}
	if err != nil {
		httpx.Error(w, r, http.StatusConflict, err.Error())
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// handleApproval implements POST /api/delivery/scopes/approval ({key, command})
// for outbound human approval/rejection bound to an authorized member scope,
// grantVersion, approvalId, and SHA/digest fingerprint.
func (d *DeliveryService) handleApproval(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key     deliveryauth.ScopeKey `json:"key"`
		Command deliveryhost.Command  `json:"command"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	if in.Command.Action != "approve_outbound" && in.Command.Action != "reject_outbound" {
		httpx.Error(w, r, http.StatusForbidden, "approval endpoint only accepts approve_outbound or reject_outbound")
		return nil
	}
	if in.Command.ScopeRef != workerScopeID(in.Key) {
		httpx.Error(w, r, http.StatusForbidden, "scopeRef does not match key")
		return nil
	}
	sc, err := d.auth.GetScope(in.Key)
	if err != nil {
		httpx.Error(w, r, http.StatusForbidden, err.Error())
		return nil
	}
	if sc.Revoked || sc.ManualPaused {
		httpx.Error(w, r, http.StatusForbidden, "scope is revoked or paused")
		return nil
	}
	if in.Command.ExpectedGrantVersion != sc.GrantVersion {
		httpx.Error(w, r, http.StatusConflict, "expectedGrantVersion mismatch")
		return nil
	}
	if in.Command.Action == "approve_outbound" {
		var ap struct {
			ApprovalID          string `json:"approvalId"`
			ExpectedFingerprint string `json:"expectedFingerprint"`
		}
		if json.Unmarshal(in.Command.Payload, &ap) != nil || strings.TrimSpace(ap.ApprovalID) == "" || strings.TrimSpace(ap.ExpectedFingerprint) == "" {
			httpx.Error(w, r, http.StatusBadRequest, "approvalId and expectedFingerprint are required")
			return nil
		}
	}
	res, err := d.host.Send(r.Context(), in.Command)
	if err != nil {
		status := http.StatusConflict
		if errors.Is(err, deliveryhost.ErrNotReady) || errors.Is(err, deliveryhost.ErrDisabled) {
			status = http.StatusServiceUnavailable
		}
		httpx.Error(w, r, status, err.Error())
		return nil
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

// handleRecapRead implements POST /api/delivery/scopes/recap-read ({key, command})
// to mark away-recap read cursor strictly for a verified member scope.
func (d *DeliveryService) handleRecapRead(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key     deliveryauth.ScopeKey `json:"key"`
		Command deliveryhost.Command  `json:"command"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if in.Command.Action != "away_mark_read" {
		httpx.Error(w, r, http.StatusForbidden, "recap-read endpoint only accepts away_mark_read")
		return nil
	}
	// Accept (instanceId, userId, deviceId) for global recap-read, or full
	// 4-part key when targeting a specific project.
	if in.Command.ScopeRef == "global" {
		if err := validateReadIdentity(in.Key); err != nil {
			httpx.Error(w, r, http.StatusBadRequest, err.Error())
			return nil
		}
	} else {
		if err := validateScopeIdentity(in.Key); err != nil {
			httpx.Error(w, r, http.StatusBadRequest, err.Error())
			return nil
		}
		if in.Command.ScopeRef != workerScopeID(in.Key) {
			httpx.Error(w, r, http.StatusForbidden, "scopeRef does not match key")
			return nil
		}
	}
	authSet := d.authoritativeProjects(in.Key)
	if len(authSet) == 0 {
		httpx.Error(w, r, http.StatusForbidden, "no active authorized scopes for identity")
		return nil
	}
	var pmap map[string]any
	if len(in.Command.Payload) > 0 {
		_ = json.Unmarshal(in.Command.Payload, &pmap)
	}
	if pmap == nil {
		pmap = make(map[string]any)
	}
	var reqProjects []string
	rawAllowed, hasAllowed := pmap["allowedProjects"]
	if hasAllowed {
		if rawList, ok := rawAllowed.([]any); ok {
			for _, item := range rawList {
				if s, ok := item.(string); ok {
					reqProjects = append(reqProjects, s)
				}
			}
		}
	}
	pmap["panel"] = in.Key.InstanceID
	pmap["user"] = in.Key.UserID
	pmap["allowedProjects"] = intersectProjects(authSet, reqProjects, hasAllowed)
	in.Command.Payload, _ = json.Marshal(pmap)

	res, err := d.host.Send(r.Context(), in.Command)
	if err != nil {
		status := http.StatusConflict
		if errors.Is(err, deliveryhost.ErrNotReady) || errors.Is(err, deliveryhost.ErrDisabled) {
			status = http.StatusServiceUnavailable
		}
		httpx.Error(w, r, status, err.Error())
		return nil
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func (d *DeliveryService) handleCommand(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key     deliveryauth.ScopeKey `json:"key"`
		TaskID  string                `json:"taskId"`
		Command deliveryhost.Command  `json:"command"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	// Block callers from forging OS power/lock events, approvals, recap-read,
	// boot barrier release (reconcile_done), or bypassing scope endpoints.
	var filterReadStatus bool
	var readAllowed map[string]bool
	switch in.Command.Action {
	case "lock_screen", "power_event", "approve_outbound", "reject_outbound", "away_mark_read", "register_grant", "set_mode", "reconcile_done":
		httpx.Error(w, r, http.StatusForbidden, "action cannot be invoked directly via /api/delivery/command")
		return nil
	case "stop":
		// Emergency stop is allowed globally.
	case "status", "away_recap":
		// Read-only summary accepts (instanceId, userId, deviceId) with optional
		// projectId, intersected strictly against active authoritative scopes.
		if err := validateReadIdentity(in.Key); err != nil {
			httpx.Error(w, r, http.StatusForbidden, "verified identity key (instanceId, userId, deviceId) required")
			return nil
		}
		if in.Command.ScopeRef != "global" && (in.Key.ProjectID == "" || in.Command.ScopeRef != workerScopeID(in.Key)) {
			httpx.Error(w, r, http.StatusForbidden, "scopeRef does not match key")
			return nil
		}
		authSet := d.authoritativeProjects(in.Key)
		if len(authSet) == 0 {
			httpx.Error(w, r, http.StatusForbidden, "no active authorized scopes for identity")
			return nil
		}
		// Intersect caller-supplied payload.allowedProjects with authoritative scopes.
		var pmap map[string]any
		if len(in.Command.Payload) > 0 {
			_ = json.Unmarshal(in.Command.Payload, &pmap)
		}
		if pmap == nil {
			pmap = make(map[string]any)
		}
		var reqProjects []string
		rawAllowed, hasAllowed := pmap["allowedProjects"]
		if hasAllowed {
			if rawList, ok := rawAllowed.([]any); ok {
				for _, item := range rawList {
					if s, ok := item.(string); ok {
						reqProjects = append(reqProjects, s)
					}
				}
			}
		}
		allowedList := intersectProjects(authSet, reqProjects, hasAllowed)
		readAllowed = make(map[string]bool, len(allowedList))
		for _, p := range allowedList {
			readAllowed[p] = true
		}
		pmap["panel"] = in.Key.InstanceID
		pmap["user"] = in.Key.UserID
		if in.Command.Action == "away_recap" {
			pmap["allowedProjects"] = allowedList
		}
		rewritten, _ := json.Marshal(pmap)
		in.Command.Payload = rewritten
		filterReadStatus = in.Command.Action == "status"
	case "pause", "revoke", "reverify":
		if err := validateScopeIdentity(in.Key); err != nil {
			httpx.Error(w, r, http.StatusBadRequest, err.Error())
			return nil
		}
		if in.Command.ScopeRef != workerScopeID(in.Key) {
			httpx.Error(w, r, http.StatusForbidden, "scopeRef does not match key")
			return nil
		}
		if in.Command.Action == "reverify" && !d.isReconciled() {
			httpx.Error(w, r, http.StatusServiceUnavailable, "delivery worker reconciliation not completed")
			return nil
		}
	default:
		if err := validateScopeIdentity(in.Key); err != nil {
			httpx.Error(w, r, http.StatusBadRequest, err.Error())
			return nil
		}
		if in.Command.ScopeRef != workerScopeID(in.Key) {
			httpx.Error(w, r, http.StatusForbidden, "scopeRef does not match key")
			return nil
		}
		switch in.Command.Action {
		case "foreground_changed", "event_hint", "resume":
			if !d.isReconciled() {
				httpx.Error(w, r, http.StatusServiceUnavailable, "delivery worker reconciliation not completed")
				return nil
			}
		}
		if err := d.auth.AuthorizeAction(in.Key, in.Command.ExpectedGeneration, in.Command.Action, in.TaskID, d.host.Locked()); err != nil {
			httpx.Error(w, r, http.StatusForbidden, err.Error())
			return nil
		}
	}
	res, err := d.host.Send(r.Context(), in.Command)
	if err != nil {
		status := http.StatusConflict
		if errors.Is(err, deliveryhost.ErrNotReady) || errors.Is(err, deliveryhost.ErrDisabled) {
			status = http.StatusServiceUnavailable
		}
		httpx.Error(w, r, status, err.Error())
		return nil
	}
	if filterReadStatus {
		res.Data = filterWorkerStatusPayload(res.Data, in.Key, readAllowed)
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func (d *DeliveryService) handleClusterStatus(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	writeJSON(w, http.StatusOK, d.cluster.Status())
	return nil
}

func (d *DeliveryService) handleClusterHealth(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		LocalOnly *bool                     `json:"localOnly"`
		Health    clusterstate.CenterHealth `json:"health"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if in.LocalOnly != nil {
		d.cluster.SetLocalOnly(*in.LocalOnly)
	}
	if in.Health != "" {
		d.cluster.SetCenterHealth(in.Health)
		if d.host.Ready() {
			offline := in.Health != clusterstate.CenterOnline
			payload, _ := json.Marshal(map[string]any{"offline": offline})
			_, _ = d.host.Send(r.Context(), deliveryhost.Command{
				V:                    deliveryhost.ProtocolVersion,
				Kind:                 deliveryhost.KindCommand,
				CommandID:            d.workerCmdID("srv-ctr"),
				ScopeRef:             "global",
				ExpectedGeneration:   d.host.Generation(),
				ExpectedGrantVersion: 0,
				Action:               "center_state",
				Payload:              payload,
			})
		}
	}
	writeJSON(w, http.StatusOK, d.cluster.Status())
	return nil
}

func (d *DeliveryService) handleClusterBind(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Op      string                       `json:"op"` // bind | unbind
		Binding clusterstate.IdentityBinding `json:"binding"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if in.Op == "unbind" {
		d.cluster.UnbindIdentity(in.Binding.AlmaUserID)
		writeJSON(w, http.StatusOK, map[string]any{"unbound": true})
		return nil
	}
	if strings.TrimSpace(in.Binding.GiteaUserID) != "" {
		httpx.Error(w, r, http.StatusForbidden, "authoritative Gitea identity proof verifier not configured")
		return nil
	}
	got, err := d.cluster.BindIdentity(in.Binding)
	if err != nil {
		httpx.Error(w, r, http.StatusConflict, err.Error())
		return nil
	}
	writeJSON(w, http.StatusOK, got)
	return nil
}

func (d *DeliveryService) handleClusterDevice(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Op           string   `json:"op"` // register | heartbeat | revoke | discover
		DeviceID     string   `json:"deviceId"`
		UserID       string   `json:"userId"`
		OrgID        string   `json:"orgId"`
		ProjectID    string   `json:"projectId"`
		Projects     []string `json:"projects"`
		Discoverable bool     `json:"discoverable"`
		RouteID      string   `json:"routeId"`
		GatewayID    string   `json:"gatewayId"`
		SessionGen   int64    `json:"sessionGen"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	switch in.Op {
	case "register":
		rec, err := d.cluster.RegisterDevice(in.DeviceID, in.UserID, in.OrgID, in.RouteID, in.GatewayID, in.Projects, in.Discoverable, in.SessionGen)
		if err != nil {
			httpx.Error(w, r, http.StatusConflict, err.Error())
			return nil
		}
		writeJSON(w, http.StatusOK, rec)
	case "heartbeat":
		if err := d.cluster.Heartbeat(in.DeviceID, in.GatewayID, in.SessionGen); err != nil {
			httpx.Error(w, r, http.StatusConflict, err.Error())
			return nil
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "revoke":
		d.cluster.RevokeDevice(in.DeviceID)
		writeJSON(w, http.StatusOK, map[string]any{"revoked": true})
	case "discover":
		writeJSON(w, http.StatusOK, map[string]any{"devices": d.cluster.DiscoverDevices(in.OrgID, in.ProjectID)})
	default:
		httpx.Error(w, r, http.StatusBadRequest, "unknown device op")
	}
	return nil
}

func (d *DeliveryService) handleClusterInvite(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Op       string              `json:"op"` // create | accept | remove
		Invite   clusterstate.Invite `json:"invite"`
		InviteID string              `json:"inviteId"`
		GroupID  string              `json:"groupId"`
		UserID   string              `json:"userId"`
		DeviceID string              `json:"deviceId"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	switch in.Op {
	case "create":
		got, err := d.cluster.CreateInvite(in.Invite)
		if err != nil {
			httpx.Error(w, r, http.StatusConflict, err.Error())
			return nil
		}
		writeJSON(w, http.StatusOK, got)
	case "accept":
		m, err := d.cluster.AcceptInvite(in.InviteID, in.UserID, in.DeviceID)
		if err != nil {
			httpx.Error(w, r, http.StatusConflict, err.Error())
			return nil
		}
		writeJSON(w, http.StatusOK, m)
	case "remove":
		epoch := d.cluster.RemoveMember(in.GroupID, in.UserID, in.DeviceID)
		if epoch > 0 {
			oldEpoch := epoch - 1
			d.avatar.RevokeSource(fmt.Sprintf("member:%s:%s:%s:%d", in.GroupID, in.UserID, in.DeviceID, oldEpoch))
		}
		writeJSON(w, http.StatusOK, map[string]any{"memberEpoch": epoch})
	default:
		httpx.Error(w, r, http.StatusBadRequest, "unknown invite op")
	}
	return nil
}

func (d *DeliveryService) handleClusterMessage(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Op              string `json:"op"` // append | recall | delivered | read
		GroupID         string `json:"groupId"`
		SenderUserID    string `json:"senderUserId"`
		SenderDeviceID  string `json:"senderDeviceId"`
		ClientMessageID string `json:"clientMessageId"`
		MemberEpoch     int64  `json:"memberEpoch"`
		Body            string `json:"body"`
		Seq             int64  `json:"seq"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	switch in.Op {
	case "append":
		if in.MemberEpoch <= 0 {
			httpx.Error(w, r, http.StatusForbidden, "memberEpoch required")
			return nil
		}
		if err := d.cluster.CheckActiveMember(in.GroupID, in.SenderUserID, in.SenderDeviceID, in.MemberEpoch); err != nil {
			httpx.Error(w, r, http.StatusForbidden, err.Error())
			return nil
		}
		msg, rcpt, err := d.cluster.AppendMessage(in.GroupID, in.SenderUserID, in.SenderDeviceID, in.ClientMessageID, in.Body)
		if err != nil {
			httpx.Error(w, r, http.StatusConflict, err.Error())
			return nil
		}
		writeJSON(w, http.StatusOK, map[string]any{"message": msg, "receipt": rcpt})
	case "recall":
		if strings.TrimSpace(in.GroupID) == "" {
			httpx.Error(w, r, http.StatusBadRequest, "groupId required for recall")
			return nil
		}
		if err := d.cluster.RecallMessage(in.GroupID, in.Seq); err != nil {
			httpx.Error(w, r, http.StatusInternalServerError, err.Error())
			return nil
		}
		// Group-scoped source ref avoids cross-group msg:<seq> collisions.
		invalidated := d.avatar.RevokeSource(fmt.Sprintf("msg:%s:%d", strings.TrimSpace(in.GroupID), in.Seq))
		writeJSON(w, http.StatusOK, map[string]any{"recalled": true, "invalidated": invalidated})
	case "delivered":
		if in.MemberEpoch <= 0 {
			httpx.Error(w, r, http.StatusForbidden, "memberEpoch required")
			return nil
		}
		if err := d.cluster.CheckActiveMember(in.GroupID, in.SenderUserID, in.SenderDeviceID, in.MemberEpoch); err != nil {
			httpx.Error(w, r, http.StatusForbidden, err.Error())
			return nil
		}
		cur, err := d.cluster.AdvanceDelivered(in.GroupID, in.SenderUserID, in.SenderDeviceID, in.Seq)
		if err != nil {
			httpx.Error(w, r, http.StatusConflict, err.Error())
			return nil
		}
		writeJSON(w, http.StatusOK, map[string]any{"deliveredSeq": cur})
	case "read":
		if in.MemberEpoch <= 0 {
			httpx.Error(w, r, http.StatusForbidden, "memberEpoch required")
			return nil
		}
		if err := d.cluster.CheckActiveMember(in.GroupID, in.SenderUserID, in.SenderDeviceID, in.MemberEpoch); err != nil {
			httpx.Error(w, r, http.StatusForbidden, err.Error())
			return nil
		}
		cur, err := d.cluster.AdvanceRead(in.GroupID, in.SenderUserID, in.SenderDeviceID, in.Seq)
		if err != nil {
			httpx.Error(w, r, http.StatusConflict, err.Error())
			return nil
		}
		writeJSON(w, http.StatusOK, map[string]any{"readCursor": cur})
	default:
		httpx.Error(w, r, http.StatusBadRequest, "unknown message op")
	}
	return nil
}

func (d *DeliveryService) handleClusterCatchUp(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		GroupID     string `json:"groupId"`
		UserID      string `json:"userId"`
		DeviceID    string `json:"deviceId"`
		MemberEpoch int64  `json:"memberEpoch"`
		AfterSeq    int64  `json:"afterSeq"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	res, err := d.cluster.CatchUp(in.GroupID, in.UserID, in.DeviceID, in.MemberEpoch, in.AfterSeq)
	if err != nil {
		httpx.Error(w, r, http.StatusConflict, err.Error())
		return nil
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func (d *DeliveryService) handleAvatarPolicy(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Key               deliveryauth.ScopeKey `json:"key"`
		GroupID           string                `json:"groupId"`
		CenterToken       string                `json:"centerToken"`
		AllowListen       bool                  `json:"allowListen"`
		AllowMention      bool                  `json:"allowMention"`
		AllowBotRequest   bool                  `json:"allowBotRequest"`
		AllowProactive    bool                  `json:"allowProactive"`
		AllowTaskExec     bool                  `json:"allowTaskExec"`
		DailyBudgetMicros int64                 `json:"dailyBudgetMicroUsd"`
		MaxRequestMicros  int64                 `json:"maxRequestMicroUsd"`
		Paused            bool                  `json:"paused"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if err := validateScopeIdentity(in.Key); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return nil
	}
	groupID := strings.TrimSpace(in.GroupID)
	if groupID == "" {
		httpx.Error(w, r, http.StatusBadRequest, "groupId is required")
		return nil
	}
	if status, _, verr := d.verifyCenterMember(r.Context(), in.CenterToken, in.Key, groupID); verr != nil {
		httpx.Error(w, r, status, verr.Error())
		return nil
	}
	sc, err := d.auth.GetScope(in.Key)
	if err != nil || sc.Revoked {
		httpx.Error(w, r, http.StatusForbidden, "scope not authorized or revoked")
		return nil
	}
	if in.DailyBudgetMicros < 0 || in.MaxRequestMicros < 0 {
		httpx.Error(w, r, http.StatusBadRequest, "budget values must be non-negative")
		return nil
	}
	d.p14.mu.Lock()
	defer d.p14.mu.Unlock()
	if d.p14.db == nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, "room avatar policy store unavailable")
		return nil
	}
	b2i := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	if _, err := d.p14.db.ExecContext(r.Context(), `
		INSERT INTO p14_room_policies (instance_id, group_id, allow_listen, allow_mention, allow_bot_request, allow_proactive, allow_task_exec, daily_budget_micros, max_request_micros, paused, updated_by, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(instance_id, group_id) DO UPDATE SET
			allow_listen=excluded.allow_listen, allow_mention=excluded.allow_mention,
			allow_bot_request=excluded.allow_bot_request, allow_proactive=excluded.allow_proactive,
			allow_task_exec=excluded.allow_task_exec, daily_budget_micros=excluded.daily_budget_micros,
			max_request_micros=excluded.max_request_micros, paused=excluded.paused,
			updated_by=excluded.updated_by, updated_at=excluded.updated_at`,
		in.Key.InstanceID, groupID,
		b2i(in.AllowListen), b2i(in.AllowMention), b2i(in.AllowBotRequest),
		b2i(in.AllowProactive), b2i(in.AllowTaskExec),
		in.DailyBudgetMicros, in.MaxRequestMicros, b2i(in.Paused),
		in.Key.UserID, nowStr,
	); err != nil {
		httpx.Error(w, r, http.StatusInternalServerError, "failed to persist room avatar policy")
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "instanceId": in.Key.InstanceID, "groupId": groupID, "paused": in.Paused, "updatedAt": nowStr,
	})
	return nil
}

func (d *DeliveryService) handleAvatarWake(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Binding       roomavatar.AvatarBinding   `json:"binding"`
		Request       roomavatar.CrossBotRequest `json:"request"`
		ExpectedEpoch int64                      `json:"expectedEpoch"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	if strings.TrimSpace(in.Binding.GroupID) == "" || strings.TrimSpace(in.Binding.OwnerUserID) == "" || in.ExpectedEpoch <= 0 {
		writeJSON(w, http.StatusForbidden, map[string]any{"allowed": false, "reason": "groupId, ownerUserId, and positive expectedEpoch are required"})
		return nil
	}
	if err := d.cluster.CheckActiveMember(in.Binding.GroupID, in.Binding.OwnerUserID, "", in.ExpectedEpoch); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"allowed": false, "reason": "member revoked or epoch mismatch"})
		return nil
	}
	if err := d.avatar.CheckCrossBotWake(in.Binding, in.Request, in.ExpectedEpoch); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"allowed": false, "reason": err.Error()})
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"allowed": true})
	return nil
}

func (d *DeliveryService) handleAvatarDraft(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var draft roomavatar.Draft
	if err := json.Unmarshal(b, &draft); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	writeJSON(w, http.StatusOK, d.avatar.UpsertDraft(draft))
	return nil
}

func (d *DeliveryService) handleAvatarConfirm(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	// Default-closed: formal task dispatch requires an authoritative panel
	// receipt verifier; caller-supplied formalTaskId is never trusted.
	httpx.Error(w, r, http.StatusServiceUnavailable, "formal dispatch receipt verifier not configured")
	return nil
}

func (d *DeliveryService) handleAvatarCandidate(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		Op        string                     `json:"op"` // register | promote
		Candidate roomavatar.MemoryCandidate `json:"candidate"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	switch in.Op {
	case "register":
		// Never trust pre-approved / independently-passed flags on HTTP registration.
		in.Candidate.IndependentlyPassed = false
		in.Candidate.ProjectApproved = false
		in.Candidate.UserApproved = false
		in.Candidate.Revoked = false
		d.avatar.RegisterCandidate(in.Candidate)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "promote":
		// Default-closed: P8 promotion requires authoritative dual-approval
		// and independent-verification records not yet connected.
		httpx.Error(w, r, http.StatusServiceUnavailable, "P8 dual-approval verifier not configured")
	default:
		httpx.Error(w, r, http.StatusBadRequest, "unknown candidate op")
	}
	return nil
}

func (d *DeliveryService) handleAvatarRevokeSource(w http.ResponseWriter, r *http.Request, b []byte, _ bool) error {
	if !d.requireNativeAuth(w, r) {
		return nil
	}
	var in struct {
		SourceRef string `json:"sourceRef"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, "invalid json")
		return nil
	}
	invalidated := d.avatar.RevokeSource(in.SourceRef)
	writeJSON(w, http.StatusOK, map[string]any{"invalidated": invalidated})
	return nil
}

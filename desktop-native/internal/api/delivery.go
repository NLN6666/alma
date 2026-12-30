package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/yetone/alma/desktop-native/internal/delivery"
)

// DeliveryControlHeader matches server-go/internal/server.DeliveryControlHeader.
// Dedicated to MyGo <-> Go sidecar control; strictly separate from Node's bridge secret.
const DeliveryControlHeader = "X-Alma-Delivery-Token"

var (
	ErrDeliveryControlLoopbackOnly = errors.New("delivery api: native control endpoints require our own loopback Go sidecar")
	ErrDeliveryControlTokenMissing = errors.New("delivery api: missing per-launch X-Alma-Delivery-Token (sidecar not owned or token unavailable)")
	ErrDeliveryControlBaseMismatch = errors.New("delivery api: refusing to send X-Alma-Delivery-Token to a different origin")
	ErrDeliveryWorkerUnavailable   = errors.New("delivery api: background delivery worker is disabled or not ready")
)

// DeliveryScopeKey mirrors server-go/internal/deliveryauth.ScopeKey.
type DeliveryScopeKey struct {
	InstanceID  string `json:"instanceId"`
	UserID      string `json:"userId"`
	ProjectID   string `json:"projectId"`
	DeviceID    string `json:"deviceId"`
	MemberEpoch int64  `json:"memberEpoch"`
}

// DeliveryHostStatus mirrors GET /api/delivery/status host block.
type DeliveryHostStatus struct {
	Enabled    bool  `json:"enabled"`
	Ready      bool  `json:"ready"`
	Locked     bool  `json:"locked"`
	Suspended  bool  `json:"suspended"`
	Generation int64 `json:"generation"`
}

// DeliveryAuthScope mirrors server-go/internal/deliveryauth.ScopeSummary & ScopeState.
type DeliveryAuthScope struct {
	Key               DeliveryScopeKey `json:"key"`
	TaskID            string           `json:"taskId,omitempty"`
	PanelGrantVersion int64            `json:"panelGrantVersion,omitempty"`
	GrantRef          string           `json:"grantRef"`
	GrantVersion      int64            `json:"grantVersion"`
	Generation      int64            `json:"generation"`
	Mode            string           `json:"mode"`
	LeavePolicy     string           `json:"leavePolicy"`
	LockScreenAllow bool             `json:"lockScreenAllow"`
	ManualPaused    bool             `json:"manualPaused"`
	Revoked         bool             `json:"revoked"`
	RemotePending   bool             `json:"remotePending"`
	RevokeReason    string           `json:"revokeReason,omitempty"`
	ForegroundCount int              `json:"foregroundCount"`
	SessionKind     string           `json:"sessionKind,omitempty"`
	SessionExpired  bool             `json:"sessionExpired"`
}

// ClusterStatusResp mirrors server-go/internal/clusterstate.Store.Status().
type ClusterStatusResp struct {
	LocalOnly    bool   `json:"localOnly"`
	CenterHealth string `json:"centerHealth"`
	LastSyncAt   string `json:"lastSyncAt"`
	BindingCount int    `json:"bindingCount"`
	DeviceCount  int    `json:"deviceCount"`
	InviteCount  int    `json:"inviteCount"`
	MemberCount  int    `json:"memberCount"`
}

// DeliveryServiceStatus mirrors GET /api/delivery/status.
type DeliveryServiceStatus struct {
	Host    DeliveryHostStatus  `json:"host"`
	Scopes  []DeliveryAuthScope `json:"scopes"`
	Cluster ClusterStatusResp   `json:"cluster"`
}

// DeliveryRegisterScopeReq mirrors POST /api/delivery/scopes.
type DeliveryRegisterScopeReq struct {
	Key               DeliveryScopeKey `json:"key"`
	TaskID            string           `json:"taskId,omitempty"`
	PanelGrantVersion int64            `json:"panelGrantVersion,omitempty"`
	GrantRef          string           `json:"grantRef"`
	Mode              string           `json:"mode"`
	LeavePolicy       string           `json:"leavePolicy"`
	LockScreenAllow   bool             `json:"lockScreenAllow"`
	UserConfirmed     bool             `json:"userConfirmed"`
	ConfirmSummary    string           `json:"confirmSummary,omitempty"`
}

// DeliveryRegisterScopeResp mirrors POST /api/delivery/scopes response.
type DeliveryRegisterScopeResp struct {
	Scope         DeliveryAuthScope `json:"scope"`
	WorkerSynced  bool              `json:"workerSynced"`
	WorkerStopped bool              `json:"workerStopped,omitempty"`
	PendingSync   bool              `json:"pendingSync,omitempty"`
}

// DeliveryForegroundReq mirrors POST /api/delivery/scopes/foreground.
type DeliveryForegroundReq struct {
	Key        DeliveryScopeKey `json:"key"`
	WindowRef  string           `json:"windowRef"`
	Active     bool             `json:"active"`
	ClaimedNow []string         `json:"claimedNow,omitempty"`
}

// DeliveryForegroundResp mirrors POST /api/delivery/scopes/foreground response.
type DeliveryForegroundResp struct {
	OK           bool `json:"ok"`
	WorkerSynced bool `json:"workerSynced"`
}

// DeliveryPauseResp mirrors POST /api/delivery/scopes/pause response.
type DeliveryPauseResp struct {
	OK           bool `json:"ok"`
	WorkerSynced bool `json:"workerSynced"`
}

// DeliveryRevokeResp mirrors POST /api/delivery/scopes/revoke response.
type DeliveryRevokeResp struct {
	Revoked         bool `json:"revoked"`
	RemotePending   bool `json:"remotePending"`
	WorkerRevoked   bool `json:"workerRevoked"`
	RemoteConfirmed bool `json:"remoteConfirmed"`
}

// DeliverySessionBindReq mirrors POST /api/delivery/scopes/session.
type DeliverySessionBindReq struct {
	Key     DeliveryScopeKey `json:"key"`
	Session struct {
		SessionRef   string           `json:"sessionRef"`
		Kind         string           `json:"kind"`
		Scope        DeliveryScopeKey `json:"scope"`
		AllowSSE     bool             `json:"allowSse"`
		AllowRead    bool             `json:"allowRead"`
		AllowWrite   bool             `json:"allowWrite"`
		Renewable    bool             `json:"renewable"`
		ExpiresAt    string           `json:"expiresAt"`
		SessionEpoch int64            `json:"sessionEpoch"`
	} `json:"session"`
	Renew  bool  `json:"renew,omitempty"`
	TTLSec int64 `json:"ttlSec,omitempty"`
}

// DeliverySessionBindResp mirrors POST /api/delivery/scopes/session response.
type DeliverySessionBindResp struct {
	Generation      int64  `json:"generation"`
	StreamMode      string `json:"streamMode"`
	PollIntervalSec int64  `json:"pollIntervalSec"`
}

// DeliveryClusterIdentityBinding mirrors server-go/internal/clusterstate.IdentityBinding.
type DeliveryClusterIdentityBinding struct {
	AlmaUserID    string `json:"AlmaUserID"`
	PanelInstance string `json:"PanelInstance"`
	PanelUserID   string `json:"PanelUserID"`
	PanelUsername string `json:"PanelUsername"`
	GiteaInstance string `json:"GiteaInstance,omitempty"`
	GiteaUserID   string `json:"GiteaUserID,omitempty"`
	GiteaUsername string `json:"GiteaUsername,omitempty"`
}

func isLoopbackBaseURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func canonicalBase(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

// doDeliveryControl sends X-Alma-Delivery-Token strictly to the exact loopback
// Go sidecar base URL launched by this MyGo process. No ambient env fallback,
// no redirects, no browser Origin/Cookie headers, and never allowed in WASM.
func (c *Client) doDeliveryControl(ctx context.Context, method, path string, body, out any) error {
	if inBrowser || c == nil || c.Remote || !isLoopbackBaseURL(c.Base) {
		return ErrDeliveryControlLoopbackOnly
	}
	token := strings.TrimSpace(c.DeliveryControlToken)
	if token == "" {
		return ErrDeliveryControlTokenMissing
	}
	boundBase := canonicalBase(c.DeliveryControlBase)
	if boundBase == "" || boundBase != canonicalBase(c.Base) {
		return ErrDeliveryControlBaseMismatch
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, canonicalBase(c.Base)+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set(DeliveryControlHeader, token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// Clone HTTP client and strictly forbid redirects so the token can never be forwarded.
	baseHC := c.HTTP
	if baseHC == nil {
		baseHC = http.DefaultClient
	}
	hc := *baseHC
	hc.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return &Error{Status: resp.StatusCode, Message: "redirect rejected on delivery control endpoint"}
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		return fmt.Errorf("%w: %s", ErrDeliveryWorkerUnavailable, strings.TrimSpace(string(raw)))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &Error{Status: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// DeliveryStatus calls GET /api/delivery/status on server-go (health-only when anonymous).
func (c *Client) DeliveryStatus(ctx context.Context) (DeliveryServiceStatus, error) {
	var out DeliveryServiceStatus
	err := c.doDeliveryControl(ctx, http.MethodGet, "/api/delivery/status", nil, &out)
	return out, err
}

// DeliveryStatusForKey calls GET /api/delivery/status scoped to a verified instance & user identity.
func (c *Client) DeliveryStatusForKey(ctx context.Context, key DeliveryScopeKey) (DeliveryServiceStatus, error) {
	q := url.Values{}
	if key.InstanceID != "" {
		q.Set("instanceId", key.InstanceID)
	}
	if key.UserID != "" {
		q.Set("userId", key.UserID)
	}
	if key.ProjectID != "" {
		q.Set("projectId", key.ProjectID)
	}
	if key.DeviceID != "" {
		q.Set("deviceId", key.DeviceID)
	}
	path := "/api/delivery/status"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out DeliveryServiceStatus
	err := c.doDeliveryControl(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

// DeliveryRegisterScope calls POST /api/delivery/scopes on server-go.
func (c *Client) DeliveryRegisterScope(ctx context.Context, req DeliveryRegisterScopeReq) (DeliveryRegisterScopeResp, error) {
	var out DeliveryRegisterScopeResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/delivery/scopes", req, &out)
	return out, err
}

// DeliveryBindSession calls POST /api/delivery/scopes/session on server-go.
func (c *Client) DeliveryBindSession(ctx context.Context, req DeliverySessionBindReq) (DeliverySessionBindResp, error) {
	var out DeliverySessionBindResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/delivery/scopes/session", req, &out)
	return out, err
}

// DeliveryUpdateForeground calls POST /api/delivery/scopes/foreground on server-go.
func (c *Client) DeliveryUpdateForeground(ctx context.Context, req DeliveryForegroundReq) (DeliveryForegroundResp, error) {
	var out DeliveryForegroundResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/delivery/scopes/foreground", req, &out)
	return out, err
}

// DeliveryPauseScope calls POST /api/delivery/scopes/pause on server-go and preserves workerSynced.
func (c *Client) DeliveryPauseScope(ctx context.Context, key DeliveryScopeKey, paused bool, reason string) (DeliveryPauseResp, error) {
	var out DeliveryPauseResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/delivery/scopes/pause", map[string]any{
		"key":    key,
		"paused": paused,
		"reason": reason,
	}, &out)
	return out, err
}

// DeliveryRevokeScope calls POST /api/delivery/scopes/revoke on server-go.
func (c *Client) DeliveryRevokeScope(ctx context.Context, key DeliveryScopeKey, reason string) (DeliveryRevokeResp, error) {
	var out DeliveryRevokeResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/delivery/scopes/revoke", map[string]any{
		"key":    key,
		"reason": reason,
	}, &out)
	return out, err
}

// DeliveryApproval calls the dedicated human-confirmed POST /api/delivery/scopes/approval route
// using the unified {key, command} contract. Ordinary /api/delivery/command cannot approve outbound.
func (c *Client) DeliveryApproval(ctx context.Context, key DeliveryScopeKey, cmd delivery.Command) (delivery.Result, error) {
	var out delivery.Result
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/delivery/scopes/approval", map[string]any{
		"key":     key,
		"command": cmd,
	}, &out)
	return out, err
}

// DeliveryRecapRead calls the dedicated POST /api/delivery/scopes/recap-read route
// using the unified {key, command} contract bound to the verified member identity.
func (c *Client) DeliveryRecapRead(ctx context.Context, key DeliveryScopeKey, cmd delivery.Command) (delivery.Result, error) {
	var out delivery.Result
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/delivery/scopes/recap-read", map[string]any{
		"key":     key,
		"command": cmd,
	}, &out)
	return out, err
}

// DeliveryCommand calls POST /api/delivery/command on server-go.
func (c *Client) DeliveryCommand(ctx context.Context, key DeliveryScopeKey, taskID string, cmd delivery.Command) (delivery.Result, error) {
	var out delivery.Result
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/delivery/command", map[string]any{
		"key":     key,
		"taskId":  taskID,
		"command": cmd,
	}, &out)
	return out, err
}

// ClusterStatus calls GET /api/cluster/status on server-go.
func (c *Client) ClusterStatus(ctx context.Context) (ClusterStatusResp, error) {
	var out ClusterStatusResp
	err := c.doDeliveryControl(ctx, http.MethodGet, "/api/cluster/status", nil, &out)
	return out, err
}

// ClusterSetHealth calls POST /api/cluster/health on server-go.
func (c *Client) ClusterSetHealth(ctx context.Context, localOnly *bool, health string) (ClusterStatusResp, error) {
	var out ClusterStatusResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/cluster/health", map[string]any{
		"localOnly": localOnly,
		"health":    health,
	}, &out)
	return out, err
}

// ClusterBind calls POST /api/cluster/bindings on server-go.
func (c *Client) ClusterBind(ctx context.Context, op string, binding DeliveryClusterIdentityBinding, out any) error {
	return c.doDeliveryControl(ctx, http.MethodPost, "/api/cluster/bindings", map[string]any{
		"op":      op,
		"binding": binding,
	}, out)
}

// ClusterDevices calls POST /api/cluster/devices on server-go.
func (c *Client) ClusterDevices(ctx context.Context, req any, out any) error {
	return c.doDeliveryControl(ctx, http.MethodPost, "/api/cluster/devices", req, out)
}

// ClusterInvites calls POST /api/cluster/invites on server-go.
func (c *Client) ClusterInvites(ctx context.Context, req any, out any) error {
	return c.doDeliveryControl(ctx, http.MethodPost, "/api/cluster/invites", req, out)
}

// ClusterMessages calls POST /api/cluster/messages on server-go.
func (c *Client) ClusterMessages(ctx context.Context, req any, out any) error {
	return c.doDeliveryControl(ctx, http.MethodPost, "/api/cluster/messages", req, out)
}

// ClusterCatchUp calls POST /api/cluster/catchup on server-go.
func (c *Client) ClusterCatchUp(ctx context.Context, req any, out any) error {
	return c.doDeliveryControl(ctx, http.MethodPost, "/api/cluster/catchup", req, out)
}

// RoomAvatarPolicy calls POST /api/room-avatar/policy on server-go.
func (c *Client) RoomAvatarPolicy(ctx context.Context, req any, out any) error {
	return c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/policy", req, out)
}

// RoomAvatarWakeCheck calls POST /api/room-avatar/wake-check on server-go.
func (c *Client) RoomAvatarWakeCheck(ctx context.Context, req any, out any) error {
	return c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/wake-check", req, out)
}

// RoomAvatarMemory calls POST /api/room-avatar/memory on server-go.
func (c *Client) RoomAvatarMemory(ctx context.Context, req any, out any) error {
	return c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/memory", req, out)
}

// RoomAvatarUpsertDraft calls POST /api/room-avatar/drafts on server-go.
func (c *Client) RoomAvatarUpsertDraft(ctx context.Context, draft any, out any) error {
	return c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/drafts", draft, out)
}

// RoomAvatarConfirmDraft calls POST /api/room-avatar/drafts/confirm on server-go.
func (c *Client) RoomAvatarConfirmDraft(ctx context.Context, draftID string, expectedVersion int64, idempotencyKey, formalTaskID string, out any) error {
	return c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/drafts/confirm", map[string]any{
		"draftId":         draftID,
		"expectedVersion": expectedVersion,
		"idempotencyKey":  idempotencyKey,
		"formalTaskId":    formalTaskID,
	}, out)
}

// RoomAvatarRevokeSource calls POST /api/room-avatar/revoke-source on server-go.
func (c *Client) RoomAvatarRevokeSource(ctx context.Context, sourceRef string, out any) error {
	return c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/revoke-source", map[string]any{
		"sourceRef": sourceRef,
	}, out)
}

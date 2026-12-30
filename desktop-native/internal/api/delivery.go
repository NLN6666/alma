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
	Reconciled bool  `json:"reconciled,omitempty"`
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
	Key                 DeliveryScopeKey `json:"key"`
	TaskID              string           `json:"taskId,omitempty"`
	PanelGrantVersion   int64            `json:"panelGrantVersion,omitempty"`
	DependsOnGroup      bool             `json:"dependsOnGroup,omitempty"`
	PreparingCheckpoint bool             `json:"preparingCheckpoint,omitempty"`
	GrantRef            string           `json:"grantRef"`
	Mode                string           `json:"mode"`
	LeavePolicy         string           `json:"leavePolicy"`
	LockScreenAllow     bool             `json:"lockScreenAllow"`
	UserConfirmed       bool             `json:"userConfirmed"`
	ConfirmSummary      string           `json:"confirmSummary,omitempty"`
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
	Key          DeliveryScopeKey `json:"key"`
	WindowRef    string           `json:"windowRef"`
	Active       bool             `json:"active"`
	LeaseSeconds int              `json:"leaseSeconds,omitempty"`
	Reason       string           `json:"reason,omitempty"`
	ClaimedNow   []string         `json:"claimedNow,omitempty"`
}

// DeliveryForegroundResp mirrors POST /api/delivery/scopes/foreground response.
type DeliveryForegroundResp struct {
	OK           bool `json:"ok"`
	WorkerSynced bool `json:"workerSynced"`
}

// DeliveryPauseResp mirrors POST /api/delivery/scopes/pause response.
type DeliveryPauseResp struct {
	OK            bool `json:"ok"`
	WorkerSynced  bool `json:"workerSynced"`
	WorkerStopped bool `json:"workerStopped,omitempty"`
	PendingSync   bool `json:"pendingSync,omitempty"`
}

// DeliveryRevokeResp mirrors POST /api/delivery/scopes/revoke response.
type DeliveryRevokeResp struct {
	Revoked         bool `json:"revoked"`
	RemotePending   bool `json:"remotePending"`
	WorkerRevoked   bool `json:"workerRevoked"`
	WorkerStopped   bool `json:"workerStopped,omitempty"`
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
	return c.doDeliveryControlWithHeaders(ctx, method, path, nil, body, out)
}

func (c *Client) doDeliveryControlWithHeaders(ctx context.Context, method, path string, extraHeaders map[string]string, body, out any) error {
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
	for hk, hv := range extraHeaders {
		if strings.TrimSpace(hk) != "" && strings.TrimSpace(hv) != "" {
			req.Header.Set(hk, strings.TrimSpace(hv))
		}
	}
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

// DeliveryEventsSubscribeReq mirrors server-go POST /api/delivery/events/subscribe.
// SessionToken is a panel-scoped session token ONLY (never MCP token or global control secret).
type DeliveryEventsSubscribeReq struct {
	Key             DeliveryScopeKey `json:"key"`
	PanelURL        string           `json:"panelUrl"`
	CredentialKind  string           `json:"credentialKind"` // project_session | event_grant
	SessionToken    string           `json:"sessionToken"`
	LeaseSeconds    int              `json:"leaseSeconds,omitempty"`
	Cursor          string           `json:"cursor,omitempty"`
	SnapshotVersion int64            `json:"snapshotVersion,omitempty"`
}

// DeliveryEventSubStatus mirrors deliveryevents.StatusSnapshot.
type DeliveryEventSubStatus struct {
	Key             DeliveryScopeKey `json:"key"`
	ScopeID         string           `json:"scopeId"`
	State           string           `json:"state"`
	Cursor          string           `json:"cursor,omitempty"`
	SnapshotVersion int64            `json:"snapshotVersion,omitempty"`
	ExpiresAt       string           `json:"expiresAt,omitempty"`
	ReconnectCount  int              `json:"reconnectCount"`
	LastErrorCode   string           `json:"lastErrorCode,omitempty"`
	UpdatedAt       string           `json:"updatedAt,omitempty"`
}

// DeliveryBotOverviewItem mirrors server-go GET /api/delivery/bot/overview item.
type DeliveryBotOverviewItem struct {
	ProjectID  string `json:"projectId"`
	Mode       string `json:"mode"`
	Leave      string `json:"leavePolicy"`
	Paused     bool   `json:"paused"`
	Priority   int    `json:"priority"`
	Generation int64  `json:"generation"`
	SSEState   string `json:"sseState,omitempty"`
	Cursor     string `json:"cursor,omitempty"`
}

// DeliveryEventsSubscribe registers a user-authorized project SSE stream on server-go's sole Broker.
func (c *Client) DeliveryEventsSubscribe(ctx context.Context, req DeliveryEventsSubscribeReq) (DeliveryEventSubStatus, error) {
	var out struct {
		OK           bool                   `json:"ok"`
		Subscription DeliveryEventSubStatus `json:"subscription"`
	}
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/delivery/events/subscribe", req, &out)
	return out.Subscription, err
}

// DeliveryEventsUnsubscribe stops a project SSE stream on server-go's sole Broker.
func (c *Client) DeliveryEventsUnsubscribe(ctx context.Context, key DeliveryScopeKey) (bool, error) {
	var out struct {
		OK      bool `json:"ok"`
		Stopped bool `json:"stopped"`
	}
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/delivery/events/unsubscribe", map[string]any{"key": key}, &out)
	return out.Stopped, err
}

// DeliveryEventsStatus queries SSE subscription states for a verified identity.
func (c *Client) DeliveryEventsStatus(ctx context.Context, key DeliveryScopeKey) ([]DeliveryEventSubStatus, error) {
	q := url.Values{}
	q.Set("instanceId", key.InstanceID)
	q.Set("userId", key.UserID)
	q.Set("deviceId", key.DeviceID)
	var out struct {
		Subscriptions []DeliveryEventSubStatus `json:"subscriptions"`
	}
	err := c.doDeliveryControl(ctx, http.MethodGet, "/api/delivery/events/status?"+q.Encode(), nil, &out)
	return out.Subscriptions, err
}

// DeliveryBotOverview queries the Main Bot's scoped, redacted project overview.
func (c *Client) DeliveryBotOverview(ctx context.Context, key DeliveryScopeKey) ([]DeliveryBotOverviewItem, error) {
	q := url.Values{}
	q.Set("instanceId", key.InstanceID)
	q.Set("userId", key.UserID)
	q.Set("deviceId", key.DeviceID)
	var out struct {
		Projects []DeliveryBotOverviewItem `json:"projects"`
	}
	err := c.doDeliveryControl(ctx, http.MethodGet, "/api/delivery/bot/overview?"+q.Encode(), nil, &out)
	return out.Projects, err
}

// DeliveryBotPriority sets a project's background scheduling priority (0..100).
func (c *Client) DeliveryBotPriority(ctx context.Context, key DeliveryScopeKey, priority int) (bool, error) {
	var out struct {
		OK           bool `json:"ok"`
		Priority     int  `json:"priority"`
		WorkerSynced bool `json:"workerSynced"`
	}
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/delivery/bot/priority", map[string]any{
		"key":      key,
		"priority": priority,
	}, &out)
	return out.WorkerSynced, err
}

// DeliveryBotPause pauses or resumes a project via the Main Bot pause endpoint.
func (c *Client) DeliveryBotPause(ctx context.Context, key DeliveryScopeKey, paused bool, reason string) (DeliveryPauseResp, error) {
	var out DeliveryPauseResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/delivery/bot/pause", map[string]any{
		"key":    key,
		"paused": paused,
		"reason": reason,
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

// RoomAvatarRevokeSource calls legacy POST /api/room-avatar/revoke-source on server-go.
func (c *Client) RoomAvatarRevokeSource(ctx context.Context, sourceRef string, out any) error {
	return c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/revoke-source", map[string]any{
		"sourceRef": sourceRef,
	}, out)
}

// === P14 production routes aligned 1:1 with server-go/internal/server/delivery_p14.go ===

// P14SummaryLeaseReq mirrors POST /api/room-avatar/summary-lease.
type P14SummaryLeaseReq struct {
	ProjectID          string `json:"projectId"`
	GroupID            string `json:"groupId"`
	TopicID            string `json:"topicId"`
	RootEventID        string `json:"rootEventId"`
	BotID              string `json:"botId"`
	LeaseSeconds       int    `json:"leaseSeconds,omitempty"`
	SourceRef          string `json:"sourceRef,omitempty"`
	CenterSessionToken string `json:"centerSessionToken"`
}

// P14BudgetReserveReq mirrors POST /api/room-avatar/budget/reserve.
type P14BudgetReserveReq struct {
	Key                DeliveryScopeKey `json:"key"`
	OpID               string           `json:"opId"`
	BotID              string           `json:"botId,omitempty"`
	ProviderID         string           `json:"providerId,omitempty"`
	BudgetDate         string           `json:"budgetDate,omitempty"`
	DailyLimitMicroUSD int64            `json:"dailyLimitMicroUsd,omitempty"`
	AmountMicroUSD     int64            `json:"amountMicroUsd"`
}

// P14BudgetResp mirrors POST /api/room-avatar/budget/reserve and /settle responses.
type P14BudgetResp struct {
	OK            bool   `json:"ok"`
	Duplicate     bool   `json:"duplicate,omitempty"`
	Status        string `json:"status"` // reserved | settled | unknown_hold | released
	SpentMicroUSD int64  `json:"spentMicroUsd"`
}

// P14BudgetSettleReq mirrors POST /api/room-avatar/budget/settle.
type P14BudgetSettleReq struct {
	OpID           string `json:"opId"`
	Outcome        string `json:"outcome"` // settled | unknown | released
	ActualMicroUSD int64  `json:"actualMicroUsd,omitempty"`
}

// P14RoomPolicyReq mirrors POST /api/room-avatar/policy on server-go.
type P14RoomPolicyReq struct {
	Key                 DeliveryScopeKey `json:"key"`
	GroupID             string           `json:"groupId"`
	CenterToken         string           `json:"centerToken"`
	AllowListen         bool             `json:"allowListen"`
	AllowMention        bool             `json:"allowMention"`
	AllowBotRequest     bool             `json:"allowBotRequest"`
	AllowProactive      bool             `json:"allowProactive"`
	AllowTaskExec       bool             `json:"allowTaskExec"`
	DailyBudgetMicroUSD int64            `json:"dailyBudgetMicroUsd"`
	MaxRequestMicroUSD  int64            `json:"maxRequestMicroUsd"`
	Paused              bool             `json:"paused"`
}

// P14RoomPolicyResp mirrors POST /api/room-avatar/policy response.
type P14RoomPolicyResp struct {
	OK         bool   `json:"ok"`
	InstanceID string `json:"instanceId"`
	GroupID    string `json:"groupId"`
	Paused     bool   `json:"paused"`
	UpdatedAt  string `json:"updatedAt"`
}

// P14StatePolicyView mirrors the policy block returned by GET /api/room-avatar/state.
type P14StatePolicyView struct {
	AllowListen         bool   `json:"allowListen"`
	AllowMention        bool   `json:"allowMention"`
	AllowBotRequest     bool   `json:"allowBotRequest"`
	AllowProactive      bool   `json:"allowProactive"`
	AllowTaskExec       bool   `json:"allowTaskExec"`
	DailyBudgetMicroUSD int64  `json:"dailyBudgetMicroUsd"`
	MaxRequestMicroUSD  int64  `json:"maxRequestMicroUsd"`
	Paused              bool   `json:"paused"`
	UpdatedAt           string `json:"updatedAt"`
}

// P14StateDraftView mirrors each draft item returned by GET /api/room-avatar/state.
type P14StateDraftView struct {
	DraftID            string   `json:"draftId"`
	ProjectID          string   `json:"projectId"`
	GroupID            string   `json:"groupId,omitempty"`
	BotID              string   `json:"botId,omitempty"`
	Title              string   `json:"title"`
	Assignee           string   `json:"assignee,omitempty"`
	Dependencies       []string `json:"dependencies,omitempty"`
	DueAt              string   `json:"dueAt,omitempty"`
	AcceptanceCriteria string   `json:"acceptanceCriteria,omitempty"`
	Attachments        []string `json:"attachments,omitempty"`
	PreviewHash        string   `json:"previewHash"`
	Status             string   `json:"status"`
	FormalTaskID       string   `json:"formalTaskId,omitempty"`
	Receipt            string   `json:"receipt,omitempty"`
}

// P14StateResp mirrors GET /api/room-avatar/state?instanceId=...&userId=...&deviceId=...&roomId=...
type P14StateResp struct {
	OK     bool                `json:"ok"`
	RoomID string              `json:"roomId"`
	Policy *P14StatePolicyView `json:"policy,omitempty"`
	Drafts []P14StateDraftView `json:"drafts,omitempty"`
}

// P14DispatchPreviewReq mirrors POST /api/room-avatar/dispatch/preview (all fields covered by previewHash).
type P14DispatchPreviewReq struct {
	Key                DeliveryScopeKey `json:"key"`
	GroupID            string           `json:"groupId"`
	BotID              string           `json:"botId"`
	CenterToken        string           `json:"centerToken"`
	DraftID            string           `json:"draftId"`
	Title              string           `json:"title"`
	SourceRef          string           `json:"sourceRef,omitempty"`
	Assignee           string           `json:"assignee,omitempty"`
	Dependencies       []string         `json:"dependencies,omitempty"`
	DueAt              string           `json:"dueAt,omitempty"`
	Acceptance         string           `json:"acceptance,omitempty"`
	AcceptanceCriteria string           `json:"acceptanceCriteria,omitempty"`
	Attachments        []string         `json:"attachments,omitempty"`
}

// P14DispatchPreviewResp mirrors POST /api/room-avatar/dispatch/preview response.
type P14DispatchPreviewResp struct {
	OK          bool   `json:"ok"`
	DraftID     string `json:"draftId"`
	PreviewHash string `json:"previewHash"`
}

// P14DispatchConfirmReq mirrors POST /api/room-avatar/dispatch/confirm.
type P14DispatchConfirmReq struct {
	DraftID           string           `json:"draftId"`
	PreviewHash       string           `json:"previewHash"`
	Key               DeliveryScopeKey `json:"key"`
	GroupID           string           `json:"groupId,omitempty"`
	BotID             string           `json:"botId,omitempty"`
	MemberEpoch       int64            `json:"memberEpoch,omitempty"`
	CenterToken       string           `json:"centerToken"`
	PanelSessionToken string           `json:"panelSessionToken"`
}

// P14DispatchConfirmResp mirrors POST /api/room-avatar/dispatch/confirm response.
type P14DispatchConfirmResp struct {
	OK           bool   `json:"ok"`
	Duplicate    bool   `json:"duplicate,omitempty"`
	Reconciled   bool   `json:"reconciled,omitempty"`
	FormalTaskID string `json:"formalTaskId"`
	Receipt      string `json:"receipt"`
}

// P14CandidateApproveProjectReq mirrors POST /api/room-avatar/candidates/approve-project.
// Requires authoritative P8 verificationEvidenceRef (never a client checkbox).
type P14CandidateApproveProjectReq struct {
	Key                     DeliveryScopeKey `json:"key"`
	CandidateID             string           `json:"candidateId"`
	SourceRef               string           `json:"sourceRef,omitempty"`
	AbstractedMethod        string           `json:"abstractedMethod"`
	VerificationEvidenceRef string           `json:"verificationEvidenceRef"`
	IndependentlyPassed     *bool            `json:"independentlyPassed,omitempty"`
}

// P14CandidateStageResp mirrors approve-project and approve-owner responses.
type P14CandidateStageResp struct {
	OK          bool   `json:"ok"`
	CandidateID string `json:"candidateId"`
	Stage       string `json:"stage"` // project_approved | dual_approved
}

// P14CandidatePromoteResp mirrors POST /api/room-avatar/candidates/approve response.
type P14CandidatePromoteResp struct {
	OK          bool   `json:"ok"`
	CandidateID string `json:"candidateId"`
	Promoted    bool   `json:"promoted"`
}

// P14SourceRevokeResp mirrors POST /api/room-avatar/sources/revoke response.
type P14SourceRevokeResp struct {
	OK                   bool   `json:"ok"`
	SourceRef            string `json:"sourceRef"`
	RevokedArtifacts     int    `json:"revokedArtifacts"`
	PreservedFormalTasks int    `json:"preservedFormalTasks"`
}

// P14WakeCheckResp mirrors POST /api/room-avatar/wake-check response.
type P14WakeCheckResp struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
}

// RoomAvatarSetPolicy persists room wake policy & budgets to server-go SQLite
// via POST /api/room-avatar/policy.
func (c *Client) RoomAvatarSetPolicy(ctx context.Context, req P14RoomPolicyReq) (P14RoomPolicyResp, error) {
	var out P14RoomPolicyResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/policy", req, &out)
	return out, err
}

// RoomAvatarState hydrates persisted room wake policy & authorized drafts from
// GET /api/room-avatar/state?instanceId=...&userId=...&deviceId=...&projectId=...&roomId=...&memberEpoch=...
// Authenticates group membership via short-lived in-memory X-Alma-Center-Token header.
func (c *Client) RoomAvatarState(ctx context.Context, key DeliveryScopeKey, roomID, centerToken string) (P14StateResp, error) {
	q := url.Values{}
	q.Set("instanceId", strings.TrimSpace(key.InstanceID))
	q.Set("userId", strings.TrimSpace(key.UserID))
	q.Set("deviceId", strings.TrimSpace(key.DeviceID))
	if strings.TrimSpace(key.ProjectID) != "" {
		q.Set("projectId", strings.TrimSpace(key.ProjectID))
	}
	q.Set("roomId", strings.TrimSpace(roomID))
	if key.MemberEpoch > 0 {
		q.Set("memberEpoch", fmt.Sprint(key.MemberEpoch))
	}
	var headers map[string]string
	if tok := strings.TrimSpace(centerToken); tok != "" {
		headers = map[string]string{"X-Alma-Center-Token": tok}
	}
	var out P14StateResp
	err := c.doDeliveryControlWithHeaders(ctx, http.MethodGet, "/api/room-avatar/state?"+q.Encode(), headers, nil, &out)
	return out, err
}

// RoomAvatarSummaryLease acquires an exclusive center-backed summary lease via server-go.
// Fails closed (503) when center is unconfigured/unreachable; returns 409 on contention/unknown_hold.
func (c *Client) RoomAvatarSummaryLease(ctx context.Context, req P14SummaryLeaseReq) (CenterSummaryLeaseResp, error) {
	var out CenterSummaryLeaseResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/summary-lease", req, &out)
	return out, err
}

// RoomAvatarBudgetReserve reserves budget write-before-call on server-go SQLite.
func (c *Client) RoomAvatarBudgetReserve(ctx context.Context, req P14BudgetReserveReq) (P14BudgetResp, error) {
	var out P14BudgetResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/budget/reserve", req, &out)
	return out, err
}

// RoomAvatarBudgetSettle settles, releases, or marks unknown_hold on a budget reservation.
func (c *Client) RoomAvatarBudgetSettle(ctx context.Context, req P14BudgetSettleReq) (P14BudgetResp, error) {
	var out P14BudgetResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/budget/settle", req, &out)
	return out, err
}

// RoomAvatarDispatchPreview creates/re-previews a formal task dispatch draft and returns its authoritative previewHash.
func (c *Client) RoomAvatarDispatchPreview(ctx context.Context, req P14DispatchPreviewReq) (P14DispatchPreviewResp, error) {
	var out P14DispatchPreviewResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/dispatch/preview", req, &out)
	return out, err
}

// RoomAvatarDispatchConfirm confirms a specific previewHash to formally dispatch via CollabPanel,
// carrying caller key, groupId, botId, memberEpoch, and short-lived in-memory centerToken & panelSessionToken.
func (c *Client) RoomAvatarDispatchConfirm(ctx context.Context, req P14DispatchConfirmReq) (P14DispatchConfirmResp, error) {
	req.DraftID = strings.TrimSpace(req.DraftID)
	req.PreviewHash = strings.TrimSpace(req.PreviewHash)
	var out P14DispatchConfirmResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/dispatch/confirm", req, &out)
	return out, err
}

// RoomAvatarCandidateApproveProject records project-side P8 approval with de-identified abstractedMethod.
func (c *Client) RoomAvatarCandidateApproveProject(ctx context.Context, req P14CandidateApproveProjectReq) (P14CandidateStageResp, error) {
	var out P14CandidateStageResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/candidates/approve-project", req, &out)
	return out, err
}

// RoomAvatarCandidateApproveOwner records owner-side P8 approval (distinct userId required; self-approval returns 403).
func (c *Client) RoomAvatarCandidateApproveOwner(ctx context.Context, key DeliveryScopeKey, candidateID string) (P14CandidateStageResp, error) {
	var out P14CandidateStageResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/candidates/approve-owner", map[string]any{
		"key":         key,
		"candidateId": strings.TrimSpace(candidateID),
	}, &out)
	return out, err
}

// RoomAvatarCandidatePromote promotes a P8 candidate to skill ONLY when both persisted approvals exist.
func (c *Client) RoomAvatarCandidatePromote(ctx context.Context, candidateID string) (P14CandidatePromoteResp, error) {
	var out P14CandidatePromoteResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/candidates/approve", map[string]any{
		"candidateId": strings.TrimSpace(candidateID),
	}, &out)
	return out, err
}

// RoomAvatarRevokeSourceV2 revokes a sourceRef and propagates invalidation to derived artifacts while preserving confirmed formal tasks.
func (c *Client) RoomAvatarRevokeSourceV2(ctx context.Context, sourceRef string) (P14SourceRevokeResp, error) {
	var out P14SourceRevokeResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/sources/revoke", map[string]any{
		"sourceRef": strings.TrimSpace(sourceRef),
	}, &out)
	return out, err
}

// === P14 Main Bot Registry & Real Active Summary Contracts (GRP01-04) ===

// P14AvailableBot mirrors one owner-verified bot returned by GET /api/room-avatar/bots
// from the production Bot registry (reusing existing BotProfile, model/provider, and budget data).
type P14AvailableBot struct {
	ID                 string   `json:"id"`
	BotID              string   `json:"botId,omitempty"`
	Slug               string   `json:"slug"`
	Name               string   `json:"name"`
	Description        string   `json:"description,omitempty"`
	IsDefault          bool     `json:"isDefault,omitempty"`
	IsMain             bool     `json:"isMain,omitempty"`
	Enabled            bool     `json:"enabled"`
	OwnerUserID        string   `json:"ownerUserId,omitempty"`
	Role               string   `json:"role,omitempty"`
	Model              string   `json:"model,omitempty"`
	ProviderID         string   `json:"providerId,omitempty"`
	ProviderType       string   `json:"providerType,omitempty"`
	RecipientHost      string   `json:"recipientHost,omitempty"`
	BillingSource      string   `json:"billingSource,omitempty"` // byok | supported_subscription | unsupported_subscription | unknown
	ProviderSupported  *bool    `json:"providerSupported,omitempty"`
	UnsupportedReason  string   `json:"unsupportedReason,omitempty"`
	DailyBudgetMicros  int64    `json:"dailyBudgetMicroUsd,omitempty"`
	SpentTodayMicros   int64    `json:"spentTodayMicroUsd,omitempty"`
	MaxRequestMicros   int64    `json:"maxRequestMicroUsd,omitempty"`
	DailyBudgetUSD     *float64 `json:"dailyBudgetUsd,omitempty"`
	SpentTodayUSD      float64  `json:"spentTodayUsd,omitempty"`
}

func (b P14AvailableBot) EffectiveID() string {
	if s := strings.TrimSpace(b.ID); s != "" {
		return s
	}
	return strings.TrimSpace(b.BotID)
}

func (b P14AvailableBot) EffectiveDailyBudgetMicros() int64 {
	if b.DailyBudgetMicros > 0 {
		return b.DailyBudgetMicros
	}
	if b.DailyBudgetUSD != nil && *b.DailyBudgetUSD > 0 {
		return int64(*b.DailyBudgetUSD * 1_000_000)
	}
	return 0
}

func (b P14AvailableBot) EffectiveSpentMicros() int64 {
	if b.SpentTodayMicros > 0 {
		return b.SpentTodayMicros
	}
	if b.SpentTodayUSD > 0 {
		return int64(b.SpentTodayUSD * 1_000_000)
	}
	return 0
}

func (b P14AvailableBot) IsMainBot() bool {
	return b.IsDefault || b.IsMain
}

// IsProviderSupported returns false if the server explicitly marked the bot's provider
// unadapted (providerSupported=false or non-empty unsupportedReason). When omitted by
// GET /api/room-avatar/bots (which only returns eligible production bots), returns true
// and server-side POST /api/room-avatar/summary enforces BYOK verification.
func (b P14AvailableBot) IsProviderSupported() bool {
	if strings.TrimSpace(b.UnsupportedReason) != "" {
		return false
	}
	if b.ProviderSupported != nil && !*b.ProviderSupported {
		return false
	}
	return true
}

// P14BotsResp mirrors GET /api/room-avatar/bots response.
type P14BotsResp struct {
	OK   bool              `json:"ok"`
	Bots []P14AvailableBot `json:"bots"`
}

// P14SummaryReq mirrors POST /api/room-avatar/summary request.
// Strictly carries ONLY {key, groupId, botId, topicId, rootEventId, centerToken, operationId}:
// clients NEVER self-report model credentials, cost, authorization, or message bodies.
type P14SummaryReq struct {
	Key         DeliveryScopeKey `json:"key"`
	GroupID     string           `json:"groupId"`
	BotID       string           `json:"botId"`
	TopicID     string           `json:"topicId"`
	RootEventID string           `json:"rootEventId"`
	CenterToken string           `json:"centerToken"`
	OperationID string           `json:"operationId"`
}

// P14SummaryResp mirrors POST /api/room-avatar/summary response.
type P14SummaryResp struct {
	OK            bool   `json:"ok,omitempty"`
	Status        string `json:"status"` // completed | unknown | unknown_hold | denied | rejected | failed
	Summary       string `json:"summary,omitempty"`
	Receipt       string `json:"receipt,omitempty"`
	UsageMicroUSD int64  `json:"usageMicroUsd,omitempty"`
	Reason        string `json:"reason,omitempty"`
	Error         string `json:"error,omitempty"`
	Model         string `json:"model,omitempty"`
	RecipientHost string `json:"recipientHost,omitempty"`
}

// RoomAvatarListBots fetches owner-verified Bots available for P14 room binding via
// GET /api/room-avatar/bots using native same-origin X-Alma-Delivery-Token auth and
// X-Alma-Center-Token group membership proof.
func (c *Client) RoomAvatarListBots(ctx context.Context, key DeliveryScopeKey, groupID, centerToken string) (P14BotsResp, error) {
	q := url.Values{}
	if s := strings.TrimSpace(key.InstanceID); s != "" {
		q.Set("instanceId", s)
	}
	if s := strings.TrimSpace(key.UserID); s != "" {
		q.Set("userId", s)
	}
	if s := strings.TrimSpace(key.DeviceID); s != "" {
		q.Set("deviceId", s)
	}
	if s := strings.TrimSpace(key.ProjectID); s != "" {
		q.Set("projectId", s)
	}
	if s := strings.TrimSpace(groupID); s != "" {
		q.Set("groupId", s)
	}
	if key.MemberEpoch > 0 {
		q.Set("memberEpoch", fmt.Sprint(key.MemberEpoch))
	}
	path := "/api/room-avatar/bots"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var headers map[string]string
	if tok := strings.TrimSpace(centerToken); tok != "" {
		headers = map[string]string{"X-Alma-Center-Token": tok}
	}
	var out P14BotsResp
	err := c.doDeliveryControlWithHeaders(ctx, http.MethodGet, path, headers, nil, &out)
	return out, err
}

// RoomAvatarRunSummary triggers one authoritative server-side room summary via
// POST /api/room-avatar/summary using ONLY {key, groupId, botId, topicId, rootEventId, centerToken, operationId}.
func (c *Client) RoomAvatarRunSummary(ctx context.Context, req P14SummaryReq) (P14SummaryResp, error) {
	req.GroupID = strings.TrimSpace(req.GroupID)
	req.BotID = strings.TrimSpace(req.BotID)
	req.TopicID = strings.TrimSpace(req.TopicID)
	req.RootEventID = strings.TrimSpace(req.RootEventID)
	req.OperationID = strings.TrimSpace(req.OperationID)
	req.CenterToken = strings.TrimSpace(req.CenterToken)
	if req.GroupID == "" || req.BotID == "" || req.TopicID == "" || req.RootEventID == "" || req.OperationID == "" {
		return P14SummaryResp{}, errors.New("delivery api: groupId, botId, topicId, rootEventId, and operationId are required for room summary")
	}
	if req.CenterToken == "" {
		return P14SummaryResp{}, errors.New("delivery api: centerToken is required for room summary")
	}
	var out P14SummaryResp
	err := c.doDeliveryControl(ctx, http.MethodPost, "/api/room-avatar/summary", req, &out)
	return out, err
}

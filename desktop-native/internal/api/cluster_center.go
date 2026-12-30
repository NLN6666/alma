package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var (
	ErrCenterLocalOnly    = errors.New("cluster center: local-only mode is active")
	ErrCenterNoEndpoints  = errors.New("cluster center: no trusted center endpoints configured")
	ErrCenterUntrustedURL = errors.New("cluster center: endpoint must be https or loopback http without credentials")
	ErrCenterNoSession    = errors.New("cluster center: center session token is required")
	ErrCenterUnavailable  = errors.New("cluster center: all center gateways are unreachable or unavailable")
)

// CenterHealthResp mirrors clusterserver GET /health.
type CenterHealthResp struct {
	OK            bool   `json:"ok"`
	Role          string `json:"role"`
	ExecAuthority bool   `json:"execAuthority"`
}

// CenterSession mirrors clusterserver POST /v1/auth/exchange response.
type CenterSession struct {
	InstanceID  string `json:"instanceId"`
	UserID      string `json:"userId"`
	DeviceID    string `json:"deviceId"`
	SessionTok  string `json:"sessionTok"`
	DeviceProof string `json:"deviceProof,omitempty"` // returned ONCE on initial device enrollment
	MemberEpoch int64  `json:"memberEpoch"`
	ExpiresAt   string `json:"expiresAt"`
}

// CenterDevice mirrors clusterserver GET /v1/devices item.
type CenterDevice struct {
	DeviceID    string `json:"deviceId"`
	MemberEpoch int64  `json:"memberEpoch"`
	Revoked     bool   `json:"revoked"`
	LastSeenAt  string `json:"lastSeenAt"`
	Presence    string `json:"presence"` // online | stale | offline | revoked
}

// CenterHeartbeatResp mirrors clusterserver POST /v1/devices/heartbeat.
type CenterHeartbeatResp struct {
	OK                 bool   `json:"ok"`
	LastSeenAt         string `json:"lastSeenAt"`
	HeartbeatSeconds   int    `json:"heartbeatSeconds"`
	OfflineAfterSecond int    `json:"offlineAfterSecond"`
}

// CenterDiscoverableDevice mirrors GET /v1/devices/discover?groupId=... item.
type CenterDiscoverableDevice struct {
	UserID     string `json:"userId"`
	DeviceID   string `json:"deviceId"`
	LastSeenAt string `json:"lastSeenAt"`
}

// CenterMessageReceipt mirrors GET /v1/messages/receipts?groupId=...&seq=... item.
// Derived strictly from receiver devices' actual center_cursors rows (never sender self-report).
type CenterMessageReceipt struct {
	UserID      string `json:"userId"`
	DeviceID    string `json:"deviceId"`
	MemberEpoch int64  `json:"memberEpoch"`
	Delivered   bool   `json:"delivered"`
	Read        bool   `json:"read"`
}

// CenterInviteCreated mirrors clusterserver POST /v1/invites.
type CenterInviteCreated struct {
	OK        bool   `json:"ok"`
	InviteID  string `json:"inviteId"`
	ExpiresAt string `json:"expiresAt"`
}

// CenterInviteAccepted mirrors clusterserver POST /v1/invites/accept.
type CenterInviteAccepted struct {
	OK             bool   `json:"ok"`
	GroupID        string `json:"groupId"`
	Status         string `json:"status"`
	VisibleFromSeq int64  `json:"visibleFromSeq"`
}

// CenterMessageSendResp mirrors clusterserver POST /v1/messages.
type CenterMessageSendResp struct {
	OK        bool   `json:"ok"`
	Seq       int64  `json:"seq"`
	Duplicate bool   `json:"duplicate"`
	State     string `json:"state"` // center_received
}

// CenterMessage mirrors clusterserver POST /v1/messages/catchup item.
type CenterMessage struct {
	Seq          int64  `json:"seq"`
	ClientMsgID  string `json:"clientMsgId"`
	SenderUser   string `json:"senderUser"`
	SenderDevice string `json:"senderDevice"`
	MemberEpoch  int64  `json:"memberEpoch"`
	Body         string `json:"body,omitempty"`
	Revoked      bool   `json:"revoked"`
	CreatedAt    string `json:"createdAt"`
}

// CenterSummaryLeaseReq mirrors clusterserver POST /v1/summary-leases/acquire.
type CenterSummaryLeaseReq struct {
	ProjectID    string `json:"projectId"`
	GroupID      string `json:"groupId"`
	TopicID      string `json:"topicId"`
	RootEventID  string `json:"rootEventId"`
	BotID        string `json:"botId"`
	SourceRef    string `json:"sourceRef,omitempty"`
	LeaseSeconds int    `json:"leaseSeconds,omitempty"`
}

// CenterSummaryLeaseResp mirrors clusterserver POST /v1/summary-leases/acquire response.
type CenterSummaryLeaseResp struct {
	OK            bool   `json:"ok"`
	OwnerUserID   string `json:"ownerUserId"`
	OwnerDeviceID string `json:"ownerDeviceId"`
	OwnerBotID    string `json:"ownerBotId"`
	Status        string `json:"status"` // held
	ExpiresAt     string `json:"expiresAt"`
}

// CenterSummaryLeaseSettleReq mirrors clusterserver POST /v1/summary-leases/settle.
type CenterSummaryLeaseSettleReq struct {
	ProjectID   string `json:"projectId"`
	GroupID     string `json:"groupId"`
	TopicID     string `json:"topicId"`
	RootEventID string `json:"rootEventId"`
	BotID       string `json:"botId"`
	Outcome     string `json:"outcome"` // completed | unknown | released
}

// CenterSummaryLeaseSettleResp mirrors clusterserver POST /v1/summary-leases/settle response.
type CenterSummaryLeaseSettleResp struct {
	OK     bool   `json:"ok"`
	Status string `json:"status"`
}

// ValidateCenterEndpoint enforces https:// or loopback http:// (no userinfo/query/fragment).
func ValidateCenterEndpoint(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ErrCenterUntrustedURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", ErrCenterUntrustedURL
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && (scheme != "http" || !isLoopbackBaseURL(raw)) {
		return "", ErrCenterUntrustedURL
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// CenterClient is the P13 native HTTP client for Echo's standalone clusterserver
// (cmd/alma-center). It supports automatic multi-gateway failover (CEN05/CEN07),
// never sends browser cookies or X-Alma-Delivery-Token, refuses HTTP redirects,
// and respects LocalOnly mode with zero network requests (CEN01).
type CenterClient struct {
	mu           sync.Mutex
	endpoints    []string
	activeIdx    int
	localOnly    bool
	session      *CenterSession
	deviceProofs map[string]string // deviceId -> per-device enrollment proof (in-memory only)
	http         *http.Client
}

// NewCenterClient constructs a P13 center client from one or more trusted gateway URLs.
func NewCenterClient(endpoints []string, httpClient *http.Client) (*CenterClient, error) {
	clean := make([]string, 0, len(endpoints))
	seen := make(map[string]bool)
	for _, raw := range endpoints {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		norm, err := ValidateCenterEndpoint(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: %q", err, raw)
		}
		if !seen[norm] {
			seen[norm] = true
			clean = append(clean, norm)
		}
	}
	var hc *http.Client
	if httpClient != nil {
		cp := *httpClient
		cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		hc = &cp
	} else {
		hc = &http.Client{
			Timeout:       8 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return &CenterClient{
		endpoints: clean,
		http:      hc,
	}, nil
}

func (c *CenterClient) SetLocalOnly(v bool) {
	c.mu.Lock()
	c.localOnly = v
	if v {
		c.session = nil
	}
	c.mu.Unlock()
}

func (c *CenterClient) LocalOnly() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.localOnly
}

func (c *CenterClient) SetEndpoints(endpoints []string) error {
	clean := make([]string, 0, len(endpoints))
	seen := make(map[string]bool)
	for _, raw := range endpoints {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		norm, err := ValidateCenterEndpoint(raw)
		if err != nil {
			return fmt.Errorf("%w: %q", err, raw)
		}
		if !seen[norm] {
			seen[norm] = true
			clean = append(clean, norm)
		}
	}
	c.mu.Lock()
	c.endpoints = clean
	c.activeIdx = 0
	c.mu.Unlock()
	return nil
}

func (c *CenterClient) Endpoints() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.endpoints...)
}

func (c *CenterClient) ActiveEndpoint() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.endpoints) == 0 {
		return ""
	}
	return c.endpoints[c.activeIdx%len(c.endpoints)]
}

func (c *CenterClient) Session() (CenterSession, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == nil {
		return CenterSession{}, false
	}
	return *c.session, true
}

func (c *CenterClient) SetSession(s *CenterSession) {
	c.mu.Lock()
	if s == nil {
		c.session = nil
	} else {
		cp := *s
		c.session = &cp
	}
	c.mu.Unlock()
}

func (c *CenterClient) SignOut() {
	c.SetSession(nil)
}

// doJSON executes one request across configured center gateways with automatic
// failover ONLY on transport errors or HTTP 5xx (shared store / gateway outage).
// 4xx authorization/conflict responses are authoritative and NEVER retried blindly.
func (c *CenterClient) doJSON(ctx context.Context, method, path string, needAuth bool, body, out any) error {
	c.mu.Lock()
	if c.localOnly {
		c.mu.Unlock()
		return ErrCenterLocalOnly
	}
	eps := append([]string(nil), c.endpoints...)
	startIdx := c.activeIdx
	var tok string
	if c.session != nil {
		tok = c.session.SessionTok
	}
	c.mu.Unlock()

	if len(eps) == 0 {
		return ErrCenterNoEndpoints
	}
	if needAuth && strings.TrimSpace(tok) == "" {
		return ErrCenterNoSession
	}
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}

	var lastFailoverErr error
	for offset := 0; offset < len(eps); offset++ {
		idx := (startIdx + offset) % len(eps)
		base := eps[idx]
		var rd io.Reader
		if payload != nil {
			rd = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
		if err != nil {
			return err
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if needAuth {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			lastFailoverErr = err
			continue // Gateway unreachable -> try next gateway (CEN05/CEN07)
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if rerr != nil {
			lastFailoverErr = rerr
			continue
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return &Error{Status: resp.StatusCode, Message: "redirect rejected on center gateway"}
		}
		if resp.StatusCode >= 500 {
			lastFailoverErr = &Error{Status: resp.StatusCode, Message: extractCenterErr(raw, resp.Status)}
			continue // Gateway / shared store 5xx -> failover to next gateway!
		}
		// Successful or authoritative 4xx -> pin active gateway index.
		c.mu.Lock()
		if idx < len(c.endpoints) && c.endpoints[idx] == base {
			c.activeIdx = idx
		}
		c.mu.Unlock()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return &Error{Status: resp.StatusCode, Message: extractCenterErr(raw, resp.Status)}
		}
		if out != nil && len(bytes.TrimSpace(raw)) > 0 {
			return json.Unmarshal(raw, out)
		}
		return nil
	}
	if lastFailoverErr != nil {
		return fmt.Errorf("%w: %v", ErrCenterUnavailable, lastFailoverErr)
	}
	return ErrCenterUnavailable
}

func extractCenterErr(raw []byte, fallback string) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && strings.TrimSpace(e.Error) != "" {
		return strings.TrimSpace(e.Error)
	}
	if s := strings.TrimSpace(string(raw)); s != "" {
		return s
	}
	return fallback
}

func (c *CenterClient) Health(ctx context.Context) (CenterHealthResp, error) {
	var out CenterHealthResp
	err := c.doJSON(ctx, http.MethodGet, "/health", false, nil, &out)
	return out, err
}

// SetDeviceProof installs a per-device enrollment proof required by clusterserver
// when re-exchanging a previously registered deviceId.
func (c *CenterClient) SetDeviceProof(deviceID, proof string) {
	dev := strings.TrimSpace(deviceID)
	pf := strings.TrimSpace(proof)
	if dev == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.deviceProofs == nil {
		c.deviceProofs = make(map[string]string)
	}
	if pf == "" {
		delete(c.deviceProofs, dev)
	} else {
		c.deviceProofs[dev] = pf
	}
}

// DeviceProof returns any cached in-memory enrollment proof for deviceID.
func (c *CenterClient) DeviceProof(deviceID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.deviceProofs == nil {
		return ""
	}
	return c.deviceProofs[strings.TrimSpace(deviceID)]
}

// AuthExchange exchanges a verified CollabPanel token for a center device session.
// Sends any bound deviceProof for already-registered devices and retains the one-time
// issued deviceProof returned on initial enrollment.
func (c *CenterClient) AuthExchange(ctx context.Context, panelToken, deviceID string, ttlSeconds int) (CenterSession, error) {
	dev := strings.TrimSpace(deviceID)
	body := map[string]any{
		"panelToken": strings.TrimSpace(panelToken),
		"deviceId":   dev,
		"ttlSeconds": ttlSeconds,
	}
	if proof := c.DeviceProof(dev); proof != "" {
		body["deviceProof"] = proof
	}
	var out CenterSession
	err := c.doJSON(ctx, http.MethodPost, "/v1/auth/exchange", false, body, &out)
	if err != nil {
		return CenterSession{}, err
	}
	if strings.TrimSpace(out.DeviceProof) != "" {
		c.SetDeviceProof(dev, out.DeviceProof)
	}
	c.SetSession(&out)
	return out, nil
}

func (c *CenterClient) ListDevices(ctx context.Context) ([]CenterDevice, error) {
	var out struct {
		OK      bool           `json:"ok"`
		Devices []CenterDevice `json:"devices"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/v1/devices", true, nil, &out)
	return out.Devices, err
}

// SetDiscoverability opts this device in or out of group-scoped member discovery
// (POST /v1/devices/discoverability).
func (c *CenterClient) SetDiscoverability(ctx context.Context, discoverable bool) (bool, error) {
	var out struct {
		OK           bool `json:"ok"`
		Discoverable bool `json:"discoverable"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/devices/discoverability", true, map[string]any{
		"discoverable": discoverable,
	}, &out)
	return out.Discoverable, err
}

// DiscoverGroupDevices queries opted-in (discoverable=1) devices belonging to active
// members of groupID (GET /v1/devices/discover?groupId=...). Never dumps a global directory.
func (c *CenterClient) DiscoverGroupDevices(ctx context.Context, groupID string) ([]CenterDiscoverableDevice, error) {
	gid := strings.TrimSpace(groupID)
	if gid == "" {
		return nil, errors.New("cluster center: groupId is required for scoped device discovery")
	}
	var out struct {
		OK      bool                       `json:"ok"`
		GroupID string                     `json:"groupId"`
		Devices []CenterDiscoverableDevice `json:"devices"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/v1/devices/discover?groupId="+url.QueryEscape(gid), true, nil, &out)
	return out.Devices, err
}

// MessageReceipts queries real receiver-side delivery/read receipts for a message
// (GET /v1/messages/receipts?groupId=...&seq=...). Excludes caller's own cursor.
func (c *CenterClient) MessageReceipts(ctx context.Context, groupID string, seq int64) ([]CenterMessageReceipt, error) {
	gid := strings.TrimSpace(groupID)
	if gid == "" || seq <= 0 {
		return nil, errors.New("cluster center: groupId and positive seq are required")
	}
	var out struct {
		OK       bool                   `json:"ok"`
		GroupID  string                 `json:"groupId"`
		Seq      int64                  `json:"seq"`
		Receipts []CenterMessageReceipt `json:"receipts"`
	}
	path := fmt.Sprintf("/v1/messages/receipts?groupId=%s&seq=%d", url.QueryEscape(gid), seq)
	err := c.doJSON(ctx, http.MethodGet, path, true, nil, &out)
	return out.Receipts, err
}

func (c *CenterClient) Heartbeat(ctx context.Context) (CenterHeartbeatResp, error) {
	var out CenterHeartbeatResp
	err := c.doJSON(ctx, http.MethodPost, "/v1/devices/heartbeat", true, map[string]any{}, &out)
	return out, err
}

func (c *CenterClient) RevokeDevice(ctx context.Context, targetDeviceID string) (string, error) {
	var out struct {
		OK              bool   `json:"ok"`
		RevokedDeviceID string `json:"revokedDeviceId"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/devices/revoke", true, map[string]any{
		"targetDeviceId": strings.TrimSpace(targetDeviceID),
	}, &out)
	if err == nil {
		if sess, ok := c.Session(); ok && (targetDeviceID == "" || targetDeviceID == sess.DeviceID) {
			c.SignOut()
		}
	}
	return out.RevokedDeviceID, err
}

func (c *CenterClient) CreateInvite(ctx context.Context, groupID, inviteeUserID, inviteeDeviceID string, ttlSeconds int) (CenterInviteCreated, error) {
	var out CenterInviteCreated
	err := c.doJSON(ctx, http.MethodPost, "/v1/invites", true, map[string]any{
		"groupId":         strings.TrimSpace(groupID),
		"inviteeUserId":   strings.TrimSpace(inviteeUserID),
		"inviteeDeviceId": strings.TrimSpace(inviteeDeviceID),
		"ttlSeconds":      ttlSeconds,
	}, &out)
	return out, err
}

func (c *CenterClient) AcceptInvite(ctx context.Context, inviteID string) (CenterInviteAccepted, error) {
	var out CenterInviteAccepted
	err := c.doJSON(ctx, http.MethodPost, "/v1/invites/accept", true, map[string]any{
		"inviteId": strings.TrimSpace(inviteID),
	}, &out)
	return out, err
}

func (c *CenterClient) RejectInvite(ctx context.Context, inviteID string) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/invites/reject", true, map[string]any{
		"inviteId": strings.TrimSpace(inviteID),
	}, nil)
}

func (c *CenterClient) RevokeInvite(ctx context.Context, inviteID string) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/invites/revoke", true, map[string]any{
		"inviteId": strings.TrimSpace(inviteID),
	}, nil)
}

func (c *CenterClient) RemoveMember(ctx context.Context, groupID, userID string) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/members/remove", true, map[string]any{
		"groupId": strings.TrimSpace(groupID),
		"userId":  strings.TrimSpace(userID),
	}, nil)
}

func (c *CenterClient) SendMessage(ctx context.Context, groupID, clientMsgID, body string) (CenterMessageSendResp, error) {
	var out CenterMessageSendResp
	err := c.doJSON(ctx, http.MethodPost, "/v1/messages", true, map[string]any{
		"groupId":     strings.TrimSpace(groupID),
		"clientMsgId": strings.TrimSpace(clientMsgID),
		"body":        body,
	}, &out)
	return out, err
}

// CenterCatchUpPage holds one paginated batch returned by POST /v1/messages/catchup.
type CenterCatchUpPage struct {
	OK           bool            `json:"ok"`
	Messages     []CenterMessage `json:"messages"`
	HasMore      bool            `json:"hasMore"`
	NextAfterSeq int64           `json:"nextAfterSeq"`
}

func (c *CenterClient) CatchUpPage(ctx context.Context, groupID string, afterSeq int64, limit int) (CenterCatchUpPage, error) {
	var out CenterCatchUpPage
	err := c.doJSON(ctx, http.MethodPost, "/v1/messages/catchup", true, map[string]any{
		"groupId":  strings.TrimSpace(groupID),
		"afterSeq": afterSeq,
		"limit":    limit,
	}, &out)
	return out, err
}

func (c *CenterClient) CatchUp(ctx context.Context, groupID string, afterSeq int64, limit int) ([]CenterMessage, error) {
	page, err := c.CatchUpPage(ctx, groupID, afterSeq, limit)
	return page.Messages, err
}

func (c *CenterClient) AckMessage(ctx context.Context, groupID string, deliveredSeq, readSeq int64) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/messages/ack", true, map[string]any{
		"groupId":      strings.TrimSpace(groupID),
		"deliveredSeq": deliveredSeq,
		"readSeq":      readSeq,
	}, nil)
}

func (c *CenterClient) RevokeMessage(ctx context.Context, groupID string, seq int64) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/messages/revoke", true, map[string]any{
		"groupId": strings.TrimSpace(groupID),
		"seq":     seq,
	}, nil)
}

func (c *CenterClient) AcquireSummaryLease(ctx context.Context, req CenterSummaryLeaseReq) (CenterSummaryLeaseResp, error) {
	var out CenterSummaryLeaseResp
	err := c.doJSON(ctx, http.MethodPost, "/v1/summary-leases/acquire", true, req, &out)
	return out, err
}

func (c *CenterClient) SettleSummaryLease(ctx context.Context, req CenterSummaryLeaseSettleReq) (CenterSummaryLeaseSettleResp, error) {
	var out CenterSummaryLeaseSettleResp
	err := c.doJSON(ctx, http.MethodPost, "/v1/summary-leases/settle", true, req, &out)
	return out, err
}

package delivery

import (
	"errors"
	"slices"
	"sort"
	"strings"
	"time"
)

// ============================================================================
// P13: Unified Identity, Device Discovery, Invites & Center-Hosted Groups
// ============================================================================

// DeviceKind distinguishes mobile/approval devices from execution-capable devices.
type DeviceKind string

const (
	DeviceDesktopExecutor DeviceKind = "desktop_executor"
	DeviceMobileClient    DeviceKind = "mobile_client"
)

// GiteaBinding records a verified binding between a CollabPanel identity and a
// self-hosted Gitea account. Conflict checks ALWAYS use immutable (Instance, UserID),
// never auto-merging by username (CL01 / CEN02).
type GiteaBinding struct {
	InstanceURL string `json:"instanceUrl"`
	UserID      string `json:"userId"`
	Username    string `json:"username"`
	Verified    bool   `json:"verified"`
	BoundAt     string `json:"boundAt"`
}

// RegisteredDevice separates immutable DeviceID from ephemeral per-session RoutingID (ARC 3.1).
type RegisteredDevice struct {
	DeviceID           string     `json:"deviceId"`
	RoutingID          string     `json:"routingId"`
	GatewayID          string     `json:"gatewayId"`
	AccountID          string     `json:"accountId"`
	DisplayName        string     `json:"displayName"`
	Kind               DeviceKind `json:"kind"`
	SessionGeneration  int64      `json:"sessionGeneration"`
	LastHeartbeatAt    time.Time  `json:"lastHeartbeatAt"`
	ExpiresAt          time.Time  `json:"expiresAt"` // 15s heartbeat / 45s expiry baseline
	Discoverable       bool       `json:"discoverable"`
	AllowedOrgs        []string   `json:"allowedOrgs,omitempty"`
	AllowedProjects    []string   `json:"allowedProjects,omitempty"`
	Revoked            bool       `json:"revoked"`
	AvatarUnavailable  string     `json:"avatarUnavailable,omitempty"` // private to owner: missing_grant | budget_exhausted | service_error | wake_disabled
	BusySummary        string     `json:"busySummary,omitempty"`
}

// MemberPresenceSummary encodes the CL02 presence matrix cleanly for UI rendering.
type MemberPresenceSummary struct {
	AccountID       string   `json:"accountId"`
	StatusCode      string   `json:"statusCode"` // online | phone_online_exec_offline | device_online_avatar_unavailable | busy_or_takeover | center_disconnected | offline
	DisplayText     string   `json:"displayText"`
	LastSyncAt      string   `json:"lastSyncAt,omitempty"`
	OnlineDeviceIDs []string `json:"onlineDeviceIds,omitempty"`
}

// AccountIdentityState models CL01 local-only vs signed-in CollabPanel identity.
type AccountIdentityState struct {
	LocalOnly         bool                        `json:"localOnly"`
	PanelInstance     string                      `json:"panelInstance,omitempty"`
	AccountID         string                      `json:"accountId,omitempty"`
	Username          string                      `json:"username,omitempty"`
	Gitea             *GiteaBinding               `json:"gitea,omitempty"`
	Devices           map[string]RegisteredDevice `json:"devices,omitempty"`
	CenterConnected   bool                        `json:"centerConnected"`
	LastCenterSyncAt  time.Time                   `json:"lastCenterSyncAt"`
	LocalHistoryCount int                         `json:"localHistoryCount"`
	UploadedCount     int                         `json:"uploadedCount"` // must remain 0 in local-only mode (CEN01)
}

var (
	ErrGiteaBindingConflict = errors.New("p13: Gitea account binding conflict (immutable ID mismatch)")
	ErrUnverifiedBinding    = errors.New("p13: Gitea binding is not verified")
	ErrInviteInvalid        = errors.New("p13: invite expired, revoked, rejected, or unauthorized")
	ErrStaleHeartbeat       = errors.New("p13: stale device heartbeat from old gateway or session")
	ErrStaleMemberEpoch     = errors.New("p13: member epoch revoked or superseded")
)

// NewLocalOnlyIdentity initializes a pure local Alma session with zero registration or upload (CEN01).
func NewLocalOnlyIdentity(localHistoryCount int) *AccountIdentityState {
	return &AccountIdentityState{
		LocalOnly:         true,
		Devices:           make(map[string]RegisteredDevice),
		LocalHistoryCount: localHistoryCount,
	}
}

// SignIn attaches a CollabPanel identity without uploading local personal history.
func (s *AccountIdentityState) SignIn(panelInstance, accountID, username string) error {
	if strings.TrimSpace(panelInstance) == "" || strings.TrimSpace(accountID) == "" {
		return errors.New("p13: panelInstance and accountId are required")
	}
	s.LocalOnly = false
	s.PanelInstance = strings.TrimSpace(panelInstance)
	s.AccountID = strings.TrimSpace(accountID)
	s.Username = strings.TrimSpace(username)
	if s.Devices == nil {
		s.Devices = make(map[string]RegisteredDevice)
	}
	return nil
}

// SignOut returns to local-only mode while preserving local personal history (CEN01).
func (s *AccountIdentityState) SignOut() {
	s.LocalOnly = true
	s.PanelInstance = ""
	s.AccountID = ""
	s.Username = ""
	s.Gitea = nil
	s.Devices = make(map[string]RegisteredDevice)
	s.CenterConnected = false
}

// BindGitea verifies and binds a Gitea account by immutable (InstanceURL, UserID).
// Rejects conflicts with an existing binding instead of merging by username (CEN02).
func (s *AccountIdentityState) BindGitea(b GiteaBinding) error {
	if s.LocalOnly || s.AccountID == "" {
		return errors.New("p13: must sign in to CollabPanel first")
	}
	if !b.Verified || strings.TrimSpace(b.InstanceURL) == "" || strings.TrimSpace(b.UserID) == "" {
		return ErrUnverifiedBinding
	}
	if s.Gitea != nil && (s.Gitea.InstanceURL != b.InstanceURL || s.Gitea.UserID != b.UserID) {
		return ErrGiteaBindingConflict
	}
	cp := b
	if cp.BoundAt == "" {
		cp.BoundAt = time.Now().UTC().Format(time.RFC3339)
	}
	s.Gitea = &cp
	return nil
}

// UnbindGitea clears the Gitea binding while keeping local data and non-code group access.
func (s *AccountIdentityState) UnbindGitea() {
	s.Gitea = nil
}

// HeartbeatDevice updates a device's online lease using monotonic session generation,
// rejecting delayed heartbeats from old gateways or revoked devices (CEN04).
func (s *AccountIdentityState) HeartbeatDevice(dev RegisteredDevice, now time.Time) error {
	if s.LocalOnly || dev.AccountID != s.AccountID {
		return errors.New("p13: account mismatch")
	}
	if s.Devices == nil {
		s.Devices = make(map[string]RegisteredDevice)
	}
	if existing, ok := s.Devices[dev.DeviceID]; ok {
		if existing.Revoked {
			return ErrStaleHeartbeat
		}
		if dev.SessionGeneration < existing.SessionGeneration {
			return ErrStaleHeartbeat
		}
		if dev.SessionGeneration == existing.SessionGeneration && dev.LastHeartbeatAt.Before(existing.LastHeartbeatAt) {
			return ErrStaleHeartbeat
		}
	}
	if dev.ExpiresAt.IsZero() {
		dev.ExpiresAt = now.Add(45 * time.Second)
	}
	s.Devices[dev.DeviceID] = dev
	s.CenterConnected = true
	s.LastCenterSyncAt = now
	return nil
}

// RevokeDevice revokes a single device without affecting other approved devices (CEN02).
func (s *AccountIdentityState) RevokeDevice(deviceID string) bool {
	dev, ok := s.Devices[deviceID]
	if !ok {
		return false
	}
	dev.Revoked = true
	dev.ExpiresAt = time.Time{}
	s.Devices[deviceID] = dev
	return true
}

// PresenceSummary computes the CL02 member/device status without exposing private quota/usage to rooms.
func (s *AccountIdentityState) PresenceSummary(now time.Time, includeOwnerPrivate bool) MemberPresenceSummary {
	if !s.CenterConnected {
		lastSync := ""
		if !s.LastCenterSyncAt.IsZero() {
			lastSync = s.LastCenterSyncAt.UTC().Format(time.RFC3339)
		}
		return MemberPresenceSummary{
			AccountID:   s.AccountID,
			StatusCode:  "center_disconnected",
			DisplayText: "中心连接中断（状态未知）",
			LastSyncAt:  lastSync,
		}
	}
	var onlineIDs []string
	hasPhone := false
	hasExec := false
	var unavailReason, busySummary string
	for _, d := range s.Devices {
		if d.Revoked || !d.ExpiresAt.After(now) {
			continue
		}
		onlineIDs = append(onlineIDs, d.DeviceID)
		if d.Kind == DeviceMobileClient {
			hasPhone = true
		} else {
			hasExec = true
			if d.AvatarUnavailable != "" && unavailReason == "" {
				unavailReason = d.AvatarUnavailable
			}
			if d.BusySummary != "" && busySummary == "" {
				busySummary = d.BusySummary
			}
		}
	}
	sort.Strings(onlineIDs)
	if len(onlineIDs) == 0 {
		return MemberPresenceSummary{AccountID: s.AccountID, StatusCode: "offline", DisplayText: "离线"}
	}
	if hasPhone && !hasExec {
		return MemberPresenceSummary{
			AccountID:       s.AccountID,
			StatusCode:      "phone_online_exec_offline",
			DisplayText:     "手机在线，执行设备离线",
			OnlineDeviceIDs: onlineIDs,
		}
	}
	if hasExec && unavailReason != "" {
		txt := "设备在线，分身不可用"
		if includeOwnerPrivate {
			txt += "（" + unavailReason + "）"
		}
		return MemberPresenceSummary{
			AccountID:       s.AccountID,
			StatusCode:      "device_online_avatar_unavailable",
			DisplayText:     txt,
			OnlineDeviceIDs: onlineIDs,
		}
	}
	if hasExec && busySummary != "" {
		return MemberPresenceSummary{
			AccountID:       s.AccountID,
			StatusCode:      "busy_or_takeover",
			DisplayText:     "忙碌或等待接管",
			OnlineDeviceIDs: onlineIDs,
		}
	}
	return MemberPresenceSummary{
		AccountID:       s.AccountID,
		StatusCode:      "online",
		DisplayText:     "在线",
		OnlineDeviceIDs: onlineIDs,
	}
}

// DiscoverDevices returns only opted-in, non-revoked devices authorized within orgID or projectID (CEN03).
func DiscoverDevices(all []RegisteredDevice, orgID, projectID string, now time.Time) []RegisteredDevice {
	var out []RegisteredDevice
	for _, d := range all {
		if d.Revoked || !d.Discoverable || !d.ExpiresAt.After(now) {
			continue
		}
		if (orgID != "" && slices.Contains(d.AllowedOrgs, orgID)) ||
			(projectID != "" && slices.Contains(d.AllowedProjects, projectID)) {
			// Strip private unavailability reasons from directory view.
			pub := d
			pub.AvatarUnavailable = ""
			out = append(out, pub)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DeviceID < out[j].DeviceID })
	return out
}

// DeviceInvite models a targeted device invitation into a center-hosted group (CL02 / CEN03).
type DeviceInvite struct {
	InviteID            string    `json:"inviteId"`
	RoomID              string    `json:"roomId"`
	InviterAccountID    string    `json:"inviterAccountId"`
	TargetAccountID     string    `json:"targetAccountId"`
	TargetDeviceID      string    `json:"targetDeviceId"`
	VisibleHistoryStart int64     `json:"visibleHistoryStart"`
	ExpiresAt           time.Time `json:"expiresAt"`
	Status              string    `json:"status"` // pending | accepted | rejected | revoked | expired
	MemberEpoch         int64     `json:"memberEpoch"`
	IncludeBot          bool      `json:"includeBot"` // MUST stay false by default; joining never auto-attaches a Bot
}

// RoomMemberGrant tracks one approved device membership in a center-hosted group.
type RoomMemberGrant struct {
	RoomID              string `json:"roomId"`
	AccountID           string `json:"accountId"`
	DeviceID            string `json:"deviceId"`
	Role                string `json:"role"`
	MemberEpoch         int64  `json:"memberEpoch"`
	VisibleHistoryStart int64  `json:"visibleHistoryStart"`
	Active              bool   `json:"active"`
}

// CenterMessage is an immutable sequenced group message with clientMessageId dedup (CL03 / CEN05).
type CenterMessage struct {
	Seq             int64             `json:"seq"`
	RoomID          string            `json:"roomId"`
	SenderAccountID string            `json:"senderAccountId"`
	SenderDeviceID  string            `json:"senderDeviceId"`
	ClientMessageID string            `json:"clientMessageId"`
	Text            string            `json:"text"`
	Recalled        bool              `json:"recalled"`
	CreatedAt       string            `json:"createdAt"`
	DeliveryState   map[string]string `json:"deliveryState,omitempty"` // deviceId -> center_received | device_delivered
}

// CenterGroupStore simulates/tracks the center-hosted group state independently of
// the organizer's device (CEN03, CEN05, CEN06, CEN07).
type CenterGroupStore struct {
	RoomID        string                     `json:"roomId"`
	ProjectID     string                     `json:"projectId,omitempty"`
	NextSeq       int64                      `json:"nextSeq"`
	NextEpoch     int64                      `json:"nextEpoch"`
	RetentionMin  int64                      `json:"retentionMin"`
	Invites       map[string]DeviceInvite    `json:"invites"`
	Members       map[string]RoomMemberGrant `json:"members"` // key: accountId + "\x00" + deviceId
	Messages      []CenterMessage            `json:"messages"`
	DedupIndex    map[string]int64           `json:"dedupIndex"`    // senderDeviceId + "\x00" + clientMessageId -> seq
	MemberReadSeq map[string]int64           `json:"memberReadSeq"` // accountId -> monotonic read cursor
}

// NewCenterGroupStore creates a center-hosted group independent of any single device.
func NewCenterGroupStore(roomID, projectID string) *CenterGroupStore {
	return &CenterGroupStore{
		RoomID:        roomID,
		ProjectID:     projectID,
		NextSeq:       1,
		NextEpoch:     1,
		Invites:       make(map[string]DeviceInvite),
		Members:       make(map[string]RoomMemberGrant),
		DedupIndex:    make(map[string]int64),
		MemberReadSeq: make(map[string]int64),
	}
}

func memberKey(accountID, deviceID string) string { return accountID + "\x00" + deviceID }

// CreateInvite creates a targeted device invite. IncludeBot is forced false on join.
func (g *CenterGroupStore) CreateInvite(inv DeviceInvite) error {
	if inv.InviteID == "" || inv.TargetAccountID == "" || inv.TargetDeviceID == "" {
		return ErrInviteInvalid
	}
	inv.RoomID = g.RoomID
	inv.Status = "pending"
	inv.IncludeBot = false
	g.Invites[inv.InviteID] = inv
	return nil
}

// AcceptInvite validates target account+device, expiry, and creates membership once (idempotent, CEN03).
func (g *CenterGroupStore) AcceptInvite(inviteID, accountID, deviceID string, now time.Time) (RoomMemberGrant, error) {
	inv, ok := g.Invites[inviteID]
	if !ok || inv.TargetAccountID != accountID || inv.TargetDeviceID != deviceID {
		return RoomMemberGrant{}, ErrInviteInvalid
	}
	if inv.Status == "accepted" {
		if m, exists := g.Members[memberKey(accountID, deviceID)]; exists && m.Active {
			return m, nil // Idempotent repeated accept returns the same membership once.
		}
		return RoomMemberGrant{}, ErrInviteInvalid
	}
	if inv.Status != "pending" || !inv.ExpiresAt.After(now) {
		if inv.Status == "pending" && !inv.ExpiresAt.After(now) {
			inv.Status = "expired"
			g.Invites[inviteID] = inv
		}
		return RoomMemberGrant{}, ErrInviteInvalid
	}
	epoch := g.NextEpoch
	g.NextEpoch++
	inv.Status = "accepted"
	inv.MemberEpoch = epoch
	g.Invites[inviteID] = inv
	m := RoomMemberGrant{
		RoomID:              g.RoomID,
		AccountID:           accountID,
		DeviceID:            deviceID,
		Role:                "member",
		MemberEpoch:         epoch,
		VisibleHistoryStart: inv.VisibleHistoryStart,
		Active:              true,
	}
	g.Members[memberKey(accountID, deviceID)] = m
	return m, nil
}

// RejectInvite declines a pending invite.
func (g *CenterGroupStore) RejectInvite(inviteID, accountID, deviceID string) error {
	inv, ok := g.Invites[inviteID]
	if !ok || inv.TargetAccountID != accountID || inv.TargetDeviceID != deviceID || inv.Status != "pending" {
		return ErrInviteInvalid
	}
	inv.Status = "rejected"
	g.Invites[inviteID] = inv
	return nil
}

// RevokeInvite cancels a pending invite.
func (g *CenterGroupStore) RevokeInvite(inviteID string) error {
	inv, ok := g.Invites[inviteID]
	if !ok || inv.Status != "pending" {
		return ErrInviteInvalid
	}
	inv.Status = "revoked"
	g.Invites[inviteID] = inv
	return nil
}

// RemoveMember revokes a device's access; re-joining later will allocate a brand-new MemberEpoch (CEN06).
func (g *CenterGroupStore) RemoveMember(accountID, deviceID string) {
	key := memberKey(accountID, deviceID)
	if m, ok := g.Members[key]; ok {
		m.Active = false
		g.Members[key] = m
	}
}

// PostMessage persists a message with monotonic Seq and (senderDeviceId, clientMessageId) dedup (CEN05).
func (g *CenterGroupStore) PostMessage(accountID, deviceID string, memberEpoch int64, clientMsgID, text string, now time.Time) (CenterMessage, error) {
	m, ok := g.Members[memberKey(accountID, deviceID)]
	if !ok || !m.Active || m.MemberEpoch != memberEpoch {
		return CenterMessage{}, ErrStaleMemberEpoch
	}
	dKey := deviceID + "\x00" + clientMsgID
	if existingSeq, dup := g.DedupIndex[dKey]; dup {
		for _, msg := range g.Messages {
			if msg.Seq == existingSeq {
				return msg, nil
			}
		}
	}
	seq := g.NextSeq
	g.NextSeq++
	msg := CenterMessage{
		Seq:             seq,
		RoomID:          g.RoomID,
		SenderAccountID: accountID,
		SenderDeviceID:  deviceID,
		ClientMessageID: clientMsgID,
		Text:            text,
		CreatedAt:       now.UTC().Format(time.RFC3339),
		DeliveryState:   map[string]string{deviceID: "center_received"},
	}
	g.Messages = append(g.Messages, msg)
	g.DedupIndex[dKey] = seq
	return msg, nil
}

// RecallMessage marks a message recalled so offline catch-up omits its body (CEN06).
func (g *CenterGroupStore) RecallMessage(seq int64, actorAccountID string) bool {
	for i := range g.Messages {
		if g.Messages[i].Seq == seq && g.Messages[i].SenderAccountID == actorAccountID {
			g.Messages[i].Recalled = true
			g.Messages[i].Text = ""
			return true
		}
	}
	return false
}

// CatchUp returns authorized messages strictly after afterSeq and >= member's VisibleHistoryStart,
// omitting recalled message bodies and flagging retention truncation (CEN06).
func (g *CenterGroupStore) CatchUp(accountID, deviceID string, memberEpoch, afterSeq int64) (msgs []CenterMessage, retentionTruncated bool, err error) {
	m, ok := g.Members[memberKey(accountID, deviceID)]
	if !ok || !m.Active || m.MemberEpoch != memberEpoch {
		return nil, false, ErrStaleMemberEpoch
	}
	if g.RetentionMin > 0 && afterSeq > 0 && afterSeq < g.RetentionMin {
		retentionTruncated = true
	}
	for i := range g.Messages {
		msg := g.Messages[i]
		if msg.Seq <= afterSeq || msg.Seq < m.VisibleHistoryStart {
			continue
		}
		if msg.Recalled {
			continue
		}
		if msg.DeliveryState == nil {
			msg.DeliveryState = make(map[string]string)
		}
		msg.DeliveryState[deviceID] = "device_delivered"
		g.Messages[i] = msg
		msgs = append(msgs, msg)
	}
	return msgs, retentionTruncated, nil
}

// AdvanceReadCursor advances member's monotonic read cursor (kept separate from device delivery receipts, CEN05).
func (g *CenterGroupStore) AdvanceReadCursor(accountID string, seq int64) int64 {
	if seq > g.MemberReadSeq[accountID] {
		g.MemberReadSeq[accountID] = seq
	}
	return g.MemberReadSeq[accountID]
}

// ============================================================================
// P14: Project Avatar Room Governance, Wake/Cost, Draft Dispatch & Memory Flow
// ============================================================================

// RoomWakePolicy controls per-room bot wake behavior (GR02 / GRP02).
// Cross-bot auto-wake and proactive speak are OFF by default.
type RoomWakePolicy struct {
	RoomID                  string   `json:"roomId"`
	ProjectID               string   `json:"projectId,omitempty"`
	AllowPassiveOrganize    bool     `json:"allowPassiveOrganize"`
	AllowMention            bool     `json:"allowMention"`
	AllowBotRequest         bool     `json:"allowBotRequest"`         // default false
	AllowProactiveSpeak     bool     `json:"allowProactiveSpeak"`     // default false
	AllowTaskExecution      bool     `json:"allowTaskExecution"`      // requires independent execution grant!
	RequirePerBotConfirm    bool     `json:"requirePerBotConfirm"`    // default true
	WhitelistAccounts       []string `json:"whitelistAccounts,omitempty"`
	DailyBudgetMicros       int64    `json:"dailyBudgetMicros"`
	PerRequestLimitMicros   int64    `json:"perRequestLimitMicros"`
	RoomPaused              bool     `json:"roomPaused"`
	ProjectLinkConfirmed    bool     `json:"projectLinkConfirmed"` // ordinary room has zero project access until confirmed
}

// DefaultRoomWakePolicy returns the conservative P14 default wake policy.
func DefaultRoomWakePolicy(roomID string) RoomWakePolicy {
	return RoomWakePolicy{
		RoomID:               roomID,
		AllowMention:         true,
		AllowBotRequest:      false,
		AllowProactiveSpeak:  false,
		AllowTaskExecution:   false,
		RequirePerBotConfirm: true,
	}
}

// ProjectAvatarIdentity binds a user's main Bot into a specific project room
// without copying private chats, other rooms, private credentials, or tool permissions (GR01 / GRP01).
type ProjectAvatarIdentity struct {
	AccountID           string `json:"accountId"`
	MainBotID           string `json:"mainBotId"`
	MainBotSlug         string `json:"mainBotSlug"`
	ProjectID           string `json:"projectId"`
	RoomID              string `json:"roomId"`
	MemberEpoch         int64  `json:"memberEpoch"`
	RoleBrief           string `json:"roleBrief"`
	PrivateChatsCopied  bool   `json:"privateChatsCopied"`  // invariant: MUST remain false
	PrivateCredsCopied  bool   `json:"privateCredsCopied"`  // invariant: MUST remain false
	ToolPermsCopied     bool   `json:"toolPermsCopied"`     // invariant: MUST remain false
	HasExecutionGrant   bool   `json:"hasExecutionGrant"`   // independent of speaking permission!
}

// CrossBotRequest carries loop-prevention lineage (ARC 4.1 rule 2 / GRP02).
type CrossBotRequest struct {
	RootEventID   string   `json:"rootEventId"`
	ParentReqID   string   `json:"parentReqId"`
	RequesterID   string   `json:"requesterId"`
	TargetBotID   string   `json:"targetBotId"`
	Action        string   `json:"action"` // speak | ask_missing_field | request_file | summarize
	HopCount      int      `json:"hopCount"`
	Visited       []string `json:"visited"`
	Deadline      time.Time `json:"deadline"`
	IsBroadcast   bool     `json:"isBroadcast"`
	HumanApproved bool     `json:"humanApproved"`
}

// CrossBotGuard enforces max 2 hops, root-event dedup, no broadcast loops, and per-bot approval (GRP02).
type CrossBotGuard struct {
	MaxHops      int
	SeenRootActs map[string]bool // rootEventId + targetBot + action -> seen
	ReportedOver map[string]bool // rootEventId -> reported once
}

func NewCrossBotGuard() *CrossBotGuard {
	return &CrossBotGuard{
		MaxHops:      2,
		SeenRootActs: make(map[string]bool),
		ReportedOver: make(map[string]bool),
	}
}

// Evaluate decides whether a cross-bot or mention request is permitted.
// Speaking permission NEVER grants task execution permission (GRP02).
func (g *CrossBotGuard) Evaluate(pol RoomWakePolicy, req CrossBotRequest, now time.Time) (allowed bool, reportOnce bool, reason string) {
	if pol.RoomPaused {
		return false, false, "room_paused"
	}
	if req.IsBroadcast {
		return false, false, "auto_reply_broadcast_forbidden"
	}
	if !req.Deadline.IsZero() && now.After(req.Deadline) {
		return false, false, "deadline_exceeded"
	}
	if len(pol.WhitelistAccounts) > 0 && !slices.Contains(pol.WhitelistAccounts, req.RequesterID) {
		return false, false, "requester_not_whitelisted"
	}
	if req.ParentReqID != "" && !pol.AllowBotRequest {
		return false, false, "cross_bot_disabled"
	}
	if pol.RequirePerBotConfirm && !req.HumanApproved {
		return false, false, "per_bot_confirmation_required"
	}
	if req.HopCount > g.MaxHops || slices.Contains(req.Visited, req.TargetBotID) {
		first := !g.ReportedOver[req.RootEventID]
		g.ReportedOver[req.RootEventID] = true
		return false, first, "hop_limit_or_cycle"
	}
	dedupKey := req.RootEventID + "\x00" + req.TargetBotID + "\x00" + req.Action
	if g.SeenRootActs[dedupKey] {
		return false, false, "duplicate_root_event_action"
	}
	g.SeenRootActs[dedupKey] = true
	return true, false, ""
}

// BillingSourceKind classifies a member's local model funding path (GR02 / GRP03).
type BillingSourceKind string

const (
	BillingBYOK                   BillingSourceKind = "byok"
	BillingSupportedSubscription  BillingSourceKind = "supported_subscription"
	BillingUnsupportedSub         BillingSourceKind = "unsupported_subscription"
)

// BillingCheckInput validates model call cost & source before invocation (GRP03).
type BillingCheckInput struct {
	OwnerAccountID       string
	Source               BillingSourceKind
	ProviderSupported    bool
	EstimatedCostMicros  int64
	CostUnknown          bool
	HardCapMicros        int64
	DailyUsedMicros      int64
	PerRequestCapMicros  int64
	AllowFallbackSwitch  bool // invariant: silent switching MUST remain false
}

// CheckBillingCapability blocks unsupported subscriptions, unknown cost against hard cap,
// and exhausted limits without ever silently switching billing source (GRP03).
func CheckBillingCapability(in BillingCheckInput) (allowed bool, reason string) {
	if in.OwnerAccountID == "" {
		return false, "missing_billing_owner"
	}
	if in.Source == BillingUnsupportedSub || !in.ProviderSupported {
		return false, "unsupported_subscription_blocked"
	}
	if in.CostUnknown && (in.HardCapMicros > 0 || in.PerRequestCapMicros > 0) {
		return false, "unknown_cost_conflicts_with_hard_cap"
	}
	if in.PerRequestCapMicros > 0 && in.EstimatedCostMicros > in.PerRequestCapMicros {
		return false, "per_request_cap_exceeded"
	}
	if in.HardCapMicros > 0 && in.DailyUsedMicros+in.EstimatedCostMicros > in.HardCapMicros {
		return false, "daily_budget_exhausted"
	}
	return true, ""
}

// SharedSummaryTask coordinates single-owner public room summaries (ARC 3.2 & GRP04).
type SharedSummaryTask struct {
	Key            string    `json:"key"` // roomId + range + revision + kind
	OwnerAccountID string    `json:"ownerAccountId"`
	OwnerDeviceID  string    `json:"ownerDeviceId"`
	State          string    `json:"state"` // claimed | completed | billing_unknown
	LeaseUntil     time.Time `json:"leaseUntil"`
	SummaryText    string    `json:"summaryText,omitempty"`
}

// SharedSummaryCoordinator ensures only one consented paying avatar generates a public
// room summary for a given (room, range, revision, kind), and NEVER triggers a second
// paid run if the previous holder's billing outcome is unknown (GRP04).
type SharedSummaryCoordinator struct {
	Tasks map[string]SharedSummaryTask
}

func NewSharedSummaryCoordinator() *SharedSummaryCoordinator {
	return &SharedSummaryCoordinator{Tasks: make(map[string]SharedSummaryTask)}
}

// TryClaim attempts to claim exclusive ownership of a shared summary task.
func (c *SharedSummaryCoordinator) TryClaim(key, accountID, deviceID string, consentedToPay bool, now time.Time, lease time.Duration) (bool, string) {
	if !consentedToPay {
		return false, "member_not_consented_to_pay"
	}
	if existing, ok := c.Tasks[key]; ok {
		switch existing.State {
		case "completed":
			return false, "already_completed"
		case "billing_unknown":
			return false, "prior_billing_unknown_must_verify"
		case "claimed":
			if existing.LeaseUntil.After(now) {
				return false, "held_by_another_owner"
			}
		}
	}
	c.Tasks[key] = SharedSummaryTask{
		Key:            key,
		OwnerAccountID: accountID,
		OwnerDeviceID:  deviceID,
		State:          "claimed",
		LeaseUntil:     now.Add(lease),
	}
	return true, ""
}

// MarkBillingUnknown halts takeover/re-run until cost is verified (GRP04).
func (c *SharedSummaryCoordinator) MarkBillingUnknown(key string) {
	if t, ok := c.Tasks[key]; ok {
		t.State = "billing_unknown"
		c.Tasks[key] = t
	}
}

// Complete finishes a shared summary.
func (c *SharedSummaryCoordinator) Complete(key, text string) {
	if t, ok := c.Tasks[key]; ok {
		t.State = "completed"
		t.SummaryText = text
		c.Tasks[key] = t
	}
}

// RoomTaskDraft converts room discussion into a modifiable, versioned formal task draft (GR03 / GRP06).
type RoomTaskDraft struct {
	DraftID                string   `json:"draftId"`
	RoomID                 string   `json:"roomId"`
	ProjectID              string   `json:"projectId"`
	DraftVersion           int64    `json:"draftVersion"`
	ExpectedProjectVersion int64    `json:"expectedProjectVersion"`
	Title                  string   `json:"title"`
	AssigneeID             string   `json:"assigneeId"`
	Dependencies           []string `json:"dependencies,omitempty"`
	Deadline               string   `json:"deadline,omitempty"`
	AcceptanceCriteria     []string `json:"acceptanceCriteria,omitempty"`
	VisibleAttachments     []string `json:"visibleAttachments,omitempty"`
	SourceMessageRefs      []string `json:"sourceMessageRefs"`
	DispatchedTaskID       string   `json:"dispatchedTaskId,omitempty"`
	DispatchedNodeURL      string   `json:"dispatchedNodeUrl,omitempty"`
	DispatchedOperationID  string   `json:"dispatchedOperationId,omitempty"`
}

// DraftDispatchManager prevents stale draft writes and duplicate task creation (GRP06).
type DraftDispatchManager struct {
	Drafts       map[string]RoomTaskDraft
	OpToTaskID   map[string]string
	MappedTasks  map[string]bool // taskId -> mapped to formal project chain (no private bot run!)
}

func NewDraftDispatchManager() *DraftDispatchManager {
	return &DraftDispatchManager{
		Drafts:      make(map[string]RoomTaskDraft),
		OpToTaskID:  make(map[string]string),
		MappedTasks: make(map[string]bool),
	}
}

// SaveOrRevise creates or increments draftVersion, invalidating any older confirmation (GRP06).
func (m *DraftDispatchManager) SaveOrRevise(d RoomTaskDraft) RoomTaskDraft {
	if prev, ok := m.Drafts[d.DraftID]; ok {
		d.DraftVersion = prev.DraftVersion + 1
		d.DispatchedTaskID = prev.DispatchedTaskID
		d.DispatchedNodeURL = prev.DispatchedNodeURL
		d.DispatchedOperationID = prev.DispatchedOperationID
	} else if d.DraftVersion <= 0 {
		d.DraftVersion = 1
	}
	m.Drafts[d.DraftID] = d
	return d
}

// ConfirmAndDispatch validates expectedDraftVersion & idempotency key, creating the
// formal panel node at most once and marking it as project-chain-owned (GRP06).
func (m *DraftDispatchManager) ConfirmAndDispatch(draftID string, expectedDraftVersion int64, operationID string, authorized bool, createNodeFn func(RoomTaskDraft) (taskID, nodeURL string, err error)) (RoomTaskDraft, bool, error) {
	if !authorized {
		return RoomTaskDraft{}, false, errors.New("p14: caller lacks formal dispatch permission")
	}
	d, ok := m.Drafts[draftID]
	if !ok {
		return RoomTaskDraft{}, false, errors.New("p14: draft not found")
	}
	if d.DraftVersion != expectedDraftVersion {
		return d, false, errors.New("p14: draft version changed; stale confirmation rejected")
	}
	if d.DispatchedTaskID != "" {
		// Repeated confirmation of the same version returns the existing formal node without duplicating.
		return d, false, nil
	}
	if existingTask, seen := m.OpToTaskID[operationID]; seen {
		d.DispatchedTaskID = existingTask
		m.Drafts[draftID] = d
		return d, false, nil
	}
	taskID, nodeURL, err := createNodeFn(d)
	if err != nil {
		return d, false, err
	}
	d.DispatchedTaskID = taskID
	d.DispatchedNodeURL = nodeURL
	d.DispatchedOperationID = operationID
	m.Drafts[draftID] = d
	m.OpToTaskID[operationID] = taskID
	m.MappedTasks[taskID] = true
	return d, true, nil
}

// AllowPrivateBotForTask returns false whenever a task is formally mapped to the project chain (GRP06).
func (m *DraftDispatchManager) AllowPrivateBotForTask(taskID string) bool {
	return !m.MappedTasks[taskID]
}

// MemoryScopeKind defines the 3-tier GR04 information & memory retention scopes.
type MemoryScopeKind string

const (
	MemoryRoomShared            MemoryScopeKind = "room_shared"
	MemoryPersonalProjectAvatar MemoryScopeKind = "personal_project_avatar"
	MemoryPersonalLongTermCand  MemoryScopeKind = "personal_long_term_candidate"
)

// MemoryEntry tracks provenance, visibility, member epoch, derivations, and P8 dual approval (GR04 / GRP05 / GRP08).
type MemoryEntry struct {
	EntryID                 string          `json:"entryId"`
	ScopeKind               MemoryScopeKind `json:"scopeKind"`
	OwnerAccountID          string          `json:"ownerAccountId"`
	ProjectID               string          `json:"projectId,omitempty"`
	RoomIDs                 []string        `json:"roomIds,omitempty"` // all source rooms; cross-room requires access to ALL
	MemberEpoch             int64           `json:"memberEpoch"`
	SourceRefs              []string        `json:"sourceRefs"`
	SourceVersion           int64           `json:"sourceVersion"`
	DerivedIDs              []string        `json:"derivedIds,omitempty"` // derived summaries, vectors, todos, text skills
	Content                 string          `json:"content"`
	ContainsIdentifiers     bool            `json:"containsIdentifiers"`
	IndependentlyVerified   bool            `json:"independentlyVerified"` // P8 counter-example verification without project data
	ProjectApprovedVersion  int64           `json:"projectApprovedVersion"`
	PersonalApprovedVersion int64           `json:"personalApprovedVersion"`
	ApprovalVersion         int64           `json:"approvalVersion"`
	Revoked                 bool            `json:"revoked"`
	RevokeAuditReason       string          `json:"revokeAuditReason,omitempty"`
	UnconfirmedInference    bool            `json:"unconfirmedInference"` // clearly flagged; CANNOT drive execution!
}

// MemoryFlowRegistry enforces GR04 isolation, revocation cascade, and P8 dual-approval rules (GRP01/GRP05/GRP08).
type MemoryFlowRegistry struct {
	Entries              map[string]MemoryEntry
	RevokedSources       map[string]bool
	FormalDispatchedNote map[string]string // formally dispatched task IDs preserved on source recall
}

func NewMemoryFlowRegistry() *MemoryFlowRegistry {
	return &MemoryFlowRegistry{
		Entries:              make(map[string]MemoryEntry),
		RevokedSources:       make(map[string]bool),
		FormalDispatchedNote: make(map[string]string),
	}
}

// Put stores a memory entry; rejects re-inserting entries whose sources are already revoked (GRP05 old backup restore!).
func (r *MemoryFlowRegistry) Put(e MemoryEntry) error {
	for _, ref := range e.SourceRefs {
		if r.RevokedSources[ref] {
			e.Revoked = true
			e.RevokeAuditReason = "source_previously_revoked"
		}
	}
	r.Entries[e.EntryID] = e
	return nil
}

// CanRead verifies room/project/epoch visibility and revocation before retrieval or model send (GRP01/GRP05).
func (r *MemoryFlowRegistry) CanRead(entryID, requesterAccountID string, requesterRoomEpochs map[string]int64, requesterProjects map[string]bool) bool {
	e, ok := r.Entries[entryID]
	if !ok || e.Revoked {
		return false
	}
	for _, ref := range e.SourceRefs {
		if r.RevokedSources[ref] {
			return false
		}
	}
	switch e.ScopeKind {
	case MemoryPersonalLongTermCand:
		if e.OwnerAccountID != requesterAccountID {
			return false
		}
		return e.CanPromoteToLongTerm()
	case MemoryPersonalProjectAvatar:
		if e.OwnerAccountID != requesterAccountID || (e.ProjectID != "" && !requesterProjects[e.ProjectID]) {
			return false
		}
	case MemoryRoomShared:
		if e.ProjectID != "" && !requesterProjects[e.ProjectID] {
			return false
		}
	}
	// Cross-room entries require authorized access & matching epoch for ALL source rooms (ARC 4.2).
	for _, rid := range e.RoomIDs {
		ep, has := requesterRoomEpochs[rid]
		if !has || ep <= 0 || (e.MemberEpoch > 0 && ep < e.MemberEpoch) {
			return false
		}
	}
	return true
}

// CanPromoteToLongTerm enforces P8: abstracted (no identifiers), independently verified,
// AND both project and personal approvals on the exact current ApprovalVersion (GRP08).
func (e MemoryEntry) CanPromoteToLongTerm() bool {
	if e.Revoked || e.ContainsIdentifiers || !e.IndependentlyVerified || e.ApprovalVersion <= 0 {
		return false
	}
	return e.ProjectApprovedVersion == e.ApprovalVersion && e.PersonalApprovedVersion == e.ApprovalVersion
}

// RevokeSource blocks a recalled/corrected source and cascades invalidation to all
// entries and derived summaries/vectors/todos/skills while leaving formally dispatched
// panel tasks untouched (GRP05 / GRP08).
func (r *MemoryFlowRegistry) RevokeSource(sourceRef, reason string) (invalidatedIDs []string) {
	r.RevokedSources[sourceRef] = true
	queue := []string{}
	for id, e := range r.Entries {
		if slices.Contains(e.SourceRefs, sourceRef) && !e.Revoked {
			e.Revoked = true
			e.RevokeAuditReason = firstNonEmpty(reason, "source_revoked")
			r.Entries[id] = e
			invalidatedIDs = append(invalidatedIDs, id)
			queue = append(queue, e.DerivedIDs...)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if e, ok := r.Entries[cur]; ok && !e.Revoked {
			e.Revoked = true
			e.RevokeAuditReason = "derived_from_revoked_source"
			r.Entries[cur] = e
			invalidatedIDs = append(invalidatedIDs, cur)
			queue = append(queue, e.DerivedIDs...)
		}
	}
	sort.Strings(invalidatedIDs)
	return invalidatedIDs
}

// RevokeMemberEpoch invalidates personal project avatar memory when a member exits (GR04 / GRP05).
func (r *MemoryFlowRegistry) RevokeMemberEpoch(accountID, projectID string, oldEpoch int64) (invalidatedIDs []string) {
	for id, e := range r.Entries {
		if e.OwnerAccountID == accountID && (projectID == "" || e.ProjectID == projectID) && e.MemberEpoch <= oldEpoch && !e.Revoked {
			e.Revoked = true
			e.RevokeAuditReason = "member_exited"
			r.Entries[id] = e
			invalidatedIDs = append(invalidatedIDs, id)
		}
	}
	sort.Strings(invalidatedIDs)
	return invalidatedIDs
}

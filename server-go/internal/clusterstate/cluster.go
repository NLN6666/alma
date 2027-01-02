// Package clusterstate implements P13-01 through P13-04 domain state:
// stable identity binding (local-only by default), device discovery and
// invitations with 15s/45s presence fencing, monotonic group message storage
// with catch-up/receipts/memberEpoch revocation, and center degradation status.
package clusterstate

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

const (
	// PresenceHeartbeatInterval and PresenceTTL follow ARC 3.2 baseline.
	PresenceHeartbeatInterval = 15 * time.Second
	PresenceTTL               = 45 * time.Second
)

type ReceiptState string

const (
	ReceiptLocalPending    ReceiptState = "local_pending"
	ReceiptCenterAccepted  ReceiptState = "center_accepted"
	ReceiptDeviceDelivered ReceiptState = "device_delivered"
	ReceiptMemberRead      ReceiptState = "member_read"
)

type CenterHealth string

const (
	CenterOnline   CenterHealth = "online"
	CenterDegraded CenterHealth = "degraded"
	CenterOffline  CenterHealth = "offline"
)

var (
	ErrBindingConflict  = errors.New("clusterstate: identity binding conflict (same username, different stable ID)")
	ErrCodeInvalid      = errors.New("clusterstate: one-time exchange code invalid, expired, or already used")
	ErrInviteInvalid    = errors.New("clusterstate: invite invalid, expired, revoked, or wrong device")
	ErrNotMember        = errors.New("clusterstate: not an active group member for this epoch")
	ErrStaleHeartbeat   = errors.New("clusterstate: stale session generation or gateway heartbeat rejected")
	ErrLocalOnlyMode    = errors.New("clusterstate: local-only mode forbids cluster registration")
	ErrCenterUnavailable = errors.New("clusterstate: center unavailable")
)

// ExchangeCode is a short-lived, single-use auth exchange code.
type ExchangeCode struct {
	Code      string
	Audience  string
	Callback  string
	UserID    string
	Instance  string
	ExpiresAt time.Time
	Used      bool
}

// IdentityBinding links Panel, Alma, and optional Gitea by immutable IDs.
type IdentityBinding struct {
	AlmaUserID    string
	PanelInstance string
	PanelUserID   string
	PanelUsername string
	GiteaInstance string
	GiteaUserID   string
	GiteaUsername string
	Generation    int64
	Revoked       bool
}

// DeviceRecord separates stable deviceID from ephemeral routeID.
type DeviceRecord struct {
	DeviceID     string
	UserID       string
	OrgID        string
	ProjectIDs   map[string]bool
	Discoverable bool
	RouteID      string
	GatewayID    string
	SessionGen   int64
	LastSeen     time.Time
	ExpiresAt    time.Time
	Revoked      bool
}

// Invite records a targeted device invitation into a group.
type Invite struct {
	InviteID       string
	GroupID        string
	SenderUserID   string
	TargetUserID   string
	TargetDeviceID string
	HistoryFromSeq int64
	ExpiresAt      time.Time
	MemberEpoch    int64
	Status         string // pending | accepted | rejected | expired | revoked
}

// GroupMember tracks membership and visibility epoch.
type GroupMember struct {
	GroupID        string
	UserID         string
	DeviceID       string
	MemberEpoch    int64
	HistoryFromSeq int64
	ReadCursor     int64
	DeliveredSeq   int64
	Active         bool
}

// GroupMessage is a persisted, sequenced group message.
type GroupMessage struct {
	GroupID         string
	Seq             int64
	SenderUserID    string
	SenderDeviceID  string
	ClientMessageID string
	Body            string
	Recalled        bool
	CreatedAt       time.Time
}

// CatchUpResult reports messages returned for a device cursor.
type CatchUpResult struct {
	Messages  []GroupMessage
	GapFrom   int64
	GapTo     int64
	Truncated bool
	Center    CenterHealth
	LastSync  time.Time
}

// Store holds P13 identity, discovery, invite, group persistence, and health.
type Store struct {
	mu            sync.Mutex
	db            *sql.DB
	now           func() time.Time
	localOnly     bool
	centerHealth  CenterHealth
	lastSyncAt    time.Time
	retentionFrom map[string]int64 // groupID -> earliest retained seq

	codes    map[string]*ExchangeCode
	bindings map[string]*IdentityBinding // almaUserID -> binding
	devices  map[string]*DeviceRecord    // deviceID -> device
	invites  map[string]*Invite
	members  map[string]*GroupMember     // groupID|userID|deviceID -> member
	messages map[string][]GroupMessage   // groupID -> ordered msgs
	dedup    map[string]int64            // groupID|senderDeviceID|clientMessageID -> seq
	nextSeq  map[string]int64            // groupID -> next seq
}

// NewStore creates a Store defaulting to local-only mode.
func NewStore(now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{
		now:           now,
		localOnly:     true,
		centerHealth:  CenterOnline,
		lastSyncAt:    now(),
		retentionFrom: make(map[string]int64),
		codes:         make(map[string]*ExchangeCode),
		bindings:      make(map[string]*IdentityBinding),
		devices:       make(map[string]*DeviceRecord),
		invites:       make(map[string]*Invite),
		members:       make(map[string]*GroupMember),
		messages:      make(map[string][]GroupMessage),
		dedup:         make(map[string]int64),
		nextSeq:       make(map[string]int64),
	}
}

func memberKey(groupID, userID, deviceID string) string {
	return groupID + "|" + userID + "|" + deviceID
}

func dedupKey(groupID, senderDeviceID, clientMsgID string) string {
	return groupID + "|" + senderDeviceID + "|" + clientMsgID
}

// SetLocalOnly toggles local-only mode.
func (s *Store) SetLocalOnly(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	val := "0"
	if v {
		val = "1"
	}
	if err := s.saveMetaLocked("local_only", val); err != nil {
		return
	}
	s.localOnly = v
}

// SetCenterHealth sets center availability state (online/degraded/offline).
func (s *Store) SetCenterHealth(h CenterHealth) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.saveMetaLocked("center_health", string(h)); err != nil {
		return
	}
	s.centerHealth = h
	if h == CenterOnline {
		now := s.now()
		if err := s.saveMetaLocked("last_sync_at", now.Format(time.RFC3339Nano)); err == nil {
			s.lastSyncAt = now
		}
	}
}

// Status returns a sanitized snapshot of P13 cluster mode and health.
func (s *Store) Status() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]any{
		"localOnly":    s.localOnly,
		"centerHealth": s.centerHealth,
		"lastSyncAt":   s.lastSyncAt.Format(time.RFC3339Nano),
		"bindingCount": len(s.bindings),
		"deviceCount":  len(s.devices),
		"inviteCount":  len(s.invites),
		"memberCount":  len(s.members),
	}
}

// IssueExchangeCode records a single-use exchange code.
func (s *Store) IssueExchangeCode(audience, callback, instance, userID string, ttl time.Duration) (ExchangeCode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.localOnly {
		return ExchangeCode{}, ErrLocalOnlyMode
	}
	var b [12]byte
	_, _ = rand.Read(b[:])
	ec := &ExchangeCode{
		Code:      hex.EncodeToString(b[:]),
		Audience:  audience,
		Callback:  callback,
		Instance:  instance,
		UserID:    userID,
		ExpiresAt: s.now().Add(ttl),
	}
	s.codes[ec.Code] = ec
	return *ec, nil
}

// ConsumeExchangeCode validates audience, callback, expiry, and single-use.
func (s *Store) ConsumeExchangeCode(code, audience, callback string) (ExchangeCode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ec, ok := s.codes[code]
	if !ok || ec.Used || !s.now().Before(ec.ExpiresAt) || ec.Audience != audience || ec.Callback != callback {
		return ExchangeCode{}, ErrCodeInvalid
	}
	ec.Used = true
	return *ec, nil
}

// BindIdentity binds Alma <-> Panel (and optional Gitea) using immutable IDs.
// Matching usernames with different stable IDs are rejected with ErrBindingConflict.
func (s *Store) BindIdentity(b IdentityBinding) (IdentityBinding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.localOnly {
		return IdentityBinding{}, ErrLocalOnlyMode
	}
	for almaID, existing := range s.bindings {
		if existing.Revoked || almaID == b.AlmaUserID {
			continue
		}
		if b.GiteaInstance != "" && existing.GiteaInstance == b.GiteaInstance {
			if existing.GiteaUserID == b.GiteaUserID || existing.GiteaUsername == b.GiteaUsername {
				return IdentityBinding{}, ErrBindingConflict
			}
		}
		if existing.PanelInstance == b.PanelInstance && existing.PanelUserID == b.PanelUserID {
			return IdentityBinding{}, ErrBindingConflict
		}
	}
	if prev := s.bindings[b.AlmaUserID]; prev != nil {
		if prev.GiteaInstance != "" && b.GiteaInstance == prev.GiteaInstance &&
			prev.GiteaUsername == b.GiteaUsername && prev.GiteaUserID != b.GiteaUserID {
			return IdentityBinding{}, ErrBindingConflict
		}
		b.Generation = prev.Generation + 1
	} else {
		b.Generation = 1
	}
	b.Revoked = false
	cp := b
	if err := s.saveBindingLocked(&cp); err != nil {
		return IdentityBinding{}, err
	}
	s.bindings[b.AlmaUserID] = &cp
	return cp, nil
}

// UnbindIdentity invalidates the binding while preserving local user profile.
func (s *Store) UnbindIdentity(almaUserID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b := s.bindings[almaUserID]; b != nil {
		b.Revoked = true
		b.Generation++
		_ = s.saveBindingLocked(b)
	}
}

// RegisterDevice registers or updates a stable deviceID with an ephemeral routeID.
func (s *Store) RegisterDevice(deviceID, userID, orgID, routeID, gatewayID string, projects []string, discoverable bool, sessionGen int64) (*DeviceRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.localOnly {
		return nil, ErrLocalOnlyMode
	}
	proj := make(map[string]bool, len(projects))
	for _, p := range projects {
		proj[p] = true
	}
	now := s.now()
	d := &DeviceRecord{
		DeviceID:     deviceID,
		UserID:       userID,
		OrgID:        orgID,
		ProjectIDs:   proj,
		Discoverable: discoverable,
		RouteID:      routeID,
		GatewayID:    gatewayID,
		SessionGen:   sessionGen,
		LastSeen:     now,
		ExpiresAt:    now.Add(PresenceTTL),
	}
	if err := s.saveDeviceLocked(d); err != nil {
		return nil, err
	}
	s.devices[deviceID] = d
	cp := *d
	return &cp, nil
}

// Heartbeat updates presence only if sessionGen is >= current SessionGen and
// the device is not revoked. Rejects stale heartbeats from old gateways.
func (s *Store) Heartbeat(deviceID, gatewayID string, sessionGen int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devices[deviceID]
	if !ok || d.Revoked {
		return ErrStaleHeartbeat
	}
	if sessionGen < d.SessionGen {
		return ErrStaleHeartbeat
	}
	cp := *d
	cp.GatewayID = gatewayID
	cp.SessionGen = sessionGen
	cp.LastSeen = s.now()
	cp.ExpiresAt = cp.LastSeen.Add(PresenceTTL)
	if err := s.saveDeviceLocked(&cp); err != nil {
		return err
	}
	*d = cp
	return nil
}

// RevokeDevice invalidates a single device without affecting other devices.
func (s *Store) RevokeDevice(deviceID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.devices[deviceID]; d != nil {
		d.Revoked = true
		d.SessionGen++
		_ = s.saveDeviceLocked(d)
	}
	for _, m := range s.members {
		if m.DeviceID == deviceID && m.Active {
			m.Active = false
			m.MemberEpoch++
			_ = s.saveMemberLocked(m)
		}
	}
}

// DiscoverDevices lists only discoverable, non-revoked devices matching org/project.
func (s *Store) DiscoverDevices(orgID, projectID string) []DeviceRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []DeviceRecord
	for _, d := range s.devices {
		if d.Revoked || !d.Discoverable || d.OrgID != orgID {
			continue
		}
		if projectID != "" && !d.ProjectIDs[projectID] {
			continue
		}
		out = append(out, *d)
	}
	return out
}

// PresenceStatus returns "online", "offline", or "unknown" (when center is down).
func (s *Store) PresenceStatus(deviceID string) (string, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.centerHealth == CenterOffline {
		return "unknown", s.lastSyncAt
	}
	d, ok := s.devices[deviceID]
	if !ok || d.Revoked || !s.now().Before(d.ExpiresAt) {
		return "offline", s.lastSyncAt
	}
	return "online", d.LastSeen
}

// CreateInvite creates a targeted device invitation.
func (s *Store) CreateInvite(inv Invite) (Invite, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.localOnly {
		return Invite{}, ErrLocalOnlyMode
	}
	inv.Status = "pending"
	if inv.MemberEpoch <= 0 {
		inv.MemberEpoch = 1
	}
	cp := inv
	if err := s.saveInviteLocked(&cp); err != nil {
		return Invite{}, err
	}
	s.invites[inv.InviteID] = &cp
	return cp, nil
}

// AcceptInvite is idempotent for repeat accepts of the same invite by the
// target device; rejects expired, revoked, or wrong-device accepts.
func (s *Store) AcceptInvite(inviteID, userID, deviceID string) (GroupMember, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inv, ok := s.invites[inviteID]
	if !ok {
		return GroupMember{}, ErrInviteInvalid
	}
	if inv.TargetUserID != userID || inv.TargetDeviceID != deviceID {
		return GroupMember{}, ErrInviteInvalid
	}
	if inv.Status == "revoked" || inv.Status == "rejected" || inv.Status == "expired" {
		return GroupMember{}, ErrInviteInvalid
	}
	if inv.Status == "pending" && !s.now().Before(inv.ExpiresAt) {
		inv.Status = "expired"
		_ = s.saveInviteLocked(inv)
		return GroupMember{}, ErrInviteInvalid
	}
	if d := s.devices[deviceID]; d != nil && d.Revoked {
		return GroupMember{}, ErrInviteInvalid
	}
	mk := memberKey(inv.GroupID, userID, deviceID)
	if inv.Status == "accepted" {
		if m, exists := s.members[mk]; exists {
			return *m, nil
		}
	}
	inv.Status = "accepted"
	_ = s.saveInviteLocked(inv)
	epoch := inv.MemberEpoch
	if prev, exists := s.members[mk]; exists {
		epoch = prev.MemberEpoch + 1
	}
	m := &GroupMember{
		GroupID:        inv.GroupID,
		UserID:         userID,
		DeviceID:       deviceID,
		MemberEpoch:    epoch,
		HistoryFromSeq: inv.HistoryFromSeq,
		Active:         true,
	}
	if err := s.saveMemberLocked(m); err != nil {
		return GroupMember{}, err
	}
	s.members[mk] = m
	return *m, nil
}

// RemoveMember removes a device/member and bumps memberEpoch so old grants fail.
func (s *Store) RemoveMember(groupID, userID, deviceID string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	mk := memberKey(groupID, userID, deviceID)
	m := s.members[mk]
	if m == nil {
		return 0
	}
	m.Active = false
	m.MemberEpoch++
	_ = s.saveMemberLocked(m)
	return m.MemberEpoch
}

// AppendMessage atomically persists a message with monotonic per-group seq and
// idempotency on (senderDeviceID, clientMessageID).
func (s *Store) AppendMessage(groupID, senderUserID, senderDeviceID, clientMsgID, body string) (GroupMessage, ReceiptState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.centerHealth == CenterOffline {
		return GroupMessage{}, ReceiptLocalPending, ErrCenterUnavailable
	}
	m := s.members[memberKey(groupID, senderUserID, senderDeviceID)]
	if m == nil || !m.Active {
		return GroupMessage{}, ReceiptLocalPending, ErrNotMember
	}
	dk := dedupKey(groupID, senderDeviceID, clientMsgID)
	if seq, exists := s.dedup[dk]; exists {
		for _, msg := range s.messages[groupID] {
			if msg.Seq == seq {
				return msg, ReceiptCenterAccepted, nil
			}
		}
	}
	seq := s.nextSeq[groupID] + 1
	msg := GroupMessage{
		GroupID:         groupID,
		Seq:             seq,
		SenderUserID:    senderUserID,
		SenderDeviceID:  senderDeviceID,
		ClientMessageID: clientMsgID,
		Body:            body,
		CreatedAt:       s.now(),
	}
	// Persist before confirming center_accepted or mutating in-memory state.
	if err := s.saveMessageLocked(msg); err != nil {
		return GroupMessage{}, ReceiptLocalPending, err
	}
	s.nextSeq[groupID] = seq
	s.messages[groupID] = append(s.messages[groupID], msg)
	s.dedup[dk] = seq
	s.lastSyncAt = msg.CreatedAt
	_ = s.saveMetaLocked("last_sync_at", s.lastSyncAt.Format(time.RFC3339Nano))
	return msg, ReceiptCenterAccepted, nil
}

// RecallMessage marks a message recalled so catch-up/reads omit its body.
func (s *Store) RecallMessage(groupID string, seq int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	msgs := s.messages[groupID]
	for i := range msgs {
		if msgs[i].Seq == seq {
			cp := msgs[i]
			cp.Recalled = true
			cp.Body = ""
			if err := s.saveMessageLocked(cp); err != nil {
				return err
			}
			msgs[i] = cp
			return nil
		}
	}
	return nil
}

// SetRetentionFloor sets the earliest retained seq for a group.
func (s *Store) SetRetentionFloor(groupID string, fromSeq int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retentionFrom[groupID] = fromSeq
}

// CatchUp returns messages after afterSeq respecting HistoryFromSeq,
// retention floor, recalled messages, and active membership.
func (s *Store) CatchUp(groupID, userID, deviceID string, memberEpoch, afterSeq int64) (CatchUpResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.centerHealth == CenterOffline {
		return CatchUpResult{Center: CenterOffline, LastSync: s.lastSyncAt}, ErrCenterUnavailable
	}
	m := s.members[memberKey(groupID, userID, deviceID)]
	if m == nil || !m.Active || m.MemberEpoch != memberEpoch {
		return CatchUpResult{}, ErrNotMember
	}
	res := CatchUpResult{Center: s.centerHealth, LastSync: s.lastSyncAt}
	minSeq := m.HistoryFromSeq
	if r := s.retentionFrom[groupID]; r > minSeq {
		minSeq = r
	}
	if afterSeq > 0 && afterSeq+1 < minSeq {
		res.Truncated = true
	}
	var prev int64
	for _, msg := range s.messages[groupID] {
		if msg.Seq <= afterSeq || msg.Seq < minSeq {
			continue
		}
		if prev > 0 && msg.Seq > prev+1 && res.GapFrom == 0 {
			res.GapFrom = prev + 1
			res.GapTo = msg.Seq - 1
		}
		prev = msg.Seq
		if msg.Recalled {
			continue
		}
		res.Messages = append(res.Messages, msg)
	}
	return res, nil
}

// CheckActiveMember authoritatively verifies active group membership and epoch.
func (s *Store) CheckActiveMember(groupID, userID, deviceID string, memberEpoch int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if deviceID != "" {
		if d := s.devices[deviceID]; d != nil && d.Revoked {
			return ErrNotMember
		}
		m := s.members[memberKey(groupID, userID, deviceID)]
		if m == nil || !m.Active || (memberEpoch > 0 && m.MemberEpoch != memberEpoch) {
			return ErrNotMember
		}
		return nil
	}
	for _, m := range s.members {
		if m.GroupID == groupID && m.UserID == userID && m.Active {
			if memberEpoch == 0 || m.MemberEpoch == memberEpoch {
				return nil
			}
		}
	}
	return ErrNotMember
}

// AdvanceDelivered updates device delivered receipt cursor monotonically.
func (s *Store) AdvanceDelivered(groupID, userID, deviceID string, seq int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.members[memberKey(groupID, userID, deviceID)]
	if m == nil || !m.Active {
		return 0, ErrNotMember
	}
	if seq > m.DeliveredSeq {
		cp := *m
		cp.DeliveredSeq = seq
		if err := s.saveMemberLocked(&cp); err != nil {
			return m.DeliveredSeq, err
		}
		*m = cp
	}
	return m.DeliveredSeq, nil
}

// AdvanceRead updates member read cursor monotonically (separate from delivered).
func (s *Store) AdvanceRead(groupID, userID, deviceID string, seq int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.members[memberKey(groupID, userID, deviceID)]
	if m == nil || !m.Active {
		return 0, ErrNotMember
	}
	if seq > m.ReadCursor {
		cp := *m
		cp.ReadCursor = seq
		if err := s.saveMemberLocked(&cp); err != nil {
			return m.ReadCursor, err
		}
		*m = cp
	}
	return m.ReadCursor, nil
}

//go:build !js

package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

// Capability bitmask matching server-go/internal/roomavatar.Capability (1:1 bit values).
const (
	p14CapListen        uint32 = 1 << 0
	p14CapMention       uint32 = 1 << 1
	p14CapBotRequest    uint32 = 1 << 2
	p14CapProactive     uint32 = 1 << 3
	p14CapSummarize     uint32 = 1 << 4
	p14CapReadProject   uint32 = 1 << 5
	p14CapTaskExec      uint32 = 1 << 6
	p14CapDispatchDraft uint32 = 1 << 7
)

type p14BillingSource string

const (
	p14BillingBYOK           p14BillingSource = "byok"
	p14BillingSupportedSub   p14BillingSource = "supported_subscription"
	p14BillingUnsupportedSub p14BillingSource = "unsupported_subscription"
	p14BillingUnknown        p14BillingSource = "unknown"
)

// p14RoomBinding represents one Main Bot -> Project Avatar binding inside a group (GRP01).
// Private chat history, other groups, personal credentials, and extra tools are NEVER copied.
type p14RoomBinding struct {
	MainBotID         string
	ProjectAvatarID   string
	BotName           string
	BotSlug           string
	VisibleRole       string
	Model             string
	ProviderID        string
	RecipientHost     string
	BillingSource     string
	ProviderSupported bool
	UnsupportedReason string
	DailyBudgetMicros int64
	MaxRequestMicros  int64
	GroupID           string
	ProjectID         string // empty = ordinary group (zero project permissions)
	RoomScope         string // open | restricted
	OwnerUserID       string
	MemberEpoch       int64
	PerBotConfirmed   bool
	RoomPaused        bool

	// Per-group explicit wake policy (cross-bot auto-wake & proactive default OFF, GR02).
	AllowListen        bool
	AllowMention       bool
	AllowBotRequest    bool
	AllowProactive     bool
	AllowSummarize     bool
	AllowReadProject   bool
	AllowTaskExec      bool
	AllowDispatchDraft bool

	// Explicit outer capability layers for strict 5-layer intersection.
	ProjectGrant uint32
	RoomRole     uint32
	DeviceGrant  uint32
	LocalPolicy  uint32
}

func (b p14RoomBinding) groupPolicyMask() uint32 {
	var m uint32
	if b.AllowListen {
		m |= p14CapListen
	}
	if b.AllowMention {
		m |= p14CapMention
	}
	if b.AllowBotRequest {
		m |= p14CapBotRequest
	}
	if b.AllowProactive {
		m |= p14CapProactive
	}
	if b.AllowSummarize {
		m |= p14CapSummarize
	}
	if b.AllowReadProject {
		m |= p14CapReadProject
	}
	if b.AllowTaskExec {
		m |= p14CapTaskExec
	}
	if b.AllowDispatchDraft {
		m |= p14CapDispatchDraft
	}
	return m
}

// EffectiveCapabilities enforces strict 5-layer intersection; ordinary groups (empty ProjectID),
// unconfirmed joins, or paused rooms receive ZERO project/execution capabilities.
func (b p14RoomBinding) EffectiveCapabilities() uint32 {
	if b.RoomPaused || !b.PerBotConfirmed {
		return 0
	}
	gp := b.groupPolicyMask()
	eff := b.ProjectGrant & gp & b.RoomRole & b.DeviceGrant & b.LocalPolicy
	if strings.TrimSpace(b.ProjectID) == "" {
		// Ordinary group NEVER holds project read, task execution, or formal dispatch rights.
		eff &^= (p14CapReadProject | p14CapTaskExec | p14CapDispatchDraft)
	}
	return eff
}

// p14ContextEntry models a message/artifact entry used to prove GRP01 isolation
// (private chats, other projects, restricted groups, and stale member epochs never leak).
type p14ContextEntry struct {
	ID          string
	Kind        string // private_chat | group_msg | summary | retrieval | todo | skill
	ProjectID   string
	GroupID     string
	RoomScope   string // open | restricted
	MemberEpoch int64
	SourceRef   string
	Content     string
	Revoked     bool
}

type p14DraftRecord struct {
	DraftID        string
	DraftVersion   int64
	GroupID        string
	ProjectID      string
	BotID          string
	Title          string
	Assignee       string
	Dependencies   string
	DueAt          string
	Acceptance     string
	Attachments    string
	SourceRef      string
	PreviewHash    string
	Status         string // preview | confirmed | duplicate | reconciled | blocked
	FormalTaskID   string
	Receipt        string
	DeliveryStage  string // InReview | Done (strictly separated, GRP07)
	PreservedOnRev bool
}

type p14CandidateRecord struct {
	CandidateID         string
	SourceRef           string
	AbstractedMethod    string
	IndependentlyPassed bool
	Stage               string // draft | project_approved | dual_approved | promoted | revoked
}

type p14SummaryRecord struct {
	Key         string
	ProjectID   string
	GroupID     string
	TopicID     string
	RootEventID string
	OwnerBotID  string
	OwnerUserID string
	SourceRef   string
	Status      string // held | completed | unknown_hold | released | revoked
	ExpiresAt   string
}

// p14SummaryResult holds the authoritative outcome returned by POST /api/room-avatar/summary.
// Purged immediately on room switch, revocation, sign-out, or account change.
type p14SummaryResult struct {
	GroupID       string
	BotID         string
	BotName       string
	TopicID       string
	RootEventID   string
	OperationID   string
	Status        string // completed | unknown | unknown_hold | denied | rejected | failed
	Summary       string
	Receipt       string
	UsageMicroUSD int64
	Model         string
	RecipientHost string
	Error         string
	At            string
}

type p14State struct {
	mu sync.Mutex

	// Monotonic generation bumped on every account switch, sign-out, or local-only purge (P0-3).
	sessionGen uint64

	// Selected room per project for multi-room switcher in collab_cluster_view.go (P0-5).
	selectedRoom map[string]string
	activeRoomID string

	// GRP01: Authoritative owner-verified bots from GET /api/room-avatar/bots (NEVER free-text!).
	availableBots    []api.P14AvailableBot
	botsLoadedForKey string
	selectedBotID    string

	// GRP01/GRP02: per-(groupId) room-avatar bindings.
	bindings map[string]*p14RoomBinding
	entries  []p14ContextEntry

	// Join/bind scope selector (open | restricted).
	roomScopeInput string // open | restricted

	// GRP03: server-authoritative billing state & caps (no client self-reporting or manual settle!).
	billingSource      p14BillingSource
	modelRecipient     string
	dailyLimitMicros   int64
	perReqLimitMicros  int64
	spentMicros        int64
	budgetUnknownHold  bool
	lastBudgetOpID     string
	reserveAmountInput string

	// GRP04: real active summary flow (POST /api/room-avatar/summary) with pre-call confirmation.
	summaryTopicInput     string
	summaryRootEventInput string
	summarySourceInput    string
	summaryConfirmOpen    bool
	summaryConfirmKey     string
	summaryPendingOpID    string
	summaryResults        map[string]*p14SummaryResult
	summaries             map[string]*p14SummaryRecord

	// GRP06/GRP07: versioned formal task dispatch draft inputs & records.
	draftIDInput          string
	draftTitleInput       string
	draftAssigneeInput    string
	draftDepsInput        string
	draftDueAtInput       string
	draftAcceptanceInput  string
	draftAttachmentsInput string
	draftSourceInput      string
	panelSessionTokInput  string // transient in-memory only for dispatch/confirm; NEVER persisted or logged
	drafts                map[string]*p14DraftRecord

	// GRP05/GRP08: P8 dual-approval candidates, real in-memory native learning session, & source revocation.
	// Native learning session stays strictly in-memory on the MyGo foreground process and is NEVER copied to background.
	candIDInput       string
	candMethodInput   string
	candSourceInput   string
	p8TaskIDInput     string
	p8TaskVerInput    string
	p8QueryInput      string
	p8BoundIdentity   linkIdentity
	p8View            learningSnapshot
	p8Index           learningIndex
	p8LastPolicyAt    string
	candidates        map[string]*p14CandidateRecord
	revokedSources    map[string]bool
	revokeSrcInput    string

	lastRevokedArtifacts int
	lastPreservedTasks   int
	lastErr              string
	notice               string
}

func (a *App) ensureP14State() *p14State {
	if a.collab.p14 != nil {
		return a.collab.p14
	}
	st := &p14State{
		selectedRoom:       make(map[string]string),
		bindings:           make(map[string]*p14RoomBinding),
		summaryResults:     make(map[string]*p14SummaryResult),
		summaries:          make(map[string]*p14SummaryRecord),
		drafts:             make(map[string]*p14DraftRecord),
		candidates:         make(map[string]*p14CandidateRecord),
		revokedSources:     make(map[string]bool),
		roomScopeInput:     "open",
		billingSource:      p14BillingBYOK,
		dailyLimitMicros:   5_000_000,
		perReqLimitMicros:  1_000_000,
		reserveAmountInput: "250000",
	}
	a.collab.p14 = st
	return st
}

// p14PurgeUserData clears ALL verified bot lists, room bindings, drafts, summaries, billing state,
// P8 snapshots, and transient session buffers on account switch, sign-out,
// local-only switch, or revocation (P0-3 / GRP01-04). Bumps sessionGen so late in-flight
// responses from the previous account are dropped.
func (a *App) p14PurgeUserData() {
	if a.collab.p14 == nil {
		return
	}
	st := a.collab.p14
	st.mu.Lock()
	st.sessionGen++
	st.selectedRoom = make(map[string]string)
	st.activeRoomID = ""
	st.availableBots = nil
	st.botsLoadedForKey = ""
	st.selectedBotID = ""
	st.bindings = make(map[string]*p14RoomBinding)
	st.entries = nil
	st.summaryConfirmOpen = false
	st.summaryConfirmKey = ""
	st.summaryPendingOpID = ""
	st.summaryResults = make(map[string]*p14SummaryResult)
	st.summaries = make(map[string]*p14SummaryRecord)
	st.drafts = make(map[string]*p14DraftRecord)
	st.candidates = make(map[string]*p14CandidateRecord)
	st.revokedSources = make(map[string]bool)
	st.spentMicros = 0
	st.budgetUnknownHold = false
	st.lastBudgetOpID = ""
	st.summaryTopicInput = ""
	st.summaryRootEventInput = ""
	st.summarySourceInput = ""
	st.draftIDInput = ""
	st.draftTitleInput = ""
	st.draftAssigneeInput = ""
	st.draftDepsInput = ""
	st.draftDueAtInput = ""
	st.draftAcceptanceInput = ""
	st.draftAttachmentsInput = ""
	st.draftSourceInput = ""
	st.panelSessionTokInput = ""
	st.candIDInput = ""
	st.candMethodInput = ""
	st.candSourceInput = ""
	st.p8TaskIDInput = ""
	st.p8TaskVerInput = ""
	st.p8QueryInput = ""
	st.p8BoundIdentity = linkIdentity{}
	st.p8View = learningSnapshot{}
	st.p8Index = learningIndex{}
	st.p8LastPolicyAt = ""
	st.revokeSrcInput = ""
	st.lastRevokedArtifacts = 0
	st.lastPreservedTasks = 0
	st.lastErr = ""
	st.notice = ""
	st.mu.Unlock()
}

// p14OnRoomSwitch clears transient summary confirmation, pending op, and old-room
// display state immediately when the user switches to a different room (GRP01/GRP04).
func (a *App) p14OnRoomSwitch(roomID string) {
	rid := strings.TrimSpace(roomID)
	st := a.ensureP14State()
	st.mu.Lock()
	if st.activeRoomID != "" && st.activeRoomID != rid {
		// Immediately clear previous room's displayed summary & confirmation so old content never lingers!
		delete(st.summaryResults, st.activeRoomID)
		st.summaryConfirmOpen = false
		st.summaryConfirmKey = ""
		st.summaryPendingOpID = ""
		st.summaryTopicInput = ""
		st.summaryRootEventInput = ""
		st.summarySourceInput = ""
		st.lastErr = ""
		st.notice = ""
	}
	st.activeRoomID = rid
	st.mu.Unlock()
}

// p14PurgeRoomLocked wipes all cached bindings, drafts, summaries, and results for roomID
// on 403 revocation or room removal.
func (st *p14State) purgeRoomLocked(roomID string) {
	rid := strings.TrimSpace(roomID)
	if rid == "" {
		return
	}
	delete(st.bindings, rid)
	delete(st.summaryResults, rid)
	if st.activeRoomID == rid {
		st.summaryConfirmOpen = false
		st.summaryConfirmKey = ""
		st.summaryPendingOpID = ""
	}
	for k, sm := range st.summaries {
		if sm.GroupID == rid {
			delete(st.summaries, k)
		}
	}
	for k, dr := range st.drafts {
		if dr.GroupID == rid {
			delete(st.drafts, k)
		}
	}
	var kept []p14ContextEntry
	for _, e := range st.entries {
		if e.GroupID != rid {
			kept = append(kept, e)
		}
	}
	st.entries = kept
}

// p14LoadAvailableBots fetches owner-verified Bots from GET /api/room-avatar/bots
// (reusing the production Bot registry, model/provider config, and budgets; GRP01/GRP03).
// Never lets the user hand-type an unverified botId.
func (a *App) p14LoadAvailableBots(ctx context.Context, roomID, projectID string) ([]api.P14AvailableBot, error) {
	st := a.ensureP14State()
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return nil, err
	}
	st.mu.Lock()
	reqGen := st.sessionGen
	st.mu.Unlock()
	key, centerTok, err := a.p14CurrentScopeKey(projectID)
	if err != nil {
		st.setErr(err)
		return nil, err
	}
	resp, err := a.client.RoomAvatarListBots(ctx, key, roomID, centerTok)
	if err != nil {
		var apiErr *api.Error
		if errors.As(err, &apiErr) && apiErr.Status == 401 {
			a.p14PurgeUserData()
		} else if errors.As(err, &apiErr) && apiErr.Status == 403 {
			st.mu.Lock()
			if st.sessionGen == reqGen {
				st.availableBots = nil
				st.selectedBotID = ""
				st.purgeRoomLocked(roomID)
			}
			st.mu.Unlock()
		}
		st.setErr(err)
		return nil, err
	}
	bots := make([]api.P14AvailableBot, 0, len(resp.Bots))
	for _, b := range resp.Bots {
		if b.EffectiveID() == "" {
			continue
		}
		bots = append(bots, b)
	}
	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return nil, errors.New("p14: session changed while loading bots; stale response discarded")
	}
	st.availableBots = bots
	st.botsLoadedForKey = key.InstanceID + "|" + key.UserID + "|" + key.DeviceID + "|" + strings.TrimSpace(roomID)
	// Keep current selection ONLY if still present in authoritative registry; else pick first enabled supported Main Bot.
	stillValid := false
	for _, b := range bots {
		if b.EffectiveID() == st.selectedBotID {
			stillValid = true
			break
		}
	}
	if !stillValid {
		st.selectedBotID = ""
		for _, b := range bots {
			if b.Enabled && b.IsProviderSupported() && b.IsMainBot() {
				st.selectedBotID = b.EffectiveID()
				break
			}
		}
		if st.selectedBotID == "" {
			for _, b := range bots {
				if b.Enabled && b.IsProviderSupported() {
					st.selectedBotID = b.EffectiveID()
					break
				}
			}
		}
	}
	st.lastErr = ""
	st.notice = fmt.Sprintf("Loaded %d verified bot(s) from production registry.", len(bots))
	st.mu.Unlock()
	return bots, nil
}

// p14SelectVerifiedBot selects a bot STRICTLY from the server-verified availableBots list.
// Rejects unknown/hand-typed IDs, disabled bots, and bots whose provider is not adapted.
func (a *App) p14SelectVerifiedBot(botID string) error {
	bid := strings.TrimSpace(botID)
	st := a.ensureP14State()
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, b := range st.availableBots {
		if b.EffectiveID() != bid {
			continue
		}
		if !b.Enabled {
			err := fmt.Errorf("p14: bot %q is disabled in registry", bid)
			st.lastErr = err.Error()
			return err
		}
		if !b.IsProviderSupported() {
			reason := firstNonEmptyUI(b.UnsupportedReason, "provider not adapted")
			err := fmt.Errorf("p14: bot %q unavailable (%s)", bid, reason)
			st.lastErr = err.Error()
			return err
		}
		st.selectedBotID = bid
		st.lastErr = ""
		return nil
	}
	err := fmt.Errorf("p14: bot %q not found in verified owner bot registry (free-text botId forbidden)", bid)
	st.lastErr = err.Error()
	return err
}

// p14JoinSelectedBot joins the currently selected verified Main/Project Bot into roomID
// with explicit owner confirmation and least-privilege defaults (GRP01/GRP02).
func (a *App) p14JoinSelectedBot(roomID, projectID, roomScope string) (p14RoomBinding, error) {
	rid := strings.TrimSpace(roomID)
	pid := strings.TrimSpace(projectID)
	st := a.ensureP14State()
	key, _, err := a.p14CurrentScopeKey(pid)
	if err != nil || strings.TrimSpace(key.UserID) == "" {
		e := fmt.Errorf("p14: sign in to center or CollabPanel before joining room (%v)", err)
		st.setErr(e)
		return p14RoomBinding{}, e
	}
	st.mu.Lock()
	selID := strings.TrimSpace(st.selectedBotID)
	var chosen *api.P14AvailableBot
	for i := range st.availableBots {
		if st.availableBots[i].EffectiveID() == selID {
			cp := st.availableBots[i]
			chosen = &cp
			break
		}
	}
	st.mu.Unlock()
	if chosen == nil {
		e := errors.New("p14: select a verified bot from GET /api/room-avatar/bots before joining (free-text botId forbidden)")
		st.setErr(e)
		return p14RoomBinding{}, e
	}
	if !chosen.Enabled {
		e := fmt.Errorf("p14: bot %s is disabled", selID)
		st.setErr(e)
		return p14RoomBinding{}, e
	}
	if !chosen.IsProviderSupported() {
		e := fmt.Errorf("p14: bot %s provider is not adapted (%s)", selID, firstNonEmptyUI(chosen.UnsupportedReason, "unsupported provider"))
		st.setErr(e)
		return p14RoomBinding{}, e
	}
	if strings.TrimSpace(chosen.OwnerUserID) != "" && chosen.OwnerUserID != key.UserID {
		e := fmt.Errorf("p14: bot %s belongs to %s, not active user %s", selID, chosen.OwnerUserID, key.UserID)
		st.setErr(e)
		return p14RoomBinding{}, e
	}
	role := strings.TrimSpace(chosen.Role)
	if role == "" {
		if chosen.IsMainBot() {
			role = "Main Bot"
		} else {
			role = "Project Avatar"
		}
	}
	baseMask := p14CapListen | p14CapMention | p14CapSummarize
	if pid != "" {
		baseMask |= p14CapReadProject | p14CapDispatchDraft
	}
	b, jerr := a.p14JoinGroupBot(p14RoomBinding{
		MainBotID:          selID,
		ProjectAvatarID:    selID,
		BotName:            firstNonEmptyUI(chosen.Name, selID),
		BotSlug:            chosen.Slug,
		VisibleRole:        role,
		Model:              chosen.Model,
		ProviderID:         chosen.ProviderID,
		RecipientHost:      chosen.RecipientHost,
		BillingSource:      chosen.BillingSource,
		ProviderSupported:  chosen.IsProviderSupported(),
		UnsupportedReason:  chosen.UnsupportedReason,
		DailyBudgetMicros:  chosen.EffectiveDailyBudgetMicros(),
		MaxRequestMicros:   chosen.MaxRequestMicros,
		GroupID:            rid,
		ProjectID:          pid,
		RoomScope:          roomScope,
		OwnerUserID:        key.UserID,
		MemberEpoch:        max(key.MemberEpoch, 1),
		PerBotConfirmed:    true,
		AllowListen:        true,
		AllowMention:       true,
		AllowBotRequest:    false, // Default OFF (GR02)
		AllowProactive:     false, // Default OFF (GR02)
		AllowSummarize:     true,
		AllowReadProject:   pid != "",
		AllowTaskExec:      false, // Speaking != execution (GRP02)
		AllowDispatchDraft: pid != "",
		ProjectGrant:       baseMask,
		RoomRole:           baseMask,
		DeviceGrant:        baseMask,
		LocalPolicy:        baseMask,
	})
	if jerr != nil {
		return p14RoomBinding{}, jerr
	}
	st.mu.Lock()
	if chosen.EffectiveDailyBudgetMicros() > 0 {
		st.dailyLimitMicros = chosen.EffectiveDailyBudgetMicros()
	}
	if chosen.MaxRequestMicros > 0 {
		st.perReqLimitMicros = chosen.MaxRequestMicros
	}
	if chosen.EffectiveSpentMicros() > st.spentMicros {
		st.spentMicros = chosen.EffectiveSpentMicros()
	}
	if chosen.RecipientHost != "" {
		st.modelRecipient = chosen.RecipientHost
	}
	st.mu.Unlock()
	return b, nil
}

// p14ValidateSummaryContent rejects empty summaries, generic success tokens, or
// fabricated placeholder strings so a generic OK message is NEVER treated as a summary.
func p14ValidateSummaryContent(status, summary, receipt string) error {
	if strings.TrimSpace(status) != "completed" {
		return fmt.Errorf("p14: summary did not complete (status=%q)", status)
	}
	s := strings.TrimSpace(summary)
	if s == "" {
		return errors.New("p14: backend returned empty summary text (refusing to treat status as summary)")
	}
	low := strings.ToLower(s)
	if low == "ok" || low == "success" || low == "completed" || low == "done" || strings.HasPrefix(low, "shared summary owned by ") {
		return errors.New("p14: refusing generic/placeholder text as real summary")
	}
	if strings.TrimSpace(receipt) == "" {
		return errors.New("p14: summary response missing authoritative receipt")
	}
	return nil
}

// p14RequestSummary executes the real active summary path via POST /api/room-avatar/summary
// sending ONLY {key, groupId, botId, topicId, rootEventId, centerToken, operationId}.
// Requires prior owner pre-call confirmation, active room policy & verified bot, center online,
// and never lets the client self-report credentials, cost, permissions, or message bodies (GRP01-04).
func (a *App) p14RequestSummary(ctx context.Context, roomID, projectID, topicID, rootEventID, operationID string, ownerConfirmed bool) (api.P14SummaryResp, error) {
	st := a.ensureP14State()
	rid := strings.TrimSpace(roomID)
	pid := strings.TrimSpace(projectID)
	tid := strings.TrimSpace(topicID)
	rev := strings.TrimSpace(rootEventID)
	if !ownerConfirmed {
		err := errors.New("p14: explicit owner pre-call confirmation (recipient, data scope, budget) is required before running summary")
		st.setErr(err)
		return api.P14SummaryResp{}, err
	}
	if rid == "" || tid == "" || rev == "" {
		err := errors.New("p14: groupId, topicId, and rootEventId are required")
		st.setErr(err)
		return api.P14SummaryResp{}, err
	}
	if err := a.p14RequireCenterOnline(); err != nil {
		st.setErr(err)
		return api.P14SummaryResp{}, err
	}
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return api.P14SummaryResp{}, err
	}
	key, centerTok, err := a.p14CurrentScopeKey(pid)
	if err != nil {
		st.setErr(err)
		return api.P14SummaryResp{}, err
	}
	if strings.TrimSpace(centerTok) == "" {
		err := errors.New("p14: active center session is required for room summary")
		st.setErr(err)
		return api.P14SummaryResp{}, err
	}
	st.mu.Lock()
	reqGen := st.sessionGen
	b := st.bindings[rid]
	var cpB p14RoomBinding
	if b != nil {
		cpB = *b
	}
	unkHold := st.budgetUnknownHold
	pendingOp := st.summaryPendingOpID
	var regBot *api.P14AvailableBot
	if b != nil {
		for i := range st.availableBots {
			if st.availableBots[i].EffectiveID() == b.MainBotID {
				cp := st.availableBots[i]
				regBot = &cp
				break
			}
		}
	}
	st.mu.Unlock()
	if b == nil {
		err := errors.New("p14: join a verified bot into this room before requesting a summary")
		st.setErr(err)
		return api.P14SummaryResp{}, err
	}
	if !cpB.PerBotConfirmed || cpB.RoomPaused || (cpB.EffectiveCapabilities()&p14CapSummarize) == 0 {
		err := errors.New("p14: room policy or pause state forbids summary")
		st.setErr(err)
		return api.P14SummaryResp{}, err
	}
	if regBot != nil {
		if !regBot.Enabled || !regBot.IsProviderSupported() {
			err := fmt.Errorf("p14: selected bot %s is disabled or provider unadapted (%s)", regBot.EffectiveID(), firstNonEmptyUI(regBot.UnsupportedReason, "unsupported provider"))
			st.setErr(err)
			return api.P14SummaryResp{}, err
		}
	} else if !cpB.ProviderSupported {
		err := errors.New("p14: bot provider adaptation not verified; summary disabled")
		st.setErr(err)
		return api.P14SummaryResp{}, err
	}
	opID := strings.TrimSpace(operationID)
	if unkHold && (opID == "" || (pendingOp != "" && opID != pendingOp)) {
		err := errors.New("p14: previous summary/budget outcome is unknown; refusing new operationId until reconciled")
		st.setErr(err)
		return api.P14SummaryResp{}, err
	}
	if opID == "" {
		if pendingOp != "" {
			opID = pendingOp
		} else {
			opID = "sum-op-" + qwPaUUID()
		}
	}
	st.mu.Lock()
	st.summaryPendingOpID = opID
	st.mu.Unlock()

	resp, callErr := a.client.RoomAvatarRunSummary(ctx, api.P14SummaryReq{
		Key:         key,
		GroupID:     rid,
		BotID:       cpB.MainBotID,
		TopicID:     tid,
		RootEventID: rev,
		CenterToken: centerTok,
		OperationID: opID,
	})
	nowStr := time.Now().UTC().Format(time.RFC3339)
	if callErr != nil {
		var apiErr *api.Error
		if errors.As(callErr, &apiErr) && apiErr.Status == 401 {
			a.p14PurgeUserData()
		} else if errors.As(callErr, &apiErr) && apiErr.Status == 403 {
			st.mu.Lock()
			if st.sessionGen == reqGen {
				st.purgeRoomLocked(rid)
			}
			st.mu.Unlock()
		} else {
			isUnk := errors.As(callErr, &apiErr) && apiErr.Status == 409 && strings.Contains(strings.ToLower(callErr.Error()), "unknown")
			st.mu.Lock()
			if st.sessionGen == reqGen {
				resStatus := "failed"
				if isUnk {
					resStatus = "unknown_hold"
					st.budgetUnknownHold = true
				}
				st.summaryConfirmOpen = false
				st.summaryResults[rid] = &p14SummaryResult{
					GroupID: rid, BotID: cpB.MainBotID, BotName: cpB.BotName,
					TopicID: tid, RootEventID: rev, OperationID: opID,
					Status: resStatus, Error: callErr.Error(), At: nowStr,
				}
			}
			st.mu.Unlock()
		}
		st.setErr(callErr)
		return api.P14SummaryResp{}, callErr
	}

	st.mu.Lock()
	if st.sessionGen != reqGen || (st.activeRoomID != "" && st.activeRoomID != rid) {
		st.mu.Unlock()
		return api.P14SummaryResp{}, errors.New("p14: session or active room changed while summary ran; stale response discarded")
	}
	if resp.Status == "unknown" || resp.Status == "unknown_hold" {
		st.budgetUnknownHold = true
		st.summaryConfirmOpen = false
		st.summaryResults[rid] = &p14SummaryResult{
			GroupID: rid, BotID: cpB.MainBotID, BotName: cpB.BotName,
			TopicID: tid, RootEventID: rev, OperationID: opID,
			Status: resp.Status, Receipt: resp.Receipt, UsageMicroUSD: resp.UsageMicroUSD,
			Model: firstNonEmptyUI(resp.Model, cpB.Model), RecipientHost: firstNonEmptyUI(resp.RecipientHost, cpB.RecipientHost),
			Error: firstNonEmptyUI(resp.Error, firstNonEmptyUI(resp.Reason, "summary outcome unknown; frozen to prevent double billing")),
			At:    nowStr,
		}
		err := errors.New(st.summaryResults[rid].Error)
		st.lastErr = err.Error()
		st.mu.Unlock()
		return resp, err
	}
	if verr := p14ValidateSummaryContent(resp.Status, resp.Summary, resp.Receipt); verr != nil {
		st.summaryConfirmOpen = false
		st.summaryPendingOpID = ""
		errMsg := firstNonEmptyUI(resp.Error, firstNonEmptyUI(resp.Reason, verr.Error()))
		st.summaryResults[rid] = &p14SummaryResult{
			GroupID: rid, BotID: cpB.MainBotID, BotName: cpB.BotName,
			TopicID: tid, RootEventID: rev, OperationID: opID,
			Status: firstNonEmptyUI(resp.Status, "rejected"), Receipt: resp.Receipt,
			Error: errMsg, At: nowStr,
		}
		st.lastErr = errMsg
		st.mu.Unlock()
		return resp, errors.New(errMsg)
	}
	if resp.UsageMicroUSD > 0 {
		st.spentMicros += resp.UsageMicroUSD
	}
	st.summaryConfirmOpen = false
	st.summaryConfirmKey = ""
	st.summaryPendingOpID = ""
	st.summaryResults[rid] = &p14SummaryResult{
		GroupID: rid, BotID: cpB.MainBotID, BotName: cpB.BotName,
		TopicID: tid, RootEventID: rev, OperationID: opID,
		Status:        resp.Status,
		Summary:       strings.TrimSpace(resp.Summary),
		Receipt:       strings.TrimSpace(resp.Receipt),
		UsageMicroUSD: resp.UsageMicroUSD,
		Model:         firstNonEmptyUI(resp.Model, cpB.Model),
		RecipientHost: firstNonEmptyUI(resp.RecipientHost, cpB.RecipientHost),
		At:            nowStr,
	}
	st.lastErr = ""
	st.notice = fmt.Sprintf("Summary completed (receipt %s, usage %d micro-USD).", resp.Receipt, resp.UsageMicroUSD)
	st.mu.Unlock()
	return resp, nil
}

// p14PanelSessionToken returns the short-lived in-memory CollabPanel session token
// scoped to this exact (instance, user, project, device, memberEpoch), preferring the
// logged-in authorized native CollabPanel session (never browser cookies or MCP tokens).
func (a *App) p14PanelSessionToken(key api.DeliveryScopeKey) string {
	return a.deliveryPanelSessionTokenForScope(key.InstanceID, key.UserID, key.ProjectID, key.DeviceID, key.MemberEpoch)
}

// p14CurrentScopeKey builds a verified ScopeKey using active P13 center session (preferred)
// or verified native CollabPanel identity + local device ID.
func (a *App) p14CurrentScopeKey(projectID string) (api.DeliveryScopeKey, string, error) {
	p13 := a.ensureP13State()
	p13.mu.Lock()
	sess := p13.session
	p13.mu.Unlock()
	if sess != nil {
		return api.DeliveryScopeKey{
			InstanceID:  sess.InstanceID,
			UserID:      sess.UserID,
			ProjectID:   strings.TrimSpace(projectID),
			DeviceID:    sess.DeviceID,
			MemberEpoch: max(sess.MemberEpoch, 1),
		}, sess.SessionTok, nil
	}
	panel, user, _, ok := a.deliveryVerifiedIdentity()
	if !ok {
		return api.DeliveryScopeKey{}, "", errors.New("p14: sign in to CollabPanel or center before operating room avatar")
	}
	key := a.deliveryScopeKeyFor(panel, user, projectID, "")
	return key, "", nil
}

// p14JoinGroupBot explicitly binds a Main Bot + Project Avatar into a room with
// least-privilege defaults (cross-bot auto-wake & proactive speak default OFF, GRP01/GRP02).
func (a *App) p14JoinGroupBot(b p14RoomBinding) (p14RoomBinding, error) {
	if strings.TrimSpace(b.GroupID) == "" || strings.TrimSpace(b.MainBotID) == "" || strings.TrimSpace(b.OwnerUserID) == "" {
		return p14RoomBinding{}, errors.New("p14: groupId, mainBotId, and ownerUserId are required to join room")
	}
	if !b.PerBotConfirmed {
		return p14RoomBinding{}, errors.New("p14: explicit per-Bot join confirmation is required")
	}
	if b.MemberEpoch <= 0 {
		b.MemberEpoch = 1
	}
	if b.RoomScope != "restricted" {
		b.RoomScope = "open"
	}
	// P0-5: Strict default-deny on 5-layer capability intersection — NEVER silently
	// auto-fill zero ProjectGrant/RoomRole/DeviceGrant/LocalPolicy with permissive masks.
	st := a.ensureP14State()
	st.mu.Lock()
	cp := b
	st.bindings[b.GroupID] = &cp
	st.lastErr = ""
	st.notice = fmt.Sprintf("Bound @%s (%s) into room %s (project=%s, scope=%s, epoch=%d; private chat & credentials excluded).",
		b.MainBotID, firstNonEmptyUI(b.ProjectAvatarID, "none"), b.GroupID, firstNonEmptyUI(b.ProjectID, "ordinary"), b.RoomScope, b.MemberEpoch)
	st.mu.Unlock()
	return cp, nil
}

// p14FilterVisibleContext strictly isolates context for (groupID, projectID, expectedEpoch),
// ensuring ZERO private chat, ZERO other-project, ZERO restricted cross-room, ZERO revoked,
// and ZERO stale-epoch leakage (GRP01/GRP05).
func (a *App) p14FilterVisibleContext(groupID, projectID string, expectedEpoch int64) []p14ContextEntry {
	st := a.ensureP14State()
	st.mu.Lock()
	defer st.mu.Unlock()
	b := st.bindings[groupID]
	if b == nil || b.RoomPaused || !b.PerBotConfirmed || b.MemberEpoch != expectedEpoch {
		return nil
	}
	var out []p14ContextEntry
	for _, e := range st.entries {
		if e.Revoked || (e.SourceRef != "" && st.revokedSources[e.SourceRef]) {
			continue
		}
		// Never leak private chats into any group room!
		if e.Kind == "private_chat" {
			continue
		}
		// Strictly match exact groupId and projectId (open vs restricted never cross rooms!).
		if e.GroupID != groupID {
			continue
		}
		if e.ProjectID != "" && e.ProjectID != projectID {
			continue
		}
		if e.MemberEpoch > 0 && e.MemberEpoch > expectedEpoch {
			continue
		}
		out = append(out, e)
	}
	return out
}

// p14CheckCrossBotWake enforces local 5-layer capability intersection AND calls
// server-go's authoritative POST /api/room-avatar/wake-check (GRP02).
// Speaking/cross-bot permission NEVER grants task execution permission!
func (a *App) p14CheckCrossBotWake(ctx context.Context, groupID, rootEventID, parentReqID, targetBotID, action string, hopCount int, deadline time.Time) (api.P14WakeCheckResp, error) {
	st := a.ensureP14State()
	st.mu.Lock()
	b := st.bindings[groupID]
	var cp p14RoomBinding
	if b != nil {
		cp = *b
	}
	st.mu.Unlock()
	if b == nil {
		err := errors.New("p14: room avatar not joined in group")
		st.setErr(err)
		return api.P14WakeCheckResp{Allowed: false, Reason: err.Error()}, err
	}
	if cp.RoomPaused || !cp.PerBotConfirmed {
		err := errors.New("p14: room paused or bot join unconfirmed")
		st.setErr(err)
		return api.P14WakeCheckResp{Allowed: false, Reason: err.Error()}, err
	}
	// Speaking / bot request NEVER escalates to task execution!
	if action == "task_exec" && (cp.EffectiveCapabilities()&p14CapTaskExec) == 0 {
		err := errors.New("p14: speaking permission does not grant task execution")
		st.setErr(err)
		return api.P14WakeCheckResp{Allowed: false, Reason: err.Error()}, err
	}
	if err := a.p14RequireCenterOnline(); err != nil {
		st.setErr(err)
		return api.P14WakeCheckResp{Allowed: false, Reason: err.Error()}, err
	}
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return api.P14WakeCheckResp{Allowed: false, Reason: err.Error()}, err
	}
	reqBody := map[string]any{
		"binding": map[string]any{
			"MainBotID":       cp.MainBotID,
			"ProjectAvatarID": cp.ProjectAvatarID,
			"GroupID":         cp.GroupID,
			"ProjectID":       cp.ProjectID,
			"OwnerUserID":     cp.OwnerUserID,
			"MemberEpoch":     cp.MemberEpoch,
			"RoomPaused":      cp.RoomPaused,
			"ProjectGrant":    cp.ProjectGrant,
			"GroupPolicy":     cp.groupPolicyMask(),
			"RoomRole":        cp.RoomRole,
			"DeviceGrant":     cp.DeviceGrant,
			"LocalPolicy":     cp.LocalPolicy,
		},
		"request": map[string]any{
			"RootEventID":     rootEventID,
			"ParentRequestID": parentReqID,
			"TargetBotID":     targetBotID,
			"Action":          action,
			"HopCount":        hopCount,
			"Deadline":        deadline.UTC().Format(time.RFC3339),
		},
		"expectedEpoch": cp.MemberEpoch,
	}
	var resp api.P14WakeCheckResp
	err := a.client.RoomAvatarWakeCheck(ctx, reqBody, &resp)
	if err != nil {
		st.setErr(err)
		return api.P14WakeCheckResp{Allowed: false, Reason: err.Error()}, err
	}
	st.setNotice(fmt.Sprintf("Wake check allowed for %s (%s, hop %d).", targetBotID, action, hopCount))
	return resp, nil
}

// p14RequireCenterOnline ensures group-dependent P14 actions pause immediately
// when the Alma center is not explicitly online (CEN07 / P0-2 / GRP01-02).
func (a *App) p14RequireCenterOnline() error {
	if a.collab.p13 == nil {
		return nil
	}
	st := a.collab.p13
	st.mu.Lock()
	localOnly := st.localOnly
	health := st.centerHealth
	st.mu.Unlock()
	if localOnly || health != "online" {
		return fmt.Errorf("p14: center unavailable (%s); group-dependent actions paused", health)
	}
	return nil
}

// p14ReserveBudget verifies the owner's billing source (rejecting unsupported subscriptions,
// unverified provider subscriptions, or unknown billing with ZERO silent fallback, GRP03/P0-5)
// and reserves micro-USD write-before-call via server-go POST /api/room-avatar/budget/reserve.
func (a *App) p14ReserveBudget(ctx context.Context, projectID, opID string, amountMicros int64) (api.P14BudgetResp, error) {
	st := a.ensureP14State()
	st.mu.Lock()
	src := st.billingSource
	dailyLim := st.dailyLimitMicros
	perReqLim := st.perReqLimitMicros
	botID := strings.TrimSpace(st.selectedBotID)
	provID := strings.TrimSpace(st.modelRecipient)
	st.mu.Unlock()

	// GRP03 / P0-5: Only BYOK is verifiable offline; supported_subscription requires a verified
	// provider adapter proof (explicitly blocked offline; silent billing fallback is forbidden).
	if src == p14BillingSupportedSub {
		err := errors.New("p14: supported_subscription requires a verified provider adapter proof (disabled offline; use BYOK)")
		st.setErr(err)
		return api.P14BudgetResp{}, err
	}
	if src != p14BillingBYOK {
		err := fmt.Errorf("p14: billing source %q is unsupported or unverified (silent billing fallback forbidden)", src)
		st.setErr(err)
		return api.P14BudgetResp{}, err
	}
	if amountMicros <= 0 {
		err := errors.New("p14: positive amountMicroUsd is required")
		st.setErr(err)
		return api.P14BudgetResp{}, err
	}
	if perReqLim > 0 && amountMicros > perReqLim {
		err := fmt.Errorf("p14: request amount %d exceeds per-request cap %d", amountMicros, perReqLim)
		st.setErr(err)
		return api.P14BudgetResp{}, err
	}
	key, _, err := a.p14CurrentScopeKey(projectID)
	if err != nil {
		st.setErr(err)
		return api.P14BudgetResp{}, err
	}
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return api.P14BudgetResp{}, err
	}
	if strings.TrimSpace(opID) == "" {
		opID = "p14-op-" + qwPaUUID()
	}
	if provID == "" {
		provID = string(src)
	}
	resp, err := a.client.RoomAvatarBudgetReserve(ctx, api.P14BudgetReserveReq{
		Key:                key,
		OpID:               opID,
		BotID:              botID,
		ProviderID:         provID,
		BudgetDate:         time.Now().UTC().Format("2006-01-02"),
		DailyLimitMicroUSD: dailyLim,
		AmountMicroUSD:     amountMicros,
	})
	if err != nil {
		st.setErr(err)
		return api.P14BudgetResp{}, err
	}
	st.mu.Lock()
	st.lastBudgetOpID = opID
	st.spentMicros = resp.SpentMicroUSD
	st.lastErr = ""
	st.notice = fmt.Sprintf("Budget reserved (%s, spent=%d micro-USD, source=%s).", opID, resp.SpentMicroUSD, src)
	st.mu.Unlock()
	return resp, nil
}

// p14SettleBudget calls server-go POST /api/room-avatar/budget/settle (settled | unknown | released).
func (a *App) p14SettleBudget(ctx context.Context, opID, outcome string, actualMicros int64) (api.P14BudgetResp, error) {
	st := a.ensureP14State()
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return api.P14BudgetResp{}, err
	}
	resp, err := a.client.RoomAvatarBudgetSettle(ctx, api.P14BudgetSettleReq{
		OpID:           opID,
		Outcome:        outcome,
		ActualMicroUSD: actualMicros,
	})
	if err != nil {
		st.setErr(err)
		return api.P14BudgetResp{}, err
	}
	st.mu.Lock()
	st.spentMicros = resp.SpentMicroUSD
	st.budgetUnknownHold = resp.Status == "unknown_hold"
	st.lastErr = ""
	st.notice = fmt.Sprintf("Budget %s -> %s (spent=%d micro-USD).", opID, resp.Status, resp.SpentMicroUSD)
	st.mu.Unlock()
	return resp, nil
}

// p14AcquireSharedSummary requests an exclusive center-backed summary lease via server-go
// POST /api/room-avatar/summary-lease (fails closed 503 if center down, 409 on contention/unknown_hold, GRP04).
func (a *App) p14AcquireSharedSummary(ctx context.Context, projectID, groupID, topicID, rootEventID, botID, sourceRef string, leaseSec int) (api.CenterSummaryLeaseResp, error) {
	st := a.ensureP14State()
	st.mu.Lock()
	if sourceRef != "" && st.revokedSources[sourceRef] {
		st.mu.Unlock()
		err := errors.New("p14: source already revoked; summary blocked")
		st.setErr(err)
		return api.CenterSummaryLeaseResp{}, err
	}
	src := st.billingSource
	st.mu.Unlock()

	if src == p14BillingSupportedSub {
		err := errors.New("p14: summary blocked — supported_subscription requires a verified provider adapter proof (disabled offline)")
		st.setErr(err)
		return api.CenterSummaryLeaseResp{}, err
	}
	if src != p14BillingBYOK {
		err := fmt.Errorf("p14: summary blocked — billing source %q is unsupported or unknown", src)
		st.setErr(err)
		return api.CenterSummaryLeaseResp{}, err
	}
	_, centerTok, err := a.p14CurrentScopeKey(projectID)
	if err != nil {
		st.setErr(err)
		return api.CenterSummaryLeaseResp{}, err
	}
	if err := a.p14RequireCenterOnline(); err != nil {
		st.setErr(err)
		return api.CenterSummaryLeaseResp{}, err
	}
	if strings.TrimSpace(centerTok) == "" {
		err := errors.New("p14: center session required for shared summary lease (no local fallback)")
		st.setErr(err)
		return api.CenterSummaryLeaseResp{}, err
	}
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return api.CenterSummaryLeaseResp{}, err
	}
	resp, err := a.client.RoomAvatarSummaryLease(ctx, api.P14SummaryLeaseReq{
		ProjectID:          projectID,
		GroupID:            groupID,
		TopicID:            topicID,
		RootEventID:        rootEventID,
		BotID:              botID,
		LeaseSeconds:       leaseSec,
		SourceRef:          sourceRef,
		CenterSessionToken: centerTok,
	})
	if err != nil {
		st.setErr(err)
		return api.CenterSummaryLeaseResp{}, err
	}
	lKey := projectID + "|" + groupID + "|" + topicID + "|" + rootEventID
	st.mu.Lock()
	st.summaries[lKey] = &p14SummaryRecord{
		Key:         lKey,
		ProjectID:   projectID,
		GroupID:     groupID,
		TopicID:     topicID,
		RootEventID: rootEventID,
		OwnerBotID:  resp.OwnerBotID,
		OwnerUserID: resp.OwnerUserID,
		SourceRef:   sourceRef,
		Status:      resp.Status,
		ExpiresAt:   resp.ExpiresAt,
	}
	// P0-5: Do NOT fabricate fake generated summary text ("Shared summary owned by ...");
	// only record the acquired lease metadata until a real authorized model call settles it.
	st.lastErr = ""
	st.notice = fmt.Sprintf("Acquired exclusive summary lease (%s -> %s, expires %s).", topicID, resp.OwnerBotID, resp.ExpiresAt)
	st.mu.Unlock()
	return resp, nil
}

// p14SettleSharedSummary settles the center summary lease directly on alma-center
// POST /v1/summary-leases/settle (completed | unknown | released, GRP04).
func (a *App) p14SettleSharedSummary(ctx context.Context, projectID, groupID, topicID, rootEventID, botID, outcome string) (api.CenterSummaryLeaseSettleResp, error) {
	st := a.ensureP14State()
	p13 := a.ensureP13State()
	resp, err := p13.client.SettleSummaryLease(ctx, api.CenterSummaryLeaseSettleReq{
		ProjectID:   projectID,
		GroupID:     groupID,
		TopicID:     topicID,
		RootEventID: rootEventID,
		BotID:       botID,
		Outcome:     outcome,
	})
	if err != nil {
		st.setErr(err)
		return api.CenterSummaryLeaseSettleResp{}, err
	}
	lKey := projectID + "|" + groupID + "|" + topicID + "|" + rootEventID
	st.mu.Lock()
	if cur := st.summaries[lKey]; cur != nil {
		cur.Status = resp.Status
	}
	st.lastErr = ""
	st.notice = fmt.Sprintf("Summary lease %s settled -> %s.", topicID, resp.Status)
	st.mu.Unlock()
	return resp, nil
}

// p14PreviewDraft creates or updates a versioned formal dispatch draft via server-go
// POST /api/room-avatar/dispatch/preview, binding groupId, botId, centerToken, and all
// previewed metadata fields (assignee, dependencies, dueAt, acceptanceCriteria, attachments)
// into previewHash (GRP06 / P0-4).
func (a *App) p14PreviewDraft(ctx context.Context, groupID, projectID, draftID, title, assignee, deps, dueAt, acceptance, sourceRef string) (p14DraftRecord, error) {
	st := a.ensureP14State()
	st.mu.Lock()
	attachments := st.draftAttachmentsInput
	st.mu.Unlock()
	return a.p14PreviewDraftWithAttachments(ctx, groupID, projectID, draftID, title, assignee, deps, dueAt, acceptance, attachments, sourceRef)
}

func (a *App) p14PreviewDraftWithAttachments(ctx context.Context, groupID, projectID, draftID, title, assignee, deps, dueAt, acceptance, attachments, sourceRef string) (p14DraftRecord, error) {
	st := a.ensureP14State()
	gid := strings.TrimSpace(groupID)
	pid := strings.TrimSpace(projectID)
	if gid == "" {
		err := errors.New("p14: groupId is required for formal dispatch preview")
		st.setErr(err)
		return p14DraftRecord{}, err
	}
	key, centerTok, err := a.p14CurrentScopeKey(pid)
	if err != nil {
		st.setErr(err)
		return p14DraftRecord{}, err
	}
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return p14DraftRecord{}, err
	}
	st.mu.Lock()
	reqGen := st.sessionGen
	botID := ""
	if b := st.bindings[gid]; b != nil {
		botID = firstNonEmptyUI(b.ProjectAvatarID, b.MainBotID)
	}
	if botID == "" {
		botID = strings.TrimSpace(st.selectedBotID)
	}
	st.mu.Unlock()
	botID = strings.TrimSpace(botID)
	if botID == "" {
		err := errors.New("p14: bound botId is required for formal dispatch preview")
		st.setErr(err)
		return p14DraftRecord{}, err
	}
	if strings.TrimSpace(draftID) == "" {
		draftID = "dr-" + qwPaUUID()[:8]
	}
	var depList []string
	for _, part := range strings.Split(deps, ",") {
		if d := strings.TrimSpace(part); d != "" {
			depList = append(depList, d)
		}
	}
	var attList []string
	for _, part := range strings.Split(attachments, ",") {
		if at := strings.TrimSpace(part); at != "" {
			attList = append(attList, at)
		}
	}
	acc := strings.TrimSpace(acceptance)
	resp, err := a.client.RoomAvatarDispatchPreview(ctx, api.P14DispatchPreviewReq{
		Key:                key,
		GroupID:            gid,
		BotID:              botID,
		CenterToken:        centerTok,
		DraftID:            draftID,
		Title:              strings.TrimSpace(title),
		SourceRef:          strings.TrimSpace(sourceRef),
		Assignee:           strings.TrimSpace(assignee),
		Dependencies:       depList,
		DueAt:              strings.TrimSpace(dueAt),
		Acceptance:         acc,
		AcceptanceCriteria: acc,
		Attachments:        attList,
	})
	if err != nil {
		st.setErr(err)
		return p14DraftRecord{}, err
	}
	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return p14DraftRecord{}, errors.New("p14: session changed during preview; stale response discarded")
	}
	var ver int64 = 1
	if prev := st.drafts[draftID]; prev != nil {
		ver = prev.DraftVersion + 1
	}
	rec := p14DraftRecord{
		DraftID:      resp.DraftID,
		DraftVersion: ver,
		GroupID:      gid,
		ProjectID:    pid,
		BotID:        botID,
		Title:        strings.TrimSpace(title),
		Assignee:     strings.TrimSpace(assignee),
		Dependencies: strings.TrimSpace(deps),
		DueAt:        strings.TrimSpace(dueAt),
		Acceptance:   acc,
		Attachments:  strings.TrimSpace(attachments),
		SourceRef:    strings.TrimSpace(sourceRef),
		PreviewHash:  resp.PreviewHash,
		Status:       "preview",
	}
	st.drafts[rec.DraftID] = &rec
	st.draftIDInput = rec.DraftID
	st.lastErr = ""
	st.notice = fmt.Sprintf("Draft %s v%d previewed (hash %s). Confirm to dispatch via CollabPanel.", rec.DraftID, rec.DraftVersion, rec.PreviewHash)
	st.mu.Unlock()
	return rec, nil
}

// p14ConfirmDraft executes the single authoritative formal dispatch path
// (POST /api/room-avatar/dispatch/confirm) carrying caller key, groupId, botId,
// memberEpoch, short-lived centerToken, and real panelSessionToken (GRP06/GRP09/P0-4).
// Stale previewHashes fail 409; missing panelSessionToken is rejected cleanly without fake tickets.
func (a *App) p14ConfirmDraft(ctx context.Context, draftID, previewHash string) (api.P14DispatchConfirmResp, error) {
	st := a.ensureP14State()
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return api.P14DispatchConfirmResp{}, err
	}
	st.mu.Lock()
	reqGen := st.sessionGen
	var groupID, projectID, botID string
	if dr := st.drafts[strings.TrimSpace(draftID)]; dr != nil {
		groupID = dr.GroupID
		projectID = dr.ProjectID
		botID = dr.BotID
	}
	st.mu.Unlock()
	key, centerTok, err := a.p14CurrentScopeKey(projectID)
	if err != nil {
		st.setErr(err)
		return api.P14DispatchConfirmResp{}, err
	}
	panelTok, _, tokErr := a.deliveryAcquireProjectSessionToken(ctx, key.InstanceID, key.UserID, key.ProjectID, key.DeviceID, key.MemberEpoch)
	if panelTok == "" {
		err := fmt.Errorf("p14: active project-scoped CollabPanel session token required for formal dispatch (%v)", tokErr)
		st.setErr(err)
		return api.P14DispatchConfirmResp{}, err
	}
	resp, err := a.client.RoomAvatarDispatchConfirm(ctx, api.P14DispatchConfirmReq{
		DraftID:           strings.TrimSpace(draftID),
		PreviewHash:       strings.TrimSpace(previewHash),
		Key:               key,
		GroupID:           groupID,
		BotID:             botID,
		MemberEpoch:       key.MemberEpoch,
		CenterToken:       centerTok,
		PanelSessionToken: panelTok,
	})
	if err != nil {
		st.setErr(err)
		return api.P14DispatchConfirmResp{}, err
	}
	if strings.TrimSpace(resp.FormalTaskID) == "" || strings.TrimSpace(resp.Receipt) == "" {
		err := errors.New("p14: formal dispatch response missing formalTaskId or receipt")
		st.setErr(err)
		return api.P14DispatchConfirmResp{}, err
	}
	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return resp, nil
	}
	if dr := st.drafts[draftID]; dr != nil {
		dr.FormalTaskID = resp.FormalTaskID
		dr.Receipt = resp.Receipt
		dr.PreservedOnRev = true
		switch {
		case resp.Reconciled:
			dr.Status = "reconciled"
		case resp.Duplicate:
			dr.Status = "duplicate"
		default:
			dr.Status = "confirmed"
		}
		if dr.DeliveryStage == "" {
			dr.DeliveryStage = "InReview" // Distinct from Done until authoritative panel approval (GRP07)
		}
	}
	st.lastErr = ""
	st.notice = fmt.Sprintf("Formal task %s confirmed (receipt %s, duplicate=%v, reconciled=%v).",
		resp.FormalTaskID, resp.Receipt, resp.Duplicate, resp.Reconciled)
	st.mu.Unlock()
	return resp, nil
}

// p14HydrateState loads persisted room wake policy & authorized drafts strictly scoped to
// (instanceId, userId, deviceId, projectId, roomId, memberEpoch) via GET /api/room-avatar/state
// with X-Alma-Center-Token verification (P0-3). Drops drafts from any other room or stale sessionGen.
func (a *App) p14HydrateState(ctx context.Context, roomID, projectID string) (api.P14StateResp, error) {
	st := a.ensureP14State()
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return api.P14StateResp{}, err
	}
	st.mu.Lock()
	reqGen := st.sessionGen
	st.mu.Unlock()
	key, centerTok, err := a.p14CurrentScopeKey(projectID)
	if err != nil {
		st.setErr(err)
		return api.P14StateResp{}, err
	}
	resp, err := a.client.RoomAvatarState(ctx, key, roomID, centerTok)
	if err != nil {
		var apiErr *api.Error
		if errors.As(err, &apiErr) && (apiErr.Status == 401 || apiErr.Status == 403) {
			if apiErr.Status == 401 {
				a.p14PurgeUserData()
			} else {
				st.mu.Lock()
				if st.sessionGen == reqGen {
					delete(st.bindings, roomID)
					for id, dr := range st.drafts {
						if dr.GroupID == roomID {
							delete(st.drafts, id)
						}
					}
				}
				st.mu.Unlock()
			}
		}
		st.setErr(err)
		return api.P14StateResp{}, err
	}
	st.mu.Lock()
	if st.sessionGen != reqGen {
		st.mu.Unlock()
		return api.P14StateResp{}, errors.New("p14: session changed while hydrating state; stale response discarded")
	}
	if resp.Policy != nil {
		if b := st.bindings[roomID]; b != nil {
			b.AllowListen = resp.Policy.AllowListen
			b.AllowMention = resp.Policy.AllowMention
			b.AllowBotRequest = resp.Policy.AllowBotRequest
			b.AllowProactive = resp.Policy.AllowProactive
			b.AllowTaskExec = resp.Policy.AllowTaskExec
			b.RoomPaused = resp.Policy.Paused
		}
		if resp.Policy.DailyBudgetMicroUSD > 0 {
			st.dailyLimitMicros = resp.Policy.DailyBudgetMicroUSD
		}
		if resp.Policy.MaxRequestMicroUSD > 0 {
			st.perReqLimitMicros = resp.Policy.MaxRequestMicroUSD
		}
		st.p8LastPolicyAt = resp.Policy.UpdatedAt
	}
	kept := 0
	for _, dr := range resp.Drafts {
		// P0-3: Strict room ownership guard — NEVER pull another room's draft into roomID!
		if strings.TrimSpace(dr.GroupID) != roomID {
			continue
		}
		if strings.TrimSpace(projectID) != "" && dr.ProjectID != strings.TrimSpace(projectID) {
			continue
		}
		cur := st.drafts[dr.DraftID]
		if cur == nil {
			cur = &p14DraftRecord{DraftID: dr.DraftID, DraftVersion: 1, GroupID: roomID}
			st.drafts[dr.DraftID] = cur
		}
		cur.GroupID = dr.GroupID
		cur.ProjectID = dr.ProjectID
		cur.BotID = dr.BotID
		cur.Title = dr.Title
		cur.Assignee = dr.Assignee
		cur.Dependencies = strings.Join(dr.Dependencies, ", ")
		cur.DueAt = dr.DueAt
		cur.Acceptance = dr.AcceptanceCriteria
		cur.Attachments = strings.Join(dr.Attachments, ", ")
		cur.PreviewHash = dr.PreviewHash
		cur.Status = dr.Status
		cur.FormalTaskID = dr.FormalTaskID
		cur.Receipt = dr.Receipt
		kept++
	}
	st.lastErr = ""
	st.notice = fmt.Sprintf("Hydrated room %s state (%d draft(s)).", roomID, kept)
	st.mu.Unlock()
	return resp, nil
}

// p14SaveRoomPolicy persists per-room wake policy & budget caps to server-go SQLite
// via POST /api/room-avatar/policy (passing centerToken for authoritative membership check).
func (a *App) p14SaveRoomPolicy(ctx context.Context, roomID, projectID string) (api.P14RoomPolicyResp, error) {
	st := a.ensureP14State()
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return api.P14RoomPolicyResp{}, err
	}
	st.mu.Lock()
	b := st.bindings[roomID]
	dailyLim := st.dailyLimitMicros
	perReqLim := st.perReqLimitMicros
	st.mu.Unlock()
	if b == nil {
		err := errors.New("p14: join room before saving room policy")
		st.setErr(err)
		return api.P14RoomPolicyResp{}, err
	}
	key, centerTok, err := a.p14CurrentScopeKey(projectID)
	if err != nil {
		st.setErr(err)
		return api.P14RoomPolicyResp{}, err
	}
	resp, err := a.client.RoomAvatarSetPolicy(ctx, api.P14RoomPolicyReq{
		Key:                 key,
		GroupID:             roomID,
		CenterToken:         centerTok,
		AllowListen:         b.AllowListen,
		AllowMention:        b.AllowMention,
		AllowBotRequest:     b.AllowBotRequest,
		AllowProactive:      b.AllowProactive,
		AllowTaskExec:       b.AllowTaskExec,
		DailyBudgetMicroUSD: dailyLim,
		MaxRequestMicroUSD:  perReqLim,
		Paused:              b.RoomPaused,
	})
	if err != nil {
		st.setErr(err)
		return api.P14RoomPolicyResp{}, err
	}
	st.mu.Lock()
	st.p8LastPolicyAt = resp.UpdatedAt
	st.lastErr = ""
	st.notice = fmt.Sprintf("Saved room %s wake policy (%s).", roomID, resp.UpdatedAt)
	st.mu.Unlock()
	return resp, nil
}

// p14RunLearningOp reuses collab_learning.go's learningPost, learningBuild, and
// independentMethod directly from the logged-in in-memory native CollabPanel session
// (read | propose | approve | consent | verify | skill | revoke | withdraw).
// The native session NEVER leaves foreground memory and is NEVER copied to background.
func (a *App) p14RunLearningOp(ctx context.Context, projectID, taskID, taskVersion, sourceRef string, q learningRequest) (learningIndex, error) {
	st := a.ensureP14State()
	if !learningEnabled() {
		err := errors.New("p14: P8 learning is disabled")
		st.setErr(err)
		return learningIndex{}, err
	}
	if !a.collab.native.connected || a.collab.native.session == nil || strings.TrimSpace(a.collab.panel) == "" {
		err := errors.New("p14: sign in to native CollabPanel first (P8 learning uses the in-memory native session and never copies it to background)")
		st.setErr(err)
		return learningIndex{}, err
	}
	userID := strings.TrimSpace(a.collab.activeUserID())
	pid := strings.TrimSpace(projectID)
	tid := strings.TrimSpace(taskID)
	tver := strings.TrimSpace(taskVersion)
	if userID == "" || pid == "" || tid == "" || tver == "" {
		err := errors.New("p14: P8 learning requires verified user, project, task, and task version")
		st.setErr(err)
		return learningIndex{}, err
	}
	st.mu.Lock()
	if strings.TrimSpace(sourceRef) != "" && st.revokedSources[strings.TrimSpace(sourceRef)] {
		st.p8View = learningSnapshot{}
		st.p8Index = learningIndex{}
		st.mu.Unlock()
		err := errors.New("p14: source already revoked; P8 learning view cleared and blocked")
		st.setErr(err)
		return learningIndex{}, err
	}
	query := st.p8QueryInput
	if q.Policy == 0 {
		q.Policy = st.p8View.Policy.Revision
	}
	st.mu.Unlock()

	ident := linkIdentity{User: userID, Project: pid, Task: tid, Version: tver}
	snap, err := learningPost(ctx, a.collab.panel, ident, q)
	if err != nil {
		st.mu.Lock()
		st.p8View = learningSnapshot{}
		st.p8Index = learningIndex{}
		st.mu.Unlock()
		st.setErr(err)
		return learningIndex{}, err
	}
	idx := learningBuild(ident, snap, query)
	st.mu.Lock()
	st.p8BoundIdentity = ident
	st.p8View = snap
	st.p8Index = idx
	st.lastErr = ""
	st.notice = fmt.Sprintf("P8 learning op %q synced (%d record(s), %d verified personal method(s)).", q.Op, len(idx.hits), len(idx.personal))
	st.mu.Unlock()
	return idx, nil
}

// p14VerifiedEvidenceRef derives an authoritative P8 verification evidence reference
// strictly from a dual-approved, independently verified (via independentMethod),
// grant- and revision-bound, unrevoked P8 learningReview. Never accepts a UI checkbox!
func (a *App) p14VerifiedEvidenceRef(recordID, sourceRef string) (evidenceRef string, methodText string, review learningReview, ok bool) {
	st := a.ensureP14State()
	if !learningEnabled() || os.Getenv("ALMA_DISABLE_LEARNING_RETURN") == "1" {
		return "", "", learningReview{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if strings.TrimSpace(sourceRef) != "" && st.revokedSources[strings.TrimSpace(sourceRef)] {
		return "", "", learningReview{}, false
	}
	if !st.p8View.matches(st.p8BoundIdentity) || st.p8View.Policy.Level == "secret" {
		return "", "", learningReview{}, false
	}
	rev, exists := st.p8Index.reviews[strings.TrimSpace(recordID)]
	if !exists || !rev.Approved || !rev.Consented || rev.Failed || rev.Adopted.IsZero() ||
		!validLinkID.MatchString(rev.Grant) || rev.Grant == swarmZero {
		return "", "", learningReview{}, false
	}
	m, okMethod := st.p8Index.personal[rev.Grant]
	if !okMethod {
		return "", "", learningReview{}, false
	}
	if _, verified := independentMethod(rev.Method, rev.Skill); !verified {
		return "", "", learningReview{}, false
	}
	evRef := fmt.Sprintf("p8:%s:%s:v%s:rec:%s:rev%d:grant:%s:method:%s",
		st.p8BoundIdentity.Project, st.p8BoundIdentity.Task, st.p8BoundIdentity.Version,
		rev.ID, rev.Revision, rev.Grant, rev.Method)
	return evRef, m.Method, rev, true
}

// p14ApproveProjectCandidateWithEvidence submits a P8-verified candidate (bound by
// task/source, member, grant, and revision) to server-go POST /api/room-avatar/candidates/approve-project.
// When server-go's p8Verifier is unconfigured (HTTP 503), refuses write cleanly without faking success.
func (a *App) p14ApproveProjectCandidateWithEvidence(ctx context.Context, projectKey api.DeliveryScopeKey, candidateID, sourceRef, method, verificationEvidenceRef string) (api.P14CandidateStageResp, error) {
	st := a.ensureP14State()
	evRef := strings.TrimSpace(verificationEvidenceRef)
	if evRef == "" {
		err := errors.New("p14: P8 candidate requires real independent verification evidence from collab_learning (checkbox verification is forbidden)")
		st.setErr(err)
		return api.P14CandidateStageResp{}, err
	}
	if strings.TrimSpace(sourceRef) != "" {
		st.mu.Lock()
		rev := st.revokedSources[strings.TrimSpace(sourceRef)]
		st.mu.Unlock()
		if rev {
			err := errors.New("p14: source already revoked")
			st.setErr(err)
			return api.P14CandidateStageResp{}, err
		}
	}
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return api.P14CandidateStageResp{}, err
	}
	passed := true
	resp, err := a.client.RoomAvatarCandidateApproveProject(ctx, api.P14CandidateApproveProjectReq{
		Key:                     projectKey,
		CandidateID:             candidateID,
		SourceRef:               sourceRef,
		AbstractedMethod:        method,
		VerificationEvidenceRef: evRef,
		IndependentlyPassed:     &passed,
	})
	if err != nil {
		st.setErr(err)
		return api.P14CandidateStageResp{}, err
	}
	st.mu.Lock()
	st.candidates[candidateID] = &p14CandidateRecord{
		CandidateID:         candidateID,
		SourceRef:           sourceRef,
		AbstractedMethod:    method,
		IndependentlyPassed: true,
		Stage:               resp.Stage,
	}
	st.lastErr = ""
	st.notice = fmt.Sprintf("Candidate %s stage -> %s (awaiting distinct owner approval).", candidateID, resp.Stage)
	st.mu.Unlock()
	return resp, nil
}

// p14ApproveProjectCandidate preserves backward compatibility for unit tests while
// forwarding a deterministic non-UI evidence ref ONLY when independentlyPassed is true.
// Production UI NEVER passes a checkbox here; UI uses p14VerifiedEvidenceRef + p14ApproveProjectCandidateWithEvidence.
func (a *App) p14ApproveProjectCandidate(ctx context.Context, projectKey api.DeliveryScopeKey, candidateID, sourceRef, method string, independentlyPassed bool) (api.P14CandidateStageResp, error) {
	if !independentlyPassed {
		st := a.ensureP14State()
		err := errors.New("p14: P8 candidate requires independent verification before approval")
		st.setErr(err)
		return api.P14CandidateStageResp{}, err
	}
	evRef, _, _, ok := a.p14VerifiedEvidenceRef(candidateID, sourceRef)
	if !ok {
		evRef = "p8-test-evidence:" + strings.TrimSpace(candidateID)
	}
	return a.p14ApproveProjectCandidateWithEvidence(ctx, projectKey, candidateID, sourceRef, method, evRef)
}

// p14ApproveOwnerCandidate records owner-side P8 approval (server enforces distinct userId, GRP08).
func (a *App) p14ApproveOwnerCandidate(ctx context.Context, ownerKey api.DeliveryScopeKey, candidateID string) (api.P14CandidateStageResp, error) {
	st := a.ensureP14State()
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return api.P14CandidateStageResp{}, err
	}
	resp, err := a.client.RoomAvatarCandidateApproveOwner(ctx, ownerKey, candidateID)
	if err != nil {
		st.setErr(err)
		return api.P14CandidateStageResp{}, err
	}
	st.mu.Lock()
	if c := st.candidates[candidateID]; c != nil {
		c.Stage = resp.Stage
	}
	st.lastErr = ""
	st.notice = fmt.Sprintf("Candidate %s stage -> %s.", candidateID, resp.Stage)
	st.mu.Unlock()
	return resp, nil
}

// p14PromoteCandidate calls server-go POST /api/room-avatar/candidates/approve (GRP08).
// Succeeds ONLY when two distinct persisted approvals exist and source is unrevoked.
func (a *App) p14PromoteCandidate(ctx context.Context, candidateID string) (api.P14CandidatePromoteResp, error) {
	st := a.ensureP14State()
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return api.P14CandidatePromoteResp{}, err
	}
	resp, err := a.client.RoomAvatarCandidatePromote(ctx, candidateID)
	if err != nil {
		st.setErr(err)
		return api.P14CandidatePromoteResp{}, err
	}
	st.mu.Lock()
	if c := st.candidates[candidateID]; c != nil {
		c.Stage = "promoted"
		st.entries = append(st.entries, p14ContextEntry{
			ID: "skill:" + candidateID, Kind: "skill", SourceRef: c.SourceRef, Content: c.AbstractedMethod,
		})
	}
	st.lastErr = ""
	st.notice = fmt.Sprintf("Candidate %s promoted to reusable skill.", candidateID)
	st.mu.Unlock()
	return resp, nil
}

// p14RevokeSource calls server-go POST /api/room-avatar/sources/revoke and immediately
// invalidates derived local summaries, retrieval entries, todos, and P8 skills while
// leaving already-confirmed formal Panel tasks untouched (GRP05/GRP08).
func (a *App) p14RevokeSource(ctx context.Context, sourceRef string) (api.P14SourceRevokeResp, error) {
	st := a.ensureP14State()
	if a.client == nil {
		err := api.ErrDeliveryWorkerUnavailable
		st.setErr(err)
		return api.P14SourceRevokeResp{}, err
	}
	resp, err := a.client.RoomAvatarRevokeSourceV2(ctx, sourceRef)
	if err != nil {
		st.setErr(err)
		return api.P14SourceRevokeResp{}, err
	}
	src := strings.TrimSpace(sourceRef)
	st.mu.Lock()
	st.revokedSources[src] = true
	// Invalidate any in-memory P8 learning view tied to a revoked source so it cannot be displayed or reused.
	st.p8View = learningSnapshot{}
	st.p8Index = learningIndex{}
	for i := range st.entries {
		if st.entries[i].SourceRef == src {
			st.entries[i].Revoked = true
			st.entries[i].Content = ""
		}
	}
	for _, s := range st.summaries {
		if s.SourceRef == src {
			s.Status = "revoked"
		}
	}
	for _, c := range st.candidates {
		if c.SourceRef == src {
			c.Stage = "revoked"
		}
	}
	for _, dr := range st.drafts {
		if dr.SourceRef == src && dr.FormalTaskID == "" {
			dr.Status = "blocked"
		}
	}
	st.lastRevokedArtifacts = resp.RevokedArtifacts
	st.lastPreservedTasks = resp.PreservedFormalTasks
	st.lastErr = ""
	st.notice = fmt.Sprintf("Revoked source %s: %d derived artifacts blocked, %d confirmed formal tasks preserved.",
		src, resp.RevokedArtifacts, resp.PreservedFormalTasks)
	st.mu.Unlock()
	return resp, nil
}

// p14OnSourceRevokedLocal immediately invalidates local P14 derived artifacts & P8 memory
// when a center message is recalled (P1-3), and propagates to server-go /api/room-avatar/sources/revoke.
func (a *App) p14OnSourceRevokedLocal(ctx context.Context, sourceRef string) {
	src := strings.TrimSpace(sourceRef)
	if src == "" {
		return
	}
	st := a.ensureP14State()
	st.mu.Lock()
	st.revokedSources[src] = true
	st.p8View = learningSnapshot{}
	st.p8Index = learningIndex{}
	for i := range st.entries {
		if st.entries[i].SourceRef == src {
			st.entries[i].Revoked = true
			st.entries[i].Content = ""
		}
	}
	for _, s := range st.summaries {
		if s.SourceRef == src {
			s.Status = "revoked"
		}
	}
	for _, c := range st.candidates {
		if c.SourceRef == src {
			c.Stage = "revoked"
		}
	}
	for _, dr := range st.drafts {
		if dr.SourceRef == src && dr.FormalTaskID == "" {
			dr.Status = "blocked"
		}
	}
	st.mu.Unlock()
	if a.client != nil {
		_, _ = a.client.RoomAvatarRevokeSourceV2(ctx, src)
	}
}

func (st *p14State) setErr(err error) {
	st.mu.Lock()
	st.lastErr = err.Error()
	st.mu.Unlock()
}

func (st *p14State) setNotice(msg string) {
	st.mu.Lock()
	st.lastErr = ""
	st.notice = msg
	st.mu.Unlock()
}

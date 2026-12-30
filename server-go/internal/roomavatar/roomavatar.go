// Package roomavatar implements P14-01 through P14-05 project avatar policy:
// capability intersection, wake limits & cross-bot anti-loop (max 2 hops),
// billing verification without silent fallback, single shared summary lease,
// versioned draft dispatch, and P8 revocation propagation.
package roomavatar

import (
	"database/sql"
	"errors"
	"sync"
	"time"
)

const MaxCrossBotHops = 2

// Capability bitmask for explicit least-privilege intersection.
type Capability uint32

const (
	CapListen Capability = 1 << iota
	CapMention
	CapBotRequest
	CapProactive
	CapSummarize
	CapReadProject
	CapTaskExec
	CapDispatchDraft
)

// BillingSource identifies how an avatar model call is paid for.
type BillingSource string

const (
	BillingBYOK           BillingSource = "byok"
	BillingSupportedSub   BillingSource = "supported_subscription"
	BillingUnsupportedSub BillingSource = "unsupported_subscription"
	BillingUnknown        BillingSource = "unknown"
)

var (
	ErrCapabilityDenied = errors.New("roomavatar: capability denied by intersection")
	ErrLoopBlocked      = errors.New("roomavatar: cross-bot wake blocked by hop limit or duplicate root event")
	ErrBillingBlocked   = errors.New("roomavatar: billing source unsupported, exhausted, or unknown under hard cap")
	ErrSummaryClaimed   = errors.New("roomavatar: shared summary range already claimed or unknown billing")
	ErrDraftStale       = errors.New("roomavatar: draft version mismatch or invalidated")
	ErrSourceRevoked    = errors.New("roomavatar: source revoked or derived artifact invalidated")
	ErrApprovalRequired = errors.New("roomavatar: P8 memory candidate requires independent verification and dual approval")
)

// AvatarBinding ties a main Bot, project avatar, group, project, owner, and epoch.
type AvatarBinding struct {
	MainBotID       string
	ProjectAvatarID string
	GroupID         string
	ProjectID       string
	OwnerUserID     string
	MemberEpoch     int64
	RoomPaused      bool

	ProjectGrant Capability
	GroupPolicy  Capability
	RoomRole     Capability
	DeviceGrant  Capability
	LocalPolicy  Capability
}

// EffectiveCapabilities returns the strict intersection of all five layers.
// Cross-bot wake and proactive are never granted unless explicitly present in all.
func (b AvatarBinding) EffectiveCapabilities() Capability {
	if b.RoomPaused {
		return 0
	}
	return b.ProjectGrant & b.GroupPolicy & b.RoomRole & b.DeviceGrant & b.LocalPolicy
}

// Allow reports whether cap is permitted for this binding and memberEpoch.
func (b AvatarBinding) Allow(cap Capability, expectedEpoch int64) error {
	if b.MemberEpoch != expectedEpoch || b.RoomPaused {
		return ErrCapabilityDenied
	}
	if b.EffectiveCapabilities()&cap != cap {
		return ErrCapabilityDenied
	}
	return nil
}

// CrossBotRequest carries anti-loop tracking fields.
type CrossBotRequest struct {
	RootEventID     string
	ParentRequestID string
	TargetBotID     string
	Action          string
	HopCount        int
	Deadline        time.Time
}

// BillingCheck describes the owner's configured billing source for a call.
type BillingCheck struct {
	Source         BillingSource
	EstimatedCost  int64
	RemainingLimit int64
	HardCap        bool
	CostUnknown    bool
}

// ValidateBilling rejects unsupported subscriptions, exhausted limits, and
// unknown cost when a hard cap is active (no silent fallback to another source).
func ValidateBilling(b BillingCheck) error {
	switch b.Source {
	case BillingBYOK, BillingSupportedSub:
	default:
		return ErrBillingBlocked
	}
	if b.CostUnknown && b.HardCap {
		return ErrBillingBlocked
	}
	if !b.CostUnknown && b.EstimatedCost > b.RemainingLimit {
		return ErrBillingBlocked
	}
	return nil
}

// SummaryKey uniquely identifies a shared group summary job.
type SummaryKey struct {
	GroupID     string
	FromSeq     int64
	ToSeq       int64
	Revision    int64
	SummaryType string
}

type summaryLease struct {
	Key            SummaryKey
	OwnerBotID     string
	Status         string // running | done | billing_unknown
	SourceRefs     []string
	Revoked        bool
	LeaseExpiresAt time.Time
}

// Draft represents a formal task dispatch draft derived from group discussion.
type Draft struct {
	DraftID                string
	GroupID                string
	ProjectID              string
	DraftVersion           int64
	ExpectedProjectVersion int64
	SourceRefs             []string
	Confirmed              bool
	FormalTaskID           string
	IdempotencyKey         string
}

// MemoryCandidate represents a P8 long-term reusable insight candidate.
type MemoryCandidate struct {
	CandidateID         string
	SourceRefs          []string
	IndependentlyPassed bool
	ProjectApproved     bool
	UserApproved        bool
	Revoked             bool
	DerivedIDs          []string
}

// Engine coordinates P14 anti-loop, shared summaries, drafts, and P8 lineage.
type Engine struct {
	mu           sync.Mutex
	db           *sql.DB
	now          func() time.Time
	visited      map[string]bool            // rootEventID|targetBotID|action -> true
	summaries    map[SummaryKey]*summaryLease
	drafts       map[string]*Draft          // draftID -> draft
	dispatchKeys map[string]string          // idempotencyKey -> formalTaskID
	candidates   map[string]*MemoryCandidate
	revokedSrc   map[string]bool            // sourceRef -> revoked
	derivedFrom  map[string][]string        // sourceRef -> derivedIDs (summaries/candidates/skills)
	blockedIDs   map[string]bool            // invalidated derived IDs
}

// NewEngine creates an Engine.
func NewEngine(now func() time.Time) *Engine {
	if now == nil {
		now = time.Now
	}
	return &Engine{
		now:          now,
		visited:      make(map[string]bool),
		summaries:    make(map[SummaryKey]*summaryLease),
		drafts:       make(map[string]*Draft),
		dispatchKeys: make(map[string]string),
		candidates:   make(map[string]*MemoryCandidate),
		revokedSrc:   make(map[string]bool),
		derivedFrom:  make(map[string][]string),
		blockedIDs:   make(map[string]bool),
	}
}

// CheckCrossBotWake enforces hop limit <= 2, deadline, and root-event dedup.
func (e *Engine) CheckCrossBotWake(b AvatarBinding, req CrossBotRequest, expectedEpoch int64) error {
	if err := b.Allow(CapBotRequest, expectedEpoch); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if req.RootEventID == "" || req.TargetBotID == "" || req.Action == "" {
		return ErrLoopBlocked
	}
	if req.HopCount > MaxCrossBotHops {
		return ErrLoopBlocked
	}
	if !req.Deadline.IsZero() && !e.now().Before(req.Deadline) {
		return ErrLoopBlocked
	}
	key := req.RootEventID + "|" + req.TargetBotID + "|" + req.Action
	if e.visited[key] {
		return ErrLoopBlocked
	}
	e.visited[key] = true
	return nil
}

// ClaimSharedSummary grants an exclusive lease for one consenting fee-bearing
// member avatar per (groupID, fromSeq, toSeq, revision, summaryType).
// If billing is unknown on an existing lease, another bot cannot take over and
// trigger a second paid call.
func (e *Engine) ClaimSharedSummary(key SummaryKey, ownerBotID string, ttl time.Duration, sourceRefs []string, billing BillingCheck) error {
	if err := ValidateBilling(billing); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ref := range sourceRefs {
		if e.revokedSrc[ref] {
			return ErrSourceRevoked
		}
	}
	if cur, exists := e.summaries[key]; exists {
		if cur.Status == "done" || cur.Status == "billing_unknown" {
			return ErrSummaryClaimed
		}
		if cur.Status == "running" && e.now().Before(cur.LeaseExpiresAt) && cur.OwnerBotID != ownerBotID {
			return ErrSummaryClaimed
		}
	}
	sl := &summaryLease{
		Key:            key,
		OwnerBotID:     ownerBotID,
		Status:         "running",
		SourceRefs:     append([]string(nil), sourceRefs...),
		LeaseExpiresAt: e.now().Add(ttl),
	}
	e.summaries[key] = sl
	e.saveSummaryLocked(sl)
	for _, ref := range sourceRefs {
		e.derivedFrom[ref] = append(e.derivedFrom[ref], summaryID(key))
	}
	return nil
}

// MarkSummaryBillingUnknown prevents another bot from running a duplicate paid summary.
func (e *Engine) MarkSummaryBillingUnknown(key SummaryKey) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if cur := e.summaries[key]; cur != nil {
		cur.Status = "billing_unknown"
		e.saveSummaryLocked(cur)
	}
}

func summaryID(k SummaryKey) string {
	return "summary:" + k.GroupID + ":" + k.SummaryType
}

// UpsertDraft saves or revises a draft; revising increments DraftVersion and
// clears prior confirmation so stale approvals cannot dispatch.
func (e *Engine) UpsertDraft(d Draft) Draft {
	e.mu.Lock()
	defer e.mu.Unlock()
	if prev := e.drafts[d.DraftID]; prev != nil {
		d.DraftVersion = prev.DraftVersion + 1
		d.Confirmed = false
		d.FormalTaskID = prev.FormalTaskID
	} else if d.DraftVersion <= 0 {
		d.DraftVersion = 1
	}
	cp := d
	e.drafts[d.DraftID] = &cp
	e.saveDraftLocked(&cp)
	return cp
}

// ConfirmDraftDispatch confirms a specific draftVersion with an idempotencyKey.
// Stale draft versions are rejected; repeated confirmations with the same key
// return the existing formalTaskID without double-dispatching.
func (e *Engine) ConfirmDraftDispatch(draftID string, expectedVersion int64, idempotencyKey string, createFormal func(Draft) string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	d := e.drafts[draftID]
	if d == nil || d.DraftVersion != expectedVersion {
		return "", ErrDraftStale
	}
	for _, ref := range d.SourceRefs {
		if e.revokedSrc[ref] {
			return "", ErrSourceRevoked
		}
	}
	if existing, ok := e.dispatchKeys[idempotencyKey]; ok {
		return existing, nil
	}
	if d.Confirmed && d.FormalTaskID != "" {
		return d.FormalTaskID, nil
	}
	taskID := createFormal(*d)
	d.Confirmed = true
	d.FormalTaskID = taskID
	d.IdempotencyKey = idempotencyKey
	e.dispatchKeys[idempotencyKey] = taskID
	e.saveDraftLocked(d)
	return taskID, nil
}

// RegisterCandidate records a P8 memory candidate and links its provenance.
func (e *Engine) RegisterCandidate(c MemoryCandidate) {
	e.mu.Lock()
	defer e.mu.Unlock()
	cp := c
	e.candidates[c.CandidateID] = &cp
	e.saveCandidateLocked(&cp)
	for _, ref := range c.SourceRefs {
		e.derivedFrom[ref] = append(e.derivedFrom[ref], c.CandidateID)
	}
}

// PromoteCandidate enforces independent verification and dual approval (P8).
func (e *Engine) PromoteCandidate(candidateID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	c := e.candidates[candidateID]
	if c == nil || c.Revoked || e.blockedIDs[candidateID] {
		return ErrSourceRevoked
	}
	for _, ref := range c.SourceRefs {
		if e.revokedSrc[ref] {
			return ErrSourceRevoked
		}
	}
	if !c.IndependentlyPassed || !c.ProjectApproved || !c.UserApproved {
		return ErrApprovalRequired
	}
	return nil
}

// RevokeSource immediately marks a source revoked and propagates invalidation
// through all derived summaries, candidates, and downstream derived IDs.
// It never mutates already-dispatched formal panel tasks.
func (e *Engine) RevokeSource(sourceRef string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.revokedSrc[sourceRef] = true
	e.saveRevokedSourceLocked(sourceRef)
	var invalidated []string
	queue := append([]string(nil), e.derivedFrom[sourceRef]...)
	seen := make(map[string]bool)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		e.blockedIDs[id] = true
		e.saveBlockedIDLocked(id)
		invalidated = append(invalidated, id)
		if c := e.candidates[id]; c != nil {
			c.Revoked = true
			e.saveCandidateLocked(c)
			queue = append(queue, c.DerivedIDs...)
		}
	}
	for _, s := range e.summaries {
		for _, ref := range s.SourceRefs {
			if ref == sourceRef {
				s.Revoked = true
				e.saveSummaryLocked(s)
				break
			}
		}
	}
	return invalidated
}

// IsBlocked reports whether a derived artifact was invalidated by revocation.
func (e *Engine) IsBlocked(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.blockedIDs[id]
}

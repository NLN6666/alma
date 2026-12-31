package roomavatar

import (
	"errors"
	"testing"
	"time"
)

func TestPermissionIntersectionAndAntiLoop(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	e := NewEngine(func() time.Time { return now })

	b := AvatarBinding{
		MainBotID:       "null",
		ProjectAvatarID: "proj-null",
		GroupID:         "grp1",
		ProjectID:       "proj1",
		OwnerUserID:     "u1",
		MemberEpoch:     2,
		ProjectGrant:    CapListen | CapMention | CapBotRequest | CapTaskExec,
		GroupPolicy:     CapListen | CapMention | CapBotRequest,
		RoomRole:        CapListen | CapMention | CapBotRequest,
		DeviceGrant:     CapListen | CapMention | CapBotRequest,
		LocalPolicy:     CapListen | CapMention | CapBotRequest,
	}
	// TaskExec missing from group/room/device/local policies -> denied.
	if err := b.Allow(CapTaskExec, 2); !errors.Is(err, ErrCapabilityDenied) {
		t.Fatalf("expected CapTaskExec denied, got %v", err)
	}
	// Wrong epoch -> denied.
	if err := b.Allow(CapBotRequest, 1); !errors.Is(err, ErrCapabilityDenied) {
		t.Fatalf("expected wrong epoch denied, got %v", err)
	}

	req := CrossBotRequest{
		RootEventID: "root-1", TargetBotID: "bot-b", Action: "ask_field",
		HopCount: 1, Deadline: now.Add(time.Minute),
	}
	if err := e.CheckCrossBotWake(b, req, 2); err != nil {
		t.Fatalf("first wake should pass: %v", err)
	}
	// Duplicate root event + target + action blocked.
	if err := e.CheckCrossBotWake(b, req, 2); !errors.Is(err, ErrLoopBlocked) {
		t.Fatalf("duplicate wake must be blocked, got %v", err)
	}
	// Exceeding max hops blocked.
	tooDeep := CrossBotRequest{
		RootEventID: "root-2", TargetBotID: "bot-b", Action: "ask_field",
		HopCount: MaxCrossBotHops + 1, Deadline: now.Add(time.Minute),
	}
	if err := e.CheckCrossBotWake(b, tooDeep, 2); !errors.Is(err, ErrLoopBlocked) {
		t.Fatalf("hop > %d must be blocked, got %v", MaxCrossBotHops, err)
	}
}

func TestBillingAndSharedSummaryLease(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	e := NewEngine(func() time.Time { return now })

	if err := ValidateBilling(BillingCheck{Source: BillingUnsupportedSub, EstimatedCost: 10, RemainingLimit: 100}); !errors.Is(err, ErrBillingBlocked) {
		t.Fatalf("unsupported subscription must be blocked, got %v", err)
	}
	if err := ValidateBilling(BillingCheck{Source: BillingBYOK, CostUnknown: true, HardCap: true}); !errors.Is(err, ErrBillingBlocked) {
		t.Fatalf("unknown cost under hard cap must be blocked, got %v", err)
	}

	k := SummaryKey{GroupID: "grp1", FromSeq: 1, ToSeq: 50, Revision: 1, SummaryType: "public"}
	okBill := BillingCheck{Source: BillingBYOK, EstimatedCost: 10, RemainingLimit: 100, HardCap: true}
	if err := e.ClaimSharedSummary(k, "bot-a", time.Minute, []string{"msg:1"}, okBill); err != nil {
		t.Fatalf("bot-a claim failed: %v", err)
	}
	// Second bot cannot claim same range while active.
	if err := e.ClaimSharedSummary(k, "bot-b", time.Minute, []string{"msg:1"}, okBill); !errors.Is(err, ErrSummaryClaimed) {
		t.Fatalf("bot-b should not steal active summary lease, got %v", err)
	}
	// After billing_unknown, even lease expiry does not let another bot double-pay.
	e.MarkSummaryBillingUnknown(k)
	now = now.Add(2 * time.Minute)
	if err := e.ClaimSharedSummary(k, "bot-b", time.Minute, []string{"msg:1"}, okBill); !errors.Is(err, ErrSummaryClaimed) {
		t.Fatalf("billing_unknown must block second paid summary, got %v", err)
	}
}

func TestDraftDispatchAndP8RevocationPropagation(t *testing.T) {
	e := NewEngine(nil)
	d1 := e.UpsertDraft(Draft{DraftID: "d1", GroupID: "grp1", ProjectID: "p1", SourceRefs: []string{"msg:10"}})
	d2 := e.UpsertDraft(Draft{DraftID: "d1", GroupID: "grp1", ProjectID: "p1", SourceRefs: []string{"msg:10"}})
	if d2.DraftVersion != d1.DraftVersion+1 {
		t.Fatalf("expected version bump: d1=%d d2=%d", d1.DraftVersion, d2.DraftVersion)
	}
	if _, err := e.ConfirmDraftDispatch("d1", d1.DraftVersion, "k1", func(Draft) string { return "task-1" }); !errors.Is(err, ErrDraftStale) {
		t.Fatalf("stale draft version must fail, got %v", err)
	}
	dispatches := 0
	t1, err := e.ConfirmDraftDispatch("d1", d2.DraftVersion, "k2", func(Draft) string {
		dispatches++
		return "task-formal-1"
	})
	if err != nil || t1 != "task-formal-1" {
		t.Fatalf("dispatch failed: %s %v", t1, err)
	}
	t2, err := e.ConfirmDraftDispatch("d1", d2.DraftVersion, "k2", func(Draft) string {
		dispatches++
		return "task-formal-2"
	})
	if err != nil || t2 != t1 || dispatches != 1 {
		t.Fatalf("duplicate confirm should be idempotent: t2=%s dispatches=%d err=%v", t2, dispatches, err)
	}

	// P8 candidate requires independent verification AND dual approval.
	e.RegisterCandidate(MemoryCandidate{
		CandidateID:         "cand-1",
		SourceRefs:          []string{"msg:10"},
		IndependentlyPassed: true,
		ProjectApproved:     true,
		UserApproved:        false,
		DerivedIDs:          []string{"skill-note-1"},
	})
	if err := e.PromoteCandidate("cand-1"); !errors.Is(err, ErrApprovalRequired) {
		t.Fatalf("single approval must fail, got %v", err)
	}
	e.candidates["cand-1"].UserApproved = true
	if err := e.PromoteCandidate("cand-1"); err != nil {
		t.Fatalf("dual approved candidate should promote: %v", err)
	}

	// Revoking source propagates to candidate and derived skill note.
	inv := e.RevokeSource("msg:10")
	if len(inv) < 2 || !e.IsBlocked("cand-1") || !e.IsBlocked("skill-note-1") {
		t.Fatalf("revocation did not propagate: invalidated=%v", inv)
	}
	if err := e.PromoteCandidate("cand-1"); !errors.Is(err, ErrSourceRevoked) {
		t.Fatalf("revoked candidate must not promote, got %v", err)
	}
	// Already dispatched formal task remains recorded.
	if e.drafts["d1"].FormalTaskID != "task-formal-1" {
		t.Fatal("revocation must not unilaterally cancel already-dispatched formal task")
	}
}

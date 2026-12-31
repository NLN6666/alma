package delivery

import (
	"errors"
	"testing"
	"time"
)

// CEN01-CEN07: Offline verification of P13 identity, Gitea binding conflict, device discovery,
// targeted invites, multi-device presence, center-hosted messages/recall/epoch, and center-down degradation.
func TestP13IdentityInvitesAndCenterGroup(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	// CEN01: Local-only startup -> zero device registration & zero upload; sign in -> sign out keeps local history.
	id := NewLocalOnlyIdentity(42)
	if !id.LocalOnly || len(id.Devices) != 0 || id.UploadedCount != 0 || id.LocalHistoryCount != 42 {
		t.Fatalf("CEN01 local-only invariant violated: %+v", id)
	}
	if err := id.SignIn("https://panel.invalid/", "acct-1", "alice"); err != nil {
		t.Fatal(err)
	}
	if id.UploadedCount != 0 {
		t.Fatal("CEN01 sign-in must not upload personal history")
	}

	// CEN02: Gitea binding conflict rejected (immutable ID), unverified binding rejected, single-device revoke isolated.
	if err := id.BindGitea(GiteaBinding{InstanceURL: "https://gitea.invalid", UserID: "101", Username: "alice", Verified: false}); !errors.Is(err, ErrUnverifiedBinding) {
		t.Fatalf("expected ErrUnverifiedBinding, got %v", err)
	}
	if err := id.BindGitea(GiteaBinding{InstanceURL: "https://gitea.invalid", UserID: "101", Username: "alice", Verified: true}); err != nil {
		t.Fatal(err)
	}
	if err := id.BindGitea(GiteaBinding{InstanceURL: "https://gitea.invalid", UserID: "999", Username: "alice", Verified: true}); !errors.Is(err, ErrGiteaBindingConflict) {
		t.Fatalf("same username with different Gitea userId must conflict, got %v", err)
	}
	_ = id.HeartbeatDevice(RegisteredDevice{DeviceID: "pc-1", AccountID: "acct-1", Kind: DeviceDesktopExecutor, SessionGeneration: 2, LastHeartbeatAt: now, ExpiresAt: now.Add(45 * time.Second), Discoverable: true, AllowedProjects: []string{"proj-1"}}, now)
	_ = id.HeartbeatDevice(RegisteredDevice{DeviceID: "phone-1", AccountID: "acct-1", Kind: DeviceMobileClient, SessionGeneration: 2, LastHeartbeatAt: now, ExpiresAt: now.Add(45 * time.Second)}, now)
	if !id.RevokeDevice("pc-1") {
		t.Fatal("expected single device revoke to succeed")
	}
	if id.Devices["phone-1"].Revoked {
		t.Fatal("revoking pc-1 must not revoke phone-1")
	}

	// CEN04: Phone online while executor device offline + delayed old-gateway heartbeat rejected!
	pres := id.PresenceSummary(now, false)
	if pres.StatusCode != "phone_online_exec_offline" {
		t.Fatalf("expected phone_online_exec_offline, got %+v", pres)
	}
	if err := id.HeartbeatDevice(RegisteredDevice{DeviceID: "phone-1", AccountID: "acct-1", Kind: DeviceMobileClient, SessionGeneration: 1, LastHeartbeatAt: now.Add(-10 * time.Second)}, now); !errors.Is(err, ErrStaleHeartbeat) {
		t.Fatalf("stale generation heartbeat must be rejected, got %v", err)
	}

	// CEN03: Authorized device discovery & targeted invite (idempotent accept, reject, expire, no auto-bot).
	disc := DiscoverDevices([]RegisteredDevice{
		{DeviceID: "d-ok", AccountID: "acct-2", Discoverable: true, AllowedProjects: []string{"proj-1"}, ExpiresAt: now.Add(time.Minute), AvatarUnavailable: "budget_exhausted"},
		{DeviceID: "d-other", AccountID: "acct-3", Discoverable: true, AllowedProjects: []string{"proj-9"}, ExpiresAt: now.Add(time.Minute)},
	}, "", "proj-1", now)
	if len(disc) != 1 || disc[0].DeviceID != "d-ok" || disc[0].AvatarUnavailable != "" {
		t.Fatalf("discovery leaked unauthorized device or private reason: %+v", disc)
	}

	grp := NewCenterGroupStore("room-1", "proj-1")
	_ = grp.CreateInvite(DeviceInvite{InviteID: "inv-1", InviterAccountID: "acct-org", TargetAccountID: "acct-2", TargetDeviceID: "d-ok", VisibleHistoryStart: 2, ExpiresAt: now.Add(time.Hour), IncludeBot: true})
	if grp.Invites["inv-1"].IncludeBot {
		t.Fatal("invite must never auto-include Bot")
	}
	m1, err := grp.AcceptInvite("inv-1", "acct-2", "d-ok", now)
	if err != nil {
		t.Fatal(err)
	}
	m1Dup, err := grp.AcceptInvite("inv-1", "acct-2", "d-ok", now)
	if err != nil || m1Dup.MemberEpoch != m1.MemberEpoch {
		t.Fatalf("repeated accept must be idempotent: %+v vs %+v (%v)", m1, m1Dup, err)
	}
	// Other device under same account has NO automatic access.
	if _, err := grp.PostMessage("acct-2", "d-other-device", m1.MemberEpoch, "cm-x", "hi", now); !errors.Is(err, ErrStaleMemberEpoch) {
		t.Fatalf("uninvited sibling device must be denied, got %v", err)
	}
	// Expired invite rejected.
	_ = grp.CreateInvite(DeviceInvite{InviteID: "inv-exp", InviterAccountID: "acct-org", TargetAccountID: "acct-3", TargetDeviceID: "d-3", ExpiresAt: now.Add(-time.Second)})
	if _, err := grp.AcceptInvite("inv-exp", "acct-3", "d-3", now); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("expired invite must fail, got %v", err)
	}

	// CEN05 + CEN06: Organizer offline; remaining members post with seq + dedup; recall omitted;
	// member removal & rejoin yields new epoch; separate read cursor vs delivery receipt.
	_ = grp.CreateInvite(DeviceInvite{InviteID: "inv-2", InviterAccountID: "acct-org", TargetAccountID: "acct-3", TargetDeviceID: "d-3", VisibleHistoryStart: 1, ExpiresAt: now.Add(time.Hour)})
	m2, err := grp.AcceptInvite("inv-2", "acct-3", "d-3", now)
	if err != nil {
		t.Fatal(err)
	}
	msg1, err := grp.PostMessage("acct-3", "d-3", m2.MemberEpoch, "cm-1", "early before visible start", now)
	if err != nil || msg1.Seq != 1 {
		t.Fatalf("msg1 failed: %+v %v", msg1, err)
	}
	msg2, err := grp.PostMessage("acct-3", "d-3", m2.MemberEpoch, "cm-2", "visible message", now)
	if err != nil || msg2.Seq != 2 {
		t.Fatalf("msg2 failed: %+v %v", msg2, err)
	}
	// Duplicate clientMessageId returns exact same seq (CEN05).
	msg2Dup, err := grp.PostMessage("acct-3", "d-3", m2.MemberEpoch, "cm-2", "visible message", now)
	if err != nil || msg2Dup.Seq != 2 {
		t.Fatalf("duplicate clientMessageId must dedup: %+v %v", msg2Dup, err)
	}
	msg3, _ := grp.PostMessage("acct-3", "d-3", m2.MemberEpoch, "cm-3", "to be recalled", now)
	grp.RecallMessage(msg3.Seq, "acct-3")

	caught, _, err := grp.CatchUp("acct-2", "d-ok", m1.MemberEpoch, 0)
	if err != nil || len(caught) != 1 || caught[0].Seq != 2 {
		t.Fatalf("catch-up must respect VisibleHistoryStart=2 and omit recalled seq=3: %+v %v", caught, err)
	}
	if read := grp.AdvanceReadCursor("acct-2", 2); read != 2 {
		t.Fatalf("read cursor = %d, want 2", read)
	}
	grp.RemoveMember("acct-2", "d-ok")
	if _, _, err := grp.CatchUp("acct-2", "d-ok", m1.MemberEpoch, 0); !errors.Is(err, ErrStaleMemberEpoch) {
		t.Fatalf("removed member epoch must be rejected, got %v", err)
	}

	// CEN07 + CEN01 signout: Center disconnected shows unknown with last sync; signout preserves local history.
	id.CenterConnected = false
	presDown := id.PresenceSummary(now, false)
	if presDown.StatusCode != "center_disconnected" || presDown.LastSyncAt == "" {
		t.Fatalf("center disconnect must show center_disconnected + lastSyncAt: %+v", presDown)
	}
	id.SignOut()
	if !id.LocalOnly || id.LocalHistoryCount != 42 {
		t.Fatalf("sign out must preserve local personal history: %+v", id)
	}
}

// GRP01-GRP09: Offline verification of P14 project avatar isolation, cross-bot hop guard,
// billing capability checks, single-owner shared summary, versioned draft formal dispatch,
// and 3-tier memory revocation cascade + P8 dual approval.
func TestP14RoomAvatarBillingDispatchAndMemory(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	// GRP01 + GRP05 + GRP08: Isolation, cross-room visibility, revocation cascade, old-backup block, P8 dual approval.
	mem := NewMemoryFlowRegistry()
	_ = mem.Put(MemoryEntry{
		EntryID: "m-restricted", ScopeKind: MemoryRoomShared, OwnerAccountID: "u1", ProjectID: "proj-a",
		RoomIDs: []string{"room-restricted"}, MemberEpoch: 2, SourceRefs: []string{"msg-secret-1"},
		DerivedIDs: []string{"m-derived-skill"}, Content: "secret marker",
	})
	_ = mem.Put(MemoryEntry{
		EntryID: "m-derived-skill", ScopeKind: MemoryPersonalLongTermCand, OwnerAccountID: "u1", ProjectID: "proj-a",
		SourceRefs: []string{"msg-secret-1"}, Content: "Check field manifest before exporting metrics",
		ContainsIdentifiers: false, IndependentlyVerified: true, ApprovalVersion: 1,
		ProjectApprovedVersion: 1, PersonalApprovedVersion: 0, // single approval only!
	})
	// Unauthorized room reader -> false (zero leak, GRP01).
	if mem.CanRead("m-restricted", "u2", map[string]int64{"room-open": 2}, map[string]bool{"proj-a": true}) {
		t.Fatal("GRP01: unauthorized room reader must not read restricted room memory")
	}
	// Single-approved P8 candidate -> blocked (GRP08).
	if mem.CanRead("m-derived-skill", "u1", nil, map[string]bool{"proj-a": true}) {
		t.Fatal("GRP08: single-approved long-term candidate must NOT be readable")
	}
	// Dual approval on exact version -> readable!
	e := mem.Entries["m-derived-skill"]
	e.PersonalApprovedVersion = 1
	mem.Entries["m-derived-skill"] = e
	if !mem.CanRead("m-derived-skill", "u1", nil, map[string]bool{"proj-a": true}) {
		t.Fatal("GRP08: independently verified & dual-approved candidate should be readable")
	}
	// Source recall cascades invalidation to BOTH original and derived skill (GRP05 / GRP08)!
	inv := mem.RevokeSource("msg-secret-1", "message_recalled")
	if len(inv) != 2 || mem.CanRead("m-derived-skill", "u1", nil, map[string]bool{"proj-a": true}) {
		t.Fatalf("GRP05/GRP08: recall must cascade to derived entries: %v", inv)
	}
	// Old backup restore of revoked source stays revoked (GRP05).
	_ = mem.Put(MemoryEntry{EntryID: "m-resurrected", ScopeKind: MemoryRoomShared, OwnerAccountID: "u1", ProjectID: "proj-a", RoomIDs: []string{"room-open"}, SourceRefs: []string{"msg-secret-1"}})
	if !mem.Entries["m-resurrected"].Revoked {
		t.Fatal("GRP05: restoring backup with revoked source must remain revoked")
	}

	// GRP02: Per-bot approval, default cross-bot disabled, max 2 hops, root dedup, no broadcast loop.
	pol := DefaultRoomWakePolicy("room-open")
	guard := NewCrossBotGuard()
	if ok, _, _ := guard.Evaluate(pol, CrossBotRequest{RootEventID: "ev1", ParentReqID: "p1", RequesterID: "u1", TargetBotID: "bot-b", Action: "speak", HopCount: 1, HumanApproved: true}, now); ok {
		t.Fatal("GRP02: cross-bot requests must be disabled by default")
	}
	pol.AllowBotRequest = true
	if ok, _, _ := guard.Evaluate(pol, CrossBotRequest{RootEventID: "ev1", ParentReqID: "p1", RequesterID: "u1", TargetBotID: "bot-b", Action: "speak", HopCount: 1, HumanApproved: false}, now); ok {
		t.Fatal("GRP02: per-bot confirmation must be enforced")
	}
	if ok, _, _ := guard.Evaluate(pol, CrossBotRequest{RootEventID: "ev1", ParentReqID: "p1", RequesterID: "u1", TargetBotID: "bot-b", Action: "speak", HopCount: 1, HumanApproved: true}, now); !ok {
		t.Fatal("GRP02: valid approved 1-hop request should succeed")
	}
	// Duplicate root event + target + action denied.
	if ok, _, _ := guard.Evaluate(pol, CrossBotRequest{RootEventID: "ev1", ParentReqID: "p1", RequesterID: "u1", TargetBotID: "bot-b", Action: "speak", HopCount: 1, HumanApproved: true}, now); ok {
		t.Fatal("GRP02: duplicate root-event action must be denied")
	}
	// Over hop limit reports once only.
	ok3, rep1, _ := guard.Evaluate(pol, CrossBotRequest{RootEventID: "ev2", ParentReqID: "p2", RequesterID: "u1", TargetBotID: "bot-c", Action: "speak", HopCount: 3, HumanApproved: true}, now)
	_, rep2, _ := guard.Evaluate(pol, CrossBotRequest{RootEventID: "ev2", ParentReqID: "p3", RequesterID: "u1", TargetBotID: "bot-d", Action: "speak", HopCount: 3, HumanApproved: true}, now)
	if ok3 || !rep1 || rep2 {
		t.Fatalf("GRP02: over-hop limit must reject and report exactly once: ok=%v rep1=%v rep2=%v", ok3, rep1, rep2)
	}

	// GRP03: Billing capability checks (BYOK ok, unsupported sub blocked, unknown cost vs hard cap blocked).
	if ok, _ := CheckBillingCapability(BillingCheckInput{OwnerAccountID: "u1", Source: BillingBYOK, ProviderSupported: true, EstimatedCostMicros: 100, HardCapMicros: 500}); !ok {
		t.Fatal("GRP03: valid BYOK within budget should be allowed")
	}
	if ok, _ := CheckBillingCapability(BillingCheckInput{OwnerAccountID: "u1", Source: BillingUnsupportedSub, ProviderSupported: false}); ok {
		t.Fatal("GRP03: unsupported subscription must be blocked")
	}
	if ok, _ := CheckBillingCapability(BillingCheckInput{OwnerAccountID: "u1", Source: BillingBYOK, ProviderSupported: true, CostUnknown: true, HardCapMicros: 500}); ok {
		t.Fatal("GRP03: unknown cost must be blocked against hard cap")
	}

	// GRP04: Single-owner shared summary + billing_unknown prevents second paid attempt.
	sum := NewSharedSummaryCoordinator()
	if ok, _ := sum.TryClaim("room-open:1-50:v1:digest", "u1", "d1", false, now, time.Minute); ok {
		t.Fatal("GRP04: non-consenting member must not claim summary")
	}
	if ok, _ := sum.TryClaim("room-open:1-50:v1:digest", "u1", "d1", true, now, time.Minute); !ok {
		t.Fatal("GRP04: consenting owner should claim summary")
	}
	if ok, _ := sum.TryClaim("room-open:1-50:v1:digest", "u2", "d2", true, now, time.Minute); ok {
		t.Fatal("GRP04: second owner must not double-claim active summary")
	}
	sum.MarkBillingUnknown("room-open:1-50:v1:digest")
	if ok, _ := sum.TryClaim("room-open:1-50:v1:digest", "u2", "d2", true, now.Add(2*time.Minute), time.Minute); ok {
		t.Fatal("GRP04: billing_unknown must block second paid run even after lease expiry")
	}

	// GRP06: Draft revision invalidates stale confirmation; repeated confirmation creates once; mapped GoalTask blocks private bot.
	dm := NewDraftDispatchManager()
	d1 := dm.SaveOrRevise(RoomTaskDraft{DraftID: "dr-1", RoomID: "room-open", ProjectID: "proj-a", Title: "Add macro_f1", AssigneeID: "u1", SourceMessageRefs: []string{"m1"}})
	d2 := dm.SaveOrRevise(RoomTaskDraft{DraftID: "dr-1", RoomID: "room-open", ProjectID: "proj-a", Title: "Add macro_f1 + seed", AssigneeID: "u1", SourceMessageRefs: []string{"m1", "m2"}})
	if d1.DraftVersion != 1 || d2.DraftVersion != 2 {
		t.Fatalf("expected versions 1 and 2, got %d and %d", d1.DraftVersion, d2.DraftVersion)
	}
	createdCalls := 0
	createFn := func(RoomTaskDraft) (string, string, error) {
		createdCalls++
		return "task-formal-1", "https://panel.invalid/projects/proj-a/tasks?task=task-formal-1", nil
	}
	// Stale v1 confirmation rejected!
	if _, _, err := dm.ConfirmAndDispatch("dr-1", 1, "op-disp-1", true, createFn); err == nil {
		t.Fatal("GRP06: stale draft version confirmation must fail")
	}
	// Valid v2 confirmation creates once; repeated v2 confirmation returns same node without creating twice!
	disp1, created1, err := dm.ConfirmAndDispatch("dr-1", 2, "op-disp-2", true, createFn)
	disp2, created2, err2 := dm.ConfirmAndDispatch("dr-1", 2, "op-disp-2", true, createFn)
	if err != nil || err2 != nil || !created1 || created2 || createdCalls != 1 || disp1.DispatchedTaskID != disp2.DispatchedTaskID {
		t.Fatalf("GRP06: dispatch idempotency failed: createdCalls=%d disp1=%+v disp2=%+v", createdCalls, disp1, disp2)
	}
	if dm.AllowPrivateBotForTask("task-formal-1") {
		t.Fatal("GRP06: formally mapped task must block duplicate private-bot execution")
	}
}

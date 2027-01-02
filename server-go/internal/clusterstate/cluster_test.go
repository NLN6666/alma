package clusterstate

import (
	"errors"
	"testing"
	"time"
)

func TestLocalOnlyAndIdentityBindingConflicts(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	s := NewStore(func() time.Time { return now })

	if _, err := s.BindIdentity(IdentityBinding{AlmaUserID: "a1", PanelInstance: "p", PanelUserID: "u1"}); !errors.Is(err, ErrLocalOnlyMode) {
		t.Fatalf("expected ErrLocalOnlyMode by default, got %v", err)
	}
	s.SetLocalOnly(false)

	code, err := s.IssueExchangeCode("alma", "alma://cb", "p", "u1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConsumeExchangeCode(code.Code, "other", "alma://cb"); !errors.Is(err, ErrCodeInvalid) {
		t.Fatalf("wrong audience must fail, got %v", err)
	}
	if _, err := s.ConsumeExchangeCode(code.Code, "alma", "alma://cb"); err != nil {
		t.Fatalf("valid consume failed: %v", err)
	}
	if _, err := s.ConsumeExchangeCode(code.Code, "alma", "alma://cb"); !errors.Is(err, ErrCodeInvalid) {
		t.Fatalf("second consume must fail, got %v", err)
	}

	if _, err := s.BindIdentity(IdentityBinding{
		AlmaUserID: "a1", PanelInstance: "p", PanelUserID: "u1",
		GiteaInstance: "g1", GiteaUserID: "100", GiteaUsername: "alice",
	}); err != nil {
		t.Fatal(err)
	}
	// Matching Gitea username with different stable ID must conflict.
	if _, err := s.BindIdentity(IdentityBinding{
		AlmaUserID: "a2", PanelInstance: "p", PanelUserID: "u2",
		GiteaInstance: "g1", GiteaUserID: "200", GiteaUsername: "alice",
	}); !errors.Is(err, ErrBindingConflict) {
		t.Fatalf("expected ErrBindingConflict, got %v", err)
	}
}

func TestDevicesInvitesHeartbeatAndCenterDegradation(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	s := NewStore(func() time.Time { return now })
	s.SetLocalOnly(false)

	if _, err := s.RegisterDevice("dev-pc", "u1", "org1", "r1", "gw1", []string{"projA"}, true, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterDevice("dev-hidden", "u2", "org1", "r2", "gw1", []string{"projA"}, false, 1); err != nil {
		t.Fatal(err)
	}
	found := s.DiscoverDevices("org1", "projA")
	if len(found) != 1 || found[0].DeviceID != "dev-pc" {
		t.Fatalf("discovery leaked or missed device: %+v", found)
	}

	// Stale gateway heartbeat rejected.
	if err := s.Heartbeat("dev-pc", "gw-old", 1); !errors.Is(err, ErrStaleHeartbeat) {
		t.Fatalf("expected ErrStaleHeartbeat, got %v", err)
	}

	// Center offline reports unknown, never misreports active offline.
	s.SetCenterHealth(CenterOffline)
	st, _ := s.PresenceStatus("dev-pc")
	if st != "unknown" {
		t.Fatalf("expected unknown while center offline, got %s", st)
	}
	s.SetCenterHealth(CenterOnline)

	// TTL expiration transitions to offline.
	now = now.Add(PresenceTTL + time.Second)
	st, _ = s.PresenceStatus("dev-pc")
	if st != "offline" {
		t.Fatalf("expected offline after TTL, got %s", st)
	}
}

func TestMessagesCatchUpReceiptsAndEpochRevocation(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	s := NewStore(func() time.Time { return now })
	s.SetLocalOnly(false)

	inv, err := s.CreateInvite(Invite{
		InviteID: "inv1", GroupID: "grp1", SenderUserID: "lead",
		TargetUserID: "u1", TargetDeviceID: "d1", HistoryFromSeq: 2, ExpiresAt: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptInvite(inv.InviteID, "u1", "wrong-device"); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("wrong device accept must fail, got %v", err)
	}
	m1, err := s.AcceptInvite(inv.InviteID, "u1", "d1")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := s.AcceptInvite(inv.InviteID, "u1", "d1")
	if err != nil || m1.MemberEpoch != m2.MemberEpoch {
		t.Fatalf("duplicate accept should be idempotent: m1=%+v m2=%+v err=%v", m1, m2, err)
	}

	msg1, rcpt1, err := s.AppendMessage("grp1", "u1", "d1", "cm1", "first")
	if err != nil || rcpt1 != ReceiptCenterAccepted || msg1.Seq != 1 {
		t.Fatalf("append1 failed: msg=%+v rcpt=%s err=%v", msg1, rcpt1, err)
	}
	msg1Dup, _, err := s.AppendMessage("grp1", "u1", "d1", "cm1", "first")
	if err != nil || msg1Dup.Seq != msg1.Seq {
		t.Fatalf("duplicate append should return same seq: %+v err=%v", msg1Dup, err)
	}
	_, _, _ = s.AppendMessage("grp1", "u1", "d1", "cm2", "second")
	_, _, _ = s.AppendMessage("grp1", "u1", "d1", "cm3", "third")
	s.RecallMessage("grp1", 2)

	cu, err := s.CatchUp("grp1", "u1", "d1", m1.MemberEpoch, 0)
	if err != nil {
		t.Fatal(err)
	}
	// HistoryFromSeq=2 hides seq 1; recall hides seq 2; only seq 3 remains.
	if len(cu.Messages) != 1 || cu.Messages[0].Seq != 3 {
		t.Fatalf("unexpected catch-up messages: %+v", cu.Messages)
	}

	// Delivered and read cursors advance separately and never regress.
	del, _ := s.AdvanceDelivered("grp1", "u1", "d1", 3)
	rd, _ := s.AdvanceRead("grp1", "u1", "d1", 2)
	rd2, _ := s.AdvanceRead("grp1", "u1", "d1", 1)
	if del != 3 || rd != 2 || rd2 != 2 {
		t.Fatalf("cursor mismatch: del=%d rd=%d rd2=%d", del, rd, rd2)
	}

	// Removal bumps epoch and blocks old-epoch catch-up.
	s.RemoveMember("grp1", "u1", "d1")
	if _, err := s.CatchUp("grp1", "u1", "d1", m1.MemberEpoch, 0); !errors.Is(err, ErrNotMember) {
		t.Fatalf("removed member must be blocked, got %v", err)
	}
}

package deliveryauth

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionSSEAndDegradedPolling(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	k := ScopeKey{InstanceID: "inst1", UserID: "u1", ProjectID: "p1", DeviceID: "d1", MemberEpoch: 1}

	mcpOnly := ProjectSession{
		SessionRef: "mcp-1",
		Kind:       SessionMCPTokenOnly,
		Scope:      k,
		AllowSSE:   true, // even if mis-flagged, MCP token cannot open SSE
		AllowRead:  true,
		ExpiresAt:  now.Add(time.Hour),
	}
	if mcpOnly.CanAccessSSE(now) {
		t.Fatal("MCP-only token must never be accepted for project SSE")
	}
	mode, interval := DecideStreamMode(mcpOnly, true, now)
	if mode != StreamDegradedPolling || interval != MaxDegradedPollInterval {
		t.Fatalf("got mode=%s interval=%v, want degraded_polling/70s", mode, interval)
	}

	cookieRef := ProjectSession{
		SessionRef: "cookie-1",
		Kind:       SessionCookieRef,
		Scope:      k,
		AllowSSE:   true,
		AllowRead:  true,
		ExpiresAt:  now.Add(time.Hour),
	}
	if mode, _ := DecideStreamMode(cookieRef, true, now); mode != StreamNone {
		t.Fatalf("cookie ref must be rejected, got %s", mode)
	}

	renewable := ProjectSession{
		SessionRef: "proj-1",
		Kind:       SessionRenewableProject,
		Scope:      k,
		AllowSSE:   true,
		AllowRead:  true,
		AllowWrite: true,
		Renewable:  true,
		ExpiresAt:  now.Add(time.Hour),
	}
	if mode, _ := DecideStreamMode(renewable, true, now); mode != StreamSSE {
		t.Fatalf("expected SSE, got %s", mode)
	}
	if mode, _ := DecideStreamMode(renewable, false, now); mode != StreamDegradedPolling {
		t.Fatalf("expected degraded_polling when SSE down, got %s", mode)
	}
}

func TestModesLeavePolicyRevocationAndRestartPersistence(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "auth.json")
	c, err := OpenController(path, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	k := ScopeKey{InstanceID: "inst1", UserID: "u1", ProjectID: "p1", DeviceID: "d1", MemberEpoch: 1}

	st, err := c.RegisterScope(k, "grant-1", "", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode != ModeObserve || st.LeavePolicy != LeavePause {
		t.Fatalf("missing fields must default to observe/pause, got %s/%s", st.Mode, st.LeavePolicy)
	}

	// Unconfirmed upgrade must fail.
	if _, err := c.RegisterScope(k, "grant-1", ModeAssist, LeaveContinueClaimed, false, false); !errors.Is(err, ErrModeUpgradeDenied) {
		t.Fatalf("expected ErrModeUpgradeDenied, got %v", err)
	}
	st, err = c.RegisterScope(k, "grant-1", ModeAssist, LeaveContinueClaimed, false, true)
	if err != nil {
		t.Fatal(err)
	}
	gen, err := c.BindSession(k, ProjectSession{
		SessionRef: "proj-1",
		Kind:       SessionRenewableProject,
		AllowSSE:   true,
		AllowRead:  true,
		AllowWrite: true,
		Renewable:  true,
		ExpiresAt:  now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if gen <= st.Generation {
		t.Fatal("expected BindSession to bump generation")
	}

	// Foreground then leave with LeaveContinueClaimed: freezes claimed set.
	if err := c.UpdateForeground(k, "win-1", true, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateForeground(k, "win-1", false, []string{"task-claimed"}); err != nil {
		t.Fatal(err)
	}
	if err := c.AuthorizeAction(k, gen, "continue_claimed", "task-claimed", false); err != nil {
		t.Fatalf("expected claimed task allowed: %v", err)
	}
	if err := c.AuthorizeAction(k, gen, "claim", "task-new", false); !errors.Is(err, ErrPaused) {
		t.Fatalf("expected new claim paused on continue_claimed, got %v", err)
	}
	if err := c.AuthorizeAction(k, gen, "external_delivery", "task-claimed", false); err == nil {
		t.Fatal("expected assist mode to block unapproved external_delivery")
	}
	if err := c.AuthorizeAction(k, gen, "continue_claimed", "task-claimed", true); !errors.Is(err, ErrPaused) {
		t.Fatalf("expected lock screen to pause when LockScreenAllow=false, got %v", err)
	}

	// Offline local revocation persists across restart.
	if err := c.RevokeLocal(k, "user_revoked_offline"); err != nil {
		t.Fatal(err)
	}
	c2, err := OpenController(path, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if err := c2.AuthorizeAction(k, gen+1, "local_write", "task-claimed", false); !errors.Is(err, ErrRevoked) {
		t.Fatalf("expected ErrRevoked after reload, got %v", err)
	}
}

func TestBudgetReservationUnknownCostStaysHeld(t *testing.T) {
	c, err := OpenController(filepath.Join(t.TempDir(), "budget.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetBudget("u1", "openai", "2026-12-30", 100); err != nil {
		t.Fatal(err)
	}
	if err := c.Reserve("op-1", "u1", "openai", "2026-12-30", 70); err != nil {
		t.Fatal(err)
	}
	if err := c.MarkCostUnknown("op-1"); err != nil {
		t.Fatal(err)
	}
	if err := c.Reserve("op-2", "u1", "openai", "2026-12-30", 40); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("expected ErrBudgetExhausted while op-1 unknown_held, got %v", err)
	}
	if err := c.Settle("op-1", 20); err != nil {
		t.Fatal(err)
	}
	if err := c.Reserve("op-2", "u1", "openai", "2026-12-30", 40); err != nil {
		t.Fatalf("expected op-2 allowed after settling op-1 to 20, got %v", err)
	}
}

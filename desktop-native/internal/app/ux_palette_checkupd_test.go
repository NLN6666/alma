package app

import "testing"

// After T3Code #31957: the palette's Check for Updates checks, rather
// than only opening About for the button to be pressed.
func TestPaletteCheckForUpdatesChecks(t *testing.T) {
	a, _ := liveApp()
	// A window posts the check result after the current action. Without a
	// queue the disabled updater can finish on the worker before we assert.
	p := &z5Pump{ch: make(chan func(), 16)}
	a.post = func(fn func()) { p.ch <- fn }
	old, prev := aboutUpdatesEnabled, aboutUpd
	defer func() { aboutUpdatesEnabled, aboutUpd = old, prev }()
	aboutUpdatesEnabled = func() bool { return true }
	aboutUpd = aboutUpdate{status: "update-downloaded", version: "9.9.9"}
	a.paletteAction(&paletteActionItem{id: "action:check-updates"})
	if aboutUpd.status != "update-downloaded" {
		t.Fatalf("a staged update was checked over: %q", aboutUpd.status)
	}
	aboutUpd = aboutUpdate{}
	a.paletteAction(&paletteActionItem{id: "action:check-updates"})
	st := pageState[aboutPage](&a.sw, "about")
	if aboutUpd.status != "checking" || !st.checking {
		t.Fatalf("status %q: the action did not start a check", aboutUpd.status)
	}
	p.until(t, "update check result", func() bool { return !st.checking })
	if aboutUpd.status == "checking" || aboutUpd.checkedAt.IsZero() {
		t.Fatalf("check result not applied: %q", aboutUpd.status)
	}
}

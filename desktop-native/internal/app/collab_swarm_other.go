//go:build !windows

package app

// Without a verified desktop lock signal only explicit away permission can run.
func swarmAway(*App) bool { return true }

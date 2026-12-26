package app

func swarmAway(a *App) bool {
	return slpOffDefaultDesktop() || a.win == nil || !a.win.IsFocused()
}

//go:build js

package app

import "github.com/egoist/mygo/ui"
import "github.com/yetone/alma/desktop-native/internal/theme"

type p13State struct{}

func (a *App) p13StopHeartbeat()                                         {}
func (a *App) collabP13CenterPanel(_ *ui.Context, _ *theme.Palette, _ cpTheme) {}

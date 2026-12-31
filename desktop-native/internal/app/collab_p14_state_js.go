//go:build js

package app

import "github.com/egoist/mygo/ui"
import "github.com/yetone/alma/desktop-native/internal/theme"

type p14State struct{}

func (a *App) collabP14Panel(_ *ui.Context, _ *theme.Palette, _ cpTheme, _, _ string) {}
func (a *App) collabP14ClusterRoomsCard(_ *ui.Context, _ *theme.Palette, _ cpTheme, _ string, _ []clusterRoomSummary) {
}

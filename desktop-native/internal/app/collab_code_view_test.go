//go:build !js

package app

import (
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabCodeNativeLayouts(t *testing.T) {
	a, _ := liveApp()
	a.client = api.NewClient("http://127.0.0.1:23001")
	i := linkIdentity{User: qwPaUUID(), Project: qwPaUUID(), Binding: qwPaUUID(), URL: "https://git.test:3443/team/Aqua/", Repository: "1"}
	a.collab.native.connected = true
	a.collab.native.session = &collab.SessionState{Session: collab.SessionView{UserID: i.User}}
	a.collab.panel = "https://panel.test/"
	a.collab.gitea = "https://git.test:3443/"
	a.collab.shown = true
	b := &codeBrowser{url: i.URL, user: "reviewer", account: "3"}
	f := &linkFlow{key: a.linkKey(), current: a.current, target: i, code: b}
	a.collab.links.flow = f
	for _, size := range []struct {
		w    int
		name string
		p    *theme.Palette
	}{{430, "narrow", theme.Light()}, {1150, "wide", theme.Dark()}} {
		for _, kind := range []string{"identity", "branches"} {
			b.here = codeLocation{kind: kind, page: 1}
			b.page = api.CodePage{At: "2026-12-28T07:15:32.357Z", More: true}
			for j, name := range []string{"feature/investigation-hybrid", "integrate/launch-mvp1", "main", "release/integrate-dialogue-launcher", "fix/review-publication-withdrawal"} {
				b.page.Rows = append(b.page.Rows, api.CodeRow{Label: name, Kind: "tree", Ref: strings.Repeat(string(rune('a'+j)), 40)})
			}
			tt := ui.NewTester(func(c *ui.Context) {
				ui.Column(c).FillWidth().FillHeight().Background(size.p.Background).Children(func() { a.codeView(c, size.p, f) })
			}, size.w, 780)
			tt.Frame()
			tt.Frame()
			labels := []string{"使用此账号查看", "在浏览器中打开原对象"}
			if kind == "branches" {
				labels = []string{"main", "cccccccc", "下一页", "刷新", "仓库设置", "Actions · 运行与日志"}
				if tt.HasText(strings.Repeat("c", 40)) {
					t.Fatal("full commit on separate line")
				}
			}
			for _, label := range labels {
				box, ok := tt.Find(label)
				if !ok || box.X < 0 || box.X+box.W > float32(size.w)+1 || box.Y+box.H > 780 {
					t.Fatal(size.name, kind, label, box, tt.Texts())
				}
			}
			if dir := os.Getenv("ALMA_BOT_SHOTS"); dir != "" {
				file, err := os.Create(filepath.Join(dir, kind+"-"+size.name+".png"))
				if err != nil {
					t.Fatal(err)
				}
				err = png.Encode(file, tt.Image())
				file.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

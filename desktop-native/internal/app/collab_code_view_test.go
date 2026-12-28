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
		for _, kind := range []string{"identity", "branches", "pulls", "actions", "job", "denied", "wiki", "releases"} {
			b.nativeSurface = nil
			b.here = codeLocation{kind: kind, page: 1}
			b.page = api.CodePage{At: "2026-12-28T07:15:32.357Z", More: true}
			for j, name := range []string{"feature/investigation-hybrid", "integrate/launch-mvp1", "main", "release/integrate-dialogue-launcher", "fix/review-publication-withdrawal"} {
				b.page.Rows = append(b.page.Rows, api.CodeRow{Label: name, Kind: "tree", Ref: strings.Repeat(string(rune('a'+j)), 40)})
			}
			ns := &giteaNativeSurface{mode: kind}
			switch kind {
			case "pulls":
				b.page.Rows = []api.CodeRow{{Label: "#288 支持持续模拟、分区低氧告警与事件双向回放", Kind: "pull", Number: "288", Note: "closed"}, {Label: "#287 汇总四路证据并交付准入结论 docs/decision.md", Kind: "pull", Number: "287", Note: "open"}}
			case "actions", "job":
				b.nativeSurface = ns
				ns.mode = "actions"
				ns.actions.dispatchRef = "main"
				ns.actions.overview = &api.GiteaActionsOverview{}
				if kind == "job" {
					ns.actions.overview.Runs = []api.GiteaActionRunItem{{ID: "100", RunNumber: 10, RunAttempt: 1, DisplayTitle: "Build and test", Conclusion: "success"}}
					ns.actions.overview.Jobs = []api.GiteaActionJobItem{{ID: "20", Name: "build", Conclusion: "success"}}
					ns.actions.selectedRunID = "100"
					ns.actions.selectedAttempt = 1
					ns.actions.selectedJobID = "20"
					ns.actions.logEOF = true
				}
			case "denied", "wiki":
				b.nativeSurface = ns
				ns.mode = "wiki"
				if kind == "denied" {
					ns.errText = giteaSurfaceErrors["denied"]
				} else {
					ns.wiki = giteaWikiState{pages: []api.GiteaWikiMeta{{Title: "Home"}, {Title: "部署指南"}}, selectedName: "Home", title: "Home", content: "# 项目文档", lastCommitSHA: strings.Repeat("f", 40), commitCount: 4}
				}
			case "releases":
				b.nativeSurface = ns
			}
			tt := ui.NewTester(func(c *ui.Context) {
				ui.Column(c).FillWidth().FillHeight().Background(size.p.Background).Children(func() { a.codeView(c, size.p, f) })
			}, size.w, 780)
			tt.Frame()
			tt.Frame()
			tt.Frame()
			labels := []string{"使用此账号查看", "在浏览器中打开原对象"}
			switch kind {
			case "pulls":
				labels = []string{"已关闭", "开放", "下一页"}
				first, _ := tt.Find(b.page.Rows[0].Label)
				pill, _ := tt.Find("已关闭")
				if pill.X <= first.X || pill.Y > first.Y+first.H {
					t.Fatal("detached PR status", first, pill)
				}
			case "actions":
				labels = []string{"暂无运行记录", "手动触发工作流"}
			case "job":
				labels = []string{"此作业暂无日志。", "作业 (1)"}
			case "denied":
				labels = []string{"无法读取 Wiki", "刷新当前视图"}
				if tt.HasText("保存 Wiki 页面") || tt.HasText("+ 新建页面") {
					t.Fatal("unavailable wiki displayed editor")
				}
			case "wiki":
				labels = []string{"Wiki 页面 (2)", "正文 · Markdown", "保存 Wiki 页面"}
				nav, _ := tt.Find("Wiki 页面 (2)")
				editor, _ := tt.Find("页面标题")
				if size.w > 720 && (editor.X <= nav.X || editor.Y < nav.Y || editor.Y-nav.Y > 55) || size.w <= 720 && editor.Y <= nav.Y {
					t.Fatal("wiki panes misaligned", nav, editor)
				}
			case "releases":
				labels = []string{"标签 · 必填", "目标分支或提交 SHA", "保存 Release"}
				for _, label := range []string{"草稿", "预发布"} {
					if err := tt.Click(label); err != nil {
						t.Fatal(err, tt.Texts())
					}
					tt.Frame()
				}
				if !ns.releases.draft || !ns.releases.prerelease {
					t.Fatal("release flags not selected")
				}
			}
			if strings.Contains(strings.Join(tt.Texts(), "\n"), "显示 1–0") {
				t.Fatal("invalid empty log range")
			}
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

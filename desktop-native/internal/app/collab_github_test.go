package app

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabGitHubManualSelection(t *testing.T) {
	const host = "https://github.test"
	t.Setenv("ALMA_COLLAB_GITHUB_HOSTS", "")
	if githubAllowed(host, "") {
		t.Fatal("enabled by default")
	}
	t.Setenv("ALMA_COLLAB_GITHUB_HOSTS", "github.test,enterprise.test")
	if !githubAllowed(host, "") || githubAllowed(host, host+"/team/") || githubAllowed(host+".other", "") || githubAllowed(host+"/team", "") {
		t.Fatal("host boundary")
	}
	g := githubTarget{host: host, repo: "team/repo"}
	page := api.CodePage{Provider: "github", Host: host, Repo: g.repo, Repository: "22"}
	loc := codeLocation{kind: "pulls", page: 1}
	if !g.accept(loc, page) {
		t.Fatal("valid repo rejected")
	}
	for _, mutate := range []func(*api.CodePage){func(p *api.CodePage) { p.Provider = "gitea" }, func(p *api.CodePage) { p.Host = "https://enterprise.test" }, func(p *api.CodePage) { p.Repo = "other/repo" }, func(p *api.CodePage) { p.Repository = "23" }} {
		other := page
		mutate(&other)
		if g.accept(loc, other) {
			t.Fatal("mixed identities", other)
		}
	}
}
func TestCollabGitHubNoProviderFallback(t *testing.T) {
	cancelled := false
	b := &codeBrowser{github: &githubTarget{host: "https://github.test", repo: "one/repo"}, here: codeLocation{kind: "pull", number: "4"}, lines: []string{"private"}}
	f := &linkFlow{code: b, cancel: func() { cancelled = true }}
	s := collabState{shown: true, links: linkSession{selection: linkSelection{User: "u", Epoch: 1}, flow: f}}
	s.invalidateCodeSelection()
	if !cancelled || s.links.flow != nil {
		t.Fatal("Gitea event restarted GitHub locator")
	}
}
func TestCollabGitHubManualPRView(t *testing.T) {
	a, _ := liveApp()
	a.client = api.NewClient("http://127.0.0.1:23001")
	s := &a.collab
	s.panel = "https://panel.test/"
	s.shown = true
	s.native.connected = true
	s.native.session = &collab.SessionState{Session: collab.SessionView{UserID: "u"}}
	i := linkIdentity{Task: "task", Binding: "existing", URL: "https://git.test/org/private/", Repository: "10"}
	g := &githubTarget{host: "https://github.test", repo: "team/demo", repository: "11"}
	b := &codeBrowser{github: g, user: "reader", account: "8", here: codeLocation{kind: "pull", number: "4"}, url: g.host + "/" + g.repo + "/", page: api.CodePage{Head: strings.Repeat("a", 40), CI: "failure"}, lines: []string{"public title"}}
	f := &linkFlow{current: a.current, key: a.linkKey(), code: b, target: i}
	s.links.flow = f
	tt := ui.NewTester(func(c *ui.Context) {
		if f.code != nil && a.collab.links.flow == f {
			a.codeView(c, theme.Light(), f)
		}
	}, 920, 640)
	tt.Frame()
	tt.Frame()
	text := strings.Join(tt.Texts(), "\n")
	for _, label := range []string{"GitHub · reader", "PR #4", "CI · 失败", "人工标签", "检查详情", "查看差异"} {
		if !strings.Contains(text, label) {
			t.Fatal(label, text)
		}
	}
	for _, label := range []string{"Gitea", i.URL, "Actions", "交给 AI", "文件树、行评论与评审"} {
		if strings.Contains(text, label) {
			t.Fatal(label, text)
		}
	}
	if err := tt.Click("重新选择代码来源"); err != nil {
		t.Fatal(err)
	}
	if s.links.flow == f || s.links.flow.code != nil || s.links.flow.target != i {
		t.Fatal("private page survived or original binding overwritten")
	}
}

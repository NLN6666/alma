package app

import (
	"os"
	"regexp"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// A manual GitHub locator is never a CollabPanel binding. It lives only
// inside one code browser, including its pinned account and page history.
type githubTarget struct{ host, repo, repository string }

// gh api --hostname accepts host names, not custom ports or base paths.
var githubHostName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*[a-z0-9]$`)
var githubRepoName = regexp.MustCompile(`^[\w-]{1,100}/[\w.-]{1,100}$`)

func githubAllowed(host, gitea string) bool {
	name := strings.TrimPrefix(host, "https://")
	if !githubHostName.MatchString(name) || strings.Contains(name, "..") || collabBase(host) != host+"/" {
		return false
	}
	if u := collabURL(gitea); u != nil && strings.EqualFold(u.Host, name) {
		return false
	}
	for raw := range strings.SplitSeq(os.Getenv("ALMA_COLLAB_GITHUB_HOSTS"), ",") {
		if strings.TrimSpace(raw) == name {
			return true
		}
	}
	return false
}
func (g *githubTarget) accept(loc codeLocation, page api.CodePage) bool {
	if page.Provider != "github" || page.Host != g.host || page.Repo != g.repo {
		return false
	}
	if loc.kind == "identity" {
		return page.Repository == ""
	}
	if !linkNumber(page.Repository) || page.Repository == "0" {
		return false
	}
	if g.repository == "" && loc.kind == "pulls" && loc.page == 1 {
		g.repository = page.Repository
	}
	return g.repository == page.Repository && (loc.head == "" || page.Head == loc.head && page.Base == loc.base)
}
func (a *App) githubChooser(c *ui.Context, p *theme.Palette, f *linkFlow, button func(string, string) bool, text func(string)) bool {
	if f.githubHost == "" {
		for raw := range strings.SplitSeq(os.Getenv("ALMA_COLLAB_GITHUB_HOSTS"), ",") {
			host := "https://" + strings.TrimSpace(raw)
			if githubAllowed(host, a.collab.gitea) && button("github:"+host, "GitHub · "+host) {
				f.githubHost = host
				f.githubRepo = ""
				return true
			}
		}
		return false
	}
	text("GitHub · " + f.githubHost + " · 仅查看 PR")
	text("只向所选实例查询本人账号和手填的仓库。不会上传工作树或验证任务中的人工标签。")
	artGInput(c.Key("github-repo"), p, &f.githubRepo, "owner/repository", 34).Label("GitHub 仓库").FillWidth()
	if button("github-cancel", "返回选择") {
		f.githubHost, f.githubRepo, f.notice = "", "", ""
		return true
	}
	if button("github-login", "核对 gh 登录") {
		repo := strings.TrimSpace(f.githubRepo)
		_, name, _ := strings.Cut(repo, "/")
		if !githubAllowed(f.githubHost, a.collab.gitea) || !githubRepoName.MatchString(repo) || strings.Trim(name, ".") == "" {
			f.notice = "请核对实例和仓库名，格式为 owner/repository。"
			return true
		}
		g := &githubTarget{host: f.githubHost, repo: repo}
		f.code = &codeBrowser{github: g, url: g.host + "/" + repo + "/"}
		a.codeGo(f, codeLocation{kind: "identity"}, false)
	}
	return true
}

var githubErrors = map[string]string{
	"missing":     "未找到 GitHub CLI。请安装 gh 后重试。",
	"unsupported": "当前 gh 不支持此读取方式，请升级 GitHub CLI。",
	"login":       "所选实例没有可用的 gh 登录。请在终端用 gh auth login --hostname 指定该主机。",
	"disabled":    "该 GitHub 实例未启用，请核对桌面与服务端的 ALMA_COLLAB_GITHUB_HOSTS。",
	"repository":  "GitHub 实例、仓库名称或 ID 不符。请重新选择仓库。",
	"limit":       "GitHub 已限制请求频率，请稍后重试。",
	"offline":     "无法连接 Alma 服务或 GitHub。检查网络后重新加载。",
	"invalid":     "无法核实 GitHub 响应或对象标识。",
}

package app

import (
	"os"
	"regexp"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// Gitea owns authentication, CSRF, drafts and writes. Never attach the panel
// bridge or inspect the DOM of this view, even when a login redirects.
type codeReview struct {
	view    *mygo.WebView
	target  string
	notice  string
	leaving bool
}

var actionPage = regexp.MustCompile(`^actions(/runs/[0-9]+(/(jobs|attempts)/[0-9]+)?)?/?$`)
var actionLog = regexp.MustCompile(`^actions/runs/[0-9]+/jobs/[0-9]+/logs$`)
var reviewAuth = regexp.MustCompile(`^user/(login(/(two_factor|webauthn))?|logout)/?$`)
var reviewRevision = regexp.MustCompile(`^(commits/[a-f0-9]{7,64}|files/[a-f0-9]{7,64}\.\.[a-f0-9]{7,64})$`)

func (r *codeReview) allows(site, repo, raw string, download bool) bool {
	u := collabURL(raw)
	if u == nil {
		return false
	}
	u.RawQuery, u.Fragment, u.ForceQuery = "", "", false
	loc := u.String()
	if download {
		return r.target == "actions" && strings.HasPrefix(loc, repo) && actionLog.MatchString(loc[len(repo):])
	}
	if loc == site || strings.HasPrefix(loc, site) && reviewAuth.MatchString(loc[len(site):]) {
		return true
	}
	if !strings.HasPrefix(loc, repo) {
		return false
	}
	path := loc[len(repo):]
	if r.target == "actions" {
		return actionPage.MatchString(path) || actionLog.MatchString(path)
	}
	pull := strings.TrimSuffix(r.target, "/files")
	rev, ok := strings.CutPrefix(path, pull+"/")
	return path == r.target || path == pull || ok && reviewRevision.MatchString(rev)
}

func (b *codeBrowser) closeReview() {
	if r := b.review; r != nil {
		b.review = nil
		if r.view != nil {
			r.view.Window().Update(r.view.Destroy)
		}
	}
}

func (a *App) openReview(f *linkFlow, target string) {
	b, site, repo := f.code, a.collab.gitea, f.target.URL
	r := &codeReview{target: target}
	b.review = r
	if target == "actions" && os.Getenv("ALMA_DISABLE_GITEA_ACTIONS") == "1" ||
		target != "actions" && os.Getenv("ALMA_DISABLE_GITEA_REVIEW") == "1" {
		r.notice = "此集成页已停用，请在 Gitea 打开。"
		return
	}
	v, err := a.win.NewWebView(mygo.WebViewOptions{Page: mygo.PageOptions{
		Untrusted: true, Session: mygo.NewSession("alma-gitea:" + a.collab.panel + ":" + f.target.User + ":" + site),
	}})
	if err != nil {
		r.notice = "无法创建独立视图，请在 Gitea 打开。"
		return
	}
	r.view = v
	p := v.Page()
	notify := func(msg string) {
		if b.review == r {
			r.notice = msg
			a.win.Invalidate()
		}
	}
	p.OnWillNavigate(func(e *mygo.NavigateEvent) {
		if b.review != r || !r.allows(site, repo, e.URL, false) {
			e.PreventDefault()
			notify("已阻止离开当前对象。其他页面请在浏览器中打开。")
		}
	})
	p.OnDidFinishLoad(func() {
		if !r.allows(site, repo, p.URL(), false) {
			if b.review == r {
				b.closeReview()
			}
			return
		}
		notify("")
	})
	p.OnDidFailLoad(func(*mygo.LoadError) { notify("无法加载 Gitea，请检查网络或重新打开。") })
	p.OnRenderProcessGone(func(string) { notify("Gitea 页面已停止。请返回后重新打开。") })
	p.OnWillDownload(func(e *mygo.DownloadEvent) {
		if b.review != r || !r.allows(site, repo, e.URL, true) {
			e.PreventDefault()
			return
		}
		a.k1DlWill(e)
	})
	p.OnDownloadDone(func(d *mygo.Download) {
		a.update(func() { a.k1DlDone(d.Path, d.Err) })
	})
	r.load(repo + target + "?alma=review-v1")
}

func (r *codeReview) load(url string) {
	if err := r.view.Page().LoadURL(url); err != nil {
		r.notice = "打开失败，请在浏览器中打开。"
	}
}

func (a *App) reviewPane(c *ui.Context, f *linkFlow, btn func(string, string) bool, text func(string)) {
	b := f.code
	r := b.review
	url := f.target.URL + r.target
	ui.Row(c).Gap(6).Children(func() {
		if btn("return", "返回仓库") {
			r.leaving = true
		}
		if btn("external", "在 Gitea 打开") {
			go openExternal(url)
		}
		if r.view != nil {
			if btn("login", "站点登录") {
				r.load(a.collab.gitea + "user/login")
			}
			if btn("locate", "重新定位") {
				r.load(url + "?alma=review-v1")
			}
		}
	})
	if r.leaving {
		text("离开将丢弃网页中未提交的编辑。")
		if btn("stay", "继续编辑") {
			r.leaving = false
		}
		if btn("leave", "确认返回") {
			b.closeReview()
			a.codeGo(f, b.here, false)
			return
		}
	}
	if r.notice != "" {
		text(r.notice)
	}
	if r.view != nil {
		text(url + " · 使用网页账号，可能与 CLI 不同。登录后请重新定位，提交前核对账号和版本。")
		ui.WebView(c.Key("gitea-review"), r.view).Grow(1).FillWidth().MinHeight(0)
	}
}

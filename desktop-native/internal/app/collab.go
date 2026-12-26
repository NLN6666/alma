package app

import (
	"crypto/rand"
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/theme"
)

// Configuration is deliberately window-local for the experiment. Only the
// site's own profile survives closing; startup never contacts a site.
type collabState struct {
	shown, dark, ready, oauth bool
	confirmClose              bool
	blocked                   bool
	panel, gitea, status      string
	view                      *mygo.WebView
	timer                     *time.Timer
	generation                int
	pending                   collabMessage
	links                     linkSession
	devDrafts                 map[devScope]map[string]*devFile
	designDrafts              map[string]*designDraft
	wasShown                  bool
	delivery                  *avatarSchedule
	host                      *App
}

type collabMessage struct {
	Version    int    `json:"v"`
	ID         string `json:"id"`
	Generation int    `json:"generation"`
	Type       string `json:"type"`
	Payload    string `json:"payload"`
}

var collabEvent = sync.OnceValue(func() *mygo.Event[string] {
	return mygo.NewEvent[string]("alma:collab")
})

func collabURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" ||
		strings.ContainsAny(raw, "\\\r\n\t") || strings.HasSuffix(u.Host, ":") ||
		u.RawPath != "" || strings.Contains(u.Path, "%") {
		return nil
	}
	if u.Path != "" && u.Path != "/" && path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/") {
		return nil
	}
	u.Host = strings.ToLower(strings.TrimSuffix(u.Host, ":443"))
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 || strconv.Itoa(int(n)) != port {
			return nil
		}
	}
	return u
}

func collabBase(raw string) string {
	u := collabURL(strings.TrimSpace(raw))
	if u == nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ""
	}
	return strings.TrimSuffix(u.String(), "/") + "/"
}

// Match the workbench routes, not every document at the origin (notably
// attachments, API responses and OAuth redirects).
const collabID = `[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}`

var collabRoute = regexp.MustCompile(`^/(login|workspace(/tasks|/reviews)?|projects|notifications|announcements|account(/password)?|accounts|audit|platform-roles|admin/audit|templates|batches|preview/` + collabID + `|projects/(` + collabID + `)/(overview|canvas|timeline|tasks|knowledge|contributions|settings|audit))?/?$`)
var collabFile = regexp.MustCompile(`^/api/files/` + collabID + `/content$`)

// The site authorizes the file. Only offer Save for a response belonging
// to the current project, never for preview, OAuth, blob or arbitrary URLs.
func (s *collabState) canDownload(page, target string) bool {
	if !s.ready || s.oauth || !collabFile.MatchString(s.route(target)) {
		return false
	}
	match := collabRoute.FindStringSubmatch(s.route(page))
	if match == nil || match[4] == "" {
		return false
	}
	u := collabURL(target)
	query, err := url.ParseQuery(u.RawQuery)
	return err == nil && len(query) == 1 && len(query["projectId"]) == 1 &&
		strings.EqualFold(query.Get("projectId"), match[4])
}

func (s *collabState) route(raw string) string {
	u := collabURL(raw)
	if u == nil || s.panel == "" {
		return ""
	}
	u.RawQuery, u.Fragment, u.ForceQuery = "", "", false
	if tail, ok := strings.CutPrefix(u.String(), s.panel); ok {
		return "/" + tail
	}
	return ""
}

func (s *collabState) allow(raw string) bool {
	r := s.route(raw)
	if collabRoute.MatchString(r) && !s.oauth {
		return true
	}
	if s.gitea == "" {
		return false
	}
	if r == "/auth/gitea/callback" && s.oauth {
		s.oauth = false
		return true
	}
	if r == "/auth/gitea/login" {
		return true
	}
	u := collabURL(raw)
	if u == nil || !strings.HasPrefix(u.String(), s.gitea) {
		return false
	}
	route, _, _ := strings.Cut(strings.TrimPrefix(u.String(), s.gitea), "?")
	switch route {
	case "login/oauth/authorize":
		if u.RawQuery != "" {
			if u.Query().Get("redirect_uri") != s.panel+"auth/gitea/callback" {
				return false
			}
			s.oauth = true
		}
	case "user/login", "user/login/two_factor", "user/login/webauthn", "login/oauth/grant":
	default:
		return false
	}
	return s.oauth
}

func (s *collabState) reset(status string) {
	s.stopAvatar()
	s.dropFlow()
	s.designDrafts = nil
	s.links = linkSession{}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.generation++
	s.ready, s.blocked, s.pending, s.status = false, false, collabMessage{}, status
}

func (s *collabState) close() {
	s.reset("")
	s.oauth, s.confirmClose = false, false
	if v := s.view; v != nil {
		s.view = nil
		v.Destroy()
	}
}

func (s *collabState) send(kind, payload string) {
	m := collabMessage{1, rand.Text(), s.generation, kind, payload}
	b, err := json.Marshal(m)
	if err != nil || collabEvent().EmitPage(s.view.Page(), string(b)) != nil {
		s.reset("无法向协作页面发送消息，请重新连接。")
		return
	}
	if kind == "appearance" || kind == "code" || kind == "work" {
		return
	}
	if kind == "links" {
		s.links.nonce = m.ID
		return
	}
	s.pending = m
	win := s.view.Window()
	s.timer = time.AfterFunc(8*time.Second, func() {
		win.Update(func() {
			if s.pending != m {
				return
			}
			if kind == "hello" {
				s.reset("协作页面未响应，请检查集成版本。")
			} else {
				s.dropFlow()
				s.pending = collabMessage{}
				s.status = "未收到操作确认，已保留页面。"
			}
		})
	})
}

func (s *collabState) appearance() {
	scheme := "light"
	if s.dark {
		scheme = "dark"
	}
	s.send("appearance", scheme)
}

// Only a response to a pending host request can change the host. The
// cryptographically random request ID also separates same-URL reloads.
func (s *collabState) receive(source, body string) {
	limit := 4096
	if s.pending.Type == "resolveWork" {
		limit = 256 << 10
	}
	if len(body) > limit || !collabRoute.MatchString(s.route(source)) || s.oauth {
		return
	}
	var m collabMessage
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&m) != nil || decoder.InputOffset() != int64(len(body)) || m.Generation != s.generation {
		return
	}
	if (m.Type == "context" || m.Type == "openCode" || m.Type == "assist") && m.Version == 1 {
		s.contextEvent(source, m)
		return
	}
	if m.Type == "refreshCode" && m.Version == 1 {
		s.refreshCode(m)
		return
	}
	if s.pending.ID == "" || m.ID != s.pending.ID {
		return
	}
	if m.Version != 1 {
		s.reset("协作通信版本不兼容，需要 v1。")
		return
	}
	switch {
	case s.pending.Type == "hello" && m.Type == "ready" && m.Payload == s.pending.Payload:
		s.ready = true
	case s.pending.Type == "canLeave" && m.Type == "leaveResult" && m.Payload == "allow":
		// Destroy outside the WebView2 COM callback.
		v := s.view
		gen := s.generation
		v.Window().Update(func() {
			if s.view == v && s.generation == gen {
				s.close()
			}
		})
	case s.pending.Type == "canLeave" && m.Type == "leaveResult" && m.Payload == "cancel":
	case (s.pending.Type == "resolve" || s.pending.Type == "resolveCode" || s.pending.Type == "resolveWork") && m.Type == "resolved" && s.links.flow != nil && s.host != nil:
		f := s.links.flow
		s.timer.Stop()
		s.pending, s.status = collabMessage{}, ""
		s.view.Window().Update(func() { s.host.linkResolved(f, m.Payload) })
		return
	case (s.pending.Type == "navigate" || s.pending.Type == "openLink" || s.pending.Type == "offerPull") && m.Type == "navigationResult" && (m.Payload == "opened" || m.Payload == "cancel" || m.Payload == "unavailable"):
	default:
		return
	}
	s.timer.Stop()
	s.pending, s.status = collabMessage{}, ""
	if m.Type == "ready" {
		s.appearance()
		if s.ready && s.host != nil {
			s.send("work", "v1")
			if s.gitea != "" {
				s.send("code", "v1")
			}
			if s.ready {
				s.send("links", "v1")
			}
		}
	} else if m.Payload == "unavailable" {
		s.status = "请先登录并退出角色预览。"
	}
}

func (s *collabState) attach(v *mygo.WebView) {
	s.view = v
	p, win := v.Page(), v.Window()
	p.OnWillNavigate(func(e *mygo.NavigateEvent) {
		if s.view != v || !s.allow(e.URL) {
			e.PreventDefault()
			if s.view == v {
				s.dropFlow()
				s.blocked = true
				win.Invalidate()
			}
		}
	})
	p.OnNavigationStart(func(string) {
		if s.view == v {
			s.reset("正在加载协作页面…")
			win.Invalidate()
		}
	})
	p.OnDidFinishLoad(func() {
		if s.view != v {
			return
		}
		s.reset("正在验证协作页面…")
		// History traversal bypasses OnWillNavigate. Returning to a real
		// workbench document ends OAuth even without a callback.
		if !collabRoute.MatchString(s.route(p.URL())) {
			s.status = "登录期间已暂停协作通信。"
		} else {
			s.oauth = false
			s.send("hello", "appearance,canLeave,navigate")
		}
		win.Invalidate()
	})
	p.OnWebMessage(func(source, body string) {
		if s.view == v && source == p.URL() {
			s.receive(source, body)
			win.Invalidate()
		}
	})
	fail := func(reason string) {
		if s.view == v {
			s.oauth = false
			s.reset(reason)
			win.Invalidate()
		}
	}
	p.OnDidFailLoad(func(*mygo.LoadError) { fail("协作页面加载失败，请检查网络和证书。") })
	p.OnRenderProcessGone(func(string) { fail("协作页面已停止，未保存的编辑可能已丢失。") })
	p.OnDidNavigateInPage(func(string) {
		if s.view == v {
			s.dropFlow()
			if strings.HasPrefix(s.route(p.URL()), "/preview/") {
				s.links.selection.User = ""
			}
			win.Invalidate()
		}
	})
}

func (a *App) collabConnect() {
	s := &a.collab
	panel, gitea := collabBase(s.panel), collabBase(s.gitea)
	if panel == "" || s.gitea != "" && gitea == "" || gitea != "" && collabURL(panel).Hostname() == collabURL(gitea).Hostname() {
		s.status = "请填写不含账号、查询参数的 HTTPS 地址。两个站点须使用不同主机名。"
		return
	}
	s.panel, s.gitea = panel, gitea
	s.host = a
	v, err := a.win.NewWebView(mygo.WebViewOptions{Page: mygo.PageOptions{
		Untrusted: true, Session: mygo.NewSession("alma-collab:" + panel),
	}})
	if err != nil {
		s.status = "无法创建独立协作视图，请检查 WebView2。"
		return
	}
	s.attach(v)
	v.Page().OnWillDownload(func(e *mygo.DownloadEvent) {
		if s.view != v || !s.canDownload(v.Page().URL(), e.URL) {
			e.PreventDefault()
			return
		}
		a.k1DlWill(e)
	})
	v.Page().OnDownloadDone(func(d *mygo.Download) {
		a.update(func() { a.k1DlDone(d.Path, d.Err) })
	})
	s.reset("正在启动 WebView2…")
	gen := s.generation
	s.timer = time.AfterFunc(12*time.Second, func() {
		a.win.Update(func() {
			if s.generation == gen {
				s.reset("WebView2 未启动，请检查运行时。")
			}
		})
	})
	if err := v.Page().LoadURL(panel); err != nil {
		s.reset("无法打开协作地址。")
	}
}

func (a *App) collabPane(c *ui.Context, p *theme.Palette) {
	s := &a.collab
	if !s.wasShown {
		s.wasShown = true
		a.wakeAvatar()
	}
	button := func(label string, variant btnVariant) bool {
		return mgBtn(c.Key(label), p, btnOpt{V: variant, Label: label, Sm: true}).Clicked()
	}
	ui.Row(c).Shrink(0).Padding(8, 12).AlignItems(ui.Center).Gap(8).Children(func() {
		if button("返回对话", btnGhost) {
			if f := s.links.flow; f == nil || f.code == nil || f.code.review == nil {
				s.dropFlow()
			}
			s.stopAvatar()
		s.wasShown = false
		s.shown = false
		}
		ui.Text(c, "项目协作").TextColor(p.Foreground)
		ui.Box(c).Grow(1).Height(28).DragWindow()
		if s.ready && s.pending.ID == "" && s.links.flow == nil {
			page := s.view.Page()
			if page.CanGoBack() && button("后退", btnGhost) {
				page.GoBack()
			}
			if page.CanGoForward() && button("前进", btnGhost) {
				page.GoForward()
			}
			if button("刷新", btnGhost) {
				page.Reload()
			}
		}
		if s.view != nil && s.pending.Type != "canLeave" && button("关闭集成", btnOutline) {
			s.confirmClose = true
		}
		ui.Box(c).Width(132)
	})
	if s.confirmClose {
		ui.Row(c).Padding(8).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "关闭会丢弃未保存的编辑。").TextColor(p.Foreground)
			if button("取消", btnGhost) {
				s.confirmClose = false
			}
			if button("确认关闭", btnOutline) {
				s.confirmClose = false
				if s.ready {
					s.dropFlow()
					s.send("canLeave", "")
				} else {
					s.close()
				}
			}
		})
	}
	if s.status != "" {
		ui.Text(c, s.status).TextColor(p.MutedForeground).Padding(8, 16)
	}
	if s.blocked {
		ui.Row(c).Padding(8).Gap(8).Children(func() {
			ui.Text(c, "已阻止未知页面或未配置的跳转。").TextColor(p.Foreground)
			if button("返回原页面", btnOutline) {
				s.blocked = false
			}
		})
	}
	if s.view == nil {
		ui.Column(c).Padding(24).Gap(10).Children(func() {
			ui.Text(c, "仅在本窗口启用。关闭集成不会退出站点账号。").TextColor(p.MutedForeground)
			ui.Text(c, "CollabPanel").TextColor(p.Foreground)
			artGInput(c.Key("collab-panel"), p, &s.panel, "HTTPS 地址", 34).FillWidth()
			ui.Text(c, "Gitea 登录与仓库浏览（可选）").TextColor(p.Foreground)
			artGInput(c.Key("collab-gitea"), p, &s.gitea, "HTTPS 地址", 34).FillWidth()
			if button("启用并打开", btnPrimary) {
				a.collabConnect()
			}
		})
		return
	}
	if !s.ready && s.pending.ID == "" && s.timer == nil {
		ui.Row(c).Padding(8).Gap(8).Children(func() {
			if button("重新连接", btnOutline) {
				s.close()
				a.collabConnect()
			}
			if button("在浏览器中打开", btnGhost) {
				go openExternal(s.panel)
			}
		})
	}
	if s.dark != p.Dark {
		s.dark = p.Dark
		if s.ready {
			s.appearance()
		}
	}
	if f := s.links.flow; f != nil && !s.blocked {
		if f.code != nil {
			a.codeView(c, p, f)
		} else {
			a.linkView(c, p, f)
		}
	} else if s.view != nil && !s.blocked {
		ui.WebView(c.Key("collab-web"), s.view).Grow(1).FillWidth().MinHeight(0)
	}
}

package app

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

// History stores locators, not permissions or private response bodies. Going back
// reads again using the current collaboration session and the pinned CLI account.
type codeLocation struct {
	kind, number, ref, head, base, path, branch, tip string
	page                                             int
}
type codeBrowser struct {
	teamPull                  *centerRef
	github                    *githubTarget
	nativeSurface             *giteaNativeSurface
	loginChecked              bool
	url, login, user, account string
	autoOpenPull              string
	initial, here             codeLocation
	history                   []codeLocation
	pending                   *api.CodePage
	page                      api.CodePage
	lines                     []string
	patch                     []codeHunk
	offset, selected          int
}

func (b *codeBrowser) closeReview() {
	b.closeNativeSurface()
}

var codeResource = regexp.MustCompile(`^(pulls|issues)/([1-9][0-9]{0,18})/?$`)
var codeCommit = regexp.MustCompile(`^commit/([a-f0-9]{40}|[a-f0-9]{64})$`)

// Keep offsets per hunk rather than allocating an extra label for every line.
type codeHunk struct {
	start, old, new int
	file            string
}

var codeHunkHeader = regexp.MustCompile(`^@@ -([0-9]+)(?:,[0-9]+)? \+([0-9]+)(?:,[0-9]+)? @@`)

func codeHunks(lines []string) []codeHunk {
	var out []codeHunk
	var file string
	for i, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			file = strings.TrimPrefix(line, "diff --git ")
			out = append(out, codeHunk{start: i})
		} else if m := codeHunkHeader.FindStringSubmatch(line); m != nil {
			old, _ := strconv.Atoi(m[1])
			next, _ := strconv.Atoi(m[2])
			out = append(out, codeHunk{i + 1, old, next, file})
		}
	}
	return out
}

func (b *codeBrowser) selectionLabel() string {
	n := b.selected - 1
	if b.here.kind == "diff" {
		for j := len(b.patch) - 1; j >= 0; j-- {
			h := b.patch[j]
			if n < h.start {
				continue
			}
			if h.file == "" {
				break
			}
			for _, line := range b.lines[h.start:n] {
				if line == "" {
					continue
				}
				switch line[0] {
				case '+':
					h.new++
				case '-':
					h.old++
				case ' ':
					h.old++
					h.new++
				}
			}
			switch {
			case strings.HasPrefix(b.lines[n], "-"):
				return h.file + " · 旧行 " + strconv.Itoa(h.old)
			case strings.HasPrefix(b.lines[n], "+"), strings.HasPrefix(b.lines[n], " "):
				return h.file + " · 新行 " + strconv.Itoa(h.new)
			}
			break
		}
		return "补丁行 " + strconv.Itoa(b.selected)
	}
	if b.here.kind == "blob" && b.here.path != "" {
		return strings.TrimPrefix(b.here.path, "/") + " · 文件行 " + strconv.Itoa(b.selected)
	}
	return "文件行 " + strconv.Itoa(b.selected)
}

func codeTarget(instance, repo, raw string) (codeLocation, bool) {
	if instance == "" || !strings.HasPrefix(repo, instance) || collabBase(repo) != repo || strings.Count(strings.TrimSuffix(strings.TrimPrefix(repo, instance), "/"), "/") != 1 || !strings.HasPrefix(raw, repo) {
		return codeLocation{}, false
	}
	tail := strings.TrimPrefix(raw, repo)
	if tail == "" {
		return codeLocation{kind: "branches"}, true
	}
	if m := codeCommit.FindStringSubmatch(tail); m != nil {
		return codeLocation{kind: "commit", ref: m[1]}, true
	}
	if m := codeResource.FindStringSubmatch(tail); m != nil {
		kind := "issue"
		if m[1] == "pulls" {
			kind = "pull"
		}
		return codeLocation{kind: kind, number: m[2]}, true
	}
	return codeLocation{}, false
}

// A Gitea invalidation can concern another PR. Invalidate the old flow before
// re-reading the current locator; never carry a response across that boundary.
func (s *collabState) invalidateCodeSelection() {
	f := s.links.flow
	if f != nil && f.code != nil && f.code.github != nil {
		// A Gitea event must not restart or convert a GitHub request.
		s.dropFlow()
		s.links.selection.Epoch++
		s.status = "项目仓库已更新，请重新选择代码来源。"
		return
	}
	s.dropFlow()
	s.links.selection.Epoch++
	if f == nil || f.code == nil || !s.shown || s.confirmClose {
		return
	}
	b := f.code
	s.links.flow = &linkFlow{target: f.target, directFromTask: f.directFromTask, code: &codeBrowser{
		url: b.url, login: b.login, loginChecked: b.loginChecked, user: b.user, account: b.account, here: b.here, history: b.history,
		teamPull: b.teamPull,
	}}
}

func (a *App) codeCheck(f *linkFlow) {
	s := &a.collab
	if s.hasActiveSession() && s.native.session != nil && s.native.session.Client != nil {
		a.collabResolveFlowNative(f, f.code.github == nil)
		return
	}
	s.dropFlow()
	s.status = "请先登录并退出角色预览。"
}
func (a *App) codeGo(f *linkFlow, next codeLocation, push bool) {
	b := f.code
	if push {
		b.history = append(b.history, b.here)
	}
	if next.page == 0 {
		next.page = 1
	}
	b.here = next
	b.pending = nil
	b.page = api.CodePage{}
	b.lines = nil
	b.patch = nil
	b.offset = 0
	b.selected = 0
	a.codeCheck(f)
}

func (a *App) applyCodeResolved(f *linkFlow, i linkIdentity, login string, valid bool) {
	b, s := f.code, &a.collab
	if b.github != nil {
		if !valid || i.User != f.target.User || i.Project != f.target.Project || i.Task != f.target.Task || i.Version != f.target.Version || b.loginChecked && i != f.target || !githubAllowed(b.github.host, s.gitea) {
			s.dropFlow()
			s.status = "任务、权限或 GitHub 实例设置已变化，请重新选择。"
			return
		}
		f.target = i
		b.loginChecked = true
		b.initial = codeLocation{kind: "pulls"}
		a.codeRead(f)
		return
	}
	if b.url == "" && i.URL != "" {
		b.url = i.URL
	}
	start, ok := codeTarget(s.gitea, i.URL, b.url)
	if x := b.teamPull; x != nil {
		host := centerRepoBase(s.gitea)
		repo := strings.TrimPrefix(centerRepoBase(i.URL), host+"/")
		ok = ok && start.kind == "pull" && start.number == x.ID && repo == x.Repo && x.Anchor == linkDigest("gitea", host, repo, i.Repository, i.Binding)
		start.head, start.base = x.Version, x.Base
	}
	if !valid || !ok || !validLinkID.MatchString(i.Binding) || !linkNumber(i.Repository) || i.Repository == "0" || i.User != f.target.User || i.Project != f.target.Project || i.Task != f.target.Task || i.Version != f.target.Version || f.target.Binding != "" && i != f.target || b.loginChecked && b.login != login {
		s.dropFlow()
		s.status = "账号、任务或仓库绑定已变化，或没有访问权限。请从协作页面重新打开。"
		return
	}
	f.target = i
	b.initial = start
	b.login = login
	b.loginChecked = true
	a.codeRead(f)
}

func (a *App) codeRead(f *linkFlow) {
	b, s, i := f.code, &a.collab, f.target
	if b.pending != nil {
		page := *b.pending
		b.pending = nil
		if page.Error == "" && (page.Account == "" || page.User == "" || b.login != "" && !strings.EqualFold(b.login, page.User) || b.account != "" && (page.Account != b.account || page.User != b.user)) {
			page = api.CodePage{Error: "account"}
		}
		if page.Error == "" {
			if b.github != nil {
				if !b.github.accept(b.here, page) {
					b.page = api.CodePage{Error: "repository"}
					return
				}
			} else {
				wantHost := strings.TrimSuffix(s.gitea, "/")
				wantRepo := strings.TrimSuffix(strings.TrimPrefix(i.URL, s.gitea), "/")
				if (page.Provider != "" && page.Provider != "gitea") ||
					(page.Host != "" && page.Host != wantHost) ||
					(page.Repo != "" && page.Repo != wantRepo) ||
					(page.Repository != "" && page.Repository != i.Repository) {
					b.page = api.CodePage{Error: "repository"}
					return
				}
				if b.here.head != "" && (page.Head != b.here.head || page.Base != b.here.base) {
					b.page = api.CodePage{Error: "changed"}
					return
				}
			}
			b.user, b.account = page.User, page.Account
		}
		b.page = page
		if page.Error == "" && b.github != nil && b.here.kind == "pulls" && b.here.page == 1 && b.github.repository != "" && b.autoOpenPull != "" {
			num := b.autoOpenPull
			b.autoOpenPull = ""
			a.codeGo(f, codeLocation{kind: "pull", number: num}, true)
			return
		}
		if page.Text != "" {
			b.lines = strings.Split(strings.TrimSuffix(page.Text, "\n"), "\n")
			if b.here.kind == "diff" {
				b.patch = codeHunks(b.lines)
			}
		}
		return
	}
	loc := b.here
	q := api.CodeQuery{Kind: loc.kind, Number: loc.number, Page: loc.page, Ref: loc.ref, Head: loc.head, Base: loc.base, User: b.user, Account: b.account}
	read := a.collabReadGiteaFn()
	if g := b.github; g != nil {
		read = a.collabReadGitHubFn()
		q.Host, q.Repo, q.Repository = g.host, g.repo, g.repository
	} else {
		q.Host, q.Repo, q.Repository = strings.TrimSuffix(s.gitea, "/"), strings.TrimSuffix(strings.TrimPrefix(i.URL, s.gitea), "/"), i.Repository
	}
	if loc.kind == "identity" {
		q.User = b.login
		q.Account = ""
	}
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 25*time.Second)
	f.cancel = cancel
	f.busy = true
	go func() {
		defer cancel()
		page, err := read(ctx, q)
		if err != nil {
			page = api.CodePage{Error: "offline"}
		}
		a.update(func() {
			if !a.linkActive(f) || f.code != b {
				return
			}
			b.pending = &page
			a.codeCheck(f)
		})
	}()
}

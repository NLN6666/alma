package app

import (
	"context"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

type linkIdentity struct {
	User       string `json:"userId"`
	Project    string `json:"projectId"`
	Task       string `json:"taskId"`
	Version    string `json:"taskVersion"`
	Archived   bool   `json:"archived"`
	Binding    string `json:"bindingId"`
	Repository string `json:"repositoryId"`
	URL        string `json:"repositoryUrl"`
}
type linkSelection struct {
	Epoch                        int
	User, Project, Task, Version string
	URL                          string `json:"url,omitempty"`
}
type linkSession struct {
	selection     linkSelection
	flow          *linkFlow
	returnScrollY float32
}
type linkFlow struct {
	access                                                         panelAccess
	accessChat                                                     string
	accessEdit                                                     panelAccess
	learning                                                       *learningRoom
	swarm                                                          *swarmRoom
	githubHost, githubRepo                                         string
	avatar                                                         *avatarDesk
	design                                                         *designRoom
	dev                                                            *devDesk
	work                                                           *workState
	quote                                                          workQuote
	assist                                                         bool
	directFromTask                                                 bool
	code                                                           *codeBrowser
	key, current, workspace, remote, chat, action, confirm, notice string
	busy                                                           bool
	cancel                                                         context.CancelFunc
	tree                                                           linkTree
	target                                                         linkIdentity
	book                                                           linkBook
	spaces                                                         []api.Workspace
	chats                                                          []api.Thread
}

var validLinkID = regexp.MustCompile(`^` + collabID + `$`)

func linkNumber(v string) bool {
	n, e := strconv.ParseInt(v, 10, 64)
	return e == nil && n >= 0 && strconv.FormatInt(n, 10) == v
}
func decodeCollabLink(raw string, dst any, n int) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &fields) != nil || len(fields) != n {
		return false
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(dst) == nil && d.Decode(new(any)) == io.EOF
}
func (s *collabState) dropFlow() {
	if f := s.links.flow; f != nil && f.learning != nil {
		f.learning.stop()
	}
	if f := s.links.flow; f != nil && f.swarm != nil {
		f.swarm.stop()
	}
	if f := s.links.flow; f != nil && f.dev != nil {
		s.parkDev(f)
	}
	if f := s.links.flow; f != nil && f.code != nil {
		f.code.closeReview()
	}
	if f := s.links.flow; f != nil && f.cancel != nil {
		f.cancel()
	}
	s.links.flow = nil
}
func (a *App) linkKey() string {
	s := &a.collab
	if !s.hasActiveSession() {
		return ""
	}
	user := s.activeUserID()
	if user == "" {
		return ""
	}
	if a.client != nil {
		if !a.client.Remote && loopbackLink(a.client.Base) {
			return linkStoreKey(a.client.Base, s.panel, user)
		}
		return ""
	}
	if a.client == nil && (s.native.readCode != nil || s.native.readGitHub != nil || s.native.inspectGitea != nil || s.native.mutateGitea != nil) {
		return linkStoreKey("http://127.0.0.1:23001", s.panel, user)
	}
	return ""
}

var localLinkServer = regexp.MustCompile(`^https?://(localhost|127\.0\.0\.1|\[::1\]):[0-9]+$`)

func loopbackLink(base string) bool { return localLinkServer.MatchString(base) }
func (a *App) linkActive(f *linkFlow) bool {
	if !a.collab.shown || a.collab.links.flow != f || f.current != a.current || f.key == "" {
		return false
	}
	if f.key == a.linkKey() {
		return true
	}
	// Allow direct native Design/Swarm/Learning subflows to run against the
	// unified CollabPanel session even when no local alma-server is attached.
	return a.client == nil && f.directFromTask && (f.design != nil || f.swarm != nil || f.learning != nil) &&
		a.collab.hasActiveSession() && f.key == linkStoreKey("http://127.0.0.1:23001", a.collab.panel, a.collab.activeUserID())
}
func (a *App) loadLink(f *linkFlow, workspace, action string) {
	s := &a.collab
	if f.busy || !a.linkActive(f) {
		return
	}
	if a.client == nil {
		f.notice = "请连接本机 Alma 服务后重试。"
		return
	}
	f.busy = true
	f.action = action
	f.notice = ""
	f.confirm = ""
	ctx, cancel := context.WithTimeout(a.ctx, 12*time.Second)
	f.cancel = cancel
	client := a.client
	go func() {
		defer cancel()
		rows, err := client.Workspaces(ctx, true, false)
		var tree linkTree
		var chats []api.Thread
		if err == nil && workspace != "" {
			tree, err = inspectLinkTree(ctx, rows, workspace)
			if err == nil && action == "dev" {
				err = checkWorkTrust(ctx, client, tree.Root)
			} else if err == nil && (f.target.Task != "" || action == "return") {
				chats, err = client.Threads(ctx, false)
			}
		}
		a.update(func() {
			if !a.linkActive(f) {
				return
			}
			f.busy = false
			if err != nil {
				if action == "dev" {
					s.dropFlow()
					s.status = err.Error()
					return
				}
				f.notice = errLinkTree.Error()
				if err == errLinkGit {
					f.notice = err.Error()
				}
				return
			}
			if action == "list" {
				f.spaces = rows
				return
			}
			if action != "inspect" && action != "return" && action != "unlink" && (tree.Root != f.tree.Root || tree.Path != f.tree.Path || tree.RootPath != f.tree.RootPath || tree.Branch != f.tree.Branch || tree.Remotes[f.remote] != f.tree.Remotes[f.remote]) {
				if action == "dev" {
					s.dropFlow()
					s.status = "工作树或远端已变化，请重新选择。"
					return
				}
				f.notice = "工作树或远端已变化，请重新选择。"
				return
			}
			if action != "unlink" {
				f.tree = tree
			}
			if action != "dev" {
				f.chats = chats
			}
			f.workspace = workspace
			f.busy = true
			if s.hasActiveSession() && s.native.session != nil && s.native.session.Client != nil {
				if action == "work" {
					a.collabResolveWorkNative(f)
				} else {
					a.collabResolveFlowNative(f, false)
				}
				return
			}
			f.busy = false
			s.dropFlow()
			s.status = "请先登录并退出角色预览。"
		})
	}()
}
func (f *linkFlow) thread(id string) *api.Thread {
	for j := range f.chats {
		t := &f.chats[j]
		if t.ID == id && t.WorkspaceID != nil && *t.WorkspaceID == f.workspace && !t.IsIncognito {
			return t
		}
	}
	return nil
}
func (f *linkFlow) prepareTaskAccess(thread string) {
	// A different task uses no choices from a previous task. Still show
	// the existing chat-wide opt-out before the user confirms the new link.
	f.access = panelAccess{off: f.book.NoAgent[thread]}
}
func (a *App) applyLinkResolved(f *linkFlow, i linkIdentity, ok bool) {
	s := &a.collab
	if !ok || i.User != f.target.User || i.Project != f.target.Project || i.Task != f.target.Task || i.Task != "" && !linkNumber(i.Version) || i.Task == "" && i.Version != "" ||
		(i.Binding != "" || i.Repository != "" || i.URL != "") && (!validLinkID.MatchString(i.Binding) || !linkNumber(i.Repository) || i.Repository == "0" || i.URL == "" || collabBase(i.URL) != i.URL) {
		// The bridge also returns unavailable on transport failure. Hide the
		// editor, but leave its scoped draft behind the next successful resolve.
		s.dropFlow()
		s.status = "无法验证关联。请检查网络、账号和任务权限后重新打开。"
		return
	}
	if f.action == "design" {
		if i.Task == "" || i.Archived || i.Version != f.target.Version || f.design == nil {
			s.dropFlow()
			s.status = errDesignVersion.Error()
			return
		}
		a.designResolved(f, i)
		return
	}
	book, err := readLinks(f.key)
	if err != nil || book.Revision != f.book.Revision {
		s.dropFlow()
		s.status = "关联已变化或不可读取，请重新选择。"
		return
	}
	t := f.tree
	b := book.Roots[t.Root]
	if f.action == "unlink" && b.Project == i.Project {
		book.bind(t.Root, localBinding{})
		a.finishLink(f, book, nil)
		return
	}
	if f.action == "inspect" {
		if f.target.Version != i.Version {
			s.dropFlow()
			s.status = "任务版本已变化，请重新打开。"
			return
		}
		f.target = i
		f.remote = t.candidate(b, i, s.gitea)
		f.spaces = nil
		return
	}
	if f.action == "return" {
		edge := book.Chats[f.current]
		if !t.matches(b, i, s.gitea) || f.thread(f.current) == nil || i.Task != "" && (edge.Workspace != t.Workspace || edge.Directory != linkDigest(t.Path) || edge.Root != t.Root) {
			s.dropFlow()
			s.status = "路径、仓库或工作区已变化。请在项目中重新关联。"
			return
		}
		s.dropFlow()
		if !s.hasActiveSession() {
			s.status = "请先登录并退出角色预览。"
			return
		}
		tab := "overview"
		if i.Task != "" {
			tab = "tasks"
		}
		if cur := s.native.ws.current(); cur != nil && cur.Kind == routeProject && cur.ProjectID == i.Project && (cur.Tab == "canvas" || cur.Tab == "tasks") {
			tab = cur.Tab
		}
		s.shown = true
		a.collabNavTo(collabNavEntry{
			Kind:           routeProject,
			ProjectID:      i.Project,
			Tab:            tab,
			TaskID:         i.Task,
			Filter:         "active",
			DeadlineFilter: "all",
		})
		return
	}
	if f.target != i {
		s.dropFlow()
		s.status = "任务或仓库已变化，请重新选择。"
		return
	}
	if f.action == "dev" {
		if f.dev == nil || i.Archived || i.Task == "" || !t.matches(b, i, s.gitea) || !a.tpTrusted(t.Root) {
			s.dropFlow()
			s.status = "任务或工作区信任已变化，请重新选择。"
			return
		}
		a.runDev(f)
		return
	}
	if f.action == "bind" {
		next := t.binding(i, f.remote)
		if !t.matches(next, i, s.gitea) {
			f.notice = t.bindingHint(b, i, s.gitea, f.remote)
			return
		}
		book.bind(t.Root, next)
		a.finishLink(f, book, nil)
		return
	}
	if !t.matches(b, i, s.gitea) {
		f.notice = t.bindingHint(b, i, s.gitea, f.remote)
		return
	}
	if f.action == "detach" && book.Chats[f.chat].Task == i.Task {
		book.detach(f.chat)
		a.finishLink(f, book, nil)
		return
	}
	if i.Task == "" {
		return
	}
	if f.action == "new" && !i.Archived {
		f.busy = true
		client := a.client
		ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
		f.cancel = cancel
		go func() {
			defer cancel()
			chat, e := client.CreateThread(ctx, map[string]any{"workspaceId": t.Workspace})
			a.update(func() {
				if !a.linkActive(f) {
					return
				}
				f.busy = false
				if e != nil || chat == nil || chat.ID == "" || chat.WorkspaceID == nil || *chat.WorkspaceID != t.Workspace {
					f.notice = "无法确认新对话，请先检查对话列表。"
					return
				}
				a.mergeThreadMeta(*chat)
				f.chat = chat.ID
				a.loadLink(f, t.Workspace, "attach")
			})
		}()
		return
	}
	chat := f.thread(f.chat)
	if chat == nil {
		f.notice = "对话已移动或不可用。"
		return
	}
	if f.action == "attach" && !i.Archived {
		book.attach(t.Root, t.Workspace, f.chat, i.Task, linkDigest(t.Path))
		book.setPanelTaskAccess(f.chat, f.access)
		a.finishLink(f, book, chat)
		return
	}
	if book.Chats[f.chat] == (localChat{t.Root, t.Workspace, i.Task, linkDigest(t.Path)}) {
		switch f.action {
		case "permissions":
			if !i.Archived || !f.accessEdit.writes() {
				book.setPanelTaskAccess(f.chat, f.accessEdit)
				a.finishLink(f, book, nil)
			}
		case "open":
			a.enterLinkedChat(chat)
		}
	}
}
func (a *App) enterLinkedChat(chat *api.Thread) {
	a.collab.invalidatePanelAccess()
	a.collab.dropFlow()
	a.mergeThreadMeta(*chat)
	a.pushNav(chat.ID)
	a.openThread(chat.ID)
}
func (a *App) finishLink(f *linkFlow, b linkBook, chat *api.Thread) {
	if !b.save(f.key) {
		f.notice = "另一窗口已更新关联，请重新打开。"
		return
	}
	f.book = b
	a.collab.invalidatePanelAccess()
	a.cmp.capsLinks = cmpCapsLinkCache{}
	f.notice = "本机关联已更新。"
	f.confirm = ""
	f.accessChat = ""
	if chat != nil {
		a.enterLinkedChat(chat)
	}
}

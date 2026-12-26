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
	nonce     string
	selection linkSelection
	flow      *linkFlow
}
type linkFlow struct {
	learning                                                       *learningRoom
	swarm                                                          *swarmRoom
	githubHost, githubRepo                                         string
	avatar                                                         *avatarDesk
	design                                                         *designRoom
	dev                                                            *devDesk
	work                                                           *workState
	quote                                                          workQuote
	assist                                                         bool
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
	if s.pending.Type == "resolve" || s.pending.Type == "resolveCode" || s.pending.Type == "resolveWork" || s.pending.Type == "openLink" || s.pending.Type == "offerPull" {
		if s.timer != nil {
			s.timer.Stop()
		}
		s.pending = collabMessage{}
	}
}
func (s *collabState) contextEvent(source string, m collabMessage) {
	var next linkSelection
	fields := 5
	if m.Type == "openCode" {
		fields++
	}
	if !s.ready || s.links.nonce == "" || s.links.nonce != m.ID || !decodeCollabLink(m.Payload, &next, fields) || next.Epoch <= s.links.selection.Epoch {
		return
	}
	if m.Type == "openCode" && (s.gitea == "" || next.Project == "" || !strings.HasPrefix(next.URL, s.gitea)) {
		return
	}
	if next.User != "" && !validLinkID.MatchString(next.User) {
		return
	}
	if next.Project != "" {
		match := collabRoute.FindStringSubmatch(s.route(source))
		if next.User == "" || match == nil || !strings.EqualFold(match[4], next.Project) {
			return
		}
		if next.Task != "" && (!validLinkID.MatchString(next.Task) || !linkNumber(next.Version) || collabURL(source).Query().Get("task") != next.Task) {
			return
		}
	} else if next.Task != "" || next.Version != "" {
		return
	}
	s.dropFlow()
	if next.User == "" || next.User != s.links.selection.User {
		s.designDrafts = nil
	}
	s.links.selection = next
	if s.host != nil {
		s.host.wakeAvatar()
	}
	if next.Project != "" && s.shown && !s.blocked && !s.confirmClose && s.pending.ID == "" {
		s.links.flow = &linkFlow{target: linkIdentity{Project: next.Project, Task: next.Task, User: next.User, Version: next.Version}}
		s.links.flow.assist = m.Type == "assist"
		if m.Type == "openCode" {
			s.links.flow.code = &codeBrowser{url: next.URL}
		}
	}
}
func (a *App) linkKey() string {
	s := &a.collab
	if !s.ready || s.oauth || s.blocked || s.links.selection.User == "" || a.client == nil || a.client.Remote || !loopbackLink(a.client.Base) {
		return ""
	}
	return linkStoreKey(a.client.Base, s.panel, s.links.selection.User)
}

var localLinkServer = regexp.MustCompile(`^https?://(localhost|127\.0\.0\.1|\[::1\]):[0-9]+$`)

func loopbackLink(base string) bool { return localLinkServer.MatchString(base) }
func (a *App) linkActive(f *linkFlow) bool {
	return a.collab.shown && a.collab.links.flow == f && f.current == a.current && f.key != "" && f.key == a.linkKey()
}
func (a *App) loadLink(f *linkFlow, workspace, action string) {
	s := &a.collab
	if f.busy || s.pending.ID != "" || !a.linkActive(f) {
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
			payload, _ := json.Marshal(map[string]any{"user": f.target.User, "epoch": s.links.selection.Epoch, "project": f.target.Project, "task": f.target.Task})
			if action == "work" {
				s.send("resolveWork", string(payload))
			} else {
				s.send("resolve", string(payload))
			}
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
func (a *App) linkResolved(f *linkFlow, raw string) {
	if !a.linkActive(f) {
		return
	}
	s := &a.collab
	f.busy = false
	if f.code != nil {
		a.codeResolved(f, raw)
		return
	}
	if f.action == "work" && f.work != nil {
		a.workResolved(f, raw)
		return
	}
	var i linkIdentity
	if !decodeCollabLink(raw, &i, 8) || i.User != f.target.User || i.Project != f.target.Project || i.Task != f.target.Task || i.Task != "" && !linkNumber(i.Version) || i.Task == "" && i.Version != "" ||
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
		f.remote = ""
		f.spaces = nil
		if t.matches(b, i, s.gitea) {
			f.remote = b.Remote
		} else if b.Project != "" {
			f.notice = "已有项目、路径或仓库不匹配。请核对后重新关联。"
		}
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
		s.send("openLink", strings.Join([]string{i.User, strconv.Itoa(s.links.selection.Epoch), i.Project, i.Task}, "|"))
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
			f.notice = "请选择与已配置 Gitea 实例和项目一致的 HTTPS 远端。"
			return
		}
		book.bind(t.Root, next)
		a.finishLink(f, book, nil)
		return
	}
	if !t.matches(b, i, s.gitea) {
		f.notice = "关联已失配，请重新关联。"
		return
	}
	if f.action == "detach" && book.Chats[f.chat].Task == i.Task {
		delete(book.Chats, f.chat)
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
		a.finishLink(f, book, chat)
		return
	}
	if f.action == "open" && book.Chats[f.chat] == (localChat{t.Root, t.Workspace, i.Task, linkDigest(t.Path)}) {
		a.enterLinkedChat(chat)
	}
}
func (a *App) enterLinkedChat(chat *api.Thread) {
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
	f.notice = "本机关联已更新。"
	f.confirm = ""
	if chat != nil {
		a.enterLinkedChat(chat)
	}
}

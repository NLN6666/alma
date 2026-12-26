package app

import (
	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
	"sort"
)

func (a *App) linkReturn(c *ui.Context, p *theme.Palette) {
	s := &a.collab
	if s.shown || a.current == "" || s.pending.ID != "" || a.linkKey() == "" {
		return
	}
	root := a.threadProjectWS(a.current)
	chat := a.threadByID(a.current)
	if root == nil || chat == nil || chat.WorkspaceID == nil {
		return
	}
	if !sButton(c.Key("collab-back"), p, btnGhost, "返回关联任务或项目", false).Clicked() {
		return
	}
	key := a.linkKey()
	book, err := readLinks(key)
	binding := book.Roots[root.ID]
	edge := book.Chats[chat.ID]
	s.shown = true
	s.dropFlow()
	s.status = ""
	if err != nil || binding.Project == "" || edge.Task != "" && (edge.Root != root.ID || edge.Workspace != *chat.WorkspaceID) {
		s.status = "当前工作区没有匹配的关联。请打开项目或任务并选择关联。"
		return
	}
	f := &linkFlow{key: key, current: a.current, book: book, target: linkIdentity{User: s.links.selection.User, Project: binding.Project, Task: edge.Task}}
	s.links.flow = f
	a.loadLink(f, *chat.WorkspaceID, "return")
}

func (a *App) linkView(c *ui.Context, p *theme.Palette, f *linkFlow) {
	s := &a.collab
	if f.key == "" {
		f.key = a.linkKey()
		f.current = a.current
		var err error
		f.book, err = readLinks(f.key)
		if f.key == "" || err != nil {
			s.dropFlow()
			s.status = "请连接本机 Alma 服务后重试。"
			return
		}
		a.loadLink(f, "", "list")
	}
	if !a.linkActive(f) {
		s.dropFlow()
		return
	}
	if f.learning != nil {
		a.learningView(c, p, f)
		return
	}
	if f.swarm != nil {
		a.swarmView(c, p, f)
		return
	}
	if f.avatar != nil {
		a.avatarView(c, p, f)
		return
	}
	if f.design != nil {
		a.designView(c, p, f)
		return
	}
	if f.dev != nil {
		if !a.tpTrusted(f.tree.Root) {
			s.dropFlow()
			s.status = "工作区不再受信任，已暂停开发。"
			return
		}
		a.devView(c, p, f)
		return
	}
	text := func(label string) { ui.Text(c, label).TextColor(p.Foreground).FontSize(13).MaxLines(3) }
	button := func(key, label string) bool {
		return mgBtn(c.Key(key), p, btnOpt{Label: label, V: btnOutline, Sm: true, Disabled: f.busy}).Clicked()
	}
	ui.Scroll(c.Key("links")).Grow(1).FillWidth().MinHeight(0).Children(func() {
		ui.Column(c).Padding(20).Gap(9).FillWidth().Children(func() {
			if sButton(c.Key("cancel-link"), p, btnGhost, "取消，返回协作页面", false).Clicked() {
				s.dropFlow()
				return
			}
			text("项目 ID · " + f.target.Project)
			if f.target.Task != "" {
				text("任务 ID · " + f.target.Task + "  版本 " + f.target.Version)
			}
			if f.notice != "" {
				text(f.notice)
			}
			if f.busy {
				text("正在核对身份、权限和本地工作树…")
				return
			}
			if f.work != nil {
				a.workView(c, p, f, button)
				return
			}
			if f.assist {
				text("交给 AI · 选择已关联的工作树和对话。发送前可以删减引用。")
			}
			if f.confirm != "" {
				text(f.confirm)
				if button("confirm", "确认操作") {
					f.confirm = ""
					a.loadLink(f, f.workspace, f.action)
				}
				if button("back", "返回选择") {
					f.confirm = ""
				}
				return
			}
			if f.spaces != nil || f.workspace == "" {
				if f.target.Task != "" && learningEnabled() && button("learning", "项目学习 · 证据与经验") {
					a.openLearning(f, "")
					return
				}
				if !webBuild && f.target.Task != "" && swarmEnabled() && button("swarm", "成员与分身 · 打开任务讨论") {
					f.swarm = &swarmRoom{selected: map[string]bool{}, purpose: "discuss"}
					a.swarmSend(f, []swarmRequest{{Op: "sync"}}, nil)
					return
				}
				if !webBuild && a.githubChooser(c, p, f, button, text) {
					return
				}
				if i := f.target; i.Task != "" && !i.Archived && !webBuild && designEnabled() && button("design", "Design · 打开设计画布") {
					f.design = &designRoom{}
					a.designRequest(f, "open", designAsset{})
					return
				}
				text("选择实际工作区。子工作树沿用根项目关联，执行目录仍为所选工作树。")
				for _, w := range f.spaces {
					if w.IsTemporary || sbWsArchived(&w) {
						continue
					}
					text(w.Name + " · " + w.Path)
					if w.RemoteHostID != nil {
						text("远程目录尚未映射，不能作为本机目标。")
						continue
					}
					if button("ws:"+w.ID, "选择工作区 · "+w.ID) {
						a.loadLink(f, w.ID, "inspect")
						return
					}
				}
				for root, b := range f.book.Roots {
					if b.Project == f.target.Project && button("remove:"+root, "解除根工作区关联 · "+root) {
						f.tree.Root = root
						f.action = "unlink"
						f.confirm = "仅移除此工作区与项目、任务对话的本机关联，保留文件和对话。"
					}
				}
				return
			}
			t, i := f.tree, f.target
			b := f.book.Roots[t.Root]
			text("根工作区 · " + t.Root + " · " + t.RootPath)
			text("实际目录 · " + t.Path + "  " + t.Branch)
			if i.URL != "" {
				text("项目仓库 · " + i.URL + "  ID " + i.Repository)
				text("绑定 ID · " + i.Binding)
			} else {
				text("项目没有可验证的仓库绑定，仅关联项目和对话。")
			}
			var names []string
			for name := range t.Remotes {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				url := t.Remotes[name]
				if url == "" {
					text(name + " · 请使用不含凭据的单一 HTTPS 地址")
					continue
				}
				text(name + " · " + url)
				if i.URL != "" && url == i.URL && button("remote:"+name, "选择远端 · "+name) {
					f.remote = name
				}
			}
			if f.remote != "" {
				text("已选择 · " + f.remote)
			}
			if !t.matches(b, i, s.gitea) || f.remote != b.Remote {
				if b.Project != "" {
					text("原项目 ID · " + b.Project)
				}
				if t.matches(t.binding(i, f.remote), i, s.gitea) {
					if button("bind", "关联此工作区") {
						f.action = "bind"
						f.confirm = "将 " + t.RootPath + " 关联到 " + i.Project + "。改绑其他项目将移除原任务关联，不删除对话。"
					}
				} else {
					text("请核对 Gitea 配置和远端，确认匹配后再关联。")
				}
				return
			}
			text("已关联 · " + i.Project)
			if !webBuild && avatarEnabled() && button("avatar", "项目分身与预授权 (ADE)") {
				f.avatar = &avatarDesk{}
				return
			}
			if i.URL != "" && button("browse", "浏览关联仓库") {
				f.code = &codeBrowser{url: i.URL}
				a.codeGo(f, codeLocation{kind: "identity"}, false)
				return
			}
			if i.Task == "" {
				return
			}
			if !i.Archived && !webBuild && devEnabled() {
				if !a.tpTrusted(t.Root) {
					text("轻量开发需要受信任的本地工作区。请先在项目菜单核对信任设置。")
				} else if button("dev", "轻量开发") {
					f.dev = &devDesk{client: a.client}
					a.devRequest(f, "list", ".")
					return
				}
			}
			if i.Archived {
				text("已归档，只能打开已关联对话。")
			} else if button("new", "新建并关联对话") {
				f.action = "new"
				f.confirm = "在 " + t.Path + " 新建空白对话，不发送消息。"
			}
			for _, chat := range f.chats {
				if chat.WorkspaceID == nil || *chat.WorkspaceID != t.Workspace || chat.IsIncognito {
					continue
				}
				edge := f.book.Chats[chat.ID]
				same := edge == (localChat{t.Root, t.Workspace, i.Task, linkDigest(t.Path)})
				if i.Archived && !same {
					continue
				}
				text(chat.Title + " · " + chat.ID)
				if same {
					if !i.Archived && button("work:"+chat.ID, "引用任务与交付 · "+chat.Title) {
						f.chat = chat.ID
						f.work = &workState{model: a.pickModelFor(chat.ID), op: "preview"}
						a.loadLink(f, t.Workspace, "work")
						return
					}
					if button("open:"+chat.ID, "打开已关联对话") {
						f.chat = chat.ID
						a.loadLink(f, t.Workspace, "open")
						return
					}
					if button("detach:"+chat.ID, "解除对话关联") {
						f.chat = chat.ID
						f.action = "detach"
						f.confirm = "解除关联，保留对话和历史消息。"
					}
				} else if button("attach:"+chat.ID, "关联此对话") {
					f.chat = chat.ID
					f.action = "attach"
					f.confirm = "关联对话 " + chat.ID + "，不移动历史消息。"
					if edge.Task != "" {
						f.confirm += " 将替换原任务关联：" + edge.Task
					}
				}
			}
		})
	})
}

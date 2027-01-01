package app

import (
	"path/filepath"
	"sort"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) linkReturn(c *ui.Context, p *theme.Palette) {
	s := &a.collab
	key := a.linkKey()
	if s.shown || a.current == "" || key == "" {
		return
	}
	root := a.threadProjectWS(a.current)
	chat := a.threadByID(a.current)
	if root == nil || chat == nil || chat.WorkspaceID == nil {
		return
	}
	book, err := readLinks(key)
	binding := book.Roots[root.ID]
	edge := book.Chats[chat.ID]
	if err == nil && binding.Project != "" && !chat.IsIncognito && (edge.Task == "" || edge.Root == root.ID && edge.Workspace == *chat.WorkspaceID) {
		blocked := book.panelReadBlocked(chat.ID)
		label := i18n.T("chat.tools.collab.blockChatAccess", "Disable agent access for this chat")
		if blocked {
			if edge.Task == "" {
				label = i18n.T("chat.tools.collab.allowChatAccess", "Restore agent access for this workspace chat")
			} else {
				label = i18n.T("chat.tools.collab.allowChatRead", "Allow read-only agent access for this chat")
			}
		}
		if sButton(c.Key("collab-grant-stop"), p, btnGhost, label, false).Clicked() {
			book.setPanelRead(chat.ID, blocked)
			if book.save(key) {
				s.invalidatePanelAccess()
				a.cmp.capsLinks = cmpCapsLinkCache{}
			} else {
				a.showToast(i18n.T("chat.tools.collab.accessChanged", "The link has changed. Reopen task permissions and try again."))
			}
			return
		}
	}
	if !sButton(c.Key("collab-back"), p, btnGhost, "返回关联任务或项目", false).Clicked() {
		return
	}
	user := s.activeUserID()
	if user == "" {
		return
	}
	s.shown = true
	s.dropFlow()
	s.status = ""
	if err != nil || binding.Project == "" || edge.Task != "" && (edge.Root != root.ID || edge.Workspace != *chat.WorkspaceID) {
		s.status = "当前工作区没有匹配的关联。请打开项目或任务并选择关联。"
		return
	}
	s.links.selection.Epoch++
	s.links.selection.User = user
	s.links.selection.Project = binding.Project
	s.links.selection.Task = edge.Task
	f := &linkFlow{key: key, current: a.current, book: book, target: linkIdentity{User: user, Project: binding.Project, Task: edge.Task}}
	s.links.flow = f
	a.loadLink(f, *chat.WorkspaceID, "return")
}

func (a *App) linkView(c *ui.Context, p *theme.Palette, f *linkFlow) {
	cp := a.collabTheme(p)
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
		a.learningView(c, cp.pal, f)
		return
	}
	if f.swarm != nil {
		a.swarmView(c, cp.pal, f)
		return
	}
	if f.avatar != nil {
		a.avatarView(c, cp.pal, f)
		return
	}
	if f.design != nil {
		a.designView(c, cp.pal, f)
		return
	}
	if f.dev != nil {
		if !a.tpTrusted(f.tree.Root) {
			s.dropFlow()
			s.status = "工作区不再受信任，已暂停开发。"
			return
		}
		a.devView(c, cp.pal, f)
		return
	}
	text := func(label string) { ui.Text(c, label).TextColor(cp.ink).FontSize(13).MaxLines(3) }
	button := func(key, label string) bool {
		return mgBtn(c.Key(key), cp.pal, btnOpt{Label: label, V: btnOutline, Sm: true, Disabled: f.busy}).Clicked()
	}

	projName := a.collabProjectTitleByID(f.target.Project)
	taskTitle := a.collabTaskTitleByID(f.target.Project, f.target.Task)

	ui.Scroll(c.Key("links")).Grow(1).FillWidth().MinHeight(0).Background(cp.shell).Children(func() {
		cpPageSheet(c, cp, 880, func() {
			// Top navigation row
			ui.Row(c.Key("links-top")).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				if mgBtn(c.Key("cancel-link"), cp.pal, btnOpt{Label: "取消，返回协作页面", V: btnGhost, Icon: cpIcArrowLeft, Sm: true}).Clicked() {
					a.collabLeaveFlow()
					return
				}
				ui.Box(c).Grow(1)
				if f.assist {
					cpStatusPill(c, cp, "ready", "AI 引用与交付")
				} else {
					cpStatusPill(c, cp, "locked", "本地工作区关联")
				}
			})

			// Target Context Card (human-readable titles + compact short-ID chips)
			cpCard(c, cp, "links-target", cp.cardPad(), func() {
				heading := projName
				sub := ""
				if taskTitle != "" {
					heading = taskTitle
					sub = projName
				}
				if heading == "" {
					if f.target.Task != "" {
						heading = "关联任务工作区"
					} else {
						heading = "关联项目工作区"
					}
				}
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Wrap().Children(func() {
					ui.Row(c).Size(38, 38).Radius(10).Background(cp.brandSoft).Border(1, cp.brandBorder).
						Justify(ui.Center).AlignItems(ui.Center).Shrink(0).Children(func() {
						ic := cpIcFolderKanban
						if f.assist {
							ic = cpIcSparkles
						}
						ui.Icon(c, ic).Size(18, 18).TextColor(cp.brand)
					})
					ui.Column(c).Grow(1).MinWidth(200).Gap(3).Children(func() {
						ui.Text(c, heading).FontSize(18).FontWeight(650).TextColor(cp.ink).Wrap()
						ui.Text(c, "关联后，此工作区的 Agent 可按当前账号权限查看和操作所有公开项目，提交标注「Agent代」。").FontSize(12).TextColor(cp.muted).Wrap()
						if sub != "" {
							ui.Text(c, sub).FontSize(12.5).TextColor(cp.muted)
						}
					})
				})
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
					cpMonoChip(c, cp, "项目 "+cpShortID(f.target.Project))
					if f.target.Task != "" {
						vLbl := "任务 " + cpShortID(f.target.Task)
						if f.target.Version != "" {
							vLbl += " · v" + f.target.Version
						}
						cpMonoChip(c, cp, vLbl)
					}
				})
				if f.assist && f.work == nil {
					cpBanner(c, cp, "links-assist-note", "info", "", "选择已关联的工作树和对话以引用任务并交付；发送前可以删减引用。", nil)
				}
				if f.target.Task != "" && !f.busy && f.work == nil && f.confirm == "" && (f.spaces != nil || f.workspace == "") {
					hasTools := learningEnabled() || (!webBuild && swarmEnabled()) || (!f.target.Archived && !webBuild && designEnabled())
					if hasTools {
						cpDivider(c, cp)
						ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
							ui.Text(c, "任务扩展工具").FontSize(12).FontWeight(550).TextColor(cp.muted)
							if learningEnabled() && mgBtn(c.Key("learning"), cp.pal, btnOpt{Label: "项目学习", AriaLabel: "项目学习 · 证据与经验", V: btnOutline, Icon: cpIcBookOpen, Sm: true}).Clicked() {
								a.openLearning(f, "")
								return
							}
							if !webBuild && swarmEnabled() && mgBtn(c.Key("swarm"), cp.pal, btnOpt{Label: "成员与分身", AriaLabel: "成员与分身 · 打开任务讨论", V: btnOutline, Icon: cpIcUsers, Sm: true}).Clicked() {
								f.swarm = &swarmRoom{selected: map[string]bool{}, purpose: "discuss"}
								a.swarmSend(f, []swarmRequest{{Op: "sync"}}, nil)
								return
							}
							if i := f.target; !i.Archived && !webBuild && designEnabled() && mgBtn(c.Key("design"), cp.pal, btnOpt{Label: "Design 设计画布", AriaLabel: "Design · 打开设计画布", V: btnOutline, Icon: cpIcPalette, Sm: true}).Clicked() {
								f.design = &designRoom{}
								a.designRequest(f, "open", designAsset{})
								return
							}
						})
					}
				}
			})

			if f.notice != "" {
				cpBanner(c, cp, "links-notice", "info", "", f.notice, nil)
			}
			if f.busy {
				cpCard(c, cp, "links-busy", 24, func() {
					ui.Text(c, "正在核对身份、权限和本地工作树…").FontSize(13).TextColor(cp.muted)
				})
				return
			}
			if f.work != nil {
				a.workView(c, cp.pal, f, button)
				return
			}
			if f.confirm != "" {
				cpCard(c, cp, "links-confirm", cp.cardPad(), func() {
					if f.action == "new" || f.action == "attach" {
						f.access.view(c, cp)
					}
					cpBanner(c, cp, "links-confirm-box", "warn", "请确认此操作", f.confirm, func() {
						if mgBtn(c.Key("back"), cp.pal, btnOpt{Label: "返回选择", V: btnGhost, Sm: true}).Clicked() {
							f.confirm = ""
						}
						if mgBtn(c.Key("confirm"), cp.pal, btnOpt{Label: "确认操作", V: btnPrimary, Sm: true}).Clicked() {
							f.confirm = ""
							a.loadLink(f, f.workspace, f.action)
						}
					})
				})
				return
			}

			// Workspace selection list
			if f.spaces != nil || f.workspace == "" {
				if !webBuild && a.githubChooser(c, cp.pal, f, button, text) {
					return
				}
				cpCard(c, cp, "links-ws-card", cp.cardPad(), func() {
					ui.Column(c).Gap(2).Children(func() {
						ui.Text(c, "选择本地工作区").FontSize(15.5).FontWeight(640).TextColor(cp.ink)
						ui.Text(c, "子工作树沿用根项目关联，执行目录仍为所选工作树。").FontSize(12.5).TextColor(cp.muted)
					})
					wsShown := 0
					for _, w := range f.spaces {
						if w.IsTemporary || sbWsArchived(&w) {
							continue
						}
						wsShown++
						ws := w
						displayName := ws.Name
						if displayName == "" || displayName == ws.Path {
							displayName = filepath.Base(ws.Path)
						}
						b, isLinked := f.book.Roots[ws.ID]
						linkedHere := isLinked && b.Project == f.target.Project
						ui.Row(c.Key("wsrow-"+ws.ID)).FillWidth().Padding(12, 14).Gap(12).AlignItems(ui.Center).
							Radius(10).Background(cp.surfaceSubtle).Border(1, cp.line).Children(func() {
							emblemBg, emblemBd, emblemFg := cp.surfaceWell, cp.line, cp.muted
							if linkedHere {
								emblemBg, emblemBd, emblemFg = cp.done.bg, cp.done.border, cp.done.dot
							}
							ui.Row(c).Size(36, 36).Radius(8).Background(emblemBg).Border(1, emblemBd).
								Justify(ui.Center).AlignItems(ui.Center).Shrink(0).Children(func() {
								ui.Icon(c, cpIcFolder).Size(17, 17).TextColor(emblemFg)
							})
							ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
								ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
									ui.Text(c, displayName).FontSize(14).FontWeight(600).TextColor(cp.ink).MaxLines(1)
									if linkedHere {
										cpStatusPill(c, cp, "done", "已关联本项目")
									}
								})
								ui.Text(c, ws.Path).FontSize(12).TextColor(cp.muted).MaxLines(1)
							})
							if ws.RemoteHostID != nil {
								cpTagPill(c, cp, "locked", "远程目录未映射")
								return
							}
							v := btnOutline
							if linkedHere || f.assist {
								v = btnPrimary
							}
							if mgBtn(c.Key("ws:"+ws.ID), cp.pal, btnOpt{
								Label:     "选择工作区",
								AriaLabel: "选择工作区 · " + ws.ID,
								V:         v,
								Sm:        true,
								Disabled:  f.busy,
							}).Clicked() {
								a.loadLink(f, ws.ID, "inspect")
								return
							}
						})
					}
					if wsShown == 0 {
						cpEmptyState(c, cp, cpIcFolder, "暂无可用的本地工作区", "请先在 Alma 中添加一个本地项目目录。", nil)
					}

					// Existing project root associations that can be removed
					var linkedRoots []string
					for root, b := range f.book.Roots {
						if b.Project == f.target.Project {
							linkedRoots = append(linkedRoots, root)
						}
					}
					sort.Strings(linkedRoots)
					if len(linkedRoots) > 0 {
						cpDivider(c, cp)
						ui.Text(c, "已关联到本项目的根工作区").FontSize(12).FontWeight(600).TextColor(cp.muted)
						for _, root := range linkedRoots {
							rID := root
							rLabel := rID
							for _, w := range f.spaces {
								if w.ID == rID && w.Name != "" {
									rLabel = w.Name + " · " + w.Path
									break
								}
							}
							ui.Row(c.Key("rmrow-"+rID)).FillWidth().Padding(8, 12).Gap(10).AlignItems(ui.Center).
								Radius(8).Background(cp.surfaceSubtle).Border(1, cp.line).Children(func() {
								ui.Text(c, rLabel).FontSize(12.5).TextColor(cp.ink).Grow(1).MaxLines(1)
								if mgBtn(c.Key("remove:"+rID), cp.pal, btnOpt{
									Label:     "解除关联",
									AriaLabel: "解除根工作区关联 · " + rID,
									V:         btnDanger,
									Sm:        true,
									Disabled:  f.busy,
								}).Clicked() {
									f.tree.Root = rID
									f.action = "unlink"
									f.confirm = "仅移除此工作区与项目、任务对话的本机关联，保留文件和对话。"
								}
							})
						}
					}
				})
				return
			}

			// Inspected workspace, Git remotes & binding status card
			t, i := f.tree, f.target
			b := f.book.Roots[t.Root]
			wsBound := t.matches(b, i, s.gitea) && f.remote == b.Remote
			cpCard(c, cp, "links-inspect", cp.cardPad(), func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(c, "工作树与仓库核验").FontSize(15.5).FontWeight(640).TextColor(cp.ink).Grow(1)
					if t.Branch != "" {
						cpMonoChip(c, cp, "分支 "+t.Branch)
					}
				})
				cpSubtleCard(c, cp, "links-paths", 12, func() {
					ui.Text(c, "根工作区："+t.RootPath).FontSize(12.5).TextColor(cp.ink).Wrap()
					ui.Text(c, "实际目录："+t.Path).FontSize(12).TextColor(cp.muted).Wrap()
					if i.URL != "" {
						ui.Text(c, "项目仓库："+i.URL+"（ID "+i.Repository+" · 绑定 "+cpShortID(i.Binding)+"）").FontSize(12).TextColor(cp.muted).Wrap()
					} else {
						ui.Text(c, "项目没有可验证的仓库绑定，仅关联项目和对话。").FontSize(12).TextColor(cp.muted)
					}
				})
				var names []string
				for name := range t.Remotes {
					names = append(names, name)
				}
				sort.Strings(names)
				if len(names) > 0 {
					ui.Text(c, "Git 远端").FontSize(12.5).FontWeight(600).TextColor(cp.muted)
					for _, name := range names {
						rName := name
						url := t.Remotes[rName]
						ui.Row(c.Key("rem-"+rName)).FillWidth().Padding(9, 12).Gap(10).AlignItems(ui.Center).
							Radius(8).Background(cp.surfaceSubtle).Border(1, cp.line).Children(func() {
							cpMonoChip(c, cp, rName)
							if url == "" {
								ui.Text(c, "请使用不含凭据的单一 HTTPS 地址").FontSize(12).TextColor(cp.danger.fg).Grow(1)
								return
							}
							ui.Text(c, url).FontSize(12).TextColor(cp.ink).Grow(1).MaxLines(1)
							if f.remote == rName {
								cpStatusPill(c, cp, "done", "已选择")
							} else if i.URL != "" && url == i.URL && button("remote:"+rName, "选择远端 · "+rName) {
								f.remote = rName
							}
						})
					}
				}

				if !wsBound {
					ready := t.matches(t.binding(i, f.remote), i, s.gitea)
					tone := "warn"
					if ready {
						tone = "info"
					}
					cpBanner(c, cp, "links-mismatch", tone, "", t.bindingHint(b, i, s.gitea, f.remote), nil)
					ui.Row(c).FillWidth().Wrap().Gap(8).Children(func() {
						if button("change-workspace", "更换工作区") {
							f.workspace, f.remote = "", ""
							f.tree, f.chats = linkTree{}, nil
							a.loadLink(f, "", "list")
						}
						if button("recheck", "重新核验") {
							a.loadLink(f, t.Workspace, "inspect")
						}
					})
					if ready {
						ui.Row(c).Justify(ui.End).Children(func() {
							if mgBtn(c.Key("bind"), cp.pal, btnOpt{Label: "关联此工作区", V: btnPrimary, Sm: true}).Clicked() {
								f.action = "bind"
								f.confirm = "将 " + t.RootPath + " 关联到 " + i.Project + "。改绑其他项目将移除原任务关联，不删除对话。"
							}
						})
					}
					return
				}

				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
					cpStatusPill(c, cp, "done", "已关联工作区")
					ui.Box(c).Grow(1)
					if avatarEnabled() && button("avatar", "项目分身与预授权 (ADE)") {
						f.avatar = &avatarDesk{}
						return
					}
					if i.URL != "" && mgBtn(c.Key("browse"), cp.pal, btnOpt{Label: "浏览关联仓库", V: btnOutline, Icon: cpIcGitBranch, Sm: true}).Clicked() {
						f.code = &codeBrowser{url: i.URL}
						a.codeGo(f, codeLocation{kind: "identity"}, false)
						return
					}
					if i.Task != "" && !i.Archived && !webBuild && devEnabled() {
						if !a.tpTrusted(t.Root) {
							ui.Text(c, "轻量开发需先信任此工作区").FontSize(12).TextColor(cp.muted)
						} else if mgBtn(c.Key("dev"), cp.pal, btnOpt{Label: "轻量开发", V: btnOutline, Icon: cpIcTerminal, Sm: true}).Clicked() {
							f.dev = &devDesk{client: a.client}
							a.devRequest(f, "list", ".")
							return
						}
					}
				})
			})

			if i.Task == "" || !wsBound {
				return
			}

			// Linked conversations card
			cpCard(c, cp, "links-chats", cp.cardPad(), func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Wrap().Children(func() {
					ui.Column(c).Grow(1).Gap(2).Children(func() {
						ui.Text(c, "关联任务对话").FontSize(15.5).FontWeight(640).TextColor(cp.ink)
						if i.Archived {
							ui.Text(c, "任务已归档，只能打开已关联对话。").FontSize(12).TextColor(cp.muted)
						}
					})
					if !i.Archived && mgBtn(c.Key("new"), cp.pal, btnOpt{Label: "新建并关联对话", V: btnPrimary, Icon: cpIcPlus, Sm: true}).Clicked() {
						f.prepareTaskAccess("")
						f.action = "new"
						f.confirm = "在 " + t.Path + " 新建空白对话，不发送消息。"
					}
				})
				chatCount := 0
				for _, chat := range f.chats {
					if chat.WorkspaceID == nil || *chat.WorkspaceID != t.Workspace || chat.IsIncognito {
						continue
					}
					edge := f.book.Chats[chat.ID]
					same := edge == (localChat{t.Root, t.Workspace, i.Task, linkDigest(t.Path)})
					if i.Archived && !same {
						continue
					}
					chatCount++
					ch := chat
					ui.Row(c.Key("chatrow-"+ch.ID)).FillWidth().Padding(11, 14).Gap(10).AlignItems(ui.Center).
						Radius(10).Background(cp.surfaceSubtle).Border(1, cp.line).Wrap().Children(func() {
						ui.Column(c).Grow(1).MinWidth(180).Gap(2).Children(func() {
							ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
								ui.Text(c, ch.Title).FontSize(13.5).FontWeight(580).TextColor(cp.ink).MaxLines(1)
								if same {
									cpTagPill(c, cp, "done", "已关联")
								}
							})
							ui.Text(c, cpShortID(ch.ID)).FontSize(11.5).TextColor(cp.muted)
						})
						if same {
							if mgBtn(c.Key("access:"+ch.ID), cp.pal, btnOpt{Label: i18n.T("chat.tools.collab.taskPermissions", "Task permissions"), V: btnOutline, Sm: true}).Clicked() {
								f.accessChat, f.accessEdit = ch.ID, f.book.panelTaskAccess(ch.ID)
								return
							}
							if !i.Archived && mgBtn(c.Key("work:"+ch.ID), cp.pal, btnOpt{
								Label:     "引用并交给 AI",
								AriaLabel: "引用任务与交付 · " + ch.Title,
								V:         btnPrimary,
								Icon:      cpIcSparkles,
								Sm:        true,
							}).Clicked() {
								f.chat = ch.ID
								f.work = &workState{model: a.pickModelFor(ch.ID), op: "preview"}
								a.loadLink(f, t.Workspace, "work")
								return
							}
							if mgBtn(c.Key("open:"+ch.ID), cp.pal, btnOpt{Label: "打开已关联对话", V: btnOutline, Sm: true}).Clicked() {
								f.chat = ch.ID
								a.loadLink(f, t.Workspace, "open")
								return
							}
							if mgBtn(c.Key("detach:"+ch.ID), cp.pal, btnOpt{Label: "解除关联", AriaLabel: "解除对话关联", V: btnGhost, Sm: true}).Clicked() {
								f.chat = ch.ID
								f.action = "detach"
								f.confirm = "解除关联，保留对话和历史消息。"
							}
						} else if mgBtn(c.Key("attach:"+ch.ID), cp.pal, btnOpt{Label: "关联此对话", V: btnOutline, Sm: true}).Clicked() {
							f.prepareTaskAccess(ch.ID)
							f.chat = ch.ID
							f.action = "attach"
							f.confirm = "关联对话 " + ch.ID + "，不移动历史消息。"
							if edge.Task != "" {
								f.confirm += " 将替换原任务关联：" + edge.Task
							}
						}
					})
					if same && f.accessChat == ch.ID {
						ui.Column(c.Key("access-edit:"+ch.ID)).FillWidth().Gap(6).Children(func() {
							f.accessEdit.choices(c, cp.pal, i.Archived)
							next, save, close := panelAccessActions(c, cp.pal, f.accessEdit, i.Archived)
							if close {
								f.accessChat = ""
							}
							if save {
								f.accessEdit, f.chat = next, ch.ID
								a.loadLink(f, t.Workspace, "permissions")
							}
						})
					}
				}
				if chatCount == 0 {
					cpEmptyState(c, cp, cpIcInbox, "当前工作树暂无可用对话", "点击右上角“新建并关联对话”开始协作。", nil)
				}
			})
		})
	})
}

package app

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func giteaField(c *ui.Context, p *theme.Palette, label, hint string, value *string) {
	ui.Column(c).Basis(190).Grow(1).MinWidth(0).Gap(5).Children(func() {
		d6Sm(c, p, label)
		artGInput(c.Key("value"), p, value, hint, 34).FillWidth().Label(label)
	})
}

func (a *App) giteaWikiView(c *ui.Context, p *theme.Palette, f *linkFlow, ns *giteaNativeSurface, btn func(string, string) bool) {
	wk := &ns.wiki
	beginCreate := func() { *wk = giteaWikiState{pages: wk.pages, creating: true} }
	cp := a.collabTheme(p)
	if !wk.creating && wk.selectedName == "" && len(wk.pages) == 0 && wk.title == "" && wk.content == "" {
		if ns.busy {
			return
		}
		cpCard(c, cp, "wiki-empty", 16, func() {
			if ns.errText != "" {
				cpEmptyState(c, cp, cpIcBookOpen, "无法读取 Wiki", "请核对仓库是否启用 Wiki 及当前账号的访问权限，再刷新。", nil)
				return
			}
			cpEmptyState(c, cp, cpIcBookOpen, "暂无 Wiki 页面", "新建页面，使用 Markdown 编写仓库文档。", func() {
				if btn("gt-wiki-new", "+ 新建页面") {
					beginCreate()
				}
			})
		})
		return
	}
	giteaPanes(c, cp, "gt-wiki-layout", func() {
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(6).Children(func() {
			ui.Text(c, fmt.Sprintf("Wiki 页面 (%d)", len(wk.pages))).FontWeight(600).FontSize(12).TextColor(p.Foreground)
			ui.Box(c).Grow(1)
			if mgBtn(c.Key("gt-wiki-new"), p, btnOpt{Label: "+ 新建页面", Sm: true, V: btnOutline, Disabled: ns.busy || wk.creating}).Clicked() {
				beginCreate()
			}
		})
		cpDivider(c, cp)
		for i, pg := range wk.pages {
			name := pg.Title
			if giteaListButton(c.Key("gt-wkp-"+strconv.Itoa(i)), cp, name, wk.selectedName == name && !wk.creating) {
				a.giteaLoadWikiPage(f, ns, name)
			}
		}
	}, func() {
		if !wk.creating && wk.selectedName == "" {
			if !ns.busy {
				cpEmptyState(c, cp, cpIcBookOpen, "选择 Wiki 页面", "从目录打开页面，或新建页面。", nil)
			}
			return
		}
		if wk.conflict {
			ui.Text(c, "检测到 Wiki 并发修改冲突（远端提交已变更），请先重新加载最新内容。").FontSize(12).TextColor(p.Destructive).Wrap()
			if btn("gt-wiki-reload-conflict", "放弃本地并重新加载") {
				a.giteaLoadWikiPage(f, ns, wk.selectedName)
			}
		}
		if !wk.creating && wk.selectedName != "" {
			ui.Text(c, fmt.Sprintf("编辑 %s · %s · 修订 %d", wk.selectedName, shortHash(wk.lastCommitSHA), wk.commitCount)).FontSize(14).FontWeight(600).TextColor(cp.ink).Wrap()
		} else {
			sH3(c, p, "新建 Wiki 页面", 0)
		}
		d6Sm(c, p, "页面标题")
		artGInput(c.Key("gt-wiki-title"), p, &wk.title, "Wiki 标题", 34).FillWidth()
		d6Sm(c, p, "正文 · Markdown")
		g3Textarea(c.Key("gt-wiki-content"), p, &wk.content, "Markdown 正文", 16).FillWidth().MinHeight(160)
		artGInput(c.Key("gt-wiki-msg"), p, &wk.message, "提交说明（可选）", 34).FillWidth()
		ui.Row(c).Gap(6).Wrap().Children(func() {
			if mgBtn(c.Key("gt-wiki-save"), p, btnOpt{Label: "保存 Wiki 页面", V: btnPrimary, Sm: true, Disabled: ns.busy || strings.TrimSpace(wk.title) == ""}).Clicked() {
				q := api.GiteaMutateQuery{
					Op:          "wiki_save",
					WikiTitle:   strings.TrimSpace(wk.title),
					WikiContent: wk.content,
					WikiMessage: strings.TrimSpace(wk.message),
				}
				if !wk.creating && wk.selectedName != "" {
					q.WikiName = wk.selectedName
					q.ExpectedLastCommitSHA = wk.lastCommitSHA
				}
				a.giteaRunMutate(f, ns, q, func(resp api.GiteaMutateResponse) {
					wk.creating = false
					wk.selectedName = strings.TrimSpace(wk.title)
					wk.lastCommitSHA = resp.WikiLastCommitSHA
					wk.conflict = false
					ns.notice = "已保存 Wiki 页面：" + wk.selectedName
					a.giteaLoadWikiList(f, ns)
				})
			}
			if !wk.creating && wk.selectedName != "" {
				if !wk.confirmDelete {
					if btn("gt-wiki-del-ask", "删除页面") {
						wk.confirmDelete = true
					}
				} else {
					if mgBtn(c.Key("gt-wiki-del-yes"), p, btnOpt{Label: "确认删除", V: btnPrimary, Sm: true, Disabled: ns.busy}).Clicked() {
						name := wk.selectedName
						a.giteaRunMutate(f, ns, api.GiteaMutateQuery{Op: "wiki_delete", WikiName: name}, func(api.GiteaMutateResponse) {
							*wk = giteaWikiState{}
							ns.notice = "已删除 Wiki 页面：" + name
							a.giteaLoadWikiList(f, ns)
						})
					}
					if btn("gt-wiki-del-no", "取消") {
						wk.confirmDelete = false
					}
				}
			}
		})
	})
}

func (a *App) giteaReleasesView(c *ui.Context, p *theme.Palette, f *linkFlow, ns *giteaNativeSurface, btn func(string, string) bool) {
	rl := &ns.releases
	cp := a.collabTheme(p)
	ui.Scroll(c.Key("gt-rel-scroll")).Grow(1).FillWidth().MinHeight(0).Children(func() {
		ui.Column(c).FillWidth().Gap(10).Padding(4).Children(func() {
			cpCard(c, cp, "gt-rel-form", 18, func() {
				hdr := "创建 Release"
				if rl.editingID != "" {
					hdr = "编辑 Release #" + rl.editingID
				}
				ui.Text(c, hdr).FontSize(17).FontWeight(600).TextColor(p.Foreground)
				ui.Row(c).FillWidth().Gap(12).Wrap().Children(func() {
					giteaField(c.Key("gt-rel-tag"), p, "标签 · 必填", "例如 v1.0.0", &rl.tagName)
					giteaField(c.Key("gt-rel-target"), p, "目标分支或提交 SHA", "默认 main", &rl.target)
				})
				d6Sm(c, p, "版本标题")
				artGInput(c.Key("gt-rel-title"), p, &rl.title, "输入版本标题", 34).FillWidth()
				d6Sm(c, p, "发行说明 · Markdown")
				g3Textarea(c.Key("gt-rel-body"), p, &rl.body, "描述本次变更", 12).FillWidth().MinHeight(124)
				ui.Row(c).FillWidth().Gap(14).AlignItems(ui.Center).Wrap().Children(func() {
					if sCheckbox(c.Key("gt-rel-draft"), p, "草稿", rl.draft, ns.busy) && !ns.busy {
						rl.draft = !rl.draft
					}
					if sCheckbox(c.Key("gt-rel-pre"), p, "预发布", rl.prerelease, ns.busy) && !ns.busy {
						rl.prerelease = !rl.prerelease
					}
					ui.Box(c).Grow(1)
					if mgBtn(c.Key("gt-rel-save"), p, btnOpt{Label: "保存 Release", V: btnPrimary, Sm: true, Disabled: ns.busy || strings.TrimSpace(rl.tagName) == ""}).Clicked() {
						d, pre := rl.draft, rl.prerelease
						a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
							Op:              "release_save",
							ReleaseID:       rl.editingID,
							TagName:         strings.TrimSpace(rl.tagName),
							TargetCommitish: strings.TrimSpace(rl.target),
							ReleaseTitle:    strings.TrimSpace(rl.title),
							ReleaseBody:     rl.body,
							Draft:           &d,
							Prerelease:      &pre,
						}, func(resp api.GiteaMutateResponse) {
							rl.editingID = ""
							rl.tagName = ""
							rl.target = ""
							rl.title = ""
							rl.body = ""
							rl.draft = false
							rl.prerelease = false
							ns.notice = "已保存 Release #" + resp.ReleaseID
							a.giteaLoadReleases(f, ns)
						})
					}
					if rl.editingID != "" && btn("gt-rel-cancel-edit", "取消编辑") {
						rl.editingID = ""
					}
				})
			})

			for i, item := range rl.items {
				it := item
				flags := ""
				if it.Draft {
					flags += " · 草稿"
				}
				if it.Prerelease {
					flags += " · 预发布"
				}
				cpCard(c, cp, "gt-rel-"+strconv.Itoa(i), 14, func() {
					ui.Text(c, fmt.Sprintf("%s (%s)%s · %s", it.Name, it.TagName, flags, it.Author)).FontWeight(600).TextColor(p.Foreground).Wrap()
					if it.Body != "" {
						ui.Text(c, it.Body).FontSize(13).TextColor(p.Foreground).Wrap().FillWidth()
					}
					if len(it.Assets) > 0 {
						var names []string
						for _, asset := range it.Assets {
							names = append(names, fmt.Sprintf("%s (%d B, 下载 %d)", asset.Name, asset.Size, asset.DownloadCount))
						}
						ui.Text(c, "资产元数据："+strings.Join(names, "、")).FontSize(11).TextColor(p.MutedForeground).Wrap()
					}
					ui.Row(c).Gap(6).Children(func() {
						if btn("gt-rel-edit-"+it.ID, "编辑") {
							rl.editingID = it.ID
							rl.tagName = it.TagName
							rl.target = it.TargetCommitish
							rl.title = it.Name
							rl.body = it.Body
							rl.draft = it.Draft
							rl.prerelease = it.Prerelease
						}
						if rl.confirmDeleteID != it.ID {
							if btn("gt-rel-del-ask-"+it.ID, "删除") {
								rl.confirmDeleteID = it.ID
							}
						} else {
							if mgBtn(c.Key("gt-rel-del-yes-"+it.ID), p, btnOpt{Label: "确认删除", V: btnPrimary, Sm: true, Disabled: ns.busy}).Clicked() {
								a.giteaRunMutate(f, ns, api.GiteaMutateQuery{Op: "release_delete", ReleaseID: it.ID}, func(api.GiteaMutateResponse) {
									rl.confirmDeleteID = ""
									ns.notice = "已删除 Release #" + it.ID
									a.giteaLoadReleases(f, ns)
								})
							}
							if btn("gt-rel-del-no-"+it.ID, "取消") {
								rl.confirmDeleteID = ""
							}
						}
					})
				})
			}
		})
	})
}

func (a *App) giteaSettingsView(c *ui.Context, p *theme.Palette, f *linkFlow, ns *giteaNativeSurface, btn func(string, string) bool, _ func(string)) {
	st := &ns.settings
	if st.data == nil {
		if !ns.busy && ns.errText == "" {
			ui.Text(c, "仓库高级设置需要管理员权限（permissions.admin = true）。").FontSize(12).TextColor(p.MutedForeground)
		}
		return
	}
	if !st.data.Permissions.Admin {
		ui.Text(c, "当前账号不是仓库管理员，已隐藏并禁止修改仓库高级设置。").FontSize(12).TextColor(p.Destructive)
		return
	}
	ui.Row(c.Key("gt-st-tabs")).Gap(4).Wrap().Children(func() {
		for _, tb := range []struct{ id, label string }{
			{"general", "基本与合并策略"},
			{"collaborators", "协作者"},
			{"branches", "分支保护"},
			{"tags", "标签保护"},
			{"hooks", "Webhook"},
			{"keys", "部署密钥"},
		} {
			v := btnGhost
			if st.tab == tb.id {
				v = btnOutline
			}
			if mgBtn(c.Key("gtst-"+tb.id), p, btnOpt{Label: tb.label, V: v, Sm: true}).Clicked() {
				st.tab = tb.id
			}
		}
	})
	ui.Text(c, "安全排除边界：原生端不执行删除仓库、转移所有权或归档危险操作。").FontSize(11).TextColor(p.MutedForeground)

	ui.Scroll(c.Key("gt-st-scroll")).Grow(1).FillWidth().MinHeight(0).Children(func() {
		ui.Column(c).FillWidth().Gap(8).Padding(6).Children(func() {
			switch st.tab {
			case "general":
				artGInput(c.Key("gt-st-desc"), p, &st.desc, "仓库描述", 30).FillWidth()
				artGInput(c.Key("gt-st-defbr"), p, &st.defaultBranch, "默认分支", 30).Width(200)
				toggle := func(k, label string, ptr *bool) {
					mark := "[ ] "
					if *ptr {
						mark = "[x] "
					}
					if btn(k, mark+label) {
						*ptr = !*ptr
					}
				}
				ui.Row(c).Gap(6).Wrap().Children(func() {
					toggle("gt-st-priv", "私有仓库", &st.isPrivate)
					toggle("gt-st-wiki", "启用 Wiki", &st.hasWiki)
					toggle("gt-st-iss", "启用 Issues", &st.hasIssues)
					toggle("gt-st-pr", "启用 PR", &st.hasPullRequests)
					toggle("gt-st-act", "启用 Actions", &st.hasActions)
					toggle("gt-st-rel", "启用 Releases", &st.hasReleases)
				})
				ui.Row(c).Gap(6).Wrap().Children(func() {
					toggle("gt-st-mm", "允许 Merge", &st.allowMerge)
					toggle("gt-st-sq", "允许 Squash", &st.allowSquash)
					toggle("gt-st-rb", "允许 Rebase", &st.allowRebase)
					toggle("gt-st-rbe", "允许 Rebase-Merge", &st.allowRebaseExpl)
					toggle("gt-st-ddb", "默认合并后删分支", &st.defaultDelBranch)
				})
				if mgBtn(c.Key("gt-st-save-gen"), p, btnOpt{Label: "保存基本设置", V: btnPrimary, Sm: true, Disabled: ns.busy}).Clicked() {
					desc := st.desc
					priv, wk, iss, pr, act, rel := st.isPrivate, st.hasWiki, st.hasIssues, st.hasPullRequests, st.hasActions, st.hasReleases
					mm, sq, rb, rbe, ddb := st.allowMerge, st.allowSquash, st.allowRebase, st.allowRebaseExpl, st.defaultDelBranch
					a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
						Op:                            "settings_repo_patch",
						RepoDescription:               &desc,
						RepoDefaultBranch:             strings.TrimSpace(st.defaultBranch),
						RepoPrivate:                   &priv,
						HasWiki:                       &wk,
						HasIssues:                     &iss,
						HasPullRequests:               &pr,
						HasActions:                    &act,
						HasReleases:                   &rel,
						AllowMergeCommits:             &mm,
						AllowSquashMerge:              &sq,
						AllowRebase:                   &rb,
						AllowRebaseExplicit:           &rbe,
						DefaultDeleteBranchAfterMerge: &ddb,
					}, func(api.GiteaMutateResponse) {
						ns.notice = "已保存仓库基本与合并设置。"
						a.giteaLoadSettings(f, ns)
					})
				}
			case "collaborators":
				ui.Row(c).Gap(6).Wrap().Children(func() {
					artGInput(c.Key("gt-sc-user"), p, &st.collabUser, "用户名", 30).Width(180)
					for _, perm := range []string{"read", "write", "admin"} {
						v := btnGhost
						if st.collabPerm == perm {
							v = btnOutline
						}
						if mgBtn(c.Key("gt-sc-p-"+perm), p, btnOpt{Label: perm, V: v, Sm: true}).Clicked() {
							st.collabPerm = perm
						}
					}
					if mgBtn(c.Key("gt-sc-add"), p, btnOpt{Label: "添加/更新协作者", V: btnPrimary, Sm: true, Disabled: ns.busy || strings.TrimSpace(st.collabUser) == ""}).Clicked() {
						a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
							Op:                     "settings_collaborator",
							CollaboratorAction:     "add",
							Collaborator:           strings.TrimSpace(st.collabUser),
							CollaboratorPermission: st.collabPerm,
						}, func(api.GiteaMutateResponse) {
							ns.notice = "已更新协作者：" + st.collabUser
							st.collabUser = ""
							a.giteaLoadSettings(f, ns)
						})
					}
				})
				for i, col := range st.data.Collaborators {
					cl := col
					ui.Row(c.Key("gt-sc-" + strconv.Itoa(i))).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, cl.Login+" · "+cl.Permission).TextColor(p.Foreground).Grow(1)
						if btn("gt-sc-rm-"+cl.Login, "移除") {
							a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
								Op:                 "settings_collaborator",
								CollaboratorAction: "remove",
								Collaborator:       cl.Login,
							}, func(api.GiteaMutateResponse) {
								ns.notice = "已移除协作者：" + cl.Login
								a.giteaLoadSettings(f, ns)
							})
						}
					})
				}
			case "branches":
				ui.Row(c).Gap(6).Wrap().Children(func() {
					artGInput(c.Key("gt-bp-name"), p, &st.bpRuleName, "分支规则（如 main）", 30).Width(180)
					artGInput(c.Key("gt-bp-req"), p, &st.bpReqApprovals, "所需批准数", 30).Width(100)
				})
				ui.Row(c).Gap(6).Wrap().Children(func() {
					toggle := func(k, label string, ptr *bool) {
						mark := "[ ] "
						if *ptr {
							mark = "[x] "
						}
						if btn(k, mark+label) {
							*ptr = !*ptr
						}
					}
					toggle("gt-bp-push", "允许推送", &st.bpEnablePush)
					toggle("gt-bp-stale", "新提交撤回旧批准", &st.bpDismissStale)
					toggle("gt-bp-ci", "启用状态检查", &st.bpStatusCheck)
					toggle("gt-bp-out", "禁止落后分支合并", &st.bpBlockOutdated)
					if mgBtn(c.Key("gt-bp-save"), p, btnOpt{Label: "保存分支保护", V: btnPrimary, Sm: true, Disabled: ns.busy || strings.TrimSpace(st.bpRuleName) == ""}).Clicked() {
						reqN, _ := strconv.Atoi(strings.TrimSpace(st.bpReqApprovals))
						ep, ds, sc, bo := st.bpEnablePush, st.bpDismissStale, st.bpStatusCheck, st.bpBlockOutdated
						a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
							Op:                    "settings_branch_protection",
							RuleAction:            "save",
							RuleName:              strings.TrimSpace(st.bpRuleName),
							RequiredApprovals:     &reqN,
							EnablePush:            &ep,
							DismissStaleApprovals: &ds,
							EnableStatusCheck:     &sc,
							BlockOnOutdatedBranch: &bo,
						}, func(api.GiteaMutateResponse) {
							ns.notice = "已保存分支保护规则：" + st.bpRuleName
							a.giteaLoadSettings(f, ns)
						})
					}
				})
				for i, bp := range st.data.BranchProtections {
					item := bp
					ui.Row(c.Key("gt-bp-" + strconv.Itoa(i))).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, fmt.Sprintf("%s · 需批准 %d · 状态检查=%v", item.RuleName, item.RequiredApprovals, item.EnableStatusCheck)).TextColor(p.Foreground).Grow(1)
						if btn("gt-bp-del-"+item.RuleName, "删除") {
							a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
								Op:         "settings_branch_protection",
								RuleAction: "delete",
								RuleName:   item.RuleName,
							}, func(api.GiteaMutateResponse) {
								ns.notice = "已删除分支保护：" + item.RuleName
								a.giteaLoadSettings(f, ns)
							})
						}
					})
				}
			case "tags":
				ui.Row(c).Gap(6).Children(func() {
					artGInput(c.Key("gt-tp-pat"), p, &st.tpPattern, "标签模式（如 v*）", 30).Width(200)
					if mgBtn(c.Key("gt-tp-add"), p, btnOpt{Label: "添加标签保护", V: btnPrimary, Sm: true, Disabled: ns.busy || strings.TrimSpace(st.tpPattern) == ""}).Clicked() {
						a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
							Op:         "settings_tag_protection",
							RuleAction: "save",
							RuleName:   strings.TrimSpace(st.tpPattern),
						}, func(api.GiteaMutateResponse) {
							ns.notice = "已添加标签保护：" + st.tpPattern
							st.tpPattern = ""
							a.giteaLoadSettings(f, ns)
						})
					}
				})
				for i, tp := range st.data.TagProtections {
					item := tp
					ui.Row(c.Key("gt-tp-" + strconv.Itoa(i))).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, item.NamePattern).TextColor(p.Foreground).Grow(1)
						if btn("gt-tp-del-"+item.ID, "删除") {
							a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
								Op:         "settings_tag_protection",
								RuleAction: "delete",
								KeyID:      item.ID,
							}, func(api.GiteaMutateResponse) {
								ns.notice = "已删除标签保护：" + item.NamePattern
								a.giteaLoadSettings(f, ns)
							})
						}
					})
				}
			case "hooks":
				artGInput(c.Key("gt-hk-url"), p, &st.hookURL, "Webhook HTTPS URL", 30).FillWidth()
				ui.Row(c).Gap(6).Wrap().Children(func() {
					artGInput(c.Key("gt-hk-ev"), p, &st.hookEvents, "事件（逗号分隔）", 30).Width(240)
					if mgBtn(c.Key("gt-hk-add"), p, btnOpt{Label: "添加 Webhook", V: btnPrimary, Sm: true, Disabled: ns.busy || strings.TrimSpace(st.hookURL) == ""}).Clicked() {
						var evs []string
						for _, part := range strings.Split(st.hookEvents, ",") {
							if v := strings.TrimSpace(part); v != "" {
								evs = append(evs, v)
							}
						}
						active := st.hookActive
						a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
							Op:         "settings_hook",
							RuleAction: "save",
							HookURL:    strings.TrimSpace(st.hookURL),
							HookEvents: evs,
							HookActive: &active,
						}, func(api.GiteaMutateResponse) {
							ns.notice = "已添加 Webhook。"
							st.hookURL = ""
							a.giteaLoadSettings(f, ns)
						})
					}
				})
				for i, hk := range st.data.Hooks {
					item := hk
					ui.Row(c.Key("gt-hk-" + strconv.Itoa(i))).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, fmt.Sprintf("%s · [%s] · active=%v", item.URL, strings.Join(item.Events, ","), item.Active)).TextColor(p.Foreground).Grow(1)
						if btn("gt-hk-del-"+item.ID, "删除") {
							a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
								Op:         "settings_hook",
								RuleAction: "delete",
								HookID:     item.ID,
							}, func(api.GiteaMutateResponse) {
								ns.notice = "已删除 Webhook #" + item.ID
								a.giteaLoadSettings(f, ns)
							})
						}
					})
				}
			case "keys":
				artGInput(c.Key("gt-dk-title"), p, &st.keyTitle, "密钥标题", 30).FillWidth()
				g3Textarea(c.Key("gt-dk-pub"), p, &st.keyPublic, "SSH 公钥内容", 3).FillWidth()
				ui.Row(c).Gap(6).Children(func() {
					roLbl := "[ ] 只读"
					if st.keyReadOnly {
						roLbl = "[x] 只读"
					}
					if btn("gt-dk-ro", roLbl) {
						st.keyReadOnly = !st.keyReadOnly
					}
					if mgBtn(c.Key("gt-dk-add"), p, btnOpt{Label: "添加部署密钥", V: btnPrimary, Sm: true, Disabled: ns.busy || strings.TrimSpace(st.keyTitle) == "" || strings.TrimSpace(st.keyPublic) == ""}).Clicked() {
						ro := st.keyReadOnly
						a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
							Op:          "settings_deploy_key",
							RuleAction:  "save",
							KeyTitle:    strings.TrimSpace(st.keyTitle),
							KeyPublic:   strings.TrimSpace(st.keyPublic),
							KeyReadOnly: &ro,
						}, func(api.GiteaMutateResponse) {
							ns.notice = "已添加部署密钥：" + st.keyTitle
							st.keyTitle = ""
							st.keyPublic = ""
							a.giteaLoadSettings(f, ns)
						})
					}
				})
				for i, dk := range st.data.DeployKeys {
					item := dk
					ui.Row(c.Key("gt-dk-" + strconv.Itoa(i))).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, fmt.Sprintf("%s · %s · 只读=%v", item.Title, item.Fingerprint, item.ReadOnly)).TextColor(p.Foreground).Grow(1)
						if btn("gt-dk-del-"+item.ID, "删除") {
							a.giteaRunMutate(f, ns, api.GiteaMutateQuery{
								Op:         "settings_deploy_key",
								RuleAction: "delete",
								KeyID:      item.ID,
							}, func(api.GiteaMutateResponse) {
								ns.notice = "已删除部署密钥：" + item.Title
								a.giteaLoadSettings(f, ns)
							})
						}
					})
				}
			}
		})
	})
}

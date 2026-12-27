package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// Workflow Templates view (routeTemplates)
func (a *App) collabViewTemplates(c *ui.Context, p *theme.Palette, button func(string, string, btnVariant, bool) bool) {
	ad := &a.collab.native.ws.admin
	ad.ensureInit()
	ui.Text(c, "流程模板").FontSize(18).FontWeight(600).TextColor(p.Foreground)
	if ad.tplNotice != "" {
		ui.Text(c, ad.tplNotice).FontSize(12).TextColor(p.MutedForeground)
	}
	if ad.tplErr != "" {
		ui.Text(c, ad.tplErr).FontSize(12).TextColor(p.Destructive)
	}

	if ad.tplDraft != nil {
		d := ad.tplDraft
		ui.Column(c.Key("tpl-editor")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Primary).Children(func() {
			ui.Text(c, fmt.Sprintf("编辑模板（版本 v%d）", ad.tplEditingVer)).FontWeight(600).TextColor(p.Foreground)
			artGInput(c.Key("tpl-name"), p, &d.Name, "模板名称", 32).FillWidth()
			g3Textarea(c.Key("tpl-desc"), p, &d.Description, "模板说明", 3).FillWidth()
			ui.Text(c, fmt.Sprintf("节点 %d · 边 %d · 模块 %d · 角色 %d", len(d.Nodes), len(d.Edges), len(d.Modules), len(d.Roles))).FontSize(12).TextColor(p.MutedForeground)
			ui.Row(c).Gap(6).Children(func() {
				artGInput(c.Key("tpl-nt"), p, &ad.tplNodeTitle, "新增节点标题", 30).Grow(1)
				if button("tpl-n-add", "添加节点", btnOutline, strings.TrimSpace(ad.tplNodeTitle) == "") {
					d.Nodes = append(d.Nodes, collab.WorkflowTemplateNode{
						NodeID: collab.NewUUID(), Title: strings.TrimSpace(ad.tplNodeTitle), Description: "",
						Join: "ALL", Deliverable: "PullRequest", Checklist: []collab.WorkflowTemplateChecklistItem{},
					})
					ad.tplNodeTitle = ""
				}
			})
			ui.Row(c).Gap(8).Children(func() {
				if button("tpl-save", "保存模板", btnPrimary, ad.tplBusy || strings.TrimSpace(d.Name) == "") {
					if d.Roles == nil {
						d.Roles = []collab.WorkflowTemplateRole{}
					}
					if d.Nodes == nil {
						d.Nodes = []collab.WorkflowTemplateNode{}
					}
					if d.Edges == nil {
						d.Edges = []collab.WorkflowTemplateEdge{}
					}
					if d.Modules == nil {
						d.Modules = []collab.WorkflowTemplateModule{}
					}
					a.collabExecWorkspaceCmd("workflow.template.save", "保存模板", "", map[string]any{
						"templateId":      ad.tplEditingID,
						"expectedVersion": ad.tplEditingVer,
						"template":        d,
					}, func(_ json.RawMessage) {
						ad.tplDraft = nil
						a.collabLoadTemplates()
					})
				}
				if button("tpl-cancel", "取消", btnGhost, ad.tplBusy) {
					ad.tplDraft = nil
				}
			})
		})
		return
	}

	if button("tpl-new", "新建模板", btnPrimary, ad.tplBusy) {
		ad.tplEditingID = collab.NewUUID()
		ad.tplEditingVer = 0
		ad.tplDraft = &collab.WorkflowTemplateContent{
			Roles: []collab.WorkflowTemplateRole{}, Nodes: []collab.WorkflowTemplateNode{},
			Edges: []collab.WorkflowTemplateEdge{}, Modules: []collab.WorkflowTemplateModule{},
		}
	}
	if ad.templates == nil {
		ui.Text(c, "正在读取模板…").TextColor(p.MutedForeground)
		return
	}
	if len(ad.templates.Templates) == 0 {
		ui.Text(c, "还没有模板。").TextColor(p.MutedForeground)
		return
	}
	for _, tv := range ad.templates.Templates {
		tpl := tv
		ui.Column(c.Key("tpl-"+tpl.ID)).Padding(12).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Text(c, fmt.Sprintf("%s（v%d · %d 节点）", tpl.Template.Name, tpl.Version, len(tpl.Template.Nodes))).FontWeight(600).TextColor(p.Foreground).Grow(1)
				if button("tpl-inst-"+tpl.ID, "生成项目", btnOutline, ad.tplBusy) {
					ad.tplInstID = tpl.ID
					ad.tplInstName = tpl.Template.Name
					ad.tplInstDate = time.Now().Format("2006-01-02")
					ad.tplInstTZ = "Asia/Shanghai"
				}
				if button("tpl-edit-"+tpl.ID, "编辑", btnGhost, ad.tplBusy) {
					cp := tpl.Template
					ad.tplEditingID = tpl.ID
					ad.tplEditingVer = tpl.Version
					ad.tplDraft = &cp
				}
				if ad.tplDelConfirmID == tpl.ID {
					if button("tpl-del-ok-"+tpl.ID, "确认删除", btnOutline, ad.tplBusy) {
						a.collabExecWorkspaceCmd("workflow.template.delete", "删除模板", "", map[string]any{
							"templateId": tpl.ID, "expectedVersion": tpl.Version,
						}, func(_ json.RawMessage) {
							ad.tplDelConfirmID = ""
							a.collabLoadTemplates()
						})
					}
					if button("tpl-del-no-"+tpl.ID, "取消", btnGhost, false) {
						ad.tplDelConfirmID = ""
					}
				} else if button("tpl-del-"+tpl.ID, "删除", btnGhost, ad.tplBusy) {
					ad.tplDelConfirmID = tpl.ID
				}
			})
			if ad.tplInstID == tpl.ID {
				ui.Column(c.Key("tpl-if-" + tpl.ID)).Gap(6).Children(func() {
					artGInput(c.Key("tpl-in-nm"), p, &ad.tplInstName, "项目名称", 30).FillWidth()
					ui.Row(c).Gap(6).Children(func() {
						artGInput(c.Key("tpl-in-dt"), p, &ad.tplInstDate, "YYYY-MM-DD", 30).Width(130)
						artGInput(c.Key("tpl-in-tz"), p, &ad.tplInstTZ, "IANA 时区", 30).Grow(1)
					})
					if button("tpl-in-go", "确认生成项目", btnPrimary, ad.tplBusy || strings.TrimSpace(ad.tplInstName) == "") {
						a.collabExecWorkspaceCmd("project.create.template", "从模板生成项目", "", map[string]any{
							"templateId":      tpl.ID,
							"templateVersion": tpl.Version,
							"name":            strings.TrimSpace(ad.tplInstName),
							"timeZone":        strings.TrimSpace(ad.tplInstTZ),
							"startDate":       strings.TrimSpace(ad.tplInstDate),
						}, func(raw json.RawMessage) {
							ad.tplInstID = ""
							var created struct {
								ProjectID string `json:"projectId"`
							}
							_ = json.Unmarshal(raw, &created)
							a.collabNativeFetchProjects()
							if created.ProjectID != "" {
								a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: created.ProjectID, Tab: "overview", Filter: "active", DeadlineFilter: "all"})
							}
						})
					}
				})
			}
		})
	}
}

// Project Batches view (routeBatches)
func (a *App) collabViewBatches(c *ui.Context, p *theme.Palette, button func(string, string, btnVariant, bool) bool) {
	ad := &a.collab.native.ws.admin
	ad.ensureInit()
	ui.Text(c, "项目批次").FontSize(18).FontWeight(600).TextColor(p.Foreground)
	if ad.batchNotice != "" {
		ui.Text(c, ad.batchNotice).FontSize(12).TextColor(p.MutedForeground)
	}
	if ad.batchErr != "" {
		ui.Text(c, ad.batchErr).FontSize(12).TextColor(p.Destructive)
	}

	if ad.templates != nil && len(ad.templates.Templates) > 0 {
		ui.Column(c.Key("bt-create")).Padding(12).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
			ui.Text(c, "批量生成项目").FontWeight(600).TextColor(p.Foreground)
			ui.Row(c).Gap(4).Wrap().Children(func() {
				for _, tv := range ad.templates.Templates {
					tItem := tv
					v := btnGhost
					if ad.batchTplID == tItem.ID {
						v = btnOutline
					}
					if button("bt-t-"+tItem.ID, tItem.Template.Name, v, false) {
						ad.batchTplID = tItem.ID
					}
				}
			})
			artGInput(c.Key("bt-name"), p, &ad.batchName, "批次名称", 30).FillWidth()
			ui.Row(c).Gap(6).Children(func() {
				if ad.batchDate == "" {
					ad.batchDate = time.Now().Format("2006-01-02")
				}
				if ad.batchTZ == "" {
					ad.batchTZ = "Asia/Shanghai"
				}
				artGInput(c.Key("bt-dt"), p, &ad.batchDate, "YYYY-MM-DD", 30).Width(130)
				artGInput(c.Key("bt-tz"), p, &ad.batchTZ, "IANA 时区", 30).Grow(1)
			})
			g3Textarea(c.Key("bt-grps"), p, &ad.batchGroupsText, "小组名（每行一个，如：第1组）", 3).FillWidth()
			if button("bt-go", "批量创建项目", btnPrimary, ad.batchBusy || ad.batchTplID == "" || strings.TrimSpace(ad.batchName) == "" || strings.TrimSpace(ad.batchGroupsText) == "") {
				a.collabCreateBatchProjects()
			}
		})
	}

	if ad.batches == nil {
		ui.Text(c, "正在读取批次…").TextColor(p.MutedForeground)
		return
	}
	if len(ad.batches.Batches) == 0 {
		ui.Text(c, "还没有批次。").TextColor(p.MutedForeground)
		return
	}
	for _, b := range ad.batches.Batches {
		batch := b
		ui.Column(c.Key("bt-"+batch.ID)).Padding(12).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
			ui.Text(c, fmt.Sprintf("%s（模板 v%d · %d 组）", batch.Name, batch.TemplateVersion, len(batch.Groups))).FontWeight(600).TextColor(p.Foreground)
			for _, g := range batch.Groups {
				grp := g
				ui.Row(c.Key("btg-"+grp.ProjectID)).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, fmt.Sprintf("%s · %s · 完成 %d/%d · 待审 %d · 逾期 %d", grp.GroupName, grp.ProjectName, grp.DoneCount, grp.TaskCount, grp.InReviewCount, grp.OverdueCount)).FontSize(12).TextColor(p.Foreground).Grow(1)
					if button("btg-open-"+grp.ProjectID, "打开", btnOutline, false) {
						a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: grp.ProjectID, Tab: "canvas", Filter: "active", DeadlineFilter: "all"})
					}
				})
			}
		})
	}
}

func (a *App) collabCreateBatchProjects() {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	ad := &n.ws.admin
	if n.session == nil || ad.templates == nil || ad.batchBusy {
		return
	}
	var tpl *collab.WorkflowTemplateView
	for i := range ad.templates.Templates {
		if ad.templates.Templates[i].ID == ad.batchTplID {
			tpl = &ad.templates.Templates[i]
			break
		}
	}
	if tpl == nil {
		return
	}
	var groups []string
	for _, line := range strings.Split(ad.batchGroupsText, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			groups = append(groups, s)
		}
	}
	if len(groups) == 0 {
		return
	}
	ad.batchBusy = true
	ad.batchErr = ""
	batchID := collab.NewUUID()
	batchName := strings.TrimSpace(ad.batchName)
	tplID, tplVer := tpl.ID, tpl.Version
	tz, startDate := strings.TrimSpace(ad.batchTZ), strings.TrimSpace(ad.batchDate)
	gen, client := n.gen, n.session.Client
	go func() {
		ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 30*time.Second)
		defer cancel()
		okCount := 0
		var lastErr string
		for _, gName := range groups {
			err := client.ExecuteCommand(ctx, "project.create.template", collab.NewUUID(), map[string]any{
				"templateId":      tplID,
				"templateVersion": tplVer,
				"name":            batchName + " · " + gName,
				"timeZone":        tz,
				"startDate":       startDate,
				"batchId":         batchID,
				"batchName":       batchName,
				"groupName":       gName,
			}, "", nil)
			if err != nil {
				lastErr = collab.DescribeError(err)
			} else {
				okCount++
			}
		}
		a.update(func() {
			if n.gen != gen {
				return
			}
			ad.batchBusy = false
			ad.batchNotice = fmt.Sprintf("批量创建完成：成功 %d / %d。", okCount, len(groups))
			if lastErr != "" {
				ad.batchErr = lastErr
			} else {
				ad.batchGroupsText = ""
			}
			a.collabLoadBatches()
			a.collabNativeFetchProjects()
		})
	}()
}

// Account Management view (routeAccounts)
func (a *App) collabViewAccounts(c *ui.Context, p *theme.Palette, button func(string, string, btnVariant, bool) bool) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	ad := &n.ws.admin
	ui.Text(c, "账号管理").FontSize(18).FontWeight(600).TextColor(p.Foreground)
	if ad.acctNotice != "" {
		ui.Text(c, ad.acctNotice).FontSize(12).TextColor(p.MutedForeground).Wrap()
	}
	if ad.acctErr != "" {
		ui.Text(c, ad.acctErr).FontSize(12).TextColor(p.Destructive).Wrap()
	}
	if ad.acctTempPass != "" {
		ui.Row(c.Key("ac-temp")).Padding(10).Gap(8).Radius(swCardRadius).Border(1, p.Primary).Children(func() {
			ui.Text(c, "一次性临时密码："+ad.acctTempPass).FontWeight(600).TextColor(p.Foreground).Grow(1)
			if button("ac-temp-clr", "关闭", btnGhost, false) {
				ad.acctTempPass = ""
			}
		})
	}
	ui.Row(c).Gap(6).Children(func() {
		artGInput(c.Key("ac-lookup"), p, &ad.acctLookupIn, "输入用户名查询详情…", 32).Grow(1)
		if button("ac-lookup-go", "查询账号", btnOutline, ad.acctBusy || strings.TrimSpace(ad.acctLookupIn) == "") {
			gen, client, u := n.gen, n.session.Client, strings.TrimSpace(ad.acctLookupIn)
			ad.acctBusy = true
			go func() {
				ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
				defer cancel()
				res, err := client.LookupManagedAccount(ctx, u)
				a.update(func() {
					if n.gen != gen {
						return
					}
					ad.acctBusy = false
					if err != nil {
						ad.acctErr = collab.DescribeError(err)
						return
					}
					ad.acctSelected = &res
					ad.acctRenameIn = res.UserName
					ad.acctErr = ""
				})
			}()
		}
	})

	if sel := ad.acctSelected; sel != nil {
		ui.Column(c.Key("ac-sel-"+sel.UserID)).Padding(12).Gap(6).Radius(swCardRadius).Border(1, p.Primary).Children(func() {
			st := "启用"
			if sel.Disabled {
				st = "已停用"
			}
			ui.Text(c, fmt.Sprintf("%s · %s · 修订 v%d · Gitea=%v", sel.UserName, st, sel.Revision, sel.GiteaLinked)).FontWeight(600).TextColor(p.Foreground)
			g5Input(c.Key("ac-pw"), p, &ad.acctPassword, "当前管理员密码（重置/重命名/删除必填）").Password().Height(32).FillWidth()
			ui.Row(c).Gap(6).Wrap().Children(func() {
				togLbl := "停用账号"
				if sel.Disabled {
					togLbl = "启用账号"
				}
				if button("ac-tog", togLbl, btnOutline, ad.acctBusy) {
					gen, client := n.gen, n.session.Client
					uid, nextDis, rev := sel.UserID, !sel.Disabled, sel.Revision
					ad.acctBusy = true
					go func() {
						ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
						defer cancel()
						res, err := client.SetAccountAvailability(ctx, uid, nextDis, rev, collab.NewUUID())
						a.update(func() {
							if n.gen != gen {
								return
							}
							ad.acctBusy = false
							if err != nil {
								ad.acctErr = collab.DescribeError(err)
								return
							}
							sel.Disabled = res.Disabled
							sel.Revision = res.Revision
							ad.acctNotice = togLbl + "成功。"
							a.collabLoadManagedAccounts()
						})
					}()
				}
				if sel.PasswordResetBlock == nil && button("ac-rstpw", "重置密码", btnOutline, ad.acctBusy || ad.acctPassword == "") {
					gen, client := n.gen, n.session.Client
					uid, rev, pw := sel.UserID, sel.Revision, ad.acctPassword
					ad.acctBusy = true
					go func() {
						ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
						defer cancel()
						res, err := client.ResetAccountPassword(ctx, uid, rev, pw)
						a.update(func() {
							if n.gen != gen {
								return
							}
							ad.acctBusy = false
							ad.acctPassword = ""
							if err != nil {
								ad.acctErr = collab.DescribeError(err)
								return
							}
							sel.Revision = res.Revision
							ad.acctTempPass = res.TemporaryPassword
							ad.acctNotice = "密码已重置。"
						})
					}()
				}
				if sel.GiteaLinked && button("ac-rstgt", "解除 Gitea 绑定", btnOutline, ad.acctBusy) {
					gen, client, uid := n.gen, n.session.Client, sel.UserID
					ad.acctBusy = true
					go func() {
						ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
						defer cancel()
						_, err := client.ResetAccountGitea(ctx, uid)
						a.update(func() {
							if n.gen != gen {
								return
							}
							ad.acctBusy = false
							if err != nil {
								ad.acctErr = collab.DescribeError(err)
								return
							}
							sel.GiteaLinked = false
							ad.acctNotice = "已解除 Gitea 绑定。"
						})
					}()
				}
			})
			ui.Row(c).Gap(6).Children(func() {
				artGInput(c.Key("ac-ren-in"), p, &ad.acctRenameIn, "新用户名", 30).Grow(1)
				if button("ac-ren-go", "重命名", btnOutline, ad.acctBusy || ad.acctPassword == "" || strings.TrimSpace(ad.acctRenameIn) == "" || ad.acctRenameIn == sel.UserName) {
					gen, client := n.gen, n.session.Client
					uid, rev, nm, pw := sel.UserID, sel.Revision, strings.TrimSpace(ad.acctRenameIn), ad.acctPassword
					ad.acctBusy = true
					go func() {
						ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
						defer cancel()
						res, err := client.RenameAccount(ctx, uid, rev, nm, pw)
						a.update(func() {
							if n.gen != gen {
								return
							}
							ad.acctBusy = false
							ad.acctPassword = ""
							if err != nil {
								ad.acctErr = collab.DescribeError(err)
								return
							}
							sel.UserName = res.UserName
							sel.Revision = res.Revision
							ad.acctNotice = "重命名成功。"
							a.collabLoadManagedAccounts()
						})
					}()
				}
			})
			if sel.DeleteBlock == nil && button("ac-del", "删除账号", btnOutline, ad.acctBusy || ad.acctPassword == "") {
				gen, client := n.gen, n.session.Client
				uid, rev, pw := sel.UserID, sel.Revision, ad.acctPassword
				ad.acctBusy = true
				go func() {
					ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
					defer cancel()
					_, err := client.DeleteAccount(ctx, uid, rev, pw)
					a.update(func() {
						if n.gen != gen {
							return
						}
						ad.acctBusy = false
						ad.acctPassword = ""
						if err != nil {
							ad.acctErr = collab.DescribeError(err)
							return
						}
						ad.acctSelected = nil
						ad.acctNotice = "账号已删除。"
						a.collabLoadManagedAccounts()
					})
				}()
			}
		})
	}

	if ad.accounts == nil {
		ui.Text(c, "正在读取账号目录…").TextColor(p.MutedForeground)
		return
	}
	for _, acc := range ad.accounts.Accounts {
		entry := acc
		st := "启用"
		if entry.Disabled {
			st = "停用"
		}
		if button("ac-dir-"+entry.UserID, entry.UserName+" · "+st, btnGhost, false) {
			ad.acctLookupIn = entry.UserName
		}
	}
}

// Platform Roles view (routePlatformRoles)
func (a *App) collabViewPlatformRoles(c *ui.Context, p *theme.Palette, button func(string, string, btnVariant, bool) bool) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	ad := &n.ws.admin
	ui.Text(c, "平台角色").FontSize(18).FontWeight(600).TextColor(p.Foreground)
	if ad.prNotice != "" {
		ui.Text(c, ad.prNotice).FontSize(12).TextColor(p.MutedForeground)
	}
	if ad.prErr != "" {
		ui.Text(c, ad.prErr).FontSize(12).TextColor(p.Destructive)
	}
	if ad.platformRoles == nil {
		ui.Text(c, "正在读取平台角色…").TextColor(p.MutedForeground)
		return
	}
	list := ad.platformRoles
	g5Input(c.Key("pr-pw"), p, &ad.prPassword, "当前管理员密码（所有变更必填）").Password().Height(32).FillWidth()
	ui.Column(c.Key("pr-create")).Padding(12).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Text(c, "创建平台角色").FontWeight(600).FontSize(12).TextColor(p.Foreground)
		artGInput(c.Key("pr-new-nm"), p, &ad.prNewName, "角色名称", 30).FillWidth()
		if button("pr-new-cp", map[bool]string{true: "☑ 允许创建项目", false: "☐ 允许创建项目"}[ad.prNewCreateProj], btnGhost, false) {
			ad.prNewCreateProj = !ad.prNewCreateProj
		}
		if button("pr-new-go", "创建平台角色", btnPrimary, ad.tplBusy || ad.prPassword == "" || strings.TrimSpace(ad.prNewName) == "") {
			a.collabExecWorkspaceCmd("panel.role.save", "创建平台角色", ad.prPassword, collab.SavePlatformRolePayload{
				ExpectedPermissionVersion: list.PermissionVersion,
				RoleID:                    nil,
				Name:                      strings.TrimSpace(ad.prNewName),
				CanCreateProject:          ad.prNewCreateProj,
			}, func(_ json.RawMessage) {
				ad.prNewName = ""
				ad.prNewCreateProj = false
				a.collabLoadPlatformRoles()
			})
		}
	})
	for _, pr := range list.Roles {
		role := pr
		ui.Column(c.Key("pr-"+role.ID)).Padding(10).Gap(4).Radius(swCardRadius).Border(1, p.Border).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Text(c, fmt.Sprintf("%s · 创建项目=%v · 成员 %d 人", role.Name, role.CanCreateProject, len(role.Members))).TextColor(p.Foreground).Grow(1)
				if button("pr-del-"+role.ID, "删除", btnOutline, ad.tplBusy || ad.prPassword == "") {
					a.collabExecWorkspaceCmd("panel.role.delete", "删除平台角色", ad.prPassword, map[string]any{
						"expectedPermissionVersion": list.PermissionVersion,
						"roleId":                    role.ID,
					}, func(_ json.RawMessage) { a.collabLoadPlatformRoles() })
				}
			})
		})
	}
}

// Personal Agent Tokens card (inside routeAccount)
func (a *App) collabAgentTokensCard(c *ui.Context, p *theme.Palette, button func(string, string, btnVariant, bool) bool) {
	cp := a.collabTheme(p)
	n := &a.collab.native
	if n.session == nil {
		return
	}
	ad := &n.ws.admin
	ad.ensureInit()
	cpCard(c, cp, "at-card", cp.cardPad(), func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Column(c).Grow(1).Gap(2).Children(func() {
				ui.Text(c, "Agent 令牌（MCP）").FontSize(15.5).FontWeight(640).TextColor(cp.ink)
				ui.Text(c, "签发用于本机或自动化 Agent 调用协同面板 MCP 的访问令牌。").FontSize(12.5).TextColor(cp.muted)
			})
			if button("at-ref", "刷新令牌", btnOutline, ad.atBusy) {
				a.collabLoadAgentTokens()
			}
		})
		if ad.atNotice != "" {
			cpBanner(c, cp, "at-notice", "done", "", ad.atNotice, nil)
		}
		if ad.atErr != "" {
			cpBanner(c, cp, "at-err", "danger", "", ad.atErr, nil)
		}
		if ad.atOneTimeSecret != "" {
			cpBanner(c, cp, "at-secret", "brand", "新令牌密钥（仅显示一次）", ad.atOneTimeSecret, func() {
				if button("at-sec-clr", "我已保存，关闭密钥", btnOutline, false) {
					ad.atOneTimeSecret = ""
				}
			})
		}
		cpSubtleCard(c, cp, "at-form", 12, func() {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
				artGInput(c.Key("at-name"), cp.pal, &ad.atName, "输入令牌名称（例如：课程开发机）", 32).Grow(1).MinWidth(180)
				if button("at-sc-w", map[bool]string{true: "☑ panel:write", false: "☐ panel:write"}[ad.atWrite], btnGhost, false) {
					ad.atWrite = !ad.atWrite
					if !ad.atWrite {
						ad.atManage = false
					}
				}
				if button("at-sc-m", map[bool]string{true: "☑ panel:manage", false: "☐ panel:manage"}[ad.atManage], btnGhost, false) {
					ad.atManage = !ad.atManage
					if ad.atManage {
						ad.atWrite = true
					}
				}
				cpSegTabs(c, cp, "at-days", []cpSegItem{
					{id: "7", label: "7天"},
					{id: "30", label: "30天"},
					{id: "90", label: "90天"},
				}, strconv.Itoa(ad.atDays), func(next string) {
					if v, err := strconv.Atoi(next); err == nil {
						ad.atDays = v
					}
				})
				if mgBtn(c.Key("at-create"), cp.pal, btnOpt{V: btnPrimary, Label: "创建令牌", Icon: cpIcPlus, Sm: true, Disabled: ad.atBusy || strings.TrimSpace(ad.atName) == ""}).Clicked() {
					scopes := []string{"panel:read"}
					if ad.atWrite {
						scopes = append(scopes, "panel:write")
					}
					if ad.atManage {
						scopes = append(scopes, "panel:manage")
					}
					gen, client, nm, days := n.gen, n.session.Client, strings.TrimSpace(ad.atName), ad.atDays
					ad.atBusy = true
					go func() {
						ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
						defer cancel()
						res, err := client.CreateAgentToken(ctx, nm, scopes, days, nil)
						a.update(func() {
							if n.gen != gen {
								return
							}
							ad.atBusy = false
							if err != nil {
								ad.atErr = collab.DescribeError(err)
								return
							}
							ad.atName = ""
							ad.atOneTimeSecret = res.Secret
							ad.atNotice = "已签发令牌：" + res.Token.Name
							a.collabLoadAgentTokens()
						})
					}()
				}
			})
		})
		if ad.agentTokens != nil {
			if len(ad.agentTokens.Tokens) == 0 {
				ui.Text(c, "尚未创建 Agent 令牌。").FontSize(12.5).TextColor(cp.muted)
			}
			for _, tk := range ad.agentTokens.Tokens {
				tok := tk
				tone, st := "done", "有效"
				if !tok.Active {
					tone, st = "locked", "已失效"
				}
				cpDivider(c, cp)
				ui.Row(c.Key("at-"+tok.ID)).FillWidth().Padding(4, 0).Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
					ui.Text(c, tok.Name).FontSize(13.5).FontWeight(560).TextColor(cp.ink)
					cpMonoChip(c, cp, tok.Prefix+"…")
					ui.Text(c, strings.Join(tok.Scopes, ", ")).FontSize(12).TextColor(cp.muted).Grow(1)
					cpStatusPill(c, cp, tone, st)
					if tok.Active && button("at-rev-"+tok.ID, "撤销", btnDanger, ad.atBusy) {
						gen, client, tid := n.gen, n.session.Client, tok.ID
						ad.atBusy = true
						go func() {
							ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
							defer cancel()
							err := client.RevokeAgentToken(ctx, tid)
							a.update(func() {
								if n.gen != gen {
									return
								}
								ad.atBusy = false
								if err != nil {
									ad.atErr = collab.DescribeError(err)
									return
								}
								ad.atNotice = "已撤销令牌。"
								a.collabLoadAgentTokens()
							})
						}()
					}
				})
			}
		}
	})
}

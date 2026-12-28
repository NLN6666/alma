package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) collabProjectSettingsView(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, cur *collabNavEntry, button func(string, string, btnVariant, bool) bool) {
	cp := a.collabTheme(p)
	ws := &a.collab.native.ws
	ad := &ws.admin
	ad.ensureInit()
	caps := proj.Capabilities

	type stTab struct {
		id, label string
		icon      *ui.SVG
	}
	tabs := []stTab{{"general", "常规", icSettings}}
	if caps.CanAddMembers || caps.CanRemoveMembers || caps.CanImportRoster {
		tabs = append(tabs, stTab{"members", "成员与名单", cpIcUsers})
	}
	tabs = append(tabs, stTab{"permissions", "角色与权限", cpIcShield})
	if proj.ArchivedAt == nil {
		tabs = append(tabs, stTab{"security", "AI 与数据安全", cpIcSparkles})
	}
	if caps.CanManageGitea != nil && *caps.CanManageGitea && caps.CanEditGraph {
		tabs = append(tabs, stTab{"automation", "自动化规则", cpIcSparkles})
	}
	if caps.CanManageGitea != nil && *caps.CanManageGitea {
		tabs = append(tabs, stTab{"gitea", "平台绑定", cpIcGitBranch})
	}
	if proj.Ownership != nil || caps.CanSetArchive || caps.CanDelete {
		tabs = append(tabs, stTab{"management", "项目管理", cpIcLayoutGrid})
	}
	activeLabel := "常规"
	validTab := false
	for _, tb := range tabs {
		if tb.id == ad.settingsTab {
			validTab = true
			activeLabel = tb.label
			break
		}
	}
	if !validTab {
		ad.settingsTab = "general"
	}

	ww, _ := c.Size()
	rail := min(float32(232), max(float32(180), ww*.16))
	compact := ww < 1000
	var split ui.Element
	if compact {
		split = ui.Column(c.Key("st-split-compact"))
	} else {
		split = ui.Row(c.Key("st-split")).AlignItems(ui.Start).MinHeight(360)
	}
	split.FillWidth().Radius(12).Background(cp.surface).Border(1, cp.line).Clip().Children(func() {
		menu := ui.Column(c.Key("st-rail")).Shrink(0).Padding(20, 12).Gap(3).Background(cp.surfaceSubtle)
		if compact {
			menu.FillWidth()
		} else {
			menu.Width(rail).MinHeight(360)
		}
		menu.Children(func() {
			ui.Text(c, "项目设置").FontSize(12).FontWeight(650).TextColor(cp.muted).Padding(0, 8, 6, 8)
			for _, tb := range tabs {
				if cpSidebarItem(c, cp, "stab-"+tb.id, tb.label, tb.label, tb.icon, ad.settingsTab == tb.id, false, 0, "", false) {
					if ad.settingsTab != tb.id {
						ad.security = nil
					}
					ad.settingsTab = tb.id
					ad.settingsErr = ""
					ad.settingsNotice = ""
				}
			}
		})
		if compact {
			cpDivider(c, cp)
		} else {
			ui.Box(c).Width(1).FillHeight().Background(cp.line).Shrink(0)
		}
		// Right .settings-detail
		detail := ui.Column(c.Key("st-detail")).MinWidth(0).Padding(24, min(float32(36), max(float32(20), ww*.024)), 32, min(float32(36), max(float32(20), ww*.024))).Gap(20).Justify(ui.Start)
		if compact {
			detail.FillWidth()
		} else {
			detail.Grow(1)
		}
		detail.Children(func() {
			ui.Text(c, activeLabel).FontSize(18).FontWeight(650).TextColor(cp.ink)
			cpDivider(c, cp)
			if ad.settingsNotice != "" {
				cpBanner(c, cp, "st-notice", "info", "", ad.settingsNotice, nil)
			}
			if ad.settingsErr != "" {
				cpBanner(c, cp, "st-err", "danger", "", ad.settingsErr, nil)
			}
			switch ad.settingsTab {
			case "general":
				a.collabSettingsGeneral(c, p, proj, button)
			case "members":
				a.collabSettingsMembers(c, p, proj, button)
			case "security":
				a.collabSettingsSecurity(c, cp, proj, button)
			case "permissions":
				a.collabSettingsPermissions(c, p, proj, cur, button)
			case "automation":
				a.collabSettingsAutomation(c, p, proj, button)
			case "gitea":
				a.collabSettingsGitea(c, p, proj, button)
			case "management":
				a.collabSettingsManagement(c, p, proj, button)
			}
		})
	})
}

func (a *App) collabSettingsGeneral(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, button func(string, string, btnVariant, bool) bool) {
	n := &a.collab.native
	ad := &n.ws.admin
	if !ad.tzDraftInit {
		ad.tzDraft = proj.TimeZone
		ad.tzDraftRev = proj.SettingsRevision
		ad.tzDraftInit = true
	}
	ui.Column(c.Key("st-gen")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Text(c, "项目时区").FontWeight(600).TextColor(p.Foreground)
		if proj.Capabilities.CanEditSettings && proj.ArchivedAt == nil {
			artGInput(c.Key("st-tz-in"), p, &ad.tzDraft, "例如 Asia/Shanghai 或 UTC", 32).FillWidth()
			g5Input(c.Key("st-tz-pw"), p, &ad.confirmPassword, "当前密码（修改时区必填）").Password().Height(32).FillWidth()
			if button("st-tz-save", "保存时区", btnPrimary, ad.settingsBusy || strings.TrimSpace(ad.tzDraft) == "" || ad.confirmPassword == "") {
				a.collabExecSettingsCmd("project.timezone.update", "更新项目时区", ad.confirmPassword, map[string]any{
					"projectId":                proj.ProjectID,
					"expectedSettingsRevision": proj.SettingsRevision,
					"timeZone":                 strings.TrimSpace(ad.tzDraft),
				}, func() { ad.tzDraftInit = false })
			}
		} else {
			ui.Text(c, "当前时区："+proj.TimeZone).TextColor(p.Foreground)
		}
		arch := "未归档"
		if proj.ArchivedAt != nil {
			arch = "已归档（" + *proj.ArchivedAt + "）"
		}
		ui.Text(c, "归档状态："+arch).TextColor(p.MutedForeground)
		if n.session != nil && n.session.Session.Capabilities.CanManageWorkflowTemplates {
			if button("st-save-tpl", "另存为流程模板", btnOutline, ad.settingsBusy) {
				tpl := collab.TemplateFromProject(proj)
				ad.tplDraft = &tpl
				ad.tplEditingID = collab.NewUUID()
				ad.tplEditingVer = 0
				a.collabNavTo(collabNavEntry{Kind: routeTemplates, Page: 1, Filter: "all"})
			}
		}
	})
}

func (a *App) collabSettingsMembers(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, button func(string, string, btnVariant, bool) bool) {
	ad := &a.collab.native.ws.admin
	caps := proj.Capabilities

	if caps.CanAddMembers || caps.CanRemoveMembers {
		ui.Column(c.Key("st-mem")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
			ui.Text(c, fmt.Sprintf("项目成员（%d 人）", len(proj.AssignableMembers))).FontWeight(600).TextColor(p.Foreground)
			q := cpQuery(*cpSearchPeople(c, a.collabTheme(p), "existing-"+proj.ProjectID, "搜索项目成员"))
			names := cpRosterMatches(proj, q)
			for _, m := range proj.RemovableMembers {
				if !names[m.UserID] && !cpNameMatch(m.UserName, q) {
					continue
				}
				mem := m
				roleTxt := "成员"
				if mem.IsTeacher {
					roleTxt = "教师"
				}
				ui.Row(c.Key("st-rm-" + mem.UserID)).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, mem.UserName).TextColor(p.Foreground).MinWidth(0).Grow(1).Wrap()
					ui.Text(c, roleTxt).Width(40).Shrink(0).FontSize(12).TextColor(p.MutedForeground)
					if caps.CanRemoveMembers && proj.ArchivedAt == nil {
						if button("st-rm-btn-"+mem.UserID, "移除", btnOutline, ad.settingsBusy) {
							a.collabExecSettingsCmd("project.member.remove", "移除成员 "+mem.UserName, "", map[string]any{
								"projectId":          proj.ProjectID,
								"userId":             mem.UserID,
								"expectedGeneration": mem.Generation,
							}, nil)
						}
					}
				})
			}
			if caps.CanAddMembers && proj.ArchivedAt == nil {
				ui.Text(c, "搜索并添加成员").FontWeight(600).FontSize(12).TextColor(p.Foreground)
				ui.Row(c).Gap(6).Children(func() {
					before := ad.memberSearch
					g3Input(c.Key("st-mem-q"), p, &ad.memberSearch, "账号、姓名或拼音首字母（至少 2 字符）").Label("搜索新成员").Grow(1)
					if before != ad.memberSearch {
						ad.memberResults = nil
						ad.memberSearched = false
					}
					if button("st-mem-find", "搜索", btnOutline, ad.settingsBusy || len([]rune(strings.TrimSpace(ad.memberSearch))) < 2) {
						a.collabSearchMembers(proj.ProjectID, ad.memberSearch)
					}
				})
				g5Input(c.Key("st-mem-pw"), p, &ad.confirmPassword, "当前密码（添加成员必填）").Password().Height(32).FillWidth()
				if ad.memberSearched {
					if len(ad.memberResults) == 0 {
						ui.Text(c, "未找到匹配的用户。").FontSize(12).TextColor(p.MutedForeground)
					}
					for _, u := range ad.memberResults {
						usr := u
						ui.Row(c.Key("st-add-" + usr.UserID)).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Text(c, usr.UserName).TextColor(p.Foreground).MinWidth(0).Grow(1).Wrap()
							if button("st-add-btn-"+usr.UserID, "添加", btnPrimary, ad.settingsBusy || ad.confirmPassword == "") {
								a.collabExecSettingsCmd("project.member.add", "添加成员 "+usr.UserName, ad.confirmPassword, map[string]string{
									"projectId": proj.ProjectID,
									"userId":    usr.UserID,
								}, nil)
							}
						})
					}
				}
			}
		})
	}

	if caps.CanImportRoster && proj.ArchivedAt == nil {
		ui.Column(c.Key("st-roster")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
			ui.Text(c, "名单导入（CSV / XLSX，最多 100 条）").FontWeight(600).TextColor(p.Foreground)
			if ad.rosterNotice != "" {
				ui.Text(c, ad.rosterNotice).FontSize(12).TextColor(p.MutedForeground).Wrap()
			}
			ui.Row(c).Gap(6).Wrap().Children(func() {
				if button("st-ros-tpl", "下载 CSV 名单模板", btnOutline, ad.settingsBusy) {
					a.collabDownloadRosterTemplate(proj.ProjectID)
				}
				if button("st-ros-pick", "选择名单文件", btnOutline, ad.settingsBusy) {
					a.collabPickRosterFile()
				}
				gtLbl := "同时开通 Gitea：关"
				if ad.rosterWithGitea {
					gtLbl = "同时开通 Gitea：开"
				}
				if button("st-ros-gt", gtLbl, btnGhost, ad.settingsBusy) {
					ad.rosterWithGitea = !ad.rosterWithGitea
					ad.rosterPreview = nil
				}
				if len(ad.rosterBytes) > 0 && button("st-ros-prev", "预览名单", btnPrimary, ad.settingsBusy) {
					a.collabPreviewRoster(proj.ProjectID)
				}
			})
			if ad.rosterPreview != nil {
				for _, row := range ad.rosterPreview.Rows {
					ui.Text(c, fmt.Sprintf("#%d %s · %s · %s · %s · %s", row.Row, row.StudentID, row.Name, row.ClassName, row.Role, row.Status)).FontSize(12).TextColor(p.Foreground).Wrap()
				}
				if ad.rosterPreview.Token != nil {
					if ad.rosterPreview.RequiresPassword {
						g5Input(c.Key("st-ros-pw"), p, &ad.confirmPassword, "当前密码（提交名单必填）").Password().Height(32).FillWidth()
					}
					if button("st-ros-commit", "提交名单并保存初始账号单", btnPrimary, ad.settingsBusy || (ad.rosterPreview.RequiresPassword && ad.confirmPassword == "")) {
						a.collabCommitRoster(proj.ProjectID)
					}
				} else {
					ui.Text(c, "存在异常行，请修正后重新预览。").FontSize(12).TextColor(p.Destructive)
				}
			}
			if ad.rosterGitea != nil && len(ad.rosterGitea.Rows) > 0 {
				ui.Text(c, "Gitea 开通结果").FontWeight(600).FontSize(12).TextColor(p.Foreground)
				for _, gr := range ad.rosterGitea.Rows {
					ui.Text(c, fmt.Sprintf("#%d %s · %s", gr.Row, gr.StudentID, gr.Status)).FontSize(12).TextColor(p.MutedForeground)
				}
			}
		})
	}
}

func (a *App) collabSettingsPermissions(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, cur *collabNavEntry, button func(string, string, btnVariant, bool) bool) {
	n := &a.collab.native
	ad := &n.ws.admin
	rd := &ad.roles
	rd.ensureMaps()
	caps := proj.Capabilities
	baseVer := proj.PermissionVersion.Project

	ui.Row(c.Key("st-perm-mode")).Gap(6).AlignItems(ui.Center).Children(func() {
		bv, ev := btnOutline, btnGhost
		if rd.expertMode {
			bv, ev = btnGhost, btnOutline
		}
		if button("st-pm-basic", "基础模式", bv, false) {
			rd.expertMode = false
		}
		if button("st-pm-expert", "专家模式", ev, false) {
			rd.expertMode = true
		}
		if rd.expertMode && button("st-pm-explain", "查询本人权限来源", btnOutline, ad.permExplainBusy) {
			a.collabExplainPermissions(proj.ProjectID)
		}
	})

	// Role Preview launcher (strictly isolated read-only context).
	if caps.CanPreviewRoles {
		ui.Column(c.Key("st-preview-launch")).Padding(12).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Text(c, "只读角色预览").FontWeight(600).FontSize(12).TextColor(p.Foreground).Grow(1)
				if button("st-pv-load", "刷新可预览角色", btnGhost, false) {
					a.collabLoadPreviewOptions(proj.ProjectID)
				}
			})
			ui.Text(c, "以独立只读上下文查看目标角色可见范围与模拟能力；不允许写入、下载或进入 AI 引用。").FontSize(12).TextColor(p.MutedForeground).Wrap()
			if rd.previewErr != "" {
				ui.Text(c, rd.previewErr).FontSize(12).TextColor(p.Destructive).Wrap()
			}
			if rd.previewOptsOK {
				ui.Row(c).Gap(6).Wrap().Children(func() {
					for _, pr := range rd.previewRoles {
						roleOpt := pr
						if button("st-pv-start-"+roleOpt.Key, "预览："+roleOpt.Name, btnOutline, false) {
							a.collabStartRolePreview(proj.ProjectID, []string{roleOpt.Key}, *cur)
						}
					}
				})
			}
		})
	}

	if caps.CanManageRoles {
		ui.Column(c.Key("st-roles")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
				ui.Text(c, "项目角色").FontWeight(600).TextColor(p.Foreground)
				for _, fixed := range []string{"Owner", "Member"} {
					v := btnGhost
					if rd.active == fixed {
						v = btnOutline
					}
					if button("st-r-"+fixed, fixed, v, false) {
						rd.active = fixed
					}
				}
				for _, r := range proj.Roles {
					rv := btnGhost
					if rd.active == r.ID {
						rv = btnOutline
					}
					if button("st-r-"+r.ID, r.Name, rv, false) {
						rd.active = r.ID
						rd.editRoleID = r.ID
						rd.editName = r.Name
						rd.editTZ = r.CanEditTimeZone
						rd.editDue = r.CanEditAssignedDue
						rd.editBiz = map[string]bool{}
						for _, bp := range r.BusinessPermissions {
							rd.editBiz[bp] = true
						}
					}
				}
				nv := btnGhost
				if rd.active == "new" {
					nv = btnOutline
				}
				if button("st-r-new", "新建角色", nv, false) {
					rd.active = "new"
				}
				tv := btnGhost
				if rd.active == "tools" {
					tv = btnOutline
				}
				if button("st-r-tools", "角色工具", tv, false) {
					rd.active = "tools"
				}
			})

			g5Input(c.Key("st-role-pw"), p, &ad.confirmPassword, "当前密码（所有角色/权限变更必填）").Password().Height(32).FillWidth()

			switch rd.active {
			case "Owner":
				ui.Text(c, "Owner 为内置项目所有者角色；所有权转让请在「项目管理」办理。").FontSize(12).TextColor(p.MutedForeground)
			case "Member":
				ui.Text(c, "Member 为基础成员角色，加入项目自动分配。").FontSize(12).TextColor(p.MutedForeground)
			case "new":
				artGInput(c.Key("st-rn-name"), p, &rd.newName, "角色名称", 30).FillWidth()
				ui.Row(c).Gap(6).Wrap().Children(func() {
					if button("st-rn-tz", map[bool]string{true: "☑ 时区编辑", false: "☐ 时区编辑"}[rd.newTZ], btnGhost, false) {
						rd.newTZ = !rd.newTZ
					}
					if button("st-rn-due", map[bool]string{true: "☑ 本人截止编辑", false: "☐ 本人截止编辑"}[rd.newDue], btnGhost, false) {
						rd.newDue = !rd.newDue
					}
				})
				if caps.CanApplyRoleTemplates {
					ui.Text(c, "业务权限").FontSize(12).TextColor(p.MutedForeground)
					ui.Row(c).Gap(4).Wrap().Children(func() {
						for _, bp := range collab.ProjectRoleBusinessPermissionAll {
							if bp == collab.ProjectAiSecurityManage && caps.CanManageAiSecurity == nil {
								continue
							}
							perm := bp
							mark := "☐ "
							if rd.newBiz[perm] {
								mark = "☑ "
							}
							if button("st-rnb-"+perm, mark+collab.ProjectPermissionLabel(perm), btnGhost, false) {
								rd.newBiz[perm] = !rd.newBiz[perm]
							}
						}
					})
				}
				if button("st-rn-save", "创建角色", btnPrimary, ad.settingsBusy || strings.TrimSpace(rd.newName) == "" || ad.confirmPassword == "") {
					var biz []string
					for perm, on := range rd.newBiz {
						if on {
							biz = append(biz, perm)
						}
					}
					due := rd.newDue
					payload := collab.SaveProjectRolePayload{
						ProjectID:                 proj.ProjectID,
						ExpectedPermissionVersion: baseVer,
						RoleID:                    nil,
						Name:                      strings.TrimSpace(rd.newName),
						CanEditTimeZone:           rd.newTZ,
					}
					if caps.CanApplyRoleTemplates {
						payload.CanEditAssignedDue = &due
						if len(biz) > 0 {
							payload.BusinessPermissions = biz
						}
					}
					a.collabExecSettingsCmd("project.role.save", "创建角色", ad.confirmPassword, payload, func() {
						rd.newName = ""
						rd.newTZ = false
						rd.newDue = false
						clear(rd.newBiz)
					})
				}
			case "tools":
				// Role ranking preview & commit.
				if len(proj.Roles) > 1 && rd.expertMode {
					if len(rd.orderIDs) != len(proj.Roles) || rd.orderPermVer != baseVer {
						rd.orderIDs = make([]string, len(proj.Roles))
						for i, r := range proj.Roles {
							rd.orderIDs[i] = r.ID
						}
						rd.orderPermVer = baseVer
					}
					ui.Text(c, "角色排名调整").FontWeight(600).FontSize(12).TextColor(p.Foreground)
					for i, rid := range rd.orderIDs {
						idx := i
						nm := rid
						for _, r := range proj.Roles {
							if r.ID == rid {
								nm = r.Name
								break
							}
						}
						ui.Row(c.Key("st-ord-" + rid)).Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Text(c, fmt.Sprintf("%d. %s", idx+1, nm)).TextColor(p.Foreground).Grow(1)
							if idx > 0 && button("st-oup-"+rid, "上移", btnGhost, false) {
								rd.orderIDs[idx-1], rd.orderIDs[idx] = rd.orderIDs[idx], rd.orderIDs[idx-1]
								rd.orderPreview = nil
							}
							if idx+1 < len(rd.orderIDs) && button("st-odn-"+rid, "下移", btnGhost, false) {
								rd.orderIDs[idx+1], rd.orderIDs[idx] = rd.orderIDs[idx], rd.orderIDs[idx+1]
								rd.orderPreview = nil
							}
						})
					}
					ui.Row(c).Gap(6).Children(func() {
						if button("st-ord-prev", "预览排名影响", btnOutline, ad.settingsBusy) {
							gen, client := n.gen, n.session.Client
							ids := append([]string(nil), rd.orderIDs...)
							go func() {
								ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
								defer cancel()
								pv, err := client.PreviewProjectRoleOrder(ctx, proj.ProjectID, baseVer, ids)
								a.update(func() {
									if n.gen != gen {
										return
									}
									if err != nil {
										ad.settingsErr = collab.DescribeError(err)
										return
									}
									rd.orderPreview = &pv
								})
							}()
						}
						if rd.orderPreview != nil && button("st-ord-commit", fmt.Sprintf("确认保存排名（影响 %d 处）", rd.orderPreview.SourceChanges), btnPrimary, ad.settingsBusy || ad.confirmPassword == "") {
							pv := rd.orderPreview
							a.collabExecSettingsCmd("project.role.reorder.commit", "保存角色排名", ad.confirmPassword, map[string]any{
								"projectId":                 proj.ProjectID,
								"expectedPermissionVersion": baseVer,
								"roleIds":                   pv.RoleIDs,
								"previewExpiresAt":          pv.ExpiresAt,
								"previewProof":              pv.Proof,
							}, func() { rd.orderPreview = nil })
						}
					})
				}
				// Role template preview & apply.
				if caps.CanApplyRoleTemplates && len(proj.Roles) > 0 {
					ui.Text(c, "重应用内置角色模板").FontWeight(600).FontSize(12).TextColor(p.Foreground)
					ui.Row(c).Gap(6).Wrap().Children(func() {
						for _, r := range proj.Roles {
							roleItem := r
							v := btnGhost
							if rd.tplRoleID == roleItem.ID {
								v = btnOutline
							}
							if button("st-tr-"+roleItem.ID, roleItem.Name, v, false) {
								rd.tplRoleID = roleItem.ID
								rd.tplPreview = nil
							}
						}
					})
					ui.Row(c).Gap(6).Children(func() {
						for _, tid := range []string{collab.RoleTemplateTimeZoneID, collab.RoleTemplateAssignedDeadlineID} {
							v := btnGhost
							if rd.tplID == tid {
								v = btnOutline
							}
							if button("st-tid-"+tid, tid, v, false) {
								rd.tplID = tid
								rd.tplPreview = nil
							}
						}
						if rd.tplRoleID != "" && button("st-tp-prev", "预览模板差异", btnOutline, ad.settingsBusy) {
							gen, client := n.gen, n.session.Client
							rid, tid := rd.tplRoleID, rd.tplID
							go func() {
								ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
								defer cancel()
								pv, err := client.PreviewProjectRoleTemplate(ctx, proj.ProjectID, baseVer, rid, tid, 1)
								a.update(func() {
									if n.gen != gen {
										return
									}
									if err != nil {
										ad.settingsErr = collab.DescribeError(err)
										return
									}
									rd.tplPreview = &pv
								})
							}()
						}
					})
					if rd.tplPreview != nil {
						pv := rd.tplPreview
						ui.Text(c, fmt.Sprintf("新增：%v · 移除：%v · 保留：%v", pv.Added, pv.Removed, pv.Kept)).FontSize(12).TextColor(p.MutedForeground).Wrap()
						if button("st-tp-apply", "确认应用模板", btnPrimary, ad.settingsBusy || ad.confirmPassword == "") {
							a.collabExecSettingsCmd("project.role.template.apply", "应用角色模板", ad.confirmPassword, map[string]any{
								"projectId":                 proj.ProjectID,
								"expectedPermissionVersion": baseVer,
								"roleId":                    pv.RoleID,
								"templateId":                pv.TemplateID,
								"templateVersion":           pv.TemplateVersion,
								"previewExpiresAt":          pv.ExpiresAt,
								"previewProof":              pv.Proof,
							}, func() { rd.tplPreview = nil })
						}
					}
				}
				// Direct TimeZone grant/deny.
				if rd.expertMode && caps.CanManageDirectTimeZoneRule {
					ui.Text(c, "直接时区授权").FontWeight(600).FontSize(12).TextColor(p.Foreground)
					for _, g := range proj.DirectTimeZoneGrants {
						gr := g
						ui.Row(c.Key("st-dg-" + gr.UserID)).Gap(6).AlignItems(ui.Center).Children(func() {
							kind := "允许"
							if gr.IsDeny {
								kind = "拒绝"
							}
							ui.Text(c, gr.UserName+" · "+kind).FontSize(12).TextColor(p.Foreground).Grow(1)
							if button("st-dgr-"+gr.UserID, "撤回", btnGhost, ad.settingsBusy || ad.confirmPassword == "") {
								if gr.IsDeny {
									a.collabExecSettingsCmd("project.permission.direct.deny.set", "解除直接拒绝", ad.confirmPassword, map[string]any{
										"projectId": proj.ProjectID, "expectedPermissionVersion": baseVer, "userId": gr.UserID, "denied": false,
									}, nil)
								} else {
									a.collabExecSettingsCmd("project.permission.direct.set", "撤回直接授权", ad.confirmPassword, collab.SetProjectDirectTimeZoneGrantPayload{
										ProjectID: proj.ProjectID, ExpectedPermissionVersion: baseVer, UserID: gr.UserID, Granted: false, ExpiresAt: nil,
									}, nil)
								}
							}
						})
					}
				}
			default:
				var selRole *collab.ProjectRoleView
				for i := range proj.Roles {
					if proj.Roles[i].ID == rd.active {
						selRole = &proj.Roles[i]
						break
					}
				}
				if selRole != nil {
					ui.Text(c, "编辑角色："+selRole.Name).FontWeight(600).TextColor(p.Foreground)
					ui.Row(c).Gap(6).Wrap().Children(func() {
						if button("st-re-tz", map[bool]string{true: "☑ 时区编辑", false: "☐ 时区编辑"}[rd.editTZ], btnGhost, false) {
							rd.editTZ = !rd.editTZ
						}
						if button("st-re-due", map[bool]string{true: "☑ 本人截止编辑", false: "☐ 本人截止编辑"}[rd.editDue], btnGhost, false) {
							rd.editDue = !rd.editDue
						}
					})
					if caps.CanApplyRoleTemplates {
						ui.Row(c).Gap(4).Wrap().Children(func() {
							for _, bp := range collab.ProjectRoleBusinessPermissionAll {
								if bp == collab.ProjectAiSecurityManage && caps.CanManageAiSecurity == nil {
									continue
								}
								perm := bp
								mark := "☐ "
								if rd.editBiz[perm] {
									mark = "☑ "
								}
								if button("st-reb-"+perm, mark+collab.ProjectPermissionLabel(perm), btnGhost, false) {
									rd.editBiz[perm] = !rd.editBiz[perm]
								}
							}
						})
					}
					ui.Row(c).Gap(6).Children(func() {
						if button("st-re-save", "保存角色权限", btnPrimary, ad.settingsBusy || ad.confirmPassword == "") {
							var biz []string
							for perm, on := range rd.editBiz {
								if on {
									biz = append(biz, perm)
								}
							}
							rid := selRole.ID
							a.collabExecSettingsCmd("project.role.permissions.set", "保存角色权限", ad.confirmPassword, collab.SetProjectRolePermissionsPayload{
								ProjectID: proj.ProjectID, ExpectedPermissionVersion: baseVer, RoleID: &rid,
								CanEditTimeZone: rd.editTZ, CanEditAssignedDue: rd.editDue, BusinessPermissions: biz,
							}, nil)
						}
						if button("st-re-del", "删除角色", btnOutline, ad.settingsBusy || ad.confirmPassword == "") {
							rid := selRole.ID
							a.collabExecSettingsCmd("project.role.delete", "删除角色 "+selRole.Name, ad.confirmPassword, map[string]any{
								"projectId": proj.ProjectID, "expectedPermissionVersion": baseVer, "roleId": rid,
							}, func() { rd.active = "Owner" })
						}
					})
					// Role members assignment.
					ui.Text(c, fmt.Sprintf("角色成员（%d 人）", len(selRole.Assignments))).FontWeight(600).FontSize(12).TextColor(p.Foreground)
					q := cpQuery(*cpSearchPeople(c, a.collabTheme(p), "role-"+selRole.ID, "搜索角色成员"))
					names := cpRosterMatches(proj, q)
					for _, m := range proj.RemovableMembers {
						mem := m
						assigned := false
						for _, asgn := range selRole.Assignments {
							if asgn.UserID == mem.UserID {
								assigned = true
								break
							}
						}
						if !assigned && !names[mem.UserID] && !cpNameMatch(mem.UserName, q) {
							continue
						}
						lbl := "分配 " + mem.UserName
						if assigned {
							lbl = "撤回 " + mem.UserName
						}
						if button("st-rmem-"+mem.UserID, lbl, btnGhost, ad.settingsBusy || ad.confirmPassword == "") {
							a.collabExecSettingsCmd("project.role.member.set", lbl, ad.confirmPassword, map[string]any{
								"projectId": proj.ProjectID, "expectedPermissionVersion": baseVer, "roleId": selRole.ID, "userId": mem.UserID, "assigned": !assigned,
							}, nil)
						}
					}
				}
			}
		})
	}

	if ad.permExplainErr != "" {
		ui.Text(c, ad.permExplainErr).FontSize(12).TextColor(p.Destructive)
	}
	if ad.permExplain != nil {
		ui.Column(c.Key("st-explain")).Padding(12).Gap(4).Radius(swCardRadius).Border(1, p.Border).Children(func() {
			ui.Text(c, "本人权限来源解释").FontWeight(600).FontSize(12).TextColor(p.Foreground)
			for _, d := range ad.permExplain.Decisions {
				st := "拒绝"
				if d.Allowed {
					st = "允许"
				}
				ui.Text(c, fmt.Sprintf("%s · %s · %s", collab.ProjectPermissionLabel(d.Permission), st, d.Reason)).FontSize(12).TextColor(p.MutedForeground).Wrap()
			}
		})
	}
}

func (a *App) collabSettingsAutomation(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, button func(string, string, btnVariant, bool) bool) {
	ad := &a.collab.native.ws.admin
	ad.ensureInit()
	ui.Column(c.Key("st-auto")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Text(c, "自动化规则").FontWeight(600).TextColor(p.Foreground)
		if ad.automationErr != "" {
			ui.Text(c, ad.automationErr).TextColor(p.Destructive)
		}
		if ad.automation != nil {
			for _, r := range ad.automation.Rules {
				rule := r
				ui.Row(c.Key("st-ar-" + rule.ID)).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, fmt.Sprintf("%s · 节点 %d · 收件人 %d · 通知负责人=%v", rule.Trigger, len(rule.NodeIDs), len(rule.RecipientIDs), rule.NotifyOwner)).FontSize(12).TextColor(p.Foreground).Grow(1).Wrap()
					if button("st-ard-"+rule.ID, "删除", btnOutline, ad.settingsBusy) {
						a.collabExecSettingsCmd("project.automation.delete", "删除规则", "", map[string]string{
							"projectId": proj.ProjectID,
							"ruleId":    rule.ID,
						}, func() { a.collabLoadProjectAutomation(proj.ProjectID) })
					}
				})
			}
		}
		ui.Row(c).Gap(4).Wrap().Children(func() {
			for _, tg := range []string{"Ready", "Submitted", "Approved", "Rejected"} {
				v := btnGhost
				if ad.autoTrigger == tg {
					v = btnOutline
				}
				if button("st-atg-"+tg, tg, v, false) {
					ad.autoTrigger = tg
				}
			}
		})
		if button("st-aown", map[bool]string{true: "☑ 通知项目负责人", false: "☐ 通知项目负责人"}[ad.autoNotifyOwner], btnGhost, false) {
			ad.autoNotifyOwner = !ad.autoNotifyOwner
		}
		if button("st-aadd", "添加自动化规则", btnPrimary, ad.settingsBusy) {
			var recips []string
			for uid, on := range ad.autoRecipients {
				if on {
					recips = append(recips, uid)
				}
			}
			if recips == nil {
				recips = []string{}
			}
			a.collabExecSettingsCmd("project.automation.save", "添加自动化规则", "", map[string]any{
				"projectId":    proj.ProjectID,
				"ruleId":       collab.NewUUID(),
				"trigger":      ad.autoTrigger,
				"nodeIds":      []string{},
				"recipientIds": recips,
				"notifyOwner":  ad.autoNotifyOwner,
			}, func() { a.collabLoadProjectAutomation(proj.ProjectID) })
		}
	})
}

func (a *App) collabSettingsGitea(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, button func(string, string, btnVariant, bool) bool) {
	ad := &a.collab.native.ws.admin
	ui.Column(c.Key("st-gt")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Text(c, "Gitea 仓库绑定").FontWeight(600).TextColor(p.Foreground)
		if ad.giteaErr != "" {
			ui.Text(c, ad.giteaErr).TextColor(p.Destructive)
		}
		if ad.giteaBinding == nil {
			if ad.giteaErr != "" {
				if button("st-gt-reload", "重新读取绑定状态", btnOutline, ad.settingsBusy) {
					ad.giteaErr = ""
					a.collabLoadGiteaBinding(proj.ProjectID)
				}
			} else {
				ui.Text(c, "正在读取绑定状态…").TextColor(p.MutedForeground)
			}
			return
		}
		b := ad.giteaBinding
		repo := "未绑定"
		if b.Repository != nil && *b.Repository != "" {
			repo = *b.Repository
		}
		ui.Text(c, fmt.Sprintf("状态：%s · 仓库：%s", b.Status, repo)).TextColor(p.Foreground)
		onGiteaChanged := func() {
			a.collab.links.selection.Epoch++
			a.collab.dropFlow()
			a.collab.status = "项目仓库绑定已更新，请重新打开并核对仓库。"
			a.collabLoadGiteaBinding(proj.ProjectID)
		}
		for _, rName := range b.AvailableRepositories {
			rn := rName
			if button("st-gt-sel-"+rn, "绑定 "+rn, btnOutline, ad.settingsBusy) {
				a.collabExecSettingsCmd("project.gitea.set", "绑定仓库", "", collab.SetGiteaBindingPayload{
					ProjectID: proj.ProjectID, ExpectedBindingID: b.BindingID, Repository: &rn,
				}, onGiteaChanged)
			}
		}
		if ad.giteaOwned != nil {
			for _, opt := range ad.giteaOwned.Repositories {
				o := opt
				if button("st-gto-"+o.Repository, "绑定我的仓库 "+o.Repository, btnOutline, ad.settingsBusy) {
					rn := o.Repository
					rid := o.RepositoryID
					a.collabExecSettingsCmd("project.gitea.set", "绑定仓库", "", collab.SetGiteaBindingPayload{
						ProjectID: proj.ProjectID, ExpectedBindingID: b.BindingID, Repository: &rn, RepositoryID: &rid,
					}, onGiteaChanged)
				}
			}
		}
		if b.BindingID != nil && button("st-gt-unbind", "解绑仓库", btnOutline, ad.settingsBusy) {
			a.collabExecSettingsCmd("project.gitea.set", "解绑仓库", "", collab.SetGiteaBindingPayload{
				ProjectID: proj.ProjectID, ExpectedBindingID: b.BindingID, Repository: nil,
			}, onGiteaChanged)
		}
	})
}

func (a *App) collabSettingsManagement(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, button func(string, string, btnVariant, bool) bool) {
	ad := &a.collab.native.ws.admin
	caps := proj.Capabilities
	baseVer := proj.PermissionVersion.Project

	ui.Column(c.Key("st-mgmt")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		g5Input(c.Key("st-mgmt-pw"), p, &ad.confirmPassword, "当前密码（归档/删除/转让所有权必填）").Password().Height(32).FillWidth()
		if proj.Ownership != nil {
			ov := proj.Ownership
			ui.Text(c, "项目所有权转让").FontWeight(600).TextColor(p.Foreground)
			if ov.Offer != nil {
				if ov.CanOffer {
					ui.Text(c, "等待接收："+ov.Offer.TargetName).FontSize(12).TextColor(p.MutedForeground)
					if button("st-own-cancel", "撤回转让", btnOutline, ad.settingsBusy || ad.confirmPassword == "") {
						a.collabExecSettingsCmd("project.owner.transfer.cancel", "撤回转让", ad.confirmPassword, map[string]any{
							"projectId": proj.ProjectID, "expectedPermissionVersion": baseVer, "offerId": ov.Offer.ID,
						}, nil)
					}
				} else {
					artGInput(c.Key("st-own-name"), p, &ad.transferNewName, "接管后项目名（可选）", 30).FillWidth()
					if button("st-own-accept", "接受转让", btnPrimary, ad.settingsBusy || ad.confirmPassword == "") {
						payload := map[string]any{"projectId": proj.ProjectID, "expectedPermissionVersion": baseVer, "offerId": ov.Offer.ID}
						if nm := strings.TrimSpace(ad.transferNewName); nm != "" {
							payload["newName"] = nm
						}
						a.collabExecSettingsCmd("project.owner.transfer.accept", "接受转让", ad.confirmPassword, payload, nil)
					}
				}
			} else if ov.CanOffer {
				q := cpQuery(*cpSearchPeople(c, a.collabTheme(p), "owner-"+proj.ProjectID, "搜索接管人"))
				names := cpRosterMatches(proj, q)
				for _, cand := range ov.Candidates {
					if !cpMemberMatch(cand, q) && !names[cand.UserID] {
						continue
					}
					cd := cand
					if button("st-own-off-"+cd.UserID, "转让给 "+cd.UserName, btnOutline, ad.settingsBusy || ad.confirmPassword == "") {
						a.collabExecSettingsCmd("project.owner.transfer.offer", "发起转让", ad.confirmPassword, map[string]any{
							"projectId": proj.ProjectID, "expectedPermissionVersion": baseVer, "userId": cd.UserID,
						}, nil)
					}
				}
			}
		}
		if caps.CanSetArchive {
			arch := proj.ArchivedAt == nil
			lbl := "归档项目"
			if !arch {
				lbl = "恢复项目"
			}
			if button("st-proj-arch", lbl, btnOutline, ad.settingsBusy || ad.confirmPassword == "") {
				a.collabExecSettingsCmd("project.archive.set", lbl, ad.confirmPassword, map[string]any{
					"projectId":               proj.ProjectID,
					"expectedArchiveRevision": proj.ArchiveRevision,
					"archived":                arch,
				}, nil)
			}
		}
		if caps.CanDelete {
			ui.Text(c, "删除项目（需先归档并输入完整项目名称）").FontWeight(600).TextColor(p.Destructive)
			artGInput(c.Key("st-del-name"), p, &ad.deleteProjName, proj.Name, 30).FillWidth()
			if button("st-proj-del", "永久删除项目", btnOutline, ad.settingsBusy || ad.confirmPassword == "" || ad.deleteProjName != proj.Name) {
				a.collabExecSettingsCmd("project.delete", "删除项目", ad.confirmPassword, map[string]any{
					"projectId":               proj.ProjectID,
					"expectedArchiveRevision": proj.ArchiveRevision,
					"confirmName":             ad.deleteProjName,
					"confirmContents":         true,
				}, func() {
					a.collabNativeFetchProjects()
					a.collabNavTo(collabNavEntry{Kind: routeProjects, Page: 1, Filter: "active"})
				})
			}
		}
	})
}

// Shared Audit Pane (Global when projectID == "", Project otherwise).
func (a *App) collabAuditPane(c *ui.Context, p *theme.Palette, projectID string, caps collab.AuditCapabilities, button func(string, string, btnVariant, bool) bool) {
	ad := &a.collab.native.ws.admin
	ad.ensureInit()
	as := &ad.globalAudit
	title := "全局审计"
	account := false
	if cur := a.collab.native.ws.current(); cur != nil && cur.Kind == routeAccountAudit && projectID == "" {
		account = true
		as = &ad.accountAudit
		title = "审计"
	}
	if projectID != "" {
		as = &ad.projAudit
		title = "项目审计"
	}
	if !caps.CanView {
		ui.Text(c, "你没有"+title+"读取权限。").TextColor(p.Destructive)
		return
	}
	if as.scope != projectID {
		as.resetForScope(projectID)
		a.collabAuditLoad(as)
	}

	ui.Column(c.Key("aud-"+projectID)).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Text(c, title).FontSize(26).FontWeight(650).TextColor(p.Foreground)
		if account {
			ui.Text(c, "按日期查看平台账号与权限操作；账号停用／恢复和 Gitea 绑定可以撤回。").TextColor(p.MutedForeground).Wrap()
		}
		ui.Row(c).Gap(6).Wrap().Children(func() {
			artGInput(c.Key("aud-from"), p, &as.filter.from, "开始日期 YYYY-MM-DD", 30).Width(170)
			artGInput(c.Key("aud-to"), p, &as.filter.through, "结束日期 YYYY-MM-DD", 30).Width(170)
			artGInput(c.Key("aud-actor"), p, &as.filter.actorID, "操作人 ID", 30).Width(150)
			artGInput(c.Key("aud-target"), p, &as.filter.targetID, "对象 ID", 30).Width(150)
			if account && button("aud-anon", map[bool]string{true: "排除匿名", false: "包含匿名"}[as.anonymous], btnGhost, as.loading) {
				as.anonymous = !as.anonymous
			}
			artGInput(c.Key("aud-act-"+projectID), p, &as.filter.action, "操作名", 30).Width(180)
			artGInput(c.Key("aud-res-"+projectID), p, &as.filter.result, "结果(Success/Denied)", 30).Width(160)
			if caps.CanViewSecurity && !account {
				lbl := "☐ 包含安全记录"
				if as.filter.includeSecurity {
					lbl = "☑ 包含安全记录"
				}
				if button("aud-sec-"+projectID, lbl, btnGhost, as.loading) {
					as.filter.includeSecurity = !as.filter.includeSecurity
				}
			}
			if button("aud-apply-"+projectID, "应用筛选", btnPrimary, as.loading || as.exportBusy) {
				if !caps.CanViewSecurity {
					as.filter.includeSecurity = false
				}
				a.applyPanelAudit(as, account)
			}
			if caps.CanExport && button("aud-exp-"+projectID, "导出筛选结果 CSV", btnOutline, as.exportBusy || as.loading) {
				a.collabAuditExport(as)
			}
		})
		if as.exportNote != "" {
			ui.Text(c, as.exportNote).FontSize(12).TextColor(p.MutedForeground).Wrap()
		}
		if as.exportErr != "" {
			ui.Text(c, as.exportErr).FontSize(12).TextColor(p.Destructive).Wrap()
		}
		if as.errText != "" {
			ui.Text(c, as.errText).FontSize(12).TextColor(p.Destructive).Wrap()
		}
		if as.loading {
			ui.Text(c, "正在读取审计记录…").TextColor(p.MutedForeground)
			return
		}
		if as.page == nil {
			return
		}
		ui.Text(c, fmt.Sprintf("共 %d 条匹配记录 · 第 %d 页", as.page.Total, len(as.cursors))).FontSize(12).TextColor(p.MutedForeground)
		for _, e := range as.page.Entries {
			entry := e
			actor := entry.ActorType
			if entry.ActorName != nil && *entry.ActorName != "" {
				actor = *entry.ActorName
			}
			ui.Column(c.Key("aud-e-"+entry.AuditID)).Padding(8).Gap(4).Radius(swCardRadius).Border(1, p.Border).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, fmt.Sprintf("%s · %s · %s · %s", entry.OccurredAt, entry.Action, actor, entry.Result)).FontSize(12).TextColor(p.Foreground).Grow(1).Wrap()
					if button("aud-d-"+entry.AuditID, "详情", btnGhost, as.detailBusy) {
						a.collabAuditLoadDetail(as, entry.AuditID)
					}
				})
				if as.selID == entry.AuditID && as.detailErr != "" {
					ui.Text(c, as.detailErr).TextColor(p.Destructive)
				}
				if as.selID == entry.AuditID && as.detail != nil {
					ui.Text(c, "请求 "+entry.RequestID+" · 事务 "+entry.TransactionID).FontSize(12).TextColor(p.MutedForeground).Wrap()
					if account && entry.Result == "Success" && (entry.Action == "account.availability.set" || entry.Action == "auth.gitea.link") {
						a.panelAuditUndo(c, p, entry, button)
					}
					if as.detail.PermissionChange != nil {
						pc := as.detail.PermissionChange
						ui.Text(c, fmt.Sprintf("权限变更：%s", pc.Kind)).FontSize(12).TextColor(p.MutedForeground)
						if pc.Before != nil {
							ui.Text(c, "变更前："+strings.Join(pc.Before.Values, "、")).TextColor(p.Foreground).Wrap()
						}
						if pc.After != nil {
							ui.Text(c, "变更后："+strings.Join(pc.After.Values, "、")).TextColor(p.Foreground).Wrap()
						}
					}
					for _, de := range as.detail.DerivedEvents {
						ui.Text(c, "派生事件："+de.Type).FontSize(11).TextColor(p.MutedForeground)
					}
				}
			})
		}
		ui.Row(c).Gap(8).Children(func() {
			if button("aud-prev-"+projectID, "上一页", btnOutline, len(as.cursors) <= 1) {
				as.cursors = as.cursors[:len(as.cursors)-1]
				a.collabAuditLoad(as)
			}
			if button("aud-next-"+projectID, "下一页", btnOutline, as.page.NextBefore == nil) {
				next := *as.page.NextBefore
				as.cursors = append(as.cursors, &next)
				a.collabAuditLoad(as)
			}
		})
	})
}

func (f *collabAuditFilterDraft) ActionOrEmpty() *string { return &f.action }

// Helper to avoid unused imports on build.
var _ = slices.Contains[[]string, string]
var _ = time.Now

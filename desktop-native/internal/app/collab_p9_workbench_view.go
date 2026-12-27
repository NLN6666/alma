package app

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) collabWorkbenchPane(c *ui.Context, base *theme.Palette, button func(string, string, btnVariant, bool) bool) {
	cp := a.collabTheme(base)
	p := cp.pal
	n := &a.collab.native
	ws := &n.ws
	if len(ws.history) == 0 {
		a.collabNavStartSession()
	}
	cur := ws.current()
	if cur == nil {
		return
	}
	if ws.restoreY != nil {
		ws.mainScroll.Y = *ws.restoreY
		ws.restoreY = nil
	}

	// Strictly isolated read-only role preview replaces the entire workbench body.
	if ws.preview.client != nil {
		a.collabRolePreviewPane(c, p, button)
		return
	}

	ui.Row(c.Key("collab-wb-body")).Grow(1).FillWidth().MinWidth(0).MinHeight(0).Background(cp.shell).Children(func() {
		// CollabPanel Left Navigation Rail (260px expanded / 76px collapsed)
		sideW := float32(259)
		if ws.sidebarCollapsed {
			sideW = 75
		}
		ui.Column(c.Key("collab-wb-side")).Width(sideW).Shrink(0).FillHeight().Padding(16, 10).Gap(6).
			Background(cp.rail).Children(func() {
			ui.Row(c).FillWidth().Height(34).Justify(ui.End).AlignItems(ui.Center).Children(func() {
				label := "收起侧栏"
				if ws.sidebarCollapsed {
					label = "展开侧栏"
				}
				if mgBtn(c.Key("nav-collapse"), p, btnOpt{V: btnGhost, Icon: icPanelLeft, IconOnly: true, Label: label}).Clicked() {
					ws.sidebarCollapsed = !ws.sidebarCollapsed
				}
			})
			ui.Row(c).Height(60).Shrink(0).FillWidth().Padding(0, 6).Gap(12).AlignItems(ui.Center).Children(func() {
				ui.Row(c).Size(34, 34).Radius(9).Background(cp.brandSoft).Border(1, cp.brandBorder).AlignItems(ui.Center).Justify(ui.Center).Children(func() { ui.Icon(c, cpIcNetwork).Size(18, 18).TextColor(cp.brand) })
				if !ws.sidebarCollapsed {
					ui.Column(c).Grow(1).MinWidth(0).Children(func() {
						ui.Text(c, "协同面板").FontSize(16).FontWeight(650).TextColor(cp.ink)
						ui.Text(c, "项目流程与任务协作").FontSize(12).TextColor(cp.muted)
					})
				}
			})
			// Scrollable navigation sections
			ui.Scroll(c.Key("collab-side-scroll")).Grow(1).FillWidth().MinHeight(0).Children(func() {
				ui.Column(c).FillWidth().Gap(3).Children(func() {
					if !ws.sidebarCollapsed {
						ui.Text(c, "工作区").FontSize(11).FontWeight(620).TextColor(cp.muted).Padding(4, 10, 2, 10)
					}
					if cpSidebarItem(c, cp, "nav-ws", "工作台", "工作台", cpIcHouse, cur.Kind == routeWorkspace || cur.Kind == routeMyTasks || cur.Kind == routeReviews, ws.sidebarCollapsed, 0, "", false) {
						a.collabNavTo(collabNavEntry{Kind: routeWorkspace, Page: 1, Filter: "all"})
					}
					// Projects home + disclosure tree
					canCreate := n.session != nil && n.session.Session.Capabilities.CanCreateProject
					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(2).Children(func() {
						ui.Box(c).Grow(1).MinWidth(0).Children(func() {
							projActive := cur.Kind == routeProjects
							if cpSidebarItem(c, cp, "nav-projects", "我的项目", "我的项目", cpIcFolderOpen, projActive, ws.sidebarCollapsed, 0, "", false) {
								a.collabNavTo(collabNavEntry{Kind: routeProjects, Page: 1, Filter: "active"})
							}
						})
						if !ws.sidebarCollapsed && (len(n.projects) > 0 || canCreate) {
							chev := icChevDown
							tLbl := "收起项目列表"
							if ws.projectsCollapsed {
								chev = icChevR
								tLbl = "展开项目列表"
							}
							tb := ui.ButtonBase(c.Key("nav-proj-tog")).Size(24, 24).Radius(6).
								Justify(ui.Center).AlignItems(ui.Center).Label(tLbl).Tooltip(tLbl).Shrink(0)
							tfg := cp.muted
							if tb.Hovered() {
								tb.Background(cp.hover)
								tfg = cp.ink
							}
							if tb.Clicked() {
								ws.projectsCollapsed = !ws.projectsCollapsed
							}
							tb.Children(func() { ui.Icon(c, chev).Size(14, 14).TextColor(tfg) })
						}
					})
					if !ws.sidebarCollapsed && !ws.projectsCollapsed && (len(n.projects) > 0 || canCreate) {
						ui.Row(c).FillWidth().Padding(0, 0, 2, 16).Gap(8).Children(func() {
							ui.Box(c).Width(1).FillHeight().Background(cp.line).Shrink(0)
							ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
								for _, pr := range n.projects {

									proj := pr
									selected := cur.Kind == routeProject && cur.ProjectID == proj.ProjectID
									archived := proj.ArchivedAt != nil && *proj.ArchivedAt != ""
									if cpProjectTreeItem(c, cp, "sproj-"+proj.ProjectID, proj.Name, selected, archived) {
										a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: proj.ProjectID, Tab: "overview", Filter: "active", DeadlineFilter: "all"})
									}
								}
								if canCreate {
									cb := ui.ButtonBase(c.Key("sproj-create")).Height(28).FillWidth().Padding(0, 8).Gap(6).Radius(7).
										AlignItems(ui.Center).Justify(ui.Start).Label("创建项目")
									cfg := cp.muted
									if cb.Hovered() {
										cb.Background(cp.hover)
										cfg = cp.ink
									}
									if cb.Clicked() {
										ws.createOpen = true
										ws.createErr = ""
										a.collabNavTo(collabNavEntry{Kind: routeProjects, Page: 1, Filter: "active"})
									}
									cb.Children(func() {
										ui.Icon(c, cpIcPlus).Size(14, 14).TextColor(cfg)
										ui.Text(c, "创建项目").FontSize(12).FontWeight(500).TextColor(cfg)
									})
								}
							})
						})
					}

					// Management section (strictly hidden when user lacks capabilities)
					if n.session != nil {
						caps := n.session.Session.Capabilities
						hasAdmin := caps.CanManageWorkflowTemplates || caps.CanManageAccounts || caps.CanManagePlatformRoles || caps.Audit.CanView
						if hasAdmin {
							ui.Box(c).Height(6).Shrink(0)
							cpDivider(c, cp)
							if !ws.sidebarCollapsed {
								ui.Text(c, "管理").FontSize(11).FontWeight(620).TextColor(cp.muted).Padding(8, 10, 2, 10)
							}
							if caps.CanManageWorkflowTemplates {
								if cpSidebarItem(c, cp, "nav-tpl", "流程模板", "流程模板", cpIcLayoutTemplate, cur.Kind == routeTemplates, ws.sidebarCollapsed, 0, "", false) {
									a.collabNavTo(collabNavEntry{Kind: routeTemplates, Page: 1, Filter: "all"})
								}
								if cpSidebarItem(c, cp, "nav-batch", "批次总览", "批次总览", cpIcLayoutGrid, cur.Kind == routeBatches, ws.sidebarCollapsed, 0, "", false) {
									a.collabNavTo(collabNavEntry{Kind: routeBatches, Page: 1, Filter: "all"})
								}
							}
							if caps.CanManageAccounts {
								if cpSidebarItem(c, cp, "nav-accts", "账号管理", "账号管理", cpIcUsers, cur.Kind == routeAccounts, ws.sidebarCollapsed, 0, "", false) {
									a.collabNavTo(collabNavEntry{Kind: routeAccounts, Page: 1, Filter: "all"})
								}
							}
							if caps.CanManageAccounts && cpSidebarItem(c, cp, "nav-account-audit", "审计", "审计", cpIcScrollText, cur.Kind == routeAccountAudit, ws.sidebarCollapsed, 0, "", false) {
								a.collabNavTo(collabNavEntry{Kind: routeAccountAudit})
							}
							if caps.CanManagePlatformRoles {
								if cpSidebarItem(c, cp, "nav-proles", "平台角色", "平台角色", cpIcShield, cur.Kind == routePlatformRoles, ws.sidebarCollapsed, 0, "", false) {
									a.collabNavTo(collabNavEntry{Kind: routePlatformRoles, Page: 1, Filter: "all"})
								}
							}
							if caps.Audit.CanView {
								if cpSidebarItem(c, cp, "nav-gaudit", "全局审计", "全局审计", cpIcClipboardList, cur.Kind == routeGlobalAudit, ws.sidebarCollapsed, 0, "", false) {
									a.collabNavTo(collabNavEntry{Kind: routeGlobalAudit, Page: 1, Filter: "all"})
								}
							}
						}
					}
				})
			})

			// Pinned Account footer section
			cpDivider(c, cp)
			ui.Column(c).Shrink(0).FillWidth().Gap(3).Padding(4, 0, 0, 0).Children(func() {
				if !ws.sidebarCollapsed {
					ui.Text(c, "账户").FontSize(11).FontWeight(620).TextColor(cp.muted).Padding(2, 10, 2, 10)
				}
				if cpSidebarItem(c, cp, "nav-ann", "网站公告", "网站公告", cpIcMegaphone, cur.Kind == routeAnnouncements, ws.sidebarCollapsed, 0, "", ws.siteAnn.Unread != nil) {
					a.collabNavTo(collabNavEntry{Kind: routeAnnouncements, Page: 1, Filter: "all"})
				}
				notifA11y := "通知中心"
				notifBadge := 0
				if ws.notifLoaded && ws.notifPage.Unread > 0 {
					notifBadge = ws.notifPage.Unread
					notifA11y = fmt.Sprintf("通知中心 (%d)", ws.notifPage.Unread)
				}
				if cpSidebarItem(c, cp, "nav-notifs", "通知", notifA11y, cpIcBell, cur.Kind == routeNotifications, ws.sidebarCollapsed, notifBadge, "danger", false) {
					a.collabNavTo(collabNavEntry{Kind: routeNotifications, Page: 1, Filter: "all"})
				}
				if cpSidebarItem(c, cp, "nav-acct", "账号设置", "账号与连接", cpIcCircleUser, cur.Kind == routeAccount, ws.sidebarCollapsed, 0, "", false) {
					a.collabNavTo(collabNavEntry{Kind: routeAccount, Page: 1, Filter: "all"})
				}
				if cpSidebarItem(c, cp, "nav-logout", "退出登录", "退出登录", cpIcLogOut, false, ws.sidebarCollapsed, 0, "", false) {
					a.collabNativeLogout()
				}
			})
		})

		// Crisp vertical rail border
		ui.Box(c).Width(1).FillHeight().Background(cp.line).Shrink(0)

		// Main Content Area (.panel-main)
		ui.Column(c.Key("collab-panel-main")).Grow(1).MinWidth(0).FillHeight().MinHeight(0).Background(cp.shell).Children(func() {
			if n.session == nil {
				return
			}
			// Site announcement banner sits inside .panel-main, matching App.tsx
			if ws.siteAnn.Unread != nil {
				for _, item := range ws.siteAnn.Items {
					if item.ID == *ws.siteAnn.Unread {
						_, px, _ := cpPageSheetMetrics(cp)
						ui.Row(c.Key("site-ann-wrap")).Shrink(0).FillWidth().Justify(ui.Center).Children(func() {
							ui.Column(c).FillWidth().MaxWidth(1440).Padding(14, px, 0, px).Children(func() {
								cpBanner(c, cp, "site-ann-banner", "announcement", "网站公告："+item.Title, "", func() {
									if button("site-ann-banner-open", "查看全部公告", btnGhost, false) {
										a.collabNavTo(collabNavEntry{Kind: routeAnnouncements, Page: 1, Filter: "all"})
									}
									if button("site-ann-banner-ack", "知道了", btnOutline, false) {
										a.collabAckSiteAnnouncement(item.ID)
									}
								})
							})
						})
						break
					}
				}
			}

			ui.Scroll(c.Key(fmt.Sprintf("collab-main-%d", ws.navIdx))).TrackScroll(&ws.mainScroll).Grow(1).MinWidth(0).FillHeight().MinHeight(0).Children(func() {
				switch cur.Kind {
				case routeWorkspace:
					cpPageSheet(c, cp, 1440, func() {
						a.collabViewWorkspaceSummary(c, p, button)
					})
				case routeMyTasks:
					cpPageSheet(c, cp, 1440, func() {
						a.collabViewWorkspaceList(c, p, cur, "tasks", button)
					})
				case routeReviews:
					cpPageSheet(c, cp, 1440, func() {
						a.collabViewWorkspaceList(c, p, cur, "reviews", button)
					})
				case routeProjects:
					cpPageSheet(c, cp, 1440, func() {
						a.collabViewProjects(c, p, cur, button)
					})
				case routeNotifications:
					cpPageSheet(c, cp, 1440, func() {
						a.collabViewNotifications(c, p, cur, button)
					})
				case routeAnnouncements:
					cpPageSheet(c, cp, 1440, func() {
						a.collabViewSiteAnnouncements(c, p, button)
					})
				case routeAccount:
					cpPageSheet(c, cp, 1440, func() {
						cpPageHeader(c, cp, "账号设置", "管理当前工作空间的外观偏好、协作身份、第三方登录绑定与 Agent 访问令牌。", nil)
						a.collabAppearanceCard(c, cp)
						a.collabNativeAccountCard(c, cp, button)
						if n.switching {
							a.collabNativeLoginView(c, cp, button, true)
						}
						a.collabNativeCodeIdentityCard(c, cp, button)
						a.collabAgentTokensCard(c, p, button)
					})
				case routeTemplates:
					cpPageSheet(c, cp, 1440, func() {
						a.collabViewTemplates(c, p, button)
					})
				case routeBatches:
					cpPageSheet(c, cp, 1440, func() {
						a.collabViewBatches(c, p, button)
					})
				case routeAccounts:
					cpPageSheet(c, cp, 1440, func() {
						a.collabViewAccounts(c, p, button)
					})
				case routePlatformRoles:
					cpPageSheet(c, cp, 1440, func() {
						a.collabViewPlatformRoles(c, p, button)
					})
				case routeAccountAudit:
					if n.session.Session.Capabilities.CanManageAccounts {
						cpPageSheet(c, cp, 1440, func() {
							a.collabAuditPane(c, p, "", collab.AuditCapabilities{CanView: true, CanViewSecurity: true}, button)
						})
					}
				case routeGlobalAudit:
					cpPageSheet(c, cp, 1440, func() {
						if n.session != nil {
							a.collabAuditPane(c, p, "", n.session.Session.Capabilities.Audit, button)
						}
					})
				case routeProject:
					cpPageSheet(c, cp, 1440, func() {
						a.collabProjectPane(c, p, cur, button)
					})
				}
			})
		})
	})
}

func (a *App) collabViewWorkspaceSummary(c *ui.Context, p *theme.Palette, button func(string, string, btnVariant, bool) bool) {
	cp := a.collabTheme(p)
	n := &a.collab.native
	ws := &n.ws
	now := time.Now()
	greeting := "晚上好"
	switch h := now.Hour(); {
	case h < 5:
		greeting = "夜深了"
	case h < 11:
		greeting = "早上好"
	case h < 13:
		greeting = "中午好"
	case h < 18:
		greeting = "下午好"
	}
	ui.Row(c.Key("workspace-banner")).FillWidth().Padding(24, 26).Gap(16).Wrap().Radius(14).Border(1, cp.line).Background(cp.surface).AlignItems(ui.Center).Children(func() {
		ui.Column(c).Grow(1).MinWidth(220).Gap(6).Children(func() {
			ui.Text(c, fmt.Sprintf("个人工作台 · %d月%d日 星期%c", now.Month(), now.Day(), []rune("日一二三四五六")[now.Weekday()])).FontSize(13).TextColor(cp.muted)
			ui.Text(c, greeting).FontSize(26).FontWeight(650).TextColor(cp.ink)
			summary := "汇总你有权访问的活动项目、待办任务与审核事项。"
			if ws.summaryLoaded {
				summary = fmt.Sprintf("今天有 %d 个活动项目，%d 项待办", ws.summary.ActiveProjects, ws.summary.MyTasks)
				if ws.summary.CanReview {
					summary += fmt.Sprintf("，%d 项待审核", ws.summary.ReviewItems)
				}
				summary += "。"
			}
			ui.Text(c, summary).FontSize(14).TextColor(cp.muted).Wrap()
		})
		ui.Box(c).Grow(1).Height(100).MinWidth(120).MaxWidth(400).Draw(func(p *ui.Painter, r ui.Rect) {
			points := [][2]float32{{.08, .5}, {.36, .2}, {.36, .8}, {.63, .5}, {.92, .28}, {.92, .72}}
			for i := range points {
				points[i][0] = r.X + points[i][0]*r.W
				points[i][1] = r.Y + points[i][1]*r.H
			}
			for _, e := range [][2]int{{0, 1}, {0, 2}, {1, 3}, {2, 3}, {3, 4}, {3, 5}} {
				v, w := points[e[0]], points[e[1]]
				p.Line(v[0], v[1], w[0], w[1], 1.5, cp.lineStrong)
			}
			for _, v := range points {
				p.FillCircle(v[0], v[1], 7, cp.brandSoft)
				p.FillCircle(v[0], v[1], 3, cp.brand)
			}
		})
		if button("ws-projects", "我的项目", btnOutline, false) {
			a.collabNavTo(collabNavEntry{Kind: routeProjects})
		}
	})
	if ws.summaryErr != "" {
		cpBanner(c, cp, "ws-sum-err", "danger", "", "读取工作台失败："+ws.summaryErr, nil)
	}
	// KPI Metric Cards Row
	ui.Row(c.Key("ws-metrics")).FillWidth().Gap(14).Wrap().Children(func() {
		if cpMetricCard(c, cp, "m-proj", "活动项目", "brand", "暂无", ws.summary.ActiveProjects, cpIcFolderKanban) {
			a.collabNavTo(collabNavEntry{Kind: routeProjects, Page: 1, Filter: "active"})
		}
		if cpMetricCard(c, cp, "m-tasks", "我的待办", "inprogress", "已清空", ws.summary.MyTasks, cpIcListTodo) {
			a.collabNavTo(collabNavEntry{Kind: routeMyTasks, Page: 1, Filter: "all"})
		}
		if ws.summary.CanReview {
			if cpMetricCard(c, cp, "m-rev", "审核队列", "inreview", "无待审", ws.summary.ReviewItems, cpIcClipboardCheck) {
				a.collabNavTo(collabNavEntry{Kind: routeReviews, Page: 1, Filter: "all"})
			}
		}
	})

	// Two-column overview panels
	ui.Row(c.Key("ws-overview-grid")).FillWidth().Gap(16).AlignItems(ui.Start).Wrap().Children(func() {
		// Active projects preview
		ui.Column(c.Key("ws-projs")).Grow(1).MinWidth(320).Padding(cp.cardPad()).Gap(10).
			Radius(12).Background(cp.surface).Border(1, cp.line).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Text(c, "活动项目").FontSize(15).FontWeight(640).TextColor(cp.ink).Grow(1)
				if button("ws-all-proj", "全部项目", btnGhost, false) {
					a.collabNavTo(collabNavEntry{Kind: routeProjects, Page: 1, Filter: "active"})
				}
			})
			cpDivider(c, cp)
			count := 0
			for _, proj := range n.projects {
				if proj.ArchivedAt != nil {
					continue
				}
				count++
				if count > 6 {
					break
				}
				pid, pname := proj.ProjectID, proj.Name
				todo := 0
				for _, it := range ws.wsPage.Items {
					if it.ProjectID == pid {
						todo++
					}
				}
				if cpActionRowButton(c, cp, "ws-p-"+pid, pname, func() {
					ui.Row(c).Size(32, 32).Radius(8).Background(cp.brandSoft).Border(1, cp.brandBorder).
						Justify(ui.Center).AlignItems(ui.Center).Shrink(0).Children(func() {
						ui.Icon(c, cpIcFolderKanban).Size(15, 15).TextColor(cp.brand)
					})
					ui.Text(c, pname).FontSize(13.5).FontWeight(580).TextColor(cp.ink).Grow(1).MaxLines(1)
					if todo > 0 {
						cpTagPill(c, cp, "inprogress", fmt.Sprintf("%d 项待办", todo))
					}
					ui.Icon(c, cpIcArrowUpRight).Size(14, 14).TextColor(cp.muted).Shrink(0)
				}) {
					a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: pid, Tab: "overview", Filter: "active", DeadlineFilter: "all"})
				}
			}
			if count == 0 {
				cpEmptyState(c, cp, cpIcFolderKanban, "还没有活动项目", "创建或加入课程项目后将显示在此处。", nil)
			}
		})

		// Top pending tasks preview
		ui.Column(c.Key("ws-todos")).Grow(1).MinWidth(320).Padding(cp.cardPad()).Gap(10).
			Radius(12).Background(cp.surface).Border(1, cp.line).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Text(c, "我的待办").FontSize(15).FontWeight(640).TextColor(cp.ink).Grow(1)
				if button("ws-all-todos", "查看全部", btnGhost, false) {
					a.collabNavTo(collabNavEntry{Kind: routeMyTasks, Page: 1, Filter: "all"})
				}
			})
			cpDivider(c, cp)
			if len(ws.wsPage.Items) == 0 {
				cpEmptyState(c, cp, cpIcInbox, "没有待处理的个人任务", "可以去项目里看看最新进展。", nil)
				return
			}
			for idx, item := range ws.wsPage.Items {
				if idx >= 6 {
					break
				}
				it := item
				if cpActionRowButton(c, cp, "ws-t-"+it.ProjectID+"-"+it.NodeID, it.Title, func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(c, it.Title).FontSize(13.5).FontWeight(580).TextColor(cp.ink).MaxLines(1)
						ui.Text(c, it.ProjectName).FontSize(12).TextColor(cp.muted).MaxLines(1)
					})
					cpStatusPill(c, cp, it.State, collabWSStateLabel(it))
				}) {
					a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: it.ProjectID, Tab: "tasks", TaskID: it.NodeID, Filter: "active", DeadlineFilter: "all"})
				}
			}
		})
	})
}

func (a *App) collabViewWorkspaceList(c *ui.Context, p *theme.Palette, cur *collabNavEntry, kind string, button func(string, string, btnVariant, bool) bool) {
	cp := a.collabTheme(p)
	ws := &a.collab.native.ws
	heading := "我的待办"
	subtitle := "显示指派给你且尚未提交审核的活动任务。"
	empty := "没有待处理的个人任务。"
	if kind == "reviews" {
		heading = "审核队列"
		subtitle = "显示当前可处理的提交审核与待重新验证任务。"
		empty = "没有待处理的审核或重验。"
	}
	cpPageHeader(c, cp, heading, subtitle, func() {
		if button("ws-home", "个人工作台", btnGhost, false) {
			a.collabNavTo(collabNavEntry{Kind: routeWorkspace})
		}
		if button("ws-project-list", "我的项目", btnGhost, false) {
			a.collabNavTo(collabNavEntry{Kind: routeProjects})
		}
		artGInput(c.Key("ws-search-"+kind), p, &cur.Search, "搜索任务或项目…", 34).Width(260)
	})
	if ws.wsErr != "" {
		cpBanner(c, cp, "ws-list-err", "danger", "", ws.wsErr, nil)
	}
	if !ws.wsLoaded {
		cpCard(c, cp, "ws-list-loading", 24, func() {
			ui.Text(c, "正在读取列表…").FontSize(13).TextColor(cp.muted)
		})
		return
	}
	q := strings.ToLower(strings.TrimSpace(cur.Search))
	var rows []collab.WorkspaceItem
	for _, it := range ws.wsPage.Items {
		if q != "" && !strings.Contains(strings.ToLower(it.Title+" "+it.ProjectName), q) {
			continue
		}
		rows = append(rows, it)
	}
	cpCard(c, cp, "ws-list-card", 8, func() {
		if len(rows) == 0 {
			cpEmptyState(c, cp, cpIcInbox, empty, "", nil)
			return
		}
		for i, item := range rows {
			if i > 0 {
				cpDivider(c, cp)
			}
			it := item
			ui.Row(c.Key("wsi-"+it.ProjectID+"-"+it.NodeID)).FillWidth().Padding(cp.rowPadY(), 12).Gap(12).AlignItems(ui.Center).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, it.Title).FontSize(13.5).FontWeight(580).TextColor(cp.ink).MaxLines(1)
					ui.Text(c, it.ProjectName).FontSize(12).TextColor(cp.muted).MaxLines(1)
				})
				if it.Pull != nil && (it.Pull.State != nil || it.Pull.CI != nil) {
					ps, ciKey := "", "locked"
					if it.Pull.State != nil {
						ps = "PR " + *it.Pull.State
					}
					if it.Pull.CI != nil {
						ps += " · CI: " + *it.Pull.CI
						ciKey = *it.Pull.CI
					}
					cpTagPill(c, cp, ciKey, strings.TrimSpace(ps))
				}
				cpStatusPill(c, cp, it.State, collabWSStateLabel(it))
				if button("open-"+it.NodeID, "打开任务", btnOutline, false) {
					a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: it.ProjectID, Tab: "tasks", TaskID: it.NodeID, Filter: "active", DeadlineFilter: "all"})
				}
			})
		}
	})
	if cur.Page > 1 || ws.wsPage.HasMore {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Justify(ui.End).Children(func() {
			if button("ws-prev", "上一页", btnOutline, cur.Page <= 1) {
				cur.Page--
				a.collabLoadWorkspacePage(kind, cur.Page)
			}
			ui.Text(c, fmt.Sprintf("第 %d 页", cur.Page)).FontSize(12.5).TextColor(cp.muted)
			if button("ws-next", "下一页", btnOutline, !ws.wsPage.HasMore) {
				cur.Page++
				a.collabLoadWorkspacePage(kind, cur.Page)
			}
		})
	}
}

func (a *App) collabViewProjects(c *ui.Context, p *theme.Palette, cur *collabNavEntry, button func(string, string, btnVariant, bool) bool) {
	cp := a.collabTheme(p)
	n := &a.collab.native
	ws := &n.ws
	canCreate := n.session != nil && n.session.Session.Capabilities.CanCreateProject
	cpPageHeader(c, cp, "我的项目", "仅显示当前账户有访问权限的项目。", nil)

	// Toolbar matching ProjectList.tsx
	ui.Row(c.Key("proj-toolbar")).FillWidth().AlignItems(ui.Center).Gap(12).Wrap().Children(func() {
		filter := cur.Filter
		if filter != "archived" {
			filter = "active"
		}
		cpSegTabs(c, cp, "proj-filter", []cpSegItem{
			{id: "active", label: "活动项目"},
			{id: "archived", label: "已归档项目"},
		}, filter, func(next string) {
			cur.Filter = next
		})
		if canCreate {
			ui.Box(c).Width(1).Height(20).Background(cp.line).Shrink(0)
			if mgBtn(c.Key("proj-create-toggle"), p, btnOpt{V: btnPrimary, Label: "创建项目", Icon: cpIcPlus, Sm: true, Disabled: ws.createBusy}).Clicked() {
				ws.createOpen = !ws.createOpen
				ws.createErr = ""
			}
		}
		ui.Box(c).Grow(1)
		artGInput(c.Key("proj-search"), p, &cur.Search, "搜索项目名称…", 34).Width(280)
	})

	if ws.createOpen && canCreate {
		cpCard(c, cp, "proj-create-card", 20, func() {
			ui.Text(c, "创建项目").FontSize(16).FontWeight(640).TextColor(cp.ink)
			ui.Column(c).Gap(6).FillWidth().Children(func() {
				ui.Text(c, "项目名称").FontSize(12.5).FontWeight(550).TextColor(cp.ink)
				artGInput(c.Key("proj-create-name"), p, &ws.createName, "例如：软件工程实践", 36).FillWidth()
			})
			ui.Column(c).Gap(6).FillWidth().Children(func() {
				ui.Text(c, "项目说明（可选）").FontSize(12.5).FontWeight(550).TextColor(cp.ink)
				g3Textarea(c.Key("proj-create-desc"), p, &ws.createDesc, "介绍项目的目标、分工和约定，创建后可在项目概览中修改", 3).FillWidth()
			})
			if ws.createErr != "" {
				cpBanner(c, cp, "proj-create-err", "danger", "", ws.createErr, nil)
			}
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if button("proj-create-cancel", "取消", btnOutline, ws.createBusy) {
					ws.createOpen = false
					if !ws.createUnknown {
						ws.createName = ""
						ws.createDesc = ""
						ws.createKey = ""
						ws.createErr = ""
					}
				}
				if ws.createUnknown {
					if button("proj-create-retry", "使用原请求重试", btnPrimary, ws.createBusy) {
						a.collabExecCreateProject(true)
					}
				} else {
					if button("proj-create-ok", "确认创建", btnPrimary, ws.createBusy) {
						a.collabExecCreateProject(false)
					}
				}
			})
		})
	}

	q := strings.ToLower(strings.TrimSpace(cur.Search))
	wantArchived := cur.Filter == "archived"
	var visible []collab.ProjectSummary
	for _, proj := range n.projects {
		isArchived := proj.ArchivedAt != nil && *proj.ArchivedAt != ""
		if isArchived != wantArchived {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(proj.Name), q) {
			continue
		}
		visible = append(visible, proj)
	}
	if len(visible) == 0 {
		cpCard(c, cp, "proj-empty", 16, func() {
			title, desc := "暂无活动项目", "加入课程项目后，这里会自动展示你的项目。"
			if q != "" {
				title, desc = "没有匹配的项目", "尝试更换关键词或切换归档筛选。"
			} else if wantArchived {
				title, desc = "暂无已归档项目", "归档后的项目会保留历史并在此展示。"
			} else if canCreate {
				desc = "点击上方“创建项目”即可新建协作空间。"
			}
			cpEmptyState(c, cp, cpIcFolderKanban, title, desc, nil)
		})
		return
	}
	// Two-column responsive card grid
	for i := 0; i < len(visible); i += 2 {
		ui.Row(c.Key(fmt.Sprintf("pgrow-%d", i))).FillWidth().Gap(14).Children(func() {
			for j := 0; j < 2; j++ {
				if i+j >= len(visible) {
					ui.Box(c).Grow(1).MinWidth(260)
					continue
				}
				pr := visible[i+j]
				isArchived := pr.ArchivedAt != nil && *pr.ArchivedAt != ""
				progress, loaded := n.progress[pr.ProjectID]
				cpProjectCard(c, cp, "pl-"+pr.ProjectID, pr.Name, isArchived, progress.EffectiveDone, progress.ActiveTasks, loaded, func() {
					a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: pr.ProjectID, Tab: "overview", Filter: "active", DeadlineFilter: "all"})
				})
			}
		})
	}
}

func (a *App) collabViewNotifications(c *ui.Context, p *theme.Palette, cur *collabNavEntry, button func(string, string, btnVariant, bool) bool) {
	cp := a.collabTheme(p)
	ws := &a.collab.native.ws
	cpPageHeader(c, cp, "通知中心", "集中查看任务指派、审核结果、截止提醒与项目公告。", func() {
		if ws.notifLoaded {
			cpStatusPill(c, cp, map[bool]string{true: "danger", false: "locked"}[ws.notifPage.Unread > 0], fmt.Sprintf("%d 条未读", ws.notifPage.Unread))
		}
	})
	if ws.notifOffline {
		cpBanner(c, cp, "notif-off", "warn", "", "通知连接中断，正在重连…", nil)
	}
	if ws.notifErr != "" {
		cpBanner(c, cp, "notif-err", "danger", "", ws.notifErr, nil)
	}
	if ws.cmdErr != "" {
		cpBanner(c, cp, "notif-cmd-err", "danger", "", ws.cmdErr, nil)
	}
	ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Wrap().Children(func() {
		filter := cur.Filter
		if filter != "unread" {
			filter = "all"
		}
		cpSegTabs(c, cp, "notif-filter", []cpSegItem{
			{id: "all", label: "全部"},
			{id: "unread", label: "仅未读"},
		}, filter, func(next string) {
			cur.Filter = next
		})
		ui.Box(c).Grow(1)
		artGInput(c.Key("notif-search"), p, &cur.Search, "搜索通知标题或项目…", 34).Width(280)
	})
	if !ws.notifLoaded {
		cpCard(c, cp, "notif-loading", 24, func() {
			ui.Text(c, "正在读取通知…").FontSize(13).TextColor(cp.muted)
		})
		return
	}
	q := strings.ToLower(strings.TrimSpace(cur.Search))
	onlyUnread := cur.Filter == "unread"
	var rows []collab.NotificationItem
	for _, it := range ws.notifPage.Items {
		if onlyUnread && it.Read {
			continue
		}
		label := collabNotifLabel(it) + "：" + it.Title
		if q != "" && !strings.Contains(strings.ToLower(label+" "+it.ProjectName), q) {
			continue
		}
		rows = append(rows, it)
	}
	cpCard(c, cp, "notif-list-card", 8, func() {
		if len(rows) == 0 {
			cpEmptyState(c, cp, cpIcBell, "此筛选下没有可查看的通知", "", nil)
			return
		}
		for i, it := range rows {
			if i > 0 {
				cpDivider(c, cp)
			}
			item := it
			label := collabNotifLabel(item) + "：" + item.Title
			ui.Row(c.Key("nt-"+item.ID)).FillWidth().Padding(12, 14).Gap(12).AlignItems(ui.Center).Children(func() {
				dotCol := ui.Transparent
				if !item.Read {
					dotCol = cp.brand
				}
				ui.Box(c).Size(7, 7).Radius(999).Background(dotCol).Shrink(0)
				ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
					fw := 500
					fg := cp.muted
					if !item.Read {
						fw = 600
						fg = cp.ink
					}
					ui.Text(c, label).FontSize(13.5).FontWeight(fw).TextColor(fg).MaxLines(1)
					ui.Text(c, item.ProjectName+" · "+item.CreatedAt).FontSize(12).TextColor(cp.muted)
				})
				if button("nt-open-"+item.ID, "查看对象", btnOutline, false) {
					if item.NodeID == nil || *item.NodeID == "" {
						a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: item.ProjectID, Tab: "overview", Filter: "active", DeadlineFilter: "all"})
					} else {
						a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: item.ProjectID, Tab: "tasks", TaskID: *item.NodeID, Filter: "active", DeadlineFilter: "all"})
					}
				}
				if item.Read {
					ui.Text(c, "已读").FontSize(12).TextColor(cp.muted)
				} else if button("nt-read-"+item.ID, "标为已读", btnGhost, ws.cmdBusy) {
					a.collabMarkNotificationRead(item.ProjectID, item.ID, cur.Page)
				}
			})
		}
	})
	if cur.Page > 1 || ws.notifPage.HasMore {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Justify(ui.End).Children(func() {
			if button("nt-prev", "上一页", btnOutline, cur.Page <= 1) {
				cur.Page--
				a.collabLoadNotifications(cur.Page)
			}
			ui.Text(c, fmt.Sprintf("第 %d 页", cur.Page)).FontSize(12.5).TextColor(cp.muted)
			if button("nt-next", "下一页", btnOutline, !ws.notifPage.HasMore) {
				cur.Page++
				a.collabLoadNotifications(cur.Page)
			}
		})
	}
}

func (a *App) collabViewSiteAnnouncements(c *ui.Context, p *theme.Palette, button func(string, string, btnVariant, bool) bool) {
	cp := a.collabTheme(p)
	ws := &a.collab.native.ws
	cpPageHeader(c, cp, "网站公告", "查看平台运维与课程管理团队发布的全局通知。", nil)
	if ws.siteAnnErr != "" {
		cpBanner(c, cp, "sann-err", "danger", "", ws.siteAnnErr, nil)
	}
	if ws.siteAnn.CanPublish {
		cpCard(c, cp, "sann-form", cp.cardPad(), func() {
			ui.Text(c, "发布公告").FontSize(15).FontWeight(640).TextColor(cp.ink)
			artGInput(c.Key("sann-title"), p, &ws.siteAnnTitle, "公告标题", 36).FillWidth()
			g3Textarea(c.Key("sann-body"), p, &ws.siteAnnBody, "公告内容（纯文本）", 4).FillWidth()
			ui.Row(c).Justify(ui.End).Children(func() {
				if button("sann-publish", "发布公告", btnPrimary, ws.siteAnnBusy) {
					a.collabPublishSiteAnnouncement()
				}
			})
		})
	}
	if !ws.siteAnnLoaded {
		cpCard(c, cp, "sann-loading", 24, func() {
			ui.Text(c, "正在读取公告…").FontSize(13).TextColor(cp.muted)
		})
		return
	}
	if len(ws.siteAnn.Items) == 0 {
		cpCard(c, cp, "sann-empty", 16, func() {
			cpEmptyState(c, cp, cpIcMegaphone, "还没有公告", "", nil)
		})
		return
	}
	for _, it := range ws.siteAnn.Items {
		item := it
		author := "运维"
		if item.AuthorName != nil && *item.AuthorName != "" {
			author = *item.AuthorName
		}
		cpCard(c, cp, "sa-"+item.ID, cp.cardPad(), func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Icon(c, cpIcMegaphone).Size(15, 15).TextColor(cp.brand)
				ui.Text(c, item.Title).FontSize(15).FontWeight(640).TextColor(cp.ink).Grow(1)
				if ws.siteAnn.Unread != nil && *ws.siteAnn.Unread == item.ID {
					cpTagPill(c, cp, "brand", "未读")
					if button("sa-ack-"+item.ID, "知道了", btnOutline, false) {
						a.collabAckSiteAnnouncement(item.ID)
					}
				}
				if ws.siteAnn.CanPublish {
					if ws.siteAnnWithdrawID == item.ID {
						if button("sa-wd-ok-"+item.ID, "确认撤回", btnDestructive, ws.siteAnnBusy) {
							a.collabWithdrawSiteAnnouncement(item.ID)
						}
						if button("sa-wd-cancel-"+item.ID, "取消", btnGhost, false) {
							ws.siteAnnWithdrawID = ""
						}
					} else if button("sa-wd-"+item.ID, "撤回", btnDanger, ws.siteAnnBusy) {
						ws.siteAnnWithdrawID = item.ID
					}
				}
			})
			ui.Text(c, author+" · "+item.CreatedAt).FontSize(12).TextColor(cp.muted)
			ui.Text(c, item.Body).FontSize(13.5).TextColor(cp.ink).Wrap()
		})
	}
}

func collabWSStateLabel(it collab.WorkspaceItem) string {
	switch it.State {
	case "Done":
		return "待重新验证"
	case "InReview":
		if it.AwaitingUpstream {
			return "待审核 · 暂不可通过"
		}
		return "待审核"
	case "Ready":
		return "待开始"
	case "Locked":
		return "未解锁"
	default:
		return "进行中"
	}
}

func collabNotifLabel(it collab.NotificationItem) string {
	approved := it.Approved != nil && *it.Approved
	switch it.Kind {
	case "task.assigned":
		return "任务已指派给你"
	case "task.ready":
		return "任务已解锁"
	case "task.reviewed":
		if approved {
			return "审核通过"
		}
		return "审核驳回"
	case "task.upstream.restored":
		return "上游条件已恢复"
	case "task.revalidation.result":
		if approved {
			return "重新验证通过"
		}
		return "重新验证拒绝"
	case "task.due.reminder":
		return "任务即将到期"
	case "task.due.overdue":
		return "任务已逾期"
	case "task.mentioned":
		return "有人在任务中提到了你"
	case "task.nudged":
		return "有人催你推进这个任务"
	case "task.signoff.requested":
		return "你被设为这个任务的会签人"
	case "task.rule.ready":
		return "自动提醒：任务可以开始了"
	case "task.rule.submitted":
		return "自动提醒：任务已提交待审核"
	case "task.rule.approved":
		return "自动提醒：任务审核通过"
	case "task.rule.rejected":
		return "自动提醒：任务被退回修改"
	case "project.announcement":
		return "项目公告"
	case "project.announcement.mentioned":
		return "项目公告里提到了你"
	case "project.description.mentioned":
		return "项目说明里提到了你"
	default:
		return "任务动态"
	}
}

package app

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func collabSyncPhaseText(ph collab.SyncPhase) string {
	switch ph {
	case collab.SyncIdle:
		return "等待连接"
	case collab.SyncLoading:
		return "正在验证项目访问…"
	case collab.SyncLive:
		return "实时同步"
	case collab.SyncReconnecting:
		return "连接中断，正在重连…"
	case collab.SyncResync:
		return "正在重新读取授权视图…"
	case collab.SyncRevoked:
		return "此项目不可访问。"
	case collab.SyncSessionExpired:
		return "会话已失效。"
	default:
		return string(ph)
	}
}

func (a *App) collabProjectPane(c *ui.Context, p *theme.Palette, cur *collabNavEntry, button func(string, string, btnVariant, bool) bool) {
	cp := a.collabTheme(p)
	ws := &a.collab.native.ws
	ui.Row(c.Key("proj-back-row")).Shrink(0).Children(func() {
		if mgBtn(c.Key("proj-back-list"), p, btnOpt{V: btnGhost, Label: "我的项目", Icon: cpIcArrowLeft, Sm: true}).Clicked() {
			a.collabNavTo(collabNavEntry{Kind: routeProjects, Page: 1, Filter: "active"})
		}
	})
	st := ws.syncState
	proj := st.Projection
	if proj == nil {
		cpCard(c, cp, "proj-guard", 20, func() {
			ui.Text(c, collabSyncPhaseText(st.Phase)).FontSize(15).FontWeight(620).TextColor(cp.ink)
			if st.Phase != collab.SyncRevoked && st.Phase != collab.SyncSessionExpired && st.Phase != collab.SyncLoading {
				ui.Text(c, "当前视图已隐藏，恢复授权后才能操作。").FontSize(13).TextColor(cp.muted)
			}
		})
		return
	}

	syncTone := "locked"
	switch st.Phase {
	case collab.SyncLive:
		syncTone = "done"
	case collab.SyncReconnecting, collab.SyncResync, collab.SyncLoading:
		syncTone = "inreview"
	case collab.SyncRevoked, collab.SyncSessionExpired:
		syncTone = "danger"
	}

	var node *collab.ProjectTaskView
	if cur.TaskID != "" && cur.Tab != "settings" && ws.canvas.editor == nil {
		for j := range proj.Nodes {
			if proj.Nodes[j].ID == cur.TaskID {
				node = &proj.Nodes[j]
				break
			}
		}
		if node == nil {
			cpBanner(c, cp, "tk-missing", "danger", "", "任务不存在或没有访问权限。", nil)
			cur.TaskID = ""
		}
	}
	taskID, taskVersion := "", ""
	if node != nil {
		taskID, taskVersion = node.ID, strconv.FormatInt(int64(node.Version), 10)
	}
	ui.Row(c.Key("proj-head")).Shrink(0).FillWidth().AlignItems(ui.Center).Gap(12).Wrap().Children(func() {
		ui.Column(c).Grow(1).MinWidth(220).Gap(6).Children(func() {
			ui.Row(c).Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
				ui.Text(c, proj.Name).FontSize(26).FontWeight(660).TextColor(cp.ink)
				if proj.ArchivedAt != nil {
					cpTagPill(c, cp, "locked", "已归档 · 只读")
				}
			})
			ui.Row(c).Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
				cpProgressBar(c, cp, proj.Progress.EffectiveDone, proj.Progress.ActiveTasks, 112)
				edgeCount, mode := len(proj.EffectiveEdges), "当前生效依赖"
				if proj.ConfiguredEdges != nil && !ws.canvasShowEffective {
					edgeCount, mode = len(proj.ConfiguredEdges), "最新配置依赖"
				}
				ui.Text(c, fmt.Sprintf("可见进度：%d / %d 有效完成 · %d 条%s", proj.Progress.EffectiveDone, proj.Progress.ActiveTasks, edgeCount, mode)).FontSize(13.5).TextColor(cp.muted)
			})
		})
		ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
			cpStatusPill(c, cp, syncTone, fmt.Sprintf("%s · #%d", collabSyncPhaseText(st.Phase), proj.Seq))
			if !webBuild && collabGitHubHostsText() != "" && mgBtn(c.Key("proj-open-gh"), p, btnOpt{V: btnOutline, Label: "GitHub 只读 PR", Icon: cpIcGitPullRequest, Sm: true, Disabled: st.Phase != collab.SyncLive}).Clicked() {
				a.collabOpenNativeGitHub(proj.ProjectID, taskID, taskVersion, "", "", "")
			}
			if node == nil && ws.preview.client == nil && mgBtn(c.Key("proj-link-ws"), p, btnOpt{V: btnOutline, Label: "管理本地工作区", Icon: cpIcFolder, Sm: true, Disabled: st.Phase != collab.SyncLive}).Clicked() {
				a.collabOpenLocalWorkspaceLink(proj.ProjectID, "")
			}
		})
	})
	if ws.attachNotice != "" {
		cpBanner(c, cp, "proj-attach-notice", "info", "", ws.attachNotice, nil)
	}

	// Connected segmented tab bar sharing the single ProjectSync subscription.
	tabs := []cpSegItem{
		{id: "overview", label: "项目概览"},
		{id: "canvas", label: "流程画布", icon: cpIcNetwork},
		{id: "timeline", label: "时间轴", icon: cpIcCalendarRange},
		{id: "tasks", label: "任务列表", icon: cpIcList},
		{id: "knowledge", label: "知识库", icon: cpIcLibrary},
		{id: "contributions", label: "贡献统计", icon: cpIcUsers},
		{id: "settings", label: "项目设置", icon: icSettings},
	}
	if proj.Capabilities.Audit.CanView {
		tabs = append(tabs, cpSegItem{id: "audit", label: "项目审计", icon: cpIcScrollText})
	}
	ww, wh := c.Size()
	rail := float32(260)
	if ws.sidebarCollapsed {
		rail = 76
	}
	_, px, _ := cpPageSheetMetrics(cp)
	narrow := min(1440, ww-rail)-2*px <= 920
	ui.Row(c.Key("proj-tabs")).Shrink(0).FillWidth().Padding(8, 12).Gap(8).AlignItems(ui.Center).Wrap().Radius(12).Background(cp.surface).Border(1, cp.line).Children(func() {
		navigation := func() {
			cpSegTabs(c, cp, "ptab", tabs, cur.Tab, func(nextTab string) {
				if cur.Tab != nextTab && (ws.canvas.editor == nil || nextTab == "canvas" || nextTab == "tasks") {
					next := *cur
					next.Tab = nextTab
					next.ScrollY = 0
					a.collabNavTo(next)
				}
			})
		}
		if narrow {
			ui.ScrollHorizontal(c.Key("proj-tab-strip")).FillWidth().Height(41).Children(navigation)
		} else {
			navigation()
		}
		if !webBuild && ws.preview.client == nil {
			var tools []cpSegItem
			if a.collab.gitea != "" {
				tools = append(tools, cpSegItem{id: "repo", label: "浏览仓库", icon: cpIcGitBranch, disabled: st.Phase != collab.SyncLive})
			}
			if designEnabled() && proj.ArchivedAt == nil && (node == nil || node.ArchivedAt == nil) && ws.canvas.editor == nil {
				tools = append(tools, cpSegItem{id: "design", label: "设计画布", icon: cpIcPalette, disabled: st.Phase != collab.SyncLive})
			}
			if len(tools) > 0 {
				cpSegTabs(c, cp, "project-tools", tools, "", func(id string) {
					if id == "repo" {
						a.collabOpenNativeCode(proj.ProjectID, taskID, taskVersion, "")
					} else if node != nil {
						a.collabOpenNativeTaskSubflow(proj.ProjectID, taskID, "design", workQuote{})
					} else {
						if cur.Tab != "tasks" {
							next := *cur
							next.Tab, next.TaskID, next.ScrollY = "tasks", "", 0
							a.collabNavTo(next)
						}
						a.collab.native.status = "请先选择任务，再点击「设计画布」。"
					}
				})
			}
		}
		if cur.Tab == "canvas" && ws.canvas.editor == nil {
			cs := &ws.canvas
			if proj.ConfiguredEdges != nil {
				ui.Text(c, "依赖").FontSize(12.5).TextColor(cp.muted)
				mode := "configured"
				if ws.canvasShowEffective {
					mode = "effective"
				}
				cpSegTabs(c, cp, "cv-edges", []cpSegItem{{id: "configured", label: "最新配置"}, {id: "effective", label: "当前生效"}}, mode, func(id string) { ws.canvasShowEffective = id == "effective"; cs.invalidateCache() })
			}
			canEdit := proj.Capabilities.CanEditGraph && proj.ArchivedAt == nil
			if canEdit && button("cv-enter-edit", "编辑结构", btnPrimary, cs.saveBusy) {
				cur.TaskID = ""
				cs.editor = collab.NewGraphSession(proj)
				cs.nodeNote, cs.nodeUploads, cs.draftFiles = nil, nil, nil
				cs.nodeEditMode = false
				cs.inspectorKind = ""
				cs.inspectorNodeID = ""
				cs.pendingCmd = nil
				cs.errText = ""
				cs.notice = "已进入草稿编辑模式：拖动移动节点，右侧圆点连线，右键菜单编辑属性。"
				cs.invalidateCache()
			}
			if n := a.collab.native.session; n != nil && n.Session.Capabilities.CanManageWorkflowTemplates && proj.ConfiguredEdges != nil && len(proj.Nodes) > 0 && button("cv-template", "另存为模板", btnOutline, false) {
				tpl := collab.TemplateFromProject(proj)
				ws.admin.tplDraft = &tpl
				ws.admin.tplEditingID = collab.NewUUID()
				ws.admin.tplEditingVer = 0
				a.collabNavTo(collabNavEntry{Kind: routeTemplates})
			}
		}

	})
	height := max(float32(440), min(float32(740), (wh-40)*.64))
	content := func() {
		switch cur.Tab {
		case "overview":
			a.collabProjectOverview(c, p, proj, button)
		case "timeline":
			a.collabProjectTimeline(c, p, proj, cur, button)
		case "tasks":
			a.collabProjectTasks(c, p, proj, cur, button)
		case "knowledge":
			a.collabProjectKnowledge(c, p, proj, cur, button)
		case "contributions":
			a.collabProjectContributions(c, p, proj, cur, button)
		case "canvas":
			ui.Column(c.Key("project-stage")).FillWidth().Height(height).Gap(12).Children(func() { a.collabProjectCanvas(c, p, proj, cur, button) })
		case "settings":
			a.collabProjectSettingsView(c, p, proj, cur, button)
		case "audit":
			a.collabAuditPane(c, p, proj.ProjectID, proj.Capabilities.Audit, button)
		}
	}
	// MyGo captures the press by element identity. Keep the canvas under
	// project-main across drawer changes so it also receives the release.
	if node == nil && (narrow || cur.Tab != "canvas") {
		content()
		return
	}
	if narrow {
		content()
		a.collabTaskDrawer(c, p, proj, cur, node, 0, button)
		return
	}
	ui.Row(c.Key("project-body")).FillWidth().Gap(18).AlignItems(ui.Start).Children(func() {
		ui.Column(c.Key("project-main")).Grow(1).MinWidth(0).Gap(12).Children(content)
		if node == nil {
			return
		}
		if cur.Tab != "canvas" {
			height = max(440, wh-72)
		}
		if ws.drawerNode != node.ID {
			ws.drawerNode = node.ID
			ws.drawerScroll = ui.ScrollState{}
		}
		a.collabTaskDrawer(c, p, proj, cur, node, height, button)
	})
}

func (a *App) collabProjectOverview(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, button func(string, string, btnVariant, bool) bool) {
	ws := &a.collab.native.ws
	cp := a.collabTheme(p)
	desc := cpRefScope{app: a, project: proj.ProjectID, nodes: proj.Nodes}
	annRefs := desc
	if ws.desc != nil {
		desc.members, desc.refs = ws.desc.Mentionable, ws.desc.GiteaReferences
	}
	if ws.projAnn != nil {
		annRefs.members, annRefs.refs = ws.projAnn.Mentionable, ws.projAnn.GiteaReferences
	}
	now := time.Now()
	active := activeNodes(proj.Nodes)

	if proj.ArchivedAt == nil {
		if ws.preview.client == nil {
			a.centerViewUI(c, p, proj.ProjectID)
		}
		a.clusterView(c, p, proj.ProjectID)
	}
	// 4. Project description.
	canEditDesc := proj.Capabilities.CanEditDescription != nil && *proj.Capabilities.CanEditDescription
	ui.Column(c.Key("ov-desc")).Padding(22, 26).Gap(14).Radius(12).Border(1, p.Border).Background(p.Card).Children(func() {
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
				ui.Text(c, "项目说明").FontSize(18).FontWeight(650).TextColor(p.Foreground)
				ui.Text(c, "项目成员都能看到这份说明；@ 提到的成员会收到一条通知。").FontSize(13).TextColor(p.MutedForeground).Wrap()
			})
			if canEditDesc && ws.desc != nil && !ws.descEditing && button("desc-edit", "编辑说明", btnOutline, ws.descBusy) {
				ws.descEditing = true
				ws.descDraft = ws.desc.Text
				ws.queues("description").restore("description", ws.desc.Attachments)
				ws.descCommitReadme = ws.desc.Readme != nil
				ws.descConflict = nil
				ws.descNotice = ""
			}
		})
		if ws.descErr != "" {
			ui.Text(c, ws.descErr).TextColor(p.Destructive)
		}
		if ws.descNotice != "" {
			ui.Text(c, ws.descNotice).TextColor(p.MutedForeground)
		}
		switch {
		case ws.desc == nil:
			ui.Text(c, "正在读取项目说明…").TextColor(p.MutedForeground)
		case ws.descEditing:
			desc.editor(c, cp, "desc-ta", &ws.descDraft, "介绍项目的目标、分工和约定", 6)
			if ws.desc.CanAttachFiles {
				a.collabUploadQueueView(c, p, "description", proj.ProjectID, "", nil, ws.descBusy, button)
			}
			if ws.desc.Readme != nil {
				lbl := "不同步 README.md"
				if ws.descCommitReadme {
					lbl = "同时提交到 Gitea README.md：" + ws.desc.Readme.Repository
				}
				if button("desc-readme-tog", lbl, btnGhost, false) {
					ws.descCommitReadme = !ws.descCommitReadme
				}
			}
			if ws.descConflict != nil {
				ui.Column(c.Key("desc-conflict")).Padding(8).Gap(6).Border(1, p.Destructive).Children(func() {
					ui.Text(c, "仓库中的 README.md 已被修改，尚未覆盖。").TextColor(p.Destructive)
					if ws.descConflict.Text != nil {
						ui.Text(c, *ws.descConflict.Text).TextColor(p.MutedForeground).Wrap()
						if button("desc-adopt", "采用 Gitea 版本", btnOutline, ws.descBusy) {
							ws.descDraft = strings.TrimSpace(*ws.descConflict.Text)
							ws.descConflict = nil
						}
					}
					if button("desc-overwrite", "仍然覆盖", btnOutline, ws.descBusy) {
						a.collabSaveDescription(proj.ProjectID, ws.descConflict)
					}
				})
			}
			ui.Row(c).Gap(8).Children(func() {
				if button("desc-save", "保存说明", btnPrimary, ws.descBusy || ws.noteUploads.blocked("description")) {
					a.collabSaveDescription(proj.ProjectID, nil)
				}
				if button("desc-cancel", "取消", btnGhost, ws.descBusy) {
					ws.descEditing = false
					delete(ws.noteUploads, "description")
					ws.descConflict = nil
				}
			})
		default:
			if ws.desc.Text == "" {
				ui.Text(c, "还没有项目说明。").TextColor(p.MutedForeground)
			} else {
				desc.note(c, cp, ws.desc.Text, 14, nil)
				a.collabGiteaReferencesSection(c, p, "ov-desc-refs", proj.ProjectID, "", "", ws.desc.Text, ws.desc.GiteaReferences, button)
			}
			for _, att := range ws.desc.Attachments {
				aRow := att
				if button("datt-"+aRow.FileID, fmt.Sprintf("下载附件：%s（%d B）", aRow.Name, aRow.Size), btnGhost, false) {
					a.collabDownloadAttachment(proj.ProjectID, aRow)
				}
			}
		}
	})

	// 5. Project announcements.
	cur := ws.current()
	target := -1
	jump := cur != nil && cur.ProjectID == proj.ProjectID && (cur.noticeKind == "project.announcement" || cur.noticeKind == "project.announcement.mentioned") && ws.projAnn != nil
	if jump {
		target = collabAnnouncementIndex(ws.projAnn.Items, cur.noticeTitle)
		if target >= 5 {
			ws.projAnnAll = true
		}
		cur.noticeKind, cur.noticeTitle = "", ""
	}
	canPubAnn := proj.Capabilities.CanPublishAnnouncements != nil && *proj.Capabilities.CanPublishAnnouncements
	ui.Column(c.Key("ov-ann")).Padding(22, 26).Gap(14).Radius(12).Border(1, p.Border).Background(p.Card).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			heading := ui.Text(c.Key("ann-heading"), "项目公告").FontWeight(600).TextColor(p.Foreground).Grow(1)
			if jump && target < 0 {
				heading.ScrollIntoView()
			}
			if canPubAnn && button("pann-new", "发布新公告", btnOutline, ws.projAnnBusy) {
				ws.projAnnComposing = !ws.projAnnComposing
			}
		})
		if ws.projAnnErr != "" {
			ui.Text(c, ws.projAnnErr).TextColor(p.Destructive)
		}
		if ws.projAnnComposing && canPubAnn {
			artGInput(c.Key("pann-title"), p, &ws.projAnnTitle, "公告标题", 32).FillWidth()
			annRefs.editor(c, cp, "pann-body", &ws.projAnnBody, "公告内容", 4)
			if ws.projAnn != nil && ws.projAnn.CanAttachFiles {
				a.collabUploadQueueView(c, p, "announcement", proj.ProjectID, "", nil, ws.projAnnBusy, button)
			}
			if button("pann-send", "确认发布", btnPrimary, ws.projAnnBusy || ws.projAnn == nil || ws.noteUploads.blocked("announcement")) {
				a.collabPublishProjectAnnouncement(proj.ProjectID)
			}
		}
		if ws.projAnn == nil {
			ui.Text(c, "正在读取项目公告…").TextColor(p.MutedForeground)
			return
		}
		items := ws.projAnn.Items
		if len(items) == 0 {
			ui.Text(c, "还没有公告。").TextColor(p.MutedForeground)
			return
		}
		limit := 5
		if ws.projAnnAll || len(items) < limit {
			limit = len(items)
		}
		for i := 0; i < limit; i++ {
			ann := items[i]
			author := "已离开的成员"
			if ann.AuthorName != nil && *ann.AuthorName != "" {
				author = *ann.AuthorName
			}
			ui.Column(c.Key("pa-"+ann.ID)).Padding(10).Gap(4).Radius(swCardRadius).Border(1, p.Border).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					title := ui.Text(c.Key("ann-title"), ann.Title).FontWeight(500).TextColor(p.Foreground).Grow(1)
					if i == target {
						title.ScrollIntoView()
					}
					if ann.CanWithdraw {
						if ws.projAnnWithdrawID == ann.ID {
							if button("pawd-ok-"+ann.ID, "确认撤回", btnOutline, ws.projAnnBusy) {
								a.collabWithdrawProjectAnnouncement(proj.ProjectID, ann.ID)
							}
							if button("pawd-no-"+ann.ID, "取消", btnGhost, false) {
								ws.projAnnWithdrawID = ""
							}
						} else if button("pawd-"+ann.ID, "撤回", btnGhost, ws.projAnnBusy) {
							ws.projAnnWithdrawID = ann.ID
						}
					}
				})
				ui.Text(c, agentMarked(author, ann.ViaAgent)+" · "+ann.CreatedAt).TextColor(p.MutedForeground)
				annRefs.note(c, cp, ann.Body, 14, nil)
				a.taskAttachments(c, cp, proj.ProjectID, "ann-"+ann.ID, "公告附件", ann.Attachments)
				if ws.projAnn != nil {
					a.collabGiteaReferencesSection(c, p, "pa-refs-"+ann.ID, proj.ProjectID, "", "", ann.Body, ws.projAnn.GiteaReferences, button)
				}
			})
		}
		if len(items) > 5 {
			lbl := fmt.Sprintf("查看全部 %d 条", len(items))
			if ws.projAnnAll {
				lbl = "收起"
			}
			if button("pann-all", lbl, btnGhost, false) {
				ws.projAnnAll = !ws.projAnnAll
			}
		}
	})
	// 1. Task progress distribution.
	var done, review, progress, ready, locked, stale, overdue int
	for _, n := range active {
		switch {
		case n.State == "Done" && n.CompletionStale:
			stale++
		case n.State == "Done":
			done++
		case n.State == "InReview":
			review++
		case n.State == "InProgress":
			progress++
		case n.State == "Ready":
			ready++
		default:
			locked++
		}
		if collabTaskOverdue(n, now) {
			overdue++
		}
	}
	pct := 0
	if len(active) > 0 {
		pct = (done * 100) / len(active)
	}
	cpCard(c, cp, "ov-progress", cp.cardPad(), func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Wrap().Children(func() {
			ui.Text(c, fmt.Sprintf("任务进度：%d%%", pct)).FontSize(16).FontWeight(650).TextColor(cp.ink)
			ui.Text(c, fmt.Sprintf("有效完成 %d / %d", done, len(active))).FontSize(13).TextColor(cp.muted)
		})
		cpProgressBar(c, cp, done, len(active), 0)
		ui.Row(c).FillWidth().Gap(8).Wrap().Children(func() {
			cpStatusPill(c, cp, "inreview", fmt.Sprintf("待审核 %d", review))
			cpStatusPill(c, cp, "inprogress", fmt.Sprintf("进行中 %d", progress))
			cpStatusPill(c, cp, "ready", fmt.Sprintf("待开始 %d", ready))
			cpStatusPill(c, cp, "locked", fmt.Sprintf("未解锁 %d", locked))
			if stale > 0 {
				cpStatusPill(c, cp, "stale", fmt.Sprintf("成果失效 %d", stale))
			}
			if overdue > 0 {
				cpStatusPill(c, cp, "danger", fmt.Sprintf("已逾期 %d", overdue))
			}
		})
	})

	// 2. Module progress table.
	if len(proj.Modules) > 0 {
		ui.Column(c.Key("ov-modules")).Padding(14).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
			ui.Text(c, "模块进度").FontWeight(600).TextColor(p.Foreground)
			for _, m := range proj.Modules {
				var mTotal, mDone, mRev, mOver int
				for _, t := range active {
					if t.ModuleID != nil && *t.ModuleID == m.ID {
						mTotal++
						if t.State == "Done" && !t.CompletionStale {
							mDone++
						}
						if t.State == "InReview" {
							mRev++
						}
						if collabTaskOverdue(t, now) {
							mOver++
						}
					}
				}
				ui.Text(c, fmt.Sprintf("%s：完成 %d/%d · 待审 %d · 逾期 %d", m.Name, mDone, mTotal, mRev, mOver)).TextColor(p.Foreground)
			}
		})
	}

	// 3. Timezone-aware daily progress trend table.
	ui.Column(c.Key("ov-trend")).Padding(14).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Text(c, "进度趋势（按项目时区 "+proj.TimeZone+"）").FontWeight(600).TextColor(p.Foreground)
		rows := collabTrendDays(active, proj.TimeZone, now)
		if len(rows) == 0 {
			ui.Text(c, "还没有任务开工，也没有任务设置截止时间。").TextColor(p.MutedForeground)
		} else {
			panelTrend(c, a.collabTheme(p), rows, len(active))
			if button("ov-data", "查看数据表（"+strconv.Itoa(len(rows))+" 天）", btnGhost, false) {
				ws.trendTable = !ws.trendTable
			}
			if !ws.trendTable {
				return
			}
			for _, r := range rows {
				ui.Text(c, fmt.Sprintf("%s · 计划 %d · 已开工 %d · 已完成 %d", r.day, r.planned, r.started, r.done)).TextColor(p.MutedForeground)
			}
		}
	})

}

func (a *App) collabProjectTimeline(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, cur *collabNavEntry, button func(string, string, btnVariant, bool) bool) {
	ws := &a.collab.native.ws
	ordered := collabOrderTasks(activeNodes(proj.Nodes), proj.EffectiveEdges)
	now := time.Now()
	ui.Column(c.Key("tl-card")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Text(c, "时间轴（按依赖顺序 · "+proj.TimeZone+"）").FontWeight(600).TextColor(p.Foreground)
		if ws.timelineNotice != "" {
			ui.Text(c, ws.timelineNotice).TextColor(p.MutedForeground)
		}
		axis := newPanelTimeline(ordered, now, proj.TimeZone)
		if !axis.scheduled {
			ui.Text(c, "还没有任务设置计划开始、开放时间或截止时间。在任务详情里设置后，这里会按依赖顺序排出整个项目的节奏。").Wrap().TextColor(p.MutedForeground)
			return
		}
		canShift := proj.Capabilities.CanSetInitialDue && proj.ArchivedAt == nil && ws.syncState.Phase == collab.SyncLive
		axis.header(c, a.collabTheme(p))
		if canShift {
			ui.Text(c, "拖动计划条按整天改期：拖整条会一起移动计划开始和截止，拖右边缘只改截止。松手后确认才会保存。").FontSize(13).TextColor(p.MutedForeground).Wrap()
		}
		for _, t := range ordered {
			task := t
			prefix := ""
			if task.Milestone {
				prefix = "◆ "
			}
			span := "未排期"
			if planStart(task) != nil || task.DueAt != nil {
				ps, pd := "—", "—"
				if planStart(task) != nil {
					ps = panelTime(planStart(task), proj.TimeZone)
				}
				if task.DueAt != nil {
					pd = panelTime(task.DueAt, proj.TimeZone)
				}
				span = fmt.Sprintf("计划 %s → %s", ps, pd)
			}
			overdue := ""
			if collabTaskOverdue(task, now) {
				overdue = " · 已逾期"
			}
			editable := canShift && task.DueAt != nil && (task.State != "Done" || task.CompletionStale)
			ui.Column(c.Key("tl-" + task.ID)).FillWidth().Gap(3).Children(func() {
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					if button("tl-open-"+task.ID, prefix+task.Title+" · "+collabTaskStateText(task)+overdue, btnGhost, false) {
						next := *cur
						next.TaskID = task.ID
						a.collabNavTo(next)
					}
					ui.Text(c, span).FontSize(12).TextColor(p.MutedForeground).Grow(1).Wrap()
					if editable && button("tl-shift-"+task.ID, "改期", btnOutline, ws.timelineBusy) {
						ws.timelineSel = task.ID
						ws.timelineVersion = task.Version
						ws.timelineMoveStart = task.PlannedStartAt != nil
						ws.timelineShiftLat = false
						ws.timelineShiftDays = "1"
					}
				})
				axis.bar(c, a.collabTheme(p), task, ws, editable)
			})
			if ws.timelineSel == task.ID && editable {
				if ws.timelineVersion != task.Version {
					ws.timelineSel = ""
					ws.timelineNotice = "任务已更新，请重新选择改期范围。"
					continue
				}
				ui.Column(c.Key("tl-edit-" + task.ID)).Padding(12).Gap(6).Background(p.Card).Radius(10).Children(func() {
					days, _ := strconv.Atoi(strings.TrimSpace(ws.timelineShiftDays))
					target := shiftPanelDate(task.DueAt, proj.TimeZone, days)
					ui.Text(c, task.Title+"：截止 "+panelTime(task.DueAt, proj.TimeZone)+" → "+strings.Replace(target, "T", " ", 1)).TextColor(p.Foreground).Wrap()
					ui.Row(c).Gap(6).Wrap().AlignItems(ui.Center).Children(func() {
						ui.Text(c, "顺延天数（负数提前）").TextColor(p.MutedForeground)
						artGInput(c.Key("tl-days"), p, &ws.timelineShiftDays, "1", 30).Width(70)
						if task.PlannedStartAt != nil && button("tl-start", map[bool]string{true: "计划开始一起移动", false: "仅修改截止时间"}[ws.timelineMoveStart], btnOutline, ws.timelineBusy) {
							ws.timelineMoveStart = !ws.timelineMoveStart
						}
						if later := collab.DownstreamTasks(proj.Nodes, proj.EffectiveEdges, task.ID); len(later) > 0 && button("tl-later", fmt.Sprintf("同时调整后续 %d 个任务：%s", len(later), map[bool]string{true: "开", false: "关"}[ws.timelineShiftLat]), btnOutline, ws.timelineBusy) {
							ws.timelineShiftLat = !ws.timelineShiftLat
						}
						if button("tl-ok", "确认改期", btnPrimary, ws.timelineBusy || days == 0 || target == "") {
							a.collabRescheduleTask(proj, task)
						}
						if button("tl-cancel", "取消", btnGhost, ws.timelineBusy) {
							ws.timelineSel = ""
						}
					})
				})
			}
		}
	})
}

func (a *App) collabProjectTasks(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, cur *collabNavEntry, button func(string, string, btnVariant, bool) bool) {
	cp := a.collabTheme(p)
	now := time.Now()
	ui.Row(c.Key("tk-toolbar")).FillWidth().Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
		filter := cur.Filter
		if filter != "archived" {
			filter = "active"
		}
		cpSegTabs(c, cp, "tk-filter", []cpSegItem{
			{id: "active", label: "活动任务"},
			{id: "archived", label: "已归档任务"},
		}, filter, func(next string) {
			cur.Filter = next
			cur.TaskID = ""
		})
		ui.Column(c).Grow(1).MinWidth(150).Gap(6).Children(func() {
			ui.Text(c, "筛选任务").FontSize(13).TextColor(cp.ink)
			artGInput(c.Key("tk-search"), p, &cur.Search, "筛选任务", 34).FillWidth()
		})
		ui.Column(c).Gap(6).Children(func() {
			ui.Text(c, "截止筛选").FontSize(13).TextColor(cp.ink)
			cpSegTabs(c, cp, "tk-df", []cpSegItem{
				{id: "all", label: "全部"},
				{id: "overdue", label: "仅逾期"},
				{id: "none", label: "未设截止"},
			}, cur.DeadlineFilter, func(next string) {
				cur.DeadlineFilter = next
			})
		})
		ui.Column(c).Gap(6).Children(func() {
			ui.Text(c, "任务排序").FontSize(13).TextColor(cp.ink)
			order := "default"
			if cur.SortByDue {
				order = "due"
			}
			cpSegTabs(c, cp, "tk-sort", []cpSegItem{{id: "default", label: "默认顺序"}, {id: "due", label: "截止时间升序"}}, order, func(v string) { cur.SortByDue = v == "due" })
		})
	})

	wantArchived := cur.Filter == "archived"
	q := strings.ToLower(strings.TrimSpace(cur.Search))
	rows := make([]collab.ProjectTaskView, 0, len(proj.Nodes))
	for _, n := range proj.Nodes {
		isArch := n.ArchivedAt != nil
		if isArch != wantArchived {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(n.Title), q) {
			continue
		}
		if cur.DeadlineFilter == "overdue" && !collabTaskOverdue(n, now) {
			continue
		}
		if cur.DeadlineFilter == "none" && n.DueAt != nil {
			continue
		}
		rows = append(rows, n)
	}
	if cur.SortByDue {
		slices.SortFunc(rows, func(a, b collab.ProjectTaskView) int {
			switch {
			case a.DueAt == nil && b.DueAt == nil:
				return cmp.Compare(a.Title, b.Title)
			case a.DueAt == nil:
				return 1
			case b.DueAt == nil:
				return -1
			default:
				return cmp.Compare(*a.DueAt, *b.DueAt)
			}
		})
	}

	ui.Row(c.Key("tk-split")).FillWidth().Gap(16).AlignItems(ui.Start).Children(func() {
		ui.Column(c.Key("tk-list-col")).Grow(1).MinWidth(280).Gap(8).Children(func() {
			cpCard(c, cp, "tk-list-card", 8, func() {
				if len(rows) == 0 {
					cpEmptyState(c, cp, cpIcInbox, "没有匹配的任务", "尝试调整筛选条件或关键词。", nil)
					return
				}
				for i, t := range rows {
					if i > 0 {
						cpDivider(c, cp)
					}
					task := t
					isSel := cur.TaskID == task.ID
					rowBg := ui.Transparent
					if isSel {
						rowBg = cp.brandSoft
					}
					row := ui.ButtonBase(c.Key("tkr-"+task.ID)).Label(task.Title).FillWidth().Padding(cp.rowPadY(), 12).Gap(10).Radius(8).
						Background(rowBg).AlignItems(ui.Center)
					if row.Hovered() {
						row.Background(cp.hover)
					}
					if row.Clicked() {
						cur.TaskID = task.ID
					}
					row.Children(func() {
						ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
							title := task.Title
							if task.Milestone {
								title = "◆ " + title
							}
							ui.Text(c, title).FontSize(13.5).FontWeight(580).TextColor(cp.ink).MaxLines(1)
							if task.DueAt != nil {
								ui.Text(c, "截止："+panelTime(task.DueAt, proj.TimeZone)).FontSize(12).TextColor(cp.muted)
							}
						})
						if collabTaskOverdue(task, now) {
							cpTagPill(c, cp, "danger", "已逾期")
						}
						tone := task.State
						if task.State == "Done" && task.CompletionStale {
							tone = "stale"
						}
						cpStatusPill(c, cp, tone, collabTaskStateText(task))

					})
				}
			})
		})

	})
}

func (a *App) collabProjectKnowledge(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, cur *collabNavEntry, button func(string, string, btnVariant, bool) bool) {
	ws := &a.collab.native.ws
	cp := a.collabTheme(p)
	fileRow := func(item collab.KnowledgeFile, history bool) {
		meta := item.Source
		if history {
			meta = "历史版本 · " + item.UploadedAt
		}
		ui.Row(c.Key("kn-file-"+item.File.FileID)).FillWidth().AlignItems(ui.Center).Gap(10).Padding(6, 0).Children(func() {
			ui.Column(c).MinWidth(0).Grow(1).Gap(3).Children(func() {
				ui.Text(c, item.File.Name).FontSize(13).FontWeight(550).Wrap().TextColor(cp.ink)
				ui.Text(c, meta).FontSize(12).TextColor(cp.muted).Wrap()
			})
			ui.Text(c, cmpFileSize(int64(item.File.Size))).Width(74).Shrink(0).FontSize(12).TextColor(cp.muted).TextAlign(ui.End)
			if mgBtn(c.Key("kn-download-"+item.File.FileID), p, btnOpt{V: btnOutline, Label: "下载", AriaLabel: "下载 " + item.File.Name, Sm: true}).Shrink(0).Clicked() {
				a.collabDownloadAttachment(proj.ProjectID, item.File)
			}
		})
	}
	cpCard(c, cp, "kn-card", 18, func() {
		ui.Text(c, "项目知识库").FontSize(18).FontWeight(650).TextColor(p.Foreground)
		artGInput(c.Key("kn-search"), p, &cur.Search, "搜索节点或文件", 32).FillWidth()
		if ws.knowErr != "" {
			ui.Text(c, ws.knowErr).TextColor(p.Destructive)
		}
		if ws.know == nil {
			ui.Text(c, "正在读取知识库文件…").TextColor(p.MutedForeground)
			return
		}
		if ws.know.CanAttach && proj.ArchivedAt == nil && ws.syncState.Phase == collab.SyncLive {
			cpSubtleCard(c, cp, "knowledge-target", 12, func() {
				ui.Text(c, "发布到节点").FontSize(13).TextColor(p.MutedForeground)
				ui.Row(c).FillWidth().Gap(6).Wrap().Children(func() {
					for _, node := range proj.Nodes {
						if node.ArchivedAt != nil {
							continue
						}
						v := btnGhost
						if cur.TaskID == node.ID {
							v = btnOutline
						}
						if mgBtn(c.Key("kn-target-"+node.ID), p, btnOpt{V: v, Label: node.Title, Sm: true, Disabled: ws.task.busy || ws.task.pending != nil}).Width(182).MaxWidthPercent(100).Padding(0).Justify(ui.Start).Tooltip(node.Title).Clicked() {
							cur.TaskID = node.ID
						}
					}
				})
			})
			ts := &ws.task
			if cur.TaskID != "" && ts.detail != nil && ts.detail.Task.ID == cur.TaskID && ts.detail.Task.ArchivedAt == nil && ts.detail.Capabilities.CanAttachCommentFiles && ts.detail.Capabilities.CanComment {
				id := cur.TaskID
				ui.Text(c, "发布后，能查看此节点的成员都能在评论和知识库中下载附件。切换节点会清空待发布文件。").FontSize(13).TextColor(p.MutedForeground).Wrap()
				refs := cpRefScope{app: a, project: proj.ProjectID, nodes: proj.Nodes, members: ts.detail.Mentionable, refs: ts.detail.GiteaReferences}
				refs.editor(c, a.collabTheme(p), "kn-update-note", &ts.knowledgeNote, "文件更新说明", 3)
				a.collabUploadQueueView(c, p, "knowledge", proj.ProjectID, id, nil, ts.busy, button)
				if button("kn-post", "发布到节点评论", btnPrimary, ts.busy || ts.hasBusyUpload("knowledge") || len(ts.uploadedIDs("knowledge")) == 0) {
					note := strings.TrimSpace(ts.knowledgeNote)
					if note == "" {
						note = "更新了知识库文件。"
					}
					payload := map[string]any{"projectId": proj.ProjectID, "nodeId": id, "body": note, "attachmentIds": ts.uploadedIDs("knowledge")}
					if ids := collab.ExtractMentions(note, refs.members); len(ids) > 0 {
						payload["mentions"] = ids
					}
					a.collabExecTaskCmd("task.comment.add", "更新知识库文件", note, "knowledge", payload, func() { ts.knowledgeNote = ""; a.collabLoadProjectKnowledge(proj.ProjectID, "") })
				}
			}
		}
		// Read-only bound Gitea repository browser.
		if ws.know.RepositoryURL != nil && *ws.know.RepositoryURL != "" {
			tgl := "展开 Gitea 仓库文件（默认分支 · 只读）"
			if ws.knowGiteaOpen {
				tgl = "收起 Gitea 仓库文件"
			}
			if mgBtn(c.Key("kn-gt-tgl"), p, btnOpt{V: btnGhost, Label: tgl, Sm: true}).Justify(ui.Start).Padding(0).Clicked() {
				ws.knowGiteaOpen = !ws.knowGiteaOpen
				if ws.knowGiteaOpen && ws.knowGiteaData == nil {
					a.collabLoadGiteaPaths(proj.ProjectID, ws.knowGiteaDir, ws.knowGiteaPrefix)
				}
			}
			if ws.knowGiteaOpen {
				cpSubtleCard(c, cp, "kn-gt-box", 12, func() {
					ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, "目录：/"+ws.knowGiteaDir).TextColor(p.MutedForeground).Grow(1).MinWidth(0).Wrap()
						if ws.knowGiteaDir != "" && button("kn-gt-up", "上一级", btnOutline, false) {
							trimmed := strings.TrimSuffix(ws.knowGiteaDir, "/")
							if idx := strings.LastIndex(trimmed, "/"); idx >= 0 {
								ws.knowGiteaDir = trimmed[:idx+1]
							} else {
								ws.knowGiteaDir = ""
							}
							ws.knowGiteaPrefix = ""
							a.collabLoadGiteaPaths(proj.ProjectID, ws.knowGiteaDir, "")
						}
						if button("kn-gt-ref", "刷新目录", btnOutline, false) {
							a.collabLoadGiteaPaths(proj.ProjectID, ws.knowGiteaDir, ws.knowGiteaPrefix)
						}
					})
					ui.Row(c).Gap(6).Children(func() {
						artGInput(c.Key("kn-gt-pref"), p, &ws.knowGiteaPrefix, "名称前缀", 30).Grow(1)
						if button("kn-gt-flt", "筛选", btnOutline, false) {
							a.collabLoadGiteaPaths(proj.ProjectID, ws.knowGiteaDir, ws.knowGiteaPrefix)
						}
					})
					if ws.knowGiteaErr != "" {
						ui.Text(c, ws.knowGiteaErr).TextColor(p.Destructive)
					} else if ws.knowGiteaData != nil {
						for _, e := range ws.knowGiteaData.Items {
							entry := e
							if entry.Directory {
								if mgBtn(c.Key("gtdir-"+entry.Path), p, btnOpt{V: btnGhost, Label: entry.Path + "/", Sm: true}).Justify(ui.Start).Padding(0).Tooltip(entry.Path).Clicked() {
									ws.knowGiteaDir = entry.Path + "/"
									ws.knowGiteaPrefix = ""
									a.collabLoadGiteaPaths(proj.ProjectID, ws.knowGiteaDir, "")
								}
							} else {
								ui.Text(c, entry.Path).FontSize(textSm).TextColor(cp.ink).Wrap().FillWidth()
							}
						}
					}
				})
			}
		}

		ui.Text(c, "最新文件").FontWeight(600).FontSize(15).TextColor(p.Foreground)
		ui.Text(c, "按上传时间排列，同一节点的同名文件只显示最新版。时间为 "+proj.TimeZone+"。").FontSize(13).TextColor(p.MutedForeground).Wrap()
		byID := make(map[string]collab.ProjectTaskView, len(proj.Nodes))
		for _, n := range proj.Nodes {
			byID[n.ID] = n
		}
		type knGroup struct {
			node    collab.ProjectTaskView
			latest  map[string]collab.KnowledgeFile
			order   []string
			history []collab.KnowledgeFile
		}
		var groups []*knGroup
		gmap := map[string]*knGroup{}
		q := strings.ToLower(strings.TrimSpace(cur.Search))
		for _, row := range ws.know.Items {
			node, ok := byID[row.NodeID]
			if !ok {
				continue
			}
			if q != "" && !strings.Contains(strings.ToLower(node.Title+" "+row.File.Name), q) {
				continue
			}
			g := gmap[node.ID]
			if g == nil {
				g = &knGroup{node: node, latest: map[string]collab.KnowledgeFile{}}
				gmap[node.ID] = g
				groups = append(groups, g)
			}
			if _, seen := g.latest[row.File.Name]; seen {
				g.history = append(g.history, row)
			} else {
				g.latest[row.File.Name] = row
				g.order = append(g.order, row.File.Name)
			}
		}
		if len(groups) == 0 {
			empty := "还没有你可以查看的节点文件。"
			if strings.TrimSpace(cur.Search) != "" {
				empty = "已加载的文件中没有匹配项。"
			}
			ui.Text(c, empty).TextColor(p.MutedForeground)
		}
		for _, g := range groups {
			grp := g
			cpSubtleCard(c, cp, "kng-"+grp.node.ID, 12, func() {
				if cpActionRowButton(c, cp, "knn-"+grp.node.ID, grp.node.Title, func() {
					ui.Text(c, grp.node.Title).FontSize(14).FontWeight(600).TextColor(cp.ink).MinWidth(0).Grow(1).Wrap()
					cpTagPill(c, cp, grp.node.State, collabTaskStateText(grp.node))
				}) {
					next := *cur
					next.Tab = cur.Tab
					next.TaskID = grp.node.ID
					a.collabNavTo(next)
				}

				for _, fname := range grp.order {
					cpDivider(c, cp)
					fileRow(grp.latest[fname], false)
				}
				if len(grp.history) > 0 {
					if mgBtn(c.Key("kn-history-"+grp.node.ID), p, btnOpt{V: btnGhost, Label: fmt.Sprintf("文件历史（%d）", len(grp.history)), Sm: true}).Justify(ui.Start).Padding(0).Clicked() {
						if ws.knowledgeHistory == grp.node.ID {
							ws.knowledgeHistory = ""
						} else {
							ws.knowledgeHistory = grp.node.ID
						}
					}
					if ws.knowledgeHistory != grp.node.ID {
						return
					}
					for _, h := range grp.history {
						fileRow(h, true)
					}
				}
			})
		}
		if ws.know.NextBefore != nil && *ws.know.NextBefore != "" {
			if button("kn-more", "加载更早的文件", btnOutline, ws.knowLoadingMore) {
				a.collabLoadProjectKnowledge(proj.ProjectID, *ws.know.NextBefore)
			}
		}
	})
}

func (a *App) collabProjectContributions(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, cur *collabNavEntry, button func(string, string, btnVariant, bool) bool) {
	type contribRow struct {
		userID, name        string
		minutes             int
		done, open, overdue int
	}
	rows := map[string]*contribRow{}
	ensure := func(uid string, name *string) *contribRow {
		r := rows[uid]
		if r == nil {
			n := "已离开的成员"
			if name != nil && *name != "" {
				n = *name
			}
			r = &contribRow{userID: uid, name: n}
			rows[uid] = r
		} else if name != nil && *name != "" && r.name == "已离开的成员" {
			r.name = *name
		}
		return r
	}
	for _, m := range proj.AssignableMembers {
		nm := m.UserName
		ensure(m.UserID, &nm)
	}
	now := time.Now()
	for _, t := range activeNodes(proj.Nodes) {
		for _, w := range t.WorkTotals {
			ensure(w.UserID, w.UserName).minutes += w.Minutes
		}
		if t.Milestone {
			continue
		}
		for _, uid := range t.AssigneeIDs {
			r := ensure(uid, nil)
			if t.State == "Done" && !t.CompletionStale {
				r.done++
			} else {
				r.open++
			}
			if collabTaskOverdue(t, now) {
				r.overdue++
			}
		}
	}
	ordered := make([]*contribRow, 0, len(rows))
	totalMin := 0
	for _, r := range rows {
		ordered = append(ordered, r)
		totalMin += r.minutes
	}
	ws := &a.collab.native.ws
	slices.SortFunc(ordered, func(a, b *contribRow) int {
		var diff int
		switch ws.contributionOrder {
		case "成员":
			diff = cmp.Compare(b.name, a.name)
		case "已完成":
			diff = cmp.Compare(b.done, a.done)
		case "未完成":
			diff = cmp.Compare(b.open, a.open)
		case "逾期":
			diff = cmp.Compare(b.overdue, a.overdue)
		default:
			diff = cmp.Compare(b.minutes, a.minutes)
		}
		if diff == 0 {
			return cmp.Compare(a.name, b.name)
		}
		if ws.contributionAsc {
			return -diff
		}
		return diff
	})
	cp := a.collabTheme(p)
	cpCard(c, cp, "ct-card", 20, func() {
		ui.Text(c, "贡献统计").FontSize(18).FontWeight(650).TextColor(cp.ink)
		ui.Text(c, "工时由成员在任务详情里自己登记，仅供分工和评分参考；任务数按负责人统计，已完成指审核通过或里程碑已确认。").FontSize(13).TextColor(cp.muted).Wrap()
		if len(ordered) == 0 {
			ui.Text(c, "项目里还没有成员。").TextColor(cp.muted)
			return
		}
		ui.Row(c).FillWidth().Children(func() {
			for _, col := range []string{"成员", "登记工时", "占比", "已完成", "未完成", "逾期"} {
				ui.Column(c).Grow(1).Width(0).Children(func() {
					if button("contrib-"+col, col, btnGhost, false) {
						ws.contributionAsc = ws.contributionOrder == col && !ws.contributionAsc
						ws.contributionOrder = col
					}
				})
			}
		})
		for _, r := range ordered {
			cpDivider(c, cp)
			ui.Row(c).FillWidth().Padding(cp.rowPadY(), 0).Children(func() {
				for _, v := range []string{r.name, fmt.Sprintf("%d 分钟", r.minutes), fmt.Sprintf("%.1f%%", 100*float64(r.minutes)/float64(max(totalMin, 1))), strconv.Itoa(r.done), strconv.Itoa(r.open), strconv.Itoa(r.overdue)} {
					ui.Text(c, v).Width(0).Grow(1).FontSize(14).TextColor(cp.ink).Wrap()
				}
			})
		}
		ui.Text(c, fmt.Sprintf("全组共登记 %d 分钟。", totalMin)).TextColor(p.MutedForeground)
	})
}

func (a *App) collabSaveDescription(projectID string, overwrite *collab.ReadmeConflict) {
	n := &a.collab.native
	ws := &n.ws
	if n.session == nil || ws.desc == nil || ws.descBusy || ws.noteUploads.blocked("description") {
		return
	}
	ws.descBusy = true
	ws.descNotice = ""
	gen, client := n.gen, n.session.Client
	rev := ws.desc.Revision
	text := strings.TrimSpace(ws.descDraft)
	mentions := collab.ExtractMentions(text, ws.desc.Mentionable)
	payload := map[string]any{"projectId": projectID, "expectedRevision": rev, "description": text, "mentions": mentions}
	if ws.desc.CanAttachFiles {
		ids := ws.noteUploads.ids("description")
		if !sameAttachmentIDs(ids, ws.desc.Attachments) {
			payload["attachmentIds"] = ids
		}
	}
	wantsReadme := ws.descCommitReadme && ws.desc.Readme != nil && text != ""
	var readmeTarget *collab.ProjectReadmeTarget
	if ws.desc.Readme != nil {
		cp := *ws.desc.Readme
		readmeTarget = &cp
	}
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
	go func() {
		defer cancel()
		if overwrite == nil {
			var receipt struct {
				Result json.RawMessage `json:"result"`
			}
			err := client.ExecuteCommand(ctx, "project.description.set", qwPaUUID(), payload, "", &receipt)
			if err != nil {
				a.update(func() {
					if n.gen != gen || ws.syncProjID != projectID {
						return
					}
					ws.descBusy = false
					if collab.IsUnauthorized(err) {
						a.collabNativeRevoked()
						return
					}
					ws.descErr = err.Error()
				})
				return
			}
			var saved struct {
				Revision collab.Int64 `json:"revision"`
			}
			if json.Unmarshal(receipt.Result, &saved) == nil {
				rev = saved.Revision
			}
		}
		if wantsReadme && readmeTarget != nil {
			payload := map[string]any{
				"projectId":         projectID,
				"expectedRevision":  rev,
				"expectedBindingId": readmeTarget.BindingID,
			}
			if overwrite != nil {
				payload["expectedBindingId"] = overwrite.BindingID
				payload["overwriteSha"] = overwrite.Sha
			}
			err := client.ExecuteCommand(ctx, "project.description.readme.commit", qwPaUUID(), payload, "", nil)
			if err != nil {
				a.update(func() {
					if n.gen != gen || ws.syncProjID != projectID {
						return
					}
					ws.descBusy = false
					if collab.IsUnauthorized(err) {
						a.collabNativeRevoked()
						return
					}
					ws.descErr = "说明已保存，但 README 提交失败：" + err.Error()
					a.collabLoadProjectDescription(projectID)
				})
				return
			}
		}
		a.update(func() {
			if n.gen != gen || ws.syncProjID != projectID {
				return
			}
			ws.descBusy = false
			ws.descEditing = false
			delete(ws.noteUploads, "description")
			ws.descConflict = nil
			ws.descErr = ""
			ws.descNotice = "项目说明已保存。"
			a.collabLoadProjectDescription(projectID)
		})
	}()
}

func (a *App) collabPublishProjectAnnouncement(projectID string) {
	n := &a.collab.native
	ws := &n.ws
	title, body := strings.TrimSpace(ws.projAnnTitle), strings.TrimSpace(ws.projAnnBody)
	if n.session == nil || ws.projAnnBusy || title == "" || body == "" || ws.noteUploads.blocked("announcement") {
		return
	}
	ws.projAnnBusy = true
	gen, client := n.gen, n.session.Client
	var mentions []string
	if ws.projAnn != nil {
		mentions = collab.ExtractMentions(body, ws.projAnn.Mentionable)
	}
	payload := map[string]any{"projectId": projectID, "title": title, "body": body, "mentions": mentions}
	if ws.projAnn != nil && ws.projAnn.CanAttachFiles {
		if ids := ws.noteUploads.ids("announcement"); len(ids) > 0 {
			payload["attachmentIds"] = ids
		}
	}
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		err := client.ExecuteCommand(ctx, "project.announcement.publish", qwPaUUID(), payload, "", nil)
		a.update(func() {
			if n.gen != gen || ws.syncProjID != projectID {
				return
			}
			ws.projAnnBusy = false
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ws.projAnnErr = err.Error()
				return
			}
			ws.projAnnComposing = false
			delete(ws.noteUploads, "announcement")
			ws.projAnnTitle = ""
			ws.projAnnBody = ""
			a.collabLoadProjectAnnouncements(projectID)
		})
	}()
}

func (a *App) collabWithdrawProjectAnnouncement(projectID, id string) {
	n := &a.collab.native
	ws := &n.ws
	if n.session == nil || ws.projAnnBusy {
		return
	}
	ws.projAnnBusy = true
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		err := client.ExecuteCommand(ctx, "project.announcement.withdraw", qwPaUUID(), map[string]string{
			"projectId":      projectID,
			"announcementId": id,
		}, "", nil)
		a.update(func() {
			if n.gen != gen {
				return
			}
			ws.projAnnBusy = false
			ws.projAnnWithdrawID = ""
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ws.projAnnErr = err.Error()
				return
			}
			a.collabLoadProjectAnnouncements(projectID)
		})
	}()
}

func (a *App) collabRescheduleTask(proj *collab.ProjectProjection, task collab.ProjectTaskView) {
	n := &a.collab.native
	ws := &n.ws
	days, err := strconv.Atoi(strings.TrimSpace(ws.timelineShiftDays))
	if err != nil || days == 0 || task.DueAt == nil || n.session == nil || ws.timelineBusy {
		ws.timelineNotice = "请输入非零整数天数。"
		return
	}
	newDue := shiftPanelDate(task.DueAt, proj.TimeZone, days)
	if newDue == "" || task.Version != ws.timelineVersion {
		ws.timelineNotice = "任务已变更或时间无效，请重新选择。"
		return
	}
	payload := map[string]any{"projectId": proj.ProjectID, "nodeId": task.ID, "expectedVersion": task.Version, "expectedTimeZone": proj.TimeZone, "localDueAt": newDue}
	var plan map[string]any
	if ws.timelineMoveStart && task.PlannedStartAt != nil {
		v := shiftPanelDate(task.PlannedStartAt, proj.TimeZone, days)
		if v == "" {
			ws.timelineNotice = "计划开始时间无效。"
			return
		}
		plan = map[string]any{"projectId": proj.ProjectID, "nodeId": task.ID, "expectedTimeZone": proj.TimeZone, "localPlannedStartAt": v}
	}
	if ws.timelineShiftLat && len(collab.DownstreamTasks(proj.Nodes, proj.EffectiveEdges, task.ID)) > 0 {
		payload["shiftDownstreamGraphRevision"] = proj.GraphRevision
	}
	ws.timelineBusy = true
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		err := client.ExecuteCommand(ctx, "task.due.update", qwPaUUID(), payload, "", nil)
		// The server commits the deadline independently. Never retry that command on a failed plan update.
		dueSaved := err == nil
		if dueSaved && plan != nil {
			err = client.ExecuteCommand(ctx, "task.plan.update", qwPaUUID(), plan, "", nil)
		}
		a.update(func() {
			if n.gen != gen {
				return
			}
			ws.timelineBusy = false
			ws.timelineSel = ""
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				if dueSaved {
					ws.timelineNotice = "截止时间已更新，请单独核对计划开始：" + collab.DescribeError(err)
				} else {
					ws.timelineNotice = "请核对改期结果：" + collab.DescribeError(err)
				}
				return
			}
			ws.timelineNotice = "已更新截止时间。"
			if plan != nil {
				ws.timelineNotice = "已更新计划开始和截止时间。"
			}
		})
	}()
}

func activeNodes(nodes []collab.ProjectTaskView) []collab.ProjectTaskView {
	out := make([]collab.ProjectTaskView, 0, len(nodes))
	for _, n := range nodes {
		if n.ArchivedAt == nil {
			out = append(out, n)
		}
	}
	return out
}

func collabTaskOverdue(t collab.ProjectTaskView, now time.Time) bool {
	if t.ArchivedAt != nil || t.DueAt == nil || (t.State == "Done" && !t.CompletionStale) {
		return false
	}
	due, err := time.Parse(time.RFC3339Nano, *t.DueAt)
	if err != nil {
		due, err = time.Parse(time.RFC3339, *t.DueAt)
	}
	return err == nil && due.Before(now)
}

func collabTaskStateText(t collab.ProjectTaskView) string {
	if t.ArchivedAt != nil {
		return "已归档"
	}
	switch t.State {
	case "Done":
		if t.CompletionStale {
			return "待重新验证"
		}
		return "已完成"
	case "InReview":
		if t.AwaitingUpstream {
			return "待审核 · 暂不可通过"
		}
		return "待审核"
	case "InProgress":
		return "进行中"
	case "Ready":
		return "待开始"
	default:
		return "未解锁"
	}
}

func collabOrderTasks(tasks []collab.ProjectTaskView, edges []collab.ProjectEdgeView) []collab.ProjectTaskView {
	byID := make(map[string]collab.ProjectTaskView, len(tasks))
	waiting := make(map[string]int, len(tasks))
	next := make(map[string][]string, len(tasks))
	for _, t := range tasks {
		byID[t.ID] = t
		waiting[t.ID] = 0
	}
	for _, e := range edges {
		if _, ok1 := byID[e.FromNodeID]; !ok1 {
			continue
		}
		if _, ok2 := byID[e.ToNodeID]; !ok2 {
			continue
		}
		waiting[e.ToNodeID]++
		next[e.FromNodeID] = append(next[e.FromNodeID], e.ToNodeID)
	}
	startKey := func(t collab.ProjectTaskView) string {
		for _, p := range []*string{t.PlannedStartAt, t.EffectiveOpenAt, t.StartedAt, t.DueAt} {
			if p != nil && *p != "" {
				return *p
			}
		}
		return "9999-99-99"
	}
	ready := []collab.ProjectTaskView{}
	for _, t := range tasks {
		if waiting[t.ID] == 0 {
			ready = append(ready, t)
		}
	}
	var out []collab.ProjectTaskView
	for len(ready) > 0 {
		slices.SortFunc(ready, func(a, b collab.ProjectTaskView) int {
			if c := cmp.Compare(startKey(a), startKey(b)); c != 0 {
				return c
			}
			return cmp.Compare(a.Title, b.Title)
		})
		cur := ready[0]
		ready = ready[1:]
		out = append(out, cur)
		for _, nid := range next[cur.ID] {
			waiting[nid]--
			if waiting[nid] == 0 {
				ready = append(ready, byID[nid])
			}
		}
	}
	if len(out) != len(tasks) {
		out = slices.Clone(tasks)
		slices.SortFunc(out, func(a, b collab.ProjectTaskView) int { return cmp.Compare(a.Title, b.Title) })
	}
	return out
}

type trendDay struct {
	day                    string
	planned, started, done int
}

func collabTrendDays(tasks []collab.ProjectTaskView, tz string, now time.Time) []trendDay {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.UTC
	}
	parseDay := func(raw *string) string {
		if raw == nil || *raw == "" {
			return ""
		}
		t, err := time.Parse(time.RFC3339Nano, *raw)
		if err != nil {
			t, err = time.Parse(time.RFC3339, *raw)
		}
		if err != nil {
			return ""
		}
		return t.In(loc).Format("2006-01-02")
	}
	daySet := map[string]bool{}
	for _, t := range tasks {
		for _, p := range []*string{t.DueAt, t.StartedAt, t.CompletedAt} {
			if d := parseDay(p); d != "" {
				daySet[d] = true
			}
		}
	}
	if len(daySet) == 0 {
		return nil
	}
	daySet[now.In(loc).Format("2006-01-02")] = true
	days := make([]string, 0, len(daySet))
	for d := range daySet {
		days = append(days, d)
	}
	slices.Sort(days)
	out := make([]trendDay, 0, len(days))
	for _, d := range days {
		row := trendDay{day: d}
		for _, t := range tasks {
			if pd := parseDay(t.DueAt); pd != "" && pd <= d {
				row.planned++
			}
			if sd := parseDay(t.StartedAt); sd != "" && sd <= d {
				row.started++
			}
			if cd := parseDay(t.CompletedAt); cd != "" && cd <= d && t.State == "Done" && !t.CompletionStale {
				row.done++
			}
		}
		out = append(out, row)
	}
	return out
}

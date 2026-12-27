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

	ui.Row(c.Key("proj-head")).Shrink(0).FillWidth().AlignItems(ui.Center).Gap(12).Wrap().Children(func() {
		ui.Column(c).Grow(1).MinWidth(220).Gap(6).Children(func() {
			ui.Row(c).Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
				ui.Text(c, proj.Name).FontSize(22).FontWeight(660).TextColor(cp.ink)
				if proj.ArchivedAt != nil {
					cpTagPill(c, cp, "locked", "已归档 · 只读")
				}
			})
			ui.Row(c).Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
				cpProgressBar(c, cp, proj.Progress.EffectiveDone, proj.Progress.ActiveTasks, 120)
				ui.Text(c, fmt.Sprintf("可见进度：%d / %d 有效完成 · 时区：%s", proj.Progress.EffectiveDone, proj.Progress.ActiveTasks, proj.TimeZone)).FontSize(12.5).TextColor(cp.muted)
			})
		})
		ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
			cpStatusPill(c, cp, syncTone, fmt.Sprintf("%s · #%d", collabSyncPhaseText(st.Phase), proj.Seq))
			curTaskVer := ""
			if cur.TaskID != "" {
				for _, n := range proj.Nodes {
					if n.ID == cur.TaskID {
						curTaskVer = strconv.FormatInt(int64(n.Version), 10)
						break
					}
				}
			}
			if !webBuild && a.collab.gitea != "" && mgBtn(c.Key("proj-open-repo"), p, btnOpt{V: btnOutline, Label: "浏览项目仓库", Icon: cpIcGitBranch, Sm: true, Disabled: st.Phase != collab.SyncLive}).Clicked() {
				a.collabOpenNativeCode(proj.ProjectID, cur.TaskID, curTaskVer, "")
			}
			if !webBuild && collabGitHubHostsText() != "" && mgBtn(c.Key("proj-open-gh"), p, btnOpt{V: btnOutline, Label: "GitHub 只读 PR", Icon: cpIcGitPullRequest, Sm: true, Disabled: st.Phase != collab.SyncLive}).Clicked() {
				a.collabOpenNativeGitHub(proj.ProjectID, cur.TaskID, curTaskVer, "", "", "")
			}
			if mgBtn(c.Key("proj-link-ws"), p, btnOpt{V: btnOutline, Label: "关联本地工作区", Icon: cpIcFolder, Sm: true, Disabled: st.Phase != collab.SyncLive}).Clicked() {
				a.collabOpenLocalWorkspaceLink(proj.ProjectID, cur.TaskID)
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
		{id: "timeline", label: "时间线", icon: cpIcCalendarRange},
		{id: "tasks", label: "任务列表", icon: cpIcList},
		{id: "knowledge", label: "知识库", icon: cpIcLibrary},
		{id: "contributions", label: "贡献统计", icon: cpIcUsers},
		{id: "settings", label: "项目设置", icon: icSettings},
	}
	if proj.Capabilities.Audit.CanView {
		tabs = append(tabs, cpSegItem{id: "audit", label: "项目审计", icon: cpIcScrollText})
	}
	ui.Row(c.Key("proj-tabs")).Shrink(0).FillWidth().Padding(5, 6).Radius(12).Background(cp.surface).Border(1, cp.line).Children(func() {
		cpSegTabs(c, cp, "ptab", tabs, cur.Tab, func(nextTab string) {
			if cur.Tab != nextTab {
				next := *cur
				next.Tab = nextTab
				next.ScrollY = 0
				a.collabNavTo(next)
			}
		})
	})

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
		a.collabProjectCanvas(c, p, proj, cur, button)
	case "settings":
		a.collabProjectSettingsView(c, p, proj, cur, button)
	case "audit":
		a.collabAuditPane(c, p, proj.ProjectID, proj.Capabilities.Audit, button)
	}
}

func (a *App) collabProjectOverview(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, button func(string, string, btnVariant, bool) bool) {
	ws := &a.collab.native.ws
	now := time.Now()
	active := activeNodes(proj.Nodes)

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
	cp := a.collabTheme(p)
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
			for _, r := range rows {
				ui.Text(c, fmt.Sprintf("%s · 计划 %d · 已开工 %d · 已完成 %d", r.day, r.planned, r.started, r.done)).TextColor(p.MutedForeground)
			}
		}
	})

	// 4. Project description.
	canEditDesc := proj.Capabilities.CanEditDescription != nil && *proj.Capabilities.CanEditDescription
	ui.Column(c.Key("ov-desc")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "项目说明").FontWeight(600).TextColor(p.Foreground).Grow(1)
			if canEditDesc && ws.desc != nil && !ws.descEditing && button("desc-edit", "编辑说明", btnOutline, ws.descBusy) {
				ws.descEditing = true
				ws.descDraft = ws.desc.Text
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
			g3Textarea(c.Key("desc-ta"), p, &ws.descDraft, "介绍项目的目标、分工和约定", 6).FillWidth()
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
				if button("desc-save", "保存说明", btnPrimary, ws.descBusy) {
					a.collabSaveDescription(proj.ProjectID, nil)
				}
				if button("desc-cancel", "取消", btnGhost, ws.descBusy) {
					ws.descEditing = false
					ws.descConflict = nil
				}
			})
		default:
			if ws.desc.Text == "" {
				ui.Text(c, "还没有项目说明。").TextColor(p.MutedForeground)
			} else {
				ui.Text(c, ws.desc.Text).TextColor(p.Foreground).Wrap()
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
	canPubAnn := proj.Capabilities.CanPublishAnnouncements != nil && *proj.Capabilities.CanPublishAnnouncements
	ui.Column(c.Key("ov-ann")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, "项目公告").FontWeight(600).TextColor(p.Foreground).Grow(1)
			if canPubAnn && button("pann-new", "发布新公告", btnOutline, ws.projAnnBusy) {
				ws.projAnnComposing = !ws.projAnnComposing
			}
		})
		if ws.projAnnErr != "" {
			ui.Text(c, ws.projAnnErr).TextColor(p.Destructive)
		}
		if ws.projAnnComposing && canPubAnn {
			artGInput(c.Key("pann-title"), p, &ws.projAnnTitle, "公告标题", 32).FillWidth()
			g3Textarea(c.Key("pann-body"), p, &ws.projAnnBody, "公告内容", 4).FillWidth()
			if button("pann-send", "确认发布", btnPrimary, ws.projAnnBusy) {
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
					ui.Text(c, ann.Title).FontWeight(500).TextColor(p.Foreground).Grow(1)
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
				ui.Text(c, author+" · "+ann.CreatedAt).TextColor(p.MutedForeground)
				ui.Text(c, ann.Body).TextColor(p.Foreground).Wrap()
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
}

func (a *App) collabProjectTimeline(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, cur *collabNavEntry, button func(string, string, btnVariant, bool) bool) {
	ws := &a.collab.native.ws
	ordered := collabOrderTasks(activeNodes(proj.Nodes), proj.EffectiveEdges)
	now := time.Now()
	ui.Column(c.Key("tl-card")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Text(c, "时间线（按依赖顺序 · "+proj.TimeZone+"）").FontWeight(600).TextColor(p.Foreground)
		if ws.timelineNotice != "" {
			ui.Text(c, ws.timelineNotice).TextColor(p.MutedForeground)
		}
		if len(ordered) == 0 {
			ui.Text(c, "暂无活动任务。").TextColor(p.MutedForeground)
			return
		}
		canShift := proj.Capabilities.CanSetInitialDue && proj.ArchivedAt == nil
		for _, t := range ordered {
			task := t
			prefix := ""
			if task.Milestone {
				prefix = "◆ "
			}
			span := "未排期"
			if task.PlannedStartAt != nil || task.DueAt != nil {
				ps, pd := "—", "—"
				if task.PlannedStartAt != nil {
					ps = *task.PlannedStartAt
				}
				if task.DueAt != nil {
					pd = *task.DueAt
				}
				span = fmt.Sprintf("计划 %s → %s", ps, pd)
			}
			overdue := ""
			if collabTaskOverdue(task, now) {
				overdue = " · 已逾期"
			}
			ui.Row(c.Key("tl-"+task.ID)).Padding(8).Gap(8).Radius(swCardRadius).Border(1, p.Border).AlignItems(ui.Center).Children(func() {
				ui.Column(c).Grow(1).Gap(2).Children(func() {
					ui.Text(c, prefix+task.Title+" · "+collabTaskStateText(task)+overdue).FontWeight(500).TextColor(p.Foreground)
					ui.Text(c, span).TextColor(p.MutedForeground)
				})
				if button("tl-open-"+task.ID, "查看任务", btnOutline, false) {
					next := *cur
					next.Tab = "tasks"
					next.TaskID = task.ID
					a.collabNavTo(next)
				}
				if canShift && task.DueAt != nil && (task.State != "Done" || task.CompletionStale) && button("tl-shift-"+task.ID, "改期", btnGhost, false) {
					ws.timelineSel = task.ID
					ws.timelineShiftDays = "1"
				}
			})
			if ws.timelineSel == task.ID && canShift && task.DueAt != nil {
				ui.Row(c.Key("tl-edit-" + task.ID)).Padding(8).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "顺延天数（负数提前）").TextColor(p.MutedForeground)
					artGInput(c.Key("tl-days"), p, &ws.timelineShiftDays, "1", 30).Width(70)
					if button("tl-ok", "确认改期", btnPrimary, ws.timelineBusy) {
						a.collabRescheduleTask(proj, task)
					}
					if button("tl-cancel", "取消", btnGhost, false) {
						ws.timelineSel = ""
					}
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
		})
		cpSegTabs(c, cp, "tk-df", []cpSegItem{
			{id: "all", label: "全部截止"},
			{id: "overdue", label: "已逾期"},
			{id: "none", label: "无截止"},
		}, cur.DeadlineFilter, func(next string) {
			cur.DeadlineFilter = next
		})
		artGInput(c.Key("tk-search"), p, &cur.Search, "筛选任务标题…", 34).Grow(1).MinWidth(180)
		sortLbl := "按截止排序：关"
		if cur.SortByDue {
			sortLbl = "按截止排序：开"
		}
		if button("tk-sort", sortLbl, btnGhost, false) {
			cur.SortByDue = !cur.SortByDue
		}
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

	var found *collab.ProjectTaskView
	if cur.TaskID != "" {
		for i := range proj.Nodes {
			if proj.Nodes[i].ID == cur.TaskID {
				found = &proj.Nodes[i]
				break
			}
		}
		if found == nil {
			cpBanner(c, cp, "tk-missing", "danger", "", "所选任务不存在或已无权查看。", nil)
			cur.TaskID = ""
		}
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
					ui.Row(c.Key("tkr-"+task.ID)).FillWidth().Padding(cp.rowPadY(), 12).Gap(10).Radius(8).
						Background(rowBg).AlignItems(ui.Center).Children(func() {
						ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
							title := task.Title
							if task.Milestone {
								title = "◆ " + title
							}
							ui.Text(c, title).FontSize(13.5).FontWeight(580).TextColor(cp.ink).MaxLines(1)
							if task.DueAt != nil {
								ui.Text(c, "截止 "+*task.DueAt).FontSize(12).TextColor(cp.muted)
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
						if button("tksel-"+task.ID, "详情", btnOutline, false) {
							cur.TaskID = task.ID
						}
					})
				}
			})
		})
		if found != nil {
			ui.Column(c.Key("tk-drawer-col")).Width(390).Shrink(0).Children(func() {
				a.collabTaskDrawer(c, p, proj, cur, found, button)
			})
		}
	})
}

func (a *App) collabProjectKnowledge(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, cur *collabNavEntry, button func(string, string, btnVariant, bool) bool) {
	ws := &a.collab.native.ws
	ui.Column(c.Key("kn-card")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Text(c, "项目知识库").FontWeight(600).TextColor(p.Foreground)
		artGInput(c.Key("kn-search"), p, &cur.Search, "搜索节点或文件名…", 32).FillWidth()
		if ws.knowErr != "" {
			ui.Text(c, ws.knowErr).TextColor(p.Destructive)
		}
		if ws.know == nil {
			ui.Text(c, "正在读取知识库文件…").TextColor(p.MutedForeground)
			return
		}
		// Read-only bound Gitea repository browser.
		if ws.know.RepositoryURL != nil && *ws.know.RepositoryURL != "" {
			tgl := "展开 Gitea 仓库文件（默认分支 · 只读）"
			if ws.knowGiteaOpen {
				tgl = "收起 Gitea 仓库文件"
			}
			if button("kn-gt-tgl", tgl, btnGhost, false) {
				ws.knowGiteaOpen = !ws.knowGiteaOpen
				if ws.knowGiteaOpen && ws.knowGiteaData == nil {
					a.collabLoadGiteaPaths(proj.ProjectID, ws.knowGiteaDir, ws.knowGiteaPrefix)
				}
			}
			if ws.knowGiteaOpen {
				ui.Column(c.Key("kn-gt-box")).Padding(10).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, "目录：/"+ws.knowGiteaDir).TextColor(p.MutedForeground).Grow(1)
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
								if button("gtdir-"+entry.Path, "📁 "+entry.Path, btnGhost, false) {
									ws.knowGiteaDir = entry.Path + "/"
									ws.knowGiteaPrefix = ""
									a.collabLoadGiteaPaths(proj.ProjectID, ws.knowGiteaDir, "")
								}
							} else {
								ui.Text(c, "📄 "+entry.Path).TextColor(p.Foreground)
							}
						}
					}
				})
			}
		}

		// Group files by visible node: latest per filename vs history.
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
			ui.Text(c, "还没有可查看的节点文件。").TextColor(p.MutedForeground)
		}
		for _, g := range groups {
			grp := g
			ui.Column(c.Key("kng-"+grp.node.ID)).Padding(10).Gap(4).Radius(swCardRadius).Border(1, p.Border).Children(func() {
				if button("knn-"+grp.node.ID, grp.node.Title+" · "+collabTaskStateText(grp.node), btnGhost, false) {
					next := *cur
					next.Tab = "tasks"
					next.TaskID = grp.node.ID
					a.collabNavTo(next)
				}
				for _, fname := range grp.order {
					item := grp.latest[fname]
					if button("knf-"+item.File.FileID, fmt.Sprintf("%s（%d B · %s）", item.File.Name, item.File.Size, item.Source), btnOutline, false) {
						a.collabDownloadAttachment(proj.ProjectID, item.File)
					}
				}
				if len(grp.history) > 0 {
					ui.Text(c, fmt.Sprintf("历史版本（%d）", len(grp.history))).TextColor(p.MutedForeground)
					for _, h := range grp.history {
						item := h
						if button("knh-"+item.File.FileID, fmt.Sprintf("%s（历史 · %d B · %s）", item.File.Name, item.File.Size, item.UploadedAt), btnGhost, false) {
							a.collabDownloadAttachment(proj.ProjectID, item.File)
						}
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
	slices.SortFunc(ordered, func(a, b *contribRow) int {
		if c := cmp.Compare(b.minutes, a.minutes); c != 0 {
			return c
		}
		if c := cmp.Compare(b.done, a.done); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})
	ui.Column(c.Key("ct-card")).Padding(14).Gap(8).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Text(c, "贡献统计").FontWeight(600).TextColor(p.Foreground)
		if len(ordered) == 0 {
			ui.Text(c, "项目里还没有成员。").TextColor(p.MutedForeground)
			return
		}
		for _, r := range ordered {
			share := "0%"
			if totalMin > 0 {
				share = fmt.Sprintf("%d%%", (r.minutes*100)/totalMin)
			}
			ui.Text(c, fmt.Sprintf("%s · 工时 %d 分钟（%s）· 完成 %d · 未完成 %d · 逾期 %d", r.name, r.minutes, share, r.done, r.open, r.overdue)).TextColor(p.Foreground)
		}
		ui.Text(c, fmt.Sprintf("全组共登记 %d 分钟。", totalMin)).TextColor(p.MutedForeground)
	})
}

func (a *App) collabProjectSettingsSummary(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection) {
	ui.Column(c.Key("st-card")).Padding(14).Gap(6).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Text(c, "项目设置（完整成员/角色/归档/预览管理将于 P9-05 接入）").FontWeight(600).TextColor(p.Foreground)
		ui.Text(c, "项目时区："+proj.TimeZone).TextColor(p.Foreground)
		ui.Text(c, fmt.Sprintf("成员 %d 人 · 角色 %d 个 · 模块 %d 个", len(proj.AssignableMembers), len(proj.Roles), len(proj.Modules))).TextColor(p.MutedForeground)
	})
}

func (a *App) collabSaveDescription(projectID string, overwrite *collab.ReadmeConflict) {
	n := &a.collab.native
	ws := &n.ws
	if n.session == nil || ws.desc == nil || ws.descBusy {
		return
	}
	ws.descBusy = true
	ws.descNotice = ""
	gen, client := n.gen, n.session.Client
	rev := ws.desc.Revision
	text := strings.TrimSpace(ws.descDraft)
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
			err := client.ExecuteCommand(ctx, "project.description.set", qwPaUUID(), map[string]any{
				"projectId":        projectID,
				"expectedRevision": rev,
				"description":      text,
			}, "", &receipt)
			if err != nil {
				a.update(func() {
					if n.gen != gen {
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
					if n.gen != gen {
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
			if n.gen != gen {
				return
			}
			ws.descBusy = false
			ws.descEditing = false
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
	if n.session == nil || ws.projAnnBusy || title == "" || body == "" {
		return
	}
	ws.projAnnBusy = true
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		err := client.ExecuteCommand(ctx, "project.announcement.publish", qwPaUUID(), map[string]any{
			"projectId": projectID,
			"title":     title,
			"body":      body,
		}, "", nil)
		a.update(func() {
			if n.gen != gen {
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
	loc, lerr := time.LoadLocation(proj.TimeZone)
	if lerr != nil {
		loc = time.UTC
	}
	dueTime, derr := time.Parse(time.RFC3339Nano, *task.DueAt)
	if derr != nil {
		dueTime, derr = time.Parse(time.RFC3339, *task.DueAt)
	}
	if derr != nil {
		ws.timelineNotice = "无法解析当前截止时间。"
		return
	}
	newDue := dueTime.In(loc).AddDate(0, 0, days).Format("2006-01-02T15:04")
	ws.timelineBusy = true
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		err := client.ExecuteCommand(ctx, "task.due.update", qwPaUUID(), map[string]any{
			"projectId":        proj.ProjectID,
			"nodeId":           task.ID,
			"expectedVersion":  task.Version,
			"expectedTimeZone": proj.TimeZone,
			"localDueAt":       newDue,
		}, "", nil)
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
				ws.timelineNotice = "改期失败：" + err.Error()
				return
			}
			ws.timelineNotice = "已更新截止时间。"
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

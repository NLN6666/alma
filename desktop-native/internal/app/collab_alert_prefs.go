package app

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

const collabAlertPrefPrefix = "collab.desktop-alerts."

type collabAlertPrefs struct {
	Disabled      bool            `json:"disabled,omitempty"`
	MutedProjects map[string]bool `json:"mutedProjects,omitempty"`
	MutedKinds    map[string]bool `json:"mutedKinds,omitempty"`

	key          string
	panel        string
	user         string
	open         bool
	tab          string
	projectQuery string
}

func (a *App) collabLocalAlertPrefs() *collabAlertPrefs {
	if webBuild || !a.collab.hasActiveSession() {
		return nil
	}
	n := &a.collab.native
	panel, userID := n.session.Base, n.session.Session.UserID
	prefs := &n.ws.alertPrefs
	if prefs.key != "" && prefs.panel == panel && prefs.user == userID {
		return prefs
	}
	scope := collabSessionKey(panel, userID)
	base, user, _ := strings.Cut(scope, "\x00")
	if base == "" || user == "" {
		return nil
	}
	key := collabAlertPrefPrefix + scope
	if prefs.key != key {
		var saved collabAlertPrefs
		if !artPrefGet(key, &saved) {
			saved = collabAlertPrefs{}
		}
		saved.key = key
		*prefs = saved
	}
	prefs.panel, prefs.user = panel, userID
	return prefs
}

func (prefs *collabAlertPrefs) save() {
	if !prefs.Disabled && len(prefs.MutedProjects) == 0 && len(prefs.MutedKinds) == 0 {
		artPrefDel(prefs.key)
	} else {
		artPrefSet(prefs.key, prefs)
	}
}

func (a *App) collabAlertAllowed(item collab.NotificationItem) bool {
	if item.Read {
		return false
	}
	prefs := a.collabLocalAlertPrefs()
	return prefs != nil && !prefs.Disabled &&
		(item.ProjectID == "" || !prefs.MutedProjects[item.ProjectID]) &&
		!prefs.MutedKinds[collabAlertKind(item.Kind)]
}

var collabAlertKinds = [...]string{
	"task.assigned",
	"task.ready",
	"task.reviewed",
	"task.upstream.restored",
	"task.revalidation.result",
	"task.due.reminder",
	"task.due.overdue",
	"task.mentioned",
	"task.nudged",
	"task.signoff.requested",
	"task.rule.ready",
	"task.rule.submitted",
	"task.rule.approved",
	"task.rule.rejected",
	"project.announcement",
	"project.announcement.mentioned",
	"project.description.mentioned",
	"site.announcement",
}

// Unknown kinds still have a setting, matching the center's generic label.
func collabAlertKind(kind string) string {
	for _, known := range collabAlertKinds {
		if kind == known {
			return kind
		}
	}
	return ""
}

func collabAlertKindLabel(kind string) string {
	switch kind {
	case "task.reviewed":
		return "任务审核结果"
	case "task.revalidation.result":
		return "重新验证结果"
	case "":
		return "其他任务动态"
	default:
		return collabNotifLabel(collab.NotificationItem{Kind: kind})
	}
}

func (a *App) collabAlertSettings(c *ui.Context, p *theme.Palette) {
	prefs := a.collabLocalAlertPrefs()
	if prefs == nil {
		return
	}
	cp := a.collabTheme(p)
	cpCard(c, cp, "collab-alert-settings", cp.cardPad(), func() {
		const title = "桌面提醒设置"
		if cpActionRowButton(c, cp, "alert-settings-toggle", title, func() {
			ui.Icon(c, cpIcBell).Size(16, 16).TextColor(cp.brand).Shrink(0)
			ui.Text(c, title).FontSize(14).FontWeight(640).TextColor(cp.ink).Grow(1)
			if prefs.Disabled {
				cpTagPill(c, cp, "locked", "已关闭")
			} else {
				cpTagPill(c, cp, "ready", "已开启")
			}
			arrow := siChevronDown
			if prefs.open {
				arrow = siChevronUp
			}
			ui.Icon(c, arrow).Size(14, 14).TextColor(cp.muted).Shrink(0)
		}) {
			prefs.open = !prefs.open
		}
		if !prefs.open {
			return
		}
		ui.Text(c, "仅对此设备上当前协作账号生效。关闭提醒不会影响通知中心或未读数。").
			FontSize(12.5).TextColor(cp.muted).Wrap()
		if collabAlertSwitch(c.Key("alert-master"), cp, "接收桌面提醒", !prefs.Disabled) {
			prefs.Disabled = !prefs.Disabled
			prefs.save()
		}
		active := prefs.tab
		if active == "" {
			active = "projects"
		}
		cpSegTabs(c, cp, "alert-scope", []cpSegItem{
			{id: "projects", label: "按项目"},
			{id: "kinds", label: "按类型"},
		}, active, func(tab string) { prefs.tab = tab })
		if active == "kinds" {
			for _, kind := range collabAlertKinds {
				prefs.renderKind(c, cp, kind)
			}
			prefs.renderKind(c, cp, "")
		} else {
			a.collabAlertProjectSettings(c, cp, prefs)
		}
	})
}

func (a *App) collabAlertProjectSettings(c *ui.Context, cp cpTheme, prefs *collabAlertPrefs) {
	n := &a.collab.native
	// The inbox can know about a newly joined project before the project list
	// next refreshes. Let its notices be muted without leaving this page.
	var inboxProjects []collab.ProjectSummary
	for _, item := range n.ws.notifPage.Items {
		if item.ProjectID == "" {
			continue
		}
		sameProject := func(p collab.ProjectSummary) bool { return p.ProjectID == item.ProjectID }
		if slices.ContainsFunc(n.projects, sameProject) || slices.ContainsFunc(inboxProjects, sameProject) {
			continue
		}
		name := item.ProjectName
		if name == "" {
			name = item.ProjectID
		}
		inboxProjects = append(inboxProjects, collab.ProjectSummary{ProjectID: item.ProjectID, Name: name})
	}
	total := len(n.projects) + len(inboxProjects)
	if total == 0 {
		message := "还没有可设置提醒的项目。"
		if n.projectsErr != "" {
			message = n.projectsErr
		} else if n.projectsAt.IsZero() {
			message = "正在读取项目…"
		}
		ui.Text(c, message).FontSize(12.5).TextColor(cp.muted).Wrap()
		return
	}
	if total > 5 || prefs.projectQuery != "" {
		artGInput(c.Key("alert-project-search"), cp.pal, &prefs.projectQuery, "搜索项目…", 34).FillWidth()
	}
	query := strings.ToLower(strings.TrimSpace(prefs.projectQuery))
	found := false
	row := func(project collab.ProjectSummary) {
		if query != "" && !strings.Contains(strings.ToLower(project.Name), query) {
			return
		}
		found = true
		id := project.ProjectID
		if collabAlertSwitch(c.Key("alert-project-"+id), cp, project.Name, !prefs.MutedProjects[id]) {
			collabAlertToggleMute(&prefs.MutedProjects, id)
			prefs.save()
		}
	}
	for _, project := range n.projects {
		row(project)
	}
	for _, project := range inboxProjects {
		row(project)
	}
	if !found {
		ui.Text(c, "没有匹配的项目。").FontSize(12.5).TextColor(cp.muted)
	}
}

func (prefs *collabAlertPrefs) renderKind(c *ui.Context, cp cpTheme, kind string) {
	if collabAlertSwitch(c.Key("alert-kind-"+kind), cp, collabAlertKindLabel(kind), !prefs.MutedKinds[kind]) {
		collabAlertToggleMute(&prefs.MutedKinds, kind)
		prefs.save()
	}
}

func collabAlertToggleMute(muted *map[string]bool, id string) {
	if (*muted)[id] {
		delete(*muted, id)
		return
	}
	if *muted == nil {
		*muted = make(map[string]bool)
	}
	(*muted)[id] = true
}

func collabAlertSwitch(c *ui.Context, cp cpTheme, label string, on bool) bool {
	clicked := false
	ui.Row(c).FillWidth().MinHeight(30).AlignItems(ui.Center).Gap(10).Children(func() {
		text := ui.Text(c, label).FontSize(13).TextColor(cp.ink).Grow(1).MinWidth(0).Wrap()
		b := ui.ButtonBase(c.Key("switch")).Label("切换：" + label).Shrink(0)
		switchIn(c, cp.pal, b, on)
		pressed := text.Clicked()
		clicked = b.Clicked() || pressed
	})
	return clicked
}

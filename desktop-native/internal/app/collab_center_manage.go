package app

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"

	"github.com/egoist/mygo/ui"
)

func (s *centerState) closeTeamManagement() {
	s.resources.repoManage.reset()
	s.resources.bindings = false
	s.resources.section = ""
	s.ui.confirm = ""
}

func (v centerControls) teamManagement(a *App, t centerTeam) {
	s, c, p := v.s, v.c, v.p
	u := &s.resources
	ui.Row(c.Key("manage-title")).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Text(c, centerL("teamManage", "Manage team")).FontWeight(650).FontSize(16).TextColor(p.Foreground).Grow(1)
		if u.section != "" && centerButton(c, p, "manage-back", centerL("manageBack", "Back"), btnGhost, false) {
			s.closeTeamManagement()
			u.bindings = true
		}
		if mgBtn(c.Key("manage-close"), p, btnOpt{V: btnGhost, Icon: cpIcX, IconOnly: true, Sm: true, Label: centerL("manageClose", "Close team settings")}).Clicked() {
			s.closeTeamManagement()
		}
	})
	if !u.bindings {
		return
	}
	switch u.section {
	case "projects":
		v.projectBindings(a, t)
	case "host":
		v.teamHost(a, t)
	case "members":
		v.teamMembers(t)
	case "access":
		v.botAccess(a, t)
	default:
		centerHint(c, p, t.Name)
		row := func(key string, icon *ui.SVG, label, detail string) {
			if v.option("manage-"+key, icon, label, label, detail, false, false) {
				u.section = key
				s.ui.confirm = ""
			}
		}
		row("projects", cpIcFolder, centerL("manageProjects", "Projects and repositories"), a.roomProjectName(t.defaultProject(s.project)))
		centerDivider(c, p, "manage-devices")
		device := s.name
		if device == "" {
			device = v.device(s.view.Device)
		}
		if s.connected {
			device += " · " + centerL("deviceHereOnline", "This device is online")
		} else {
			device += " · " + centerL("deviceHereOffline", "This device is offline")
		}
		state := centerL("hostOffline", "Bot host offline")
		if g := a.collab.clusters[s.project]; g != nil && g.online() && g.policy != nil && g.view.User == s.view.User {
			state = centerL("hostOnline", "Bot host online") + " · " + g.policy.policy.Model
		}
		row("host", cpIcMonitor, centerL("manageHost", "My device, models and Bots"), device+"\n"+state)
		row("access", cpIcShield, centerL("manageAccess", "Bot tools and project access"), centerL("accessSummary", "Choose what my Bots can read and where I can post drafts."))
		centerDivider(c, p, "manage-people")
		row("members", cpIcUsers, centerL("managePeople", "Members and permissions"), centerL("seatCount", "Member devices: {{count}}", "count", strconv.Itoa(len(t.Members))))
	}
}

// Restrictions narrow existing per-call approvals. An edit retires the old
// snapshot, including any comment preview still holding its publish guard.
type centerBotGrants struct {
	ctx     context.Context
	cancel  context.CancelFunc
	key     string
	policy  *clusterPolicy
	blocked map[string]bool
}

func (s *centerState) botGrants(t centerTeam, policy *clusterPolicy, slug string) *centerBotGrants {
	u := &s.resources
	if old := u.grants[slug]; old != nil {
		if old.policy == policy {
			return old
		}
		old.cancel()
	}
	if u.grants == nil {
		u.grants = make(map[string]*centerBotGrants)
	}
	p := policy.policy
	key := "alma.center.botAccess." + linkDigest(s.binding.Scope, s.view.Device, t.ID, t.Generation, p.BotID, p.RoomID, slug)
	blocked := make(map[string]bool)
	if raw, ok := cvLocalGet(key); ok && (json.Unmarshal([]byte(raw), &blocked) != nil || blocked == nil) {
		blocked = map[string]bool{"run": true}
	}
	ctx, cancel := context.WithCancel(u.ctx)
	g := &centerBotGrants{ctx: ctx, cancel: cancel, key: key, policy: policy, blocked: blocked}
	u.grants[slug] = g
	return g
}

func (g *centerBotGrants) allows(key string) bool {
	return g != nil && g.ctx.Err() == nil && !g.blocked[key]
}

func (j centerBotRun) allowedInputs() bool {
	g := j.grants
	if !g.allows("run") || !g.allows("project:"+j.reader.home) {
		return false
	}
	for _, x := range j.inputRefs() {
		if !g.allows("project:" + x.Project) {
			return false
		}
		var tool string
		switch x.Kind {
		case "bot", "member", "everyone":
			continue
		case "message":
			tool = "messages"
		case "project", "node":
			tool = "tasks"
		case "file", "knowledge":
			tool = "files"
		case "pr", "commit", "issue", "code", "folder", "lines":
			tool = "repo"
		default:
			return false
		}
		if !g.allows(tool) {
			return false
		}
	}
	return true
}

func (s *centerState) toggleBotGrant(slug string, g *centerBotGrants, key string) {
	blocked := maps.Clone(g.blocked)
	if blocked[key] {
		delete(blocked, key)
	} else {
		blocked[key] = true
	}
	raw, _ := json.Marshal(blocked)
	cvLocalSet(g.key, string(raw))
	g.cancel()
	delete(s.resources.grants, slug)
	if b := &s.resources.bots; b.job != nil && b.job.grants == g {
		b.close()
	}
}

func (v centerControls) botAccess(a *App, t centerTeam) {
	s, c, p := v.s, v.c, v.p
	centerHeading(c, p, centerL("manageAccess", "Bot tools and project access"))
	centerHint(c, p, centerL("accessHelp", "Only in this team, on this device. Each model call and post still needs approval. Private chats, shell and personal tools stay off."))
	r := a.centerReader(s, t)
	g := a.collab.clusters[s.project]
	found := false
	for _, bot := range r.botCatalog() {
		if bot.Device != r.cluster.selfSeat() || g == nil || g.policy == nil {
			continue
		}
		found = true
		grants := s.botGrants(t, g.policy, bot.ID)
		centerDivider(c, p, "bot-"+bot.ID)
		centerHeading(c, p, "@"+bot.ID)
		check := func(key, label string) {
			if sCheckbox(c.Key(bot.ID+":"+key), p, label, !grants.blocked[key], false) && a.centerCurrent(s, t) {
				s.toggleBotGrant(bot.ID, grants, key)
			}
		}
		check("run", centerL("accessRun", "Draft replies when mentioned"))
		check("messages", centerL("accessMessages", "Read quoted team messages"))
		check("tasks", centerL("accessTasks", "Read projects and tasks"))
		check("files", centerL("accessFiles", "Read files and knowledge"))
		check("repo", centerL("accessRepo", "Read code, issues and PRs"))
		check("post", centerL("accessPost", "Post reviewed team replies"))
		check("comment", centerL("accessComment", "Comment on tasks and Gitea PRs"))
		centerHint(c, p, centerL("accessProjects", "Allowed projects · the host project is required to draft."))
		for _, id := range t.projects(s.project) {
			check("project:"+id, a.roomProjectName(id))
		}
	}
	if !found && v.button("setup-host", centerL("connectHost", "Connect a personal Bot"), btnOutline, false) {
		s.resources.section = "host"
	}
}

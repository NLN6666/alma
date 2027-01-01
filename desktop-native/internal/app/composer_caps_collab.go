package app

import (
	"runtime"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// The picker can describe the saved association, but it must not mint a
// grant or verify remote permissions. Read local storage once per opening
// (or when the account/server/owner changes), not on each rendered frame.
type cmpCapsLinkCache struct {
	client                   *api.Client
	panel, user, thread, key string
	book                     linkBook
}

func (a *App) cmpRefreshCapsLinks(thread string) {
	cache := &a.cmp.capsLinks
	user := a.collab.activeUserID()
	client, panel := a.client, a.collab.panel
	if webBuild || thread == "" || user == "" || client == nil || a.collab.native.session.Client == nil {
		*cache = cmpCapsLinkCache{}
		return
	}
	if cache.client == client && cache.panel == panel && cache.user == user && cache.thread == thread {
		return
	}
	*cache = cmpCapsLinkCache{client: client, panel: panel, user: user, thread: thread, key: a.linkKey()}
	if cache.key != "" {
		// On a read failure there is no usable saved association.
		cache.book, _ = readLinks(cache.key)
	}
}

type cmpCollabScope uint8

const (
	cmpCollabUnlinked cmpCollabScope = iota
	cmpCollabTask
	cmpCollabWorkspace
)

type cmpCollabPicker struct {
	scope         cmpCollabScope
	hint          string
	signIn        bool
	taskAccess    bool
	access        panelAccess
	catalog, sent []string
	sentKnown     bool
}

func (a *App) cmpCollabPickerStatus(key string, sel cmpSel) cmpCollabPicker {
	s := &a.collab
	cache := &a.cmp.capsLinks
	var res cmpCollabPicker
	agent := a.panelAgentConfig()
	t := a.threadByID(key)
	var edge localChat
	var binding localBinding
	if cache.key != "" && cache.client == a.client && cache.panel == s.panel &&
		cache.user == s.activeUserID() && cache.thread == key &&
		t != nil && !t.IsIncognito && t.WorkspaceID != nil {
		edge = cache.book.Chats[key]
		if edge.Task == "" {
			if root := a.threadProjectWS(key); root != nil {
				edge = localChat{Root: root.ID, Workspace: *t.WorkspaceID}
			}
		}
		binding = cache.book.Roots[edge.Root]
		if edge.Workspace != "" && edge.Workspace == *t.WorkspaceID && binding.Project != "" {
			res.scope = cmpCollabWorkspace
			if edge.Task != "" {
				res.scope = cmpCollabTask
			}
		}
	}
	switch {
	case !agent.native:
		res.hint = i18n.T("chat.tools.collab.disabled", "Native collaboration is off. Turn it on in Settings → General → Models.")
	case !s.hasActiveSession() || s.activeUserID() == "" || s.native.session.Client == nil:
		res.hint = i18n.T("chat.tools.collab.signIn", "Sign in to the collaboration panel to use these tools.")
		res.signIn = runtime.GOOS == "windows"
	case a.client == nil || cache.key == "":
		res.hint = i18n.T("chat.tools.collab.local", "Native collaboration requires a local desktop connection.")
	case res.scope == cmpCollabUnlinked:
		res.hint = i18n.T("chat.tools.collab.unlinked", "Link this chat to a task or its workspace to a project.")
	case cache.book.panelReadBlocked(key):
		res.taskAccess = res.scope == cmpCollabTask && a.current == key
		res.hint = i18n.T("chat.tools.collab.linkOnly", "This chat is linked without agent access.")
	default:
		res.taskAccess = res.scope == cmpCollabTask && a.current == key
		if res.taskAccess {
			res.access = cache.book.panelTaskAccess(key)
		}
		automatic := sel.auto || allPanelTools(sel.ids)
		res.hint = i18n.T("chat.tools.collab.automatic", "Alma checks access and chooses tools when you send.")
		if !automatic {
			res.hint = i18n.T("chat.tools.collab.manual", "Use Auto or Select all to include collaboration on your next send.")
		} else if a.current != key {
			res.hint = i18n.T("chat.tools.collab.foreground", "Switch to this chat to use its collaboration tools.")
		}
		if g := s.grant; g != nil && g.key == cache.key && g.thread == key && a.current == key &&
			g.client == a.client && g.service == s.native.session.Client &&
			g.panel == s.panel && g.gitea == s.gitea && g.agent == agent &&
			g.revision == cache.book.Revision && g.edge == edge && g.binding == binding &&
			g.model == a.pickModelFor(key) && g.productionPanel() {
			if turn := g.turn.Load(); automatic && g.live(turn) {
				res.catalog = turn.tools
			}
			res.sent, res.sentKnown = a.panelWireStatus(key)
		}
	}
	return res
}

type cmpCollabTool struct {
	name  string
	scope cmpCollabScope
}

// Only the basic read/search examples are listed before a turn. Extra
// capabilities (including writes and Advisor) come from the actual grant.
var cmpCollabExamples = [...]cmpCollabTool{
	{"CollabContext", cmpCollabUnlinked}, // shared across scopes
	{"CollabRead", cmpCollabTask},
	{"CollabSearch", cmpCollabUnlinked},
	{"CollabReadWorkspace", cmpCollabUnlinked},
}

var cmpCollabTaskWrites = [...]struct {
	name     string
	selected func(panelAccess) bool
}{
	{"CollabStartTask", func(g panelAccess) bool { return g.start }},
	{"CollabComment", func(g panelAccess) bool { return g.comment }},
	{"CollabChecklist", func(g panelAccess) bool { return g.check }},
	{"CollabSubmit", func(g panelAccess) bool { return g.submit }},
}

func (s cmpCollabScope) label() string {
	switch s {
	case cmpCollabTask:
		return i18n.T("chat.tools.collab.task", "Task")
	case cmpCollabWorkspace:
		return i18n.T("chat.tools.collab.workspace", "Workspace")
	default:
		return i18n.T("chat.tools.collab.both", "Both scopes")
	}
}

func (r cmpCollabPicker) eachTool(visit func(string, cmpCollabScope)) {
	for _, t := range cmpCollabExamples {
		if r.scope == cmpCollabUnlinked || t.scope == cmpCollabUnlinked || t.scope == r.scope {
			if len(r.catalog) > 0 && !slices.Contains(r.catalog, t.name) {
				continue
			}
			scope := t.scope
			if r.scope != cmpCollabUnlinked {
				scope = r.scope
			}
			visit(t.name, scope)
		}
	}
	extra := func(names []string, skip []string) {
		for _, name := range names {
			if slices.Contains(skip, name) || slices.ContainsFunc(cmpCollabExamples[:], func(t cmpCollabTool) bool { return t.name == name }) {
				continue
			}
			visit(name, r.scope)
		}
	}
	extra(r.catalog, nil)
	extra(r.sent, r.catalog)
	if r.taskAccess && len(r.catalog) == 0 && !r.sentKnown {
		for _, tool := range cmpCollabTaskWrites {
			if tool.selected(r.access) {
				visit(tool.name, r.scope)
			}
		}
	}
}

func (a *App) cmpCollabToolGroup(c *ui.Context, p *theme.Palette, key string, sel cmpSel, q string, compact bool) {
	info := a.cmpCollabPickerStatus(key, sel)
	title := i18n.T("chat.tools.collab.title", "Native collaboration")
	groupMatch := q == "" || strings.Contains(strings.ToLower(title), q)
	matches := func(name string, scope cmpCollabScope) bool {
		return groupMatch || strings.Contains(strings.ToLower(name), q) || strings.Contains(strings.ToLower(scope.label()), q)
	}
	if !groupMatch {
		found := false
		info.eachTool(func(name string, scope cmpCollabScope) { found = found || matches(name, scope) })
		if !found {
			return
		}
	}
	group := ui.Column(c).Gap(4.875).Border(1, p.Border).Radius(radiusMd).Padding(6.5, 8.125)
	if compact {
		group.Margin(0, 0, 9.75, 0)
	} else {
		group.Margin(0, 6.5, 6.5, 13)
	}
	group.Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(4.875).Children(func() {
			ui.Icon(c, luFolderTree).Size(11.375, 11.375).TextColor(p.PopoverForeground).Shrink(0)
			ui.Text(c, title).FontSize(textSm).FontWeight(600).LineHeight(lhSm).TextColor(p.PopoverForeground).Wrap()
			if info.sentKnown {
				ui.Spacer(c)
				ui.Text(c, info.scope.label()).FontSize(textXs).LineHeight(lhXs).TextColor(p.MutedForeground).Wrap().Shrink(1)
			}
		})
		ui.Text(c, info.hint).FontSize(textXs).LineHeight(lhXs).TextColor(p.MutedForeground).Wrap()
		if info.signIn && cmpPillButton(c.Key("sign-in"), p, "outline", i18n.T("chat.tools.collab.open", "Open collaboration panel"), textXs, false).AlignSelf(ui.Start).Clicked() {
			a.cmp.capsP.open, a.cmp.capsPinned = false, false
			a.collab.shown = true // the same action as the Projects sidebar
		}
		if info.taskAccess {
			a.panelAccessButton(c.Key("task-access"), p, key)
		}
		if info.sentKnown {
			ui.Text(c, i18n.T("chat.tools.collab.latest", "Tool status in the latest Codex request:")).
				FontSize(textXs).LineHeight(lhXs).TextColor(p.MutedForeground).Wrap()
		} else if len(info.catalog) > 0 {
			ui.Text(c, i18n.T("chat.tools.collab.catalog", "Turn catalog, not confirmed sent:")).
				FontSize(textXs).LineHeight(lhXs).TextColor(p.MutedForeground).Wrap()
		}
		info.eachTool(func(name string, scope cmpCollabScope) {
			if !matches(name, scope) {
				return
			}
			status := scope.label()
			if info.sentKnown {
				status = i18n.T("chat.tools.collab.notSent", "Not sent")
				if slices.Contains(info.sent, name) {
					status = i18n.T("chat.tools.collab.sent", "Sent")
				}
			}
			ui.Row(c.Key(name)).AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(4.875).Children(func() {
				ui.Text(c, name).FontSize(textXs).LineHeight(lhXs).TextColor(p.PopoverForeground).Shrink(0)
				ui.Text(c, status).FontSize(textXs).LineHeight(lhXs).TextColor(p.MutedForeground).Wrap().Shrink(1)
			})
		})
	})
}

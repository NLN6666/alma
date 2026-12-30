package app

import (
	"reflect"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

const (
	settingsAdvisorsAnchor = "settings-general-advisors"
	advisorProfilesPath    = "advisors.profiles"
	advisorEnabledPath     = "advisors.enabled"
	advisorProfileLimit    = 8
	advisorNameLimit       = 64
	advisorRoleLimit       = 2000
)

var advisorBuiltinToolIDs = [...]string{"Read", "Grep", "Glob", "Bash", "Write", "Edit"}

type advisorSettings struct {
	generation int
	models     []api.Model
	draft      *advisorSettingsDraft
	deleteOpen bool
	deleteName string
	deletePres presence
}

type advisorSettingsDraft struct {
	id, name, model, originalModel, instructions string
	enabled, chat                                bool
	botIDs, tools                                []any
	original                                     map[string]any
	picker                                       modelPick
	mcp                                          []api.CmpMCPTool
	mcpLoading, mcpFailed                         bool
}

func advisorProfileID(raw any) string {
	p, _ := raw.(map[string]any)
	id, _ := p["id"].(string)
	return id
}

func advisorProfileIndex(profiles []any, id string) int {
	return slices.IndexFunc(profiles, func(p any) bool { return advisorProfileID(p) == id })
}

// Use JSON-shaped values so the settings window snapshots and compares them
// the same way as a settings tree read back from the server.
func (s *settingsWindow) storeAdvisorProfiles(profiles []any) {
	if s.raw(advisorEnabledPath) == nil {
		s.set(advisorEnabledPath, false)
	}
	s.set(advisorProfilesPath, profiles)
}

func (a *App) settingsAdvisors(c *ui.Context, p *theme.Palette) {
	T := i18n.T
	s := &a.sw
	st := pageState[advisorSettings](s, settingsAdvisorsAnchor)
	if st.generation != a.modelsGen {
		st.generation = a.modelsGen
		st.models = st.models[:0]
		for _, m := range a.models {
			if collabAdvisorEligible(m) {
				st.models = append(st.models, m)
			}
		}
	}
	profiles, _ := s.raw(advisorProfilesPath).([]any)
	sGroup(c.Key("automatic-advisors"), p, T("settings.advisors.title", "Automatic Advisors"), func() {
		title := T("settings.advisors.enable", "Enable automatic reviews")
		a2Mark(c, p, settingsAdvisorsAnchor, sRowOf(c.Key("enabled"), p, sRowSpec{
			title: title,
			desc: T("settings.advisors.summary", "After an eligible reply, Alma automatically sends the current visible question and answer to each selected Advisor model. External providers receive that text. Advice can trigger one revision of the same reply."),
			control: func() {
				on := s.raw(advisorEnabledPath) == true
				if sSwitch(c, p, title, on) {
					if profiles == nil {
						s.set(advisorProfilesPath, []any{})
					}
					s.set(advisorEnabledPath, !on)
				}
			},
			below: func() {
				sDesc(c, p, T("settings.advisors.separate", "Herdr chats are excluded. PR review has separate settings."), 0)
			},
		}))

		if d := st.draft; d != nil {
			a.settingsAdvisorEditor(c.Key("editor"), p, st, d, profiles)
			return
		}
		atLimit := len(profiles) >= advisorProfileLimit
		desc := T("settings.advisors.empty", "Add a reviewer and choose which chats or Bots it can review.")
		if atLimit {
			desc = T("settings.advisors.limit", "You can have up to {{count}} Advisors.", "count", advisorProfileLimit)
		} else if len(profiles) > 0 {
			desc = ""
		}
		sRow(c.Key("profiles"), p, T("settings.advisors.profiles", "Advisor profiles"), desc, func() {
			if sButton(c, p, btnOutlineSm, T("settings.advisors.add", "Add Advisor"), atLimit).Clicked() {
				a.openAdvisorEditor(st, nil)
			}
		})
		for i, raw := range profiles {
			id := advisorProfileID(raw)
			if id == "" {
				continue
			}
			profile := raw.(map[string]any)
			name, _ := profile["name"].(string)
			model, _ := profile["model"].(string)
			display := model
			if m := st.model(model); m != nil {
				display = advisorModelName(*m)
			}
			sRow(c.Key(id), p, name, display, func() {
				on := profile["enabled"] == true
				if sSwitch(c.Key("active"), p, T("settings.advisors.activeName", "Enable {{name}}", "name", name), on) {
					next := slices.Clone(profiles)
					updated := deepCopy(profile).(map[string]any)
					updated["enabled"] = !on
					next[i] = updated
					s.storeAdvisorProfiles(next)
				}
				if sButton(c.Key("edit"), p, btnOutlineSm, T("settings.advisors.edit", "Edit Advisor"), false).Clicked() {
					a.openAdvisorEditor(st, profile)
				}
			})
		}
	})
}

func (st *advisorSettings) model(key string) *api.Model {
	for i := range st.models {
		if st.models[i].Key() == key {
			return &st.models[i]
		}
	}
	return nil
}

func advisorModelName(m api.Model) string {
	if m.ProviderName == "" {
		return m.Key()
	}
	return m.ProviderName + " · " + m.DisplayName()
}

func (a *App) openAdvisorEditor(st *advisorSettings, profile map[string]any) {
	d := &advisorSettingsDraft{enabled: true}
	if profile != nil {
		d.original = deepCopy(profile).(map[string]any)
		d.id = advisorProfileID(profile)
		d.name, _ = profile["name"].(string)
		d.model, _ = profile["model"].(string)
		d.originalModel = d.model
		d.instructions, _ = profile["instructions"].(string)
		d.enabled, d.chat = profile["enabled"] == true, profile["chat"] == true
		botIDs, _ := profile["botIds"].([]any)
		tools, _ := profile["tools"].([]any)
		d.botIDs, d.tools = slices.Clone(botIDs), slices.Clone(tools)
	}
	st.draft = d
	if !a.bots.loaded || a.bots.dirty {
		a.botsRefresh()
	}
	a.loadAdvisorMCP(d)
}

func (a *App) loadAdvisorMCP(d *advisorSettingsDraft) {
	if cl := a.client; cl != nil {
		d.mcpLoading = true
		go func() {
			tools, err := cl.CmpMCPTools(a.ctx)
			// The composer wire alias is sanitized: two raw tool names can
			// resolve to the same alias. Never offer an ambiguous grant.
			counts := make(map[string]int, len(tools))
			for _, tool := range tools {
				counts[tool.ID]++
			}
			tools = slices.DeleteFunc(tools, func(tool api.CmpMCPTool) bool {
				return tool.ID == "" || counts[tool.ID] != 1
			})
			a.update(func() {
				d.mcp, d.mcpLoading, d.mcpFailed = tools, false, err != nil
			})
		}()
	}
}

func advisorTextUnits(text string) int {
	n := 0
	for _, r := range text {
		n++
		if r > 0xFFFF {
			n++
		}
	}
	return n
}

// A settings refresh may land while the form is open. The ID alone cannot
// detect a concurrent pause, tool revocation, or replacement of that profile.
func (a *App) advisorDraftTarget(d *advisorSettingsDraft, profiles []any) (int, bool) {
	if !reflect.DeepEqual(a.sw.saved["advisors"], a.swTree()["advisors"]) {
		// begin does not adopt a refreshed settings tree while local writes
		// are pending. Do not write a whole roster over that newer tree.
		return -1, false
	}
	if d.id == "" {
		return -1, true
	}
	index := advisorProfileIndex(profiles, d.id)
	return index, index >= 0 && reflect.DeepEqual(d.original, profiles[index])
}

func (a *App) saveAdvisorDraft(d *advisorSettingsDraft, profiles []any, index int, name string) {
	id := d.id
	if id == "" {
		id = collab.NewUUID()
	}
	profile := map[string]any{
		"id": id, "name": name, "instructions": d.instructions, "model": d.model,
		"enabled": d.enabled, "chat": d.chat, "botIds": append([]any{}, d.botIDs...), "tools": append([]any{}, d.tools...),
	}
	next := slices.Clone(profiles)
	if index >= 0 {
		next[index] = profile
	} else {
		next = append(next, profile)
	}
	a.sw.storeAdvisorProfiles(next)
}

func (a *App) settingsAdvisorEditor(c *ui.Context, p *theme.Palette, st *advisorSettings, d *advisorSettingsDraft, profiles []any) {
	T := i18n.T
	index, current := a.advisorDraftTarget(d, profiles)
	if !current {
		st.deleteOpen = false
	}
	name := strings.TrimSpace(d.name)
	nameValid := name != "" && advisorTextUnits(name) <= advisorNameLimit
	roleValid := advisorTextUnits(d.instructions) <= advisorRoleLimit
	modelValid := d.model != "" && (st.model(d.model) != nil || d.model == d.originalModel)
	title := T("settings.advisors.add", "Add Advisor")
	if d.id != "" {
		title = T("settings.advisors.edit", "Edit Advisor")
	}
	sBlock(c.Key("fields"), p, func() {
		sLabel(c, p, title).Margin(0, 0, sgFieldY, 0)
		if !current {
			ui.Text(c, T("settings.advisors.stale", "Advisor settings changed while you were editing. Cancel and reopen the profile before making changes.")).
				FontSize(textSm).LineHeight(lhSm).TextColor(p.Destructive)
		}
		nameLabel := T("settings.advisors.name", "Advisor name")
		sLabel(c, p, nameLabel)
		g3Input(c.Key("name"), p, &d.name, "").Label(nameLabel)
		sDesc(c, p, T("settings.advisors.nameLimit", "Use 1–{{count}} characters.", "count", advisorNameLimit), 0)
		roleLabel := T("settings.advisors.role", "Review instructions")
		sLabel(c, p, roleLabel)
		g3Textarea(c.Key("role"), p, &d.instructions, T("settings.advisors.roleExample", "For example: Check for factual errors."), 5).Label(roleLabel)
		sDesc(c, p, T("settings.advisors.roleLimit", "Optional, up to {{count}} characters.", "count", advisorRoleLimit), 0)
		a.settingsAdvisorModel(c.Key("model"), p, st, d)
	})
	chat := T("settings.advisors.chat", "Review ordinary chats")
	sRow(c.Key("chat-scope"), p, chat, "", func() {
		if sSwitch(c, p, chat, d.chat) {
			d.chat = !d.chat
		}
	})
	sBlock(c.Key("bot-scope"), p, func() {
		sLabel(c, p, T("settings.advisors.bots", "Review replies from these Bots"))
		sDesc(c, p, T("settings.advisors.botsHelp", "Only the Bots you select can use this Advisor."), 0)
		if len(a.bots.bots) > 0 {
			ui.Scroll(c.Key("bots")).MaxHeight(140).Gap(sgTextY).Children(func() {
				for _, b := range a.bots.bots {
					label := b.Name + " @" + b.Slug
					if b.IsDefault {
						label += " " + T("settings.bots.badgeDefault", "(Default)")
					}
					advisorAccessCheckbox(c.Key(b.ID), p, &d.botIDs, b.ID, label)
				}
			})
		} else if a.bots.loading {
			sDesc(c, p, T("common.loading", "Loading…"), 0)
		} else {
			sDesc(c, p, T("settings.advisors.noBots", "No Bots are available."), 0)
		}
	})
	sBlock(c.Key("tool-scope"), p, func() { a.settingsAdvisorTools(c, p, d) })
	sBlock(c.Key("actions"), p, func() {
		ui.Row(c).Wrap().Gap(sgStep6).Justify(ui.End).Children(func() {
			if d.id != "" && sButton(c.Key("delete"), p, btnDanger, T("settings.advisors.delete", "Delete Advisor"), !current).Clicked() {
				st.deleteName, _ = d.original["name"].(string)
				st.deleteOpen = true
			}
			if sButton(c.Key("cancel"), p, btnOutlineSm, T("common.cancel", "Cancel"), false).Clicked() {
				st.draft = nil
			}
			canSave := current && nameValid && roleValid && modelValid && (index >= 0 || len(profiles) < advisorProfileLimit)
			if sButton(c.Key("save"), p, btnPrimary, T("common.save", "Save"), !canSave).Clicked() {
				a.saveAdvisorDraft(d, profiles, index, name)
				st.draft = nil
			}
		})
	})
	g3AlertDialog(c, p, "delete-advisor", &st.deletePres, st.deleteOpen, func() { st.deleteOpen = false },
		T("settings.advisors.deleteTitle", "Delete {{name}}?", "name", st.deleteName),
		T("settings.advisors.deleteDescription", "This removes the Advisor from every chat and Bot."),
		func() {
			if g3AlertButton(c.Key("cancel"), p, false, T("common.cancel", "Cancel")).Clicked() {
				st.deleteOpen = false
			}
			if g3AlertButton(c.Key("delete"), p, true, T("common.delete", "Delete")).Clicked() && st.deleteOpen && current {
				a.sw.storeAdvisorProfiles(slices.Delete(slices.Clone(profiles), index, index+1))
				st.deleteOpen, st.draft = false, nil
			}
		})
}

func (a *App) settingsAdvisorModel(c *ui.Context, p *theme.Palette, st *advisorSettings, d *advisorSettingsDraft) {
	T := i18n.T
	sLabel(c, p, T("settings.collabAgent.modelTitle", "Advisor model"))
	display, fg := T("settings.collabAgent.selectModel", "Choose an Advisor model"), p.MutedForeground
	if selected := st.model(d.model); selected != nil {
		display, fg = advisorModelName(*selected), p.Foreground
	} else if d.model != "" {
		display = d.model
	}
	pick := &d.picker
	disabled := len(st.models) == 0
	trig := ui.ButtonBase(c.Key("select")).MinWidth(0).Height(32.5).Padding(0, sgInputPadX).
		Radius(swCardRadius).AlignItems(ui.Center).Justify(ui.SpaceBetween).Label(display).Disabled(disabled)
	outlineSurface(trig, p)
	trig.Children(func() {
		ui.Text(c, display).FontSize(textSm).LineHeight(lhSm).TextColor(fg).MaxLines(1).Ellipsis("…")
		ui.Icon(c, siChevronDown).Size(13, 13).Shrink(0).Margin(0, 0, 0, sgIconX).TextColor(p.MutedForeground)
	})
	if disabled {
		pick.open = false
	} else if trig.Clicked() || sTakeEnter() {
		pick.open = !pick.open
		if pick.open {
			pick.search, pick.hi, pick.focused = "", 0, false
		}
	}
	pick.pick = func(m api.Model) { d.model = m.Key() }
	a.modelPopover(c, p, pick, trig, st.models, "", d.model, true)
	if a.modelsLoaded && disabled {
		sDesc(c, p, T("settings.collabAgent.noModels", "Enable a signed-in Codex model or an API provider model in Providers."), 0)
	} else if a.modelsLoaded && d.model != "" && st.model(d.model) == nil {
		sDesc(c, p, T("settings.collabAgent.modelUnavailable", "This model is unavailable. Enable it again or choose another model."), 0)
	}
}

func advisorAccessCheckbox(c *ui.Context, p *theme.Palette, values *[]any, id, label string) {
	i := slices.Index(*values, any(id))
	if sCheckbox(c, p, label, i >= 0, false) {
		if i >= 0 {
			*values = slices.Delete(*values, i, i+1)
		} else {
			*values = append(*values, id)
		}
	}
}

func (a *App) settingsAdvisorTools(c *ui.Context, p *theme.Palette, d *advisorSettingsDraft) {
	T := i18n.T
	sLabel(c, p, T("settings.advisors.tools", "Tools this Advisor can use"))
	sDesc(c, p, T("settings.advisors.toolsHelp", "No tools are granted by default. Tool results go to the selected model and may include private data. Alma's tool permissions and approval settings still apply."), 0)
	ui.Row(c).Wrap().Gap(sgStep10).Children(func() {
		for _, id := range advisorBuiltinToolIDs {
			advisorAccessCheckbox(c.Key(id), p, &d.tools, id, T("chat.tools.items."+id+".label", id))
		}
	})
	sLabel(c, p, T("settings.advisors.mcp", "MCP tools"))
	switch {
	case d.mcpLoading:
		sDesc(c, p, T("common.loading", "Loading…"), 0)
	case d.mcpFailed:
		sDesc(c, p, T("settings.advisors.mcpFailed", "MCP tools could not be loaded."), 0)
		if sButton(c.Key("retry"), p, btnOutlineSm, T("common.retry", "Retry"), false).Clicked() {
			a.loadAdvisorMCP(d)
		}
	case len(d.mcp) == 0:
		sDesc(c, p, T("settings.advisors.noMCP", "No connected MCP tools."), 0)
	}
	ui.Scroll(c.Key("mcp-list")).MaxHeight(140).Gap(sgTextY).Children(func() {
		for _, tool := range d.mcp {
			label := tool.ServerName + " · " + tool.Name
			advisorAccessCheckbox(c.Key(tool.ID), p, &d.tools, tool.ID, label)
		}
		// An offline or removed MCP tool must still be revocable.
		for _, raw := range d.tools {
			id, _ := raw.(string)
			if id != "" && !slices.Contains(advisorBuiltinToolIDs[:], id) &&
				!slices.ContainsFunc(d.mcp, func(t api.CmpMCPTool) bool { return t.ID == id }) {
				advisorAccessCheckbox(c.Key(id), p, &d.tools, id, T("settings.advisors.missingTool", "Unavailable tool: {{name}}", "name", id))
			}
		}
	})
}

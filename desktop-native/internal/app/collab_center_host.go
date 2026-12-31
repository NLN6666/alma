package app

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/yetone/alma/desktop-native/internal/api"
)

const teamHostInherit = "inherit"
const teamHostGlobal = "global"

type teamHostForm struct {
	seat                     centerSeat
	loading, saving, away    bool
	name, bot, model, status string
	defaultModel             string
	choices                  []clusterChoice
	models                   []clusterModel
	botOptions, modelOptions []selOpt
}

func (c clusterChoice) key() string {
	if c.bot != "" {
		return "bot:" + c.bot
	}
	return "room:" + c.room
}

func (f *teamHostForm) choice() clusterChoice {
	for _, c := range f.choices {
		if c.key() == f.bot {
			return c
		}
	}
	return clusterChoice{}
}

func (f *teamHostForm) target(choice clusterChoice, model string) clusterModel {
	if model == teamHostInherit {
		if choice.bot == "" || choice.room != "" {
			return clusterModel{}
		}
		model = choice.botModel
	} else if model == teamHostGlobal {
		model = f.defaultModel
	}
	for _, m := range f.models {
		if m.key() == model {
			return m
		}
	}
	return clusterModel{}
}

func (f *teamHostForm) setBot(key string) {
	f.bot, f.model = key, ""
	f.modelOptions = append(f.modelOptions[:0], selOpt{value: "", label: centerL("hostChooseModel", "Choose the model to use")})
	if m := f.target(f.choice(), teamHostInherit); m.Model != "" {
		f.modelOptions = append(f.modelOptions, selOpt{value: teamHostInherit, label: centerL("hostInherit", "Use the Bot’s own model · {{model}}", "model", m.Model)})
	}
	if m := f.target(f.choice(), teamHostGlobal); m.Model != "" {
		f.modelOptions = append(f.modelOptions, selOpt{value: teamHostGlobal, label: centerL("hostGlobal", "Use global default · {{model}}", "model", m.Model)})
	}
	for _, m := range f.models {
		f.modelOptions = append(f.modelOptions, selOpt{value: m.key(), label: m.Name + " · " + m.Model})
	}
}

func (f *teamHostForm) policy(panel, user, project string, c clusterChoice, m clusterModel) swarmPolicy {
	return swarmPolicy{
		Panel: panel, User: user, Project: project, Avatar: strings.TrimSpace(f.name),
		ProviderID: m.ProviderID, Endpoint: m.Endpoint, Model: m.Model, InheritBotModel: f.model == teamHostInherit,
		InheritGlobalModel: f.model == teamHostGlobal,
		Mode:               "ask", Enabled: true, AllowAway: f.away, BotID: c.bot, RoomID: c.room, BotRoles: c.roles,
		Daily: 50000, ProjectDaily: 30000, MemberDaily: 10000, ChainLimit: 4096, MaxOutput: 1024,
		Purposes: []string{"discuss", "challenge", "evidence", "draft"},
	}
}

func validTeamHostChoice(name string, c clusterChoice, m clusterModel) bool {
	// Match the server's 40 UTF-16 code unit limit.
	length := 0
	for _, r := range strings.TrimSpace(name) {
		if unicode.IsControl(r) {
			return false
		}
		length++
		if r > 0xffff {
			length++
		}
	}
	return length > 0 && length <= 40 && len(c.roles) > 0 && len(c.roles) <= 128 && m.ProviderID != "" && m.Model != ""
}

func (v centerControls) canConfigureHost(a *App, seat centerSeat) bool {
	s, native := v.s, &a.collab.native
	session := native.session
	if webBuild || !swarmEnabled() || session == nil || session.Session.MustChangePassword || native.ws.preview.client != nil ||
		a.collab.centers[s.project] != s || !s.connected || !s.view.Resources || !clusterID(s.view.Device) {
		return false
	}
	t, ok := s.view.team(seat.team)
	return ok && t.Generation == seat.generation && slices.ContainsFunc(t.Members, func(m centerMember) bool {
		return m.User == session.Session.UserID && m.Device == s.view.Device
	})
}

func (v centerControls) loadTeamHost(a *App, g *projectCluster, seat centerSeat) {
	s, local := v.s, a.client
	f := &teamHostForm{seat: seat, name: s.binding.Name}
	g.hostForm = f
	if local == nil || local.Remote || !loopbackLink(local.Base) {
		f.status = centerL("hostLocalRequired", "Connect to this device’s Alma service to choose a personal Bot and model.")
		return
	}
	var prior swarmPolicy
	if g.policy != nil {
		prior = g.policy.policy
		f.name, f.away = prior.Avatar, prior.AllowAway
	}
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	f.loading = true
	go func() {
		defer cancel()
		choices, defaultModel, err := fetchClusterChoices(ctx, local)
		var models []clusterModel
		if err == nil && len(choices) > 0 {
			var providers []api.ProvConfig
			providers, err = local.ProvList(ctx)
			if err == nil {
				models = clusterModels(providers)
			}
		}
		a.update(func() {
			if a.collab.clusters[s.project] != g || g.hostForm != f {
				return
			}
			f.loading = false
			if a.client != local || !v.canConfigureHost(a, seat) || err != nil {
				f.status = centerL("hostChoicesFailed", "Could not load local Bots, rooms or models. Close this form and try again.")
				return
			}
			f.choices, f.models, f.defaultModel = choices, models, defaultModel
			f.botOptions = []selOpt{{value: "", label: centerL("hostChooseBot", "Choose a personal Bot or room")}}
			for _, c := range choices {
				label := c.title
				if c.room != "" {
					label = centerL("hostRoomChoice", "Room · {{name}}", "name", c.roomName)
				}
				f.botOptions = append(f.botOptions, selOpt{value: c.key(), label: label})
			}
			for _, c := range choices {
				if c.bot != prior.BotID || c.room != prior.RoomID {
					continue
				}
				f.setBot(c.key())
				key := clusterModel{ProviderID: prior.ProviderID, Model: prior.Model}.key()
				if prior.InheritGlobalModel {
					if f.defaultModel != key {
						break
					}
					key = teamHostGlobal
				} else if prior.InheritBotModel {
					// A changed personal model is a new selection, not an
					// implicit reapproval of the inherited destination.
					if c.botModel != key || f.target(c, teamHostInherit).Model == "" {
						break
					}
					key = teamHostInherit
				}
				if f.target(c, key).Model != "" {
					f.model = key
				}
				break
			}
		})
	}()
}

func (v centerControls) saveTeamHost(a *App, g *projectCluster, f *teamHostForm, p swarmPolicy) {
	local, session, prior := a.client, a.collab.native.session, g.policy
	ctx, cancel := context.WithTimeout(v.s.ctx, 10*time.Second)
	f.saving, f.status = true, ""
	go func() {
		defer cancel()
		board, err := projectRoster(ctx, local, p, linkIdentity{User: p.User, Project: p.Project}, false)
		if err == nil && len(board.Bots) != len(p.BotRoles) {
			err = errSwarm
		}
		if err == nil {
			_, err = p.resolveProvider(ctx, local)
		}
		a.update(func() {
			if a.collab.clusters[p.Project] != g || g.hostForm != f {
				return
			}
			f.saving = false
			if err != nil || a.client != local || a.collab.native.session != session || g.policy != prior ||
				!v.canConfigureHost(a, f.seat) || g.hostHandoff || !g.online() && g.cancel != nil {
				f.status = centerL("hostSelectionChanged", "The selection or connection changed. No settings were saved. Reopen the form to try again.")
				return
			}
			g.hostForm = nil
			a.connectCluster(g, p, true, g.online())
		})
	}()
}

func (v centerControls) teamHost(a *App, t centerTeam) {
	seat := centerSeat{t.ID, t.Generation}
	c, palette, s := v.c, v.p, v.s
	centerHeading(c, palette, centerL("hostTitle", "Bot on this device"))
	if !v.canConfigureHost(a, seat) {
		centerHint(c, palette, centerL("hostUnavailable", "Connect this device to the team before configuring a Bot host."))
		return
	}
	clusters := a.collab.clusters
	if clusters == nil {
		clusters = make(map[string]*projectCluster)
		a.collab.clusters = clusters
	}
	g := clusters[s.project]
	if g == nil {
		g = &projectCluster{}
		clusters[s.project] = g
	}
	centerHint(c, palette, centerL("hostScope", "These settings apply to other teams and Bot rooms in {{project}}. Sending a direct mention approves the indicated reply.", "project", a.roomProjectName(s.project)))
	if g.online() && g.policy != nil {
		p := g.policy.policy
		centerHint(c, palette, centerL("hostConnected", "Connected · {{device}}", "device", p.Avatar))
		model := p.Model
		for _, m := range a.models {
			if m.ProviderID == p.ProviderID && m.ID == p.Model && m.ProviderName != "" {
				model += " · " + m.ProviderName
				break
			}
		}
		centerHint(c, palette, centerL("hostActiveModel", "Configured model: {{model}}", "model", model))
		if p.InheritGlobalModel {
			centerHint(c, palette, centerL("hostGlobalDrift", "Using the global default. If it changes, select it again before approving a reply."))
		} else if p.InheritBotModel {
			centerHint(c, palette, centerL("hostInheritedDrift", "If the personal Bot’s model changes, reselect it here before approving another reply."))
		}
		for _, n := range g.view.Nodes {
			if n.User == g.view.User && n.DeviceID == g.view.DeviceID && n.Roster != "" {
				centerHint(c, palette, "@"+strings.Join(strings.Fields(n.Roster), " · @"))
				break
			}
		}
	} else if g.cancel != nil {
		centerHint(c, palette, centerL("hostConnecting", "Connecting this device…"))
	} else {
		centerHint(c, palette, centerL("hostDisconnected", "This device is not hosting a project Bot."))
	}
	if g.notice != "" {
		centerHint(c, palette, g.notice)
	}
	f := g.hostForm
	transition := g.replacing != nil || g.hostHandoff || g.cancel != nil && !g.online()
	if g.hostHandoff {
		centerHint(c, palette, centerL("hostMovingSeat", "Reconnecting this device’s project Bot rooms…"))
	}
	if f == nil || f.seat != seat {
		v.actions("team-host-actions", func() {
			configure := centerL("hostConfigure", "Set up Bot host")
			if g.online() {
				configure = centerL("hostEdit", "Change Bot or model")
			}
			if centerButton(c, palette, "team-host-configure", configure, btnOutline, transition || f != nil && f.saving) {
				v.loadTeamHost(a, g, seat)
			}
			if g.online() && centerButton(c, palette, "team-host-leave", centerL("hostLeave", "Stop hosting on this device"), btnOutline, transition || f != nil && f.saving) {
				a.leaveCluster(s.project, g)
			}
		})
		return
	}
	if f.loading {
		centerHint(c, palette, centerL("hostLoading", "Loading personal Bots, rooms and models…"))
		return
	}
	if f.status != "" {
		centerHint(c, palette, f.status)
	}
	choice := f.choice()
	if !f.saving && !transition && len(f.choices) > 0 && len(f.models) > 0 {
		id := s.project + "-" + seat.team + "-" + seat.generation
		if key, ok := a.sw.sSelect(c, palette, "team-host-bot-"+id, f.bot, f.botOptions); ok && key != f.bot {
			f.setBot(key)
			choice = f.choice()
		}
		g5Input(c.Key("team-host-device"), palette, &f.name, centerL("hostDeviceName", "Device name, visible to project members")).Height(34).FillWidth()
		if f.bot != "" {
			if choice.room != "" {
				centerHint(c, palette, centerL("hostRoomModel", "Choose one BYOK model for all selected room Bots."))
			} else if f.target(choice, teamHostInherit).Model == "" && f.target(choice, teamHostGlobal).Model == "" {
				centerHint(c, palette, centerL("hostInheritUnavailable", "Choose an enabled model below, or configure a compatible Bot or global default model."))
			}
			if key, ok := a.sw.sSelect(c, palette, "team-host-model-"+id, f.model, f.modelOptions); ok {
				f.model = key
			}
			if model := f.target(choice, f.model); model.Model != "" {
				centerHint(c, palette, centerL("hostModelSummary", "Selected model: {{model}}", "model", model.Name+" · "+model.Model))
			}
		}
		if sCheckbox(c.Key("team-host-away"), palette, centerL("hostAllowAway", "Allow already approved replies while I’m away"), f.away, false) {
			f.away = !f.away
		}
		centerHint(c, palette, centerL("hostPrivacy", "Hosting does not share your API key, private chats or personal Bot instructions."))
	} else if f.saving {
		centerHint(c, palette, centerL("hostChecking", "Checking the selected Bot and model…"))
	} else if f.status == "" {
		if len(f.choices) == 0 {
			centerHint(c, palette, centerL("hostNoBots", "Enable a personal Bot or room without a spending limit to get started."))
		} else if len(f.models) == 0 {
			centerHint(c, palette, centerL("hostNoModels", "Enable a compatible provider model or sign in to OpenAI Codex and enable a model."))
		}
	}
	session := a.collab.native.session
	model := f.target(choice, f.model)
	valid := validTeamHostChoice(f.name, choice, model)
	v.actions("team-host-form-actions", func() {
		if centerButton(c, palette, "team-host-cancel", centerL("cancel", "Cancel"), btnGhost, f.saving) {
			g.hostForm = nil
			return
		}
		save := centerL("hostConnect", "Start hosting")
		if g.online() {
			save = centerL("hostApply", "Apply to project host")
		}
		if centerButton(c, palette, "team-host-save", save, btnPrimary, !valid || f.saving || transition) {
			v.saveTeamHost(a, g, f, f.policy(session.Base, session.Session.UserID, s.project, choice, model))
		}
	})
}

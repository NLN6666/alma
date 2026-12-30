package app

import (
	"regexp"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

const (
	collabNativeEnabledPath  = "collabAgent.nativeEnabled"
	collabAdvisorEnabledPath = "collabAgent.advisorEnabled"
	collabAdvisorModelPath   = "collabAgent.advisorModel"
)

var advisorImagenName = regexp.MustCompile(`(^|[^a-z])imagen([^a-z]|$)`)

// collabAdvisorEligible filters entries from the enabled /api/models
// catalog, which includes Codex only while the plugin is authenticated.
// Match electron/collab-production.ts and its text-model guard.
func collabAdvisorEligible(m api.Model) bool {
	id := strings.ToLower(m.ID)
	if advisorImagenName.MatchString(id) {
		return false
	}
	for _, pattern := range [...]string{"nano-banana", "image-generation", "dall-e", "stable-diffusion", "seedream"} {
		if strings.Contains(id, pattern) {
			return false
		}
	}
	switch m.ProviderType {
	case "plugin":
		return m.ProviderID == "plugin:openai-codex-auth:openai-codex"
	case "openai", "anthropic", "google", "openrouter", "deepseek", "aihubmix", "azure", "moonshot",
		"zai-coding-plan", "kimi-coding-plan", "opencode-go", "ollama", "volcengine", "custom":
		return !strings.HasPrefix(m.ProviderID, "plugin:")
	default:
		return false
	}
}

func (a *App) collabAgentSettingsShown() bool {
	return !webBuild && a.rc.parent == nil && a.client != nil && !a.client.Remote
}

func (a *App) settingsCollabAgent(c *ui.Context, p *theme.Palette) {
	if !a.collabAgentSettingsShown() {
		return
	}
	s := &a.sw
	T := i18n.T
	native := s.raw(collabNativeEnabledPath) == true
	enabled := s.raw(collabAdvisorEnabledPath) == true
	modelKey := s.str(collabAdvisorModelPath)

	nativeTitle := T("settings.collabAgent.nativeTitle", "Native collaboration")
	a2Mark(c, p, "settings-general-collab-native", sRow(c.Key("collab-native"), p, nativeTitle,
		T("settings.collabAgent.nativeDesc", "Let Alma use collaboration tools in chats linked to tasks you can access."), func() {
			if sSwitch(c, p, nativeTitle, native) {
				s.set(collabNativeEnabledPath, !native)
				if native && enabled {
					s.set(collabAdvisorEnabledPath, false)
				}
			}
		}))

	st := pageState[collabAdvisorPicker](s, "collab-advisor-model")
	if st.generation != a.modelsGen {
		st.generation = a.modelsGen
		st.models = st.models[:0]
		for _, m := range a.models {
			if collabAdvisorEligible(m) {
				st.models = append(st.models, m)
			}
		}
	}
	var selected *api.Model
	for i := range st.models {
		m := &st.models[i]
		if m.Key() == modelKey {
			selected = m
			break
		}
	}

	advisorTitle := T("settings.collabAgent.advisorTitle", "Advisor PR review")
	a2Mark(c, p, "settings-general-collab-advisor", sRowOf(c.Key("collab-advisor"), p, sRowSpec{
		title: advisorTitle,
		desc: T("settings.collabAgent.advisorDesc", "Alma sends only public evidence from your assigned PR to the selected model. "+
			"In a chat linked to the task, say “Ask Advisor to review the current PR”. The report stays in chat."),
		control: func() {
			disabled := !native || !enabled && selected == nil
			b := ui.ButtonBase(c).Label(advisorTitle).Shrink(0).Disabled(disabled)
			switchIn(c, p, b, native && enabled)
			if !disabled && (b.Clicked() || sTakeEnter()) {
				s.set(collabAdvisorEnabledPath, !enabled)
			}
		},
		below: func() { a.settingsCollabAdvisorModel(c, p, st, selected, modelKey) },
	}))
}

type collabAdvisorPicker struct {
	pick       modelPick
	generation int
	models     []api.Model
}

func (a *App) settingsCollabAdvisorModel(c *ui.Context, p *theme.Palette, picker *collabAdvisorPicker, selected *api.Model, modelKey string) {
	T := i18n.T
	label := T("settings.collabAgent.modelTitle", "Advisor model")
	sLabel(c, p, label)
	display := T("settings.collabAgent.selectModel", "Choose an Advisor model")
	fg := p.MutedForeground
	if selected != nil {
		display, fg = selected.ProviderName+" · "+selected.ID, p.Foreground
	} else if modelKey != "" {
		display = modelKey
	}
	disabled := len(picker.models) == 0
	st := &picker.pick
	trig := ui.ButtonBase(c.Key("advisor-model")).MinWidth(0).Height(32.5).Padding(0, sgInputPadX).
		Radius(swCardRadius).AlignItems(ui.Center).Justify(ui.SpaceBetween).Label(display).Disabled(disabled)
	outlineSurface(trig, p)
	trig.Children(func() {
		ui.Text(c, display).FontSize(textSm).LineHeight(lhSm).TextColor(fg).MaxLines(1).Ellipsis("…")
		ui.Icon(c, siChevronDown).Size(13, 13).Shrink(0).Margin(0, 0, 0, sgIconX).TextColor(p.MutedForeground)
	})
	if disabled {
		st.open = false
	} else if trig.Clicked() || sTakeEnter() {
		st.open = !st.open
		if st.open {
			st.search, st.hi, st.focused = "", 0, false
		}
	}
	st.pick = func(m api.Model) { a.sw.set(collabAdvisorModelPath, m.Key()) }
	// An explicit choice only: omit the "Use default" row and auto-detection.
	a.modelPopover(c, p, st, trig, picker.models, "", modelKey, true)
	if modelKey != "" && selected == nil && a.modelsLoaded {
		sDesc(c, p, T("settings.collabAgent.modelUnavailable", "This model is unavailable. Enable it again or choose another model."), 0)
	} else if disabled && a.modelsLoaded {
		sDesc(c, p, T("settings.collabAgent.noModels", "Enable a signed-in Codex model or an API provider model in Providers."), 0)
	}
}

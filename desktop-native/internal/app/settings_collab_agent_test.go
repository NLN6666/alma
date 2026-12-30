package app

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/i18n"
)

func TestSettingsCollabAdvisor(t *testing.T) {
	const (
		nativeTitle  = "Native collaboration"
		advisorTitle = "Advisor PR review"
		chooseModel  = "Choose an Advisor model"
		toolKey      = "tool-provider:background"
		codexKey     = "plugin:openai-codex-auth:openai-codex:codex-demo"
		byokKey      = "gateway:group:review"
	)
	sh := newSettingsHarnessWith(t, "general", 740, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/api/providers":
			w.Write([]byte(`[]`))
		case "/api/models":
			w.Write([]byte(`{"data":[
				{"providerId":"plugin:openai-codex-auth:openai-codex","providerName":"Codex","providerType":"plugin","id":"codex-demo"},
				{"providerId":"gateway","providerName":"API Gateway","providerType":"custom","id":"group:review"},
				{"providerId":"plugin:other:other","providerName":"Other plugin","providerType":"plugin","id":"unsupported-plugin"},
				{"providerId":"acp","providerName":"ACP","providerType":"acp","id":"unsupported-acp"},
				{"providerId":"cloudflare","providerName":"Cloudflare","providerType":"cloudflare-ai-gateway","id":"unsupported-cloudflare"},
				{"providerId":"gateway","providerName":"API Gateway","providerType":"custom","id":"dall-e-advisor"}
			]}`))
		default:
			return false
		}
		return true
	})
	sh.a.settingsTree = map[string]any{
		"general":   map[string]any{"theme": "light"},
		"toolModel": map[string]any{"model": toolKey},
	}
	sh.a.toolModel, sh.a.toolModelKnown = toolKey, true
	sh.a.sw.begin(sh.a.settingsTree)
	go sh.a.loadModels(sh.a.client)
	sh.until(t, "enabled model catalog", func() bool { return sh.a.modelsLoaded })
	sh.frames(20)

	shot := func(name string) {
		if dir := os.Getenv("ALMA_SETTINGS_SHOTS"); dir != "" {
			modelResetShot(t, sh, filepath.Join(dir, "collab-advisor-"+name+".png"))
		}
	}
	if !sh.tt.HasText("Ask Advisor to review the current PR") || !sh.tt.HasText("only public evidence") {
		t.Fatalf("missing review trigger or model disclosure: %q", sh.tt.Texts())
	}
	shot("off")

	assertSave := func(n int, native, advisor bool, model string) {
		t.Helper()
		sh.waitPut(t, n)
		sh.frames(8)
		raw := lastPut(sh, "collabAgent")
		if raw["nativeEnabled"] != native || (raw["advisorEnabled"] == true) != advisor ||
			model != "" && raw["advisorModel"] != model || model == "" && raw["advisorModel"] != nil {
			t.Fatalf("save %d: collabAgent = %v, want native=%v advisor=%v model=%q", n, raw, native, advisor, model)
		}
		if got := sh.a.sw.str(toolModelPath); got != toolKey {
			t.Fatalf("the independent picker changed the tool model: %q", got)
		}
	}
	sh.clickSwitch(t, advisorTitle)
	sh.frames(8)
	if sh.putCount() != 0 {
		t.Fatal("Advisor could be enabled while native collaboration was off")
	}
	sh.clickSwitch(t, nativeTitle)
	assertSave(1, true, false, "")
	sh.clickSwitch(t, advisorTitle)
	sh.frames(8)
	if sh.putCount() != 1 {
		t.Fatal("Advisor could be enabled without a model")
	}

	sh.click(t, chooseModel)
	sh.frames(20)
	if !sh.tt.HasText("codex-demo") || !sh.tt.HasText("group:review") {
		t.Fatalf("missing Codex or BYOK model in picker: %q", sh.tt.Texts())
	}
	for _, excluded := range []string{"unsupported-plugin", "unsupported-acp", "unsupported-cloudflare", "dall-e-advisor"} {
		if sh.tt.HasText(excluded) {
			t.Errorf("ineligible model %q rendered in Advisor picker", excluded)
		}
	}
	shot("picker")
	sh.tt.Type("codex-demo")
	sh.frames(12)
	if sh.tt.HasText("group:review") {
		t.Fatal("search did not filter Advisor models")
	}
	sh.tt.Key(0, ui.KeyEnter)
	assertSave(2, true, false, codexKey)
	sh.clickSwitch(t, advisorTitle)
	assertSave(3, true, true, codexKey)
	sh.click(t, "Codex · codex-demo")
	sh.frames(20)
	sh.tt.Type("group:review")
	sh.frames(12)
	sh.click(t, "group:review")
	assertSave(4, true, true, byokKey)
	shot("byok")

	sh.clickSwitch(t, advisorTitle)
	assertSave(5, true, false, byokKey)
	if !sh.tt.HasText("API Gateway · group:review") {
		t.Fatal("turning Advisor off hid its selected model")
	}
	sh.clickSwitch(t, advisorTitle)
	assertSave(6, true, true, byokKey)
	sh.clickSwitch(t, nativeTitle)
	assertSave(7, false, false, byokKey)

	i18n.SetLanguage("zh")
	sh.frames(8)
	if !sh.tt.HasText("让 Advisor 审查当前 PR") {
		t.Fatalf("missing Chinese review trigger: %q", sh.tt.Texts())
	}
	shot("zh")

	i18n.SetLanguage("en")
	for _, hit := range sh.a.settingsSearch("advisor model") {
		if hit.anchor == "settings-general-collab-advisor" {
			prev := a2Anc
			t.Cleanup(func() { a2Anc = prev })
			sh.a.settingsJump(hit)
			sh.frames(8)
			if a2Anc.id != hit.anchor || a2Anc.reveal {
				t.Fatal("Advisor model search did not land on its settings row")
			}
			return
		}
	}
	t.Fatal("Advisor model absent from General search")
}

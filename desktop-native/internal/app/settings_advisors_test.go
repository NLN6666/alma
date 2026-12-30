package app

import (
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/i18n"
)

func TestSettingsAdvisorRoster(t *testing.T) {
	const (
		global       = "Enable automatic reviews"
		codexModel   = "plugin:openai-codex-auth:openai-codex:codex-review"
		gatewayModel = "gateway:team:verify"
		mcpTool      = "docs__lookup"
		defaultBot   = "Alma @alma (Default)"
	)
	sh := newSettingsHarnessWith(t, "general", 1400, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/api/providers":
			w.Write([]byte(`[]`))
		case "/api/models":
			w.Write([]byte(`{"data":[
				{"providerId":"plugin:openai-codex-auth:openai-codex","providerType":"plugin","providerName":"Codex","id":"codex-review"},
				{"providerId":"gateway","providerType":"custom","providerName":"Gateway","id":"team:verify"},
				{"providerId":"gateway","providerType":"custom","providerName":"Gateway","id":"dall-e-3"}
			]}`))
		case "/api/bots":
			w.Write([]byte(`{"bots":[
				{"id":"default-alma-id","slug":"alma","name":"Alma","isDefault":true,"enabled":true},
				{"id":"helper-bot-id","slug":"helper","name":"Helper","enabled":true}
			]}`))
		case "/api/mcp-client/tools":
			w.Write([]byte(`{"tools":[
				{"id":"` + mcpTool + `","serverName":"Docs","name":"lookup"},
				{"id":"docs__publish","serverName":"Docs","name":"publish"},
				{"id":"docs__scan_record","serverName":"Docs","name":"scan.record"},
				{"id":"docs__scan_record","serverName":"Docs","name":"scan_record"}
			]}`))
		default:
			return false
		}
		return true
	})
	go sh.a.loadModels(sh.a.client)
	sh.until(t, "eligible model catalog", func() bool { return sh.a.modelsLoaded })
	sh.frames(20)
	sh.tt.Scroll(600, 610, 0, 630)
	sh.frames(6)

	shot := func(name string) {
		t.Helper()
		if dir := os.Getenv("ALMA_SETTINGS_SHOTS"); dir != "" {
			modelResetShot(t, sh, filepath.Join(dir, "advisors-"+name+".png"))
		}
	}
	click := func(label string) {
		t.Helper()
		sh.click(t, label)
		sh.frames(10)
	}
	fill := func(label, text string) {
		t.Helper()
		rects := sh.tt.FindAll(label)
		if len(rects) == 0 {
			t.Fatalf("missing form field %q", label)
		}
		clickRect(sh, rects[len(rects)-1])
		sh.tt.Type(text)
		sh.frames(4)
	}
	save := func(n int, on bool, count int) []any {
		t.Helper()
		sh.waitPut(t, n)
		sh.frames(10)
		group := lastPut(sh, "advisors")
		profiles, ok := group["profiles"].([]any)
		if got := sh.putCount(); got != n || !ok || len(profiles) != count || group["enabled"] != on {
			t.Fatalf("save %d: got %d saves and roster %#v; want enabled=%t, profiles=%d", n, got, group, on, count)
		}
		sh.mu.Lock()
		_, changedPR := sh.puts[n-1]["collabAgent"]
		sh.mu.Unlock()
		if changedPR {
			t.Fatal("automatic Advisor options changed PR review settings")
		}
		return profiles
	}
	pick := func(text string) {
		t.Helper()
		rects := sh.tt.FindAll("Choose an Advisor model")
		if len(rects) == 0 {
			t.Fatal("missing model picker")
		}
		// The separate PR Advisor has its own picker above this one.
		clickRect(sh, rects[len(rects)-1])
		sh.frames(12)
		if sh.tt.HasText("dall-e-3") {
			t.Fatal("image-generation model was selectable")
		}
		sh.tt.Type(text)
		sh.frames(8)
		sh.tt.Key(0, ui.KeyEnter)
		sh.frames(30)
	}
	openEditor := func() {
		t.Helper()
		click("Add Advisor")
		sh.until(t, "Bot and exact MCP tool options", func() bool {
			return sh.tt.HasText(defaultBot) && sh.tt.HasText("Docs · lookup")
		})
	}

	for _, text := range []string{"External providers receive that text", "one revision", "Herdr chats are excluded", "Advisor PR review"} {
		if !sh.tt.HasText(text) {
			t.Fatalf("missing disclosure or separate PR setting: %q", text)
		}
	}
	shot("off")
	openEditor()
	if sh.tt.HasText("scan.record") || sh.tt.HasText("scan_record") {
		t.Fatal("ambiguous MCP wire alias was selectable")
	}
	click("Save")
	if got := sh.putCount(); got != 0 {
		t.Fatalf("blank draft unexpectedly saved (%d writes)", got)
	}
	fill("Advisor name", "Accuracy")
	fill("Review instructions", "Verify important claims.")
	pick("codex-review")
	sh.clickSwitch(t, "Review ordinary chats")
	sh.frames(8)
	click(defaultBot)
	click("Read file")
	click("Docs · lookup")
	if !sh.tt.HasText("Tool results go to the selected model") {
		t.Fatal("missing disclosure beside tool grants")
	}
	shot("editor")
	click("Save")
	first := save(1, false, 1)[0].(map[string]any)
	firstID, _ := first["id"].(string)
	uuid := regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`)
	if !uuid.MatchString(firstID) || first["model"] != codexModel || first["name"] != "Accuracy" ||
		first["instructions"] != "Verify important claims." || first["enabled"] != true || first["chat"] != true ||
		!reflect.DeepEqual(first["botIds"], []any{"default-alma-id"}) || !reflect.DeepEqual(first["tools"], []any{"Read", mcpTool}) {
		t.Fatalf("wrong initial Advisor profile: %#v", first)
	}

	openEditor()
	fill("Advisor name", "Coverage")
	pick("team:verify")
	click("Save")
	second := save(2, false, 2)[1].(map[string]any)
	if second["id"] == firstID || second["name"] != "Coverage" || second["model"] != gatewayModel || second["chat"] != false ||
		!reflect.DeepEqual(second["botIds"], []any{}) || !reflect.DeepEqual(second["tools"], []any{}) {
		t.Fatalf("new Advisor inherited choices or lost the full model key: %#v", second)
	}

	sh.clickSwitch(t, global)
	save(3, true, 2)
	click("Enable Accuracy")
	if paused := save(4, true, 2); paused[0].(map[string]any)["enabled"] != false || paused[1].(map[string]any)["enabled"] != true {
		t.Fatalf("pausing Accuracy changed more than its profile: %#v", paused)
	}
	shot("roster")

	click("Edit Advisor")
	sh.until(t, "MCP catalog in editor", func() bool { return sh.tt.HasText("Docs · lookup") })
	click(defaultBot)
	click("Helper @helper")
	click("Docs · lookup")
	click("Save")
	edited := save(5, true, 2)[0].(map[string]any)
	if edited["id"] != firstID || edited["enabled"] != false || !reflect.DeepEqual(edited["botIds"], []any{"helper-bot-id"}) ||
		!reflect.DeepEqual(edited["tools"], []any{"Read"}) {
		t.Fatalf("edit did not replace Bot scope and revoke the exact MCP tool: %#v", edited)
	}

	click("Edit Advisor")
	click("Delete Advisor")
	if !sh.tt.HasText("Delete Accuracy?") || sh.putCount() != 5 {
		t.Fatal("delete was not gated on confirmation")
	}
	shot("delete")
	click("Delete")
	if left := save(6, true, 1)[0]; !reflect.DeepEqual(left, second) {
		t.Fatalf("delete affected the other reviewer: %#v", left)
	}

	i18n.SetLanguage("zh")
	sh.frames(12)
	if !sh.tt.HasText("自动顾问") || !sh.tt.HasText("不适用于 Herdr 对话") {
		t.Fatal("Automatic Advisors are not localized")
	}
	for _, hit := range sh.a.settingsSearch("自动顾问") {
		if hit.anchor == settingsAdvisorsAnchor {
			shot("zh")
			return
		}
	}
	t.Fatal("Automatic Advisors are missing from localized settings search")
}

func TestSettingsAdvisorEditorRejectsStaleProfile(t *testing.T) {
	sh := newSettingsHarness(t, "general", 1400)
	original := map[string]any{
		"id": "12345678-1234-4234-8234-123456789abc", "name": "Accuracy",
		"model": "gateway:team:verify", "instructions": "", "enabled": true,
		"chat": true, "botIds": []any{}, "tools": []any{"Read", "docs__lookup"},
	}
	refresh := func(profiles ...any) {
		tree := deepCopy(sh.a.settingsTree).(map[string]any)
		tree["advisors"] = map[string]any{"enabled": true, "profiles": append([]any{}, profiles...)}
		sh.a.settingsTree = tree
		sh.frames(15)
	}
	click := func(label string) {
		t.Helper()
		sh.click(t, label)
		sh.frames(12)
	}
	stale := "Advisor settings changed while you were editing"

	refresh(original)
	sh.tt.Scroll(600, 610, 0, 630)
	sh.frames(6)
	click("Edit Advisor")
	name := sh.tt.FindAll("Advisor name")
	if len(name) < 2 {
		t.Fatal("missing Advisor name field")
	}
	clickRect(sh, name[len(name)-1])
	sh.tt.Type(" (renamed)")
	sh.frames(8)

	// Another settings client pauses this same profile and revokes its tools.
	revoked := deepCopy(original).(map[string]any)
	revoked["enabled"], revoked["tools"] = false, []any{}
	refresh(revoked)
	click("Save")
	if !sh.tt.HasText(stale) || sh.putCount() != 0 {
		t.Fatal("stale rename could restore revoked tools or unpause the Advisor")
	}
	if dir := os.Getenv("ALMA_SETTINGS_SHOTS"); dir != "" {
		modelResetShot(t, sh, filepath.Join(dir, "advisors-stale.png"))
	}

	click("Cancel")
	click("Edit Advisor")
	click("Delete Advisor")
	if !sh.tt.HasText("Delete Accuracy?") {
		t.Fatal("delete confirmation did not open for the refreshed profile")
	}
	refresh()
	sh.frames(35)
	if sh.tt.HasText("Delete Accuracy?") {
		t.Fatal("delete confirmation stayed open after the profile was removed")
	}
	click("Save")
	if !sh.tt.HasText(stale) || sh.putCount() != 0 {
		t.Fatal("saving an open editor could resurrect a deleted Advisor")
	}
	click("Cancel")
	if !sh.tt.HasText("Add Advisor") || sh.tt.HasText("Enable Accuracy") {
		t.Fatal("the roster did not preserve the newer deletion")
	}
}

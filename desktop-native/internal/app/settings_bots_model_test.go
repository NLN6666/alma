package app

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func TestSettingsBotsCreateWithProvider(t *testing.T) {
	requests := make(chan map[string]any, 1)
	sh := newSettingsHarnessWith(t, "bots", 1900, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/bots" {
			return false
		}
		if r.Method == http.MethodPost {
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			requests <- body
			w.Write([]byte(`{"id":"review","slug":"review","name":"Review","model":"b:chat:7b"}`))
		} else {
			w.Write([]byte(`{"bots":[]}`))
		}
		return true
	})
	sh.a.models = []api.Model{{ProviderID: "a", ProviderName: "Server A", ID: "chat:7b", Name: "Chat"}, {ProviderID: "b", ProviderName: "Server B", ID: "chat:7b", Name: "Chat"}}
	st := pageState[botsSettingsState](&sh.a.sw, "bots")
	sh.frames(30)
	sh.click(t, "New bot")
	st.newName = "Review"
	sh.frames(30)
	sh.click(t, "Default model")
	sh.frames(25)
	sh.click(t, "Server B · Chat")
	sh.frames(20)
	botIMShot(t, sh.tt, "bot-create-provider.png")
	sh.click(t, "Create bot")
	sh.frames(30)
	select {
	case body := <-requests:
		if body["model"] != "b:chat:7b" || st.newModel != "" {
			t.Fatal(body, st.newModel)
		}
	default:
		t.Fatal("missing Bot create request", sh.tt.Texts())
	}
}

// TestBotsQualifyModel: the bot editor shows a bare saved model as the one
// "providerId:modelId" it names (Discord: Pin).
func TestBotsQualifyModel(t *testing.T) {
	ms := []api.Model{
		{ProviderID: "ol", ID: "deepseek-v4.1-flash:1214"},
		{ProviderID: "a", ID: "glm-5.4"},
		{ProviderID: "b", ID: "glm-5.4"},
	}
	for in, want := range map[string]string{
		"":                            "",
		"deepseek-v4.1-flash:1214":    "ol:deepseek-v4.1-flash:1214",
		"ol:deepseek-v4.1-flash:1214": "ol:deepseek-v4.1-flash:1214",
		"glm-5.4":                     "glm-5.4", // two providers have it
		"x:y":                         "x:y",
	} {
		if got := botsQualifyModel(ms, in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

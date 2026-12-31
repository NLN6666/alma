package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yetone/alma/server-go/internal/bots"
	"github.com/yetone/alma/server-go/internal/routetest"
	"github.com/yetone/alma/server-go/internal/router"
	"github.com/yetone/alma/server-go/internal/settings"
	"github.com/yetone/alma/server-go/internal/threadshttp"
	"github.com/yetone/alma/server-go/internal/workspaces"
)

func TestBotListConfiguredDefaultModel(t *testing.T) {
	ctx := context.Background()
	db, dir := openBotsServerTestDB(t)
	t.Setenv("ALMA_USER_DATA_DIR", dir)
	s := &Server{cfg: Config{DataDir: dir}, db: db, Registry: router.New("")}
	s.Settings = &settings.Service{DB: s.DB}
	s.Workspaces = &workspaces.Service{DB: s.DB}
	s.initBots(&threadshttp.Service{DB: s.DB}, nil)

	const dmModel = "fixture:private"
	mustExec(t, db, `INSERT INTO providers (id, name, type, api_key, enabled, models, created_at, updated_at) VALUES
		('fixture', 'Fixture', 'openai', 'local-fixture-key', 1, '["other","private"]', 'c', 'u')`)
	mustExec(t, db, `INSERT INTO chat_threads (id, title, model, metadata, created_at, updated_at) VALUES
		('dm', 'DM', ?, '{"botDm":{"botId":"alma"}}', 'c', 'u')`, dmModel)
	if _, err := s.Bots.Registry.EnsureDefaultBot(ctx, "dm"); err != nil {
		t.Fatal(err)
	}
	profileModel := "fixture:profile"
	if _, err := s.Bots.Registry.UpdateBot(ctx, bots.DefaultBotID, bots.UpdateBotInput{Model: &profileModel}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO app_settings (id, settings_data, created_at, updated_at) VALUES ('default', '{}', 'c', 'u')`)

	// The turn fallback can see the private DM, but list metadata must not use it.
	if got := s.defaultModelForBots(ctx); got != dmModel {
		t.Fatalf("turn model = %q, want fixture DM fallback %q", got, dmModel)
	}

	for _, tc := range []struct {
		name, query, stored, want string
	}{
		{"ordinary list", "", `{"chat":{"defaultModel":"fixture:global"}}`, ""},
		{"configured chat default", "?all=1&includeDefaultModel=1", `{"chat":{"defaultModel":"fixture:global"},"defaultModel":"fixture:legacy"}`, "fixture:global"},
		{"legacy configured default", "?includeDefaultModel=1", `{"defaultModel":"fixture:legacy"}`, "fixture:legacy"},
		{"no configured default", "?includeDefaultModel=1", `{}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mustExec(t, db, `UPDATE app_settings SET settings_data = ? WHERE id = 'default'`, tc.stored)
			req := httptest.NewRequest(http.MethodGet, "/api/bots"+tc.query, nil)
			rec := httptest.NewRecorder()
			rt := s.Registry.Lookup(req)
			if rt == nil {
				t.Fatal("missing GET /api/bots")
			}
			if err := rt.Handler(rec, req, nil, false); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("GET /api/bots: %d %s (%v)", rec.Code, rec.Body.String(), err)
			}
			var body struct {
				Bots         []bots.BotProfile `json:"bots"`
				Proposals    json.RawMessage  `json:"proposals"`
				Arranged     *bool            `json:"arranged"`
				DefaultModel json.RawMessage  `json:"defaultModel"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if len(body.Bots) != 1 || body.Bots[0].Model == nil || *body.Bots[0].Model != profileModel ||
				body.Proposals == nil || body.Arranged == nil {
				t.Fatalf("existing list fields changed: %s", rec.Body.String())
			}
			if tc.want == "" {
				if body.DefaultModel != nil {
					t.Fatalf("defaultModel should be omitted, got %s", body.DefaultModel)
				}
			} else {
				var got string
				if err := json.Unmarshal(body.DefaultModel, &got); err != nil || got != tc.want {
					t.Fatalf("defaultModel = %q (%v), want %q", got, err, tc.want)
				}
			}
		})
	}
}

// TestQualifyBotModel: a bot model saved by its bare id runs on the
// provider that has it (Discord: Pin).
func TestQualifyBotModel(t *testing.T) {
	db := routetest.DB(t, `CREATE TABLE providers (id TEXT PRIMARY KEY, models TEXT NOT NULL DEFAULT '[]',
		available_models TEXT NOT NULL DEFAULT '[]', api_key TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1);
		INSERT INTO providers (id, models, available_models, api_key) VALUES
			('ollama1', '["deepseek-v4.1-flash:1214"]', '[{"id":"glm-5.4"}]', 'k'),
			('off', '["gone:1"]', '[]', 'k');
		UPDATE providers SET enabled = 0 WHERE id = 'off';`)
	ctx := context.Background()
	for in, want := range map[string]string{
		"deepseek-v4.1-flash:1214":         "ollama1:deepseek-v4.1-flash:1214",
		"glm-5.4":                          "ollama1:glm-5.4",
		"ollama1:deepseek-v4.1-flash:1214": "ollama1:deepseek-v4.1-flash:1214",
		"off:gone:1":                       "off:gone:1", // a provider's own id stays
		"gone:1":                           "gone:1",     // only a disabled provider has it
		"nobody:x":                         "nobody:x",
	} {
		if got := qualifyBotModel(ctx, db, in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

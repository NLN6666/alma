package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/yetone/alma/server-go/internal/embeddings"
	"github.com/yetone/alma/server-go/internal/nodebridge"
	"github.com/yetone/alma/server-go/internal/paneltools"
	"github.com/yetone/alma/server-go/internal/turnprep"
)

const codexPluginProvider = "plugin:openai-codex-auth:openai-codex"

type collabAgentSettings struct {
	NativeEnabled, AdvisorEnabled bool
	NativeUnknown                 bool
	AdvisorModel                  string
}

func (s collabAgentSettings) nativeOnly() bool { return s.NativeEnabled || s.NativeUnknown }

// Read the durable opt-in every time. Neither settings defaults nor Node's
// cached view grant access, and no provider credentials leave the server here.
func (s *Server) readCollabAgent(ctx context.Context) collabAgentSettings {
	if !paneltools.ProductionMode() {
		return collabAgentSettings{}
	}
	unknown := collabAgentSettings{NativeUnknown: true}
	db := s.DB()
	if db == nil {
		return unknown
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT settings_data FROM app_settings WHERE id = 'default'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return collabAgentSettings{}
	}
	var row map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &row) != nil || row == nil {
		return unknown
	}
	configured, ok := row["collabAgent"]
	if !ok {
		return collabAgentSettings{}
	}
	var config map[string]json.RawMessage
	if json.Unmarshal(configured, &config) != nil || config == nil {
		return unknown
	}
	native, ok := config["nativeEnabled"]
	if !ok {
		return collabAgentSettings{}
	}
	var enabled *bool
	if json.Unmarshal(native, &enabled) != nil || enabled == nil {
		return unknown
	}
	if !*enabled {
		return collabAgentSettings{}
	}
	result := collabAgentSettings{NativeEnabled: true}
	if json.Unmarshal(config["advisorEnabled"], &result.AdvisorEnabled) == nil && result.AdvisorEnabled {
		_ = json.Unmarshal(config["advisorModel"], &result.AdvisorModel)
	}
	return result
}

func allPanelTools(value any) bool {
	keys, ok := value.([]any)
	if !ok || len(keys) < len(turnprep.AllBuiltInToolKeys) {
		return false
	}
	for _, key := range turnprep.AllBuiltInToolKeys {
		if !slices.Contains(keys, any(key)) {
			return false
		}
	}
	return true
}

func persistedPanelTools(raw any) bool {
	var encoded []byte
	switch v := raw.(type) {
	case nil:
		return true
	case string:
		encoded = []byte(v)
	case []byte:
		encoded = v
	default:
		return false
	}
	var value any
	if json.Unmarshal(encoded, &value) != nil {
		return false
	}
	if list, ok := value.([]any); ok {
		return len(list) == 1 && list[0] == "__auto__" || allPanelTools(list)
	}
	return value == nil || value == "__auto__"
}

func (s *Server) discoverPanel(ctx context.Context, p *nodebridge.TurnPrepareResponse, grant turnGrant, current func(context.Context) bool) *paneltools.Binding {
	model := p.ProviderID + ":" + p.ModelID
	if !grant.collab.NativeEnabled {
		return paneltools.Discover(ctx, s.Iab, p.ThreadID, grant.workspace, model)
	}
	if !grant.panelTools || p.ProviderID == "" || p.ModelID == "" || grant.workspace == "" || s.Workspaces == nil {
		return nil
	}
	_, allowed, err := s.Workspaces.ModelsBoundary(ctx, p.ThreadID)
	if err != nil || allowed != nil && !slices.Contains(allowed, model) {
		return nil
	}
	options := paneltools.Production{Current: current}
	advisor := grant.collab.AdvisorModel
	if grant.collab.AdvisorEnabled && os.Getenv("ALMA_ADVISOR_DELEGATE") != "0" && s.Bridge != nil && (allowed == nil || slices.Contains(allowed, advisor)) {
		if _, _, ok := embeddings.ParseModelString(advisor); ok && strings.TrimSpace(advisor) == advisor {
			options.AdvisorModel = advisor
			options.Review = s.Bridge.CollabReview
		}
	}
	return paneltools.DiscoverProduction(ctx, s.Iab, p.ThreadID, grant.workspace, model, options)
}

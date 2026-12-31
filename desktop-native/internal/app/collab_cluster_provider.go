package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/yetone/alma/desktop-native/internal/api"
)

const clusterCodexID = "plugin:openai-codex-auth:openai-codex"
const clusterCodexName = "OpenAI Codex (OAuth)"

// The picker never retains credentials. Only the selected destination, model and
// provider ID go into the sealed local profile, not into the cluster roster.
type clusterModel struct {
	ProviderID, Name, Model, Endpoint string
}

func (m clusterModel) key() string { return m.ProviderID + ":" + m.Model }

// Only an explicit per-Bot model has unambiguous ownership. Never guess the
// provider for a legacy bare model ID or borrow the private chat's model.
func clusterBotModel(b api.BotProfile) string {
	if b.Model == nil {
		return ""
	}
	key := strings.TrimSpace(*b.Model)
	provider, model, ok := strings.Cut(key, ":")
	if !ok || provider == "" || model == "" {
		return ""
	}
	return key
}

func (p swarmPolicy) checkInheritedBotModel(ctx context.Context, local *api.Client) error {
	if !p.InheritBotModel && !p.InheritGlobalModel {
		return nil
	}
	if p.InheritBotModel && (p.InheritGlobalModel || p.BotID == "" || p.RoomID != "") || p.ProviderID == "" || p.Model == "" || local == nil || local.Remote || !loopbackLink(local.Base) {
		return errSwarm
	}
	key := (clusterModel{ProviderID: p.ProviderID, Model: p.Model}).key()
	if p.InheritGlobalModel {
		list, err := local.ListBotsWithDefault(ctx)
		if err != nil || list.DefaultModel != key {
			return errSwarm
		}
		return nil
	}
	list, err := local.ListBots(ctx, false)
	if err != nil {
		return errSwarm
	}
	for _, b := range list.Bots {
		if b.ID == p.BotID && b.Enabled && b.DailyBudgetUsd == nil && clusterBotModel(b) == key {
			return nil
		}
	}
	return errSwarm
}

func clusterModels(providers []api.ProvConfig) []clusterModel {
	var models []clusterModel
	for _, p := range providers {
		name := p.Name
		if p.ID == clusterCodexID {
			name = clusterCodexName
		}
		if name == "" {
			name = p.ID
		}
		var responses map[string]bool
		if p.Type == "custom" {
			for _, m := range p.AvailableModels {
				if id, ok := m["id"].(string); ok && m["apiFormat"] == "openai-responses" {
					if responses == nil {
						responses = make(map[string]bool)
					}
					responses[id] = true
				}
			}
		}
		for _, model := range p.Models {
			endpoint, _ := clusterEndpoint(p, model, responses[model])
			if endpoint != "" {
				models = append(models, clusterModel{p.ID, name, model, endpoint})
			}
		}
	}
	return models
}

func (f *clusterForm) setModels(models []clusterModel) {
	f.models = models
	if len(models) == 0 {
		return
	}
	f.modelKey = "pick"
	f.modelOptions = []selOpt{{value: "pick", label: "选择 Provider 和模型"}}
	for _, m := range models {
		f.modelOptions = append(f.modelOptions, selOpt{value: m.key(), label: m.Name + " · " + m.Model})
	}
	f.modelOptions = append(f.modelOptions, selOpt{value: "", label: "手动填写接口和密钥"})
}

func (f *clusterForm) target() clusterModel {
	if f.modelKey == "" {
		return clusterModel{Model: strings.TrimSpace(f.model), Endpoint: strings.TrimSpace(f.endpoint)}
	}
	for _, m := range f.models {
		if m.key() == f.modelKey {
			return m
		}
	}
	return clusterModel{}
}

// API keys for key routes are redacted by /api/providers. Never substitute the
// default key for a routed one, or dispatch plugin/ACP credentials over HTTP.
func clusterEndpoint(p api.ProvConfig, model string, modelResponses bool) (string, string) {
	if p.Type == "plugin" || strings.HasPrefix(p.ID, "plugin:") {
		if p.ID == clusterCodexID && p.Type == "plugin" && p.PluginID == "openai-codex-auth" && p.IsAuthenticated && p.Enabled && model != "" && strings.TrimSpace(model) == model &&
			collabAdvisorEligible(api.Model{ID: model, ProviderID: p.ID, ProviderType: p.Type}) && (swarmPolicy{ProviderID: p.ID, Endpoint: clusterCodexName, Mode: "ask"}).destination() {
			return clusterCodexName, "codex-oauth"
		}
		return "", ""
	}
	if !p.Enabled || p.ID == "" || strings.TrimSpace(model) == "" || len(p.KeyRoutes) != 0 || (p.APIKey == "" && p.Type != "custom" && p.Type != "ollama") {
		return "", ""
	}
	base := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
	format := "openai-chat"
	switch p.Type {
	case "custom":
		if p.APIFormat != "" {
			format = p.APIFormat
		} else if p.IsResponseAPI {
			format = "openai-responses"
		}
		// Match resolveCustomApiFormat: only upgrade Chat, never override Anthropic.
		if format == "openai-chat" && modelResponses {
			format = "openai-responses"
		}
	case "anthropic":
		format = "anthropic"
		if base == "" {
			base = "https://api.anthropic.com/v1"
		}
	case "google", "gemini":
		format = "google"
		if base == "" {
			base = "https://generativelanguage.googleapis.com/v1beta"
		}
	case "openai", "deepseek", "openrouter", "ollama", "aihubmix", "moonshot", "zai-coding-plan", "kimi-coding-plan", "volcengine":
		if base == "" {
			base = provPredefByID(p.Type).baseURL
		}
		if p.Type == "openai" || p.IsResponseAPI {
			format = "openai-responses"
		}
	default:
		return "", ""
	}
	if base == "" {
		return "", ""
	}
	var suffix string
	switch format {
	case "openai-chat":
		suffix = "/chat/completions"
	case "openai-responses":
		suffix = "/responses"
	case "anthropic":
		if !strings.HasSuffix(base, "/v1") && !strings.HasSuffix(base, "/messages") {
			base += "/v1"
		}
		suffix = "/messages"
	case "google":
		suffix = "/models/" + url.PathEscape(strings.TrimPrefix(model, "models/")) + ":generateContent"
	default:
		return "", ""
	}
	endpoint := strings.TrimSuffix(base, suffix) + suffix
	if !(swarmPolicy{Endpoint: endpoint}).destination() {
		return "", ""
	}
	return endpoint, format
}

type clusterProvider struct {
	codexBase     string
	format, key   string
	maxCompletion bool
	headers       http.Header
}

func (p swarmPolicy) resolveProvider(ctx context.Context, local *api.Client) (clusterProvider, error) {
	if err := p.checkInheritedBotModel(ctx, local); err != nil {
		return clusterProvider{}, err
	}
	if p.ProviderID == "" {
		return clusterProvider{format: "openai-chat", key: p.Key}, nil
	}
	if local == nil || local.Remote || !loopbackLink(local.Base) || p.Key != "" {
		return clusterProvider{}, errSwarm
	}
	providers, err := local.ProvList(ctx)
	if err != nil {
		return clusterProvider{}, errSwarm
	}
	for _, config := range providers {
		if config.ID != p.ProviderID || !slices.Contains(config.Models, p.Model) {
			continue
		}
		var metadata map[string]any
		for _, m := range config.AvailableModels {
			if m["id"] == p.Model {
				metadata = m
				break
			}
		}
		endpoint, format := clusterEndpoint(config, p.Model, metadata["apiFormat"] == "openai-responses")
		if endpoint == "" || endpoint != p.Endpoint {
			return clusterProvider{}, errSwarm
		}
		if format == "codex-oauth" {
			if !p.destination() {
				return clusterProvider{}, errSwarm
			}
			return clusterProvider{format: format, codexBase: local.Base}, nil
		}
		provider := clusterProvider{format: format, key: config.APIKey, maxCompletion: config.UseMaxCompletionTokens, headers: make(http.Header)}
		merge := func(raw string) bool {
			if raw == "" {
				return true
			}
			var headers map[string]string
			if json.Unmarshal([]byte(raw), &headers) != nil {
				return false
			}
			for name, value := range headers {
				switch http.CanonicalHeaderKey(name) {
				case "Host", "Content-Length", "Transfer-Encoding", "Proxy-Authorization":
					return false
				}
				provider.headers.Set(name, value)
			}
			return true
		}
		if !merge(config.CustomHeaders) {
			return clusterProvider{}, errSwarm
		}
		raw, _ := metadata["customHeaders"].(string)
		if !merge(raw) {
			return clusterProvider{}, errSwarm
		}
		return provider, nil
	}
	return clusterProvider{}, errSwarm
}

// Keep the discussion boundary: two messages, no tools, no history, and the
// exact output ceiling approved for this speaker. Never merge arbitrary bodies.
func (v clusterProvider) request(ctx context.Context, p swarmPolicy, system string, x swarmItem) (*http.Request, error) {
	var body map[string]any
	headers := make(http.Header)
	endpoint := p.Endpoint
	switch v.format {
	case "codex-oauth":
		if !loopbackLink(v.codexBase) || p.ProviderID != clusterCodexID || !p.destination() {
			return nil, errSwarm
		}
		endpoint = v.codexBase + "/api/collab/codex/draft"
		headers.Set("X-Alma-Team-Model", "codex")
		body = map[string]any{"model": p.Model, "system": system, "text": x.Text, "limit": x.Limit}
	case "google":
		part := func(text string) any { return map[string]any{"parts": []map[string]string{{"text": text}}} }
		body = map[string]any{"systemInstruction": part(system), "contents": []any{part(x.Text)}, "generationConfig": map[string]int{"maxOutputTokens": x.Limit}}
		if v.key != "" {
			headers.Set("x-goog-api-key", v.key)
		}
	case "anthropic":
		body = map[string]any{"model": p.Model, "system": system, "max_tokens": x.Limit, "messages": []map[string]string{{"role": "user", "content": x.Text}}}
		headers.Set("anthropic-version", "2023-06-01")
		if v.key != "" {
			headers.Set("x-api-key", v.key)
		}
	default:
		if v.format == "openai-responses" {
			body = map[string]any{"model": p.Model, "instructions": system, "input": x.Text, "max_output_tokens": x.Limit, "store": false}
		} else {
			limit := "max_tokens"
			if v.maxCompletion {
				limit = "max_completion_tokens"
			}
			body = map[string]any{"model": p.Model, limit: x.Limit, "messages": []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": x.Text}}}
		}
		if v.key != "" {
			headers.Set("Authorization", "Bearer "+v.key)
		}
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	for k, values := range v.headers {
		headers[k] = values
	}
	headers.Set("Content-Type", "application/json")
	req.Header = headers
	return req, nil
}

func (v clusterProvider) answer(r io.Reader) (string, int) {
	if v.format == "codex-oauth" {
		var draft struct {
			Text string
			Used *int
		}
		if json.NewDecoder(r).Decode(&draft) != nil || draft.Used == nil {
			return "", 0
		}
		return strings.TrimSpace(draft.Text), *draft.Used
	}
	type block struct {
		Type, Text string
		Thought    bool
	}
	var result struct {
		Choices []struct{ Message struct{ Content string } }
		Output  []struct {
			Type    string
			Content []block
		}
		Content    []block
		Candidates []struct{ Content struct{ Parts []block } }
		Usage      struct {
			Completion int `json:"completion_tokens"`
			Output     int `json:"output_tokens"`
		}
		UsageMetadata struct{ CandidatesTokenCount, ThoughtsTokenCount int }
	}
	if json.NewDecoder(r).Decode(&result) != nil {
		return "", 0
	}
	var parts []string
	used := result.Usage.Output
	switch v.format {
	case "google":
		if len(result.Candidates) != 1 {
			return "", 0
		}
		for _, part := range result.Candidates[0].Content.Parts {
			if !part.Thought {
				parts = append(parts, part.Text)
			}
		}
		used = result.UsageMetadata.CandidatesTokenCount + result.UsageMetadata.ThoughtsTokenCount
	case "anthropic":
		for _, part := range result.Content {
			if part.Type == "text" {
				parts = append(parts, part.Text)
			}
		}
	case "openai-responses":
		for _, item := range result.Output {
			if item.Type == "message" {
				for _, part := range item.Content {
					if part.Type == "output_text" {
						parts = append(parts, part.Text)
					}
				}
			}
		}
	default:
		if len(result.Choices) != 1 {
			return "", 0
		}
		return strings.TrimSpace(result.Choices[0].Message.Content), result.Usage.Completion
	}
	return strings.TrimSpace(strings.Join(parts, "\n")), used
}

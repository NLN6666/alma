package turns

import (
	"context"
	"slices"
	"time"

	"github.com/yetone/alma/server-go/ai/jsjson"
	"github.com/yetone/alma/server-go/ai/provider"
	"github.com/yetone/alma/server-go/internal/paneltools"
)

// Report only the granted function names in the successful Responses request.
// Never retain the request, its input, schemas, credentials or tool arguments.
type panelRequestModel struct {
	provider.LanguageModel
	binding *paneltools.Binding
	host    paneltools.Host
}

func (m *panelRequestModel) DoStream(ctx context.Context, opts provider.CallOptions) (*provider.StreamResult, error) {
	result, err := m.LanguageModel.DoStream(ctx, opts)
	if err != nil || result == nil || result.Request == nil || m.host == nil || !m.host.Connected() {
		return result, err
	}
	body, ok := result.Request.Body.(*jsjson.Object)
	if !ok {
		return result, nil
	}
	raw, _ := body.Get("tools")
	tools, _ := raw.([]any)
	b := m.binding
	names := []string{}
	for _, value := range tools {
		if fn, ok := value.(*jsjson.Object); ok && fn.GetString("type") == "function" && slices.Contains(b.Tools, fn.GetString("name")) {
			names = append(names, fn.GetString("name"))
		}
	}
	report := map[string]any{"action": "native", "tool": "request-tools", "thread": b.Thread, "workspaceId": b.Workspace, "model": b.Model, "ref": b.Ref, "wireTools": names}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		m.host.Request(ctx, "collab", report)
	}()
	return result, nil
}

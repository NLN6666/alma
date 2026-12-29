package mcpclient

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/jsonx"
)

// BridgePath is the internal endpoint Node's MCPClientManager calls when
// the Go server owns the connections (electron/mcp-client.ts, go-bridge(mcp)).
// The caller checks the per-launch secret before ServeBridge.
const BridgePath = "/__alma_go/mcp"

// ServeBridge runs one op for Node: {op, ...} in, 200 {...} or 200
// {error: {message, code?, data?}} out. Every answer carries the state
// after the op (Node keeps the newest by seq).
func (m *Manager) ServeBridge(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(io.LimitReader(r.Body, httpx.BodyLimit))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	v, err := jsonx.Parse(data)
	req, ok := jsonx.AsObject(v)
	if err != nil || !ok {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	// Node's callers are not cancelled when a socket drops; neither are these.
	ctx := context.WithoutCancel(r.Context())
	str := func(k string) string { s, _ := req.Val(k).(string); return s }
	out := jsonx.NewObject()
	var opErr error
	switch req.Val("op") {
	case "initialize":
		m.Initialize(ctx)
	case "refresh":
		opErr = m.Refresh(ctx)
	case "reconnect":
		ok, msg := m.Reconnect(ctx, str("name"))
		out.Set("success", ok)
		if !ok {
			out.Set("error", msg)
		}
	case "callTool":
		args, has := req.Get("args")
		var res any
		res, opErr = m.CallTool(WithSession(ctx, str("session")), str("serverName"), str("toolName"), args, has)
		if opErr == nil {
			out.Set("result", res)
		}
	case "configuredRead":
		seq, _ := req.Val("seq").(float64)
		var res any
		if seq <= 0 || float64(int64(seq)) != seq {
			opErr = errors.New("STALE_CONTEXT")
			break
		}
		res, opErr = m.ConfiguredRead(WithSession(ctx, str("session")), int64(seq), str("serverName"), str("toolName"), req.Val("args"))
		if opErr == nil {
			out.Set("result", res)
		}
	case "readResource":
		var res *jsonx.Object
		res, opErr = m.ReadResource(ctx, str("serverName"), str("uri"))
		if opErr == nil {
			out.Set("result", res)
		}
	case "subscribe":
		opErr = m.Subscribe(ctx, str("serverName"), str("uri"))
	case "unsubscribe":
		m.Unsubscribe(ctx, str("serverName"), str("uri"))
	case "state":
	default:
		http.Error(w, "unknown op", http.StatusBadRequest)
		return
	}
	if opErr != nil {
		e := jsonx.NewObject()
		e.Set("message", opErr.Error())
		var me *McpError
		if errors.As(opErr, &me) {
			e.Set("message", me.Message)
			e.Set("code", me.Code)
			if me.Data != nil {
				e.Set("data", me.Data)
			}
		}
		out.Set("error", e)
	}
	out.Set("state", m.View().JSON())
	httpx.JSON(w, r, 200, out)
}

// ConfiguredRead uses the settings adapter's published snapshot. Never
// resolve its name against a replacement connection during a reconnect.
func (m *Manager) ConfiguredRead(ctx context.Context, seq int64, name, tool string, args any) (any, error) {
	view := m.View()
	sv, err := m.ready(name)
	if err != nil || seq != view.Seq {
		return nil, errors.New("STALE_CONTEXT")
	}
	var selected *jsonx.Object
	for _, s := range view.Servers {
		if s.Name == name && s.Initialized {
			for _, def := range s.Tools {
				if def.Val("name") == tool {
					selected = def
				}
			}
		}
	}
	current := func() bool {
		authority, ok := m.BoundAuthority(name)
		if !ok || authority != nil || m.View() != view || m.get(name) != sv {
			return false
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, def := range sv.tools {
			if def == selected {
				return true
			}
		}
		return false
	}
	if selected == nil || !current() {
		return nil, errors.New("SCOPE_DENIED")
	}
	result, err := m.callOn(ctx, sv, tool, args, true)
	if !current() {
		return nil, errors.New("STALE_CONTEXT")
	}
	return result, err
}

package turns

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"

	"github.com/yetone/alma/server-go/ai/jsjson"
	"github.com/yetone/alma/server-go/internal/mcpclient"
	"github.com/yetone/alma/server-go/internal/nodebridge"
	"github.com/yetone/alma/server-go/internal/paneltools"
	"github.com/yetone/alma/server-go/internal/toolpolicy"
)

// HostPolicyOptions configures host-derived per-turn tool policy assembly.
type HostPolicyOptions struct {
	Account             string
	Workspace           string
	AllowedProjects     []string
	AllowedServers      []string
	DisabledTools       []string
	TrustedServers      map[string]bool
	ToolOverrides       map[string]toolpolicy.ToolOverride
	AllowUnknownForMain bool // true only when caller provides an interactive Approve handler
	Approve             func(name string, args map[string]any) bool
	Revalidate          func() (revoked bool, liveCatalogRev string)
	UncertainStore      *toolpolicy.UncertainWriteStore
	LocalSearch         *bool // nil = read ALMA_MCP_SEARCH != "legacy"
}

// trustedCoreBuiltinOverride returns host-verified Effect metadata for built-in
// Alma core tools. Third-party MCP tools are NEVER populated here.
func trustedCoreBuiltinOverride(name string) (toolpolicy.ToolOverride, bool) {
	roLocal := func(op toolpolicy.Operation, res string) toolpolicy.ToolOverride {
		return toolpolicy.ToolOverride{
			Operation: op,
			Resource:  []string{res},
			Effect: &toolpolicy.Effect{
				ReadOnly:    toolpolicy.BoolPtr(true),
				Destructive: toolpolicy.BoolPtr(false),
				Idempotent:  toolpolicy.BoolPtr(true),
				External:    toolpolicy.BoolPtr(false),
			},
			Evidence: &toolpolicy.EffectEvidence{
				ReadOnly:    toolpolicy.EvidenceAdapter,
				Destructive: toolpolicy.EvidenceAdapter,
				Idempotent:  toolpolicy.EvidenceAdapter,
				External:    toolpolicy.EvidenceAdapter,
			},
		}
	}
	rwLocal := func(op toolpolicy.Operation, res string, destructive bool) toolpolicy.ToolOverride {
		return toolpolicy.ToolOverride{
			Operation: op,
			Resource:  []string{res},
			Effect: &toolpolicy.Effect{
				ReadOnly:    toolpolicy.BoolPtr(false),
				Destructive: toolpolicy.BoolPtr(destructive),
				Idempotent:  toolpolicy.BoolPtr(false),
				External:    toolpolicy.BoolPtr(false),
			},
			Evidence: &toolpolicy.EffectEvidence{
				ReadOnly:    toolpolicy.EvidenceAdapter,
				Destructive: toolpolicy.EvidenceAdapter,
				Idempotent:  toolpolicy.EvidenceAdapter,
				External:    toolpolicy.EvidenceAdapter,
			},
		}
	}
	switch name {
	case "CollabReview", "CollabContext", "CollabSearch", "CollabRead", "CollabReadWorkspace", "CollabOpen", "CollabStartTask", "CollabSubmit", "CollabComment", "CollabChecklist", "CollabUpload", "CollabWorkspaceComment", "CollabWorkspaceSubmit", "CollabSetPolicy":
		ov := roLocal(toolpolicy.OpRead, "task")
		if name == "CollabSearch" {
			ov.Operation = toolpolicy.OpSearch
		}
		if !paneltools.Read(name) {
			ov = rwLocal(toolpolicy.OpExecute, "task", false)
			switch name {
			case "CollabComment", "CollabWorkspaceComment", "CollabUpload":
				ov.Operation = toolpolicy.OpCreate
			case "CollabChecklist", "CollabSetPolicy":
				ov.Operation = toolpolicy.OpUpdate
			}
		}
		ov.Effect.External = toolpolicy.BoolPtr(name != "CollabOpen")
		return ov, true
	case "Read":
		return roLocal(toolpolicy.OpRead, "file"), true
	case "Glob":
		return roLocal(toolpolicy.OpSearch, "file"), true
	case "Grep":
		return roLocal(toolpolicy.OpSearch, "file"), true
	case "ToolSearch":
		return roLocal(toolpolicy.OpSearch, "tool"), true
	case "BashOutput":
		return roLocal(toolpolicy.OpRead, "shell"), true
	case "TaskOutput":
		return roLocal(toolpolicy.OpRead, "task"), true
	case "widgetReadme", "widgetRenderer", "pieChart", "barChart":
		return roLocal(toolpolicy.OpRead, "widget"), true
	case "Write":
		return rwLocal(toolpolicy.OpCreate, "file", true), true
	case "Edit":
		return rwLocal(toolpolicy.OpUpdate, "file", false), true
	case "Bash", "KillShell", "run_script":
		return rwLocal(toolpolicy.OpExecute, "shell", true), true
	case "Task", "Skill", "SlashCommand":
		return rwLocal(toolpolicy.OpExecute, "task", false), true
	case "WebFetch":
		return toolpolicy.ToolOverride{
			Operation: toolpolicy.OpRead,
			Resource:  []string{"web"},
			Effect: &toolpolicy.Effect{
				ReadOnly:    toolpolicy.BoolPtr(true),
				Destructive: toolpolicy.BoolPtr(false),
				Idempotent:  toolpolicy.BoolPtr(true),
				External:    toolpolicy.BoolPtr(true),
			},
			Evidence: &toolpolicy.EffectEvidence{
				ReadOnly:    toolpolicy.EvidenceAdapter,
				Destructive: toolpolicy.EvidenceAdapter,
				Idempotent:  toolpolicy.EvidenceAdapter,
				External:    toolpolicy.EvidenceAdapter,
			},
		}, true
	case "WebSearch":
		return toolpolicy.ToolOverride{
			Operation: toolpolicy.OpSearch,
			Resource:  []string{"web"},
			Effect: &toolpolicy.Effect{
				ReadOnly:    toolpolicy.BoolPtr(true),
				Destructive: toolpolicy.BoolPtr(false),
				Idempotent:  toolpolicy.BoolPtr(true),
				External:    toolpolicy.BoolPtr(true),
			},
			Evidence: &toolpolicy.EffectEvidence{
				ReadOnly:    toolpolicy.EvidenceAdapter,
				Destructive: toolpolicy.EvidenceAdapter,
				Idempotent:  toolpolicy.EvidenceAdapter,
				External:    toolpolicy.EvidenceAdapter,
			},
		}, true
	}
	return toolpolicy.ToolOverride{}, false
}

// BuildHostToolPolicy constructs an isolated per-turn toolpolicy.Session from
// trusted host state (live MCP snapshot, host-prepared turn tool definitions,
// manual/disabled InitialActiveTools, and turn identity). It never reads roles,
// effects, or credentials from model/client arguments and uses no mock identity.
func BuildHostToolPolicy(p *nodebridge.TurnPrepareResponse, host MCPHost, opts HostPolicyOptions) *toolpolicy.Session {
	if p == nil {
		return nil
	}
	var snap *mcpclient.Snapshot
	if host != nil {
		snap = host.View()
	}

	// Build collision-free API names for live MCP tools when present.
	var pairs [][2]string
	if snap != nil {
		for _, sv := range snap.Servers {
			for _, tl := range sv.Tools {
				n, _ := tl.Val("name").(string)
				pairs = append(pairs, [2]string{sv.Name, n})
			}
		}
	}
	uniqueIDs := mcpclient.UniqueToolIDs(pairs)

	seenKeys := map[string]bool{}
	var records []toolpolicy.ToolRecord
	overrides := make(map[string]toolpolicy.ToolOverride, len(opts.ToolOverrides)+16)
	for k, v := range opts.ToolOverrides {
		overrides[k] = v
	}
	classifyOpts := toolpolicy.ClassifyOptions{
		Overrides:      overrides,
		TrustedServers: opts.TrustedServers,
	}

	// 1. Live MCP tools from host snapshot (preserving raw annotations, _meta, inputSchema).
	if snap != nil {
		for _, sv := range snap.Servers {
			for _, tl := range sv.Tools {
				name, _ := tl.Val("name").(string)
				if name == "" {
					continue
				}
				desc, _ := tl.Val("description").(string)
				var schema map[string]any
				if is, ok := tl.Get("inputSchema"); ok {
					_ = json.Unmarshal([]byte(jsjson.MarshalString(fromJSONX(is))), &schema)
				}
				var ann map[string]any
				if a, ok := tl.Get("annotations"); ok {
					_ = json.Unmarshal([]byte(jsjson.MarshalString(fromJSONX(a))), &ann)
				}
				var meta map[string]any
				if m, ok := tl.Get("_meta"); ok {
					_ = json.Unmarshal([]byte(jsjson.MarshalString(fromJSONX(m))), &meta)
				}
				key := toolpolicy.CanonicalKey(toolpolicy.SourceMCP, sv.Name, name)
				if seenKeys[key] {
					continue
				}
				seenKeys[key] = true
				apiName := uniqueIDs[mcpclient.CanonicalToolKey(sv.Name, name)]
				if apiName == "" {
					apiName = mcpclient.ToolID(sv.Name, name)
				}
				records = append(records, toolpolicy.ClassifyTool(toolpolicy.ToolInput{
					Key:         key,
					APIName:     apiName,
					Source:      toolpolicy.SourceMCP,
					ServerID:    sv.Name,
					NativeName:  name,
					Description: desc,
					InputSchema: schema,
					Annotations: ann,
					Meta:        meta,
				}, classifyOpts))
			}
		}
	}

	// 2. Host-prepared turn tools (builtin / plugin / MCP entries not already in snapshot).
	for _, def := range p.Tools {
		if def.Name == "" {
			continue
		}
		src := toolpolicy.SourceBuiltin
		serverID := ""
		nativeName := def.Name
		if def.MCP != nil && def.MCP.Server != "" && def.MCP.Tool != "" {
			src = toolpolicy.SourceMCP
			serverID = def.MCP.Server
			nativeName = def.MCP.Tool
		} else if strings.HasPrefix(def.Name, "plugin--") {
			src = toolpolicy.SourcePlugin
		}
		key := toolpolicy.CanonicalKey(src, serverID, nativeName)
		if seenKeys[key] {
			continue
		}
		seenKeys[key] = true
		var schema map[string]any
		if len(def.InputSchema) > 0 {
			_ = json.Unmarshal(def.InputSchema, &schema)
		}
		if src == toolpolicy.SourceBuiltin {
			if ov, ok := trustedCoreBuiltinOverride(nativeName); ok {
				if _, exists := overrides[key]; !exists {
					overrides[key] = ov
				}
			}
		}
		records = append(records, toolpolicy.ClassifyTool(toolpolicy.ToolInput{
			Key:         key,
			APIName:     def.Name,
			Source:      src,
			ServerID:    serverID,
			NativeName:  nativeName,
			Description: def.Description,
			InputSchema: schema,
		}, classifyOpts))
	}

	// 3. Derive mode and explicit allowlist strictly from host InitialActiveTools.
	mode := "auto"
	var allowedTools []string
	if p.InitialActiveTools != nil {
		init := *p.InitialActiveTools
		if len(init) == 0 {
			mode = "disabled"
			allowedTools = []string{}
		} else if !slices.Contains(init, "ToolSearch") {
			mode = "manual"
			allowedTools = append([]string(nil), init...)
		}
	}

	principalID := "thread:" + p.ThreadID
	if opts.Account != "" {
		principalID = "account:" + opts.Account
	}
	workspace := opts.Workspace
	if workspace == "" {
		workspace = p.ThreadID
	}

	allowUnknown := opts.AllowUnknownForMain && opts.Approve != nil
	pctx := &toolpolicy.PrincipalContext{
		RequestID:       p.TurnID,
		PrincipalID:     principalID,
		Account:         opts.Account,
		Role:            toolpolicy.RoleMain,
		Workspace:       workspace,
		Mode:            mode,
		AllowedProjects: append([]string(nil), opts.AllowedProjects...),
		AllowedServers:  cloneStringSliceNil(opts.AllowedServers),
		AllowedTools:    allowedTools,
		DisabledTools:   append([]string(nil), opts.DisabledTools...),
		PolicyRevision:  "host-" + mode,
		State:           &toolpolicy.BusinessState{AllowUnknown: allowUnknown},
	}

	sess := toolpolicy.NewSession(records, pctx)
	if opts.UncertainStore != nil {
		sess.SetUncertainWriteStore(opts.UncertainStore)
	}
	if opts.Approve != nil {
		sess.SetApprovalHandler(opts.Approve)
	}
	if opts.Revalidate != nil {
		sess.SetRevalidator(opts.Revalidate)
	}
	local := os.Getenv("ALMA_MCP_SEARCH") != "legacy"
	if opts.LocalSearch != nil {
		local = *opts.LocalSearch
	}
	sess.SetLocalMode(local)
	return sess
}

func cloneStringSliceNil(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// initTurnPolicy initializes the isolated per-turn policy from Runner.BuildToolPolicy
// if not already set on t.policy or Runner.ToolPolicy.
func (t *turn) initTurnPolicy(ctx context.Context) {
	if t == nil || t.r == nil {
		return
	}
	if t.policy != nil || t.r.ToolPolicy != nil {
		return
	}
	if t.r.BuildToolPolicy != nil {
		t.policy = t.r.BuildToolPolicy(ctx, t.p, t.mcpHost())
	}
}

func (t *turn) activePolicy() *toolpolicy.Session {
	if t == nil {
		return nil
	}
	if t.policy != nil {
		return t.policy
	}
	if t.r != nil {
		return t.r.ToolPolicy
	}
	return nil
}

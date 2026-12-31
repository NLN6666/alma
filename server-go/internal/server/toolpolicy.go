package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/mcpclient"
	"github.com/yetone/alma/server-go/internal/nodebridge"
	"github.com/yetone/alma/server-go/internal/paneltools"
	"github.com/yetone/alma/server-go/internal/toolapproval"
	"github.com/yetone/alma/server-go/internal/toolpolicy"
	"github.com/yetone/alma/server-go/internal/turns"
	"github.com/yetone/alma/server-go/internal/turntools"
)

type hostPolicyState struct {
	mu              sync.RWMutex
	uncertainWrites *toolpolicy.UncertainWriteStore
	revokedThreads  map[string]uint64
	revokedAccounts map[string]uint64
}

func (s *Server) policyState() *hostPolicyState {
	s.policyOnce.Do(func() {
		s.policy.uncertainWrites = toolpolicy.NewUncertainWriteStore()
		s.policy.revokedThreads = map[string]uint64{}
		s.policy.revokedAccounts = map[string]uint64{}
	})
	return &s.policy
}

// RevokeTurnPolicy marks a thread or account revoked on the host so active
// sessions fail closed immediately on the next dispatch check (even when
// mcpclient.Snapshot.Seq has not changed — Delta B3).
func (s *Server) RevokeTurnPolicy(threadID, account string) {
	st := s.policyState()
	st.mu.Lock()
	if threadID != "" {
		st.revokedThreads[threadID]++
	}
	if account != "" {
		st.revokedAccounts[account]++
	}
	st.mu.Unlock()
}

func (s *Server) policyGeneration(threadID, account string) [2]uint64 {
	st := s.policyState()
	st.mu.RLock()
	defer st.mu.RUnlock()
	return [2]uint64{st.revokedThreads[threadID], st.revokedAccounts[account]}
}

func (s *Server) newApprovals() *toolapproval.Dispatcher {
	return &toolapproval.Dispatcher{DB: s.DB, Phones: s.phonesPaired, Notify: s.pushApproval, ShownThread: s.shownThread, OnRevoke: func(id string) { s.RevokeTurnPolicy(id, "") }}
}

func (s *Server) newTurnRunner(b turns.Bridge, th turns.Broadcaster) *turns.Runner {
	r := turns.New(b, s.DB, th)
	r.Approvals = s.Approvals
	r.BuildToolPolicy = s.preparePolicy
	r.AdmitTool = s.admittedTool
	r.MCP = func() turns.MCPHost {
		if s.MCP == nil {
			return nil
		}
		return s.MCP
	}
	return r
}

// Read from the host, never model arguments. Keep credential material local.
type turnGrant struct {
	account, workspace string
	revision           [32]byte
	collab             collabAgentSettings
	panelTools         bool
	invalid            bool
}

func (s *Server) turnGrant(ctx context.Context, p *nodebridge.TurnPrepareResponse) turnGrant {
	g := turnGrant{collab: s.readCollabAgent(ctx)}
	db := s.DB()
	if db == nil || p == nil {
		return g
	}
	var fields [8]any
	// The Codex plugin resolved the parent model before preparation. There
	// is no SQL provider account to authorize bound MCP adapters with.
	err := db.QueryRowContext(ctx, `SELECT coalesce(t.workspace_id,''),coalesce(p.copilot_account_id,p.id,''),
	t.model,t.tools,w.path,w.project_config,p.base_url,p.api_key,p.key_routes,
	(SELECT json_group_array(json_array(server_id,client_id,resource_url,scope,access_token,expires_at)) FROM mcp_oauth_tokens)
	FROM chat_threads t LEFT JOIN workspaces w ON w.id=t.workspace_id
	LEFT JOIN providers p ON p.id=? WHERE t.id=? AND (p.enabled=1 OR (p.id IS NULL AND ?))
	AND (t.workspace_id IS NULL OR (w.id IS NOT NULL AND w.archived_at IS NULL))`,
		p.ProviderID, p.ThreadID, p.ProviderID == codexPluginProvider).Scan(&g.workspace, &g.account, &fields[0], &fields[1], &fields[2], &fields[3], &fields[4], &fields[5], &fields[6], &fields[7])
	if err != nil {
		g.invalid = true
		return g
	}
	g.panelTools = persistedPanelTools(fields[1])
	raw, _ := json.Marshal(fields)
	g.revision = sha256.Sum256(raw)
	return g
}

// UncertainWrites returns the host-level cross-turn UncertainWriteStore (Delta B4).
func (s *Server) UncertainWrites() *toolpolicy.UncertainWriteStore {
	return s.policyState().uncertainWrites
}

func samePanelScope(b *paneltools.Binding, a *mcpclient.Authority) bool {
	return a != nil && b.Workspace != "" && b.Scope == "workspace" && b.Account != "" &&
		a.WorkspaceID == b.Workspace && a.AccountID == b.Account &&
		len(a.ProjectIDs) == 1 && slices.Contains(b.Projects, a.ProjectIDs[0]) && hex.EncodeToString(a.Endpoint[:]) == b.Endpoint
}

// preparePolicy filters the actual request before the runner builds its tool set.
func (s *Server) preparePolicy(ctx context.Context, p *nodebridge.TurnPrepareResponse, host turns.MCPHost) *toolpolicy.Session {
	if p == nil {
		return nil
	}
	grant := s.turnGrant(ctx, p)
	gen := s.policyGeneration(p.ThreadID, grant.account)
	current := func(ctx context.Context) bool {
		return !grant.invalid && ctx.Err() == nil && s.policyGeneration(p.ThreadID, grant.account) == gen && s.turnGrant(ctx, p) == grant
	}
	p.PanelNativeOnly = grant.collab.nativeOnly()
	s.prepareTurnTools(ctx, p, host, &grant, current)
	sess := s.buildGrantedTurnToolPolicy(ctx, p, host, grant, gen)
	// The live snapshot supplies metadata, never additional capabilities.
	var records []toolpolicy.ToolRecord
	for _, d := range p.Tools {
		r, ok := sess.Resolve(d.Name)
		if ok && (d.MCP == nil || r.ServerID == d.MCP.Server && r.NativeName == d.MCP.Tool) {
			r.PanelPreferred = d.PanelPreferred
			records = append(records, r)
		}
	}
	sess.SetCatalog(records)
	visible := sess.VisibleNames()
	p.Tools = slices.DeleteFunc(p.Tools, func(d nodebridge.TurnTool) bool { return !visible[d.Name] })
	return sess
}

func (s *Server) prepareTurnTools(ctx context.Context, p *nodebridge.TurnPrepareResponse, host turns.MCPHost, grant *turnGrant, current func(context.Context) bool) {
	var tools, servers []string
	if s.Workspaces != nil {
		var err error
		_, _, tools, servers, err = s.Workspaces.ToolBoundary(ctx, p.ThreadID)
		if err != nil {
			grant.invalid = true
		}
	}
	if tools != nil {
		for _, c := range turntools.Companions {
			if slices.Contains(tools, c.Parent) {
				tools = append(tools, c.With...)
			}
		}
		tools = append(tools, "AttemptCompletion")
	}
	filtered := make([]nodebridge.TurnTool, 0, len(p.Tools))
	var defaults []string
	for _, d := range p.Tools {
		if d.MCP == nil && (strings.HasPrefix(strings.ToLower(d.Name), "collab") || strings.HasPrefix(strings.ToLower(d.Name), "plugin--collab")) {
			continue
		}
		if grant.invalid {
			break
		}
		if d.MCP == nil {
			if !s.admittedTool(d.Name) || strings.Contains(d.Name, "__") || tools != nil && !slices.Contains(tools, d.Name) {
				continue
			}
			defaults = append(defaults, d.Name)
		} else if host == nil || servers != nil && !slices.Contains(servers, d.MCP.Server) {
			continue
		} else if s.MCP != nil && d.MCP.Tool != "" {
			a, ok := s.MCP.BoundAuthority(d.MCP.Server)
			if !ok || a != nil && (grant.workspace != a.WorkspaceID || grant.account == "") {
				continue
			}
		}
		filtered = append(filtered, d)
	}
	p.Tools = filtered
	auto := !grant.invalid && tools == nil && p.InitialActiveTools != nil && slices.Contains(*p.InitialActiveTools, "ToolSearch")
	autoPanel := auto && !p.BgResume && !p.IsAcpProvider && slices.Contains(defaults, "ToolSearch")
	foreground, all := p.PanelForeground, p.PanelAllTools
	if p.GoEntered != nil {
		foreground, all = p.GoEntered.PanelForeground, p.GoEntered.PanelAllTools
	}
	// The picked-tool gate strips ToolSearch even for the complete list.
	// Never restore it or turn a partial selection into an unrestricted one.
	allPanel := all && !grant.invalid && tools == nil && !p.BgResume && !p.IsAcpProvider && p.InitialActiveTools != nil && len(defaults) > 0
	productionPanel := (autoPanel || allPanel) && foreground && grant.panelTools && grant.collab.NativeEnabled && !s.isLeadThread(p.ThreadID)
	if (s.Iab == nil || !s.Iab.Connected()) && (auto && paneltools.Enabled() || productionPanel && p.PanelNativeOnly) {
		p.PanelInstructions = "Collab requires the connected desktop. Do not use alternate channels."
	}
	if s.Iab != nil && (productionPanel || autoPanel && !p.PanelNativeOnly) {
		if b := s.discoverPanel(ctx, p, *grant, current); b != nil {
			p.PanelInstructions = b.Instructions()
			if s.MCP != nil && b.Endpoint != "" && b.Account != "" {
				for i := range p.Tools {
					d := &p.Tools[i]
					if d.MCP == nil {
						continue
					}
					a, ok := s.MCP.BoundAuthority(d.MCP.Server)
					if !ok || a == nil || a.WorkspaceID != b.Workspace || a.AccountID != b.Account || hex.EncodeToString(a.Endpoint[:]) != b.Endpoint {
						continue
					}
					d.PanelAlternative = b
					// Workspace file submission is narrower than submit_task.
					equivalent := map[string]string{"get_task": "CollabReadWorkspace", "comment_task": "CollabWorkspaceComment"}
					d.PanelPreferred = samePanelScope(b, a) && slices.Contains(b.Tools, equivalent[d.MCP.Tool]) && !slices.Contains(*p.InitialActiveTools, d.Name)
				}
			}
			for _, name := range b.Tools {
				spec := paneltools.Specs[name]
				p.Tools = append(p.Tools, nodebridge.TurnTool{Name: name, Description: spec.Description, Type: "function", InputSchema: spec.InputSchema, Panel: b})
				if allPanel && b.IsProduction() || b.InitiallyActive(name) && (b.IsProduction() || s.admittedTool(name)) {
					*p.InitialActiveTools = append(*p.InitialActiveTools, name)
				}
			}
		}
	}
	if p.InitialActiveTools == nil && len(defaults) < len(filtered) {
		p.InitialActiveTools = &defaults
	}
}

func (s *Server) buildTurnToolPolicy(ctx context.Context, p *nodebridge.TurnPrepareResponse, host turns.MCPHost) *toolpolicy.Session {
	grant := s.turnGrant(ctx, p)
	if p == nil {
		return nil
	}
	return s.buildGrantedTurnToolPolicy(ctx, p, host, grant, s.policyGeneration(p.ThreadID, grant.account))
}

func (s *Server) buildGrantedTurnToolPolicy(ctx context.Context, p *nodebridge.TurnPrepareResponse, host turns.MCPHost, grant turnGrant, gen [2]uint64) *toolpolicy.Session {
	st := s.policyState()
	opts := turns.HostPolicyOptions{
		Account: grant.account, Workspace: grant.workspace,
		UncertainStore: st.uncertainWrites,
	}
	// Grant effects only for explicitly bound local adapters. The remote
	// description and annotations cannot opt into a trusted projection.
	if s.MCP != nil && host == s.MCP && p != nil {
		opts.ToolOverrides = map[string]toolpolicy.ToolOverride{}
		for _, d := range p.Tools {
			m := d.MCP
			if m == nil || (m.Tool != "get_checks" && m.Tool != "merge_pr") {
				continue
			}
			a, ok := s.MCP.BoundAuthority(m.Server)
			if !ok || a == nil || a.PullRequest == nil || a.WorkspaceID != grant.workspace {
				continue
			}
			read := m.Tool == "get_checks"
			op := toolpolicy.OpRead
			if !read {
				op = toolpolicy.OpExecute
			}
			opts.ToolOverrides[toolpolicy.CanonicalKey(toolpolicy.SourceMCP, m.Server, m.Tool)] = toolpolicy.ToolOverride{
				Operation: op, Effect: &toolpolicy.Effect{ReadOnly: toolpolicy.BoolPtr(read), External: toolpolicy.BoolPtr(true), Idempotent: toolpolicy.BoolPtr(read), Destructive: toolpolicy.BoolPtr(!read)},
			}
		}
	}
	if os.Getenv("ALMA_MCP_POLICY") == "off" || os.Getenv("ALMA_MCP_SEARCH") == "legacy" {
		off := false
		opts.LocalSearch = &off
	}

	// B1: Wire real host toolapproval.Dispatcher when configured.
	// Unknown third-party MCP tools and mutating core tools go through ASK ->
	// s.Approvals.Request(...). Without s.Approvals, unknown tools fail closed.
	if s.Approvals != nil {
		opts.AllowUnknownForMain = true
		threadID := ""
		if p != nil {
			threadID = p.ThreadID
		}
		opts.Approve = func(toolName string, args map[string]any) bool {
			inObj := jsonx.NewObject()
			inObj.Set("threadId", threadID)
			if p != nil && p.ToolTimeoutMs > 0 {
				inObj.Set("timeoutMs", float64(p.ToolTimeoutMs))
			}
			inObj.Set("source", "tool")
			inObj.Set("title", toolName)
			meta := jsonx.NewObject()
			meta.Set("toolName", toolName)
			inObj.Set("metadata", meta)
			// Only show target identifiers. Never forward file bodies or credentials.
			target := map[string]string{}
			for _, k := range []string{"projectId", "taskId", "project", "task", "file_path", "path", "pr", "repository", "head"} {
				if v, ok := args[k].(string); ok {
					target[k] = v
				}
			}
			if v, ok := args["pr"].(float64); ok {
				target["pr"] = jsonx.ToString(v)
			}
			summary, _ := json.Marshal(target)
			if _, ok := paneltools.Specs[toolName]; ok {
				summary, _ = json.Marshal(args)
			}
			inObj.Set("message", string(summary))
			in := toolapproval.InputFrom(inObj)
			if ctx != nil && ctx.Err() != nil {
				in.Aborted = true
			}
			dec := s.Approvals.Request(ctx, in)
			return dec.Approved && ctx.Err() == nil
		}
	}

	// B3: Bind live host revocation state AND live MCP snapshot seq + content
	// revision so revocation/reconnect takes effect even when Seq is unchanged.
	var initialSeq int64
	initialCatHash := snapshotContentHash(host)
	threadID := ""
	if p != nil {
		threadID = p.ThreadID
	}
	if host != nil {
		if snap := host.View(); snap != nil {
			initialSeq = snap.Seq
		}
	}
	opts.Revalidate = func() (bool, string) {
		if ctx.Err() != nil || grant.invalid || s.policyGeneration(threadID, opts.Account) != gen {
			return true, ""
		}
		if s.turnGrant(ctx, p) != grant {
			s.RevokeTurnPolicy(threadID, "")
			return true, ""
		}
		if host != nil {
			if snap := host.View(); snap != nil && snap.Seq != initialSeq {
				return false, "seq-changed"
			}
			if curHash := snapshotContentHash(host); curHash != initialCatHash {
				return false, curHash
			}
		}
		return false, ""
	}

	return turns.BuildHostToolPolicy(p, host, opts)
}

func snapshotContentHash(host turns.MCPHost) string {
	if host == nil {
		return ""
	}
	snap := host.View()
	if snap == nil {
		return ""
	}
	return toolpolicy.CanonicalArgsHash(map[string]any{"s": jsonx.MarshalString(snap.JSON())})
}

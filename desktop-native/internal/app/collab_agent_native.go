package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

type panelTurn struct {
	parent        context.Context
	cancel        context.CancelFunc
	reviewStarted atomic.Bool
	review        atomic.Pointer[panelReviewCheck]
	mu            sync.Mutex
	flights       map[string]*panelFlight
	generation    uint64
	refreshEpoch  atomic.Uint64
	completed     sync.Map
	ref           string
	expires       time.Time
	summary       map[string]any
	initial       string
	tools         []string
	wire          atomic.Pointer[[]string]
}

func (a *App) panelWireStatus(key string) ([]string, bool) {
	g := a.collab.grant
	if g == nil || g.thread != key || a.current != key || !g.agent.native || !a.collab.hasActiveSession() || a.collab.native.session.Client != g.service {
		return nil, false
	}
	t := g.turn.Load()
	if !g.live(t) {
		return nil, false
	}
	if names := t.wire.Load(); names != nil {
		return *names, true
	}
	return nil, false
}

func autoPanelTools(value any) bool {
	raw, _ := json.Marshal(value)
	switch string(raw) {
	case "null", `"__auto__"`, `["__auto__"]`:
		return true
	}
	return false
}

// Select all is serialized as the complete built-in list plus any pinned
// MCP tools. A partial selection must not gain capabilities from the panel.
func (g *panelGrant) allowsPanelTools(value any) bool {
	if autoPanelTools(value) {
		return true
	}
	if !g.agent.native {
		return false
	}
	keys, ok := value.([]string)
	if !ok {
		raw, ok := value.(json.RawMessage)
		if !ok || json.Unmarshal(raw, &keys) != nil {
			return false
		}
	}
	return allPanelTools(keys)
}

func allPanelTools(keys []string) bool {
	for _, key := range cmpAllToolKeys {
		if !slices.Contains(keys, key) {
			return false
		}
	}
	return true
}

// Discover a read definition from this send's text only. Neither historical
// messages nor the (untrusted) contents of the panel influence activation.
var detailIntent = regexp.MustCompile(`(?i)\b(attachments?|files?|dependenc(y|ies)|blockers?|comments?|feedback|checklists?|submissions?|deliveries|description|evidence)\b|附件|文件|依赖|前置|阻塞|卡在哪|评论|意见|清单|交付记录|任务说明|证据`)
var summaryIntent = regexp.MustCompile(`(?i)\b(state|status|deadline|due date|title|version|summary)\b|状态|进度|截止|期限|标题|版本|摘要`)
var refreshIntent = regexp.MustCompile(`(?i)\b(refresh|reload|recheck)\b|刷新|重新读取|重新核实`)
var attachmentIntent = regexp.MustCompile(`(?i)\b(attachments?|files?)\b|附件|上传文件`)
var currentIntent = regexp.MustCompile(`(?i)\b(latest|current|newest|updated)\b|最新|当前|刚上传|现在`)
var commentIntent = regexp.MustCompile(`(?i)\b(post|publish|send|add|leave|write)\b[^.\n]{0,48}\b(comment|feedback|reply)\b|(发[表布送]?|添加|写|留)(一条|个)?评论`)
var submitIntent = regexp.MustCompile(`(?i)\bsubmit\b|送审|提交审核`)

func panelQuery(payload map[string]any) string {
	message, _ := payload["userMessage"].(map[string]any)
	parts, _ := message["parts"].([]api.Part)
	var text strings.Builder
	if message["role"] == "user" {
		for _, part := range parts {
			if part.Type == "text" {
				text.WriteString(part.Text)
				text.WriteByte(' ')
			}
		}
	}
	return text.String()
}
func initialPanelRead(query string) string {
	// Discussion writes are discovered through ToolSearch and still need approval.
	if commentIntent.MatchString(query) || submitIntent.MatchString(query) {
		return "discover"
	}
	if detailIntent.MatchString(query) {
		return "CollabRead"
	}
	if summaryIntent.MatchString(query) && !refreshIntent.MatchString(query) {
		return "summary"
	}
	return "CollabContext"
}

func (g *panelGrant) beginPanelTurn(summary map[string]any) {
	g.startPanelTurn(summary, "CollabContext")
}
func (g *panelGrant) startPanelTurn(summary map[string]any, initial string) {
	g.startBoundTurn(context.Background(), summary, initial)
}
func (g *panelGrant) clearTurn() {
	if old := g.turn.Swap(nil); old != nil && old.cancel != nil {
		old.cancel()
	}
}
func (g *panelGrant) startBoundTurn(parent context.Context, summary map[string]any, initial string) {
	names := []string{"CollabContext"}
	if g.edge.Task == "" {
		names = append(names, "CollabSearch", "CollabReadWorkspace", "CollabUpload", "CollabWorkspaceComment", "CollabWorkspaceSubmit", "CollabSetPolicy")
	} else {
		names = append(names, "CollabRead", "CollabOpen")
		if initial == "CollabReview" {
			names = append(names, initial)
		} else {
			if g.agent.native && initial != "review-unavailable" {
				names = append(names, "CollabSearch", "CollabReadWorkspace")
			}
			if g.start {
				names = append(names, "CollabStartTask")
			}
			if g.comment {
				names = append(names, "CollabComment")
			}
			if g.check {
				names = append(names, "CollabChecklist")
			}
			if g.submit {
				names = append(names, "CollabSubmit")
			}
		}
	}
	expires := time.Now().Add(20 * time.Minute)
	life, cancel := context.WithDeadline(parent, expires)
	if old := g.turn.Swap(&panelTurn{parent: life, cancel: cancel, ref: collab.NewUUID(), expires: expires, summary: summary, tools: names, initial: initial, generation: panelJobs.version(g.panel, g.binding.Project)}); old != nil && old.cancel != nil {
		old.cancel()
	}
}
func (g *panelGrant) live(t *panelTurn) bool {
	return t != nil && g.turn.Load() == t && time.Now().Before(t.expires) && (t.parent == nil || t.parent.Err() == nil)
}

type nativeRequest struct {
	WireTools                     []string
	ResultFor                     string
	Model, WorkspaceID, Ref, Tool string
	Args                          map[string]json.RawMessage
}

func (r nativeRequest) fields(keys ...string) bool {
	if r.Args == nil {
		return false
	}
	for k, v := range r.Args {
		if !slices.Contains(keys, k) || string(v) == "null" {
			return false
		}
		if k == "refresh" || k == "checked" || k == "localOnly" || k == "assignedToMe" {
			if string(v) != "true" && string(v) != "false" {
				return false
			}
			continue
		}
		if k == "submission" {
			continue
		}
		var s string
		if json.Unmarshal(v, &s) != nil || s == "" || len(s) > 16384 {
			return false
		}
	}
	return true
}
func (r nativeRequest) str(key string) string {
	var s string
	_ = json.Unmarshal(r.Args[key], &s)
	return s
}

func (a *App) nativePanel(ctx context.Context, g *panelGrant, raw []byte) (int, any) {
	var r nativeRequest
	t := g.turn.Load()
	denied := map[string]string{"error": "SCOPE_DENIED"}
	if len(raw) > 65536 || json.Unmarshal(raw, &r) != nil || r.Model != g.model || r.WorkspaceID != g.edge.Workspace || !g.live(t) {
		return 403, denied
	}
	if g.agent.native {
		if !g.productionPanel() {
			return 403, denied
		}
	} else if !g.localPilot() || !g.client.CollabLocalModelsOnly(ctx) {
		return 403, denied
	}
	current := func() bool {
		ok := false
		return a.brIabPeek(func() {
			thread := a.threadByID(g.thread)
			ok = thread != nil && g.allowsPanelTools(thread.Tools) && a.panelGrantFor(g.thread) == g && g.live(t)
			if ok && g.agent.native {
				sel := a.cmpTools(g.thread)
				ok = !thread.IsIncognito && thread.WorkspaceID != nil && *thread.WorkspaceID == g.edge.Workspace && !a.leadActive(leadAlmaRef(g.thread)) && (sel.auto || allPanelTools(sel.ids))
			}
		}) && ok && ctx.Err() == nil
	}
	if r.Tool == "request-tools" {
		if !g.agent.native || r.Ref != t.ref || r.WireTools == nil || len(r.WireTools) > len(t.tools) || !current() {
			return 403, denied
		}
		for _, name := range r.WireTools {
			if !slices.Contains(t.tools, name) {
				return 403, denied
			}
		}
		t.wire.Store(&r.WireTools)
		return 200, nil
	}
	if r.Tool == "catalog" && r.Ref == "" && current() {
		if t.initial == "CollabReview" && !a.reviewAvailable(g) {
			return 403, denied
		}
		catalog := map[string]any{"ref": t.ref, "tools": t.tools}
		if g.agent.native {
			catalog["production"] = true
			if t.initial == "CollabReview" {
				catalog["advisorModel"] = g.agent.advisor
			}
		}
		id, _, err := g.resolveCurrentBinding(ctx, g.edge.Task, g.agent.native)
		if err != nil || !current() {
			return 403, denied
		}
		if g.edge.Task != "" {
			scope, err := learningPost(ctx, g.panel, id, learningRequest{Op: "scope"})
			if err != nil || scope.Policy.LocalOnly && !g.client.CollabLocalModelsOnly(ctx) || !current() {
				return 403, denied
			}
			catalog["scope"] = "node"
			initial := t.initial
			if initial == "summary" && (t.summary == nil || t.summary["version"] != id.Version || t.refreshEpoch.Load() != 0 || t.generation != panelJobs.version(g.panel, g.binding.Project)) {
				initial = "CollabContext"
			}
			catalog["initial"] = initial
			catalog["task"] = id.Task
			catalog["project"] = id.Project
		} else {
			catalog["scope"] = "workspace"
			catalog["initial"] = "CollabSearch"
			// Only explicitly visible projects can suppress a project-scoped
			// adapter. Never infer membership from a private association.
			code, out := a.workspaceAgentCall(ctx, g, workspaceOperation{Op: "projects", turn: t}, "")
			if !current() || code != 200 {
				return 403, denied
			}
			visible, ok := workspaceProjection(out, "", "")
			if !ok {
				return 403, denied
			}
			raw, _ := json.Marshal(visible)
			var page struct {
				Projects []struct{ ProjectID string } `json:"untrusted_data"`
			}
			var projects []string
			if json.Unmarshal(raw, &page) == nil {
				for _, p := range page.Projects {
					if validLinkID.MatchString(p.ProjectID) && p.ProjectID != swarmZero {
						projects = append(projects, p.ProjectID)
					}
				}
			}
			catalog["projects"] = projects
		}
		catalog["endpoint"] = fmt.Sprintf("%x", sha256.Sum256([]byte(g.panel+"mcp")))
		catalog["account"] = id.User
		return 200, catalog
	}
	// A separate wire tool fails closed even on desktops predating lookup.
	if r.Tool == "result" {
		if g.edge.Task != "" || (r.ResultFor != "CollabWorkspaceComment" && r.ResultFor != "CollabWorkspaceSubmit") {
			return 403, denied
		}
		r.Tool = r.ResultFor
	} else if r.ResultFor != "" {
		return 403, denied
	}
	if r.Tool == "review-check" && g.agent.native && r.Ref == t.ref && t.initial == "CollabReview" && current() {
		return g.checkProductionReview(ctx, t, r, current)
	}
	if r.Ref != t.ref || !slices.Contains(t.tools, r.Tool) || !current() {
		return 403, denied
	}
	if r.Tool == "CollabReview" {
		if !r.fields() || !a.reviewAvailable(g) || !t.reviewStarted.CompareAndSwap(false, true) {
			return 403, denied
		}
		if g.agent.native {
			return g.beginProductionReview(ctx, t, current)
		}
		return a.authorizeReview(ctx, g, t, current)
	}
	code, result := a.scheduledPanel(ctx, g, t, r)
	if !current() {
		if !panelReadTool(r.Tool) {
			return 502, nil
		}
		return 403, denied
	}
	if code != 200 {
		return code, nil
	}
	if _, ok := result.(verifiedCommand); ok {
		return 200, map[string]any{"source": "CollabPanel", "reconciled": true, "tool": r.Tool}
	}
	if r.ResultFor != "" {
		return 502, nil
	}
	if (g.edge.Task == "" && r.Tool != "CollabContext") || panelProjectRead(r.Tool) {
		project := r.str("project")
		if g.edge.Task != "" {
			project = g.binding.Project
		}
		visible, ok := workspaceProjection(result, project, r.str("task"))
		if !ok {
			if !panelReadTool(r.Tool) {
				return 502, nil
			}
			return 403, nil
		}
		if g.edge.Task != "" && r.Tool == "CollabReadWorkspace" {
			wrapper, _ := visible.(map[string]any)
			detail, _ := wrapper["untrusted_data"].(map[string]any)
			task, _ := detail["task"].(map[string]any)
			if detail["projectId"] != project || task["id"] != r.str("task") {
				return 403, nil
			}
		}
		result = visible
	}
	data, err := json.Marshal(result)
	if err != nil || len(data) > 65536 {
		return 413, map[string]bool{"truncated": true}
	}
	return 200, map[string]any{"source": "CollabPanel", "untrusted_data": result, "truncated": false}
}
func panelReadTool(n string) bool {
	return n == "CollabRead" || n == "CollabContext" || panelProjectRead(n)
}

func panelProjectRead(name string) bool {
	return name == "CollabSearch" || name == "CollabReadWorkspace"
}

func (a *App) nativeBusiness(ctx context.Context, g *panelGrant, t *panelTurn, r nativeRequest) (int, any) {
	// The native schema accepts "0" for the first page. CollabPanel expects
	// an absent cursor there and a positive submission version on later pages.
	cursor := r.str("before")
	var before *collab.Int64
	if r.Tool == "CollabRead" || r.Tool == "CollabReadWorkspace" {
		if cursor == "0" {
			cursor = ""
		}
		if cursor != "" {
			v, err := strconv.ParseInt(cursor, 10, 64)
			if err != nil || v <= 0 || strconv.FormatInt(v, 10) != cursor {
				return 422, nil
			}
			n := collab.Int64(v)
			before = &n
		}
	}
	switch r.Tool {
	case "CollabOpen":
		if !r.fields("tab") {
			return 403, nil
		}
		return a.runPanelCommand(ctx, g, panelCommand{Thread: g.thread, Action: "open", Tab: r.str("tab")}, t)
	case "CollabSearch", "CollabReadWorkspace":
		op := workspaceOperation{Project: r.str("project"), Task: r.str("task"), Cursor: r.str("cursor"), Before: cursor, turn: t}
		if g.edge.Task != "" {
			if (op.Project != "" && op.Project != g.binding.Project) || !validLinkID.MatchString(g.binding.Project) || g.binding.Project == swarmZero {
				return 403, nil
			}
			op.Project = g.binding.Project
		}
		if r.Tool == "CollabSearch" {
			query := r.str("query")
			op.query = strings.TrimSpace(query)
			op.assignedToMe = string(r.Args["assignedToMe"]) == "true"
			if !r.fields("project", "cursor", "query", "assignedToMe", "refresh") || query != "" && (op.query == "" || utf8.RuneCountInString(query) > 128) ||
				len(op.Cursor) > 128 || op.Project == "" && (op.query != "" || op.assignedToMe) {
				return 403, nil
			}
			op.Op = "projects"
			if op.Project != "" {
				op.Op = "project"
				op.index = true
			}
		} else {
			if !r.fields("project", "task", "before", "refresh") || r.str("project") == "" || !validLinkID.MatchString(op.Task) || op.Task == swarmZero {
				return 403, nil
			}
			op.Op = "task"
		}
		if g.edge.Task != "" {
			id, directory, err := g.resolveCurrentBinding(ctx, g.edge.Task, true)
			if err != nil || id.Project != op.Project {
				return 403, nil
			}
			// The workspace-agent endpoint rechecks current membership, task
			// visibility and public/local-only policy before disclosing anything.
			return a.workspaceAgentBound(ctx, g, op, "", id, directory)
		}
		return a.workspaceAgentCall(ctx, g, op, "")
	case "CollabContext":
		if !r.fields("refresh") {
			return 403, nil
		}
		if g.edge.Task == "" {
			return a.workspaceAgentCall(ctx, g, workspaceOperation{Op: "project", Project: g.binding.Project, turn: t, index: true}, "")
		}
	case "CollabRead":
		if !r.fields("field", "before", "refresh") || !slices.Contains([]string{"dependencies", "comments", "attachments", "submission", "description", "checklist"}, r.str("field")) {
			return 403, nil
		}
	default:
		return a.nativeWrite(ctx, g, t, r)
	}
	id, d, snap, err := g.resolvePage(ctx, before)
	if err != nil {
		return 403, nil
	}
	view := panelTaskRead(g, id, d, snap)
	fields := view["untrusted_data"].(map[string]any)
	delete(view, "untrusted_data")
	if r.Tool == "CollabRead" {
		field := r.str("field")
		view[field] = fields[field]
		if deps, ok := fields["dependencies"].([]map[string]string); field == "dependencies" && ok {
			view["dependencyCount"] = len(deps)
		}
		if d.NextBefore != nil && field != "dependencies" {
			view["nextBefore"] = strconv.FormatInt(int64(*d.NextBefore), 10)
		}
		if field == "attachments" {
			view["attachmentsMayHaveMore"] = fields["attachmentsMayHaveMore"]
		}
	} else {
		view["title"] = d.Task.Title
	}
	return 200, view
}

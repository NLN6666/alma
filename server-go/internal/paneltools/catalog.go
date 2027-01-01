package paneltools

import (
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yetone/alma/server-go/internal/toolpolicy"
)

//go:embed catalog.json
var catalog []byte

//go:embed review.json
var reviewCatalog []byte

//go:embed instructions.json
var instructionsJSON []byte

type Spec struct {
	Scope, Description string
	InputSchema        json.RawMessage
}

var Specs map[string]Spec
var instructions map[string]string

func init() {
	if err := json.Unmarshal(catalog, &Specs); err != nil {
		panic(err)
	}
	if err := json.Unmarshal(reviewCatalog, &Specs); err != nil {
		panic(err)
	}
	if err := json.Unmarshal(instructionsJSON, &instructions); err != nil {
		panic(err)
	}
}

type Host interface {
	Connected() bool
	Request(context.Context, string, any) (int, any)
}
type Binding struct {
	ReviewCurrent                 func() bool
	production                    *Production
	reviewUnavailable             bool
	Initial                       string
	Scope, Task                   string
	Projects                      []string
	Denied                        *sync.Map
	Endpoint, Account, Project    string
	Thread, Workspace, Model, Ref string
	Tools                         []string
}

// Production is the verified per-turn host configuration, never model input.
type Production struct {
	Current      func(context.Context) bool
	AdvisorModel string
	Review       func(context.Context, string, string) (string, error)
}

func ProductionMode() bool {
	for _, key := range []string{"ALMA_COLLAB_NATIVE", "ALMA_G3_ROOT", "ALMA_G1_GATE_EVIDENCE"} {
		if _, set := os.LookupEnv(key); set {
			return false
		}
	}
	search, policy := os.Getenv("ALMA_MCP_SEARCH"), os.Getenv("ALMA_MCP_POLICY")
	return (search == "" || search == "local") && (policy == "" || policy == "on")
}

func (b Binding) IsProduction() bool { return b.production != nil }

func (b Binding) enabled(ctx context.Context) bool {
	if b.production != nil {
		return ProductionMode() && b.production.Current(ctx)
	}
	return Enabled()
}

func Enabled() bool {
	search, policy := os.Getenv("ALMA_MCP_SEARCH"), os.Getenv("ALMA_MCP_POLICY")
	return os.Getenv("ALMA_LOCAL_MODELS_ONLY") == "1" && os.Getenv("ALMA_COLLAB_NATIVE") == "1" &&
		(search == "" || search == "local") && (policy == "" || policy == "on") &&
		toolpolicy.VerifyG1Gate(os.Getenv("ALMA_G1_GATE_EVIDENCE"), "p0-v1", "synthetic-u1-v1") == nil
}
func (b Binding) body(name string, args any) map[string]any {
	return map[string]any{"thread": b.Thread, "action": "native", "model": b.Model, "workspaceId": b.Workspace, "ref": b.Ref, "tool": name, "args": args}
}
func Discover(ctx context.Context, h Host, thread, workspace, model string) *Binding {
	return discover(ctx, h, thread, workspace, model, nil)
}

func DiscoverProduction(ctx context.Context, h Host, thread, workspace, model string, production Production) *Binding {
	if production.Current == nil {
		return nil
	}
	return discover(ctx, h, thread, workspace, model, &production)
}

func discover(ctx context.Context, h Host, thread, workspace, model string, production *Production) *Binding {
	b := Binding{Thread: thread, Workspace: workspace, Model: model, production: production}
	if h == nil || !h.Connected() || thread == "" || workspace == "" || model == "" || !b.enabled(ctx) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	code, out := h.Request(ctx, "collab", b.body("catalog", nil))
	var response struct {
		Initial                    string
		Scope, Task                string
		Projects                   []string
		Endpoint, Account, Project string
		Ref                        string
		Tools                      []string
		Production                 bool
		AdvisorModel               string
	}
	raw, err := json.Marshal(out)
	if code != 200 || err != nil || json.Unmarshal(raw, &response) != nil || response.Ref == "" || ctx.Err() != nil ||
		response.Production != b.IsProduction() || b.IsProduction() && (!b.enabled(ctx) || !h.Connected()) {
		return nil
	}
	b.Ref = response.Ref
	b.Initial = response.Initial
	b.Scope, b.Task, b.Projects, b.Denied = response.Scope, response.Task, response.Projects, new(sync.Map)
	b.Endpoint, b.Account, b.Project = response.Endpoint, response.Account, response.Project
	if b.IsProduction() && (b.Account == "" || b.Endpoint == "" ||
		(b.Scope != "workspace" && (b.Scope != "node" || b.Project == "" || b.Task == ""))) {
		return nil
	}
	seen := map[string]bool{}
	for _, name := range response.Tools {
		if b.Scope == "node" && projectRead(name) && (!b.IsProduction() || b.Initial == "CollabReview" || b.Initial == "review-unavailable") {
			continue
		}
		if name == "CollabReview" {
			if production == nil {
				if !AdvisorEnabled() {
					continue
				}
			} else if !b.productionReviewEnabled() || response.AdvisorModel != production.AdvisorModel || b.Scope != "node" || b.Initial != name {
				continue
			}
		}
		spec, ok := Specs[name]
		if !ok || seen[name] {
			return nil
		}
		if b.IsProduction() && (spec.Scope == "workspace" && b.Scope != "workspace" || (spec.Scope == "task" || spec.Scope == "node") && b.Scope != "node") {
			return nil
		}
		seen[name] = true
		b.Tools = append(b.Tools, name)
	}
	if b.IsProduction() && (b.Initial == "review-unavailable" || b.Initial == "CollabReview" && !seen[b.Initial]) {
		b.Initial = "CollabContext"
		b.reviewUnavailable = true
	}
	if !seen["CollabContext"] {
		return nil
	}
	return &b
}
func (b Binding) InitiallyActive(name string) bool {
	if !slices.Contains(b.Tools, name) {
		return false
	}
	if b.IsProduction() && b.Initial != "CollabReview" && !b.reviewUnavailable &&
		(b.Scope == "node" && (name == "CollabRead" || projectRead(name)) || b.Scope == "workspace" && name == "CollabReadWorkspace") {
		return true
	}
	if b.Initial == "" {
		return name == "CollabContext" || name == "CollabSearch"
	}
	return name == b.Initial && (b.Scope == "node" && (name == "CollabRead" || name == "CollabContext" || name == "CollabReview") || b.Scope == "workspace" && name == "CollabSearch")
}

func (b Binding) Instructions() string {
	if !b.IsProduction() {
		return ""
	}
	if b.reviewUnavailable {
		return instructions["reviewUnavailable"]
	}
	if b.Initial == "CollabReview" {
		return instructions["review"]
	}
	if b.Scope == "node" && slices.Contains(b.Tools, "CollabSearch") && slices.Contains(b.Tools, "CollabReadWorkspace") {
		return instructions["nodeProject"]
	}
	return instructions[b.Scope]
}

func projectRead(name string) bool {
	return name == "CollabSearch" || name == "CollabReadWorkspace"
}

func Read(name string) bool {
	return name == "CollabContext" || name == "CollabSearch" || name == "CollabReview" || strings.HasPrefix(name, "CollabRead")
}
func (b *Binding) Target(name string, args map[string]any) [3]string {
	method := map[string]string{"CollabRead": "get_task", "CollabReadWorkspace": "get_task", "CollabStartTask": "start_task", "CollabSubmit": "submit_task", "CollabWorkspaceSubmit": "submit_task", "CollabComment": "comment_task", "CollabWorkspaceComment": "comment_task", "CollabChecklist": "set_checklist_item"}[name]
	project, task := b.Project, b.Task
	if b.Scope == "workspace" {
		project, _ = args["project"].(string)
	}
	if b.Scope == "workspace" || name == "CollabReadWorkspace" {
		task, _ = args["task"].(string)
	}
	return [3]string{method, project, task}
}
func (b Binding) WriteBinding() string {
	return toolpolicy.CanonicalArgsHash(map[string]any{"account": b.Account, "endpoint": b.Endpoint, "thread": b.Thread, "workspace": b.Workspace, "model": b.Model, "scope": b.Scope, "project": b.Project, "task": b.Task})
}

func (b Binding) Reconcile(ctx context.Context, h Host, name string, args map[string]any) any {
	project, _ := args["project"].(string)
	if b.Scope != "workspace" || b.Account == "" || b.Endpoint == "" || project == "" || !slices.Contains(b.Projects, project) || !slices.Contains(b.Tools, name) || (name != "CollabWorkspaceComment" && name != "CollabWorkspaceSubmit") || h == nil || !h.Connected() || !b.enabled(ctx) || ctx.Err() != nil {
		return "SCOPE_DENIED"
	}
	body := b.body("result", args)
	body["resultFor"] = name
	code, out := h.Request(ctx, "collab", body)
	if code == 403 {
		return "SCOPE_DENIED"
	}
	var proof struct {
		Source, Tool string
		Reconciled   bool
	}
	raw, err := json.Marshal(out)
	if code != 200 || !b.enabled(ctx) || ctx.Err() != nil || !h.Connected() || err != nil || json.Unmarshal(raw, &proof) != nil || proof.Source != "CollabPanel" || !proof.Reconciled || proof.Tool != name {
		return "OUTCOME_UNKNOWN"
	}
	return out
}

func (b Binding) Invoke(ctx context.Context, h Host, name string, args any) any {
	if !slices.Contains(b.Tools, name) || h == nil || !h.Connected() || !b.enabled(ctx) || ctx.Err() != nil {
		return "SCOPE_DENIED"
	}
	if b.Scope == "node" && projectRead(name) && !b.Valid(name, args) {
		return "SCOPE_DENIED"
	}
	if name == "CollabReview" {
		if b.IsProduction() {
			return b.invokeProductionReview(ctx, h, args)
		}
		host, ok := h.(interface {
			RunLocalReview(context.Context, any, func() bool) any
		})
		root, live := os.Getenv("ALMA_G3_ROOT"), os.Getenv("ALMA_ADVISOR_LIVE")
		valid := func() bool {
			return ctx.Err() == nil && h.Connected() && b.ReviewCurrent != nil && b.ReviewCurrent() && root == os.Getenv("ALMA_G3_ROOT") && live == os.Getenv("ALMA_ADVISOR_LIVE") && AdvisorEnabled()
		}
		if !ok || b.Scope != "node" || b.Initial != name || !b.Valid(name, args) || !valid() {
			return "SCOPE_DENIED"
		}
		code, out := h.Request(ctx, "collab", b.body(name, args))
		if code != 200 || !valid() {
			return "SCOPE_DENIED"
		}
		result := host.RunLocalReview(ctx, out, valid)
		if !valid() {
			return "STALE_CONTEXT"
		}
		return result
	}
	code, out := h.Request(ctx, "collab", b.body(name, args))
	if !b.enabled(ctx) || ctx.Err() != nil || code >= 500 || b.IsProduction() && !h.Connected() {
		if !Read(name) {
			return "OUTCOME_UNKNOWN"
		}
		return "STALE_CONTEXT"
	}
	if code != 200 {
		if code == 422 {
			return "OPERATION_FAILED"
		}
		if code == 409 {
			return "STALE_CONTEXT"
		}
		if code == 428 {
			return "APPROVAL_REQUIRED"
		}
		return "SCOPE_DENIED"
	}
	return out
}

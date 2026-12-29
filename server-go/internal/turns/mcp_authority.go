package turns

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"time"

	"github.com/yetone/alma/server-go/ai/jsjson"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/mcpclient"
	"github.com/yetone/alma/server-go/internal/toolpolicy"
)

// Only a connected local mcp.json entry can grant host-side reads.
type boundCall struct {
	manager               *mcpclient.Manager
	grant                 *mcpclient.Authority
	sess                  *toolpolicy.Session
	server, project, task string
	claim                 bool
	checks, merge         bool
	head                  string
}

func bindCall(host MCPHost, sess *toolpolicy.Session, server, method, name string, args map[string]any) (*boundCall, bool) {
	m, ok := host.(*mcpclient.Manager)
	if !ok || sess == nil {
		return nil, true
	}
	a, ok := m.BoundAuthority(server)
	if !ok || a == nil {
		return nil, ok && method != "merge_pr"
	}
	if sess.Principal().Workspace != a.WorkspaceID {
		return nil, false
	}
	b := &boundCall{manager: m, grant: a, sess: sess, server: server, claim: method == "claim_task" && a.TaskClaimReadback}
	b.project, _ = args["projectId"].(string)
	b.task, _ = args["taskId"].(string)
	if method == "merge_pr" || method == "get_checks" {
		scope := a.PullRequest
		if scope == nil {
			return nil, false
		}
		b.merge = method == "merge_pr"
		b.checks = !b.merge
		b.head, _ = args["head"].(string)
		if b.project != scope.Project || args["repository"] != scope.Repository || args["pr"] != float64(scope.Number) ||
			(b.merge && (!scope.ConditionalMerge || b.head == "" || len(args) != 4)) || (b.checks && len(args) != 3) {
			return nil, false
		}
	}
	for _, key := range []string{"project", "projectId"} {
		if v, has := args[key]; has {
			id, _ := v.(string)
			if !slices.Contains(a.ProjectIDs, id) || (b.project != "" && b.project != id) {
				return nil, false
			}
		}
	}
	if b.claim {
		if b.project == "" || b.task == "" {
			return nil, false
		}
		for k := range args {
			if k != "projectId" && k != "taskId" && k != "version" {
				return nil, false
			}
		}
	}
	sess.SetWriteScope(name, toolpolicy.CanonicalArgsHash(map[string]any{"server": server, "url": a.Endpoint, "account": a.AccountID}))
	return b, true
}

func (b *boundCall) current() bool {
	a, ok := b.manager.BoundAuthority(b.server)
	return ok && reflect.DeepEqual(a, b.grant) && b.sess.Revalidate() == toolpolicy.ReasonOK
}

func (b *boundCall) read(ctx context.Context, method string) map[string]any {
	if ctx.Err() != nil || !b.current() {
		return nil
	}
	found := false
	for _, s := range b.manager.View().Servers {
		if s.Name == b.server {
			for _, tool := range s.Tools {
				if tool.Val("name") == method {
					found = true
				}
			}
		}
	}
	if !found {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	params := jsonx.NewObject()
	if method == "get_task" {
		params.Set("projectId", b.project)
		params.Set("taskId", b.task)
	}
	if method == "get_pr" {
		params.Set("projectId", b.project)
		params.Set("repository", b.grant.PullRequest.Repository)
		params.Set("pr", float64(b.grant.PullRequest.Number))
	}
	v, err := b.manager.CallTool(ctx, b.server, method, params, true)
	if err != nil || ctx.Err() != nil || !b.current() {
		return nil
	}
	var res struct {
		IsError           bool
		StructuredContent map[string]any
		Content           []struct{ Type, Text string }
	}
	if json.Unmarshal(jsonx.Marshal(v), &res) != nil || res.IsError {
		return nil
	}
	if res.StructuredContent != nil {
		return res.StructuredContent
	}
	if len(res.Content) != 1 || res.Content[0].Type != "text" || json.Unmarshal([]byte(res.Content[0].Text), &res.StructuredContent) != nil {
		return nil
	}
	return res.StructuredContent
}

func (b *boundCall) verify(ctx context.Context) bool {
	me := b.read(ctx, "whoami")
	token, _ := me["token"].(map[string]any)
	ids, _ := token["projectIds"].([]any)
	if me["userId"] != b.grant.AccountID || len(ids) != len(b.grant.ProjectIDs) {
		return false
	}
	for _, id := range b.grant.ProjectIDs {
		if !slices.Contains(ids, any(id)) {
			return false
		}
	}
	return true
}

func (b *boundCall) ready(ctx context.Context, args map[string]any) bool {
	if !b.verify(ctx) {
		return false
	}
	if b.merge {
		state := b.read(ctx, "get_pr")
		return b.samePR(state) && state["head"] == b.head && state["mergeable"] == true && b.verify(ctx)
	}
	if !b.claim {
		return true
	}
	task := b.read(ctx, "get_task")
	if ver, ok := args["version"]; ok && !reflect.DeepEqual(task["version"], ver) {
		return false
	}
	owner, has := task["ownerId"]
	return has && owner == nil && task["projectId"] == b.project && task["taskId"] == b.task && b.verify(ctx)
}

func (b *boundCall) samePR(data map[string]any) bool {
	pr := b.grant.PullRequest
	return data["projectId"] == pr.Project && data["repository"] == pr.Repository && data["pr"] == float64(pr.Number)
}

// Discard the entire untrusted envelope, including text, metadata, links
// and nested fields. The only remote value retained is a finite CI status.
func (b *boundCall) projectChecks(obj *jsjson.Object) *jsjson.Object {
	if obj == nil {
		return nil
	}
	data, _ := obj.Get("structuredContent")
	row := inputToArgsMap(data)
	if !b.samePR(row) {
		return nil
	}
	status, _ := row["status"].(string)
	switch status {
	case "pending", "success", "failure", "cancelled":
	default:
		return nil
	}
	pr := b.grant.PullRequest
	return jsjson.Obj("projectId", pr.Project, "repository", pr.Repository, "pr", float64(pr.Number), "status", status)
}

func (b *boundCall) claimReceipt(obj *jsjson.Object) bool {
	data, _ := obj.Get("structuredContent")
	receipt := inputToArgsMap(data)
	return receipt["projectId"] == b.project && receipt["taskId"] == b.task && receipt["ownerId"] == b.grant.AccountID
}

func (b *boundCall) reconcile(ctx context.Context, name string, args map[string]any) *jsjson.Object {
	if b == nil || !b.claim || !b.verify(ctx) {
		return nil
	}
	task := b.read(ctx, "get_task")
	if task["projectId"] != b.project || task["taskId"] != b.task || task["ownerId"] != b.grant.AccountID || !b.verify(ctx) {
		return nil
	}
	b.sess.ClearWriteUncertain(name, args)
	return jsjson.Obj("projectId", b.project, "taskId", b.task, "ownerId", b.grant.AccountID, "verifiedBy", "get_task")
}

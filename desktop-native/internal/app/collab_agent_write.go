package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

// Never replay an ambiguous send on a fresh turn or through the CLI.
var unresolvedPanelWrites sync.Map

func panelIntent(g *panelGrant, project, task, name string, payload any) [32]byte {
	raw, _ := json.Marshal([]any{g.panel, g.key, project, task, name, payload})
	return sha256.Sum256(raw)
}
func startPanelWrite(key [32]byte, t *panelTurn) bool {
	if t != nil {
		if _, ok := t.completed.Load(key); ok {
			return false
		}
	}
	_, found := unresolvedPanelWrites.LoadOrStore(key, true)
	return !found
}
func endPanelWrite(key [32]byte, t *panelTurn, ok bool) {
	if ok && t != nil {
		t.completed.Store(key, true)
	}
	unresolvedPanelWrites.Delete(key)
}

func validTaskAction(q panelCommand, id linkIdentity, d collab.ProjectTaskDetail) bool {
	switch q.Action {
	case "start":
		return d.Task.State == "Ready" && (slices.Contains(d.Task.AssigneeIDs, id.User) || d.Task.PrimaryAssigneeID != nil && *d.Task.PrimaryAssigneeID == id.User)
	case "comment":
		return len([]rune(q.Text)) <= 4096
	case "check":
		return true
	case "submit":
		s := q.Submission
		if s == nil || len(s.Files) > 32 || len(s.Pulls) > 32 || len([]rune(s.Note)) > 4096 {
			return false
		}
		https := func(v string) bool {
			u, e := url.Parse(v)
			return e == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && len(v) <= 4096
		}
		if s.Link != "" && !https(s.Link) {
			return false
		}
		for _, p := range s.Pulls {
			if !https(p) {
				return false
			}
		}
		for _, f := range s.Files {
			if f == "" || !slices.ContainsFunc(d.CurrentAttachments, func(a collab.AttachmentView) bool { return a.FileID == f }) {
				return false
			}
		}
		switch d.Task.Deliverable {
		case "Text":
			return strings.TrimSpace(s.Note) != ""
		case "Link":
			return s.Link != ""
		case "Files":
			return len(s.Files) > 0
		case "PullRequest":
			return len(s.Pulls) > 0
		}
	}
	return false
}

func (a *App) nativeWrite(ctx context.Context, g *panelGrant, t *panelTurn, r nativeRequest) (int, any) {
	q := panelCommand{Thread: g.thread, Version: r.str("version")}
	switch r.Tool {
	case "CollabStartTask":
		if !r.fields("version") {
			return 403, nil
		}
		q.Action = "start"
	case "CollabChecklist":
		if !r.fields("version", "item", "checked") || json.Unmarshal(r.Args["checked"], &q.Checked) != nil {
			return 403, nil
		}
		q.Action = "check"
		q.Item = r.str("item")
	case "CollabComment":
		if !r.fields("version", "text") {
			return 403, nil
		}
		q.Action = "comment"
		q.Text = r.str("text")
	case "CollabSubmit":
		if !r.fields("version", "submission") {
			return 403, nil
		}
		var fields map[string]json.RawMessage
		raw := r.Args["submission"]
		if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(raw, &q.Submission) != nil {
			return 403, nil
		}
		for k, v := range fields {
			if string(v) == "null" || !slices.Contains([]string{"note", "link", "attachmentIds", "pullRequestUrls"}, k) {
				return 403, nil
			}
		}
		q.Action = "submit"
	default:
		return a.nativeWorkspaceWrite(ctx, g, t, r)
	}
	return a.runPanelCommand(ctx, g, q, t)
}

func (a *App) nativeWorkspaceWrite(ctx context.Context, g *panelGrant, t *panelTurn, r nativeRequest) (int, any) {
	op := workspaceOperation{Project: r.str("project"), Task: r.str("task"), turn: t}
	if g.edge.Task != "" || !validLinkID.MatchString(op.Project) || op.Project == swarmZero {
		return 403, nil
	}
	if r.Tool != "CollabSetPolicy" && (!validLinkID.MatchString(op.Task) || op.Task == swarmZero) {
		return 403, nil
	}
	switch r.Tool {
	case "CollabUpload":
		if !r.fields("project", "task", "path", "version") || r.str("version") == "" {
			return 403, nil
		}
		op.Op = "upload"
		op.Path = r.str("path")
		op.Version = r.str("version")
	case "CollabWorkspaceSubmit":
		if !r.fields("project", "task", "fileId", "version") {
			return 403, nil
		}
		op.Op, op.OperationType, op.Version = "command", "task.submit", r.str("version")
		file := r.str("fileId")
		if _, ok := g.uploads.Load([4]string{op.Project, op.Task, op.Version, file}); !ok {
			return 403, nil
		}
		op.Payload, _ = json.Marshal(map[string]any{"projectId": op.Project, "nodeId": op.Task, "expectedVersion": op.Version, "attachmentIds": []string{file}})
	case "CollabWorkspaceComment":
		if !r.fields("project", "task", "text") || strings.TrimSpace(r.str("text")) == "" || len([]rune(r.str("text"))) > 4096 {
			return 403, nil
		}
		op.Op = "command"
		op.OperationType = "task.comment.add"
		op.Payload, _ = json.Marshal(map[string]string{"projectId": op.Project, "nodeId": op.Task, "body": r.str("text")})
	case "CollabSetPolicy":
		v, e := strconv.Atoi(r.str("policy"))
		if !r.fields("project", "policy", "level", "localOnly") || e != nil || v < 0 || r.Args["localOnly"] == nil || !slices.Contains([]string{"public", "restricted"}, r.str("level")) {
			return 403, nil
		}
		op.Op = "set-policy"
		op.Payload, _ = json.Marshal(map[string]any{"policy": v, "level": r.str("level"), "localOnly": string(r.Args["localOnly"]) == "true"})
	default:
		return 403, nil
	}
	op.lookupOnly = r.ResultFor != ""
	if !op.lookupOnly {
		op.Key = collab.NewUUID()
	}
	switch op.Op {
	case "command":
		return a.workspaceCommand(ctx, g, op, "")
	case "upload":
		return a.workspaceAgentCall(ctx, g, op, "")
	}
	key := panelIntent(g, op.Project, op.Task, op.Op, op)
	if !startPanelWrite(key, t) {
		return 502, nil
	}
	code, out := a.workspaceAgentCall(ctx, g, op, "")
	if code < 500 {
		endPanelWrite(key, t, code == 200)
	}
	return code, out
}

type verifiedCommand struct{}
type pendingCommand struct {
	key, thread, workspace, model string
}

// A password challenge is not a send. Release the project slot while
// waiting for the user. Both paths enter here with a fresh project slot.
func (a *App) workspaceCommand(ctx context.Context, g *panelGrant, op workspaceOperation, password string) (int, any) {
	unknown := func() (int, any) { return 502, map[string]string{"error": "OUTCOME_UNKNOWN"} }
	var payload any
	decoder := json.NewDecoder(bytes.NewReader(op.Payload))
	decoder.UseNumber()
	if decoder.Decode(&payload) != nil || !op.lookupOnly && (!validLinkID.MatchString(op.Key) || op.Key == swarmZero) {
		return 400, map[string]string{"error": "SCOPE_DENIED"}
	}
	key := panelIntent(g, op.Project, "", "command", []any{op.OperationType, payload})
	if op.turn != nil {
		if _, ok := op.turn.completed.Load(key); ok {
			return 409, map[string]string{"error": "STALE_CONTEXT"}
		}
	}
	record := pendingCommand{op.Key, g.thread, g.edge.Workspace, g.model}
	var original any
	var pending bool
	if op.lookupOnly {
		original, pending = unresolvedPanelWrites.Load(key)
		if !pending {
			return unknown()
		}
	} else {
		original, pending = unresolvedPanelWrites.LoadOrStore(key, record)
	}
	if !pending {
		code, out := a.workspaceAgentCall(ctx, g, op, password)
		if code == 200 && op.turn != nil {
			raw, _ := json.Marshal(out)
			var receipt struct {
				Data struct {
					OK     *bool
					Status string
				} `json:"untrusted_data"`
			}
			if json.Unmarshal(raw, &receipt) != nil || receipt.Data.OK == nil && receipt.Data.Status != "OK" {
				code = 502
			} else if receipt.Data.OK != nil && !*receipt.Data.OK {
				code, out = 422, map[string]string{"error": "OPERATION_FAILED"}
			}
		}
		if code < 500 && code != 408 {
			endPanelWrite(key, op.turn, code == 200)
			return code, out
		}
	}
	if ctx.Err() != nil || op.turn != nil && !g.live(op.turn) {
		return unknown()
	}
	saved, ok := original.(pendingCommand)
	if !ok || saved.thread != record.thread || saved.workspace != record.workspace || saved.model != record.model {
		return 403, map[string]string{"error": "SCOPE_DENIED"}
	}
	if op.turn != nil {
		// Check current public task access. A successful submit can itself
		// have changed the version or made further submissions ineligible.
		code, detail := a.workspaceAgentCall(ctx, g, workspaceOperation{Op: "task", Project: op.Project, Task: op.Task, turn: op.turn}, "")
		envelope, _ := detail.(map[string]any)
		raw, _ := envelope["untrusted_data"].(json.RawMessage)
		var d collab.ProjectTaskDetail
		if code == 403 && op.lookupOnly {
			return 403, map[string]string{"error": "SCOPE_DENIED"}
		}
		if code != 200 || json.Unmarshal(raw, &d) != nil || d.ProjectID != op.Project || d.Task.ID != op.Task {
			return unknown()
		}
	}
	query := workspaceOperation{Op: "result", Project: op.Project, OperationType: op.OperationType, ExecutionID: saved.key, turn: op.turn}
	status, result := a.workspaceAgentCall(ctx, g, query, "")
	if status != 200 {
		return unknown()
	}
	raw, _ := json.Marshal(result)
	var proof struct {
		Data struct {
			IdempotencyKey, OperationType, Status, ProjectID, NodeID, TaskID string
			OK                                                               *bool
		} `json:"untrusted_data"`
	}
	if json.Unmarshal(raw, &proof) != nil || proof.Data.OK != nil && !*proof.Data.OK || proof.Data.IdempotencyKey != query.ExecutionID || proof.Data.OperationType != op.OperationType || proof.Data.Status != "OK" ||
		proof.Data.ProjectID != "" && proof.Data.ProjectID != op.Project || op.Task != "" && (proof.Data.NodeID != "" && proof.Data.NodeID != op.Task || proof.Data.TaskID != "" && proof.Data.TaskID != op.Task) {
		return unknown()
	}
	endPanelWrite(key, op.turn, true)
	if op.turn != nil {
		return 200, verifiedCommand{}
	}
	return 200, result
}

// Only an explicit public task detail and a receipt from this grant can
// authorize a file submission. Re-run this check after password approval.
func (a *App) workspaceFileScope(ctx context.Context, g *panelGrant, op workspaceOperation) bool {
	check := workspaceOperation{Op: "task", Project: op.Project, Task: op.Task, turn: op.turn}
	code, out := a.workspaceAgentCall(ctx, g, check, "")
	if code != 200 {
		return false
	}
	envelope, _ := out.(map[string]any)
	raw, ok := envelope["untrusted_data"].(json.RawMessage)
	var d collab.ProjectTaskDetail
	if !ok || json.Unmarshal(raw, &d) != nil || d.ProjectID != op.Project || d.Task.ID != op.Task || d.Task.ArchivedAt != nil || strconv.FormatInt(int64(d.Task.Version), 10) != op.Version {
		return false
	}
	if op.Op == "upload" {
		return d.Capabilities.CanAttachFiles
	}
	return d.Task.Deliverable == "Files" && d.Capabilities.CanSubmit
}

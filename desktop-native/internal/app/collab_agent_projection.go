package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

// Session-owned capability contract. The deployed legacy client has no
// negotiated projection or event source, so both are absent by default.
type panelProjectionSource interface {
	Read(context.Context, linkIdentity, *collab.Int64) (panelProjection, error)
}
type panelProjection struct {
	User, Revision, DetailRevision, GraphRevision string
	Until                                         time.Time
	Detail                                        collab.ProjectTaskDetail
	Graph                                         collab.ProjectSnapshot
}

var errProjectionUnsupported = errors.New("projection unsupported")

func (g *panelGrant) readProjection(ctx context.Context, id linkIdentity, before *collab.Int64) (collab.ProjectTaskDetail, collab.ProjectSnapshot, error) {
	if g.projection != nil {
		p, err := g.projection.Read(ctx, id, before)
		if err == nil {
			if p.User != id.User || p.Revision == "" || p.DetailRevision != p.Revision || p.GraphRevision != p.Revision || !time.Now().Before(p.Until) || p.Detail.ProjectID != id.Project || p.Graph.ProjectID != id.Project || p.Detail.Task.ID != id.Task {
				return collab.ProjectTaskDetail{}, collab.ProjectSnapshot{}, errors.New("STALE_CONTEXT")
			}
			return p.Detail, p.Graph, nil
		}
		if !errors.Is(err, errProjectionUnsupported) {
			return collab.ProjectTaskDetail{}, collab.ProjectSnapshot{}, err
		}
	}
	d, err := g.service.TaskDetail(ctx, id.Project, id.Task, before)
	if err != nil {
		return d, collab.ProjectSnapshot{}, err
	}
	graph, err := g.service.Snapshot(ctx, id.Project)
	return d, graph, err
}

// Events can invalidate data only. A gap includes reconnect and unknown target.
func (g *panelGrant) panelChanged(project string, gap bool) {
	if gap {
		project = ""
	}
	panelJobs.invalidate(g.panel, project)
}

// The workspace-agent endpoint, not the user's interactive snapshot, enforces
// project membership and AI policy. Never forward the full graph or its proofs.
type workspaceNodeFilter struct {
	query, assignee string
}

func workspaceNodePage(raw json.RawMessage, project, cursor string, filter workspaceNodeFilter) (int, any) {
	type visibility struct {
		ProjectID  string `json:"projectId"`
		IsPrivate  bool   `json:"isPrivate"`
		IsPublic   *bool  `json:"isPublic"`
		Visibility string `json:"visibility"`
	}
	denied := func(v visibility) bool {
		return v.IsPrivate || v.IsPublic != nil && !*v.IsPublic || v.Visibility == "Private" || v.ProjectID != "" && v.ProjectID != project
	}
	var graph struct {
		visibility
		Name          string
		GraphRevision collab.Int64
		Seq           collab.Int64
		Nodes         []struct {
			visibility
			ID, Title, State string
			Version          collab.Int64
			AssigneeIDs      []string
		}
	}
	if json.Unmarshal(raw, &graph) != nil || graph.ProjectID != project || denied(graph.visibility) || graph.Nodes == nil {
		return 403, nil
	}
	query := strings.ToLower(filter.query)
	revision := strconv.FormatInt(int64(graph.GraphRevision), 10)
	if query != "" || filter.assignee != "" {
		// A filtered cursor is valid only for the same query, actor and
		// snapshot; text and assignments can change without graph edits.
		revision = fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q %q %q %d %d", project, query, filter.assignee, graph.GraphRevision, graph.Seq)))
	}
	start := 0
	// Some tool callers supply "0" for page one. Only continuations carry a revision.
	if cursor != "" && cursor != "0" {
		scope, offset, ok := strings.Cut(cursor, ":")
		n, err := strconv.Atoi(offset)
		if !ok || err != nil || scope != revision || n <= 0 || n >= len(graph.Nodes) {
			return 409, map[string]string{"error": "STALE_CONTEXT"}
		}
		start = n
	}
	const pageSize = 32
	nodes := make([]map[string]any, 0, min(pageSize, len(graph.Nodes)-start))
	next := 0
	for i := start; i < len(graph.Nodes); i++ {
		node := &graph.Nodes[i]
		if denied(node.visibility) || !validLinkID.MatchString(node.ID) || node.ID == swarmZero {
			return 403, nil
		}
		if query != "" && !strings.Contains(strings.ToLower(node.ID), query) && !strings.Contains(strings.ToLower(node.Title), query) && !strings.Contains(strings.ToLower(node.State), query) {
			continue
		}
		if filter.assignee != "" {
			if node.AssigneeIDs == nil {
				return 403, nil
			}
			if !slices.Contains(node.AssigneeIDs, filter.assignee) {
				continue
			}
		}
		if len(nodes) == pageSize {
			next = i
			break
		}
		nodes = append(nodes, map[string]any{"id": node.ID, "title": truncateRunes(node.Title, 120), "state": node.State, "version": node.Version})
	}
	page := map[string]any{"projectId": project, "name": truncateRunes(graph.Name, 120), "nodes": nodes, "hasMore": next != 0}
	if next != 0 {
		page["nextCursor"] = revision + ":" + strconv.Itoa(next)
	}
	return 200, page
}

// The workspace service is authoritative for public membership, but only
// explicitly supported business fields may enter model history.
func workspaceProjection(value any, project, task string) (any, bool) {
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > 1<<20 {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var data any
	if decoder.Decode(&data) != nil {
		return nil, false
	}
	var projectValue func(any, int, bool) (any, bool)
	projectValue = func(x any, depth int, taskRow bool) (any, bool) {
		if depth > 8 {
			return nil, false
		}
		switch row := x.(type) {
		case []any:
			if len(row) > 256 {
				return nil, false
			}
			for i, v := range row {
				child, ok := projectValue(v, depth+1, taskRow)
				if !ok {
					return nil, false
				}
				row[i] = child
			}
		case map[string]any:
			if id, has := row["projectId"]; has && project != "" && id != project {
				return nil, false
			}
			if task != "" {
				for _, field := range []string{"taskId", "nodeId"} {
					if id, has := row[field]; has && id != task {
						return nil, false
					}
				}
				if taskRow && row["id"] != task {
					return nil, false
				}
			}
			if row["isPrivate"] == true || row["isPublic"] == false || row["visibility"] == "Private" {
				return nil, false
			}
			for key, v := range row {
				switch key {
				case "untrusted_data", "items", "projects", "project", "tasks", "task", "nodes", "dependencies", "comments", "attachments", "checklist", "data", "result":
					child, ok := projectValue(v, depth+1, key == "task" || key == "tasks" || key == "nodes")
					if !ok {
						return nil, false
					}
					row[key] = child
				case "id", "name", "title", "projectId", "taskId", "nodeId", "description", "state", "status", "dueAt", "fileId", "size", "body", "at", "authorName", "viaAgent", "currentSubmissionViaAgent", "checked", "text", "deliverable", "nextBefore", "nextCursor", "hasMore", "truncated", "ok", "version", "revision", "operationType":
					switch v.(type) {
					case []any, map[string]any:
						return nil, false
					}
					if n, ok := v.(json.Number); ok && (key == "version" || key == "revision" || key == "nextBefore") {
						row[key] = n.String()
					}
				default:
					delete(row, key)
				}
			}
		}
		return x, true
	}
	return projectValue(data, 0, false)
}

package taskgraph

// SQLite store for structured task/experiment graphs (P1).
// Mirrors electron/task-graph/store.ts. Tables are created lazily so
// schema.golden stays untouched.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/yetone/alma/server-go/internal/dbrow"
)

type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

type UpsertNodeInput struct {
	GraphID          string   `json:"graphId"`
	ID               string   `json:"id"`
	Scope            string   `json:"scope,omitempty"`
	ProjectID        *string  `json:"projectId,omitempty"`
	SwarmID          *string  `json:"swarmId,omitempty"`
	ThreadID         *string  `json:"threadId,omitempty"`
	AgentID          *string  `json:"agentId,omitempty"`
	Type             string   `json:"type,omitempty"`
	Title            *string  `json:"title,omitempty"`
	Status           string   `json:"status,omitempty"`
	Expect           *string  `json:"expect,omitempty"`
	Actual           *string  `json:"actual,omitempty"`
	Summary          *string  `json:"summary,omitempty"`
	Evidence         any      `json:"evidence,omitempty"`
	AllowPromotion   *bool    `json:"allowPromotion,omitempty"`
	NeedsReverify    *bool    `json:"needsReverify,omitempty"`
	UpdatedBy        *string  `json:"updatedBy,omitempty"`
	ExpectedRevision *int     `json:"expectedRevision,omitempty"`
	DependsOn        []string `json:"dependsOn,omitempty"`
	DerivedFrom      []string `json:"derivedFrom,omitempty"`
	Contradicts      []string `json:"contradicts,omitempty"`
	Supersedes       []string `json:"supersedes,omitempty"`
	Verifies         []string `json:"verifies,omitempty"`
}

func EnsureTables(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS task_graph_meta (
			graph_id TEXT PRIMARY KEY,
			scope TEXT NOT NULL DEFAULT 'project',
			project_id TEXT,
			swarm_id TEXT,
			revision INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS task_graph_nodes (
			graph_id TEXT NOT NULL,
			id TEXT NOT NULL,
			scope TEXT NOT NULL DEFAULT 'project',
			project_id TEXT,
			swarm_id TEXT,
			thread_id TEXT,
			agent_id TEXT,
			type TEXT NOT NULL DEFAULT 'task',
			title TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			expect_text TEXT,
			actual_text TEXT,
			summary_text TEXT,
			evidence_json TEXT NOT NULL DEFAULT '[]',
			revision INTEGER NOT NULL DEFAULT 1,
			allow_promotion INTEGER NOT NULL DEFAULT 0,
			needs_reverify INTEGER NOT NULL DEFAULT 0,
			updated_by TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (graph_id, id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_task_graph_nodes_project ON task_graph_nodes(project_id)`,
		`CREATE INDEX IF NOT EXISTS idx_task_graph_nodes_swarm ON task_graph_nodes(swarm_id)`,
		`CREATE TABLE IF NOT EXISTS task_graph_edges (
			graph_id TEXT NOT NULL,
			from_node_id TEXT NOT NULL,
			to_node_id TEXT NOT NULL,
			relation TEXT NOT NULL,
			note TEXT,
			created_at TEXT NOT NULL,
			PRIMARY KEY (graph_id, from_node_id, to_node_id, relation)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_task_graph_edges_to ON task_graph_edges(graph_id, to_node_id)`,
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func localCompactionArchivePath(target string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	p := target
	if strings.HasPrefix(p, "~/") {
		p = filepath.Join(home, p[2:])
	}
	if !filepath.IsAbs(p) {
		return ""
	}
	resolved := filepath.Clean(p)
	root := filepath.Join(home, ".config", "alma", "compaction-archive")
	if filepath.Dir(filepath.Dir(resolved)) == root && strings.HasSuffix(resolved, ".md") {
		return resolved
	}
	return ""
}

func parseEvidenceAny(raw any) []EvidenceRef {
	if raw == nil {
		return []EvidenceRef{}
	}
	var arr []any
	switch v := raw.(type) {
	case string:
		if err := json.Unmarshal([]byte(v), &arr); err != nil {
			return []EvidenceRef{}
		}
	case []any:
		arr = v
	case []EvidenceRef:
		if v == nil {
			return []EvidenceRef{}
		}
		return v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return []EvidenceRef{}
		}
		_ = json.Unmarshal(b, &arr)
	}
	out := make([]EvidenceRef, 0, len(arr))
	for idx, item := range arr {
		switch x := item.(type) {
		case string:
			ref := strings.TrimSpace(x)
			if ref == "" {
				continue
			}
			kind := "report"
			if strings.HasPrefix(ref, "#") {
				kind = "post"
			} else if localCompactionArchivePath(ref) != "" {
				kind = "archive"
			}
			out = append(out, EvidenceRef{ID: fmt.Sprintf("ev-%d", idx+1), Kind: kind, Ref: ref})
		case map[string]any:
			ref, _ := x["ref"].(string)
			ref = strings.TrimSpace(ref)
			if ref == "" {
				continue
			}
			id, _ := x["id"].(string)
			id = strings.TrimSpace(id)
			if id == "" {
				id = fmt.Sprintf("ev-%d", idx+1)
			}
			kind, _ := x["kind"].(string)
			note, _ := x["note"].(string)
			out = append(out, EvidenceRef{ID: id, Kind: strings.TrimSpace(kind), Ref: ref, Note: strings.TrimSpace(note)})
		}
	}
	return out
}

func nullPtr(s sql.NullString) *string {
	if !s.Valid || s.String == "" {
		return nil
	}
	v := s.String
	return &v
}

func nullArg(s *string) any {
	if s == nil || *s == "" {
		return nil
	}
	return *s
}

func scanNode(scan func(dest ...any) error) (Node, error) {
	var n Node
	var proj, swarm, thread, agent, exp, act, sum, updBy sql.NullString
	var evJSON string
	var allow, reverify int
	err := scan(
		&n.GraphID, &n.ID, &n.Scope, &proj, &swarm, &thread, &agent,
		&n.Type, &n.Title, &n.Status, &exp, &act, &sum, &evJSON,
		&n.Revision, &allow, &reverify, &updBy, &n.CreatedAt, &n.UpdatedAt,
	)
	if err != nil {
		return n, err
	}
	n.ProjectID = nullPtr(proj)
	n.SwarmID = nullPtr(swarm)
	n.ThreadID = nullPtr(thread)
	n.AgentID = nullPtr(agent)
	if exp.Valid {
		v := exp.String
		n.Expect = &v
	}
	if act.Valid {
		v := act.String
		n.Actual = &v
	}
	if sum.Valid {
		v := sum.String
		n.Summary = &v
	}
	n.Evidence = parseEvidenceAny(evJSON)
	n.AllowPromotion = allow != 0
	n.NeedsReverify = reverify != 0
	n.UpdatedBy = nullPtr(updBy)
	return n, nil
}

const nodeSelectCols = `graph_id, id, scope, project_id, swarm_id, thread_id, agent_id,
	type, title, status, expect_text, actual_text, summary_text, evidence_json,
	revision, allow_promotion, needs_reverify, updated_by, created_at, updated_at`

func bumpGraphRevTx(ctx context.Context, tx *sql.Tx, graphID, scope string, projectID, swarmID *string, now string) (int, error) {
	var cur int
	err := tx.QueryRowContext(ctx, `SELECT revision FROM task_graph_meta WHERE graph_id = ?`, graphID).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx,
			`INSERT INTO task_graph_meta (graph_id, scope, project_id, swarm_id, revision, updated_at) VALUES (?, ?, ?, ?, 1, ?)`,
			graphID, scope, nullArg(projectID), nullArg(swarmID), now)
		return 1, err
	}
	if err != nil {
		return 0, err
	}
	next := cur + 1
	_, err = tx.ExecContext(ctx,
		`UPDATE task_graph_meta SET revision = ?, updated_at = ?, project_id = COALESCE(?, project_id), swarm_id = COALESCE(?, swarm_id) WHERE graph_id = ?`,
		next, now, nullArg(projectID), nullArg(swarmID), graphID)
	return next, err
}

// UpsertNode writes a task graph node and optionally replaces its outgoing edges.
func (s *Service) UpsertNode(ctx context.Context, in UpsertNodeInput) (Node, int, []string, []string, error) {
	db := s.DB()
	if db == nil {
		return Node{}, 0, nil, nil, &Error{503, "db_unavailable", "Database not initialized"}
	}
	graphID := strings.TrimSpace(in.GraphID)
	id := strings.TrimSpace(in.ID)
	if graphID == "" {
		return Node{}, 0, nil, nil, &Error{400, "bad_graph", "graphId is required"}
	}
	if id == "" {
		return Node{}, 0, nil, nil, &Error{400, "bad_node", "node id is required"}
	}
	if in.Type != "" && !ValidNodeTypes[in.Type] {
		return Node{}, 0, nil, nil, &Error{400, "bad_type", "invalid node type: " + in.Type}
	}
	if in.Status != "" && !ValidNodeStatuses[in.Status] {
		return Node{}, 0, nil, nil, &Error{400, "bad_status", "invalid node status: " + in.Status}
	}
	if err := EnsureTables(ctx, db); err != nil {
		return Node{}, 0, nil, nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Node{}, 0, nil, nil, err
	}
	defer tx.Rollback() //nolint:errcheck

	var prev *Node
	pRow, err := scanNode(tx.QueryRowContext(ctx, `SELECT `+nodeSelectCols+` FROM task_graph_nodes WHERE graph_id = ? AND id = ?`, graphID, id).Scan)
	if err == nil {
		prev = &pRow
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Node{}, 0, nil, nil, err
	}
	if in.ExpectedRevision != nil && prev != nil && prev.Revision != *in.ExpectedRevision {
		return Node{}, 0, nil, nil, &Error{409, "revision_conflict", fmt.Sprintf("node %s is at revision %d, expected %d", id, prev.Revision, *in.ExpectedRevision)}
	}
	scope := in.Scope
	if scope == "" {
		if prev != nil && prev.Scope != "" {
			scope = prev.Scope
		} else if in.SwarmID != nil && *in.SwarmID != "" {
			scope = "swarm"
		} else {
			scope = "project"
		}
	}
	projectID := in.ProjectID
	if projectID == nil && prev != nil {
		projectID = prev.ProjectID
	}
	swarmID := in.SwarmID
	if swarmID == nil && prev != nil {
		swarmID = prev.SwarmID
	}
	now := dbrow.Now()
	rev, err := bumpGraphRevTx(ctx, tx, graphID, scope, projectID, swarmID, now)
	if err != nil {
		return Node{}, 0, nil, nil, err
	}
	n := Node{
		GraphID:   graphID,
		ID:        id,
		Scope:     scope,
		ProjectID: projectID,
		SwarmID:   swarmID,
		Type:      "task",
		Title:     id,
		Status:    "pending",
		Evidence:  []EvidenceRef{},
		Revision:  rev,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if prev != nil {
		n.ThreadID = prev.ThreadID
		n.AgentID = prev.AgentID
		n.Type = prev.Type
		n.Title = prev.Title
		n.Status = prev.Status
		n.Expect = prev.Expect
		n.Actual = prev.Actual
		n.Summary = prev.Summary
		n.Evidence = prev.Evidence
		n.AllowPromotion = prev.AllowPromotion
		n.NeedsReverify = prev.NeedsReverify
		n.UpdatedBy = prev.UpdatedBy
		n.CreatedAt = prev.CreatedAt
	}
	if in.ThreadID != nil {
		n.ThreadID = in.ThreadID
	}
	if in.AgentID != nil {
		n.AgentID = in.AgentID
	}
	if in.Type != "" {
		n.Type = in.Type
	}
	if in.Title != nil && strings.TrimSpace(*in.Title) != "" {
		n.Title = strings.TrimSpace(*in.Title)
	}
	if in.Status != "" {
		n.Status = in.Status
	}
	if in.Expect != nil {
		n.Expect = in.Expect
	}
	if in.Actual != nil {
		n.Actual = in.Actual
	}
	if in.Summary != nil {
		n.Summary = in.Summary
	}
	if in.Evidence != nil {
		n.Evidence = parseEvidenceAny(in.Evidence)
	}
	if in.AllowPromotion != nil {
		n.AllowPromotion = *in.AllowPromotion
	}
	if in.NeedsReverify != nil {
		n.NeedsReverify = *in.NeedsReverify
	}
	if in.UpdatedBy != nil {
		n.UpdatedBy = in.UpdatedBy
	}
	evBytes, _ := json.Marshal(n.Evidence)
	allow := 0
	if n.AllowPromotion {
		allow = 1
	}
	reverify := 0
	if n.NeedsReverify {
		reverify = 1
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO task_graph_nodes (`+nodeSelectCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(graph_id, id) DO UPDATE SET
			scope = excluded.scope,
			project_id = excluded.project_id,
			swarm_id = excluded.swarm_id,
			thread_id = excluded.thread_id,
			agent_id = excluded.agent_id,
			type = excluded.type,
			title = excluded.title,
			status = excluded.status,
			expect_text = excluded.expect_text,
			actual_text = excluded.actual_text,
			summary_text = excluded.summary_text,
			evidence_json = excluded.evidence_json,
			revision = excluded.revision,
			allow_promotion = excluded.allow_promotion,
			needs_reverify = excluded.needs_reverify,
			updated_by = excluded.updated_by,
			updated_at = excluded.updated_at`,
		n.GraphID, n.ID, n.Scope, nullArg(n.ProjectID), nullArg(n.SwarmID), nullArg(n.ThreadID), nullArg(n.AgentID),
		n.Type, n.Title, n.Status, n.Expect, n.Actual, n.Summary, string(evBytes),
		n.Revision, allow, reverify, nullArg(n.UpdatedBy), n.CreatedAt, n.UpdatedAt,
	); err != nil {
		return Node{}, 0, nil, nil, err
	}
	replaceEdges := func(rel string, targets []string) error {
		if targets == nil {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_graph_edges WHERE graph_id = ? AND from_node_id = ? AND relation = ?`, graphID, id, rel); err != nil {
			return err
		}
		for _, raw := range targets {
			t := strings.TrimSpace(raw)
			if t == "" || t == id {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO task_graph_edges (graph_id, from_node_id, to_node_id, relation, note, created_at) VALUES (?, ?, ?, ?, NULL, ?)`,
				graphID, id, t, rel, now); err != nil {
				return err
			}
		}
		return nil
	}
	for _, spec := range []struct {
		rel string
		ts  []string
	}{
		{"depends_on", in.DependsOn},
		{"derived_from", in.DerivedFrom},
		{"contradicts", in.Contradicts},
		{"supersedes", in.Supersedes},
		{"verifies", in.Verifies},
	} {
		if err := replaceEdges(spec.rel, spec.ts); err != nil {
			return Node{}, 0, nil, nil, err
		}
	}
	reverifyNodes := []string{}
	if n.Status == "rejected" || n.Status == "invalidated" {
		rows, err := tx.QueryContext(ctx, `
			WITH RECURSIVE impacted(node_id, depth) AS (
				SELECT from_node_id, 1 FROM task_graph_edges
				WHERE graph_id = ? AND to_node_id = ? AND relation IN ('depends_on', 'derived_from')
				UNION
				SELECT e.from_node_id, i.depth + 1 FROM task_graph_edges e
				JOIN impacted i ON e.graph_id = ? AND e.to_node_id = i.node_id
				WHERE e.relation IN ('depends_on', 'derived_from') AND i.depth < 16
			)
			SELECT DISTINCT node_id FROM impacted WHERE node_id != ?`, graphID, id, graphID, id)
		if err != nil {
			return Node{}, 0, nil, nil, err
		}
		var downstream []string
		for rows.Next() {
			var did string
			if err := rows.Scan(&did); err != nil {
				rows.Close()
				return Node{}, 0, nil, nil, err
			}
			downstream = append(downstream, did)
		}
		rows.Close()
		for _, did := range downstream {
			res, err := tx.ExecContext(ctx,
				`UPDATE task_graph_nodes SET needs_reverify = 1, revision = ?, updated_at = ?
				 WHERE graph_id = ? AND id = ? AND status IN ('done', 'in_progress')`,
				rev, now, graphID, did)
			if err != nil {
				return Node{}, 0, nil, nil, err
			}
			if aff, _ := res.RowsAffected(); aff > 0 {
				reverifyNodes = append(reverifyNodes, did)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return Node{}, 0, nil, nil, err
	}
	invalidated := []string{}
	if (n.Status == "rejected" || n.Status == "invalidated") && s.OnNodeInvalidated != nil {
		reason := fmt.Sprintf("Node %s %s", n.ID, n.Status)
		if n.Actual != nil && *n.Actual != "" {
			reason = *n.Actual
		} else if n.Summary != nil && *n.Summary != "" {
			reason = *n.Summary
		}
		if ids, err := s.OnNodeInvalidated(ctx, graphID, n.ID, reason); err == nil {
			invalidated = ids
		}
	}
	return n, rev, reverifyNodes, invalidated, nil
}

// GetGraph returns a graph snapshot along with deterministic Mermaid text and LLM context.
func (s *Service) GetGraph(ctx context.Context, graphID, swarmID, projectID string, sinceRev int) (map[string]any, error) {
	db := s.DB()
	if db == nil {
		return nil, &Error{503, "db_unavailable", "Database not initialized"}
	}
	gid := strings.TrimSpace(graphID)
	if gid == "" && strings.TrimSpace(swarmID) != "" {
		gid = strings.TrimSpace(swarmID)
	}
	if gid == "" && strings.TrimSpace(projectID) != "" {
		gid = "proj_" + strings.TrimSpace(projectID)
	}
	if gid == "" {
		return nil, &Error{400, "bad_graph", "graphId, swarmId, or projectId is required"}
	}
	if err := EnsureTables(ctx, db); err != nil {
		return nil, err
	}
	var scope string
	var metaProj, metaSwarm sql.NullString
	var rev int
	err := db.QueryRowContext(ctx, `SELECT scope, project_id, swarm_id, revision FROM task_graph_meta WHERE graph_id = ?`, gid).
		Scan(&scope, &metaProj, &metaSwarm, &rev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if pid := strings.TrimSpace(projectID); pid != "" && metaProj.Valid && metaProj.String != "" && metaProj.String != pid {
		return nil, &Error{403, "forbidden_project", "graph belongs to a different project"}
	}
	nRows, err := db.QueryContext(ctx, `SELECT `+nodeSelectCols+` FROM task_graph_nodes WHERE graph_id = ? ORDER BY id ASC`, gid)
	if err != nil {
		return nil, err
	}
	nodes := []Node{}
	for nRows.Next() {
		n, err := scanNode(nRows.Scan)
		if err != nil {
			nRows.Close()
			return nil, err
		}
		nodes = append(nodes, n)
	}
	nRows.Close()
	eRows, err := db.QueryContext(ctx, `SELECT graph_id, from_node_id, to_node_id, relation, note, created_at FROM task_graph_edges WHERE graph_id = ? ORDER BY relation ASC, from_node_id ASC, to_node_id ASC`, gid)
	if err != nil {
		return nil, err
	}
	edges := []Edge{}
	for eRows.Next() {
		var e Edge
		var note sql.NullString
		if err := eRows.Scan(&e.GraphID, &e.FromNodeID, &e.ToNodeID, &e.Relation, &note, &e.CreatedAt); err != nil {
			eRows.Close()
			return nil, err
		}
		e.Note = nullPtr(note)
		edges = append(edges, e)
	}
	eRows.Close()
	changed := nodes
	if sinceRev > 0 {
		changed = []Node{}
		for _, n := range nodes {
			if n.Revision > sinceRev {
				changed = append(changed, n)
			}
		}
	}
	snap := Snapshot{
		GraphID:      gid,
		Scope:        scope,
		ProjectID:    nullPtr(metaProj),
		SwarmID:      nullPtr(metaSwarm),
		Revision:     rev,
		Nodes:        nodes,
		Edges:        edges,
		ChangedNodes: changed,
	}
	return map[string]any{
		"graphId":      gid,
		"scope":        scope,
		"projectId":    snap.ProjectID,
		"swarmId":      snap.SwarmID,
		"revision":     rev,
		"nodes":        nodes,
		"changedNodes": changed,
		"edges":        edges,
		"mermaid":      RenderMermaid(nodes, edges),
		"context":      FormatContext(snap, sinceRev, ""),
	}, nil
}

// GetEvidence returns a node and its resolved evidence refs (only reading local compaction archive files).
func (s *Service) GetEvidence(ctx context.Context, graphID, nodeID string) (map[string]any, error) {
	db := s.DB()
	if db == nil {
		return nil, &Error{503, "db_unavailable", "Database not initialized"}
	}
	if err := EnsureTables(ctx, db); err != nil {
		return nil, err
	}
	n, err := scanNode(db.QueryRowContext(ctx, `SELECT `+nodeSelectCols+` FROM task_graph_nodes WHERE graph_id = ? AND id = ?`, strings.TrimSpace(graphID), strings.TrimSpace(nodeID)).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &Error{404, "node_not_found", fmt.Sprintf("no node %s in graph %s", nodeID, graphID)}
	}
	if err != nil {
		return nil, err
	}
	resolved := make([]map[string]any, 0, len(n.Evidence))
	for _, ev := range n.Evidence {
		item := map[string]any{"id": ev.ID, "ref": ev.Ref}
		if ev.Kind != "" {
			item["kind"] = ev.Kind
		}
		if ev.Note != "" {
			item["note"] = ev.Note
		}
		if ap := localCompactionArchivePath(ev.Ref); ap != "" {
			if data, err := os.ReadFile(ap); err == nil {
				item["exists"] = true
				text := string(data)
				if len(text) > 2000 {
					text = text[:2000]
				}
				item["excerpt"] = text
			} else {
				item["exists"] = false
			}
		}
		resolved = append(resolved, item)
	}
	return map[string]any{"node": n, "resolvedEvidence": resolved}, nil
}

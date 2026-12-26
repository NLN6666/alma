package taskgraph

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/yetone/alma/server-go/internal/dbrow"
	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/router"
)

const Group = "taskgraph"

type Service struct {
	DB                func() *sql.DB
	OnNodeInvalidated func(ctx context.Context, graphID, nodeID, reason string) ([]string, error)
}

func (s *Service) Register(r *router.Registry) {
	r.Handle(http.MethodGet, "/api/task-graph", Group, false, s.getGraph)
	r.Handle(http.MethodPost, "/api/task-graph/node", Group, true, s.upsertNode)
	r.Handle(http.MethodPost, "/api/task-graph/edge", Group, true, s.upsertEdge)
	r.Handle(http.MethodGet, "/api/task-graph/evidence", Group, false, s.getEvidence)
}

func sendErr(w http.ResponseWriter, r *http.Request, err error) {
	status, code := http.StatusInternalServerError, "internal"
	var te *Error
	if errors.As(err, &te) {
		status, code = te.Status, te.Code
	}
	httpx.JSON(w, r, status, map[string]any{
		"error": map[string]any{"code": code, "message": err.Error()},
	})
}

func (s *Service) getGraph(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	q := r.URL.Query()
	since := 0
	if raw := strings.TrimSpace(q.Get("sinceRev")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			since = n
		}
	}
	out, err := s.GetGraph(r.Context(), q.Get("graphId"), q.Get("swarmId"), q.Get("projectId"), since)
	if err != nil {
		sendErr(w, r, err)
		return nil
	}
	httpx.JSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Service) upsertNode(w http.ResponseWriter, r *http.Request, body []byte, over bool) error {
	if over {
		sendErr(w, r, &Error{413, "too_large", "request entity too large"})
		return nil
	}
	var in UpsertNodeInput
	if err := json.Unmarshal(body, &in); err != nil {
		sendErr(w, r, &Error{400, "bad_json", err.Error()})
		return nil
	}
	node, rev, reverify, invalidated, err := s.UpsertNode(r.Context(), in)
	if err != nil {
		sendErr(w, r, err)
		return nil
	}
	snap, _ := s.GetGraph(r.Context(), node.GraphID, "", "", 0)
	out := map[string]any{
		"node":                 node,
		"revision":             rev,
		"reverifyNodes":        reverify,
		"invalidatedMemoryIds": invalidated,
	}
	if snap != nil {
		out["mermaid"] = snap["mermaid"]
		out["context"] = snap["context"]
	}
	httpx.JSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Service) upsertEdge(w http.ResponseWriter, r *http.Request, body []byte, over bool) error {
	if over {
		sendErr(w, r, &Error{413, "too_large", "request entity too large"})
		return nil
	}
	var in struct {
		GraphID    string  `json:"graphId"`
		FromNodeID string  `json:"fromNodeId"`
		ToNodeID   string  `json:"toNodeId"`
		Relation   string  `json:"relation"`
		Note       *string `json:"note"`
		Remove     bool    `json:"remove"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		sendErr(w, r, &Error{400, "bad_json", err.Error()})
		return nil
	}
	if in.GraphID == "" || in.FromNodeID == "" || in.ToNodeID == "" {
		sendErr(w, r, &Error{400, "bad_edge", "graphId, fromNodeId, and toNodeId are required"})
		return nil
	}
	if in.Relation == "" {
		in.Relation = "depends_on"
	}
	if !ValidEdgeRelations[in.Relation] {
		sendErr(w, r, &Error{400, "bad_relation", "invalid relation: " + in.Relation})
		return nil
	}
	db := s.DB()
	if db == nil {
		sendErr(w, r, &Error{503, "db_unavailable", "Database not initialized"})
		return nil
	}
	if err := EnsureTables(r.Context(), db); err != nil {
		sendErr(w, r, err)
		return nil
	}
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		sendErr(w, r, err)
		return nil
	}
	defer tx.Rollback() //nolint:errcheck
	now := dbrow.Now()
	if in.Remove {
		_, err = tx.ExecContext(r.Context(), `DELETE FROM task_graph_edges WHERE graph_id = ? AND from_node_id = ? AND to_node_id = ? AND relation = ?`, in.GraphID, in.FromNodeID, in.ToNodeID, in.Relation)
	} else {
		_, err = tx.ExecContext(r.Context(), `
			INSERT INTO task_graph_edges (graph_id, from_node_id, to_node_id, relation, note, created_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(graph_id, from_node_id, to_node_id, relation) DO UPDATE SET note = excluded.note`,
			in.GraphID, in.FromNodeID, in.ToNodeID, in.Relation, in.Note, now)
	}
	if err != nil {
		sendErr(w, r, err)
		return nil
	}
	rev, err := bumpGraphRevTx(r.Context(), tx, in.GraphID, "project", nil, nil, now)
	if err != nil {
		sendErr(w, r, err)
		return nil
	}
	if err := tx.Commit(); err != nil {
		sendErr(w, r, err)
		return nil
	}
	httpx.JSON(w, r, http.StatusOK, map[string]any{"ok": true, "revision": rev})
	return nil
}

func (s *Service) getEvidence(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	q := r.URL.Query()
	gid := strings.TrimSpace(q.Get("graphId"))
	nid := strings.TrimSpace(q.Get("nodeId"))
	if gid == "" || nid == "" {
		sendErr(w, r, &Error{400, "bad_query", "graphId and nodeId are required"})
		return nil
	}
	out, err := s.GetEvidence(r.Context(), gid, nid)
	if err != nil {
		sendErr(w, r, err)
		return nil
	}
	httpx.JSON(w, r, http.StatusOK, out)
	return nil
}

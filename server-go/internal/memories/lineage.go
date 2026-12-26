package memories

// P2 Memory lineage store and recursive invalidation propagation.
// Mirrors electron/memory-lineage.ts. Tables are created lazily inside
// ensureLineageTables() so schema.golden stays untouched.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/alma/server-go/internal/dbrow"
	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/router"
)

type lineageEdge struct {
	ID         string  `json:"id"`
	MemoryID   string  `json:"memoryId"`
	SourceKind string  `json:"sourceKind"`
	SourceID   string  `json:"sourceId"`
	Relation   string  `json:"relation"`
	ProjectID  *string `json:"projectId"`
	Note       *string `json:"note"`
	CreatedAt  string  `json:"createdAt"`
}

func validLineageRelation(r string) bool {
	return r == "derived_from" || r == "supersedes" || r == "contradicts"
}

func validLineageSourceKind(k string) bool {
	return k == "task_node" || k == "memory" || k == "archive" || k == "evidence"
}

func ensureLineageTables(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS memory_lineage_edges (
			id TEXT PRIMARY KEY,
			memory_id TEXT NOT NULL,
			source_kind TEXT NOT NULL,
			source_id TEXT NOT NULL,
			relation TEXT NOT NULL,
			project_id TEXT,
			note TEXT,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_memory_lineage_memory ON memory_lineage_edges(memory_id)`,
		`CREATE INDEX IF NOT EXISTS idx_memory_lineage_source ON memory_lineage_edges(source_kind, source_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_memory_lineage_uniq ON memory_lineage_edges(memory_id, source_kind, source_id, relation)`,
	}
	for _, stmt := range stmts {
		if _, err := q.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func newLineageEdgeID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "ml_" + strconv.FormatInt(time.Now().UnixMilli(), 36) + "_" + hex.EncodeToString(b[:])
}

func patchMemoryMetaTx(ctx context.Context, tx *sql.Tx, memoryID string, patch map[string]any, now string) (bool, error) {
	var raw sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT metadata FROM memories WHERE id = ?`, memoryID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	meta := jsonx.NewObject()
	if raw.Valid && raw.String != "" {
		if parsed, err := jsonx.Parse([]byte(raw.String)); err == nil {
			if o, ok := jsonx.AsObject(parsed); ok && o != nil {
				meta = o.Clone()
			}
		}
	}
	for k, v := range patch {
		if v == nil {
			meta.Delete(k)
		} else {
			meta.Set(k, v)
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE memories SET metadata = ?, updated_at = ? WHERE id = ?`, jsonx.MarshalString(meta), now, memoryID)
	return err == nil, err
}

func addLineageEdgeTx(ctx context.Context, tx *sql.Tx, memoryID, sourceKind, sourceID, relation, projectID, note string) (*lineageEdge, error) {
	memoryID = strings.TrimSpace(memoryID)
	sourceID = strings.TrimSpace(sourceID)
	if memoryID == "" {
		return nil, errors.New("memoryId is required")
	}
	if sourceID == "" {
		return nil, errors.New("sourceId is required")
	}
	if !validLineageSourceKind(sourceKind) {
		return nil, fmt.Errorf("invalid sourceKind: %s", sourceKind)
	}
	if !validLineageRelation(relation) {
		return nil, fmt.Errorf("invalid relation: %s", relation)
	}
	if err := ensureLineageTables(ctx, tx); err != nil {
		return nil, err
	}
	var e lineageEdge
	var proj, nt sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT id, memory_id, source_kind, source_id, relation, project_id, note, created_at
		 FROM memory_lineage_edges
		 WHERE memory_id = ? AND source_kind = ? AND source_id = ? AND relation = ?`,
		memoryID, sourceKind, sourceID, relation,
	).Scan(&e.ID, &e.MemoryID, &e.SourceKind, &e.SourceID, &e.Relation, &proj, &nt, &e.CreatedAt)
	now := dbrow.Now()
	if errors.Is(err, sql.ErrNoRows) {
		e = lineageEdge{
			ID:         newLineageEdgeID(),
			MemoryID:   memoryID,
			SourceKind: sourceKind,
			SourceID:   sourceID,
			Relation:   relation,
			CreatedAt:  now,
		}
		var projArg, noteArg any
		if projectID = strings.TrimSpace(projectID); projectID != "" {
			p := projectID
			e.ProjectID = &p
			projArg = p
		}
		if note = strings.TrimSpace(note); note != "" {
			n := note
			e.Note = &n
			noteArg = n
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO memory_lineage_edges (id, memory_id, source_kind, source_id, relation, project_id, note, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			e.ID, e.MemoryID, e.SourceKind, e.SourceID, e.Relation, projArg, noteArg, e.CreatedAt,
		); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else {
		if proj.Valid && proj.String != "" {
			p := proj.String
			e.ProjectID = &p
		}
		if nt.Valid && nt.String != "" {
			n := nt.String
			e.Note = &n
		}
	}
	if relation == "supersedes" && sourceKind == "memory" && sourceID != memoryID {
		if _, err := patchMemoryMetaTx(ctx, tx, sourceID, map[string]any{
			"lineageStatus": "superseded",
			"supersededBy":  memoryID,
		}, now); err != nil {
			return nil, err
		}
	} else if relation == "contradicts" && sourceKind == "memory" && sourceID != memoryID {
		if _, err := patchMemoryMetaTx(ctx, tx, sourceID, map[string]any{
			"lineageStatus": "disputed",
		}, now); err != nil {
			return nil, err
		}
	}
	return &e, nil
}

// PropagateSourceInvalidation marks every memory transitively derived from
// (sourceKind, sourceId) as status (default "invalidated").
func PropagateSourceInvalidation(ctx context.Context, db *sql.DB, sourceKind, sourceID, reason, status string) ([]string, error) {
	if db == nil {
		return nil, nil
	}
	sourceID = strings.TrimSpace(sourceID)
	if sourceID == "" {
		return nil, nil
	}
	if !validLineageSourceKind(sourceKind) {
		return nil, fmt.Errorf("invalid sourceKind: %s", sourceKind)
	}
	if status == "" {
		status = "invalidated"
	}
	if reason = strings.TrimSpace(reason); reason == "" {
		reason = fmt.Sprintf("Source %s:%s %s", sourceKind, sourceID, status)
	}
	if err := ensureLineageTables(ctx, db); err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	rows, err := tx.QueryContext(ctx, `
		WITH RECURSIVE impacted(memory_id, depth) AS (
			SELECT memory_id, 1
			FROM memory_lineage_edges
			WHERE source_kind = ? AND source_id = ? AND relation = 'derived_from'
			UNION
			SELECT e.memory_id, i.depth + 1
			FROM memory_lineage_edges e
			JOIN impacted i ON e.source_kind = 'memory' AND e.source_id = i.memory_id
			WHERE e.relation = 'derived_from' AND i.depth < 16
		)
		SELECT DISTINCT memory_id FROM impacted`,
		sourceKind, sourceID,
	)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if sourceKind == "memory" && !seen[sourceID] {
		ids = append(ids, sourceID)
	}
	now := dbrow.Now()
	invalidatedBy := sourceKind + ":" + sourceID
	updated := make([]string, 0, len(ids))
	for _, id := range ids {
		ok, err := patchMemoryMetaTx(ctx, tx, id, map[string]any{
			"lineageStatus":      status,
			"invalidatedBy":      invalidatedBy,
			"invalidatedAt":      now,
			"invalidationReason": reason,
		}, now)
		if err != nil {
			return nil, err
		}
		if ok {
			updated = append(updated, id)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return updated, nil
}

// PropagateNodeInvalidation is the hook taskgraph calls when a node turns
// rejected or invalidated.
func (s *Service) PropagateNodeInvalidation(ctx context.Context, graphID, nodeID, reason string) ([]string, error) {
	if s == nil || s.DB == nil {
		return nil, nil
	}
	db := s.DB()
	if db == nil {
		return nil, nil
	}
	return PropagateSourceInvalidation(ctx, db, "task_node", graphID+":"+nodeID, reason, "invalidated")
}

func (s *Service) registerLineage(r *router.Registry) {
	r.Handle(http.MethodPost, "/api/memories/lineage", Group, true, s.lineageMutate)
	r.Handle(http.MethodGet, "/api/memories/:id/lineage", Group, false, s.lineageGet)
}

func (s *Service) lineageMutate(w http.ResponseWriter, r *http.Request, body []byte, over bool) error {
	db, err := s.db(r.Context())
	if err != nil {
		return err
	}
	in, ok := jsonBody(r, body, over)
	if !ok {
		httpx.JSON(w, r, http.StatusBadRequest, obj("error", "Invalid JSON body"))
		return nil
	}
	action, _ := in.Val("action").(string)
	if action == "invalidate" || action == "freeze" || action == "dispute" {
		status := "invalidated"
		if action == "freeze" {
			status = "frozen"
		} else if action == "dispute" {
			status = "disputed"
		}
		sourceKind, _ := in.Val("sourceKind").(string)
		sourceID, _ := in.Val("sourceId").(string)
		reason, _ := in.Val("reason").(string)
		if !validLineageSourceKind(sourceKind) || strings.TrimSpace(sourceID) == "" {
			httpx.JSON(w, r, http.StatusBadRequest, obj("error", "valid sourceKind and sourceId are required"))
			return nil
		}
		ids, err := PropagateSourceInvalidation(r.Context(), db, sourceKind, sourceID, reason, status)
		if err != nil {
			httpx.JSON(w, r, http.StatusInternalServerError, obj("error", err.Error()))
			return nil
		}
		out := make([]any, len(ids))
		for i, id := range ids {
			out[i] = id
		}
		httpx.JSON(w, r, http.StatusOK, obj("invalidatedMemoryIds", out, "status", status))
		return nil
	}
	if action == "verify" {
		memID, _ := in.Val("memoryId").(string)
		verifiedBy, _ := in.Val("verifiedBy").(string)
		if strings.TrimSpace(verifiedBy) == "" {
			verifiedBy = "manual"
		}
		if strings.TrimSpace(memID) == "" {
			httpx.JSON(w, r, http.StatusBadRequest, obj("error", "memoryId is required"))
			return nil
		}
		tx, err := db.BeginTx(r.Context(), nil)
		if err != nil {
			httpx.JSON(w, r, http.StatusInternalServerError, obj("error", err.Error()))
			return nil
		}
		defer tx.Rollback() //nolint:errcheck
		ok, err := patchMemoryMetaTx(r.Context(), tx, strings.TrimSpace(memID), map[string]any{
			"lineageStatus":      "active",
			"verifiedBy":         verifiedBy,
			"invalidatedBy":      nil,
			"invalidatedAt":      nil,
			"invalidationReason": nil,
		}, dbrow.Now())
		if err != nil {
			httpx.JSON(w, r, http.StatusInternalServerError, obj("error", err.Error()))
			return nil
		}
		if err := tx.Commit(); err != nil {
			httpx.JSON(w, r, http.StatusInternalServerError, obj("error", err.Error()))
			return nil
		}
		if !ok {
			httpx.JSON(w, r, http.StatusNotFound, obj("error", "Memory not found"))
			return nil
		}
		httpx.JSON(w, r, http.StatusOK, obj("ok", true, "memoryId", strings.TrimSpace(memID), "status", "active"))
		return nil
	}
	memoryID, _ := in.Val("memoryId").(string)
	sourceKind, _ := in.Val("sourceKind").(string)
	sourceID, _ := in.Val("sourceId").(string)
	relation, _ := in.Val("relation").(string)
	projectID, _ := in.Val("projectId").(string)
	note, _ := in.Val("note").(string)
	if relation == "" {
		relation = "derived_from"
	}
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.JSON(w, r, http.StatusInternalServerError, obj("error", err.Error()))
		return nil
	}
	defer tx.Rollback() //nolint:errcheck
	edge, err := addLineageEdgeTx(r.Context(), tx, memoryID, sourceKind, sourceID, relation, projectID, note)
	if err != nil {
		httpx.JSON(w, r, http.StatusBadRequest, obj("error", err.Error()))
		return nil
	}
	if err := tx.Commit(); err != nil {
		httpx.JSON(w, r, http.StatusInternalServerError, obj("error", err.Error()))
		return nil
	}
	httpx.JSON(w, r, http.StatusCreated, edge)
	return nil
}

func (s *Service) lineageGet(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	db, err := s.db(r.Context())
	if err != nil {
		return err
	}
	id := strings.TrimSpace(router.Param(r, "id"))
	if id == "" {
		httpx.JSON(w, r, http.StatusBadRequest, obj("error", "memory id is required"))
		return nil
	}
	if err := ensureLineageTables(r.Context(), db); err != nil {
		httpx.JSON(w, r, http.StatusInternalServerError, obj("error", err.Error()))
		return nil
	}
	var rawMeta sql.NullString
	_ = db.QueryRowContext(r.Context(), `SELECT metadata FROM memories WHERE id = ?`, id).Scan(&rawMeta)
	status := "active"
	if rawMeta.Valid && rawMeta.String != "" {
		if parsed, err := jsonx.Parse([]byte(rawMeta.String)); err == nil {
			if o, ok := jsonx.AsObject(parsed); ok && o != nil {
				if st := metaStr(o, "lineageStatus"); st != "" {
					status = st
				}
			}
		}
	}
	scanEdges := func(query string, arg string) ([]lineageEdge, error) {
		rows, err := db.QueryContext(r.Context(), query, arg)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []lineageEdge{}
		for rows.Next() {
			var e lineageEdge
			var proj, nt sql.NullString
			if err := rows.Scan(&e.ID, &e.MemoryID, &e.SourceKind, &e.SourceID, &e.Relation, &proj, &nt, &e.CreatedAt); err != nil {
				return nil, err
			}
			if proj.Valid && proj.String != "" {
				p := proj.String
				e.ProjectID = &p
			}
			if nt.Valid && nt.String != "" {
				n := nt.String
				e.Note = &n
			}
			out = append(out, e)
		}
		return out, rows.Err()
	}
	incoming, err := scanEdges(`SELECT id, memory_id, source_kind, source_id, relation, project_id, note, created_at FROM memory_lineage_edges WHERE memory_id = ? ORDER BY created_at ASC`, id)
	if err != nil {
		httpx.JSON(w, r, http.StatusInternalServerError, obj("error", err.Error()))
		return nil
	}
	outgoing, err := scanEdges(`SELECT id, memory_id, source_kind, source_id, relation, project_id, note, created_at FROM memory_lineage_edges WHERE source_kind = 'memory' AND source_id = ? ORDER BY created_at ASC`, id)
	if err != nil {
		httpx.JSON(w, r, http.StatusInternalServerError, obj("error", err.Error()))
		return nil
	}
	drows, err := db.QueryContext(r.Context(), `
		WITH RECURSIVE impacted(memory_id, depth) AS (
			SELECT memory_id, 1 FROM memory_lineage_edges WHERE source_kind = 'memory' AND source_id = ? AND relation = 'derived_from'
			UNION
			SELECT e.memory_id, i.depth + 1
			FROM memory_lineage_edges e
			JOIN impacted i ON e.source_kind = 'memory' AND e.source_id = i.memory_id
			WHERE e.relation = 'derived_from' AND i.depth < 16
		)
		SELECT DISTINCT memory_id FROM impacted WHERE memory_id != ?`, id, id)
	if err != nil {
		httpx.JSON(w, r, http.StatusInternalServerError, obj("error", err.Error()))
		return nil
	}
	defer drows.Close()
	downstream := []string{}
	for drows.Next() {
		var did string
		if err := drows.Scan(&did); err != nil {
			httpx.JSON(w, r, http.StatusInternalServerError, obj("error", err.Error()))
			return nil
		}
		downstream = append(downstream, did)
	}
	httpx.JSON(w, r, http.StatusOK, map[string]any{
		"memoryId":           id,
		"status":             status,
		"incoming":           incoming,
		"outgoing":           outgoing,
		"impactedDownstream": downstream,
	})
	return nil
}

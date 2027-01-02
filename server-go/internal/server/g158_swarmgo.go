package server

// G158: swarms on Go. Node's SwarmService (electron/swarm) kept each
// swarm's files and rang its members' doorbells, so a running swarm kept
// Node awake ("active swarm") and every `alma swarm …` call went through
// it. Where herdr is Go's (G136), the swarm service is too
// (internal/swarm): its routes are served here, its doorbell runs on the
// herdr runtime, and Node, started with ALMA_GO_SWARMS=1, builds none.
// ALMA_NODE_SWARMS=1 leaves swarms to Node.

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"

	"github.com/yetone/alma/server-go/internal/herdr"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/router"
	"github.com/yetone/alma/server-go/internal/store"
	"github.com/yetone/alma/server-go/internal/swarm"
	"github.com/yetone/alma/server-go/internal/taskgraph"
	"github.com/yetone/alma/server-go/internal/workspaces"
)

const (
	swarmsGoKey   = "ALMA_GO_SWARMS"   // told to Node: build no SwarmService
	swarmsNodeKey = "ALMA_NODE_SWARMS" // kill switch: 1 leaves swarms to Node
)

// swarmGoRegister builds the swarm service when herdr is Go's, and serves
// its routes (over the idle readers of G151 and G152, registered before).
func (s *Server) swarmGoRegister(r *router.Registry) {
	if s.herdrRT == nil || s.herdrSvc == nil || os.Getenv(swarmsNodeKey) == "1" {
		return
	}
	dir := s.cfg.DataDir
	if dir == "" {
		dir = store.DataDir()
	}
	s.swarms = swarm.New(swarm.Options{
		Far:  s.herdrRT.FarSwarms().Ask,
		Dir:  filepath.Join(dir, "swarms"),
		Host: func() swarm.Host { return swarmHost{s.herdrRT, s.herdrSvc} },
		Branch: func(dir, name string) string {
			return workspaces.GeneratedBranch(context.Background(), s.DB(), dir, name)
		},
		Changed: func(id string) {
			if s.Threads == nil {
				return
			}
			data := jsonx.NewObject()
			data.Set("swarmId", id)
			if err := s.Threads.Broadcast(context.Background(), "swarm_changed", data, nil); err != nil {
				log.Printf("[swarm] broadcast %v", err)
			}
		},
		OnGraphSync: func(st *swarm.State, rev int, nodes []taskgraph.Node, edges []taskgraph.Edge) {
			db := s.DB()
			if db == nil {
				return
			}
			ctx := context.Background()
			if err := taskgraph.EnsureTables(ctx, db); err != nil {
				log.Printf("[swarm] graph sync ensure: %v", err)
				return
			}
			var projID any
			if st.WorkspaceID != "" && st.WorkspaceID != "default" {
				projID = st.WorkspaceID
			}
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				log.Printf("[swarm] graph sync tx: %v", err)
				return
			}
			defer tx.Rollback() //nolint:errcheck
			_, _ = tx.ExecContext(ctx, `
				INSERT INTO task_graph_meta (graph_id, scope, project_id, swarm_id, revision, updated_at)
				VALUES (?, 'swarm', ?, ?, ?, ?)
				ON CONFLICT(graph_id) DO UPDATE SET project_id = COALESCE(excluded.project_id, project_id), revision = excluded.revision, updated_at = excluded.updated_at`,
				st.ID, projID, st.ID, rev, st.UpdatedAt)
			for _, n := range nodes {
				evBytes, _ := json.Marshal(n.Evidence)
				allow, revFlag := 0, 0
				if n.AllowPromotion {
					allow = 1
				}
				if n.NeedsReverify {
					revFlag = 1
				}
				_, _ = tx.ExecContext(ctx, `
					INSERT INTO task_graph_nodes (
						graph_id, id, scope, project_id, swarm_id, thread_id, agent_id,
						type, title, status, expect_text, actual_text, summary_text,
						evidence_json, revision, allow_promotion, needs_reverify, updated_by,
						created_at, updated_at
					) VALUES (?, ?, 'swarm', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
					ON CONFLICT(graph_id, id) DO UPDATE SET
						project_id = excluded.project_id,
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
					st.ID, n.ID, projID, st.ID, n.ThreadID, n.AgentID,
					n.Type, n.Title, n.Status, n.Expect, n.Actual, n.Summary,
					string(evBytes), n.Revision, allow, revFlag, n.UpdatedBy, n.CreatedAt, n.UpdatedAt)
			}
			_, _ = tx.ExecContext(ctx, `DELETE FROM task_graph_edges WHERE graph_id = ?`, st.ID)
			for _, e := range edges {
				_, _ = tx.ExecContext(ctx, `INSERT OR IGNORE INTO task_graph_edges (graph_id, from_node_id, to_node_id, relation, note, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
					st.ID, e.FromNodeID, e.ToNodeID, e.Relation, e.Note, e.CreatedAt)
			}
			if err := tx.Commit(); err != nil {
				log.Printf("[swarm] graph sync commit: %v", err)
				return
			}
			if s.memories != nil {
				for _, n := range nodes {
					if n.Status == "rejected" || n.Status == "invalidated" {
						reason := "Swarm node " + n.ID + " " + n.Status
						if n.Actual != nil && *n.Actual != "" {
							reason = *n.Actual
						} else if n.Summary != nil && *n.Summary != "" {
							reason = *n.Summary
						}
						_, _ = s.memories.PropagateNodeInvalidation(ctx, st.ID, n.ID, reason)
					}
				}
			}
		},
	})
	s.swarms.Register(r, herdr.Group)
	s.herdrSvc.Crew = s.swarms.Retire
}

// swarmGoNodeEnv tells the Node child to leave swarms to Go.
func (s *Server) swarmGoNodeEnv() []string {
	if s.swarms == nil {
		return nil
	}
	return []string{swarmsGoKey + "=1"}
}

// swarmHost is BoardHerdrHost over the herdr runtime.
type swarmHost struct {
	rt  *herdr.Runtime
	svc *herdr.Service
}

func (h swarmHost) Panes() map[string]*swarm.Pane {
	if !h.rt.Hub.Online() {
		return nil
	}
	snap := h.rt.Hub.CurrentSnapshot()
	if snap == nil {
		return nil
	}
	list, ok := snap.Val("panes").([]any)
	if !ok {
		return nil
	}
	out := make(map[string]*swarm.Pane, len(list))
	for _, v := range list {
		o, ok := jsonx.AsObject(v)
		if !ok {
			continue
		}
		str := func(k string) string { x, _ := o.Val(k).(string); return x }
		p := &swarm.Pane{PaneID: str("pane_id"), TabID: str("tab_id"), WorkspaceID: str("workspace_id"), AgentStatus: str("agent_status"), TurnTitle: str("turn_title"), TerminalTitleStripped: str("terminal_title_stripped"), BlockedKind: str("blocked_kind")}
		if a, ok := o.Val("agent").(string); ok {
			p.Agent = &a
		}
		if c, ok := o.Val("cwd").(string); ok {
			p.Cwd = &c
		}
		out[p.PaneID] = p
	}
	return out
}

// boardErr is what the host's call throws for an {error} answer.
func boardErr(res *jsonx.Object) error {
	e, ok := jsonx.AsObject(res.Val("error"))
	if !ok {
		return nil
	}
	msg, _ := e.Val("message").(string)
	if e.Val("rpc") == true {
		code, _ := e.Val("code").(string)
		return &swarm.RPCError{Code: code, Message: msg}
	}
	return errors.New(msg)
}

func (h swarmHost) Start(body *jsonx.Object) (swarm.Started, error) {
	op := jsonx.NewObject()
	op.Set("op", "start")
	op.Set("body", body)
	res := h.svc.BoardOp(context.Background(), op)
	if err := boardErr(res); err != nil {
		return swarm.Started{}, err
	}
	var out swarm.Started
	if v, ok := jsonx.AsObject(res.Val("value")); ok {
		out.PaneID, _ = v.Val("pane_id").(string)
		out.Agent, _ = v.Val("agent").(string)
		out.WorkspaceID, _ = v.Val("workspace_id").(string)
	}
	return out, nil
}

func (h swarmHost) Call(method string, params *jsonx.Object) error {
	op := jsonx.NewObject()
	op.Set("op", "call")
	op.Set("method", method)
	op.Set("params", params)
	return boardErr(h.svc.BoardOp(context.Background(), op))
}

func (h swarmHost) Join(onStatus func()) func() {
	_, leave := h.rt.Hub.Join(func(msg *jsonx.Object) {
		if msg.Val("type") == "status" {
			onStatus()
		}
	})
	return leave
}

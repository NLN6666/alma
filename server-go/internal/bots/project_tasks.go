package bots

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var errProjectOwned = berr(409, "Project task requires its CollabPanel execution and approval")

func projectDigest(parts ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}

// Disabled mappings still own their tasks. Never turn revocation into a
// private dispatch. Only opaque binding IDs leave this process.
func projectBindings(room string) (map[string]string, string, error) {
	path := os.Getenv("ALMA_SWARM_FILE")
	if path == "" {
		return nil, "", nil
	}
	if !filepath.IsAbs(path) {
		return nil, "", errProjectOwned
	}
	raw, err := os.ReadFile(path)
	var profiles []struct {
		Panel, User, Project, RoomID string
		GoalTasks                    map[string]string
	}
	if err != nil || json.Unmarshal(raw, &profiles) != nil {
		return nil, "", errProjectOwned
	}
	ids := map[string]string{}
	for _, p := range profiles {
		if p.RoomID != room {
			continue
		}
		for node, id := range p.GoalTasks {
			if id == "" || node == "" || ids[id] != "" || p.Panel == "" || p.User == "" || p.Project == "" {
				return nil, "", errProjectOwned
			}
			ids[id] = projectDigest("project-task-v1", p.Panel, p.User, p.Project, node, room, id)
		}
	}
	return ids, projectDigest(path, string(raw)), nil
}

func projectOwned(t *BotGoalTask) bool {
	if t.ProjectBinding != "" {
		return true
	}
	ids, _, err := projectBindings(t.RoomThreadID)
	return err != nil || ids[t.ID] != ""
}

// Reserve the whole mapped DAG before the first private task is started.
// Both owners compete for the same todo row. Never adopt an old private run.
func (g *GoalBoard) reserveProjectTasks(ctx context.Context, goal *BotGoal) error {
	ids, _, err := projectBindings(goal.RoomThreadID)
	if err != nil || len(ids) == 0 {
		return err
	}
	var pending []*BotGoalTask
	for j := range goal.Tasks {
		t := &goal.Tasks[j]
		binding := ids[t.ID]
		if binding == "" {
			continue
		}
		if t.ProjectBinding == binding {
			continue
		}
		if t.ProjectBinding != "" || t.Status != "todo" || t.RunID != nil || t.RunThreadID != nil || t.HerdrPaneID != nil {
			return errProjectOwned
		}
		pending = append(pending, t)
	}
	if len(pending) == 0 {
		return nil
	}
	db, err := g.registry.db(ctx)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range pending {
		res, err := tx.ExecContext(ctx, `UPDATE bot_goal_tasks SET project_binding=? WHERE id=? AND goal_id=? AND status='todo' AND project_binding IS NULL AND run_id IS NULL AND run_thread_id IS NULL AND herdr_pane_id IS NULL`, ids[t.ID], t.ID, goal.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errProjectOwned
		}
		t.ProjectBinding = ids[t.ID]
	}
	return tx.Commit()
}

// A plain localhost PUT, a tool request or a relay notification cannot assert
// completion. The desktop writes a short-lived receipt in the private policy
// directory after verifying get_task_execution. Never accept a caller's path.
var receiptID = regexp.MustCompile(`^[0-9a-f]{64}$`)

type projectCompletion struct {
	Receipt, Goal, Owner, Version string
}

func (o *Orchestrator) completeProjectTask(ctx context.Context, room, id string, q projectCompletion) error {
	if !receiptID.MatchString(q.Receipt) || q.Version == "" || os.Getenv("ALMA_DISABLE_SWARM") == "1" {
		return errProjectOwned
	}
	bindings, policy, err := projectBindings(room)
	binding := bindings[id]
	if err != nil || binding == "" {
		return errProjectOwned
	}
	path := filepath.Join(os.Getenv("ALMA_SWARM_FILE")+".usage", q.Receipt+".done")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != 64 || time.Since(info.ModTime()) > time.Minute {
		return errProjectOwned
	}
	proof, err := os.ReadFile(path)
	if err != nil || string(proof) != projectDigest("project-done-v1", q.Receipt, policy, binding, q.Goal, q.Owner, q.Version) {
		return errProjectOwned
	}
	db, err := o.Registry.db(ctx)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := nowISO()
	res, err := tx.ExecContext(ctx, `UPDATE bot_goal_tasks SET status='done', updated_at=?
		WHERE id=? AND goal_id=? AND owner_bot_id=? AND project_binding=? AND status='todo'
		AND EXISTS (SELECT 1 FROM bot_rooms r JOIN bot_goals g ON g.id=r.active_goal_id AND g.room_thread_id=r.thread_id
			JOIN bot_room_members m ON m.room_thread_id=r.thread_id JOIN bots b ON b.id=m.bot_id
			WHERE r.thread_id=? AND g.id=? AND g.status='executing' AND r.paused=0 AND b.enabled=1 AND b.id=? AND m.role!='reviewer')
		AND NOT EXISTS (SELECT 1 FROM json_each(bot_goal_tasks.depends_on) d LEFT JOIN bot_goal_tasks prev ON prev.id=d.value AND prev.goal_id=bot_goal_tasks.goal_id WHERE prev.status IS NOT 'done')`, now, id, q.Goal, q.Owner, binding, room, q.Goal, q.Owner)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		var done int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM bot_goal_tasks WHERE id=? AND goal_id=? AND project_binding=? AND status='done' AND owner_bot_id=?`, id, q.Goal, binding, q.Owner).Scan(&done); err != nil {
			return errProjectOwned
		}
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE bot_goals SET updated_at=?,status=CASE WHEN NOT EXISTS (SELECT 1 FROM bot_goal_tasks WHERE goal_id=? AND status!='done') THEN 'review' ELSE status END WHERE id=?`, now, q.Goal, q.Goal); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	o.Goals.emit(room)
	o.DispatchReadyGoalTasks(ctx, room)
	return nil
}

// CompleteProjectTask exposes the authoritative Room goal-task completion check
// (receipt proof file, binding digest, paused/member/role/dependency guards) for
// server-go's verified P12 completion advancer.
func (o *Orchestrator) CompleteProjectTask(ctx context.Context, room, id, receipt, goal, owner, version string) error {
	return o.completeProjectTask(ctx, room, id, projectCompletion{
		Receipt: receipt,
		Goal:    goal,
		Owner:   owner,
		Version: version,
	})
}

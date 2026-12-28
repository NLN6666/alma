package bots

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoomProjectDependencyDelete(t *testing.T) {
	f := newGroupFixture(t)
	t.Setenv("ALMA_SWARM_FILE", "")
	room := f.room.ThreadID
	board := f.orch.Goals
	if _, err := board.UpsertGoal(f.ctx, room, UpsertGoalInput{Title: "Dependency protection"}); err != nil {
		t.Fatal(err)
	}
	add := func(title string, deps ...string) string {
		task, err := board.AddTask(f.ctx, room, AddGoalTaskInput{Title: title, OwnerBotID: f.dev.ID, DependsOn: deps})
		if err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	a := add("Private prerequisite")
	b := add("Project successor", a)
	c := add("Private sibling", a)
	path := filepath.Join(t.TempDir(), "policy.json")
	raw, _ := json.Marshal([]any{map[string]any{"Panel": "https://panel.invalid/", "User": "alice", "Project": "project", "RoomID": room, "GoalTasks": map[string]string{"node": b}}})
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ALMA_SWARM_FILE", path)
	call := roomRouteCaller(t, f.orch)
	base := "/api/rooms/" + room + "/goal"
	for _, started := range []bool{false, true} {
		if started {
			if res := call("POST", base+"/start", nil, nil); res.Code != 200 {
				t.Fatal(res.Body.String())
			}
			t.Setenv("ALMA_SWARM_FILE", "")
		}
		if res := call("DELETE", base+"/tasks/"+a, nil, nil); res.Code != 409 {
			t.Fatalf("started=%t: DELETE returned %d", started, res.Code)
		}
		if prev, err := board.GetTaskByID(f.ctx, a); err != nil || prev == nil || prev.Status == "done" {
			t.Fatal("private prerequisite lost", err)
		}
		for _, id := range []string{b, c} {
			next, err := board.GetTaskByID(f.ctx, id)
			if err != nil || next == nil || next.Status != "todo" || len(next.DependsOn) != 1 || next.DependsOn[0] != a {
				t.Fatalf("pruned successor: %+v %v", next, err)
			}
		}
	}
}

func TestRoomProjectDispatch(t *testing.T) {
	for _, mappedSuccessor := range []bool{true, false} {
		t.Run(fmt.Sprintf("projectSuccessor=%t", mappedSuccessor), func(t *testing.T) {
			f := newGroupFixture(t)
			t.Setenv("ALMA_SWARM_FILE", "")
			t.Setenv("ALMA_DISABLE_SWARM", "")
			call := roomRouteCaller(t, f.orch)
			room := f.room.ThreadID
			base := "/api/rooms/" + room + "/goal"
			request := func(method, path string, body any, want int) {
				t.Helper()
				r := call(method, base+path, body, nil)
				if r.Code != want {
					t.Fatalf("%s %s: %d %s", method, path, r.Code, r.Body.String())
				}
			}
			request("PUT", "", map[string]any{"title": "Project review"}, 200)
			add := func(title, owner string, deps []string) BotGoalTask {
				t.Helper()
				r := call("POST", base+"/tasks", map[string]any{"title": title, "ownerBotId": owner, "dependsOn": deps}, nil)
				var task BotGoalTask
				if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &task) != nil || task.ID == "" {
					t.Fatal(r.Body.String())
				}
				return task
			}
			a := add("First", f.des.ID, nil)
			b := add("Second", f.dev.ID, []string{a.ID})
			mapping := map[string]string{"nodeA": a.ID}
			if mappedSuccessor {
				mapping["nodeB"] = b.ID
			}
			raw, _ := json.Marshal([]any{map[string]any{"Panel": "https://panel.invalid/", "Project": "project", "User": "alice", "RoomID": room, "GoalTasks": mapping, "Enabled": true}})
			path := filepath.Join(t.TempDir(), "policy.json")
			t.Setenv("ALMA_SWARM_FILE", path)
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path+".usage", 0700); err != nil {
				t.Fatal(err)
			}
			request("POST", "/start", nil, 200)
			request("POST", "/start", nil, 200)
			get := func(id string) *BotGoalTask {
				t.Helper()
				task, err := f.orch.Goals.GetTaskByID(f.ctx, id)
				if err != nil || task == nil {
					t.Fatal(err)
				}
				return task
			}
			assertRuns := func(want int) {
				t.Helper()
				f.host.mu.Lock()
				defer f.host.mu.Unlock()
				if len(f.host.dispatched) != want || want > 0 && f.host.dispatched[0].GoalTaskID != b.ID {
					t.Fatalf("unexpected private dispatch: %+v", f.host.dispatched)
				}
			}
			assertRuns(0)
			if get(a.ID).ProjectBinding == "" || get(a.ID).Status != "todo" {
				t.Fatal("missing reservation")
			}
			request("PUT", "/tasks/"+a.ID, map[string]any{"status": "done"}, 409)
			request("DELETE", "/tasks/"+a.ID, nil, 409)
			f.orch.OnBackgroundRunFinished(f.ctx, room, a.ID, "old", "old", "done", "late", "")
			if get(a.ID).Status != "todo" || get(b.ID).Status != "todo" {
				t.Fatal("late private result accepted")
			}
			t.Setenv("ALMA_SWARM_FILE", "")
			f.orch.DispatchReadyGoalTasks(f.ctx, room)
			assertRuns(0)
			t.Setenv("ALMA_SWARM_FILE", path)
			finish := func(task BotGoalTask, valid bool, want int) {
				t.Helper()
				id := strings.Repeat("a", 64)
				q := projectCompletion{Receipt: id, Goal: task.GoalID, Owner: task.OwnerBotID, Version: "13"}
				if valid {
					proof := projectDigest("project-done-v1", id, projectDigest(path, string(raw)), get(task.ID).ProjectBinding, q.Goal, q.Owner, q.Version)
					if err := os.WriteFile(filepath.Join(path+".usage", id+".done"), []byte(proof), 0600); err != nil {
						t.Fatal(err)
					}
				}
				request("POST", "/tasks/"+task.ID+"/project-completion", q, want)
			}
			finish(a, false, 409)
			if mappedSuccessor {
				finish(b, true, 409)
			}
			assertRuns(0)
			finish(a, true, 200)
			finish(a, true, 200)
			if get(a.ID).Status != "done" {
				t.Fatal("approval not projected")
			}
			if mappedSuccessor {
				assertRuns(0)
				if get(b.ID).ProjectBinding == "" || get(b.ID).Status != "todo" {
					t.Fatal("successor lost ADE ownership")
				}
				finish(b, true, 200)
				assertRuns(0)
				goal, err := f.orch.Goals.GetActiveGoal(f.ctx, room)
				if err != nil || goal.Status != "review" {
					t.Fatal(goal, err)
				}
			} else {
				assertRuns(1)
				if get(b.ID).Status != "running" {
					t.Fatal("successor not dispatched")
				}
			}
		})
	}
}

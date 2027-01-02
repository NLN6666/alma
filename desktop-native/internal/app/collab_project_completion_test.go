//go:build !js

package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func TestCollabProjectApprovalProjection(t *testing.T) {
	i, p, _ := swarmFixture(t)
	var phase atomic.Value
	phase.Store("InReview")
	var version atomic.Int32
	version.Store(10)
	panel := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Params struct{ Name string } }
		json.NewDecoder(r.Body).Decode(&req)
		var data any
		switch req.Params.Name {
		case "whoami":
			data = map[string]any{"userId": i.User, "token": map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{i.Project}}}
		case "get_delivery_policy":
			data = map[string]any{"schemaVersion": 1, "projectId": i.Project, "taskId": i.Task, "taskVersion": 10, "executionEnabled": true, "policy": map[string]any{"mode": "Agent", "executorMemberId": i.User}}
		case "get_task_execution":
			data = map[string]any{"schemaVersion": 1, "projectId": i.Project, "taskId": i.Task, "taskVersion": version.Load(), "currentExecutionCycle": 1, "taskState": phase.Load()}
		default:
			t.Errorf("unexpected ADE operation: %s", req.Params.Name)
		}
		b, _ := json.Marshal(data)
		json.NewEncoder(w).Encode(map[string]any{"id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(b)}}}})
	}))
	defer panel.Close()
	p.Panel = panel.URL + "/"
	p.RoomID = "room"
	p.BotRoles = map[string]string{"b1": "Builder"}
	p.GoalTasks = map[string]string{i.Task: "first", "second-node": "second"}
	d := swarmSave(t, p)
	var first atomic.Value
	first.Store("running")
	var posts atomic.Int32
	room := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/bots":
			fmt.Fprint(w, `{"bots":[{"id":"b1","enabled":true,"slug":"builder"}]}`)
		case "/api/rooms/room":
			fmt.Fprintf(w, `{"threadId":"room","members":[{"botId":"b1","enabled":true,"role":"member"}],"goal":{"id":"goal","roomThreadId":"room","status":"executing","tasks":[{"id":"first","goalId":"goal","ownerBotId":"b1","projectBinding":%q,"status":%q},{"id":"second","goalId":"goal","ownerBotId":"b1","projectBinding":%q,"status":"todo","dependsOn":["first"]}]}}`, roomBinding(p, i.Task), first.Load(), roomBinding(p, "second-node"))
		case "/api/rooms/room/goal/tasks/first/project-completion":
			var q struct{ Receipt, Goal, Owner, Version string }
			json.NewDecoder(r.Body).Decode(&q)
			proof, err := os.ReadFile(filepath.Join(os.Getenv("ALMA_SWARM_FILE")+".usage", q.Receipt+".done"))
			if err != nil || r.Method != "POST" || q.Version != "10" || string(proof) != linkDigest("project-done-v1", q.Receipt, d, roomBinding(p, i.Task), "goal", "b1", "10") {
				t.Error("wrong completion proof")
				w.WriteHeader(409)
				return
			}
			posts.Add(1)
			first.Store("done")
			w.WriteHeader(502)
		default:
			t.Errorf("unexpected Room request %s", r.URL.Path)
		}
	}))
	defer room.Close()
	ctx := t.Context()
	client := api.NewClient(room.URL)
	if _, err := resolveProjectExecutor(ctx, client, p.Panel, i); err == nil {
		t.Fatal("adopted running private task")
	}
	first.Store("todo")
	second := i
	second.Task = "second-node"
	if _, err := resolveProjectExecutor(ctx, client, p.Panel, second); err == nil {
		t.Fatal("unlocked before approval")
	}
	executor, err := resolveProjectExecutor(ctx, client, p.Panel, i)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	grantPath := filepath.Join(dir, "grant.json")
	g := defaultAvatarGrant(p.Panel, i, "device")
	g.Executor = &executor
	g.Status = "Active"
	g.PilotMode = "Autonomous"
	g.Task = i.Task
	if err := saveAvatarGrant(grantPath, g); err != nil {
		t.Fatal(err)
	}
	r := avatarRunner{botClient: client, StoreDir: dir, DeviceID: g.DeviceID, HTTPClient: panel.Client(), MCPFile: writeTestMCPFile(t, dir, p.Panel, i.User, i.Project, "cpat_fixture")}
	step := func() (avatarRunSummary, error) { return r.ReconcileAndStep(ctx, p.Panel, i, grantPath) }
	if s, err := step(); err != nil || s.State != "WaitingReview" || posts.Load() != 0 {
		t.Fatal(s.State, err, posts.Load())
	}
	phase.Store("Done")
	version.Store(11)
	if s, err := step(); err == nil || s.State == "Completed" || posts.Load() != 0 {
		t.Fatal("stale policy", s.State, err)
	}
	version.Store(10)
	if s, err := step(); err == nil || s.State == "Completed" || posts.Load() != 1 {
		t.Fatal("lost response claimed success", s.State, err, posts.Load())
	}
	if s, err := step(); err != nil || s.State != "Completed" || posts.Load() != 1 {
		t.Fatal("retry did not reconcile", s.State, err, posts.Load())
	}
	if _, err := resolveProjectExecutor(ctx, client, p.Panel, second); err != nil {
		t.Fatal("successor still blocked", err)
	}
}

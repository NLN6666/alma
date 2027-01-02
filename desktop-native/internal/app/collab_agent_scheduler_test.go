package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPanelWorkspaceNodePages(t *testing.T) {
	var nodes []string
	for i := 1; i <= 33; i++ {
		nodes = append(nodes, fmt.Sprintf(`{"id":"aaaaaaaa-aaaa-4aaa-8aaa-%012d","title":"node-%02d","version":9007199254740993}`, i, i))
	}
	raw := json.RawMessage(`{"projectId":"P","graphRevision":42,"nodes":[` + strings.Join(nodes, ",") + `]}`)
	code, first := workspaceNodePage(raw, "P", "", workspaceNodeFilter{})
	if code != 200 || strings.Contains(fmt.Sprint(first), "node-33") {
		t.Fatal(code, first)
	}
	cursor := first.(map[string]any)["nextCursor"].(string)
	code, last := workspaceNodePage(raw, "P", cursor, workspaceNodeFilter{})
	body, _ := json.Marshal(last)
	if code != 200 || !strings.Contains(string(body), "node-33") || strings.Contains(string(body), "node-32") || !strings.Contains(string(body), `"version":"9007199254740993"`) {
		t.Fatal(code, string(body))
	}
	for _, bad := range []string{"00", "1", "41:32", "42:0", "42:-1", "42:33"} {
		if code, _ := workspaceNodePage(raw, "P", bad, workspaceNodeFilter{}); code != 409 {
			t.Fatal("accepted stale or invalid cursor", bad)
		}
	}
	for _, bad := range []string{`{"projectId":"Q","nodes":[]}`, `{"projectId":"P","isPublic":false,"nodes":[]}`, `{"projectId":"P","nodes":[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-123456789012","isPrivate":true}]}`} {
		if code, _ := workspaceNodePage([]byte(bad), "P", "", workspaceNodeFilter{}); code != 403 {
			t.Fatal("disclosed unauthorized graph", bad)
		}
	}
}

func TestPanelWorkspaceFilteredNodePages(t *testing.T) {
	var nodes []string
	for i := 1; i <= 70; i++ {
		actor := "signed-in"
		if i%2 != 0 {
			actor = "other-member"
		}
		nodes = append(nodes, fmt.Sprintf(`{"id":"aaaaaaaa-aaaa-4aaa-8aaa-%012d","title":"QA task %02d","assigneeIds":[%q]}`, i, i, actor))
	}
	raw := fmt.Sprintf(`{"projectId":"P","graphRevision":42,"seq":7,"nodes":[%s]}`, strings.Join(nodes, ","))
	filter := workspaceNodeFilter{query: "qA", assignee: "signed-in"}
	code, first := workspaceNodePage([]byte(raw), "P", "", filter)
	if code != 200 || !strings.Contains(fmt.Sprint(first), "QA task 64") || strings.Contains(fmt.Sprint(first), "QA task 65") ||
		strings.Contains(fmt.Sprint(first), "QA task 01") || strings.Contains(fmt.Sprint(first), "signed-in") {
		t.Fatal(code, first)
	}
	cursor, _ := first.(map[string]any)["nextCursor"].(string)
	code, next := workspaceNodePage([]byte(raw), "P", cursor, filter)
	if cursor == "" || code != 200 || !strings.Contains(fmt.Sprint(next), "QA task 66") || !strings.Contains(fmt.Sprint(next), "QA task 70") || strings.Contains(fmt.Sprint(next), "QA task 64") {
		t.Fatal(code, next)
	}
	for _, f := range []workspaceNodeFilter{{query: "other", assignee: filter.assignee}, {query: filter.query, assignee: "other-member"}, {}} {
		if code, _ := workspaceNodePage([]byte(raw), "P", cursor, f); code != 409 {
			t.Fatal("accepted cursor with different filters", f, code)
		}
	}
	if code, _ := workspaceNodePage([]byte(strings.Replace(raw, `"seq":7`, `"seq":8`, 1)), "P", cursor, filter); code != 409 {
		t.Fatal("accepted cursor after the assignment snapshot changed", code)
	}
	if code, _ := workspaceNodePage([]byte(strings.Replace(raw, `,"assigneeIds":["signed-in"]`, "", 1)), "P", "", filter); code != 403 {
		t.Fatal("inferred assignments without authoritative data", code)
	}
}

func TestPanelWorkspaceProjection(t *testing.T) {
	for _, row := range []map[string]any{{"nodeId": "other"}, {"task": map[string]string{"id": "other"}}} {
		if _, ok := workspaceProjection(row, "A", "requested"); ok {
			t.Errorf("C34 mismatched task accepted %v", row)
		}
	}
	v, ok := workspaceProjection(map[string]any{"projectId": "A", "version": int64(9007199254740993), "password": "hidden", "viaAgent": true}, "A", "")
	if !ok {
		t.Fatal("projection rejected")
	}
	m := v.(map[string]any)
	if m["password"] != nil || m["version"] != "9007199254740993" || m["viaAgent"] != true {
		t.Fatal(m)
	}
	for _, row := range []map[string]any{{"projectId": "B"}, {"isPrivate": true}, {"body": map[string]any{"token": "hidden"}}} {
		if _, ok := workspaceProjection(row, "A", ""); ok {
			t.Fatal("wrong scope or type")
		}
	}
}

func TestPanelSchedule(t *testing.T) {
	var s panelScheduler
	g := &panelGrant{panel: "local", thread: "A"}
	other := &panelGrant{panel: g.panel, thread: "B"}
	hold := func(j *panelJob) func() {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		done := s.acquire(ctx, j)
		if done == nil {
			t.Fatal("unexpected contention")
		}
		return done
	}
	blocked := func(j *panelJob) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()
		if release := s.acquire(ctx, j); release != nil {
			release()
			t.Fatal("overlap")
		}
	}
	var reads []func()
	for _, grant := range []*panelGrant{g, other} {
		for range 4 {
			reads = append(reads, hold(&panelJob{grant: grant, project: "P"}))
		}
		blocked(&panelJob{grant: grant, project: "P"})
	}
	blocked(&panelJob{grant: &panelGrant{panel: g.panel}, project: "P"})
	for _, release := range reads {
		release()
	}
	first := hold(&panelJob{grant: g, project: "P", task: "A", write: true})
	blocked(&panelJob{grant: other, project: "P", task: "A", write: true})
	blocked(&panelJob{grant: other, project: "P", task: "B", write: true})
	second := hold(&panelJob{grant: other, project: "Q", task: "B", write: true})
	blocked(&panelJob{grant: g, project: "P", exclusive: true, write: true})
	first()
	second()
	policy := hold(&panelJob{grant: g, project: "P", exclusive: true, write: true})
	blocked(&panelJob{grant: other, project: "P", task: "A"})
	policy()
	if len(s.running) != 0 || len(s.queue) != 0 || s.version(g.panel, "P") == 0 {
		t.Fatal("scheduler leak or missing invalidation")
	}
	t.Log("C32 grant=4 instance=8 deadlines enforced C33 shared project serialized independent projects overlapped")
}

func TestPanelFlight(t *testing.T) {
	var turn panelTurn
	for _, last := range []bool{false, true} {
		done := make(chan int, 2)
		started := make(chan struct{})
		stopped := make(chan struct{})
		finish := make(chan struct{})
		run := func(ctx context.Context) {
			code, _ := turn.join(ctx, "same", func(work context.Context) (int, any) {
				close(started)
				defer close(stopped)
				select {
				case <-work.Done():
					return 408, nil
				case <-finish:
					return 200, true
				}
			})
			done <- code
		}
		one, cancel := context.WithCancel(t.Context())
		go run(one)
		<-started
		if !last {
			go run(t.Context())
			deadline := time.Now().Add(time.Second)
			for {
				turn.mu.Lock()
				n := turn.flights["same"].waiting
				turn.mu.Unlock()
				if n == 2 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("did not join")
				}
				time.Sleep(time.Millisecond)
			}
		}
		cancel()
		if <-done != 408 {
			t.Fatal("canceled result delivered")
		}
		if !last {
			close(finish)
			if <-done != 200 {
				t.Fatal("remaining reader lost")
			}
		}
		select {
		case <-stopped:
		case <-time.After(time.Second):
			t.Fatal("orphan request")
		}
	}
	t.Log("C32 canceled one waiter and last waiter")
}

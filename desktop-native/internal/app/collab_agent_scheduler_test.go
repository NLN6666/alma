package app

import (
	"context"
	"testing"
	"time"
)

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

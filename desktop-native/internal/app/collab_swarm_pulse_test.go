package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestCollabSwarmSlowTurns(t *testing.T) {
	i, p, x := swarmFixture(t)
	p.Daily, p.ProjectDaily, p.MemberDaily = 512, 512, 512
	p.Mode = "ask"
	lease := qwPaUUID()
	away := func() bool { return false }
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pulseCtx, stop := context.WithCancel(ctx)
	pulse := &swarmPulse{pulseCtx, stop}
	defer stop()
	var hits, beats, receipts atomic.Int32
	var replaced atomic.Bool
	renewed := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 3 {
			replaced.Store(true)
			select {
			case <-pulseCtx.Done():
			case <-ctx.Done():
			}
			return
		}
		// Each response waits for more than a whole lease in server ticks.
		for range 5 {
			select {
			case <-renewed:
			case <-ctx.Done():
				return
			}
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"advice"}}]}`))
	}))
	defer server.Close()
	p.Endpoint = server.URL
	d := swarmSave(t, p)
	start := time.Now()
	snapshot := func() swarmSnapshot {
		now := start.Add(time.Duration(beats.Load()) * 100 * time.Millisecond)
		return swarmSnapshot{Now: now, Lease: lease, User: i.User, Cards: []swarmCard{{User: i.User, Until: now.Add(300 * time.Millisecond)}}}
	}
	renew := func(_ context.Context, q swarmRequest) (swarmSnapshot, error) {
		if q.Op != "beat" || q.Lease != lease || replaced.Load() {
			return swarmSnapshot{}, errSwarm
		}
		beats.Add(1)
		return snapshot(), nil
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		pulse.run(snapshot(), 10*time.Millisecond, renew, away, func(_ swarmSnapshot, err error) {
			if err == nil {
				select {
				case renewed <- struct{}{}:
				default:
				}
			}
		})
	}()
	for turn := 1; turn <= 3; turn++ {
		x.ID = qwPaUUID()
		x.Root = x.ID
		call := func(_ context.Context, q swarmRequest) (swarmSnapshot, error) {
			v := snapshot()
			row := x
			row.Status = "running"
			row.Revision++
			v.Items = []swarmItem{row}
			if q.Op == "publish" {
				receipts.Add(1)
			}
			return v, nil
		}
		_, err := (swarmApproval{item: x, digest: d, lease: lease}).run(pulse.ctx, p.Panel, i, call, away)
		if (err == nil) != (turn < 3) {
			t.Fatalf("turn %d: %v", turn, err)
		}
	}
	<-finished
	if ctx.Err() != nil || receipts.Load() != 2 || hits.Load() != 3 || beats.Load() < 10 || pulse.ctx.Err() == nil {
		t.Fatal("missing renewal or stale publication", receipts.Load(), hits.Load(), beats.Load())
	}
}

package app

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"time"
)

type panelJob struct {
	grant                *panelGrant
	project, task        string
	write, exclusive, ui bool
}

func (j *panelJob) conflicts(k *panelJob) bool {
	if j.ui && k.ui {
		return true
	}
	if j.grant.panel != k.grant.panel {
		return false
	}
	if j.project != "" && k.project != "" && j.project != k.project {
		return false
	}
	// Task transitions can change shared project state. Different task IDs
	// alone are not proof of independent effects.
	return j.exclusive || k.exclusive || j.write || k.write
}

type panelScheduler struct {
	mu       sync.Mutex
	running  map[*panelJob]bool
	queue    []*panelJob
	changed  chan struct{}
	versions map[[2]string]uint64
}

var panelJobs panelScheduler

func (s *panelScheduler) signal() {
	if s.changed != nil {
		close(s.changed)
	}
	s.changed = make(chan struct{})
}
func (s *panelScheduler) version(panel, project string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.versions[[2]string{panel, project}] + s.versions[[2]string{panel, ""}]
}
func (s *panelScheduler) invalidate(panel, project string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.versions == nil {
		s.versions = make(map[[2]string]uint64)
	}
	s.versions[[2]string{panel, project}]++
}
func (s *panelScheduler) available(j *panelJob) bool {
	instance, grant := 0, 0
	for k := range s.running {
		if j.conflicts(k) {
			return false
		}
		if j.grant.panel == k.grant.panel {
			instance++
		}
		if j.grant == k.grant {
			grant++
		}
	}
	if instance >= 8 || grant >= 4 {
		return false
	}
	for _, k := range s.queue {
		if j == k {
			break
		}
		if j.conflicts(k) {
			return false
		}
	}
	return true
}
func (s *panelScheduler) acquire(ctx context.Context, j *panelJob) func() {
	s.mu.Lock()
	if s.running == nil {
		s.running = make(map[*panelJob]bool)
		s.signal()
	}
	s.queue = append(s.queue, j)
	for ctx.Err() == nil && !s.available(j) {
		change := s.changed
		s.mu.Unlock()
		select {
		case <-change:
		case <-ctx.Done():
		}
		s.mu.Lock()
	}
	for i, k := range s.queue {
		if j == k {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			break
		}
	}
	if ctx.Err() != nil {
		s.signal()
		s.mu.Unlock()
		return nil
	}
	s.running[j] = true
	s.mu.Unlock()
	if j.write {
		s.invalidate(j.grant.panel, j.project)
	}
	return func() {
		if j.write {
			s.invalidate(j.grant.panel, j.project)
		}
		s.mu.Lock()
		delete(s.running, j)
		s.signal()
		s.mu.Unlock()
	}
}

type panelFlight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiting int
	code    int
	data    any
}

func (t *panelTurn) join(ctx context.Context, key string, load func(context.Context) (int, any)) (int, any) {
	t.mu.Lock()
	if t.flights == nil {
		t.flights = map[string]*panelFlight{}
	}
	f := t.flights[key]
	if f == nil {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		f = &panelFlight{done: make(chan struct{}), cancel: cancel}
		t.flights[key] = f
		go func() {
			defer cancel()
			code, data := load(work)
			t.mu.Lock()
			if t.flights[key] == f {
				delete(t.flights, key)
			}
			f.code, f.data = code, data
			close(f.done)
			t.mu.Unlock()
		}()
	}
	f.waiting++
	t.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-f.done:
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	f.waiting--
	if f.waiting == 0 {
		f.cancel()
		if t.flights[key] == f {
			delete(t.flights, key)
		}
	}
	if ctx.Err() != nil {
		return 408, nil
	}
	return f.code, f.data
}

func (a *App) scheduledPanel(ctx context.Context, g *panelGrant, t *panelTurn, r nativeRequest) (int, any) {
	j := &panelJob{grant: g, project: g.binding.Project, task: g.edge.Task, write: !panelReadTool(r.Tool), ui: r.Tool == "CollabOpen"}
	if g.edge.Task == "" {
		j.project = r.str("project")
		j.task = r.str("task")
		j.exclusive = j.write
	}
	reuse := os.Getenv("ALMA_COLLAB_REUSE") == "1"
	if os.Getenv("ALMA_COLLAB_PARALLEL") != "1" {
		j.exclusive = true
	}
	refresh := string(r.Args["refresh"]) == "true"
	// Refresh bypasses older reads and the turn summary. It is not a project
	// change: sibling reads already in flight can still return their results.
	if refresh {
		t.refreshEpoch.Add(1)
	}
	gen := panelJobs.version(g.panel, j.project)
	load := func(c context.Context) (int, any) {
		release := panelJobs.acquire(c, j)
		if release == nil {
			return 408, nil
		}
		defer release()
		active := false
		if !a.brIabPeek(func() { active = a.panelGrantFor(g.thread) == g }) || !active || !g.live(t) || c.Err() != nil {
			return 409, nil
		}
		description := r.Tool == "CollabRead" && r.fields("field", "refresh") && r.str("field") == "description" && t.summary["descriptionTruncated"] == false
		if reuse && !refresh && t.refreshEpoch.Load() == 0 && (r.Tool == "CollabContext" && r.fields("refresh") || description) && t.summary != nil && t.generation == panelJobs.version(g.panel, j.project) {
			id, _, err := g.resolveBinding(c, g.edge.Task)
			if err != nil {
				return 403, nil
			}
			scope, err := learningPost(c, g.panel, id, learningRequest{Op: "scope"})
			if err != nil || scope.Policy.LocalOnly && !g.client.CollabLocalModelsOnly(c) {
				return 403, nil
			}
			if id.Version == t.summary["version"] {
				if description {
					return 200, map[string]any{"projectId": id.Project, "taskId": id.Task, "version": id.Version, "description": t.summary["description"]}
				}
				// Only fields governed by task.version are reusable. Attachment,
				// comment and delivery revisions are independent on legacy panels.
				summary := make(map[string]any)
				for _, k := range []string{"taskId", "version", "title", "state", "dueAt", "deliverable", "description", "descriptionTruncated"} {
					summary[k] = t.summary[k]
				}
				return 200, summary
			}
		}
		return a.nativeBusiness(c, g, t, r)
	}
	if j.write {
		return load(ctx)
	}
	var code int
	var result any
	if reuse && !refresh {
		key, _ := json.Marshal([]any{gen, t.refreshEpoch.Load(), r.Tool, r.Args})
		code, result = t.join(ctx, string(key), load)
	} else {
		code, result = load(ctx)
	}
	if gen != panelJobs.version(g.panel, j.project) {
		return 409, nil
	}
	return code, result
}

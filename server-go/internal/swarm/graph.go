package swarm

// graph.go persists structured task/experiment graphs per swarm in
// <swarmDir>/graph.json and delegates Mermaid/context rendering to
// internal/taskgraph so Go and Node produce byte-for-byte identical views.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/taskgraph"
)

// SwarmGraph is graph.json inside a swarm's directory.
type SwarmGraph struct {
	Revision int              `json:"revision"`
	Nodes    []taskgraph.Node `json:"nodes"`
	Edges    []taskgraph.Edge `json:"edges"`
}

func (s *Service) loadGraph(id string) {
	b, err := os.ReadFile(filepath.Join(s.dirOf(id), "graph.json"))
	if err != nil {
		return
	}
	var g SwarmGraph
	if err := json.Unmarshal(b, &g); err != nil {
		return
	}
	if g.Nodes == nil {
		g.Nodes = []taskgraph.Node{}
	}
	if g.Edges == nil {
		g.Edges = []taskgraph.Edge{}
	}
	s.graphs[id] = &g
}

func (s *Service) writeGraph(st *State, g *SwarmGraph) {
	s.graphs[st.ID] = g
	dir := s.dirOf(st.ID)
	_ = os.MkdirAll(dir, 0o755)
	b, err := json.MarshalIndent(g, "", "  ")
	if err == nil {
		tmp := filepath.Join(dir, fmt.Sprintf("graph.json.%d.tmp", os.Getpid()))
		if os.WriteFile(tmp, b, 0o644) == nil {
			_ = os.Rename(tmp, filepath.Join(dir, "graph.json"))
		}
	}
	if s.o.OnGraphSync != nil {
		s.o.OnGraphSync(st, g.Revision, append([]taskgraph.Node(nil), g.Nodes...), append([]taskgraph.Edge(nil), g.Edges...))
	}
	s.save(st)
}

func (s *Service) graphContextFor(id string, sinceRev int) string {
	g := s.graphs[id]
	if g == nil || len(g.Nodes) == 0 {
		return ""
	}
	sid := id
	return taskgraph.FormatContext(taskgraph.Snapshot{
		GraphID:  id,
		SwarmID:  &sid,
		Revision: g.Revision,
		Nodes:    g.Nodes,
		Edges:    g.Edges,
	}, sinceRev, "alma swarm")
}

func parseSwarmEvidence(raw any) []taskgraph.EvidenceRef {
	arr, ok := raw.([]any)
	if !ok {
		return []taskgraph.EvidenceRef{}
	}
	out := make([]taskgraph.EvidenceRef, 0, len(arr))
	for i, item := range arr {
		switch v := item.(type) {
		case string:
			ref := strings.TrimSpace(v)
			if ref == "" {
				continue
			}
			kind := "report"
			if strings.HasPrefix(ref, "#") {
				kind = "post"
			}
			out = append(out, taskgraph.EvidenceRef{ID: fmt.Sprintf("ev-%d", i+1), Kind: kind, Ref: ref})
		case *jsonx.Object:
			if v == nil {
				continue
			}
			ref := strings.TrimSpace(str(v.Val("ref")))
			if ref == "" {
				continue
			}
			id := strings.TrimSpace(str(v.Val("id")))
			if id == "" {
				id = fmt.Sprintf("ev-%d", i+1)
			}
			out = append(out, taskgraph.EvidenceRef{
				ID:   id,
				Kind: strings.TrimSpace(str(v.Val("kind"))),
				Ref:  ref,
				Note: strings.TrimSpace(str(v.Val("note"))),
			})
		}
	}
	return out
}

func (s *Service) findSwarmForQuery(q *jsonx.Object) *State {
	if id, ok := q.Val("id").(string); ok && id != "" {
		return s.swarms[id]
	}
	if pane, ok := q.Val("pane").(string); ok && pane != "" {
		st, _ := s.memberOf(pane)
		return st
	}
	return nil
}

// Graph returns GET /api/herdr/swarm/graph.
func (s *Service) Graph(q *jsonx.Object) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.findSwarmForQuery(q)
	if st == nil {
		return nil, fail(404, "not_found", "no swarm found")
	}
	g := s.graphs[st.ID]
	if g == nil {
		g = &SwarmGraph{Revision: 0, Nodes: []taskgraph.Node{}, Edges: []taskgraph.Edge{}}
	}
	since := 0
	if raw := jsonx.ToNumber(q.Val("sinceRev")); raw > 0 {
		since = int(raw)
	}
	changed := g.Nodes
	if since > 0 {
		changed = []taskgraph.Node{}
		for _, n := range g.Nodes {
			if n.Revision > since {
				changed = append(changed, n)
			}
		}
	}
	sid := st.ID
	snap := taskgraph.Snapshot{
		GraphID:      st.ID,
		SwarmID:      &sid,
		Revision:     g.Revision,
		Nodes:        g.Nodes,
		Edges:        g.Edges,
		ChangedNodes: changed,
	}
	return map[string]any{
		"swarm":        st.ID,
		"revision":     g.Revision,
		"nodes":        g.Nodes,
		"changedNodes": changed,
		"edges":        g.Edges,
		"mermaid":      taskgraph.RenderMermaid(g.Nodes, g.Edges),
		"context":      taskgraph.FormatContext(snap, since, "alma swarm"),
	}, nil
}

// UpsertNode handles POST /api/herdr/swarm/node.
func (s *Service) UpsertNode(b *jsonx.Object) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, by, err := s.actor(b)
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(str(b.Val("id")))
	if id == "" {
		return nil, fail(400, "bad_node", "node id is required")
	}
	typ := strings.TrimSpace(str(b.Val("type")))
	if typ != "" && !taskgraph.ValidNodeTypes[typ] {
		return nil, fail(400, "bad_type", "invalid node type: "+typ)
	}
	status := strings.TrimSpace(str(b.Val("status")))
	if status != "" && !taskgraph.ValidNodeStatuses[status] {
		return nil, fail(400, "bad_status", "invalid node status: "+status)
	}
	prevG := s.graphs[st.ID]
	if prevG == nil {
		prevG = &SwarmGraph{Nodes: []taskgraph.Node{}, Edges: []taskgraph.Edge{}}
	}
	nodes := append([]taskgraph.Node(nil), prevG.Nodes...)
	edges := append([]taskgraph.Edge(nil), prevG.Edges...)
	idx := -1
	for i := range nodes {
		if nodes[i].ID == id {
			idx = i
			break
		}
	}
	var prev *taskgraph.Node
	if idx >= 0 {
		prev = &nodes[idx]
	}
	if ev, present := b.Get("expectedRevision"); present && ev != nil && prev != nil {
		exp := int(jsonx.ToNumber(ev))
		if prev.Revision != exp {
			return nil, fail(409, "revision_conflict", fmt.Sprintf("node %s is at revision %d, expected %d", id, prev.Revision, exp))
		}
	}
	now := isoOf(s.now())
	rev := prevG.Revision + 1
	sid := st.ID
	byCopy := by
	node := taskgraph.Node{
		GraphID:   st.ID,
		ID:        id,
		Scope:     "swarm",
		SwarmID:   &sid,
		AgentID:   &byCopy,
		Type:      "task",
		Title:     id,
		Status:    "pending",
		Evidence:  []taskgraph.EvidenceRef{},
		Revision:  rev,
		UpdatedBy: &byCopy,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if prev != nil {
		node = *prev
		node.Revision = rev
		node.UpdatedBy = &byCopy
		node.UpdatedAt = now
	}
	if a := strings.TrimSpace(str(b.Val("agentId"))); a != "" {
		node.AgentID = &a
	}
	if typ != "" {
		node.Type = typ
	}
	if t := strings.TrimSpace(str(b.Val("title"))); t != "" {
		node.Title = t
	}
	if status != "" {
		node.Status = status
	}
	if v, ok := b.Get("expect"); ok {
		if sv, isStr := v.(string); isStr {
			node.Expect = &sv
		} else if v == nil {
			node.Expect = nil
		}
	}
	if v, ok := b.Get("actual"); ok {
		if sv, isStr := v.(string); isStr {
			node.Actual = &sv
		} else if v == nil {
			node.Actual = nil
		}
	}
	if v, ok := b.Get("summary"); ok {
		if sv, isStr := v.(string); isStr {
			node.Summary = &sv
		} else if v == nil {
			node.Summary = nil
		}
	}
	if v, ok := b.Get("evidence"); ok {
		node.Evidence = parseSwarmEvidence(v)
	}
	if v, ok := b.Get("allowPromotion"); ok {
		node.AllowPromotion = jsonx.Truthy(v)
	}
	if v, ok := b.Get("needsReverify"); ok {
		node.NeedsReverify = jsonx.Truthy(v)
	}
	if idx >= 0 {
		nodes[idx] = node
	} else {
		nodes = append(nodes, node)
	}
	replace := func(rel, key string) {
		v, ok := b.Get(key)
		if !ok {
			return
		}
		arr, ok := v.([]any)
		if !ok {
			return
		}
		filtered := edges[:0]
		for _, e := range edges {
			if !(e.FromNodeID == id && e.Relation == rel) {
				filtered = append(filtered, e)
			}
		}
		edges = append([]taskgraph.Edge(nil), filtered...)
		for _, raw := range arr {
			t := strings.TrimSpace(strOr(raw))
			if t != "" && t != id {
				edges = append(edges, taskgraph.Edge{GraphID: st.ID, FromNodeID: id, ToNodeID: t, Relation: rel, CreatedAt: now})
			}
		}
	}
	replace("depends_on", "dependsOn")
	replace("derived_from", "derivedFrom")
	replace("contradicts", "contradicts")
	replace("supersedes", "supersedes")
	replace("verifies", "verifies")

	reverify := []string{}
	if node.Status == "rejected" || node.Status == "invalidated" {
		seen := map[string]bool{id: true}
		queue := []string{id}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, e := range edges {
				if e.ToNodeID == cur && (e.Relation == "depends_on" || e.Relation == "derived_from") && !seen[e.FromNodeID] {
					seen[e.FromNodeID] = true
					queue = append(queue, e.FromNodeID)
					for i := range nodes {
						if nodes[i].ID == e.FromNodeID && (nodes[i].Status == "done" || nodes[i].Status == "in_progress") {
							nodes[i].NeedsReverify = true
							nodes[i].Revision = rev
							nodes[i].UpdatedAt = now
							reverify = append(reverify, nodes[i].ID)
						}
					}
				}
			}
		}
	}
	nextG := &SwarmGraph{Revision: rev, Nodes: nodes, Edges: edges}
	s.writeGraph(st, nextG)
	return map[string]any{
		"swarm":         st.ID,
		"node":          node,
		"revision":      rev,
		"reverifyNodes": reverify,
		"mermaid":       taskgraph.RenderMermaid(nodes, edges),
	}, nil
}

var postRefRE = regexp.MustCompile(`^#(\d+)$`)

// Evidence returns GET /api/herdr/swarm/evidence.
func (s *Service) Evidence(q *jsonx.Object) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.findSwarmForQuery(q)
	if st == nil {
		return nil, fail(404, "not_found", "no swarm found")
	}
	nodeID := strings.TrimSpace(str(q.Val("node")))
	if nodeID == "" {
		return nil, fail(400, "bad_node", "node is required")
	}
	g := s.graphs[st.ID]
	var node *taskgraph.Node
	if g != nil {
		for i := range g.Nodes {
			if g.Nodes[i].ID == nodeID {
				n := g.Nodes[i]
				node = &n
				break
			}
		}
	}
	if node == nil {
		return nil, fail(404, "node_not_found", fmt.Sprintf("no node %s in swarm %s", nodeID, st.ID))
	}
	posts := s.posts[st.ID]
	resolved := make([]map[string]any, 0, len(node.Evidence))
	for _, ev := range node.Evidence {
		item := map[string]any{"id": ev.ID, "ref": ev.Ref}
		if ev.Kind != "" {
			item["kind"] = ev.Kind
		}
		if ev.Note != "" {
			item["note"] = ev.Note
		}
		if m := postRefRE.FindStringSubmatch(ev.Ref); m != nil {
			seq, _ := strconv.Atoi(m[1])
			for _, p := range posts {
				if p.Seq == seq {
					item["kind"] = "post"
					item["exists"] = true
					item["excerpt"] = PostLine(p, 1500)
					break
				}
			}
		}
		resolved = append(resolved, item)
	}
	return map[string]any{"swarm": st.ID, "node": node, "resolvedEvidence": resolved}, nil
}

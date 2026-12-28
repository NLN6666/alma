package collab

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGraphOpWireJSON(t *testing.T) {
	open := "2026-12-30T09:00"
	cases := []struct {
		name      string
		op        GraphOp
		wantKeys  []string
		wantExact string
	}{
		{
			name:     "node.create",
			op:       GraphOp{Type: "node.create", NodeID: "n1", Title: "T", Description: "D"},
			wantKeys: []string{"type", "nodeId", "title", "description"},
		},
		{
			name:     "node.update omits nil mentions/attachments",
			op:       GraphOp{Type: "node.update", NodeID: "n1", Title: "T2", Description: "D2"},
			wantKeys: []string{"type", "nodeId", "title", "description"},
		},
		{
			name:      "node.update clears all saved references explicitly",
			op:        GraphOp{Type: "node.update", NodeID: "n1", Title: "T", Mentions: []string{}, AttachmentIDs: []string{}},
			wantKeys:  []string{"type", "nodeId", "title", "description", "mentions", "attachmentIds"},
			wantExact: `"mentions":[],"attachmentIds":[]`,
		},
		{
			name:      "role.set emits explicit null",
			op:        GraphOp{Type: "role.set", NodeID: "n1", RoleID: nil},
			wantKeys:  []string{"type", "nodeId", "roleId"},
			wantExact: `"roleId":null`,
		},
		{
			name:      "module.set emits explicit null",
			op:        GraphOp{Type: "module.set", NodeID: "n1", NodeModuleID: nil},
			wantKeys:  []string{"type", "nodeId", "moduleId"},
			wantExact: `"moduleId":null`,
		},
		{
			name:      "gate.update encodes Int64 as decimal string",
			op:        GraphOp{Type: "gate.update", NodeID: "n1", ExpectedVersion: 7, Join: "ANY"},
			wantKeys:  []string{"type", "nodeId", "expectedVersion", "join"},
			wantExact: `"expectedVersion":"7"`,
		},
		{
			name:      "gate.time.update non-null",
			op:        GraphOp{Type: "gate.time.update", NodeID: "n1", ExpectedVersion: 3, ExpectedTimeZone: "Asia/Shanghai", LocalOpenAt: &open},
			wantKeys:  []string{"type", "nodeId", "expectedVersion", "expectedTimeZone", "localOpenAt"},
			wantExact: `"expectedVersion":"3"`,
		},
		{
			name:     "edge.threshold.update",
			op:       GraphOp{Type: "edge.threshold.update", FromNodeID: "a", ToNodeID: "b", Threshold: "InReview"},
			wantKeys: []string{"type", "fromNodeId", "toNodeId", "threshold"},
		},
		{
			name:      "module.update encodes empty leads array",
			op:        GraphOp{Type: "module.update", ModuleID: "m1", Name: "后端"},
			wantKeys:  []string{"type", "moduleId", "name", "leadUserIds"},
			wantExact: `"leadUserIds":[]`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.op)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(raw, &obj); err != nil {
				t.Fatalf("unmarshal map: %v", err)
			}
			if len(obj) != len(tc.wantKeys) {
				t.Fatalf("key count mismatch: got %s want keys %v", raw, tc.wantKeys)
			}
			for _, k := range tc.wantKeys {
				if _, ok := obj[k]; !ok {
					t.Fatalf("missing key %q in %s", k, raw)
				}
			}
			if tc.wantExact != "" && !strings.Contains(string(raw), tc.wantExact) {
				t.Fatalf("expected substring %s in %s", tc.wantExact, raw)
			}
			var rt GraphOp
			if err := json.Unmarshal(raw, &rt); err != nil {
				t.Fatalf("roundtrip unmarshal: %v", err)
			}
			if rt.Type != tc.op.Type {
				t.Fatalf("roundtrip type: %s != %s", rt.Type, tc.op.Type)
			}
		})
	}
}

func TestGraphDraftUndoRedoMoveDropAndPaste(t *testing.T) {
	proj := &ProjectProjection{
		ProjectID:      "p1",
		GraphRevision:  2,
		LayoutRevision: 5,
		TimeZone:       "Asia/Shanghai",
		Nodes: []ProjectTaskView{
			{ID: "a", Title: "任务A", Version: 1, X: 40, Y: 40, Deliverable: "PullRequest"},
		},
		ConfiguredEdges: []ProjectEdgeView{},
		Modules:         []ProjectModuleView{{ID: "m1", Name: "核心"}},
		Roles:           []ProjectRoleView{{ID: "r1", Name: "后端"}},
	}
	sess := NewGraphSession(proj)
	posC := GraphPoint{X: 300, Y: 40}
	sess.AddNodeWithPos(&posC, proj, GraphOp{Type: "node.create", NodeID: "c", Title: "任务C", Description: "desc"})
	sess.AddOps(GraphOp{Type: "edge.add", FromNodeID: "a", ToNodeID: "c"})
	if !sess.RecordMove(proj, map[string]GraphPoint{"a": {X: 120, Y: 80}}) {
		t.Fatal("expected move recorded")
	}
	if sess.LayoutBase == nil || sess.Positions["a"].X != 120 {
		t.Fatalf("bad move state: %+v", sess.Positions)
	}
	// Undo move -> restores original position map.
	if !sess.Undo() {
		t.Fatal("undo move failed")
	}
	if _, ok := sess.Positions["a"]; ok {
		t.Fatalf("undo should remove first move for a: %+v", sess.Positions)
	}
	// Redo move -> restores moved position.
	if !sess.Redo() || sess.Positions["a"].X != 120 {
		t.Fatalf("redo move failed: %+v", sess.Positions)
	}
	// Deduplicate intermediate gate.time.update.
	t1, t2 := "2026-12-27T09:00", "2026-12-28T10:00"
	sess.AddOps(GraphOp{Type: "gate.time.update", NodeID: "a", ExpectedVersion: 1, ExpectedTimeZone: "Asia/Shanghai", LocalOpenAt: &t1})
	sess.AddOps(GraphOp{Type: "gate.time.update", NodeID: "a", ExpectedVersion: 1, ExpectedTimeZone: "Asia/Shanghai", LocalOpenAt: &t2})
	openCount := 0
	for _, op := range sess.Operations() {
		if op.Type == "gate.time.update" {
			openCount++
			if op.LocalOpenAt == nil || *op.LocalOpenAt != t2 {
				t.Fatalf("expected latest openAt %s, got %+v", t2, op.LocalOpenAt)
			}
		}
	}
	if openCount != 1 {
		t.Fatalf("expected 1 deduplicated gate.time.update, got %d", openCount)
	}
	// Drop created node removes node + edge referencing it + its position.
	if !sess.DropCreatedNode("c") {
		t.Fatal("drop created node failed")
	}
	if sess.IsCreatedInDraft("c") {
		t.Fatal("c should be dropped")
	}
	if _, ok := sess.Positions["c"]; ok {
		t.Fatal("position for dropped node c should be removed")
	}
	for _, op := range sess.Operations() {
		if op.FromNodeID == "c" || op.ToNodeID == "c" {
			t.Fatalf("dangling op after drop: %+v", op)
		}
	}
	// Paste keeps valid role/module and offsets position by +40.
	rid, mid := "r1", "m1"
	copied := CopiedTask{
		Task: FlowTask{
			ProjectTaskView: ProjectTaskView{
				ID: "a", Title: "接口设计", Description: "d", Deliverable: "Files",
				RoleID: &rid, ModuleID: &mid, Checklist: []TaskChecklistItem{{ID: "old", Text: "检查", Required: true}},
			},
		},
		HasPos: true, Pos: GraphPoint{X: 100, Y: 100}, Pastes: 0,
	}
	cr, rel, ppos := PasteOperations(copied, "copy1", map[string]bool{"r1": true}, map[string]bool{"m1": true})
	if cr.Title != "接口设计 副本" || ppos == nil || ppos.X != 140 || ppos.Y != 140 || len(rel) != 4 {
		t.Fatalf("unexpected paste: cr=%+v rel=%+v pos=%+v", cr, rel, ppos)
	}
}

func TestGraphSnapProvisionalGridAndCycleCheck(t *testing.T) {
	// Snap avoids (0, 0) sentinel by stepping +GraphGrid on X.
	pt, _ := SnapPosition(GraphRect{X: 4, Y: 6, W: GraphCardW, H: GraphCardH}, nil, nil, GraphPoint{0, 0})
	if pt.X != GraphGrid || pt.Y != 0 {
		t.Fatalf("expected origin avoidance (20,0), got %+v", pt)
	}
	// Snap aligns horizontally with neighbor within GraphGrid and emits guide.
	other := GraphRect{X: 300, Y: 120, W: GraphCardW, H: GraphCardH}
	pt2, guides := SnapPosition(GraphRect{X: 292, Y: 280, W: GraphCardW, H: GraphCardH}, []GraphRect{other}, nil, GraphPoint{0, 0})
	if pt2.X != 300 || len(guides) == 0 || guides[0].Axis != 'x' || guides[0].At != 300 {
		t.Fatalf("expected snap to x=300 with guide, got pt=%+v guides=%+v", pt2, guides)
	}
	// Cycle detection.
	edges := []ProjectEdgeView{{FromNodeID: "a", ToNodeID: "b"}, {FromNodeID: "b", ToNodeID: "c"}}
	if ok, _ := CanConnect(edges, "c", "a"); ok {
		t.Fatal("expected cycle c->a rejected")
	}
	if ok, _ := CanConnect(edges, "a", "b"); ok {
		t.Fatal("expected duplicate a->b rejected")
	}
	if ok, _ := CanConnect(edges, "a", "a"); ok {
		t.Fatal("expected self edge rejected")
	}
	if ok, reason := CanConnect(edges, "a", "c"); !ok {
		t.Fatalf("expected acyclic a->c allowed: %s", reason)
	}
	// Semantic zoom hysteresis bands.
	if NextDetailLevel(0.65, DetailTasks, true) != DetailModules {
		t.Fatal("expected collapse to modules at 0.65")
	}
	if NextDetailLevel(0.70, DetailModules, true) != DetailModules {
		t.Fatal("expected hysteresis stay modules at 0.70")
	}
	if NextDetailLevel(0.75, DetailModules, true) != DetailTasks {
		t.Fatal("expected expand to tasks at 0.75")
	}
	if NextDetailLevel(0.95, DetailTasks, true) != DetailFull {
		t.Fatal("expected full details at 0.95")
	}
	// Provisional grid skips occupied slots.
	base := GraphBase{
		Nodes: []ProjectTaskView{
			{ID: "placed", Title: "P", X: 20, Y: 20},
			{ID: "u1", Title: "U1", X: 0, Y: 0},
		},
	}
	prev := PreviewGraph(base, nil, nil, false, nil, false, nil)
	if prev.Nodes[1].PosX == 0 && prev.Nodes[1].PosY == 0 {
		t.Fatalf("unplaced node should skip slot 0 occupied by (20,20): %+v", prev.Nodes[1])
	}
}

func TestGraphConflictDiffAndRebase(t *testing.T) {
	archAt := "2026-12-26T10:00:00Z"
	baseProj := &ProjectProjection{
		ProjectID:       "p1",
		GraphRevision:   1,
		LayoutRevision:  1,
		ArchiveRevision: 1,
		TimeZone:        "Asia/Shanghai",
		Nodes: []ProjectTaskView{
			{ID: "a", Title: "A", Description: "oldA", Version: 1, X: 20, Y: 20, Deliverable: "PullRequest"},
			{ID: "b", Title: "B", Description: "oldB", Version: 1, X: 300, Y: 20, Deliverable: "PullRequest"},
		},
		ConfiguredEdges: []ProjectEdgeView{{FromNodeID: "a", ToNodeID: "b", Threshold: "Done"}},
	}
	sess := NewGraphSession(baseProj)
	sess.AddOps(
		GraphOp{Type: "node.create", NodeID: "c", Title: "桌面C", Description: "d"},
		GraphOp{Type: "node.update", NodeID: "b", Title: "B-本地改名", Description: "oldB"},
		GraphOp{Type: "edge.threshold.update", FromNodeID: "a", ToNodeID: "b", Threshold: "InReview"},
	)
	_ = sess.RecordMove(baseProj, map[string]GraphPoint{"a": {X: 160, Y: 200}})

	remote := &ProjectProjection{
		ProjectID:       "p1",
		GraphRevision:   2,
		LayoutRevision:  2,
		ArchiveRevision: 1,
		TimeZone:        "Asia/Shanghai",
		Nodes: []ProjectTaskView{
			{ID: "a", Title: "A", Description: "oldA", Version: 1, X: 20, Y: 20, Deliverable: "PullRequest"},
			{ID: "b", Title: "B", Description: "浏览器新描述", Version: 2, X: 440, Y: 20, Deliverable: "PullRequest"},
			{ID: "d", Title: "浏览器D", Description: "remoteD", Version: 1, X: 600, Y: 20, Deliverable: "PullRequest"},
		},
		ConfiguredEdges: []ProjectEdgeView{{FromNodeID: "a", ToNodeID: "b", Threshold: "Done"}},
	}
	if !IsGraphStale(sess, remote) {
		t.Fatal("expected stale")
	}
	plan := CompareAndRebaseGraph(sess, remote)
	if len(plan.LocalDiff) == 0 || len(plan.RemoteDiff) == 0 {
		t.Fatalf("expected non-empty diffs: local=%v remote=%v", plan.LocalDiff, plan.RemoteDiff)
	}
	// Field-level merge: title from local, description from remote!
	var mergedB *GraphOp
	for i := range plan.Operations {
		op := &plan.Operations[i]
		if op.Type == "node.update" && op.NodeID == "b" {
			mergedB = op
		}
	}
	if mergedB == nil || mergedB.Title != "B-本地改名" || mergedB.Description != "浏览器新描述" {
		t.Fatalf("unexpected field merge for B: %+v", mergedB)
	}
	rebased := RebaseSession(sess, remote, plan)
	if rebased.Base.GraphRevision != 2 || rebased.Positions["a"].X != 160 {
		t.Fatalf("unexpected rebased session: rev=%d pos=%+v", rebased.Base.GraphRevision, rebased.Positions)
	}

	// Verify removed edge whose threshold was locally edited is flagged, and archived edits are dropped.
	remote2 := &ProjectProjection{
		ProjectID:       "p1",
		GraphRevision:   3,
		LayoutRevision:  2,
		ArchiveRevision: 2,
		TimeZone:        "Asia/Shanghai",
		Nodes: []ProjectTaskView{
			{ID: "a", Title: "A", Version: 1, X: 20, Y: 20, ArchivedAt: &archAt},
			{ID: "b", Title: "B", Version: 2, X: 440, Y: 20},
		},
		ConfiguredEdges: []ProjectEdgeView{},
	}
	plan2 := CompareAndRebaseGraph(sess, remote2)
	if len(plan2.ArchivedEdits) == 0 {
		t.Fatalf("expected archived edits flagged: %+v", plan2)
	}
}

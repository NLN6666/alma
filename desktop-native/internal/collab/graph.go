package collab

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
)

// Graph geometry constants matching CollabPanel's workflow canvas.
const (
	GraphGrid       = 20.0
	GraphCardW      = 224.0
	GraphCardH      = 98.0
	ModulePadX      = 20.0
	ModulePadTop    = 58.0
	ModulePadBottom = 20.0

	zoomExpandModules = 0.72
	zoomCollapseMods  = 0.68
	zoomShowDetails   = 0.92
	zoomHideDetails   = 0.88

	graphTitleLimit = 128
	graphCopySuffix = " 副本"
)

type GraphPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type GraphRect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type GraphGuide struct {
	Axis byte // 'x' vertical line at X=At spanning Y From..To; 'y' horizontal line at Y=At spanning X From..To
	At   float64
	From float64
	To   float64
}

type DetailLevel uint8

const (
	DetailModules DetailLevel = iota
	DetailTasks
	DetailFull
)

func NextDetailLevel(zoom float64, cur DetailLevel, hasModules bool) DetailLevel {
	opened := DetailTasks
	if cur == DetailFull {
		if zoom >= zoomHideDetails {
			opened = DetailFull
		}
	} else if zoom >= zoomShowDetails {
		opened = DetailFull
	}
	if !hasModules {
		return opened
	}
	if cur == DetailModules {
		if zoom >= zoomExpandModules {
			return opened
		}
		return DetailModules
	}
	if zoom < zoomCollapseMods {
		return DetailModules
	}
	return opened
}

// NodePosition matches CollabPanel.Contracts.NodePosition.
type NodePosition struct {
	NodeID string  `json:"nodeId"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
}

// ChecklistItemInput matches CollabPanel.Contracts.ChecklistItemInput.
type ChecklistItemInput struct {
	ID       string `json:"id"`
	Text     string `json:"text"`
	Required bool   `json:"required"`
}

// GraphOp represents one polymorphic GraphEditOperation in CollabPanel.Contracts.Commands.cs.
// MarshalJSON emits strictly only the properties declared on the corresponding C# record
// (compatible with UnmappedMemberHandling.Disallow and DecimalInt64Converter).
type GraphOp struct {
	Type string

	NodeID           string
	Title            string
	Description      string
	ExpectedTimeZone string
	LocalDueAt       string
	Mentions         []string
	AttachmentIDs    []string
	Items            []ChecklistItemInput
	Deliverable      string
	Milestone        bool
	RoleID           *string
	ModuleID         string
	NodeModuleID     *string
	Name             string
	LeadUserIDs      []string
	FromNodeID       string
	ToNodeID         string
	Threshold        string
	ExpectedVersion  Int64
	Join             string
	LocalOpenAt      *string
	Required         bool
}

func (op GraphOp) Clone() GraphOp {
	c := op
	if op.Mentions != nil {
		c.Mentions = slices.Clone(op.Mentions)
	}
	if op.AttachmentIDs != nil {
		c.AttachmentIDs = slices.Clone(op.AttachmentIDs)
	}
	if op.Items != nil {
		c.Items = slices.Clone(op.Items)
	}
	if op.LeadUserIDs != nil {
		c.LeadUserIDs = slices.Clone(op.LeadUserIDs)
	}
	if op.RoleID != nil {
		v := *op.RoleID
		c.RoleID = &v
	}
	if op.NodeModuleID != nil {
		v := *op.NodeModuleID
		c.NodeModuleID = &v
	}
	if op.LocalOpenAt != nil {
		v := *op.LocalOpenAt
		c.LocalOpenAt = &v
	}
	return c
}

func (op GraphOp) MarshalJSON() ([]byte, error) {
	switch op.Type {
	case "node.create":
		return json.Marshal(struct {
			Type        string `json:"type"`
			NodeID      string `json:"nodeId"`
			Title       string `json:"title"`
			Description string `json:"description"`
		}{op.Type, op.NodeID, op.Title, op.Description})
	case "node.create.due":
		return json.Marshal(struct {
			Type             string `json:"type"`
			NodeID           string `json:"nodeId"`
			Title            string `json:"title"`
			Description      string `json:"description"`
			ExpectedTimeZone string `json:"expectedTimeZone"`
			LocalDueAt       string `json:"localDueAt"`
		}{op.Type, op.NodeID, op.Title, op.Description, op.ExpectedTimeZone, op.LocalDueAt})
	case "node.update":
		return json.Marshal(struct {
			Type          string   `json:"type"`
			NodeID        string   `json:"nodeId"`
			Title         string   `json:"title"`
			Description   string   `json:"description"`
			Mentions      []string `json:"mentions,omitempty"`
			AttachmentIDs []string `json:"attachmentIds,omitempty"`
		}{op.Type, op.NodeID, op.Title, op.Description, op.Mentions, op.AttachmentIDs})
	case "checklist.set":
		items := op.Items
		if items == nil {
			items = []ChecklistItemInput{}
		}
		return json.Marshal(struct {
			Type   string               `json:"type"`
			NodeID string               `json:"nodeId"`
			Items  []ChecklistItemInput `json:"items"`
		}{op.Type, op.NodeID, items})
	case "deliverable.set":
		return json.Marshal(struct {
			Type        string `json:"type"`
			NodeID      string `json:"nodeId"`
			Deliverable string `json:"deliverable"`
		}{op.Type, op.NodeID, op.Deliverable})
	case "milestone.set":
		return json.Marshal(struct {
			Type      string `json:"type"`
			NodeID    string `json:"nodeId"`
			Milestone bool   `json:"milestone"`
		}{op.Type, op.NodeID, op.Milestone})
	case "role.set":
		return json.Marshal(struct {
			Type   string  `json:"type"`
			NodeID string  `json:"nodeId"`
			RoleID *string `json:"roleId"`
		}{op.Type, op.NodeID, op.RoleID})
	case "module.add":
		return json.Marshal(struct {
			Type     string `json:"type"`
			ModuleID string `json:"moduleId"`
			Name     string `json:"name"`
		}{op.Type, op.ModuleID, op.Name})
	case "module.update":
		leads := op.LeadUserIDs
		if leads == nil {
			leads = []string{}
		}
		return json.Marshal(struct {
			Type        string   `json:"type"`
			ModuleID    string   `json:"moduleId"`
			Name        string   `json:"name"`
			LeadUserIDs []string `json:"leadUserIds"`
		}{op.Type, op.ModuleID, op.Name, leads})
	case "module.remove":
		return json.Marshal(struct {
			Type     string `json:"type"`
			ModuleID string `json:"moduleId"`
		}{op.Type, op.ModuleID})
	case "module.set":
		return json.Marshal(struct {
			Type     string  `json:"type"`
			NodeID   string  `json:"nodeId"`
			ModuleID *string `json:"moduleId"`
		}{op.Type, op.NodeID, op.NodeModuleID})
	case "edge.add":
		return json.Marshal(struct {
			Type       string `json:"type"`
			FromNodeID string `json:"fromNodeId"`
			ToNodeID   string `json:"toNodeId"`
		}{op.Type, op.FromNodeID, op.ToNodeID})
	case "edge.remove":
		return json.Marshal(struct {
			Type       string `json:"type"`
			FromNodeID string `json:"fromNodeId"`
			ToNodeID   string `json:"toNodeId"`
		}{op.Type, op.FromNodeID, op.ToNodeID})
	case "edge.threshold.update":
		return json.Marshal(struct {
			Type       string `json:"type"`
			FromNodeID string `json:"fromNodeId"`
			ToNodeID   string `json:"toNodeId"`
			Threshold  string `json:"threshold"`
		}{op.Type, op.FromNodeID, op.ToNodeID, op.Threshold})
	case "gate.update":
		return json.Marshal(struct {
			Type            string `json:"type"`
			NodeID          string `json:"nodeId"`
			ExpectedVersion Int64  `json:"expectedVersion"`
			Join            string `json:"join"`
		}{op.Type, op.NodeID, op.ExpectedVersion, op.Join})
	case "gate.time.update":
		return json.Marshal(struct {
			Type             string  `json:"type"`
			NodeID           string  `json:"nodeId"`
			ExpectedVersion  Int64   `json:"expectedVersion"`
			ExpectedTimeZone string  `json:"expectedTimeZone"`
			LocalOpenAt      *string `json:"localOpenAt"`
		}{op.Type, op.NodeID, op.ExpectedVersion, op.ExpectedTimeZone, op.LocalOpenAt})
	case "gate.manual.update":
		return json.Marshal(struct {
			Type            string `json:"type"`
			NodeID          string `json:"nodeId"`
			ExpectedVersion Int64  `json:"expectedVersion"`
			Required        bool   `json:"required"`
		}{op.Type, op.NodeID, op.ExpectedVersion, op.Required})
	default:
		return nil, fmt.Errorf("unknown graph operation type %q", op.Type)
	}
}

func (op *GraphOp) UnmarshalJSON(data []byte) error {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	*op = GraphOp{Type: head.Type}
	switch head.Type {
	case "node.create":
		var v struct {
			NodeID      string `json:"nodeId"`
			Title       string `json:"title"`
			Description string `json:"description"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.NodeID, op.Title, op.Description = v.NodeID, v.Title, v.Description
	case "node.create.due":
		var v struct {
			NodeID           string `json:"nodeId"`
			Title            string `json:"title"`
			Description      string `json:"description"`
			ExpectedTimeZone string `json:"expectedTimeZone"`
			LocalDueAt       string `json:"localDueAt"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.NodeID, op.Title, op.Description, op.ExpectedTimeZone, op.LocalDueAt = v.NodeID, v.Title, v.Description, v.ExpectedTimeZone, v.LocalDueAt
	case "node.update":
		var v struct {
			NodeID        string   `json:"nodeId"`
			Title         string   `json:"title"`
			Description   string   `json:"description"`
			Mentions      []string `json:"mentions"`
			AttachmentIDs []string `json:"attachmentIds"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.NodeID, op.Title, op.Description, op.Mentions, op.AttachmentIDs = v.NodeID, v.Title, v.Description, v.Mentions, v.AttachmentIDs
	case "checklist.set":
		var v struct {
			NodeID string               `json:"nodeId"`
			Items  []ChecklistItemInput `json:"items"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.NodeID, op.Items = v.NodeID, v.Items
	case "deliverable.set":
		var v struct {
			NodeID      string `json:"nodeId"`
			Deliverable string `json:"deliverable"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.NodeID, op.Deliverable = v.NodeID, v.Deliverable
	case "milestone.set":
		var v struct {
			NodeID    string `json:"nodeId"`
			Milestone bool   `json:"milestone"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.NodeID, op.Milestone = v.NodeID, v.Milestone
	case "role.set":
		var v struct {
			NodeID string  `json:"nodeId"`
			RoleID *string `json:"roleId"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.NodeID, op.RoleID = v.NodeID, v.RoleID
	case "module.add":
		var v struct {
			ModuleID string `json:"moduleId"`
			Name     string `json:"name"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.ModuleID, op.Name = v.ModuleID, v.Name
	case "module.update":
		var v struct {
			ModuleID    string   `json:"moduleId"`
			Name        string   `json:"name"`
			LeadUserIDs []string `json:"leadUserIds"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.ModuleID, op.Name, op.LeadUserIDs = v.ModuleID, v.Name, v.LeadUserIDs
	case "module.remove":
		var v struct {
			ModuleID string `json:"moduleId"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.ModuleID = v.ModuleID
	case "module.set":
		var v struct {
			NodeID   string  `json:"nodeId"`
			ModuleID *string `json:"moduleId"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.NodeID, op.NodeModuleID = v.NodeID, v.ModuleID
	case "edge.add", "edge.remove":
		var v struct {
			FromNodeID string `json:"fromNodeId"`
			ToNodeID   string `json:"toNodeId"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.FromNodeID, op.ToNodeID = v.FromNodeID, v.ToNodeID
	case "edge.threshold.update":
		var v struct {
			FromNodeID string `json:"fromNodeId"`
			ToNodeID   string `json:"toNodeId"`
			Threshold  string `json:"threshold"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.FromNodeID, op.ToNodeID, op.Threshold = v.FromNodeID, v.ToNodeID, v.Threshold
	case "gate.update":
		var v struct {
			NodeID          string `json:"nodeId"`
			ExpectedVersion Int64  `json:"expectedVersion"`
			Join            string `json:"join"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.NodeID, op.ExpectedVersion, op.Join = v.NodeID, v.ExpectedVersion, v.Join
	case "gate.time.update":
		var v struct {
			NodeID           string  `json:"nodeId"`
			ExpectedVersion  Int64   `json:"expectedVersion"`
			ExpectedTimeZone string  `json:"expectedTimeZone"`
			LocalOpenAt      *string `json:"localOpenAt"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.NodeID, op.ExpectedVersion, op.ExpectedTimeZone, op.LocalOpenAt = v.NodeID, v.ExpectedVersion, v.ExpectedTimeZone, v.LocalOpenAt
	case "gate.manual.update":
		var v struct {
			NodeID          string `json:"nodeId"`
			ExpectedVersion Int64  `json:"expectedVersion"`
			Required        bool   `json:"required"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		op.NodeID, op.ExpectedVersion, op.Required = v.NodeID, v.ExpectedVersion, v.Required
	default:
		return fmt.Errorf("unknown graph operation type %q", head.Type)
	}
	return nil
}

type PatchGraphPayload struct {
	ProjectID             string    `json:"projectId"`
	ExpectedGraphRevision Int64     `json:"expectedGraphRevision"`
	Operations            []GraphOp `json:"operations"`
}

type UpdateLayoutPayload struct {
	ProjectID              string         `json:"projectId"`
	ExpectedLayoutRevision Int64          `json:"expectedLayoutRevision"`
	Positions              []NodePosition `json:"positions"`
}

func EdgeKey(fromID, toID string) string { return fromID + ":" + toID }

func ThresholdText(threshold string) string {
	if threshold == "InReview" {
		return "待审核即可"
	}
	return "必须完成"
}

func JoinText(join string) string {
	if join == "ANY" {
		return "任一前驱满足"
	}
	return "全部前驱满足"
}

func DeliverableText(d string) string {
	switch d {
	case "Files":
		return "附件文件"
	case "Link":
		return "外部链接"
	case "Text":
		return "文字说明"
	default:
		return "Pull Request"
	}
}

func isCreateOp(op GraphOp) bool {
	return op.Type == "node.create" || op.Type == "node.create.due"
}

func opMentionsNode(op GraphOp, nodeID string) bool {
	switch op.Type {
	case "edge.add", "edge.remove", "edge.threshold.update":
		return op.FromNodeID == nodeID || op.ToNodeID == nodeID
	case "module.add", "module.update", "module.remove":
		return false
	default:
		return op.NodeID == nodeID
	}
}

// CanConnect reports whether adding edge fromID -> toID keeps the dependency graph acyclic and duplicate-free.
func CanConnect(edges []ProjectEdgeView, fromID, toID string) (bool, string) {
	if fromID == "" || toID == "" {
		return false, "无效的节点。"
	}
	if fromID == toID {
		return false, "不能连接到节点自身。"
	}
	adj := make(map[string][]string, len(edges))
	for _, e := range edges {
		if e.FromNodeID == fromID && e.ToNodeID == toID {
			return false, "依赖连线已存在。"
		}
		adj[e.FromNodeID] = append(adj[e.FromNodeID], e.ToNodeID)
	}
	// If fromID is reachable from toID, adding fromID -> toID introduces a cycle.
	seen := map[string]bool{toID: true}
	queue := []string{toID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, nxt := range adj[cur] {
			if nxt == fromID {
				return false, "无法添加依赖：会形成循环依赖。"
			}
			if !seen[nxt] {
				seen[nxt] = true
				queue = append(queue, nxt)
			}
		}
	}
	return true, ""
}

func axisAnchors(start, size float64) [3]float64 {
	return [3]float64{start, start + size/2, start + size}
}

func roundToGrid(val, origin float64) float64 {
	r := origin + math.Round((val-origin)/GraphGrid)*GraphGrid
	if r == 0 {
		return 0 // avoid -0
	}
	return r
}

func snapAxis(start, size float64, others []GraphRect, isX bool, origin float64) float64 {
	own := axisAnchors(start, size)
	hasBest := false
	best := 0.0
	for _, o := range others {
		oStart, oSize := o.Y, o.H
		if isX {
			oStart, oSize = o.X, o.W
		}
		for _, target := range axisAnchors(oStart, oSize) {
			for _, anchor := range own {
				off := target - anchor
				if math.Abs(off) <= GraphGrid && (!hasBest || math.Abs(off) < math.Abs(best)) {
					best = off
					hasBest = true
				}
			}
		}
	}
	if !hasBest {
		return roundToGrid(start, origin)
	}
	out := start + best
	if out == 0 {
		return 0
	}
	return out
}

func guidesForAxis(placed GraphRect, others []GraphRect, isX bool) []GraphGuide {
	pStart, pSize := placed.Y, placed.H
	cStart, cSize := placed.X, placed.W
	axis := byte('y')
	if isX {
		pStart, pSize = placed.X, placed.W
		cStart, cSize = placed.Y, placed.H
		axis = 'x'
	}
	own := axisAnchors(pStart, pSize)
	type span struct{ from, to float64 }
	lines := map[float64]span{}
	for _, o := range others {
		oStart, oSize := o.Y, o.H
		ocStart, ocSize := o.X, o.W
		if isX {
			oStart, oSize = o.X, o.W
			ocStart, ocSize = o.Y, o.H
		}
		for _, target := range axisAnchors(oStart, oSize) {
			matched := false
			for _, anchor := range own {
				if math.Abs(anchor-target) < 1e-6 {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			sp, ok := lines[target]
			if !ok {
				sp = span{from: cStart, to: cStart + cSize}
			}
			sp.from = math.Min(sp.from, ocStart)
			sp.to = math.Max(sp.to, ocStart+ocSize)
			lines[target] = sp
		}
	}
	if len(lines) == 0 {
		return nil
	}
	keys := make([]float64, 0, len(lines))
	for k := range lines {
		keys = append(keys, k)
	}
	sort.Float64s(keys)
	out := make([]GraphGuide, 0, len(keys))
	for _, at := range keys {
		sp := lines[at]
		out = append(out, GraphGuide{Axis: axis, At: at, From: sp.from, To: sp.to})
	}
	return out
}

// SnapPosition aligns moving against others (within ±GraphGrid) or rounds to GraphGrid around gridOrigin.
// Never leaves any card in the dragged group at (0, 0), which CollabPanel treats as "unplaced".
func SnapPosition(moving GraphRect, others []GraphRect, carried []GraphPoint, gridOrigin GraphPoint) (GraphPoint, []GraphGuide) {
	x := snapAxis(moving.X, moving.W, others, true, gridOrigin.X)
	y := snapAxis(moving.Y, moving.H, others, false, gridOrigin.Y)
	hitsOrigin := func(px float64) bool {
		if px == 0 && y == 0 {
			return true
		}
		for _, off := range carried {
			if px+off.X == 0 && y+off.Y == 0 {
				return true
			}
		}
		return false
	}
	for hitsOrigin(x) {
		x += GraphGrid
	}
	if x == 0 {
		x = 0
	}
	if y == 0 {
		y = 0
	}
	placed := GraphRect{X: x, Y: y, W: moving.W, H: moving.H}
	guides := append(guidesForAxis(placed, others, true), guidesForAxis(placed, others, false)...)
	return GraphPoint{X: x, Y: y}, guides
}

// GraphBase holds a deep-cloned immutable snapshot of the graph baseline.
type GraphBase struct {
	ProjectID       string
	GraphRevision   Int64
	LayoutRevision  Int64
	ArchiveRevision Int64
	TimeZone        string
	Nodes           []ProjectTaskView
	ConfiguredEdges []ProjectEdgeView
	Modules         []ProjectModuleView
}

func cloneTaskView(t ProjectTaskView) ProjectTaskView {
	c := t
	c.AssigneeIDs = slices.Clone(t.AssigneeIDs)
	c.ViewerIDs = slices.Clone(t.ViewerIDs)
	c.DeputyAssigneeIDs = slices.Clone(t.DeputyAssigneeIDs)
	c.Checklist = slices.Clone(t.Checklist)
	c.WorkTotals = slices.Clone(t.WorkTotals)
	c.Signoffs = slices.Clone(t.Signoffs)
	if t.ConfiguredJoin != nil {
		v := *t.ConfiguredJoin
		c.ConfiguredJoin = &v
	}
	if t.ConfiguredOpenAt != nil {
		v := *t.ConfiguredOpenAt
		c.ConfiguredOpenAt = &v
	}
	if t.EffectiveOpenAt != nil {
		v := *t.EffectiveOpenAt
		c.EffectiveOpenAt = &v
	}
	if t.ConfiguredManualReleaseReq != nil {
		v := *t.ConfiguredManualReleaseReq
		c.ConfiguredManualReleaseReq = &v
	}
	if t.ArchivedAt != nil {
		v := *t.ArchivedAt
		c.ArchivedAt = &v
	}
	if t.DueAt != nil {
		v := *t.DueAt
		c.DueAt = &v
	}
	if t.PrimaryAssigneeID != nil {
		v := *t.PrimaryAssigneeID
		c.PrimaryAssigneeID = &v
	}
	if t.PlannedStartAt != nil {
		v := *t.PlannedStartAt
		c.PlannedStartAt = &v
	}
	if t.StartedAt != nil {
		v := *t.StartedAt
		c.StartedAt = &v
	}
	if t.CompletedAt != nil {
		v := *t.CompletedAt
		c.CompletedAt = &v
	}
	if t.RoleID != nil {
		v := *t.RoleID
		c.RoleID = &v
	}
	if t.ModuleID != nil {
		v := *t.ModuleID
		c.ModuleID = &v
	}
	return c
}

func cloneModuleView(m ProjectModuleView) ProjectModuleView {
	c := m
	c.Leads = make([]ProjectModuleLead, len(m.Leads))
	for i, l := range m.Leads {
		lc := l
		if l.UserName != nil {
			v := *l.UserName
			lc.UserName = &v
		}
		c.Leads[i] = lc
	}
	return c
}

func CaptureGraphBase(proj *ProjectProjection) GraphBase {
	nodes := make([]ProjectTaskView, len(proj.Nodes))
	for i, n := range proj.Nodes {
		nodes[i] = cloneTaskView(n)
	}
	edges := make([]ProjectEdgeView, len(proj.ConfiguredEdges))
	copy(edges, proj.ConfiguredEdges)
	mods := make([]ProjectModuleView, len(proj.Modules))
	for i, m := range proj.Modules {
		mods[i] = cloneModuleView(m)
	}
	return GraphBase{
		ProjectID:       proj.ProjectID,
		GraphRevision:   proj.GraphRevision,
		LayoutRevision:  proj.LayoutRevision,
		ArchiveRevision: proj.ArchiveRevision,
		TimeZone:        proj.TimeZone,
		Nodes:           nodes,
		ConfiguredEdges: edges,
		Modules:         mods,
	}
}

type graphMoveEntry struct {
	HadBefore bool
	Before    GraphPoint
	After     GraphPoint
}

type graphStep struct {
	ops        []GraphOp
	dropNodeID string
	moves      map[string]graphMoveEntry
	// Captured when the first move occurs so Undo restores LayoutBase to nil cleanly.
	prevLayoutBase *GraphBase
}

// GraphSession keeps structure draft, layout draft and unified undo/redo history separate from live server projection.
type GraphSession struct {
	Base       GraphBase
	LayoutBase *GraphBase
	Positions  map[string]GraphPoint
	Version    uint64

	steps   []graphStep
	applied int
}

func NewGraphSession(proj *ProjectProjection) *GraphSession {
	return &GraphSession{
		Base:      CaptureGraphBase(proj),
		Positions: map[string]GraphPoint{},
		Version:   1,
	}
}

func (s *GraphSession) CanUndo() bool { return s != nil && s.applied > 0 }
func (s *GraphSession) CanRedo() bool { return s != nil && s.applied < len(s.steps) }

func (s *GraphSession) truncateRedo() {
	if s.applied < len(s.steps) {
		s.steps = s.steps[:s.applied]
	}
}

func (s *GraphSession) AddOps(ops ...GraphOp) {
	if len(ops) == 0 {
		return
	}
	cloned := make([]GraphOp, len(ops))
	for i, op := range ops {
		cloned[i] = op.Clone()
	}
	s.truncateRedo()
	s.steps = append(s.steps, graphStep{ops: cloned})
	s.applied++
	s.Version++
}

func (s *GraphSession) AddNodeWithPos(pos *GraphPoint, proj *ProjectProjection, ops ...GraphOp) {
	if len(ops) == 0 {
		return
	}
	cloned := make([]GraphOp, len(ops))
	for i, op := range ops {
		cloned[i] = op.Clone()
	}
	st := graphStep{ops: cloned}
	if pos != nil && isCreateOp(cloned[0]) {
		nid := cloned[0].NodeID
		prevLB := s.LayoutBase
		if s.LayoutBase == nil && proj != nil {
			b := CaptureGraphBase(proj)
			s.LayoutBase = &b
		}
		old, had := s.Positions[nid]
		s.Positions[nid] = *pos
		st.prevLayoutBase = prevLB
		st.moves = map[string]graphMoveEntry{nid: {HadBefore: had, Before: old, After: *pos}}
	}
	s.truncateRedo()
	s.steps = append(s.steps, st)
	s.applied++
	s.Version++
}

func (s *GraphSession) RecordMove(proj *ProjectProjection, after map[string]GraphPoint) bool {
	if len(after) == 0 {
		return false
	}
	entries := make(map[string]graphMoveEntry, len(after))
	changed := false
	basePos := make(map[string]GraphPoint, len(s.Base.Nodes))
	for _, n := range s.Base.Nodes {
		basePos[n.ID] = GraphPoint{X: n.X, Y: n.Y}
	}
	for id, pt := range after {
		prev, had := s.Positions[id]
		cur := prev
		if !had {
			cur = basePos[id]
		}
		if cur.X != pt.X || cur.Y != pt.Y {
			changed = true
		}
		entries[id] = graphMoveEntry{HadBefore: had, Before: prev, After: pt}
	}
	if !changed {
		return false
	}
	prevLB := s.LayoutBase
	if s.LayoutBase == nil && proj != nil {
		b := CaptureGraphBase(proj)
		s.LayoutBase = &b
	}
	for id, e := range entries {
		s.Positions[id] = e.After
	}
	s.truncateRedo()
	s.steps = append(s.steps, graphStep{moves: entries, prevLayoutBase: prevLB})
	s.applied++
	s.Version++
	return true
}

func (s *GraphSession) DropCreatedNode(nodeID string) bool {
	if !s.IsCreatedInDraft(nodeID) {
		return false
	}
	st := graphStep{dropNodeID: nodeID}
	if old, had := s.Positions[nodeID]; had {
		st.moves = map[string]graphMoveEntry{nodeID: {HadBefore: true, Before: old, After: old}}
		delete(s.Positions, nodeID)
	}
	s.truncateRedo()
	s.steps = append(s.steps, st)
	s.applied++
	s.Version++
	return true
}

func (s *GraphSession) Undo() bool {
	if !s.CanUndo() {
		return false
	}
	s.applied--
	st := s.steps[s.applied]
	if st.moves != nil {
		if st.dropNodeID != "" {
			for id, e := range st.moves {
				if e.HadBefore {
					s.Positions[id] = e.Before
				}
			}
		} else {
			for id, e := range st.moves {
				if e.HadBefore {
					s.Positions[id] = e.Before
				} else {
					delete(s.Positions, id)
				}
			}
			s.LayoutBase = st.prevLayoutBase
		}
	}
	s.Version++
	return true
}

func (s *GraphSession) Redo() bool {
	if !s.CanRedo() {
		return false
	}
	st := s.steps[s.applied]
	s.applied++
	if st.moves != nil {
		if st.dropNodeID != "" {
			for id := range st.moves {
				delete(s.Positions, id)
			}
		} else {
			if s.LayoutBase == nil && st.prevLayoutBase == nil {
				b := s.Base
				s.LayoutBase = &b
			}
			for id, e := range st.moves {
				s.Positions[id] = e.After
			}
		}
	}
	s.Version++
	return true
}

// RawOperations replays all applied steps including intermediate gate.time.update edits.
func (s *GraphSession) RawOperations() []GraphOp {
	if s == nil {
		return nil
	}
	var ops []GraphOp
	for _, st := range s.steps[:s.applied] {
		if st.dropNodeID != "" {
			kept := ops[:0]
			for _, op := range ops {
				if !opMentionsNode(op, st.dropNodeID) {
					kept = append(kept, op)
				}
			}
			ops = kept
		} else if len(st.ops) > 0 {
			for _, op := range st.ops {
				ops = append(ops, op.Clone())
			}
		}
	}
	return ops
}

// Operations returns the patch operations ready for graph.patch (deduplicating intermediate gate.time.update per node).
func (s *GraphSession) Operations() []GraphOp {
	raw := s.RawOperations()
	if len(raw) == 0 {
		return nil
	}
	lastOpen := map[string]int{}
	for i, op := range raw {
		if op.Type == "gate.time.update" {
			lastOpen[op.NodeID] = i
		}
	}
	out := make([]GraphOp, 0, len(raw))
	for i, op := range raw {
		if op.Type == "gate.time.update" && lastOpen[op.NodeID] != i {
			continue
		}
		out = append(out, op)
	}
	return out
}

func (s *GraphSession) IsCreatedInDraft(nodeID string) bool {
	for _, op := range s.RawOperations() {
		if isCreateOp(op) && op.NodeID == nodeID {
			return true
		}
	}
	return false
}

func (s *GraphSession) LastOperation() (GraphOp, bool) {
	ops := s.RawOperations()
	if len(ops) == 0 {
		return GraphOp{}, false
	}
	return ops[len(ops)-1], true
}

func (s *GraphSession) MoveCount() int {
	if s == nil || len(s.Positions) == 0 {
		return 0
	}
	baseIDs := make(map[string]bool, len(s.Base.Nodes))
	for _, n := range s.Base.Nodes {
		baseIDs[n.ID] = true
	}
	created := map[string]bool{}
	for _, op := range s.RawOperations() {
		if isCreateOp(op) {
			created[op.NodeID] = true
		}
	}
	count := 0
	for id := range s.Positions {
		if baseIDs[id] || created[id] {
			count++
		}
	}
	return count
}

func (s *GraphSession) ChangeCount() int {
	if s == nil {
		return 0
	}
	return len(s.Operations()) + s.MoveCount()
}

// ExistingMovePositions lists uncommitted coordinates for nodes already present on the server.
func (s *GraphSession) ExistingMovePositions(activeNodes []ProjectTaskView) []NodePosition {
	if s == nil || len(s.Positions) == 0 {
		return nil
	}
	active := make(map[string]bool, len(activeNodes))
	for _, n := range activeNodes {
		if n.ArchivedAt == nil {
			active[n.ID] = true
		}
	}
	var out []NodePosition
	for id, pt := range s.Positions {
		if active[id] {
			out = append(out, NodePosition{NodeID: id, X: pt.X, Y: pt.Y})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NodeID < out[j].NodeID })
	return out
}

// CreatedMovePositions lists uncommitted coordinates for draft-created nodes that now exist on latest.
func (s *GraphSession) CreatedMovePositions(latest *ProjectProjection) []NodePosition {
	if s == nil || latest == nil || len(s.Positions) == 0 {
		return nil
	}
	present := make(map[string]bool, len(latest.Nodes))
	for _, n := range latest.Nodes {
		present[n.ID] = true
	}
	var out []NodePosition
	for _, op := range s.RawOperations() {
		if !isCreateOp(op) {
			continue
		}
		if pt, ok := s.Positions[op.NodeID]; ok && present[op.NodeID] {
			out = append(out, NodePosition{NodeID: op.NodeID, X: pt.X, Y: pt.Y})
		}
	}
	return out
}

func (s *GraphSession) ClearSavedExistingMoves(saved []NodePosition) {
	if s == nil {
		return
	}
	for _, p := range saved {
		delete(s.Positions, p.NodeID)
	}
	s.LayoutBase = nil
	s.Version++
}

func (s *GraphSession) LastOpeningEdit(nodeID string) (GraphOp, bool) {
	ops := s.RawOperations()
	for i := len(ops) - 1; i >= 0; i-- {
		if ops[i].Type == "gate.time.update" && ops[i].NodeID == nodeID {
			return ops[i], true
		}
	}
	return GraphOp{}, false
}

// CopiedTask holds a canvas task snapshot for copy/paste.
type CopiedTask struct {
	Task   FlowTask
	HasPos bool
	Pos    GraphPoint
	Pastes int
}

func NewUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func PasteOperations(copied CopiedTask, newNodeID string, validRoles, validModules map[string]bool) (GraphOp, []GraphOp, *GraphPoint) {
	suffixRunes := len([]rune(graphCopySuffix))
	r := []rune(copied.Task.Title)
	if len(r) > graphTitleLimit-suffixRunes {
		r = r[:graphTitleLimit-suffixRunes]
	}
	create := GraphOp{
		Type:        "node.create",
		NodeID:      newNodeID,
		Title:       string(r) + graphCopySuffix,
		Description: copied.Task.Description,
	}
	var related []GraphOp
	if len(copied.Task.Checklist) > 0 {
		items := make([]ChecklistItemInput, len(copied.Task.Checklist))
		for i, it := range copied.Task.Checklist {
			items[i] = ChecklistItemInput{ID: NewUUID(), Text: it.Text, Required: it.Required}
		}
		related = append(related, GraphOp{Type: "checklist.set", NodeID: newNodeID, Items: items})
	}
	if copied.Task.Deliverable != "" && copied.Task.Deliverable != "PullRequest" {
		related = append(related, GraphOp{Type: "deliverable.set", NodeID: newNodeID, Deliverable: copied.Task.Deliverable})
	}
	if copied.Task.Milestone {
		related = append(related, GraphOp{Type: "milestone.set", NodeID: newNodeID, Milestone: true})
	} else if copied.Task.RoleID != nil && validRoles[*copied.Task.RoleID] {
		rid := *copied.Task.RoleID
		related = append(related, GraphOp{Type: "role.set", NodeID: newNodeID, RoleID: &rid})
	}
	if copied.Task.ModuleID != nil && validModules[*copied.Task.ModuleID] {
		mid := *copied.Task.ModuleID
		related = append(related, GraphOp{Type: "module.set", NodeID: newNodeID, NodeModuleID: &mid})
	}
	var pos *GraphPoint
	if copied.HasPos && (copied.Pos.X != 0 || copied.Pos.Y != 0) {
		step := 2 * GraphGrid * float64(copied.Pastes+1)
		pos = &GraphPoint{X: copied.Pos.X + step, Y: copied.Pos.Y + step}
	}
	return create, related, pos
}

// FlowTask is a task card ready for rendering (either server-confirmed or draft-created).
type FlowTask struct {
	ProjectTaskView
	IsDraft bool
	PosX    float64
	PosY    float64
}

type ModuleSummary struct {
	Total    int
	Done     int
	InReview int
	Awaiting int
	Locked   int
}

type ModuleLink struct {
	ID     string
	Source string // module node key "module:<id>" or task id
	Target string
	Links  []ProjectEdgeView
}

type GraphPreviewResult struct {
	Nodes           []FlowTask
	NodeByID        map[string]int
	Edges           []ProjectEdgeView
	Modules         []ProjectModuleView
	ModuleRects     map[string]GraphRect
	ModuleSummaries map[string]ModuleSummary
	DirectEdges     []ProjectEdgeView
	MergedLinks     []ModuleLink
}

func TaskStatusText(t FlowTask) string {
	waiting := "等待上游"
	if t.ManualReleaseRequired && !t.ManualReleased {
		waiting = "待手动放行"
	} else if t.EffectiveOpenAt != nil && *t.EffectiveOpenAt != "" {
		waiting = "等待门控"
	}
	if t.IsDraft {
		return "草稿"
	}
	if t.Milestone && t.State == "Ready" {
		return "里程碑 · 待确认"
	}
	if t.Milestone && t.State == "Done" {
		if t.CompletionStale {
			if t.AwaitingUpstream {
				return "里程碑失效 · " + waiting
			}
			return "里程碑失效 · 待重新确认"
		}
		return "里程碑已达成"
	}
	switch t.State {
	case "Locked":
		if t.ManualReleaseRequired && !t.ManualReleased {
			return "未解锁 · 待手动放行"
		}
		return "未解锁"
	case "Ready":
		return "待开始"
	case "InProgress":
		if t.AwaitingUpstream {
			return "进行中 · " + waiting
		}
		return "进行中"
	case "InReview":
		if t.AwaitingUpstream {
			return "待审核 · " + waiting
		}
		return "待审核"
	case "Done":
		if t.CompletionStale {
			if t.AwaitingUpstream {
				return "成果失效 · " + waiting
			}
			return "成果失效 · 待重验"
		}
		return "已完成"
	default:
		return "未知状态"
	}
}

func LinkFlow(src, dst *FlowTask, threshold string) string {
	if src == nil || dst == nil || src.IsDraft || dst.IsDraft {
		return "idle"
	}
	met := src.State == "Done" || (threshold == "InReview" && src.State == "InReview")
	if !met {
		return "idle"
	}
	if dst.State == "InReview" {
		return "review"
	}
	if dst.State == "Locked" || dst.AwaitingUpstream {
		return "stuck"
	}
	return "flowing"
}

// PreviewGraph overlays draft ops onto base and computes provisional coordinates, module boxes and collapsed links.
func PreviewGraph(base GraphBase, ops []GraphOp, positions map[string]GraphPoint, showEffective bool, effectiveEdges []ProjectEdgeView, editMode bool, memberName func(string) string) GraphPreviewResult {
	nodeMap := make(map[string]FlowTask, len(base.Nodes))
	nodeOrder := make([]string, 0, len(base.Nodes))
	for _, n := range base.Nodes {
		if n.ArchivedAt != nil {
			continue
		}
		nodeMap[n.ID] = FlowTask{ProjectTaskView: cloneTaskView(n)}
		nodeOrder = append(nodeOrder, n.ID)
	}
	edgeMap := map[string]ProjectEdgeView{}
	edgeOrder := make([]string, 0, len(base.ConfiguredEdges))
	srcEdges := base.ConfiguredEdges
	if showEffective && !editMode {
		srcEdges = effectiveEdges
	}
	for _, e := range srcEdges {
		k := EdgeKey(e.FromNodeID, e.ToNodeID)
		if _, ok := edgeMap[k]; !ok {
			edgeOrder = append(edgeOrder, k)
		}
		edgeMap[k] = e
	}
	modMap := make(map[string]ProjectModuleView, len(base.Modules))
	modOrder := make([]string, 0, len(base.Modules))
	for _, m := range base.Modules {
		modMap[m.ID] = cloneModuleView(m)
		modOrder = append(modOrder, m.ID)
	}

	if memberName == nil {
		memberName = func(string) string { return "" }
	}
	for _, op := range ops {
		switch op.Type {
		case "module.add":
			maxOrd := -1
			for _, m := range modMap {
				if m.Order > maxOrd {
					maxOrd = m.Order
				}
			}
			if _, ok := modMap[op.ModuleID]; !ok {
				modOrder = append(modOrder, op.ModuleID)
			}
			modMap[op.ModuleID] = ProjectModuleView{ID: op.ModuleID, Name: op.Name, Leads: []ProjectModuleLead{}, Order: maxOrd + 1}
		case "module.update":
			if m, ok := modMap[op.ModuleID]; ok {
				leads := make([]ProjectModuleLead, len(op.LeadUserIDs))
				for i, uid := range op.LeadUserIDs {
					var name *string
					for _, old := range m.Leads {
						if old.UserID == uid && old.UserName != nil {
							v := *old.UserName
							name = &v
							break
						}
					}
					if name == nil {
						if nm := memberName(uid); nm != "" {
							name = &nm
						}
					}
					leads[i] = ProjectModuleLead{UserID: uid, UserName: name}
				}
				m.Name = op.Name
				m.Leads = leads
				modMap[op.ModuleID] = m
			}
		case "module.remove":
			delete(modMap, op.ModuleID)
			for id, n := range nodeMap {
				if n.ModuleID != nil && *n.ModuleID == op.ModuleID {
					n.ModuleID = nil
					nodeMap[id] = n
				}
			}
		case "module.set":
			if n, ok := nodeMap[op.NodeID]; ok {
				if op.NodeModuleID == nil {
					n.ModuleID = nil
					nodeMap[op.NodeID] = n
				} else if _, mok := modMap[*op.NodeModuleID]; mok {
					v := *op.NodeModuleID
					n.ModuleID = &v
					nodeMap[op.NodeID] = n
				}
			}
		case "node.create", "node.create.due":
			join := "ALL"
			req := false
			if _, ok := nodeMap[op.NodeID]; !ok {
				nodeOrder = append(nodeOrder, op.NodeID)
			}
			nodeMap[op.NodeID] = FlowTask{
				ProjectTaskView: ProjectTaskView{
					ID:                         op.NodeID,
					Title:                      op.Title,
					Description:                op.Description,
					EffectiveJoin:              "ALL",
					ConfiguredJoin:             &join,
					ConfiguredManualReleaseReq: &req,
					Deliverable:                "PullRequest",
					Checklist:                  []TaskChecklistItem{},
					AssigneeIDs:                []string{},
					ViewerIDs:                  []string{},
					DeputyAssigneeIDs:          []string{},
					WorkTotals:                 []TaskWorkTotal{},
					Signoffs:                   []TaskSignoff{},
				},
				IsDraft: true,
			}
		case "node.update":
			if n, ok := nodeMap[op.NodeID]; ok {
				n.Title = op.Title
				n.Description = op.Description
				nodeMap[op.NodeID] = n
			}
		case "checklist.set":
			if n, ok := nodeMap[op.NodeID]; ok {
				checked := map[string]bool{}
				for _, it := range n.Checklist {
					checked[it.ID] = it.Checked
				}
				next := make([]TaskChecklistItem, len(op.Items))
				for i, it := range op.Items {
					next[i] = TaskChecklistItem{ID: it.ID, Text: it.Text, Required: it.Required, Checked: checked[it.ID]}
				}
				n.Checklist = next
				nodeMap[op.NodeID] = n
			}
		case "deliverable.set":
			if n, ok := nodeMap[op.NodeID]; ok {
				n.Deliverable = op.Deliverable
				nodeMap[op.NodeID] = n
			}
		case "milestone.set":
			if n, ok := nodeMap[op.NodeID]; ok {
				n.Milestone = op.Milestone
				nodeMap[op.NodeID] = n
			}
		case "role.set":
			if n, ok := nodeMap[op.NodeID]; ok {
				if op.RoleID == nil {
					n.RoleID = nil
				} else {
					v := *op.RoleID
					n.RoleID = &v
				}
				nodeMap[op.NodeID] = n
			}
		case "gate.update":
			if n, ok := nodeMap[op.NodeID]; ok {
				v := op.Join
				n.ConfiguredJoin = &v
				nodeMap[op.NodeID] = n
			}
		case "gate.manual.update":
			if n, ok := nodeMap[op.NodeID]; ok {
				v := op.Required
				n.ConfiguredManualReleaseReq = &v
				nodeMap[op.NodeID] = n
			}
		case "edge.add":
			_, fok := nodeMap[op.FromNodeID]
			_, tok := nodeMap[op.ToNodeID]
			if fok && tok {
				k := EdgeKey(op.FromNodeID, op.ToNodeID)
				if _, ok := edgeMap[k]; !ok {
					edgeOrder = append(edgeOrder, k)
				}
				edgeMap[k] = ProjectEdgeView{FromNodeID: op.FromNodeID, ToNodeID: op.ToNodeID, Threshold: "Done"}
			}
		case "edge.remove":
			delete(edgeMap, EdgeKey(op.FromNodeID, op.ToNodeID))
		case "edge.threshold.update":
			k := EdgeKey(op.FromNodeID, op.ToNodeID)
			if e, ok := edgeMap[k]; ok {
				e.Threshold = op.Threshold
				edgeMap[k] = e
			}
		}
	}

	// Place unpositioned (0, 0) nodes onto CollabPanel's 3-column provisional grid skipping occupied slots.
	const cols = 3
	const stepX, stepY = 270.0, 150.0
	occupied := map[int]bool{}
	for _, id := range nodeOrder {
		n := nodeMap[id]
		px, py := n.X, n.Y
		hasOverride := false
		if pt, ok := positions[id]; ok {
			px, py = pt.X, pt.Y
			hasOverride = true
		}
		if !hasOverride && px == 0 && py == 0 {
			continue
		}
		left := max(0, int(math.Ceil((px-218)/stepX)))
		right := min(cols-1, int(math.Floor((px+218)/stepX)))
		top := max(0, int(math.Ceil((py-95)/stepY)))
		bottom := min(2*len(nodeOrder), int(math.Floor((py+95)/stepY)))
		for row := top; row <= bottom; row++ {
			for col := left; col <= right; col++ {
				occupied[row*cols+col] = true
			}
		}
	}
	slot := 0
	nodes := make([]FlowTask, 0, len(nodeOrder))
	nodeByID := make(map[string]int, len(nodeOrder))
	for _, id := range nodeOrder {
		n := nodeMap[id]
		if pt, ok := positions[id]; ok {
			n.PosX, n.PosY = pt.X, pt.Y
		} else if n.X == 0 && n.Y == 0 {
			for occupied[slot] {
				slot++
			}
			n.PosX = float64(slot%cols) * stepX
			n.PosY = float64(slot/cols) * stepY
			slot++
		} else {
			n.PosX, n.PosY = n.X, n.Y
		}
		nodeByID[n.ID] = len(nodes)
		nodes = append(nodes, n)
	}

	edges := make([]ProjectEdgeView, 0, len(edgeMap))
	for _, k := range edgeOrder {
		if e, ok := edgeMap[k]; ok {
			if _, fok := nodeByID[e.FromNodeID]; fok {
				if _, tok := nodeByID[e.ToNodeID]; tok {
					edges = append(edges, e)
				}
			}
		}
	}

	mods := make([]ProjectModuleView, 0, len(modMap))
	for _, id := range modOrder {
		if m, ok := modMap[id]; ok {
			mods = append(mods, m)
		}
	}

	// Module rectangles & summaries.
	modRects := map[string]GraphRect{}
	modSums := map[string]ModuleSummary{}
	type bounds struct{ l, t, r, b float64 }
	mb := map[string]bounds{}
	for _, n := range nodes {
		if n.ModuleID == nil {
			continue
		}
		mid := *n.ModuleID
		if _, ok := modMap[mid]; !ok {
			continue
		}
		cur, ok := mb[mid]
		if !ok {
			cur = bounds{n.PosX, n.PosY, n.PosX + GraphCardW, n.PosY + GraphCardH}
		} else {
			cur.l = math.Min(cur.l, n.PosX)
			cur.t = math.Min(cur.t, n.PosY)
			cur.r = math.Max(cur.r, n.PosX+GraphCardW)
			cur.b = math.Max(cur.b, n.PosY+GraphCardH)
		}
		mb[mid] = cur
		sum := modSums[mid]
		sum.Total++
		if !n.IsDraft && n.State == "Done" && !n.CompletionStale && !n.AwaitingUpstream {
			sum.Done++
		}
		if n.State == "InReview" {
			sum.InReview++
		}
		if n.AwaitingUpstream {
			sum.Awaiting++
		}
		if n.State == "Locked" {
			sum.Locked++
		}
		modSums[mid] = sum
	}
	for mid, b := range mb {
		modRects[mid] = GraphRect{
			X: b.l - ModulePadX,
			Y: b.t - ModulePadTop,
			W: b.r - b.l + 2*ModulePadX,
			H: b.b - b.t + ModulePadTop + ModulePadBottom,
		}
	}
	if editMode {
		emptyW := GraphCardW + 2*ModulePadX
		emptyH := GraphCardH + ModulePadTop + ModulePadBottom
		left, top := 0.0, 0.0
		if len(nodes) > 0 {
			left = nodes[0].PosX
			top = nodes[0].PosY + GraphCardH
			for _, n := range nodes[1:] {
				left = math.Min(left, n.PosX)
				top = math.Max(top, n.PosY+GraphCardH)
			}
			top += 80
		}
		emptyIdx := 0
		for _, m := range mods {
			if _, ok := modRects[m.ID]; ok {
				continue
			}
			modRects[m.ID] = GraphRect{X: left + float64(emptyIdx)*(emptyW+40), Y: top, W: emptyW, H: emptyH}
			modSums[m.ID] = ModuleSummary{}
			emptyIdx++
		}
	}

	// Collapsed module links (used when detail == DetailModules).
	endpoint := func(taskID string) string {
		if idx, ok := nodeByID[taskID]; ok && nodes[idx].ModuleID != nil {
			mid := *nodes[idx].ModuleID
			if _, ok := modRects[mid]; ok {
				return "module:" + mid
			}
		}
		return taskID
	}
	direct := make([]ProjectEdgeView, 0, len(edges))
	mergedMap := map[string]*ModuleLink{}
	var mergedOrder []string
	for _, e := range edges {
		s := endpoint(e.FromNodeID)
		t := endpoint(e.ToNodeID)
		if s == t {
			continue
		}
		if s == e.FromNodeID && t == e.ToNodeID {
			direct = append(direct, e)
			continue
		}
		id := "modules:" + s + ":" + t
		ml, ok := mergedMap[id]
		if !ok {
			ml = &ModuleLink{ID: id, Source: s, Target: t}
			mergedMap[id] = ml
			mergedOrder = append(mergedOrder, id)
		}
		ml.Links = append(ml.Links, e)
	}
	merged := make([]ModuleLink, 0, len(mergedOrder))
	for _, id := range mergedOrder {
		merged = append(merged, *mergedMap[id])
	}

	return GraphPreviewResult{
		Nodes:           nodes,
		NodeByID:        nodeByID,
		Edges:           edges,
		Modules:         mods,
		ModuleRects:     modRects,
		ModuleSummaries: modSums,
		DirectEdges:     direct,
		MergedLinks:     merged,
	}
}

func samePtrString(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func sameChecklistInput(a []ChecklistItemInput, b []TaskChecklistItem) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Text != b[i].Text || a[i].Required != b[i].Required {
			return false
		}
	}
	return true
}

func sameChecklistView(a, b []TaskChecklistItem) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Text != b[i].Text || a[i].Required != b[i].Required {
			return false
		}
	}
	return true
}

func sameLeadIDs(a []string, b []ProjectModuleLead) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i].UserID {
			return false
		}
	}
	return true
}

func sameModuleLeads(a, b []ProjectModuleLead) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].UserID != b[i].UserID {
			return false
		}
	}
	return true
}

// IsGraphStale reports whether remote diverged from the session's structure/layout/timezone/node-version baseline.
func IsGraphStale(sess *GraphSession, remote *ProjectProjection) bool {
	if sess == nil || remote == nil {
		return false
	}
	if sess.Base.GraphRevision != remote.GraphRevision || sess.Base.ArchiveRevision != remote.ArchiveRevision {
		return true
	}
	if sess.LayoutBase != nil && sess.MoveCount() > 0 && sess.LayoutBase.LayoutRevision != remote.LayoutRevision {
		return true
	}
	remoteVer := make(map[string]Int64, len(remote.Nodes))
	for _, n := range remote.Nodes {
		remoteVer[n.ID] = n.Version
	}
	for _, op := range sess.Operations() {
		if (op.Type == "gate.time.update" || op.Type == "node.create.due") && op.ExpectedTimeZone != remote.TimeZone {
			return true
		}
		if op.Type == "gate.update" || op.Type == "gate.time.update" || op.Type == "gate.manual.update" {
			if v, ok := remoteVer[op.NodeID]; ok && v != op.ExpectedVersion {
				return true
			}
		}
	}
	return false
}

type GraphConflictPlan struct {
	LocalDiff             []string
	RemoteDiff            []string
	Operations            []GraphOp
	RemovedThresholdEdits []ProjectEdgeView
	ResetOpeningEdits     []string
	ResetInitialDue       []string
	ResetDescriptionLinks []string
	ArchivedEdits         []string
}

func describeGraphChanges(base GraphBase, nodes []ProjectTaskView, edges []ProjectEdgeView, modules []ProjectModuleView, openEdits map[string]GraphOp, posOverride map[string]GraphPoint) []string {
	var out []string
	oldMods := map[string]ProjectModuleView{}
	for _, m := range base.Modules {
		oldMods[m.ID] = m
	}
	newMods := map[string]ProjectModuleView{}
	modNames := map[string]string{}
	for _, m := range base.Modules {
		modNames[m.ID] = m.Name
	}
	for _, m := range modules {
		newMods[m.ID] = m
		modNames[m.ID] = m.Name
	}
	for _, m := range modules {
		if _, ok := oldMods[m.ID]; !ok {
			out = append(out, "新增模块："+m.Name)
		}
	}
	for _, m := range base.Modules {
		if _, ok := newMods[m.ID]; !ok {
			out = append(out, "删除模块："+m.Name+"（其中任务保留）")
		}
	}
	for _, m := range modules {
		if old, ok := oldMods[m.ID]; ok {
			if old.Name != m.Name {
				out = append(out, fmt.Sprintf("模块改名：%s → %s", old.Name, m.Name))
			}
			if !sameModuleLeads(old.Leads, m.Leads) {
				out = append(out, "模块负责人："+m.Name)
			}
		}
	}
	oldNodes := map[string]ProjectTaskView{}
	names := map[string]string{}
	for _, n := range base.Nodes {
		oldNodes[n.ID] = n
		names[n.ID] = n.Title
	}
	for _, n := range nodes {
		names[n.ID] = n.Title
	}
	for _, n := range nodes {
		if _, ok := oldNodes[n.ID]; !ok {
			out = append(out, "新增节点："+n.Title)
		}
	}
	oldEdges := map[string]string{}
	for _, e := range base.ConfiguredEdges {
		oldEdges[EdgeKey(e.FromNodeID, e.ToNodeID)] = e.Threshold
	}
	newEdges := map[string]string{}
	for _, e := range edges {
		newEdges[EdgeKey(e.FromNodeID, e.ToNodeID)] = e.Threshold
	}
	linkLabel := func(from, to string) string {
		fn, tn := names[from], names[to]
		if fn == "" {
			fn = from
		}
		if tn == "" {
			tn = to
		}
		return fn + " → " + tn
	}
	for _, e := range edges {
		if _, ok := oldEdges[EdgeKey(e.FromNodeID, e.ToNodeID)]; !ok {
			out = append(out, "新增连线："+linkLabel(e.FromNodeID, e.ToNodeID))
		}
	}
	for _, e := range base.ConfiguredEdges {
		if _, ok := newEdges[EdgeKey(e.FromNodeID, e.ToNodeID)]; !ok {
			out = append(out, "删除连线："+linkLabel(e.FromNodeID, e.ToNodeID))
		}
	}
	for _, e := range edges {
		if ot, ok := oldEdges[EdgeKey(e.FromNodeID, e.ToNodeID)]; ok && ot != e.Threshold {
			out = append(out, fmt.Sprintf("依赖阈值：%s · %s", linkLabel(e.FromNodeID, e.ToNodeID), ThresholdText(e.Threshold)))
		}
	}
	for _, n := range nodes {
		old, existed := oldNodes[n.ID]
		if pt, ok := posOverride[n.ID]; ok && existed && (old.X != pt.X || old.Y != pt.Y) {
			out = append(out, fmt.Sprintf("移动 %s：(%.0f, %.0f) → (%.0f, %.0f)", n.Title, old.X, old.Y, pt.X, pt.Y))
		} else if existed && (old.X != n.X || old.Y != n.Y) && posOverride == nil {
			out = append(out, fmt.Sprintf("移动 %s：(%.0f, %.0f) → (%.0f, %.0f)", n.Title, old.X, old.Y, n.X, n.Y))
		}
		if !existed {
			continue
		}
		if old.Title != n.Title {
			out = append(out, fmt.Sprintf("重命名：%s → %s", old.Title, n.Title))
		}
		if old.Description != n.Description {
			out = append(out, "修改描述："+n.Title)
		}
		if old.Milestone != n.Milestone {
			lbl := "任务"
			if n.Milestone {
				lbl = "里程碑"
			}
			out = append(out, "节点类型："+n.Title+" · "+lbl)
		}
		if !samePtrString(old.RoleID, n.RoleID) {
			out = append(out, "绑定角色："+n.Title)
		}
		if !samePtrString(old.ModuleID, n.ModuleID) {
			mn := "不属于模块"
			if n.ModuleID != nil {
				mn = modNames[*n.ModuleID]
			}
			out = append(out, "所属模块："+n.Title+" · "+mn)
		}
		if old.Deliverable != n.Deliverable {
			out = append(out, "交付要求："+n.Title+" · "+DeliverableText(n.Deliverable))
		}
		if !sameChecklistView(old.Checklist, n.Checklist) {
			out = append(out, fmt.Sprintf("检查清单：%s · %d 项", n.Title, len(n.Checklist)))
		}
		oldJoin := "ALL"
		if old.ConfiguredJoin != nil {
			oldJoin = *old.ConfiguredJoin
		}
		if n.ConfiguredJoin != nil && oldJoin != *n.ConfiguredJoin {
			out = append(out, "汇合条件："+n.Title+" · "+JoinText(*n.ConfiguredJoin))
		}
		oldReq := old.ConfiguredManualReleaseReq != nil && *old.ConfiguredManualReleaseReq
		newReq := n.ConfiguredManualReleaseReq != nil && *n.ConfiguredManualReleaseReq
		if oldReq != newReq {
			lbl := "不需要"
			if newReq {
				lbl = "需要"
			}
			out = append(out, "手动放行："+n.Title+" · "+lbl)
		}
		if oe, ok := openEdits[n.ID]; ok {
			val := "未设置"
			if oe.LocalOpenAt != nil && *oe.LocalOpenAt != "" {
				val = *oe.LocalOpenAt + " " + oe.ExpectedTimeZone
			}
			out = append(out, "开放时间："+n.Title+" · "+val)
		} else if openEdits == nil && !samePtrString(old.ConfiguredOpenAt, n.ConfiguredOpenAt) {
			out = append(out, "开放时间已变更："+n.Title)
		}
	}
	return out
}

// CompareAndRebaseGraph builds local/remote human-readable diffs and computes legal rebased ops against remote.
func CompareAndRebaseGraph(sess *GraphSession, remote *ProjectProjection) GraphConflictPlan {
	plan := GraphConflictPlan{}
	if sess == nil || remote == nil {
		return plan
	}
	ops := sess.Operations()
	openEdits := map[string]GraphOp{}
	for _, op := range ops {
		if op.Type == "gate.time.update" {
			openEdits[op.NodeID] = op
		}
	}
	localPrev := PreviewGraph(sess.Base, ops, sess.Positions, false, nil, true, nil)
	localNodes := make([]ProjectTaskView, len(localPrev.Nodes))
	for i, n := range localPrev.Nodes {
		localNodes[i] = n.ProjectTaskView
	}
	plan.LocalDiff = describeGraphChanges(sess.Base, localNodes, localPrev.Edges, localPrev.Modules, openEdits, sess.Positions)

	original := sess.Base
	if len(ops) == 0 && sess.LayoutBase != nil {
		original = *sess.LayoutBase
	}
	plan.RemoteDiff = describeGraphChanges(original, remote.Nodes, remote.ConfiguredEdges, remote.Modules, nil, nil)

	// Filter operations touching archived tasks on remote.
	archivedTitles := map[string]string{}
	for _, n := range remote.Nodes {
		if n.ArchivedAt != nil {
			archivedTitles[n.ID] = n.Title
		}
	}
	archSet := map[string]bool{}
	kept := make([]GraphOp, 0, len(ops))
	for _, op := range ops {
		writable := true
		var ids []string
		switch op.Type {
		case "edge.add", "edge.remove", "edge.threshold.update":
			ids = []string{op.FromNodeID, op.ToNodeID}
		case "module.add", "module.update", "module.remove":
		default:
			ids = []string{op.NodeID}
		}
		for _, id := range ids {
			if t, ok := archivedTitles[id]; ok {
				if !archSet[t] {
					archSet[t] = true
					plan.ArchivedEdits = append(plan.ArchivedEdits, t)
				}
				writable = false
			}
		}
		if writable {
			kept = append(kept, op)
		}
	}
	for id, title := range archivedTitles {
		if _, hasMove := sess.Positions[id]; hasMove && !archSet[title] {
			archSet[title] = true
			plan.ArchivedEdits = append(plan.ArchivedEdits, title)
		}
	}

	var rebased []GraphOp
	for _, op := range kept {
		if op.Type == "node.create" {
			rebased = append(rebased, op.Clone())
		} else if op.Type == "node.create.due" {
			if op.ExpectedTimeZone == remote.TimeZone {
				rebased = append(rebased, op.Clone())
			} else {
				plan.ResetInitialDue = append(plan.ResetInitialDue, op.Title)
				rebased = append(rebased, GraphOp{Type: "node.create", NodeID: op.NodeID, Title: op.Title, Description: op.Description})
			}
		}
	}

	local := PreviewGraph(sess.Base, kept, nil, false, nil, true, nil)
	localModIDs := map[string]bool{}
	for _, m := range local.Modules {
		localModIDs[m.ID] = true
	}
	baseMods := map[string]ProjectModuleView{}
	for _, m := range sess.Base.Modules {
		baseMods[m.ID] = m
	}
	remoteMods := map[string]ProjectModuleView{}
	for _, m := range remote.Modules {
		remoteMods[m.ID] = m
	}
	removedMods := map[string]bool{}
	for _, op := range kept {
		if op.Type == "module.remove" {
			removedMods[op.ModuleID] = true
		}
	}
	for id := range removedMods {
		if _, ok := remoteMods[id]; ok {
			rebased = append(rebased, GraphOp{Type: "module.remove", ModuleID: id})
		}
	}
	draftMods := map[string]bool{}
	for _, op := range kept {
		if op.Type == "module.add" {
			if _, inRemote := remoteMods[op.ModuleID]; !inRemote && localModIDs[op.ModuleID] {
				draftMods[op.ModuleID] = true
				rebased = append(rebased, op.Clone())
			}
		}
	}

	baseEdges := map[string]string{}
	for _, e := range sess.Base.ConfiguredEdges {
		baseEdges[EdgeKey(e.FromNodeID, e.ToNodeID)] = e.Threshold
	}
	remoteEdges := map[string]string{}
	for _, e := range remote.ConfiguredEdges {
		remoteEdges[EdgeKey(e.FromNodeID, e.ToNodeID)] = e.Threshold
	}
	localEdgeMap := map[string]ProjectEdgeView{}
	for _, e := range local.Edges {
		localEdgeMap[EdgeKey(e.FromNodeID, e.ToNodeID)] = e
	}
	var touchedOrder []string
	touched := map[string]ProjectEdgeView{}
	for _, op := range kept {
		if op.Type == "edge.add" || op.Type == "edge.remove" || op.Type == "edge.threshold.update" {
			k := EdgeKey(op.FromNodeID, op.ToNodeID)
			if _, ok := touched[k]; !ok {
				touchedOrder = append(touchedOrder, k)
			}
			touched[k] = ProjectEdgeView{FromNodeID: op.FromNodeID, ToNodeID: op.ToNodeID}
		}
	}
	var additions []GraphOp
	for _, k := range touchedOrder {
		ep := touched[k]
		le, hasLocal := localEdgeMap[k]
		orig, hasOrig := baseEdges[k]
		cur, hasCur := remoteEdges[k]
		if hasLocal && hasOrig && orig == le.Threshold {
			continue
		}
		if hasLocal && hasCur && cur == le.Threshold {
			continue
		}
		if !hasLocal && !hasOrig {
			continue
		}
		if !hasLocal && !hasCur {
			continue
		}
		if hasLocal && hasOrig && !hasCur {
			plan.RemovedThresholdEdits = append(plan.RemovedThresholdEdits, le)
			continue
		}
		if !hasLocal {
			rebased = append(rebased, GraphOp{Type: "edge.remove", FromNodeID: ep.FromNodeID, ToNodeID: ep.ToNodeID})
		} else {
			if !hasCur {
				additions = append(additions, GraphOp{Type: "edge.add", FromNodeID: ep.FromNodeID, ToNodeID: ep.ToNodeID})
			}
			if hasCur || le.Threshold != "Done" {
				additions = append(additions, GraphOp{Type: "edge.threshold.update", FromNodeID: ep.FromNodeID, ToNodeID: ep.ToNodeID, Threshold: le.Threshold})
			}
		}
	}

	baseNodes := map[string]ProjectTaskView{}
	for _, n := range sess.Base.Nodes {
		baseNodes[n.ID] = n
	}
	remoteNodes := map[string]ProjectTaskView{}
	for _, n := range remote.Nodes {
		remoteNodes[n.ID] = n
	}
	localNodeMap := map[string]FlowTask{}
	for _, n := range local.Nodes {
		localNodeMap[n.ID] = n
	}

	// Detail edits (merge title/description independently per field).
	latestDetail := map[string]GraphOp{}
	var detailOrder []string
	for _, op := range kept {
		if op.Type == "node.update" {
			if _, ok := latestDetail[op.NodeID]; !ok {
				detailOrder = append(detailOrder, op.NodeID)
			}
			latestDetail[op.NodeID] = op
		}
	}
	for _, nid := range detailOrder {
		op := latestDetail[nid]
		orig, hasOrig := baseNodes[nid]
		cur, hasCur := remoteNodes[nid]
		if !hasCur {
			if !hasOrig {
				rebased = append(rebased, op.Clone())
			}
			continue
		}
		title, desc := op.Title, op.Description
		if hasOrig && op.Title == orig.Title {
			title = cur.Title
		}
		if hasOrig && op.Description == orig.Description {
			desc = cur.Description
		}
		for _, edit := range kept {
			if edit.Type == "node.update" && edit.NodeID == nid && (edit.Mentions != nil || edit.AttachmentIDs != nil) {
				plan.ResetDescriptionLinks = append(plan.ResetDescriptionLinks, nid)
				break
			}
		}
		if title != cur.Title || desc != cur.Description {
			rebased = append(rebased, GraphOp{Type: "node.update", NodeID: nid, Title: title, Description: desc})
		}
	}

	// Checklists.
	latestCL := map[string]GraphOp{}
	var clOrder []string
	for _, op := range kept {
		if op.Type == "checklist.set" {
			if _, ok := latestCL[op.NodeID]; !ok {
				clOrder = append(clOrder, op.NodeID)
			}
			latestCL[op.NodeID] = op
		}
	}
	for _, nid := range clOrder {
		op := latestCL[nid]
		orig, hasOrig := baseNodes[nid]
		cur, hasCur := remoteNodes[nid]
		if !hasCur {
			if !hasOrig {
				rebased = append(rebased, op.Clone())
			}
			continue
		}
		if hasOrig && sameChecklistInput(op.Items, orig.Checklist) {
			continue
		}
		if !sameChecklistInput(op.Items, cur.Checklist) {
			rebased = append(rebased, op.Clone())
		}
	}

	// Deliverables.
	latestDeliv := map[string]GraphOp{}
	for _, op := range kept {
		if op.Type == "deliverable.set" {
			latestDeliv[op.NodeID] = op
		}
	}
	for nid, op := range latestDeliv {
		orig, hasOrig := baseNodes[nid]
		cur, hasCur := remoteNodes[nid]
		if !hasCur {
			if !hasOrig {
				rebased = append(rebased, op.Clone())
			}
			continue
		}
		od := "PullRequest"
		if hasOrig && orig.Deliverable != "" {
			od = orig.Deliverable
		}
		if op.Deliverable != od && op.Deliverable != cur.Deliverable {
			rebased = append(rebased, op.Clone())
		}
	}

	// Milestones.
	latestMS := map[string]GraphOp{}
	for _, op := range kept {
		if op.Type == "milestone.set" {
			latestMS[op.NodeID] = op
		}
	}
	for nid, op := range latestMS {
		orig, hasOrig := baseNodes[nid]
		cur, hasCur := remoteNodes[nid]
		if !hasCur {
			if !hasOrig {
				rebased = append(rebased, op.Clone())
			}
			continue
		}
		if op.Milestone != orig.Milestone && op.Milestone != cur.Milestone {
			rebased = append(rebased, op.Clone())
		}
	}

	// Roles.
	latestRole := map[string]GraphOp{}
	for _, op := range kept {
		if op.Type == "role.set" {
			latestRole[op.NodeID] = op
		}
	}
	for nid, op := range latestRole {
		orig, hasOrig := baseNodes[nid]
		cur, hasCur := remoteNodes[nid]
		if !hasCur {
			if !hasOrig {
				rebased = append(rebased, op.Clone())
			}
			continue
		}
		if !samePtrString(op.RoleID, orig.RoleID) && !samePtrString(op.RoleID, cur.RoleID) {
			rebased = append(rebased, op.Clone())
		}
	}

	// Module updates.
	latestModUp := map[string]GraphOp{}
	for _, op := range kept {
		if op.Type == "module.update" {
			latestModUp[op.ModuleID] = op
		}
	}
	for mid, op := range latestModUp {
		if removedMods[mid] {
			continue
		}
		if draftMods[mid] {
			rebased = append(rebased, op.Clone())
			continue
		}
		orig, hasOrig := baseMods[mid]
		cur, hasCur := remoteMods[mid]
		if !hasOrig || !hasCur {
			continue
		}
		name := op.Name
		if op.Name == orig.Name {
			name = cur.Name
		}
		leads := op.LeadUserIDs
		if sameLeadIDs(op.LeadUserIDs, orig.Leads) {
			leads = make([]string, len(cur.Leads))
			for i, l := range cur.Leads {
				leads[i] = l.UserID
			}
		}
		if name != cur.Name || !sameLeadIDs(leads, cur.Leads) {
			rebased = append(rebased, GraphOp{Type: "module.update", ModuleID: mid, Name: name, LeadUserIDs: leads})
		}
	}

	// Module groupings.
	seenGroup := map[string]bool{}
	for _, op := range kept {
		if op.Type != "module.set" || seenGroup[op.NodeID] {
			continue
		}
		seenGroup[op.NodeID] = true
		ln := localNodeMap[op.NodeID]
		mid := ln.ModuleID
		if mid != nil && !draftMods[*mid] {
			if _, ok := remoteMods[*mid]; !ok {
				continue
			}
		}
		orig, hasOrig := baseNodes[op.NodeID]
		cur, hasCur := remoteNodes[op.NodeID]
		if !hasCur {
			if !hasOrig && mid != nil {
				v := *mid
				rebased = append(rebased, GraphOp{Type: "module.set", NodeID: op.NodeID, NodeModuleID: &v})
			}
			continue
		}
		if !samePtrString(mid, orig.ModuleID) && !samePtrString(mid, cur.ModuleID) {
			var copyPtr *string
			if mid != nil {
				v := *mid
				copyPtr = &v
			}
			rebased = append(rebased, GraphOp{Type: "module.set", NodeID: op.NodeID, NodeModuleID: copyPtr})
		}
	}

	// Gate join / manual release.
	for _, n := range local.Nodes {
		orig, hasOrig := baseNodes[n.ID]
		cur, hasCur := remoteNodes[n.ID]
		ver := Int64(0)
		if hasCur {
			ver = cur.Version
		}
		oj := "ALL"
		if hasOrig && orig.ConfiguredJoin != nil {
			oj = *orig.ConfiguredJoin
		}
		cj := "ALL"
		if hasCur && cur.ConfiguredJoin != nil {
			cj = *cur.ConfiguredJoin
		}
		if n.ConfiguredJoin != nil && *n.ConfiguredJoin != oj && *n.ConfiguredJoin != cj {
			rebased = append(rebased, GraphOp{Type: "gate.update", NodeID: n.ID, ExpectedVersion: ver, Join: *n.ConfiguredJoin})
		}
		or := hasOrig && orig.ConfiguredManualReleaseReq != nil && *orig.ConfiguredManualReleaseReq
		cr := hasCur && cur.ConfiguredManualReleaseReq != nil && *cur.ConfiguredManualReleaseReq
		nr := n.ConfiguredManualReleaseReq != nil && *n.ConfiguredManualReleaseReq
		if n.ConfiguredManualReleaseReq != nil && nr != or && nr != cr {
			rebased = append(rebased, GraphOp{Type: "gate.manual.update", NodeID: n.ID, ExpectedVersion: ver, Required: nr})
		}
	}

	// Opening times (check timezone).
	for _, oe := range openEdits {
		cur, hasCur := remoteNodes[oe.NodeID]
		if oe.LocalOpenAt != nil && *oe.LocalOpenAt != "" && oe.ExpectedTimeZone != remote.TimeZone {
			plan.ResetOpeningEdits = append(plan.ResetOpeningEdits, oe.NodeID)
			continue
		}
		if hasCur {
			cp := oe.Clone()
			cp.ExpectedVersion = cur.Version
			cp.ExpectedTimeZone = remote.TimeZone
			rebased = append(rebased, cp)
		} else if _, hasOrig := baseNodes[oe.NodeID]; !hasOrig {
			cp := oe.Clone()
			cp.ExpectedVersion = 0
			cp.ExpectedTimeZone = remote.TimeZone
			rebased = append(rebased, cp)
		}
	}

	plan.Operations = append(rebased, additions...)
	return plan
}

// RebaseSession returns a brand-new GraphSession rooted at remote with surviving rebased ops & positions.
func RebaseSession(sess *GraphSession, remote *ProjectProjection, plan GraphConflictPlan) *GraphSession {
	next := NewGraphSession(remote)
	for _, op := range plan.Operations {
		next.AddOps(op)
	}
	valid := map[string]bool{}
	for _, n := range remote.Nodes {
		if n.ArchivedAt == nil {
			valid[n.ID] = true
		}
	}
	for _, op := range plan.Operations {
		if isCreateOp(op) {
			valid[op.NodeID] = true
		}
	}
	keptPos := map[string]GraphPoint{}
	for id, pt := range sess.Positions {
		if valid[id] {
			keptPos[id] = pt
		}
	}
	if len(keptPos) > 0 {
		b := CaptureGraphBase(remote)
		next.LayoutBase = &b
		next.Positions = keptPos
		next.Version++
	}
	return next
}

// StripLeadingZeroTrim trims trailing whitespace and parses a compact decimal helper for UI inputs.
func ParseGraphCoord(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	var v float64
	_, err := fmt.Sscanf(s, "%f", &v)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

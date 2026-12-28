package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

const (
	cvMinZoom = 0.15
	cvMaxZoom = 2.00
)

type canvasGestureKind uint8

const (
	cvGestureNone canvasGestureKind = iota
	cvGesturePan
	cvGestureMarquee
	cvGestureDragNodes
	cvGestureDragModule
	cvGestureConnect
)

type canvasHitKind uint8

const (
	cvHitNone canvasHitKind = iota
	cvHitNode
	cvHitModule
	cvHitEdge
)

type canvasCtxHit struct {
	kind   canvasHitKind
	id     string // nodeID, moduleID, or EdgeKey
	fromID string
	toID   string
	gx, gy float64
}

type canvasPendingCmd struct {
	stepKind       string // "layout-existing" | "patch" | "layout-created"
	cmdType        string
	idempotencyKey string
	payload        any
	savedMoves     []collab.NodePosition
	unknown        bool
}

type canvasEdgeGeom struct {
	fromID, toID string
	key          string
	threshold    string
	flow         string
	pts          [][2]float64 // orthogonal polyline in graph coordinates
	minX, minY   float64
	maxX, maxY   float64
	midX, midY   float64
	isModule     bool
	modLabel     string
}

type canvasCacheKey struct {
	projID      string
	seq         collab.Int64
	graphRev    collab.Int64
	layoutRev   collab.Int64
	editorPtr   *collab.GraphSession
	editorVer   uint64
	showEff     bool
	editMode    bool
	detail      collab.DetailLevel
	stale       bool
	membersLen  int
	archRev     collab.Int64
	tz          string
	emptyModOff int
}

type canvasChecklistDraft struct {
	nodeID string
	items  []collab.ChecklistItemInput
}

type collabCanvasState struct {
	// Camera (graph coordinates of viewport top-left + zoom factor).
	panX         float64
	panY         float64
	zoom         float64
	detail       collab.DetailLevel
	fittedProjID string
	lastX        float32
	lastY        float32
	lastW        float32
	lastH        float32

	// Selection (separate from server projection and draft).
	selectedID   string
	selectedSet  map[string]bool
	selectedEdge string // EdgeKey
	focusNodeID  string

	// Draft & editor UI state.
	editor          *collab.GraphSession
	nodeEditMode    bool
	boxSelectMode   bool
	pickingModuleID string
	inspectorKind   string // "" | "add" | "details" | "checklist" | "join" | "schedule" | "modules"
	inspectorNodeID string
	addAt           *collab.GraphPoint
	justConnected   *collab.ProjectEdgeView
	copied          *collab.CopiedTask

	// Inspector form buffers.
	formTitle     string
	formDesc      string
	formDue       string
	formOpenAt    string
	nodeNote      *canvasNote
	nodeUploads   uploadQueues
	draftFiles    map[string]collab.AttachmentView
	modNewName    string
	modRenameID   string
	modRenameText string
	clDraft       canvasChecklistDraft
	clNewText     string
	clNewReq      bool

	// Active pointer gesture.
	gesture       canvasGestureKind
	spaceHeld     bool
	dragStartLX   float32
	dragStartLY   float32
	dragCurLX     float32
	dragCurLY     float32
	panStartX     float64
	panStartY     float64
	grabGX        float64
	grabGY        float64
	grabID        string
	grabStarts    map[string]collab.GraphPoint
	livePositions map[string]collab.GraphPoint
	guides        []collab.GraphGuide
	connectFromID string
	connectGX     float64
	connectGY     float64
	hoverPortNode string
	ctxHit        canvasCtxHit

	// Save / retry state.
	saveBusy   bool
	notice     string
	errText    string
	pendingCmd *canvasPendingCmd

	// Render cache (avoids recomputing layout/edges during pure pan/zoom frames).
	cacheValid   bool
	cacheKey     canvasCacheKey
	preview      collab.GraphPreviewResult
	edgeGeoms    []canvasEdgeGeom
	statusText   map[string]string
	detailText   map[string]string
	leadText     map[string]string
	moduleCounts map[string]string
	descText     map[string]string
	nodeTitle    map[string]string
}

func (cs *collabCanvasState) reset() {
	*cs = collabCanvasState{
		zoom:        1.0,
		detail:      collab.DetailTasks,
		selectedSet: map[string]bool{},
	}
}

func (cs *collabCanvasState) ensureInit() {
	if cs.zoom <= 0 {
		cs.zoom = 1.0
		cs.detail = collab.DetailTasks
	}
	if cs.selectedSet == nil {
		cs.selectedSet = map[string]bool{}
	}
}

func (cs *collabCanvasState) invalidateCache() { cs.cacheValid = false }

func (cs *collabCanvasState) localToGraph(lx, ly float32) (float64, float64) {
	return cs.panX + float64(lx)/cs.zoom, cs.panY + float64(ly)/cs.zoom
}

func (cs *collabCanvasState) graphToLocal(gx, gy float64) (float32, float32) {
	return float32((gx - cs.panX) * cs.zoom), float32((gy - cs.panY) * cs.zoom)
}

func (cs *collabCanvasState) selectSingle(id string) {
	cs.ensureInit()
	clear(cs.selectedSet)
	if id != "" {
		cs.selectedSet[id] = true
		cs.focusNodeID = id
	}
	cs.selectedID = id
	cs.selectedEdge = ""
}

func (cs *collabCanvasState) toggleSelect(id string) {
	cs.ensureInit()
	if id == "" {
		return
	}
	if cs.selectedSet[id] {
		delete(cs.selectedSet, id)
		if cs.selectedID == id {
			cs.selectedID = ""
			for k := range cs.selectedSet {
				cs.selectedID = k
				break
			}
		}
	} else {
		cs.selectedSet[id] = true
		cs.selectedID = id
		cs.focusNodeID = id
	}
	cs.selectedEdge = ""
}

func (cs *collabCanvasState) zoomAt(lx, ly float32, factor float64, hasModules bool) {
	oldZoom := cs.zoom
	newZoom := math.Max(cvMinZoom, math.Min(cvMaxZoom, oldZoom*factor))
	if newZoom == oldZoom {
		return
	}
	gx := cs.panX + float64(lx)/oldZoom
	gy := cs.panY + float64(ly)/oldZoom
	cs.zoom = newZoom
	cs.panX = gx - float64(lx)/newZoom
	cs.panY = gy - float64(ly)/newZoom
	nextDetail := collab.NextDetailLevel(newZoom, cs.detail, hasModules)
	if nextDetail != cs.detail {
		cs.detail = nextDetail
		cs.cacheValid = false
	}
}

func (cs *collabCanvasState) setZoomCentered(target float64, hasModules bool) {
	w, h := cs.lastW, cs.lastH
	if w <= 0 {
		w = 800
	}
	if h <= 0 {
		h = 500
	}
	cs.zoomAt(w/2, h/2, target/cs.zoom, hasModules)
}

func (cs *collabCanvasState) fitView(vw, vh float32, hasModules bool) {
	if vw <= 0 || vh <= 0 || len(cs.preview.Nodes) == 0 {
		return
	}
	minX, minY := cs.preview.Nodes[0].PosX, cs.preview.Nodes[0].PosY
	maxX, maxY := minX+collab.GraphCardW, minY+collab.GraphCardH
	for _, n := range cs.preview.Nodes[1:] {
		if n.PosX < minX {
			minX = n.PosX
		}
		if n.PosY < minY {
			minY = n.PosY
		}
		if n.PosX+collab.GraphCardW > maxX {
			maxX = n.PosX + collab.GraphCardW
		}
		if n.PosY+collab.GraphCardH > maxY {
			maxY = n.PosY + collab.GraphCardH
		}
	}
	for _, mr := range cs.preview.ModuleRects {
		minX = math.Min(minX, mr.X)
		minY = math.Min(minY, mr.Y)
		maxX = math.Max(maxX, mr.X+mr.W)
		maxY = math.Max(maxY, mr.Y+mr.H)
	}
	pad := 48.0
	bw := math.Max(1, maxX-minX+2*pad)
	bh := math.Max(1, maxY-minY+2*pad)
	zx := float64(vw) / bw
	zy := float64(vh) / bh
	z := math.Min(zx, zy)
	z = math.Max(cvMinZoom, math.Min(1.1, z))
	cs.zoom = z
	cx := (minX + maxX) / 2
	cy := (minY + maxY) / 2
	cs.panX = cx - float64(vw)/(2*z)
	cs.panY = cy - float64(vh)/(2*z)
	nextDetail := collab.NextDetailLevel(z, cs.detail, hasModules)
	if nextDetail != cs.detail {
		cs.detail = nextDetail
		cs.cacheValid = false
	}
}

func (cs *collabCanvasState) ensureNodeVisible(nodeID string) {
	idx, ok := cs.preview.NodeByID[nodeID]
	if !ok || cs.lastW <= 0 || cs.lastH <= 0 {
		return
	}
	n := cs.preview.Nodes[idx]
	margin := 36.0
	vx0 := cs.panX + margin/cs.zoom
	vy0 := cs.panY + margin/cs.zoom
	vx1 := cs.panX + (float64(cs.lastW)-margin)/cs.zoom
	vy1 := cs.panY + (float64(cs.lastH)-margin)/cs.zoom
	if n.PosX < vx0 {
		cs.panX = n.PosX - margin/cs.zoom
	} else if n.PosX+collab.GraphCardW > vx1 {
		cs.panX = n.PosX + collab.GraphCardW - (float64(cs.lastW)-margin)/cs.zoom
	}
	if n.PosY < vy0 {
		cs.panY = n.PosY - margin/cs.zoom
	} else if n.PosY+collab.GraphCardH > vy1 {
		cs.panY = n.PosY + collab.GraphCardH - (float64(cs.lastH)-margin)/cs.zoom
	}
}

func orthogonalEdgePts(sx, sy, tx, ty float64) [][2]float64 {
	if tx >= sx+28 {
		mx := (sx + tx) / 2
		return [][2]float64{{sx, sy}, {mx, sy}, {mx, ty}, {tx, ty}}
	}
	// Back-edge routes around neatly in 5 orthogonal segments.
	padX := 28.0
	midY := (sy + ty) / 2
	if math.Abs(sy-ty) < collab.GraphCardH+20 {
		midY = math.Max(sy, ty) + collab.GraphCardH/2 + 26
	}
	return [][2]float64{{sx, sy}, {sx + padX, sy}, {sx + padX, midY}, {tx - padX, midY}, {tx - padX, ty}, {tx, ty}}
}

func buildEdgeGeom(key, fromID, toID, threshold, flow string, sx, sy, tx, ty float64, isMod bool, label string) canvasEdgeGeom {
	pts := orthogonalEdgePts(sx, sy, tx, ty)
	minX, minY := pts[0][0], pts[0][1]
	maxX, maxY := minX, minY
	for _, pt := range pts[1:] {
		if pt[0] < minX {
			minX = pt[0]
		}
		if pt[1] < minY {
			minY = pt[1]
		}
		if pt[0] > maxX {
			maxX = pt[0]
		}
		if pt[1] > maxY {
			maxY = pt[1]
		}
	}
	mid := pts[len(pts)/2]
	if len(pts) == 4 {
		mid = [2]float64{pts[1][0], (pts[1][1] + pts[2][1]) / 2}
	} else if len(pts) == 6 {
		mid = [2]float64{(pts[2][0] + pts[3][0]) / 2, pts[2][1]}
	}
	return canvasEdgeGeom{
		fromID: fromID, toID: toID, key: key, threshold: threshold, flow: flow,
		pts: pts, minX: minX, minY: minY, maxX: maxX, maxY: maxY,
		midX: mid[0], midY: mid[1], isModule: isMod, modLabel: label,
	}
}

func truncateRunes(s string, maxR int) string {
	r := []rune(s)
	if len(r) <= maxR {
		return s
	}
	return string(r[:maxR-1]) + "…"
}

func (cs *collabCanvasState) ensureCache(proj *collab.ProjectProjection, showEffective bool) bool {
	cs.ensureInit()
	stale := cs.editor != nil && collab.IsGraphStale(cs.editor, proj)
	editMode := cs.editor != nil
	var edVer uint64
	if cs.editor != nil {
		edVer = cs.editor.Version
	}
	key := canvasCacheKey{
		projID: proj.ProjectID, seq: proj.Seq, graphRev: proj.GraphRevision, layoutRev: proj.LayoutRevision,
		editorPtr: cs.editor, editorVer: edVer, showEff: showEffective, editMode: editMode,
		detail: cs.detail, stale: stale, membersLen: len(proj.AssignableMembers), archRev: proj.ArchiveRevision,
		tz: proj.TimeZone,
	}
	if cs.cacheValid && cs.cacheKey == key && cs.livePositions == nil {
		return stale
	}
	members := make(map[string]string, len(proj.AssignableMembers))
	for _, m := range proj.AssignableMembers {
		members[m.UserID] = m.UserName
	}
	memberName := func(uid string) string { return members[uid] }
	var base collab.GraphBase
	var ops []collab.GraphOp
	var pos map[string]collab.GraphPoint
	if cs.editor != nil {
		if stale {
			base = cs.editor.Base
		} else {
			base = collab.CaptureGraphBase(proj)
		}
		ops = cs.editor.Operations()
		if cs.livePositions != nil {
			pos = cs.livePositions
		} else {
			pos = cs.editor.Positions
		}
	} else {
		base = collab.CaptureGraphBase(proj)
	}
	prev := collab.PreviewGraph(base, ops, pos, showEffective, proj.EffectiveEdges, editMode, memberName)
	cs.preview = prev

	cs.statusText = make(map[string]string, len(prev.Nodes))
	cs.detailText = make(map[string]string, len(prev.Nodes))
	cs.descText = make(map[string]string, len(prev.Nodes))
	cs.nodeTitle = make(map[string]string, len(prev.Nodes))
	for _, n := range prev.Nodes {
		cs.statusText[n.ID] = collab.TaskStatusText(n)
		title := n.Title
		if n.Milestone {
			title = "◆ " + title
		}
		cs.nodeTitle[n.ID] = truncateRunes(title, 80)
		if n.Description != "" {
			cs.descText[n.ID] = truncateRunes(strings.ReplaceAll(n.Description, "\n", " "), 100)
		}
		if len(n.AssigneeIDs) == 0 {
			cs.detailText[n.ID] = "未指派"
		} else {
			var names []string
			allNamed := true
			for _, uid := range n.AssigneeIDs {
				if nm := members[uid]; nm != "" {
					names = append(names, nm)
				} else {
					allNamed = false
				}
			}
			who := fmt.Sprintf("已指派 %d 人", len(n.AssigneeIDs))
			if allNamed && len(names) > 0 {
				who = strings.Join(names, "、")
			}
			cs.detailText[n.ID] = truncateRunes(who, 100)
		}
		if n.DueAt != nil && len(*n.DueAt) >= 10 {
			cs.detailText[n.ID] += " · 截止 " + (*n.DueAt)[:10]
		}
	}
	cs.leadText = make(map[string]string, len(prev.Modules))
	cs.moduleCounts = make(map[string]string, len(prev.Modules))
	for _, m := range prev.Modules {
		sum := prev.ModuleSummaries[m.ID]
		var counts []string
		if sum.InReview > 0 {
			counts = append(counts, fmt.Sprintf("待审 %d", sum.InReview))
		}
		if sum.Awaiting > 0 {
			counts = append(counts, fmt.Sprintf("挂起 %d", sum.Awaiting))
		}
		if sum.Locked > 0 {
			counts = append(counts, fmt.Sprintf("未解锁 %d", sum.Locked))
		}
		cs.moduleCounts[m.ID] = strings.Join(counts, " · ")
		var ls []string
		for _, l := range m.Leads {
			if l.UserName != nil && *l.UserName != "" {
				ls = append(ls, *l.UserName)
			}
		}
		if len(ls) > 0 {
			cs.leadText[m.ID] = "负责人 " + strings.Join(ls, "、")
		}
	}

	// Build orthogonal edge geometries once per cache rebuild.
	hasMods := len(prev.ModuleRects) > 0
	collapsed := hasMods && cs.detail == collab.DetailModules
	cs.edgeGeoms = cs.edgeGeoms[:0]
	portOfEndpoint := func(ep string) (float64, float64, float64, float64, bool) {
		if strings.HasPrefix(ep, "module:") {
			mid := strings.TrimPrefix(ep, "module:")
			if r, ok := prev.ModuleRects[mid]; ok {
				return r.X, r.Y + r.H/2, r.X + r.W, r.Y + r.H/2, true
			}
			return 0, 0, 0, 0, false
		}
		if idx, ok := prev.NodeByID[ep]; ok {
			n := prev.Nodes[idx]
			return n.PosX, n.PosY + collab.GraphCardH/2, n.PosX + collab.GraphCardW, n.PosY + collab.GraphCardH/2, true
		}
		return 0, 0, 0, 0, false
	}
	if !collapsed {
		for _, e := range prev.Edges {
			si, sok := prev.NodeByID[e.FromNodeID]
			ti, tok := prev.NodeByID[e.ToNodeID]
			if !sok || !tok {
				continue
			}
			src, dst := &prev.Nodes[si], &prev.Nodes[ti]
			flow := collab.LinkFlow(src, dst, e.Threshold)
			cs.edgeGeoms = append(cs.edgeGeoms, buildEdgeGeom(
				collab.EdgeKey(e.FromNodeID, e.ToNodeID), e.FromNodeID, e.ToNodeID, e.Threshold, flow,
				src.PosX+collab.GraphCardW, src.PosY+collab.GraphCardH/2,
				dst.PosX, dst.PosY+collab.GraphCardH/2,
				false, "",
			))
		}
	} else {
		for _, e := range prev.DirectEdges {
			si, sok := prev.NodeByID[e.FromNodeID]
			ti, tok := prev.NodeByID[e.ToNodeID]
			if !sok || !tok {
				continue
			}
			src, dst := &prev.Nodes[si], &prev.Nodes[ti]
			flow := collab.LinkFlow(src, dst, e.Threshold)
			cs.edgeGeoms = append(cs.edgeGeoms, buildEdgeGeom(
				collab.EdgeKey(e.FromNodeID, e.ToNodeID), e.FromNodeID, e.ToNodeID, e.Threshold, flow,
				src.PosX+collab.GraphCardW, src.PosY+collab.GraphCardH/2,
				dst.PosX, dst.PosY+collab.GraphCardH/2,
				false, "",
			))
		}
		for _, ml := range prev.MergedLinks {
			_, _, sx, sy, sok := portOfEndpoint(ml.Source)
			tx, ty, _, _, tok := portOfEndpoint(ml.Target)
			if !sok || !tok {
				continue
			}
			cs.edgeGeoms = append(cs.edgeGeoms, buildEdgeGeom(
				ml.ID, ml.Source, ml.Target, "", "idle", sx, sy, tx, ty, true, fmt.Sprintf("%d 条依赖", len(ml.Links)),
			))
		}
	}

	if cs.livePositions == nil {
		cs.cacheKey = key
		cs.cacheValid = true
	}
	return stale
}

func (cs *collabCanvasState) hasVisibleModules() bool {
	return len(cs.preview.ModuleRects) > 0
}

func (cs *collabCanvasState) collapsed() bool {
	return cs.hasVisibleModules() && cs.detail == collab.DetailModules
}

// hitRightPort reports whether local (lx, ly) is near a node's right connection port.
func (cs *collabCanvasState) hitRightPort(lx, ly float32) string {
	if cs.collapsed() {
		return ""
	}
	for i := len(cs.preview.Nodes) - 1; i >= 0; i-- {
		n := cs.preview.Nodes[i]
		px, py := cs.graphToLocal(n.PosX+collab.GraphCardW, n.PosY+collab.GraphCardH/2)
		if math.Abs(float64(lx-px)) <= 12 && math.Abs(float64(ly-py)) <= 14 {
			return n.ID
		}
	}
	return ""
}

func (cs *collabCanvasState) hitNode(gx, gy float64) string {
	collapsed := cs.collapsed()
	for i := len(cs.preview.Nodes) - 1; i >= 0; i-- {
		n := cs.preview.Nodes[i]
		if collapsed && n.ModuleID != nil {
			if _, ok := cs.preview.ModuleRects[*n.ModuleID]; ok {
				continue
			}
		}
		if gx >= n.PosX && gx <= n.PosX+collab.GraphCardW && gy >= n.PosY && gy <= n.PosY+collab.GraphCardH {
			return n.ID
		}
	}
	return ""
}

func (cs *collabCanvasState) hitModuleHeader(gx, gy float64) string {
	collapsed := cs.collapsed()
	// A smaller module can be painted over a larger frame. Hit the front one.
	for i := len(cs.preview.Modules) - 1; i >= 0; i-- {
		m := cs.preview.Modules[i]
		r, ok := cs.preview.ModuleRects[m.ID]
		if !ok {
			continue
		}
		hh := collab.ModulePadTop
		if collapsed {
			hh = r.H
		}
		if gx >= r.X && gx <= r.X+r.W && gy >= r.Y && gy <= r.Y+hh {
			return m.ID
		}
	}
	return ""
}

func distToSeg(px, py, x0, y0, x1, y1 float64) float64 {
	dx, dy := x1-x0, y1-y0
	if dx == 0 && dy == 0 {
		return math.Hypot(px-x0, py-y0)
	}
	t := ((px-x0)*dx + (py-y0)*dy) / (dx*dx + dy*dy)
	t = math.Max(0, math.Min(1, t))
	return math.Hypot(px-(x0+t*dx), py-(y0+t*dy))
}

func (cs *collabCanvasState) hitEdge(gx, gy float64) *canvasEdgeGeom {
	tol := 8.0 / cs.zoom
	for i := len(cs.edgeGeoms) - 1; i >= 0; i-- {
		eg := &cs.edgeGeoms[i]
		if eg.isModule {
			continue
		}
		if gx < eg.minX-tol || gx > eg.maxX+tol || gy < eg.minY-tol || gy > eg.maxY+tol {
			continue
		}
		for j := 0; j+1 < len(eg.pts); j++ {
			if distToSeg(gx, gy, eg.pts[j][0], eg.pts[j][1], eg.pts[j+1][0], eg.pts[j+1][1]) <= tol {
				return eg
			}
		}
	}
	return nil
}

func (cs *collabCanvasState) visibleNodes() []collab.FlowTask {
	collapsed := cs.collapsed()
	out := make([]collab.FlowTask, 0, len(cs.preview.Nodes))
	for _, n := range cs.preview.Nodes {
		if collapsed && n.ModuleID != nil {
			if _, ok := cs.preview.ModuleRects[*n.ModuleID]; ok {
				continue
			}
		}
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PosY != out[j].PosY {
			return out[i].PosY < out[j].PosY
		}
		return out[i].PosX < out[j].PosX
	})
	return out
}

func (cs *collabCanvasState) moveSelectionArrow(key ui.Key) {
	vis := cs.visibleNodes()
	if len(vis) == 0 {
		return
	}
	curIdx := -1
	for i, n := range vis {
		if n.ID == cs.selectedID {
			curIdx = i
			break
		}
	}
	if curIdx < 0 {
		cs.selectSingle(vis[0].ID)
		cs.ensureNodeVisible(vis[0].ID)
		return
	}
	if key == ui.KeyTab {
		next := vis[(curIdx+1)%len(vis)]
		cs.selectSingle(next.ID)
		cs.ensureNodeVisible(next.ID)
		return
	}
	cur := vis[curIdx]
	cx, cy := cur.PosX+collab.GraphCardW/2, cur.PosY+collab.GraphCardH/2
	bestIdx := -1
	bestScore := math.MaxFloat64
	for i, cand := range vis {
		if i == curIdx {
			continue
		}
		dx := (cand.PosX + collab.GraphCardW/2) - cx
		dy := (cand.PosY + collab.GraphCardH/2) - cy
		ok := false
		var score float64
		switch key {
		case ui.KeyRight:
			if dx > 10 {
				ok, score = true, dx+math.Abs(dy)*2
			}
		case ui.KeyLeft:
			if dx < -10 {
				ok, score = true, -dx+math.Abs(dy)*2
			}
		case ui.KeyDown:
			if dy > 10 {
				ok, score = true, dy+math.Abs(dx)*2
			}
		case ui.KeyUp:
			if dy < -10 {
				ok, score = true, -dy+math.Abs(dx)*2
			}
		}
		if ok && score < bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx >= 0 {
		cs.selectSingle(vis[bestIdx].ID)
		cs.ensureNodeVisible(vis[bestIdx].ID)
	}
}

func (a *App) canvasOpenInspector(kind, nodeID string, proj *collab.ProjectProjection) {
	cs := &a.collab.native.ws.canvas
	cs.inspectorKind = kind
	cs.inspectorNodeID = nodeID
	cs.nodeNote = nil
	cs.nodeUploads = nil
	if kind == "add" {
		cs.formTitle = ""
		cs.formDesc = ""
		cs.formDue = ""
		return
	}
	if nodeID == "" {
		return
	}
	idx, ok := cs.preview.NodeByID[nodeID]
	if !ok {
		return
	}
	n := cs.preview.Nodes[idx]
	cs.formTitle = n.Title
	cs.formDesc = n.Description
	if kind == "details" && !n.IsDraft {
		a.loadCanvasNote(proj.ProjectID, nodeID)
	}
	if kind == "checklist" {
		items := make([]collab.ChecklistItemInput, len(n.Checklist))
		for i, it := range n.Checklist {
			items[i] = collab.ChecklistItemInput{ID: it.ID, Text: it.Text, Required: it.Required}
		}
		cs.clDraft = canvasChecklistDraft{nodeID: nodeID, items: items}
		cs.clNewText = ""
		cs.clNewReq = false
	}
	if kind == "schedule" && cs.editor != nil {
		if oe, ok := cs.editor.LastOpeningEdit(nodeID); ok {
			if oe.LocalOpenAt != nil {
				cs.formOpenAt = *oe.LocalOpenAt
			} else {
				cs.formOpenAt = ""
			}
		} else if n.ConfiguredOpenAt != nil {
			cs.formOpenAt = collabFormatLocalInput(*n.ConfiguredOpenAt, proj.TimeZone)
		} else {
			cs.formOpenAt = ""
		}
	}
}

func collabFormatLocalInput(rfc3339, tz string) string {
	t, err := time.Parse(time.RFC3339Nano, rfc3339)
	if err != nil {
		t, err = time.Parse(time.RFC3339, rfc3339)
		if err != nil {
			return ""
		}
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.UTC
	}
	return t.In(loc).Format("2006-01-02T15:04")
}

func (a *App) canvasCopySelected() bool {
	cs := &a.collab.native.ws.canvas
	if cs.editor == nil || cs.selectedID == "" {
		return false
	}
	idx, ok := cs.preview.NodeByID[cs.selectedID]
	if !ok {
		return false
	}
	n := cs.preview.Nodes[idx]
	pos := collab.GraphPoint{X: n.X, Y: n.Y}
	hasPos := n.X != 0 || n.Y != 0
	if p, ok := cs.editor.Positions[n.ID]; ok {
		pos, hasPos = p, true
	}
	cs.copied = &collab.CopiedTask{Task: n, HasPos: hasPos, Pos: pos, Pastes: 0}
	cs.notice = "已复制节点：" + n.Title
	return true
}

func (a *App) canvasPasteCopied(proj *collab.ProjectProjection, stale bool) {
	cs := &a.collab.native.ws.canvas
	if cs.copied == nil || cs.editor == nil || stale || cs.saveBusy {
		return
	}
	validRoles := map[string]bool{}
	for _, r := range proj.Roles {
		validRoles[r.ID] = true
	}
	validMods := map[string]bool{}
	for _, m := range cs.preview.Modules {
		validMods[m.ID] = true
	}
	nid := collab.NewUUID()
	create, rel, ppos := collab.PasteOperations(*cs.copied, nid, validRoles, validMods)
	all := append([]collab.GraphOp{create}, rel...)
	cs.editor.AddNodeWithPos(ppos, proj, all...)
	cs.copied.Pastes++
	cs.selectSingle(nid)
	cs.invalidateCache()
	cs.notice = "已粘贴副本：" + create.Title
}

func (a *App) canvasHandleInput(ev ui.InputEvent, proj *collab.ProjectProjection, cur *collabNavEntry, stale bool) bool {
	cs := &a.collab.native.ws.canvas
	cs.ensureInit()
	canEdit := cs.editor != nil && !stale && !cs.saveBusy
	hasMods := cs.hasVisibleModules()

	switch ev.Kind {
	case ui.InputZoom:
		if ev.Scale > 0 {
			cs.zoomAt(ev.X, ev.Y, float64(ev.Scale), hasMods)
			return true
		}
		return false

	case ui.InputScroll:
		if ev.Mods&ui.Ctrl != 0 || ev.Mods&ui.Cmd != 0 || !ev.Precise {
			factor := 1.12
			if ev.DY > 0 {
				factor = 1 / 1.12
			} else if ev.DY == 0 {
				return false
			}
			cs.zoomAt(ev.X, ev.Y, factor, hasMods)
			return true
		}
		cs.panX += float64(ev.DX) / cs.zoom
		cs.panY += float64(ev.DY) / cs.zoom
		return true

	case ui.InputKeyUp:
		if ev.Key == ui.KeySpace {
			cs.spaceHeld = false
			return true
		}
		return false

	case ui.InputKeyDown:
		if ev.Key == ui.KeySpace && ev.Mods == 0 {
			cs.spaceHeld = true
			return true
		}
		cmd := ev.Mods&(ui.Ctrl|ui.Cmd) != 0
		if cmd && ev.Mods&ui.Alt == 0 {
			switch ev.Key {
			case ui.KeyZ:
				if cs.editor != nil && !cs.saveBusy {
					if ev.Mods&ui.Shift != 0 {
						if cs.editor.Redo() {
							cs.invalidateCache()
						}
					} else {
						if cs.editor.Undo() {
							cs.invalidateCache()
						}
					}
					return true
				}
			case ui.KeyY:
				if cs.editor != nil && !cs.saveBusy {
					if cs.editor.Redo() {
						cs.invalidateCache()
					}
					return true
				}
			case ui.KeyC:
				return a.canvasCopySelected()
			case ui.KeyV:
				if canEdit {
					a.canvasPasteCopied(proj, stale)
					return true
				}
			case ui.KeyEqual:
				cs.setZoomCentered(cs.zoom*1.18, hasMods)
				return true
			case ui.KeyMinus:
				cs.setZoomCentered(cs.zoom/1.18, hasMods)
				return true
			case ui.Key0:
				cs.fitView(cs.lastW, cs.lastH, hasMods)
				return true
			}
			return false
		}
		switch ev.Key {
		case ui.KeyEscape:
			if cs.pickingModuleID != "" {
				cs.pickingModuleID = ""
				return true
			}
			if cs.justConnected != nil && canEdit {
				if last, ok := cs.editor.LastOperation(); ok && last.Type == "edge.add" && last.FromNodeID == cs.justConnected.FromNodeID && last.ToNodeID == cs.justConnected.ToNodeID {
					cs.editor.Undo()
					cs.invalidateCache()
				}
				cs.justConnected = nil
				return true
			}
			if cs.selectedEdge != "" || len(cs.selectedSet) > 0 {
				cs.selectedEdge = ""
				cs.selectSingle("")
				return true
			}
			if cs.nodeEditMode {
				cs.nodeEditMode = false
				return true
			}
			return false
		case ui.KeyDelete, ui.KeyBackspace:
			if !canEdit {
				return false
			}
			if cs.selectedEdge != "" {
				for _, eg := range cs.edgeGeoms {
					if eg.key == cs.selectedEdge && !eg.isModule {
						cs.editor.AddOps(collab.GraphOp{Type: "edge.remove", FromNodeID: eg.fromID, ToNodeID: eg.toID})
						cs.selectedEdge = ""
						cs.invalidateCache()
						return true
					}
				}
			}
			if cs.selectedID != "" && cs.editor.IsCreatedInDraft(cs.selectedID) {
				cs.editor.DropCreatedNode(cs.selectedID)
				cs.selectSingle("")
				cs.invalidateCache()
				return true
			}
			return false
		case ui.KeyEqual:
			cs.setZoomCentered(cs.zoom*1.18, hasMods)
			return true
		case ui.KeyMinus:
			cs.setZoomCentered(cs.zoom/1.18, hasMods)
			return true
		case ui.Key0, ui.KeyF:
			cs.fitView(cs.lastW, cs.lastH, hasMods)
			return true
		case ui.KeyTab:
			if ev.Mods&ui.Shift != 0 {
				vis := cs.visibleNodes()
				if len(vis) > 0 {
					idx := 0
					for i, n := range vis {
						if n.ID == cs.selectedID {
							idx = (i - 1 + len(vis)) % len(vis)
							break
						}
					}
					cs.selectSingle(vis[idx].ID)
					cs.ensureNodeVisible(vis[idx].ID)
				}
				return true
			}
			cs.moveSelectionArrow(ui.KeyTab)
			return true
		case ui.KeyLeft, ui.KeyRight, ui.KeyUp, ui.KeyDown:
			if ev.Mods&ui.Alt != 0 && canEdit && len(cs.selectedSet) > 0 {
				dx, dy := 0.0, 0.0
				switch ev.Key {
				case ui.KeyLeft:
					dx = -collab.GraphGrid
				case ui.KeyRight:
					dx = collab.GraphGrid
				case ui.KeyUp:
					dy = -collab.GraphGrid
				case ui.KeyDown:
					dy = collab.GraphGrid
				}
				after := make(map[string]collab.GraphPoint, len(cs.selectedSet))
				for id := range cs.selectedSet {
					if idx, ok := cs.preview.NodeByID[id]; ok {
						n := cs.preview.Nodes[idx]
						nx, ny := n.PosX+dx, n.PosY+dy
						if nx == 0 && ny == 0 {
							nx = collab.GraphGrid
						}
						after[id] = collab.GraphPoint{X: nx, Y: ny}
					}
				}
				if cs.editor.RecordMove(proj, after) {
					cs.invalidateCache()
				}
				return true
			}
			cs.moveSelectionArrow(ev.Key)
			return true
		case ui.KeyEnter:
			if cs.selectedID == "" {
				return false
			}
			if cs.editor != nil {
				a.canvasOpenInspector("details", cs.selectedID, proj)
				return true
			}
			idx, ok := cs.preview.NodeByID[cs.selectedID]
			if ok && !cs.preview.Nodes[idx].IsDraft {
				next := *cur
				next.Tab = "tasks"
				next.TaskID = cs.selectedID
				a.collabNavTo(next)
				return true
			}
		}
		return false

	case ui.InputPointerDown:
		gx, gy := cs.localToGraph(ev.X, ev.Y)
		// Right click: record target and return false so MyGo invokes .ContextMenu!
		if ev.Button == 1 {
			if nid := cs.hitNode(gx, gy); nid != "" {
				cs.ctxHit = canvasCtxHit{kind: cvHitNode, id: nid, gx: gx, gy: gy}
			} else if mid := cs.hitModuleHeader(gx, gy); mid != "" {
				cs.ctxHit = canvasCtxHit{kind: cvHitModule, id: mid, gx: gx, gy: gy}
			} else if eg := cs.hitEdge(gx, gy); eg != nil {
				cs.ctxHit = canvasCtxHit{kind: cvHitEdge, id: eg.key, fromID: eg.fromID, toID: eg.toID, gx: gx, gy: gy}
			} else {
				cs.ctxHit = canvasCtxHit{kind: cvHitNone, gx: gx, gy: gy}
			}
			return false
		}
		// Middle click always pans.
		if ev.Button == 2 || (ev.Button == 0 && cs.spaceHeld) {
			cs.gesture = cvGesturePan
			cs.dragStartLX, cs.dragStartLY = ev.X, ev.Y
			cs.panStartX, cs.panStartY = cs.panX, cs.panY
			return true
		}
		if ev.Button != 0 {
			return false
		}
		cs.justConnected = nil

		// Module picking mode: clicking a task assigns it to pickingModuleID.
		if cs.pickingModuleID != "" && canEdit {
			if nid := cs.hitNode(gx, gy); nid != "" {
				mid := cs.pickingModuleID
				cs.editor.AddOps(collab.GraphOp{Type: "module.set", NodeID: nid, NodeModuleID: &mid})
				cs.invalidateCache()
				return true
			}
		}

		// Right-port hit starts edge connection in edit mode.
		if canEdit {
			if pid := cs.hitRightPort(ev.X, ev.Y); pid != "" {
				cs.gesture = cvGestureConnect
				cs.connectFromID = pid
				cs.connectGX, cs.connectGY = gx, gy
				return true
			}
		}

		// Node click / drag / double-click open.
		if nid := cs.hitNode(gx, gy); nid != "" {
			if ev.Clicks >= 2 && cs.editor == nil {
				idx, ok := cs.preview.NodeByID[nid]
				if ok && !cs.preview.Nodes[idx].IsDraft {
					next := *cur
					next.Tab = "tasks"
					next.TaskID = nid
					a.collabNavTo(next)
					return true
				}
			}
			if ev.Mods&(ui.Ctrl|ui.Cmd) != 0 {
				cs.toggleSelect(nid)
			} else if !cs.selectedSet[nid] {
				cs.selectSingle(nid)
			} else {
				cs.selectedID = nid
				cs.focusNodeID = nid
				cs.selectedEdge = ""
			}
			if canEdit {
				cs.gesture = cvGestureDragNodes
				cs.grabID = nid
				cs.grabGX, cs.grabGY = gx, gy
				cs.grabStarts = map[string]collab.GraphPoint{}
				for id := range cs.selectedSet {
					if idx, ok := cs.preview.NodeByID[id]; ok {
						n := cs.preview.Nodes[idx]
						cs.grabStarts[id] = collab.GraphPoint{X: n.PosX, Y: n.PosY}
					}
				}
			} else {
				idx, ok := cs.preview.NodeByID[nid]
				if ok && !cs.preview.Nodes[idx].IsDraft {
					cur.TaskID = nid
				}
			}
			return true
		}

		// Module header click (zoom into collapsed module, or drag group in edit mode).
		if mid := cs.hitModuleHeader(gx, gy); mid != "" {
			if cs.collapsed() && ev.Clicks >= 1 && !canEdit {
				if r, ok := cs.preview.ModuleRects[mid]; ok {
					z := 0.85
					cs.zoom = z
					cs.panX = r.X + r.W/2 - float64(cs.lastW)/(2*z)
					cs.panY = r.Y + r.H/2 - float64(cs.lastH)/(2*z)
					cs.detail = collab.NextDetailLevel(z, cs.detail, true)
					cs.invalidateCache()
				}
				return true
			}
			if canEdit {
				cs.gesture = cvGestureDragModule
				cs.grabID = mid
				cs.grabGX, cs.grabGY = gx, gy
				cs.grabStarts = map[string]collab.GraphPoint{}
				for _, n := range cs.preview.Nodes {
					if n.ModuleID != nil && *n.ModuleID == mid {
						cs.grabStarts[n.ID] = collab.GraphPoint{X: n.PosX, Y: n.PosY}
					}
				}
				return true
			}
		}

		// Edge hit selects edge.
		if eg := cs.hitEdge(gx, gy); eg != nil {
			cs.selectSingle("")
			cs.selectedEdge = eg.key
			return true
		}

		// Empty canvas: marquee box-select when Shift held or boxSelectMode active, else pan.
		if ev.Mods&ui.Shift != 0 || cs.boxSelectMode {
			cs.gesture = cvGestureMarquee
			cs.dragStartLX, cs.dragStartLY = ev.X, ev.Y
			cs.dragCurLX, cs.dragCurLY = ev.X, ev.Y
			return true
		}
		cs.selectSingle("")
		if cs.editor == nil {
			cur.TaskID = ""
		}
		cs.gesture = cvGesturePan
		cs.dragStartLX, cs.dragStartLY = ev.X, ev.Y
		cs.panStartX, cs.panStartY = cs.panX, cs.panY
		return true

	case ui.InputPointerMove:
		// A hover is not a drag. Capture can also be lost when switching
		// views or windows; never commit an interrupted edit on hover.
		if ev.Button < 0 && cs.gesture != cvGestureNone {
			cs.gesture = cvGestureNone
			cs.connectFromID, cs.grabID = "", ""
			cs.grabStarts, cs.guides = nil, nil
			if cs.livePositions != nil {
				cs.livePositions = nil
				cs.invalidateCache()
			}
		}
		gx, gy := cs.localToGraph(ev.X, ev.Y)
		switch cs.gesture {
		case cvGestureNone:
			if canEdit {
				cs.hoverPortNode = cs.hitRightPort(ev.X, ev.Y)
			} else {
				cs.hoverPortNode = ""
			}
			return false
		case cvGesturePan:
			cs.panX = cs.panStartX - float64(ev.X-cs.dragStartLX)/cs.zoom
			cs.panY = cs.panStartY - float64(ev.Y-cs.dragStartLY)/cs.zoom
			return true
		case cvGestureMarquee:
			cs.dragCurLX, cs.dragCurLY = ev.X, ev.Y
			return true
		case cvGestureConnect:
			cs.connectGX, cs.connectGY = gx, gy
			return true
		case cvGestureDragNodes, cvGestureDragModule:
			if len(cs.grabStarts) == 0 {
				return true
			}
			dx, dy := gx-cs.grabGX, gy-cs.grabGY
			if cs.gesture == cvGestureDragNodes {
				leadStart, ok := cs.grabStarts[cs.grabID]
				if !ok {
					return true
				}
				moving := collab.GraphRect{X: leadStart.X + dx, Y: leadStart.Y + dy, W: collab.GraphCardW, H: collab.GraphCardH}
				var others []collab.GraphRect
				for _, n := range cs.preview.Nodes {
					if _, movingNode := cs.grabStarts[n.ID]; !movingNode {
						others = append(others, collab.GraphRect{X: n.PosX, Y: n.PosY, W: collab.GraphCardW, H: collab.GraphCardH})
					}
				}
				var carried []collab.GraphPoint
				for id, st := range cs.grabStarts {
					if id != cs.grabID {
						carried = append(carried, collab.GraphPoint{X: st.X - leadStart.X, Y: st.Y - leadStart.Y})
					}
				}
				snapped, guides := collab.SnapPosition(moving, others, carried, collab.GraphPoint{0, 0})
				cs.guides = guides
				sdx, sdy := snapped.X-leadStart.X, snapped.Y-leadStart.Y
				if cs.livePositions == nil {
					cs.livePositions = make(map[string]collab.GraphPoint, len(cs.editor.Positions)+len(cs.grabStarts))
					for k, v := range cs.editor.Positions {
						cs.livePositions[k] = v
					}
				}
				for id, st := range cs.grabStarts {
					cs.livePositions[id] = collab.GraphPoint{X: st.X + sdx, Y: st.Y + sdy}
				}
			} else {
				// Module drag moves all member tasks uniformly snapped to grid.
				sdx := math.Round(dx/collab.GraphGrid) * collab.GraphGrid
				sdy := math.Round(dy/collab.GraphGrid) * collab.GraphGrid
				if cs.livePositions == nil {
					cs.livePositions = make(map[string]collab.GraphPoint, len(cs.editor.Positions)+len(cs.grabStarts))
					for k, v := range cs.editor.Positions {
						cs.livePositions[k] = v
					}
				}
				for id, st := range cs.grabStarts {
					cs.livePositions[id] = collab.GraphPoint{X: st.X + sdx, Y: st.Y + sdy}
				}
			}
			cs.invalidateCache()
			return true
		}

	case ui.InputPointerUp:
		gx, gy := cs.localToGraph(ev.X, ev.Y)
		g := cs.gesture
		cs.gesture = cvGestureNone
		switch g {
		case cvGesturePan:
			return true
		case cvGestureMarquee:
			gx0, gy0 := cs.localToGraph(min(cs.dragStartLX, ev.X), min(cs.dragStartLY, ev.Y))
			gx1, gy1 := cs.localToGraph(max(cs.dragStartLX, ev.X), max(cs.dragStartLY, ev.Y))
			clear(cs.selectedSet)
			cs.selectedID = ""
			for _, n := range cs.visibleNodes() {
				if n.PosX+collab.GraphCardW >= gx0 && n.PosX <= gx1 && n.PosY+collab.GraphCardH >= gy0 && n.PosY <= gy1 {
					cs.selectedSet[n.ID] = true
					if cs.selectedID == "" {
						cs.selectedID = n.ID
						cs.focusNodeID = n.ID
					}
				}
			}
			cs.selectedEdge = ""
			return true
		case cvGestureConnect:
			from := cs.connectFromID
			cs.connectFromID = ""
			if !canEdit || from == "" {
				return true
			}
			target := cs.hitNode(gx, gy)
			if target != "" {
				if ok, reason := collab.CanConnect(cs.preview.Edges, from, target); ok {
					cs.editor.AddOps(collab.GraphOp{Type: "edge.add", FromNodeID: from, ToNodeID: target})
					e := collab.ProjectEdgeView{FromNodeID: from, ToNodeID: target, Threshold: "Done"}
					cs.justConnected = &e
					cs.notice = "已添加连线（按 Esc 可立即撤销）"
					cs.errText = ""
					cs.invalidateCache()
				} else {
					cs.errText = reason
				}
			}
			return true
		case cvGestureDragNodes, cvGestureDragModule:
			live := cs.livePositions
			starts := cs.grabStarts
			cs.livePositions = nil
			cs.grabStarts = nil
			cs.guides = nil
			if canEdit && live != nil && len(starts) > 0 {
				after := make(map[string]collab.GraphPoint, len(starts))
				for id := range starts {
					if pt, ok := live[id]; ok {
						after[id] = pt
					}
				}
				if cs.editor.RecordMove(proj, after) {
					cs.errText = ""
				}
			}
			cs.invalidateCache()
			return true
		}
	}
	return false
}

// collabSaveCanvasDraft runs CollabPanel's 3-step save protocol safely with idempotency tracking.
// Step 1: graph.layout.update (existing nodes)
// Step 2: graph.patch (structure edits)
// Step 3: graph.layout.update (positions of draft-created nodes against latest layoutRevision)
func (a *App) collabSaveCanvasDraft(retry bool) {
	n := &a.collab.native
	ws := &n.ws
	cs := &ws.canvas
	proj := ws.syncState.Projection
	if n.session == nil || proj == nil || cs.editor == nil || cs.saveBusy {
		return
	}
	if !retry && collab.IsGraphStale(cs.editor, proj) {
		cs.errText = "项目已被更新，请先对比并处理冲突后再保存。"
		return
	}
	gen := n.gen
	client := n.session.Client
	ed := cs.editor
	cs.saveBusy = true
	cs.errText = ""
	cs.notice = "正在保存画布编辑…"

	// Prepare next pending step if not retrying an unknown-outcome command.
	if !retry {
		cs.pendingCmd = nil
	}
	pending := cs.pendingCmd

	go func() {
		defer func() {
			a.update(func() {
				if n.gen != gen {
					return
				}
				cs.saveBusy = false
			})
		}()
		ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 20*time.Second)
		defer cancel()

		execStep := func(p *canvasPendingCmd) error {
			a.update(func() {
				if n.gen != gen {
					return
				}
				cs.pendingCmd = p
			})
			return client.ExecuteCommand(ctx, p.cmdType, p.idempotencyKey, p.payload, "", nil)
		}

		handleErr := func(p *canvasPendingCmd, err error) {
			var apiErr *collab.APIError
			isStructured := errors.As(err, &apiErr)
			a.update(func() {
				if n.gen != gen {
					return
				}
				if !isStructured {
					p.unknown = true
					cs.pendingCmd = p
					cs.errText = "网络中断导致提交结果未知，请使用原请求重试或刷新快照核实。"
					cs.notice = ""
					return
				}
				cs.pendingCmd = nil
				cs.errText = apiErr.Error()
				cs.notice = ""
				if apiErr.Status == 409 && ws.projectSync != nil {
					ws.projectSync.RefreshAuthorization()
				}
			})
		}

		// Resume or start step 1: layout-existing.
		if pending == nil {
			existing := ed.ExistingMovePositions(proj.Nodes)
			if len(existing) > 0 && ed.LayoutBase != nil {
				pending = &canvasPendingCmd{
					stepKind:       "layout-existing",
					cmdType:        "graph.layout.update",
					idempotencyKey: collab.NewUUID(),
					payload: collab.UpdateLayoutPayload{
						ProjectID:              proj.ProjectID,
						ExpectedLayoutRevision: ed.LayoutBase.LayoutRevision,
						Positions:              existing,
					},
					savedMoves: existing,
				}
			}
		}
		if pending != nil && pending.stepKind == "layout-existing" {
			if err := execStep(pending); err != nil {
				handleErr(pending, err)
				return
			}
			saved := pending.savedMoves
			a.update(func() {
				if n.gen != gen {
					return
				}
				ed.ClearSavedExistingMoves(saved)
				cs.pendingCmd = nil
				cs.invalidateCache()
			})
			pending = nil
		}

		// Step 2: graph.patch.
		if pending == nil {
			ops := ed.Operations()
			if len(ops) > 0 {
				pending = &canvasPendingCmd{
					stepKind:       "patch",
					cmdType:        "graph.patch",
					idempotencyKey: collab.NewUUID(),
					payload: collab.PatchGraphPayload{
						ProjectID:             proj.ProjectID,
						ExpectedGraphRevision: ed.Base.GraphRevision,
						Operations:            ops,
					},
				}
			}
		}
		if pending != nil && pending.stepKind == "patch" {
			if err := execStep(pending); err != nil {
				handleErr(pending, err)
				return
			}
			a.update(func() {
				if n.gen != gen {
					return
				}
				cs.pendingCmd = nil
			})
			pending = nil
		}

		// Step 3: layout-created (fetch fresh snapshot to read post-patch LayoutRevision).
		if pending == nil {
			hasCreatedPos := false
			for _, op := range ed.RawOperations() {
				if op.Type == "node.create" || op.Type == "node.create.due" {
					if _, ok := ed.Positions[op.NodeID]; ok {
						hasCreatedPos = true
						break
					}
				}
			}
			if hasCreatedPos {
				snap, err := client.Snapshot(ctx, proj.ProjectID)
				if err != nil {
					a.update(func() {
						if n.gen != gen {
							return
						}
						cs.errText = "结构已保存，但读取新节点布局修订号失败：" + err.Error()
						cs.notice = ""
					})
					return
				}
				created := ed.CreatedMovePositions(&snap.ProjectProjection)
				if len(created) > 0 {
					pending = &canvasPendingCmd{
						stepKind:       "layout-created",
						cmdType:        "graph.layout.update",
						idempotencyKey: collab.NewUUID(),
						payload: collab.UpdateLayoutPayload{
							ProjectID:              proj.ProjectID,
							ExpectedLayoutRevision: snap.LayoutRevision,
							Positions:              created,
						},
						savedMoves: created,
					}
				}
			}
		}
		if pending != nil && pending.stepKind == "layout-created" {
			if err := execStep(pending); err != nil {
				handleErr(pending, err)
				return
			}
		}

		a.update(func() {
			if n.gen != gen {
				return
			}
			cs.pendingCmd = nil
			cs.editor = nil
			cs.nodeEditMode = false
			cs.pickingModuleID = ""
			cs.inspectorKind = ""
			cs.inspectorNodeID = ""
			cs.addAt = nil
			cs.justConnected = nil
			cs.errText = ""
			cs.notice = "画布编辑已保存。"
			cs.invalidateCache()
			if ws.projectSync != nil {
				ws.projectSync.RefreshAuthorization()
			}
		})
	}()
}

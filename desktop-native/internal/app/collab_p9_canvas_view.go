package app

import (
	"fmt"
	"math"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) collabProjectCanvas(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, cur *collabNavEntry, button func(string, string, btnVariant, bool) bool) {
	ws := &a.collab.native.ws
	cs := &ws.canvas
	stale := cs.ensureCache(proj, ws.canvasShowEffective)
	hasMods := cs.hasVisibleModules()
	editing := cs.editor != nil

	var plan collab.GraphConflictPlan
	if stale {
		plan = collab.CompareAndRebaseGraph(cs.editor, proj)
	}

	cp := a.collabTheme(p)
	if editing {
		ui.Row(c.Key("cv-toolbar")).Shrink(0).FillWidth().Padding(8, 12).Gap(6).AlignItems(ui.Center).Wrap().
			Radius(12).Background(cp.surface).Border(1, cp.line).Children(func() {
			ui.Text(c, fmt.Sprintf("编辑草稿（%d 项变更）", cs.editor.ChangeCount())).FontWeight(600).TextColor(p.Foreground)
			neV := btnOutline
			neLbl := "编辑节点"
			if cs.nodeEditMode {
				neV = btnPrimary
				neLbl = "完成编辑节点"
			}
			if button("cv-node-edit", neLbl, neV, cs.saveBusy || stale) {
				cs.nodeEditMode = !cs.nodeEditMode
				if cs.nodeEditMode && cs.inspectorKind == "" {
					a.canvasOpenInspector("add", "", proj)
				}
			}
			if button("cv-add-node", "新增节点", btnOutline, cs.saveBusy || stale) {
				cs.addAt = nil
				a.canvasOpenInspector("add", "", proj)
			}
			if button("cv-modules", fmt.Sprintf("模块 (%d)", len(cs.preview.Modules)), btnOutline, cs.saveBusy) {
				cs.inspectorKind = "modules"
			}
			if button("cv-undo", "撤销", btnGhost, cs.saveBusy || !cs.editor.CanUndo()) {
				if cs.editor.Undo() {
					cs.invalidateCache()
				}
			}
			if button("cv-redo", "重做", btnGhost, cs.saveBusy || !cs.editor.CanRedo()) {
				if cs.editor.Redo() {
					cs.invalidateCache()
				}
			}
			if button("cv-fit", "适应视图", btnGhost, false) {
				cs.fitView(cs.lastW, cs.lastH, hasMods)
			}
			ui.Box(c).Grow(1)
			if button("cv-discard", "放弃编辑", btnOutline, cs.saveBusy) {
				cs.editor = nil
				cs.nodeEditMode = false
				cs.pickingModuleID = ""
				cs.inspectorKind = ""
				cs.inspectorNodeID = ""
				cs.pendingCmd = nil
				cs.justConnected = nil
				cs.errText = ""
				cs.notice = "已放弃本地草稿。"
				cs.invalidateCache()
			}
			if button("cv-save", "保存编辑", btnPrimary, cs.saveBusy || stale || cs.editor.ChangeCount() == 0) {
				a.collabSaveCanvasDraft(false)
			}
		})
	}

	// Notices / errors / unknown-outcome retry.
	if cs.notice != "" {
		ui.Text(c, cs.notice).Shrink(0).TextColor(p.MutedForeground).FontSize(12)
	}
	if cs.errText != "" {
		ui.Row(c.Key("cv-err")).Shrink(0).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, cs.errText).TextColor(p.Destructive).FontSize(12).Grow(1)
			if cs.pendingCmd != nil && cs.pendingCmd.unknown {
				if button("cv-retry-cmd", "使用原请求重试", btnPrimary, cs.saveBusy) {
					a.collabSaveCanvasDraft(true)
				}
				if button("cv-verify-snap", "刷新快照核实", btnOutline, cs.saveBusy) && ws.projectSync != nil {
					ws.projectSync.RefreshAuthorization()
				}
			}
		})
	}
	if cs.pickingModuleID != "" {
		modName := cs.pickingModuleID
		for _, m := range cs.preview.Modules {
			if m.ID == cs.pickingModuleID {
				modName = m.Name
				break
			}
		}
		ui.Row(c.Key("cv-picking")).Shrink(0).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, fmt.Sprintf("正在为模块「%s」点选任务：左键节点加入，按 Esc 结束。", modName)).TextColor(p.Foreground).FontSize(12).Grow(1)
			if button("cv-pick-done", "结束点选", btnOutline, false) {
				cs.pickingModuleID = ""
			}
		})
	}

	// Concurrent conflict diff & legal rebase banner.
	if stale && !cs.saveBusy {
		ui.Column(c.Key("cv-conflict")).Shrink(0).Padding(10, 12).Gap(6).Radius(swCardRadius).Background(p.Muted).Border(1, p.Destructive).Children(func() {
			origG, origL := cs.editor.Base.GraphRevision, cs.editor.Base.LayoutRevision
			if len(cs.editor.Operations()) == 0 && cs.editor.LayoutBase != nil {
				origG, origL = cs.editor.LayoutBase.GraphRevision, cs.editor.LayoutBase.LayoutRevision
			}
			ui.Text(c, "项目已被更新，未覆盖本地草稿。").FontWeight(600).TextColor(p.Destructive)
			ui.Text(c, fmt.Sprintf("原结构 %d / 布局 %d · 当前服务器结构 %d / 布局 %d", origG, origL, proj.GraphRevision, proj.LayoutRevision)).TextColor(p.MutedForeground).FontSize(12)
			ui.Row(c).Gap(16).FillWidth().Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, fmt.Sprintf("原版本 → 本地草稿（%d 项）", len(plan.LocalDiff))).FontWeight(600).FontSize(12).TextColor(p.Foreground)
					if len(plan.LocalDiff) == 0 {
						ui.Text(c, "无结构或位置差异").FontSize(12).TextColor(p.MutedForeground)
					} else {
						for i, d := range plan.LocalDiff {
							if i >= 6 {
								ui.Text(c, fmt.Sprintf("… 另有 %d 项", len(plan.LocalDiff)-6)).FontSize(12).TextColor(p.MutedForeground)
								break
							}
							ui.Text(c, "• "+d).FontSize(12).TextColor(p.Foreground).Wrap()
						}
					}
				})
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, fmt.Sprintf("原版本 → 服务器版本（%d 项）", len(plan.RemoteDiff))).FontWeight(600).FontSize(12).TextColor(p.Foreground)
					if len(plan.RemoteDiff) == 0 {
						ui.Text(c, "无结构或位置差异").FontSize(12).TextColor(p.MutedForeground)
					} else {
						for i, d := range plan.RemoteDiff {
							if i >= 6 {
								ui.Text(c, fmt.Sprintf("… 另有 %d 项", len(plan.RemoteDiff)-6)).FontSize(12).TextColor(p.MutedForeground)
								break
							}
							ui.Text(c, "• "+d).FontSize(12).TextColor(p.Foreground).Wrap()
						}
					}
				})
			})
			if len(plan.ArchivedEdits) > 0 {
				ui.Text(c, "更新草稿时将移除涉及已归档任务的变更："+strings.Join(plan.ArchivedEdits, "、")).FontSize(12).TextColor(p.Destructive)
			}
			if len(plan.RemovedThresholdEdits) > 0 {
				ui.Text(c, fmt.Sprintf("服务器已删除 %d 条你修改过阈值的连线，更新后将采用远程删除。", len(plan.RemovedThresholdEdits))).FontSize(12).TextColor(p.Destructive)
			}
			if len(plan.ResetDescriptionLinks) > 0 {
				ui.Text(c, "合并后需重新选择节点描述中的提醒成员和附件。").TextColor(p.Destructive).Wrap()
			}
			if len(plan.ResetOpeningEdits) > 0 || len(plan.ResetInitialDue) > 0 {
				ui.Text(c, "项目时区已变更，旧时区的新建截止/开放时间编辑将在更新后清除。").FontSize(12).TextColor(p.Destructive)
			}
			ui.Row(c).Gap(8).Children(func() {
				lbl := "基于最新版本保留本地变更"
				if len(plan.RemovedThresholdEdits) > 0 {
					lbl = "采用远程删除，保留其他本地变更"
				}
				if button("cv-rebase", lbl, btnPrimary, false) {
					cs.editor = collab.RebaseSession(cs.editor, proj, plan)
					cs.inspectorKind = ""
					cs.nodeNote, cs.nodeUploads, cs.draftFiles = nil, nil, nil
					cs.notice = "已基于最新服务器版本合并保留合法草稿，请核对后保存。"
					cs.errText = ""
					cs.invalidateCache()
				}
				if button("cv-conflict-discard", "放弃本地草稿", btnOutline, false) {
					cs.editor = nil
					cs.nodeEditMode = false
					cs.inspectorKind = ""
					cs.inspectorNodeID = ""
					cs.notice = "已放弃本地草稿并切换至最新服务器版本。"
					cs.errText = ""
					cs.invalidateCache()
				}
			})
		})
	}

	// Main row: vector canvas + optional right inspector.
	ui.Row(c.Key("cv-stage-row")).Grow(1).FillWidth().MinWidth(0).MinHeight(0).Gap(10).Children(func() {
		canvasBox := ui.Box(c.Key("cv-canvas")).Grow(1).MinWidth(0).FillHeight().MinHeight(0).
			Radius(swCardRadius).Background(p.Background).Border(1, p.Border).Clip().Focusable().
			Label("流程画布")

		canvasBox.HandleInput(func(ev ui.InputEvent) bool {
			return a.canvasHandleInput(ev, proj, cur, stale)
		})
		canvasBox.ContextMenu(func(m *ui.Menu) {
			hit := cs.ctxHit
			switch hit.kind {
			case cvHitEdge:
				if cs.editor == nil || stale || cs.saveBusy {
					m.Item("进入「编辑结构」后可修改连线").Disabled(true)
					return
				}
				for _, th := range []string{"Done", "InReview"} {
					curTh := "Done"
					for _, eg := range cs.edgeGeoms {
						if eg.key == hit.id {
							curTh = eg.threshold
							break
						}
					}
					if m.Item(collab.ThresholdText(th)).Radio(curTh == th).Chosen() {
						cs.editor.AddOps(collab.GraphOp{Type: "edge.threshold.update", FromNodeID: hit.fromID, ToNodeID: hit.toID, Threshold: th})
						cs.invalidateCache()
					}
				}
				m.Separator()
				if m.Item("删除连线").Chosen() {
					cs.editor.AddOps(collab.GraphOp{Type: "edge.remove", FromNodeID: hit.fromID, ToNodeID: hit.toID})
					cs.selectedEdge = ""
					cs.invalidateCache()
				}
			case cvHitNode:
				idx, ok := cs.preview.NodeByID[hit.id]
				if !ok {
					return
				}
				node := cs.preview.Nodes[idx]
				if cs.editor == nil {
					if m.Item("打开任务详情").Disabled(node.IsDraft).Chosen() {
						next := *cur
						next.Tab = "tasks"
						next.TaskID = hit.id
						a.collabNavTo(next)
					}
					return
				}
				disabled := stale || cs.saveBusy
				for _, item := range []struct{ kind, lbl string }{
					{"details", "节点内容"},
					{"checklist", "检查清单"},
					{"join", "汇合条件"},
					{"schedule", "开放时间与手动放行"},
				} {
					if m.Item(item.lbl).Disabled(disabled).Chosen() {
						a.canvasOpenInspector(item.kind, hit.id, proj)
					}
				}
				if m.Item("复制节点").Disabled(disabled).Chosen() {
					cs.selectSingle(hit.id)
					a.canvasCopySelected()
				}
				if node.ModuleID != nil {
					if m.Item("移出当前模块").Disabled(disabled).Chosen() {
						cs.editor.AddOps(collab.GraphOp{Type: "module.set", NodeID: hit.id, NodeModuleID: nil})
						cs.invalidateCache()
					}
				}
				if cs.editor.IsCreatedInDraft(hit.id) {
					m.Separator()
					if m.Item("删除节点").Disabled(disabled).Chosen() {
						cs.editor.DropCreatedNode(hit.id)
						if cs.selectedID == hit.id {
							cs.selectSingle("")
						}
						if cs.inspectorNodeID == hit.id {
							cs.inspectorKind = ""
							cs.inspectorNodeID = ""
						}
						cs.invalidateCache()
					}
				}
			case cvHitModule:
				if cs.editor == nil || stale || cs.saveBusy {
					return
				}
				if m.Item("点选任务归入此模块").Chosen() {
					cs.pickingModuleID = hit.id
				}
			default:
				if cs.editor != nil && !stale && !cs.saveBusy {
					if m.Item("在此添加节点").Chosen() {
						pt, _ := collab.SnapPosition(collab.GraphRect{X: hit.gx, Y: hit.gy, W: collab.GraphCardW, H: collab.GraphCardH}, nil, nil, collab.GraphPoint{0, 0})
						cs.addAt = &pt
						a.canvasOpenInspector("add", "", proj)
					}
				}
				if m.Item("适应视图").Chosen() {
					cs.fitView(cs.lastW, cs.lastH, hasMods)
				}
			}
		})

		if x, y, over := canvasBox.PointerPosition(); over && canvasBox.Hovered() && cs.gesture == cvGestureNone {
			gx, gy := cs.localToGraph(x, y)
			preview := func(info string) {
				ui.TooltipBase(c, canvasBox, func(tip ui.Element) {
					tip.AttachTo(canvasBox, ui.AnchorTopLeft, ui.AnchorTopLeft).Margin(y+14, 0, 0, x+12).MaxWidth(300).Padding(12).Radius(9).Background(cp.surfaceRaised).Border(1, cp.lineStrong).Children(func() {
						ui.Text(c, info).FontSize(13).FixedLineHeight(20).TextColor(cp.ink).Wrap()
					})
				})
			}
			if id := cs.hitNode(gx, gy); id != "" {
				n := cs.preview.Nodes[cs.preview.NodeByID[id]]
				info := n.Title + "\n" + cs.statusText[id] + " · " + cs.detailText[id]
				if desc := cs.descText[id]; desc != "" {
					info += "\n" + desc
				}
				preview(info)
			} else if id := cs.hitModuleHeader(gx, gy); id != "" {
				for _, m := range cs.preview.Modules {
					if m.ID != id {
						continue
					}
					sum := cs.preview.ModuleSummaries[id]
					info := fmt.Sprintf("%s\n完成 %d/%d", m.Name, sum.Done, sum.Total)
					if detail := cs.moduleCounts[id]; detail != "" {
						info += " · " + detail
					}
					if lead := cs.leadText[id]; lead != "" {
						info += "\n" + lead
					}
					preview(info)
					break
				}
			}
		}
		canvasBox.Draw(func(painter *ui.Painter, r ui.Rect) {
			if r.W <= 0 || r.H <= 0 {
				return
			}
			cs.lastX, cs.lastY, cs.lastW, cs.lastH = r.X, r.Y, r.W, r.H
			if cs.fittedProjID != proj.ProjectID {
				cs.fittedProjID = proj.ProjectID
				cs.fitView(r.W, r.H, hasMods)
			}
			if !editing && cur.TaskID != "" && cs.selectedID != cur.TaskID {
				cs.selectSingle(cur.TaskID)
				cs.ensureNodeVisible(cur.TaskID)
			}
			cs.paint(painter, r, a.collabTheme(p), editing, stale)
		})

		if !editing {
			ui.Column(c.Key("cv-controls")).Absolute().Left(14).Bottom(14).Radius(6).Background(cp.surface).Border(1, cp.line).Clip().Children(func() {
				if button("cv-zoom-in", "+", btnGhost, false) {
					cs.setZoomCentered(cs.zoom*1.2, hasMods)
				}
				cpDivider(c, cp)
				if button("cv-zoom-out", "−", btnGhost, false) {
					cs.setZoomCentered(cs.zoom/1.2, hasMods)
				}
				cpDivider(c, cp)
				if mgBtn(c.Key("cv-fit"), p, btnOpt{V: btnGhost, IconOnly: true, Icon: icRefresh, Label: "适应视图", Sm: true}).Clicked() {
					cs.fitView(cs.lastW, cs.lastH, hasMods)
				}
			})
			ui.Row(c.Key("cv-select")).Absolute().Right(14).Bottom(14).Background(cp.surface).Radius(6).Children(func() {
				v := btnGhost
				if cs.boxSelectMode {
					v = btnOutline
				}
				if button("cv-box-mode", "框选", v, false) {
					cs.boxSelectMode = !cs.boxSelectMode
				}
			})
		}
		if cs.inspectorKind != "" && cs.editor != nil {
			a.collabCanvasInspector(c, p, proj, stale, button)
		}
	})
}

func (cs *collabCanvasState) paint(painter *ui.Painter, r ui.Rect, cp cpTheme, editMode, stale bool) {
	p := cp.pal
	painter.Clip(r, 12, func() {
		painter.Fill(r, cp.surfaceWell, 12)
		zoom := cs.zoom
		z := float32(zoom)
		panX, panY := cs.panX, cs.panY
		vx0, vy0 := panX, panY
		vx1, vy1 := panX+float64(r.W)/zoom, panY+float64(r.H)/zoom

		toWinX := func(gx float64) float32 { return r.X + float32((gx-panX)*zoom) }
		toWinY := func(gy float64) float32 { return r.Y + float32((gy-panY)*zoom) }

		// 1. CollabPanel dot-matrix canvas background (grid lines when zoomed very far out).
		step := 24.0
		if step*zoom < 14 {
			step = 48.0
		}
		if step*zoom < 14 {
			step = 100.0
		}
		startX := math.Floor(vx0/step) * step
		startY := math.Floor(vy0/step) * step
		if step*zoom >= 16 && (vx1-vx0)/step <= 90 && (vy1-vy0)/step <= 70 {
			dotR := max(float32(1), min(float32(1.5), float32(1.2*zoom)))
			for gx := startX; gx <= vx1; gx += step {
				wx := toWinX(gx)
				for gy := startY; gy <= vy1; gy += step {
					painter.FillCircle(wx, toWinY(gy), dotR, cp.canvasDots)
				}
			}
		} else {
			gridCol := cp.line.Alpha(0.55)
			for gx := startX; gx <= vx1; gx += step {
				wx := toWinX(gx)
				painter.Line(wx, r.Y, wx, r.Y+r.H, 1, gridCol)
			}
			for gy := startY; gy <= vy1; gy += step {
				wy := toWinY(gy)
				painter.Line(r.X, wy, r.X+r.W, wy, 1, gridCol)
			}
		}

		// 2. Module frames (drawn behind edges & tasks).
		collapsed := cs.collapsed()
		for _, m := range cs.preview.Modules {
			mr, ok := cs.preview.ModuleRects[m.ID]
			if !ok {
				continue
			}
			if mr.X+mr.W < vx0 || mr.X > vx1 || mr.Y+mr.H < vy0 || mr.Y > vy1 {
				continue
			}
			wr := ui.Rect{X: toWinX(mr.X), Y: toWinY(mr.Y), W: float32(mr.W * zoom), H: float32(mr.H * zoom)}
			bg := cp.surfaceSubtle.Alpha(0.85)
			bc := cp.lineStrong
			if cs.pickingModuleID == m.ID {
				bc = cp.brand
				bg = cp.brandSoft.Alpha(0.5)
			}
			modRad := 14 * z
			painter.Fill(wr, bg, modRad)
			if collapsed {
				cs.paintModuleOverview(painter, cp, wr, modRad, m)
			} else if wr.W > 20 && wr.H > 16 {
				painter.Clip(wr, modRad, func() {
					padX := max(float32(6), 12*z)
					padY := max(float32(5), 10*z)
					innerW := wr.W - 2*padX
					if innerW <= 6 {
						return
					}
					fs := max(float32(8.5), min(float32(13), 12*z))
					sum := cs.preview.ModuleSummaries[m.ID]
					header := fmt.Sprintf("%s  (%d/%d)", m.Name, sum.Done, sum.Total)
					hdr, _, hh := cvFitLine(painter, header, fs, 600, innerW)
					curY := wr.Y + padY
					if hdr != "" && curY+hh <= wr.Y+wr.H-2 {
						cvDrawLine(painter, wr.X+padX, curY, hdr, fs, 600, cp.ink)
						curY += hh + max(float32(4), 6*z)
					}
					if lt := cs.leadText[m.ID]; lt != "" && zoom >= 0.5 {
						bandBottom := wr.Y + float32(collab.ModulePadTop)*z - 4
						ltSz := max(float32(8.5), min(float32(11), 10.5*z))
						fittedLT, _, lh := cvFitLine(painter, lt, ltSz, 450, innerW)
						if fittedLT != "" && curY+lh <= bandBottom {
							cvDrawLine(painter, wr.X+padX, curY, fittedLT, ltSz, 450, cp.muted)
						}
					}
				})
			}
			painter.Stroke(wr, bc, modRad, 1)
		}

		// 3. Orthogonal dependency edges with viewport culling.
		for i := range cs.edgeGeoms {
			eg := &cs.edgeGeoms[i]
			if eg.maxX < vx0-16 || eg.minX > vx1+16 || eg.maxY < vy0-16 || eg.minY > vy1+16 {
				continue
			}
			col := cp.canvasEdge
			w := max(float32(1.2), float32(1.6)*z)
			switch eg.flow {
			case "flowing":
				col = cp.done.dot
			case "review":
				col = cp.inReview.dot
			case "stuck":
				col = cp.danger.dot
			}
			if eg.key == cs.selectedEdge {
				col = cp.brand
				w = max(float32(2.2), 2.8*z)
			}
			for j := 0; j+1 < len(eg.pts); j++ {
				x0, y0 := toWinX(eg.pts[j][0]), toWinY(eg.pts[j][1])
				x1, y1 := toWinX(eg.pts[j+1][0]), toWinY(eg.pts[j+1][1])
				painter.Line(x0, y0, x1, y1, w, col)
			}
			// Arrowhead chevron at target end.
			last := eg.pts[len(eg.pts)-1]
			ax, ay := toWinX(last[0]), toWinY(last[1])
			ar := max(float32(3.5), 5.5*z)
			painter.StrokePolyline([][2]float32{{ax - ar, ay - ar*0.7}, {ax, ay}, {ax - ar, ay + ar*0.7}}, w, col)
			if eg.flow == "review" || eg.flow == "stuck" {
				painter.FillCircle(ax-ar*1.6, ay, max(float32(2), 3*z), col)
			}
			if zoom >= 0.55 {
				lbl := ""
				if eg.isModule {
					lbl = eg.modLabel
				} else if eg.threshold == "InReview" {
					lbl = "待审核即可"
				}
				if lbl != "" {
					mx, my := toWinX(eg.midX), toWinY(eg.midY)
					bSz := max(float32(8), min(float32(10.5), 10*z))
					tw, th := painter.MeasureText(0, ui.Span{Text: lbl, Size: bSz, Weight: 550})
					bw, bh := tw+10, th+4
					br := ui.Rect{X: mx - bw/2, Y: my - bh/2, W: bw, H: bh}
					painter.Fill(br, cp.surface.Alpha(0.94), bh/2)
					painter.Stroke(br, cp.line, bh/2, 1)
					cvDrawLine(painter, mx-tw/2, my-th/2, lbl, bSz, 550, col)
				}
			}
		}

		// 4. Visible task & milestone cards.
		showStatus := zoom >= 0.48
		showDesc := zoom >= 0.62
		for i := range cs.preview.Nodes {
			n := &cs.preview.Nodes[i]
			if collapsed && n.ModuleID != nil {
				if _, ok := cs.preview.ModuleRects[*n.ModuleID]; ok {
					continue
				}
			}
			if n.PosX+collab.GraphCardW < vx0 || n.PosX > vx1 || n.PosY+collab.GraphCardH < vy0 || n.PosY > vy1 {
				continue
			}
			cr := ui.Rect{X: toWinX(n.PosX), Y: toWinY(n.PosY), W: float32(collab.GraphCardW * zoom), H: float32(collab.GraphCardH * zoom)}
			tone := cp.toneFor(n.State)
			bg := cp.surfaceRaised
			bc := cp.line
			bw := float32(1)
			switch {
			case n.IsDraft:
				bg = cp.brandSoft.Alpha(0.55)
				bc = cp.brand.Alpha(0.65)
			case n.State == "Locked":
				bg = cp.surfaceSubtle
				bc = cp.lineStrong
			case n.State == "Done" && n.CompletionStale:
				tone = cp.stale
				bc = cp.stale.border
			case n.State == "Done":
				bc = cp.done.border
			case n.State == "InReview":
				bc = cp.inReview.border
			case n.AwaitingUpstream:
				bc = cp.inReview.dot.Alpha(0.7)
			case n.State == "InProgress":
				bc = cp.inProgress.border
			}
			rad := 12 * z
			if cs.selectedSet[n.ID] {
				ring := ui.Rect{X: cr.X - 3*z, Y: cr.Y - 3*z, W: cr.W + 6*z, H: cr.H + 6*z}
				painter.Fill(ring, cp.brand.Alpha(0.16), rad+2*z)
				bc = cp.brand
				bw = 2
			}
			if cs.pickingModuleID != "" && (n.ModuleID == nil || *n.ModuleID != cs.pickingModuleID) {
				bc = cp.primary
				bw = 1.8
			}
			painter.Fill(cr, bg, rad)
			painter.Clip(cr, rad, func() {
				if n.AwaitingUpstream {
					painter.Fill(ui.Rect{X: cr.X + 8*z, Y: cr.Y, W: max(float32(0), cr.W-16*z), H: max(float32(2), 3*z)}, cp.inReview.dot, 2*z)
				}
				padX := max(float32(5), 14*z)
				padY := max(float32(2), 4*z)
				innerW := cr.W - 2*padX
				if innerW <= 6 {
					return
				}
				titleCol := cp.ink
				if n.State == "Locked" {
					titleCol = cp.muted
				}
				if !showStatus {
					// At minimum zoom there are only 34×15 DIPs. Keep an identifier
					// and a status stripe; the pointer reveals the full caption.
					painter.Fill(ui.Rect{X: cr.X, Y: cr.Y, W: 3, H: cr.H}, tone.dot, 1)
					tSz := min(float32(11), max(float32(8), cr.H*.46))
					tStr, _, th := cvFitLine(painter, cs.nodeTitle[n.ID], tSz, 600, cr.W-7)
					if tStr != "" {
						ty := cr.Y + (cr.H-th)/2
						cvDrawLine(painter, cr.X+5, ty, tStr, tSz, 600, titleCol)
					}
					return
				}
				curY := cr.Y + padY
				// Measured status pill with vertically centered dot + text.
				stSz := max(float32(8), 12*z)
				dotR := max(float32(2), 2.8*z)
				pillPadL := max(float32(5), 7*z)
				dotGap := max(float32(4), 5*z)
				pillPadR := max(float32(5), 8*z)
				textLead := pillPadL + dotR*2 + dotGap
				stStr, stW, stH := cvFitLine(painter, cs.statusText[n.ID], stSz, 600, innerW-textLead-pillPadR)
				if stStr != "" {
					pillH := max(stH+max(float32(3), 4*z), 18*z)
					pillW := min(innerW, textLead+stW+pillPadR)
					pillR := ui.Rect{X: cr.X + padX, Y: curY, W: pillW, H: pillH}
					painter.Fill(pillR, tone.bg, pillH/2)
					painter.Stroke(pillR, tone.border, pillH/2, 1)
					painter.FillCircle(pillR.X+pillPadL+dotR, pillR.Y+pillH/2, dotR, tone.dot)
					cvDrawLine(painter, pillR.X+textLead, pillR.Y+(pillH-stH)/2, stStr, stSz, 600, tone.fg)
					curY += pillH + max(float32(1), 2*z)
				}
				{
					tSz := max(float32(10), 14*z)
					tStr, _, th := cvFitLine(painter, cs.nodeTitle[n.ID], tSz, 600, innerW)
					if tStr != "" && curY+th <= cr.Y+cr.H-3 {
						cvDrawLine(painter, cr.X+padX, curY, tStr, tSz, 600, titleCol)
						curY += th
					}
				}
				showDetail := zoom >= 0.72
				bottomLimit := cr.Y + cr.H - padY
				if showDetail {
					dt := cs.detailText[n.ID]
					dSz := max(float32(8), 11*z)
					dStr, _, dh := cvFitLine(painter, dt, dSz, 450, innerW)
					detY := cr.Y + cr.H - padY - dh
					if dStr != "" && detY >= curY+1 {
						cvDrawLine(painter, cr.X+padX, detY, dStr, dSz, 450, cp.muted)
						bottomLimit = detY - 1
					}
				}
				if showDesc {
					if d := cs.descText[n.ID]; d != "" {
						descSz := max(float32(8), 11*z)
						descStr, _, descH := cvFitLine(painter, d, descSz, 450, innerW)
						// MyGo includes font leading on both sides. Center the glyphs in the free row, not another full line box.
						if descStr != "" && bottomLimit-curY >= descSz+1 {
							cvDrawLine(painter, cr.X+padX, (curY+bottomLimit-descH)/2, descStr, descSz, 450, cp.muted)
						}
					}
				}
			})
			if n.IsDraft || n.State == "Locked" {
				painter.StrokeDashed(cr, bc, rad, bw)
			} else {
				painter.Stroke(cr, bc, rad, bw)
			}
			// Connection ports in edit mode.
			if editMode && !stale && zoom >= 0.35 {
				pr := max(float32(3.5), 5*z)
				// Left input port.
				painter.FillCircle(cr.X, cr.Y+cr.H/2, pr, p.MutedForeground.Alpha(0.75))
				// Right output port (highlighted on hover/connect).
				outCol := p.Primary.Alpha(0.85)
				if cs.hoverPortNode == n.ID || cs.connectFromID == n.ID {
					outCol = p.Primary
					pr *= 1.35
				}
				painter.FillCircle(cr.X+cr.W, cr.Y+cr.H/2, pr, outCol)
			}
		}

		// 5. Alignment guides while dragging.
		if len(cs.guides) > 0 {
			gc := p.Primary.Alpha(0.8)
			for _, g := range cs.guides {
				if g.Axis == 'x' {
					wx := toWinX(g.At)
					painter.Line(wx, toWinY(g.From), wx, toWinY(g.To), 1, gc)
				} else {
					wy := toWinY(g.At)
					painter.Line(toWinX(g.From), wy, toWinX(g.To), wy, 1, gc)
				}
			}
		}

		// 6. Rubber-band connection wire.
		if cs.gesture == cvGestureConnect && cs.connectFromID != "" {
			if idx, ok := cs.preview.NodeByID[cs.connectFromID]; ok {
				src := cs.preview.Nodes[idx]
				pts := orthogonalEdgePts(src.PosX+collab.GraphCardW, src.PosY+collab.GraphCardH/2, cs.connectGX, cs.connectGY)
				for j := 0; j+1 < len(pts); j++ {
					painter.Line(toWinX(pts[j][0]), toWinY(pts[j][1]), toWinX(pts[j+1][0]), toWinY(pts[j+1][1]), 2, p.Primary)
				}
			}
		}

		// 7. Marquee box-selection rectangle.
		if cs.gesture == cvGestureMarquee {
			mx := r.X + min(cs.dragStartLX, cs.dragCurLX)
			my := r.Y + min(cs.dragStartLY, cs.dragCurLY)
			mw := float32(math.Abs(float64(cs.dragCurLX - cs.dragStartLX)))
			mh := float32(math.Abs(float64(cs.dragCurLY - cs.dragStartLY)))
			mr := ui.Rect{X: mx, Y: my, W: mw, H: mh}
			painter.Fill(mr, p.Primary.Alpha(0.12), 2)
			painter.StrokeDashed(mr, p.Primary, 2, 1.2)
		}

		// Empty state hint.
		if len(cs.preview.Nodes) == 0 {
			painter.Text(r.X+24, r.Y+24, "没有可见的任务节点。", 13, p.MutedForeground)
		}
	})
}

// Module bounds follow the visible tasks, so two modules at the same zoom
// can have very different amounts of room. Fit the overview in screen DIPs.
func (cs *collabCanvasState) paintModuleOverview(p *ui.Painter, cp cpTheme, r ui.Rect, radius float32, m collab.ProjectModuleView) {
	sum := cs.preview.ModuleSummaries[m.ID]
	p.Clip(r, radius, func() {
		pad := min(float32(14), r.W*.065, r.H*.09)
		x, y, w := r.X+pad, r.Y+pad, r.W-2*pad
		bottom := r.Y + r.H - pad
		line := func(s string, size float32, weight int, color ui.Color) {
			if s == "" || y+size > bottom {
				return
			}
			label, _, h := cvFitLine(p, s, size, weight, w)
			if label == "" {
				return
			}
			cvDrawLine(p, x, y+(size-h)/2, label, size, weight, color)
			y += size + max(float32(3), size*.45)
		}
		fs := min(float32(15), max(float32(8), min(r.H*.18, r.W*.1)))
		if r.H < 32 {
			line(m.Name, 8, 650, cp.ink)
			y = r.Y + r.H - 10
			line(fmt.Sprintf("%d/%d", sum.Done, sum.Total), 7, 550, cp.muted)
			return
		}
		line(m.Name, fs, 650, cp.ink)
		barH := min(float32(6), max(float32(2), r.H*.05))
		bar := ui.Rect{X: x, Y: y, W: w, H: barH}
		p.Fill(bar, cp.lineStrong, barH/2)
		if sum.Done > 0 {
			bar.W *= float32(sum.Done) / float32(sum.Total)
			p.Fill(bar, cp.done.dot, barH/2)
		}
		y += barH + max(float32(2), fs*.4)
		stats := fmt.Sprintf("%d/%d", sum.Done, sum.Total)
		if w >= 78 {
			stats = "完成 " + stats
		}
		if w >= 210 && cs.moduleCounts[m.ID] != "" {
			stats += " · " + cs.moduleCounts[m.ID]
		}
		small := min(float32(12), max(float32(8), fs*.85))
		line(stats, small, 600, cp.ink)
		if w < 210 {
			line(cs.moduleCounts[m.ID], small, 500, cp.muted)
		}
		line(cs.leadText[m.ID], small, 450, cp.muted)
		if sum.Total == 0 {
			line("暂无任务", small, 450, cp.muted)
		} else if cs.editor == nil && w >= 114 {
			line("点击或放大查看分工", small, 450, cp.brand)
		}
	})
}

// cvFitLine measures s at (size, weight) and binary-searches a "…" truncation so width <= maxW.
func cvFitLine(painter *ui.Painter, s string, size float32, weight int, maxW float32) (fitted string, w, h float32) {
	if maxW <= 4 || s == "" {
		return "", 0, 0
	}
	w, h = painter.MeasureText(0, ui.Span{Text: s, Size: size, Weight: weight})
	if w <= maxW {
		return s, w, h
	}
	ellW, ellH := painter.MeasureText(0, ui.Span{Text: "…", Size: size, Weight: weight})
	if h == 0 {
		h = ellH
	}
	if ellW > maxW {
		return "", 0, h
	}
	runes := []rune(s)
	lo, hi := 0, len(runes)-1
	best := "…"
	bestW := ellW
	for lo <= hi {
		mid := (lo + hi) / 2
		cand := string(runes[:mid]) + "…"
		cw, ch := painter.MeasureText(0, ui.Span{Text: cand, Size: size, Weight: weight})
		if ch > 0 {
			h = ch
		}
		if cw <= maxW {
			best = cand
			bestW = cw
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return best, bestW, h
}

func cvDrawLine(painter *ui.Painter, x, y float32, s string, size float32, weight int, col ui.Color) {
	painter.RichText(x, y, 0, ui.Span{Text: s, Size: size, Weight: weight, Color: col})
}

func (a *App) collabCanvasInspector(c *ui.Context, p *theme.Palette, proj *collab.ProjectProjection, stale bool, button func(string, string, btnVariant, bool) bool) {
	cs := &a.collab.native.ws.canvas
	avail := !stale && !cs.saveBusy
	ui.Scroll(c.Key("cv-insp-scroll")).Width(290).Shrink(0).FillHeight().MinHeight(0).Radius(swCardRadius).Border(1, p.Border).Children(func() {
		ui.Column(c).FillWidth().Padding(12).Gap(8).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Children(func() {
				title := "属性编辑"
				switch cs.inspectorKind {
				case "add":
					title = "新增节点"
				case "details":
					title = "节点内容"
				case "checklist":
					title = "检查清单"
				case "join":
					title = "汇合条件"
				case "schedule":
					title = "开放时间与手动放行"
				case "modules":
					title = "模块管理"
				}
				ui.Text(c, title).FontWeight(600).TextColor(p.Foreground).Grow(1)
				if button("cvi-close", "关闭", btnGhost, false) {
					cs.inspectorKind = ""
				}
			})

			switch cs.inspectorKind {
			case "add":
				artGInput(c.Key("cvi-add-title"), p, &cs.formTitle, "节点标题（必填）", 32).FillWidth()
				refs := cpRefScope{app: a, project: proj.ProjectID, nodes: proj.Nodes, noMentions: true}
				refs.editor(c, a.collabTheme(p), "cvi-add-desc", &cs.formDesc, "节点描述（可选）", 4)
				ui.Text(c, "保存新节点后，可在节点内容中提醒成员和添加附件。").FontSize(12).Wrap().TextColor(p.MutedForeground)
				if proj.Capabilities.CanSetInitialDue {
					artGInput(c.Key("cvi-add-due"), p, &cs.formDue, "截止时间 YYYY-MM-DDTHH:MM（可选）", 32).FillWidth()
				}
				if button("cvi-add-ok", "添加到草稿", btnPrimary, !avail || strings.TrimSpace(cs.formTitle) == "") {
					nid := collab.NewUUID()
					title := strings.TrimSpace(cs.formTitle)
					desc := strings.TrimSpace(cs.formDesc)
					op := collab.GraphOp{Type: "node.create", NodeID: nid, Title: title, Description: desc}
					if due := strings.TrimSpace(cs.formDue); due != "" && proj.Capabilities.CanSetInitialDue {
						op = collab.GraphOp{Type: "node.create.due", NodeID: nid, Title: title, Description: desc, ExpectedTimeZone: proj.TimeZone, LocalDueAt: due}
					}
					cs.editor.AddNodeWithPos(cs.addAt, proj, op)
					cs.addAt = nil
					cs.formTitle = ""
					cs.formDesc = ""
					cs.formDue = ""
					cs.selectSingle(nid)
					cs.invalidateCache()
					cs.notice = "已添加草稿节点：" + title
				}

			case "details", "checklist", "join", "schedule":
				idx, ok := cs.preview.NodeByID[cs.inspectorNodeID]
				if !ok {
					ui.Text(c, "所选节点已不在画布中。").TextColor(p.MutedForeground)
					return
				}
				node := cs.preview.Nodes[idx]
				unstarted := node.IsDraft || ((node.State == "Locked" || node.State == "Ready") && node.StartedAt == nil)
				ui.Row(c).Gap(4).Wrap().Children(func() {
					for _, tb := range []struct{ k, l string }{
						{"details", "内容"}, {"checklist", "清单"}, {"join", "汇合"}, {"schedule", "开放"},
					} {
						v := btnGhost
						if cs.inspectorKind == tb.k {
							v = btnOutline
						}
						if button("cvi-tab-"+tb.k, tb.l, v, false) {
							a.canvasOpenInspector(tb.k, node.ID, proj)
						}
					}
				})
				switch cs.inspectorKind {
				case "details":
					artGInput(c.Key("cvi-det-title"), p, &cs.formTitle, "标题", 32).FillWidth()
					refs := cpRefScope{app: a, project: proj.ProjectID, nodes: proj.Nodes, noMentions: node.IsDraft}
					if !node.IsDraft {
						state := cs.nodeNote
						if state == nil || state.detail == nil || state.err != "" {
							if state != nil && state.err != "" {
								ui.Text(c, state.err).TextColor(p.Destructive).Wrap()
								if button("cvi-retry", "重新读取节点", btnOutline, !avail) {
									a.loadCanvasNote(proj.ProjectID, node.ID)
								}
							} else {
								ui.Text(c, "正在读取节点内容…").TextColor(p.MutedForeground)
							}
							return
						}
						refs.members, refs.refs = state.detail.Mentionable, state.detail.GiteaReferences
					}
					refs.editor(c, a.collabTheme(p), "cvi-det-desc-"+node.ID, &cs.formDesc, "描述", 4)
					if node.IsDraft {
						ui.Text(c, "保存节点后可提醒成员和添加附件。").FontSize(12).Wrap().TextColor(p.MutedForeground)
					} else if cs.nodeNote.detail.Capabilities.CanAttachCommentFiles {
						a.collabUploadQueueView(c, p, "node-description", proj.ProjectID, node.ID, nil, !avail, button)
						ui.Text(c, "附件会立即上传，应用到草稿并保存编辑后才会发布。").FontSize(12).Wrap().TextColor(p.MutedForeground)
					}
					if button("cvi-det-apply", "应用标题与描述", btnPrimary, !avail || cs.nodeUploads.blocked("node-description") || strings.TrimSpace(cs.formTitle) == "") {
						op := collab.GraphOp{Type: "node.update", NodeID: node.ID, Title: strings.TrimSpace(cs.formTitle), Description: cs.formDesc}
						if !node.IsDraft {
							cs.applyCanvasNote(&op)
						}
						cs.editor.AddOps(op)
						cs.inspectorKind = ""
						cs.invalidateCache()
					}
					if unstarted && button("cvi-ms-toggle", map[bool]string{true: "切换为普通任务", false: "切换为里程碑"}[node.Milestone], btnOutline, !avail) {
						cs.editor.AddOps(collab.GraphOp{Type: "milestone.set", NodeID: node.ID, Milestone: !node.Milestone})
						cs.invalidateCache()
					}
					if !node.Milestone {
						ui.Text(c, "交付要求").FontSize(12).TextColor(p.MutedForeground)
						ui.Row(c).Gap(4).Wrap().Children(func() {
							for _, dk := range []string{"PullRequest", "Files", "Link", "Text"} {
								v := btnGhost
								if node.Deliverable == dk {
									v = btnOutline
								}
								if button("cvi-dlv-"+dk, collab.DeliverableText(dk), v, !avail) {
									cs.editor.AddOps(collab.GraphOp{Type: "deliverable.set", NodeID: node.ID, Deliverable: dk})
									cs.invalidateCache()
								}
							}
						})
					}
					if len(cs.preview.Modules) > 0 {
						ui.Text(c, "所属模块").FontSize(12).TextColor(p.MutedForeground)
						v := btnGhost
						if node.ModuleID == nil {
							v = btnOutline
						}
						if button("cvi-mod-none", "不属于模块", v, !avail) {
							cs.editor.AddOps(collab.GraphOp{Type: "module.set", NodeID: node.ID, NodeModuleID: nil})
							cs.invalidateCache()
						}
						for _, m := range cs.preview.Modules {
							mv := btnGhost
							if node.ModuleID != nil && *node.ModuleID == m.ID {
								mv = btnOutline
							}
							if button("cvi-mod-"+m.ID, m.Name, mv, !avail) {
								mid := m.ID
								cs.editor.AddOps(collab.GraphOp{Type: "module.set", NodeID: node.ID, NodeModuleID: &mid})
								cs.invalidateCache()
							}
						}
					}
				case "checklist":
					for i := range cs.clDraft.items {
						it := cs.clDraft.items[i]
						ui.Row(c.Key("cvicl-" + it.ID)).Gap(6).AlignItems(ui.Center).Children(func() {
							req := "选填"
							if it.Required {
								req = "必做"
							}
							ui.Text(c, req+" · "+it.Text).TextColor(p.Foreground).Grow(1).Wrap()
							if button("cvicl-del-"+it.ID, "删", btnGhost, !avail) {
								cs.clDraft.items = append(cs.clDraft.items[:i], cs.clDraft.items[i+1:]...)
							}
						})
					}
					artGInput(c.Key("cvi-cl-new"), p, &cs.clNewText, "新增检查项…", 30).FillWidth()
					ui.Row(c).Gap(6).Children(func() {
						reqV := btnGhost
						if cs.clNewReq {
							reqV = btnOutline
						}
						if button("cvi-cl-req", "必做", reqV, !avail) {
							cs.clNewReq = !cs.clNewReq
						}
						if button("cvi-cl-add", "加入列表", btnOutline, !avail || strings.TrimSpace(cs.clNewText) == "") {
							cs.clDraft.items = append(cs.clDraft.items, collab.ChecklistItemInput{ID: collab.NewUUID(), Text: strings.TrimSpace(cs.clNewText), Required: cs.clNewReq})
							cs.clNewText = ""
						}
					})
					if button("cvi-cl-apply", "应用检查清单到草稿", btnPrimary, !avail) {
						cs.editor.AddOps(collab.GraphOp{Type: "checklist.set", NodeID: node.ID, Items: cs.clDraft.items})
						cs.invalidateCache()
					}
				case "join":
					hasPred := false
					for _, e := range cs.preview.Edges {
						if e.ToNodeID == node.ID {
							hasPred = true
							break
						}
					}
					if !hasPred {
						ui.Text(c, "该节点还没有前驱依赖。").TextColor(p.MutedForeground)
					} else {
						curJoin := "ALL"
						if node.ConfiguredJoin != nil {
							curJoin = *node.ConfiguredJoin
						}
						for _, j := range []string{"ALL", "ANY"} {
							v := btnGhost
							if curJoin == j {
								v = btnOutline
							}
							if button("cvi-join-"+j, collab.JoinText(j), v, !avail) {
								cs.editor.AddOps(collab.GraphOp{Type: "gate.update", NodeID: node.ID, ExpectedVersion: node.Version, Join: j})
								cs.invalidateCache()
							}
						}
					}
				case "schedule":
					ui.Text(c, "开放时间（"+proj.TimeZone+"）").FontSize(12).TextColor(p.MutedForeground)
					artGInput(c.Key("cvi-open-at"), p, &cs.formOpenAt, "YYYY-MM-DDTHH:MM（留空清除）", 32).FillWidth()
					if button("cvi-open-apply", "应用开放时间到草稿", btnOutline, !avail) {
						var val *string
						if s := strings.TrimSpace(cs.formOpenAt); s != "" {
							val = &s
						}
						cs.editor.AddOps(collab.GraphOp{Type: "gate.time.update", NodeID: node.ID, ExpectedVersion: node.Version, ExpectedTimeZone: proj.TimeZone, LocalOpenAt: val})
						cs.invalidateCache()
					}
					curReq := node.ConfiguredManualReleaseReq != nil && *node.ConfiguredManualReleaseReq
					lbl := "要求教师手动放行：否（点击开启）"
					if curReq {
						lbl = "要求教师手动放行：是（点击关闭）"
					}
					if button("cvi-manual-toggle", lbl, btnOutline, !avail) {
						cs.editor.AddOps(collab.GraphOp{Type: "gate.manual.update", NodeID: node.ID, ExpectedVersion: node.Version, Required: !curReq})
						cs.invalidateCache()
					}
				}

			case "modules":
				artGInput(c.Key("cvi-mod-new"), p, &cs.modNewName, "新模块名称", 30).FillWidth()
				if button("cvi-mod-add", "添加模块", btnPrimary, !avail || strings.TrimSpace(cs.modNewName) == "") {
					cs.editor.AddOps(collab.GraphOp{Type: "module.add", ModuleID: collab.NewUUID(), Name: strings.TrimSpace(cs.modNewName)})
					cs.modNewName = ""
					cs.invalidateCache()
				}
				for _, m := range cs.preview.Modules {
					mod := m
					ui.Row(c.Key("cvim-" + mod.ID)).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, fmt.Sprintf("%s（%d）", mod.Name, cs.preview.ModuleSummaries[mod.ID].Total)).TextColor(p.Foreground).Grow(1)
						if button("cvim-pick-"+mod.ID, "点选加入", btnGhost, !avail) {
							cs.pickingModuleID = mod.ID
						}
						if button("cvim-del-"+mod.ID, "删", btnGhost, !avail) {
							cs.editor.AddOps(collab.GraphOp{Type: "module.remove", ModuleID: mod.ID})
							cs.invalidateCache()
						}
					})
				}
			}
		})
	})
}

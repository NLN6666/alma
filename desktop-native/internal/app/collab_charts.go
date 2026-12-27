package app

import (
	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"math"
	"strconv"
	"time"
)

func panelInstant(value *string) time.Time {
	if value == nil {
		return time.Time{}
	}
	instant, _ := time.Parse(time.RFC3339Nano, *value)
	return instant
}
func panelTime(value *string, zone string) string {
	t := panelInstant(value)
	if t.IsZero() {
		return "未设置"
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return *value
	}
	return t.In(loc).Format("2006-01-02 15:04")
}

type panelTimeline struct {
	start, end, now time.Time
	scheduled       bool
}
type panelTimeDrag struct {
	node           string
	origin, perDay float32
	move           bool
	days           int
	version        collab.Int64
}

func planStart(t collab.ProjectTaskView) *string {
	if t.PlannedStartAt != nil {
		return t.PlannedStartAt
	}
	return t.EffectiveOpenAt
}
func (a panelTimeline) drag(ws *collabWorkspaceState, t collab.ProjectTaskView, ev ui.InputEvent) bool {
	drag := &ws.timeDrag
	switch ev.Kind {
	case ui.InputPointerDown:
		if ev.Button != 0 || ev.Y > 16 || ws.timelineWidth <= 0 || ws.timelineBusy || t.DueAt == nil {
			return false
		}
		r := ui.Rect{W: ws.timelineWidth}
		end := a.x(r, panelInstant(t.DueAt))
		start := end
		if v := planStart(t); v != nil {
			start = a.x(r, panelInstant(v))
		}
		if ev.X < min(start, end)-6 || ev.X > max(start, end)+6 {
			return false
		}
		*drag = panelTimeDrag{node: t.ID, origin: ev.X, perDay: r.W * float32(24/a.end.Sub(a.start).Hours()), move: t.PlannedStartAt != nil && ev.X < end-6, version: t.Version}
	case ui.InputPointerMove, ui.InputPointerUp:
		if drag.node != t.ID {
			return false
		}
		if drag.version != t.Version {
			*drag = panelTimeDrag{}
			ws.timelineNotice = "任务已更新，请重新选择改期范围。"
			return true
		}
		drag.days = int(math.Round(float64((ev.X - drag.origin) / drag.perDay)))
		if ev.Kind == ui.InputPointerUp {
			if drag.days != 0 {
				ws.timelineSel = t.ID
				ws.timelineVersion = t.Version
				ws.timelineMoveStart = drag.move
				ws.timelineShiftLat = false
				ws.timelineShiftDays = strconv.Itoa(drag.days)
				ws.timelineNotice = ""
			} else if cur := ws.current(); cur != nil {
				cur.TaskID = t.ID
			}
			*drag = panelTimeDrag{}
		}
	default:
		return false
	}
	return true
}
func shiftPanelDate(value *string, zone string, days int) string {
	t := panelInstant(value)
	if t.IsZero() || days < -365000 || days > 365000 {
		return ""
	}
	loc, err := time.LoadLocation(zone)
	if err != nil || zone == "" {
		return ""
	}
	wall := t.In(loc)
	// Shift wall time, not the UTC instant. Nonexistent hours must be rejected by the project server, not silently normalized here.
	shifted := time.Date(wall.Year(), wall.Month(), wall.Day()+days, wall.Hour(), wall.Minute(), wall.Second(), wall.Nanosecond(), time.UTC)
	if shifted.Year() < 1 || shifted.Year() > 9999 {
		return ""
	}
	return shifted.Format("2006-01-02T15:04:05.999")
}

func newPanelTimeline(tasks []collab.ProjectTaskView, now time.Time, zone string) panelTimeline {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.UTC
	}
	a := panelTimeline{start: now, end: now, now: now}
	for _, task := range tasks {
		for _, v := range []*string{planStart(task), task.StartedAt, task.DueAt, task.CompletedAt} {
			t := panelInstant(v)
			if t.IsZero() {
				continue
			}
			a.scheduled = true
			if t.Before(a.start) {
				a.start = t
			}
			if t.After(a.end) {
				a.end = t
			}
		}
	}
	a.start = a.start.In(loc).AddDate(0, 0, -1)
	a.end = a.end.In(loc).AddDate(0, 0, 1)
	return a
}
func (a panelTimeline) x(r ui.Rect, t time.Time) float32 {
	return r.X + r.W*float32(t.Sub(a.start).Seconds()/a.end.Sub(a.start).Seconds())
}
func (a panelTimeline) header(c *ui.Context, cp cpTheme) {
	ui.Row(c).FillWidth().Gap(12).Wrap().Children(func() {
		cpTagPill(c, cp, "ready", "计划（计划开始或开放时间 → 截止）")
		cpTagPill(c, cp, "inprogress", "实际（开工 → 审核通过）")
		cpTagPill(c, cp, "danger", "今天")
	})
	ui.Box(c).Height(26).FillWidth().Draw(func(p *ui.Painter, r ui.Rect) {
		count := max(1, min(int((r.W-76)/110), int(math.Ceil(a.end.Sub(a.start).Hours()/24))))
		for i := 0; i <= count; i++ {
			t := a.start.Add(a.end.Sub(a.start) / time.Duration(count) * time.Duration(i))
			cvDrawLine(p, r.X+max(float32(0), r.W-76)*float32(i)/float32(count), r.Y, t.Format("2006-01-02"), 12, 500, cp.muted)
		}
	})
}
func (a panelTimeline) bar(c *ui.Context, cp cpTheme, t collab.ProjectTaskView, ws *collabWorkspaceState, editable bool) {
	box := ui.Box(c.Key("tl-range-" + t.ID)).Height(24).FillWidth().Clip().Label(t.Title + " · 计划条")
	if editable {
		box.Focusable().HandleInput(func(ev ui.InputEvent) bool { return a.drag(ws, t, ev) })
	}
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		ws.timelineWidth = r.W
		p.Fill(r, cp.surfaceSubtle, 4)
		paint := func(start, end time.Time, y float32, color ui.Color) {
			if start.IsZero() && end.IsZero() {
				return
			}
			if start.IsZero() {
				start = end
			}
			if end.IsZero() {
				end = start
			}
			x1, x2 := a.x(r, start), a.x(r, end)
			p.Fill(ui.Rect{X: min(x1, x2), Y: r.Y + y, W: max(4, max(x1, x2)-min(x1, x2)), H: 7}, color, 3)
		}
		from, to := panelInstant(planStart(t)), panelInstant(t.DueAt)
		if d := ws.timeDrag; d.node == t.ID {
			delta := time.Duration(d.days) * 24 * time.Hour
			to = to.Add(delta)
			if d.move {
				from = from.Add(delta)
			}
		}
		paint(from, to, 3, cp.ready.dot)
		if editable && !to.IsZero() {
			x := a.x(r, to)
			p.Line(x, r.Y+1, x, r.Y+13, 3, cp.ready.dot)
		}
		start, end := panelInstant(t.StartedAt), panelInstant(t.CompletedAt)
		if !start.IsZero() && end.IsZero() {
			end = a.now
		}
		paint(start, end, 14, cp.inProgress.dot)
		x := a.x(r, a.now)
		p.Line(x, r.Y, x, r.Y+r.H, 1, cp.danger.dot)
	})
}
func panelTrend(c *ui.Context, cp cpTheme, rows []trendDay, total int) {
	ui.Row(c).Gap(8).Wrap().Children(func() {
		cpTagPill(c, cp, "ready", "计划（计划开始或开放时间 → 截止）")
		cpTagPill(c, cp, "inprogress", "已开工")
		cpTagPill(c, cp, "done", "已完成")
	})
	ui.Box(c).FillWidth().Height(172).Draw(func(p *ui.Painter, r ui.Rect) {
		h := r.H - 28
		for j := 0; j <= 4; j++ {
			y := r.Y + h*float32(j)/4
			p.Line(r.X, y, r.X+r.W, y, 1, cp.line)
		}
		colors := [3]ui.Color{cp.ready.dot, cp.inProgress.dot, cp.done.dot}
		var px float32
		var prev [3]float32
		for i, v := range rows {
			x := r.X + (r.W-8)*float32(i)/float32(max(1, len(rows)-1)) + 4
			for k, n := range []int{v.planned, v.started, v.done} {
				y := r.Y + h*(1-float32(n)/float32(max(1, total)))
				if i > 0 {
					p.Line(px, prev[k], x, y, 2, colors[k])
				}
				if len(rows) < 40 {
					p.FillCircle(x, y, 3, colors[k])
				}
				prev[k] = y
			}
			px = x
			if i == 0 || i == len(rows)-1 && r.W > 175 {
				cvDrawLine(p, min(x, r.X+r.W-78), r.Y+h+8, v.day, 12, 500, cp.muted)
			}
		}
	})
}

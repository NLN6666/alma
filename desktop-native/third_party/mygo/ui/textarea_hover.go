package ui

// TextAreaRangeHovered reports whether the pointer is on the glyphs of
// [start, end) in rune offsets. Use the painted paragraph, not the nearest
// caret: the blank area after a short line must not activate its last link.
func (e Element) TextAreaRangeHovered(start, end int) bool {
	x, y, over := e.PointerPosition()
	if !over || !e.Hovered() {
		return false
	}
	ed := e.node().st.editor
	if ed == nil || ed.area == nil || ed.password || ed.compose != "" || start < 0 || end > ed.buf.n || start >= end {
		return false
	}
	a := ed.area
	for p := ed.buf.para(start); p <= ed.buf.para(end-1); p++ {
		l := ed.buf.paras[p].layout
		if l == nil {
			continue
		}
		top := ed.originY + float32(a.hs.top(p)-a.scroll)
		if y < top || y >= top+l.Height {
			continue
		}
		base := ed.buf.start(p)
		for _, r := range l.Selection(max(start-base, 0), min(end, ed.buf.end(p))-base) {
			if x >= ed.originX+r.X && x < ed.originX+r.X+r.W && y >= top+r.Y && y < top+r.Y+r.H {
				return true
			}
		}
	}
	return false
}

package app

import (
	"context"
	"errors"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// Offsets are bytes in the exact draft which produced these candidates. The
// editor, in contrast, takes rune offsets. Never substitute into a newer draft.
type centerCompletion struct {
	text, token, kind, query string
	start, end, selected     int
	scroll                   bool
	ptr                      cmpPtrGate
}

var centerShortcuts = [...]struct{ prefix, kind string }{
	{"#PR:", "pr"}, {"#FILES:", "code"}, {"#FOLDERS:", "folder"}, {"#FILES/FOLDERS:", "paths"},
}

func centerBoundary(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune("([{,;:，；：、（【", r) || unicode.Is(unicode.Han, r)
}

func centerCompletionAt(text string, caret int) centerCompletion {
	end := cmpRuneByte(text, caret)
	before := text[:end]
	start := strings.LastIndexAny(before, "@#")
	if start < 0 || end-start > centerPickerQueryMax {
		return centerCompletion{}
	}
	if prev, _ := utf8.DecodeLastRuneInString(before[:start]); start > 0 && !centerBoundary(prev) {
		return centerCompletion{}
	}
	token := before[start:]
	if strings.ContainsAny(token, "\r\n\t") {
		return centerCompletion{}
	}
	q := centerCompletion{text: text, start: start, end: end, token: token, kind: "mention", query: token[1:]}
	if token[0] == '#' {
		q.kind = "pr"
		for _, s := range centerShortcuts {
			if len(token) < len(s.prefix) && strings.EqualFold(token, s.prefix[:len(token)]) {
				q.kind = "shortcut"
				return q
			}
			if len(token) < len(s.prefix) || !strings.EqualFold(token[:len(s.prefix)], s.prefix) {
				continue
			}
			q.kind, q.query = s.kind, token[len(s.prefix):]
			if strings.HasPrefix(q.query, "{") {
				q.query = q.query[1:]
				if strings.HasSuffix(q.query, "}") {
					q.query = strings.TrimSuffix(q.query, "}")
				} else if strings.HasPrefix(text[end:], "}") {
					q.end++
					q.token = text[start:q.end]
				}
				if strings.Contains(q.query, "}") && !strings.HasPrefix(q.query, "/") {
					return centerCompletion{}
				}
				return q
			}
			break
		}
		if len(q.query) > 2 && strings.EqualFold(q.query[:2], "pr") && centerRepoNumber.MatchString(q.query[2:]) {
			q.query = q.query[2:]
		}
	}
	if !strings.HasPrefix(q.query, "/") && strings.ContainsAny(q.query, " ,;，；。！？") {
		return centerCompletion{}
	}
	return q
}

func (s *centerState) replaceCompletion(t centerTeam, insert string) {
	u := &s.resources
	q := &u.picker.quick
	d := s.draft(t)
	if d.text != q.text {
		return
	}
	d.text = q.text[:q.start] + insert + q.text[q.end:]
	u.caretAfterEdit = utf8.RuneCountInString(q.text[:q.start]) + utf8.RuneCountInString(insert)
	if strings.HasSuffix(insert, "{}") {
		u.caretAfterEdit--
	}
	u.restoreCaret = true
}

func (s *centerState) insertCenterTrigger(t centerTeam, field ui.Element, trigger string) {
	d := s.draft(t)
	i, j := field.TextSelection()
	s.resources.picker.close()
	pos := cmpRuneByte(d.text, i)
	if prev, _ := utf8.DecodeLastRuneInString(d.text[:pos]); pos > 0 && !centerBoundary(prev) {
		trigger = " " + trigger
	}
	d.text = d.text[:pos] + trigger + d.text[cmpRuneByte(d.text, j):]
	s.resources.caretAfterEdit, s.resources.restoreCaret = i+utf8.RuneCountInString(trigger), true
}

func (a *App) startCenterCompletion(s *centerState, t centerTeam, q centerCompletion) {
	p := &s.resources.picker
	project := t.defaultProject(s.project)
	p.openFor(project, q.kind, q.query)
	p.automatic, p.quick = true, q
	if q.kind == "shortcut" {
		for _, s := range centerShortcuts {
			if strings.HasPrefix(s.prefix, strings.ToUpper(q.token)) {
				p.results = append(p.results, centerRef{Kind: s.kind, Title: s.prefix + "{}"})
			}
		}
		return
	}
	r := a.centerReader(s, t)
	a.centerPickerQueue(s, t, centerPickerDebounce, func(ctx context.Context) (centerResource, error) {
		refs, err := r.quickSearch(ctx, project, q.kind, q.query)
		return centerResource{Children: refs}, err
	}, func(out centerResource, err error) {
		switch {
		case errors.Is(err, errCenterPattern):
			p.status = "pattern"
		case err != nil:
			p.status = "read"
		default:
			p.results = out.Children
		}
	})
}

func (a *App) chooseCenterCompletion(s *centerState, t centerTeam, index int) {
	p := &s.resources.picker
	if !p.open || p.wanted != nil || index < 0 || index >= len(p.results) || p.quick.text != s.draft(t).text || !a.centerCurrent(s, t) {
		return
	}
	x := p.results[index]
	if p.kind == "shortcut" {
		s.replaceCompletion(t, x.Title)
		p.close()
		return
	}
	a.centerPickerResolve(s, t, x, false)
}

func (a *App) centerCompletionKey(s *centerState, t centerTeam, k ui.TextKey) bool {
	p := &s.resources.picker
	if !p.open || p.quick.token == "" {
		return false
	}
	if k.Key == ui.KeyEscape {
		p.close()
		return true
	}
	if k.Mods&^ui.Shift != 0 {
		return false
	}
	switch k.Key {
	case ui.KeyUp, ui.KeyDown, ui.KeyTab:
		step := 1
		if k.Key == ui.KeyUp || k.Key == ui.KeyTab && k.Mods&ui.Shift != 0 {
			step = -1
		}
		if n := len(p.results); n > 0 {
			p.quick.selected = (p.quick.selected + step + n) % n
			p.quick.scroll = true
		}
	case ui.KeyEnter:
		if k.Mods != 0 {
			return false
		}
		if k.Text() == p.quick.text {
			a.chooseCenterCompletion(s, t, p.quick.selected)
		}
	default:
		return false
	}
	return true
}

func centerCompletionIcon(kind string) *ui.SVG {
	switch kind {
	case "member", "everyone":
		return cpIcUsers
	case "bot":
		return cmpRefIcon("agent")
	case "folder", "paths":
		return luFolder
	case "pr":
		return cpIcGitPullRequest
	}
	return cmpRefIcon("file")
}

func (a *App) centerCompletionUI(c *ui.Context, p *theme.Palette, s *centerState, t centerTeam, form, field ui.Element) {
	u := &s.resources
	d := s.draft(t)
	if u.restoreCaret {
		field.Focus().SetTextSelection(u.caretAfterEdit, u.caretAfterEdit)
		u.restoreCaret = false
	}
	i, j := field.TextSelection()
	if u.lastText != d.text {
		u.lastText = d.text
		a.centerPickerChanged(s, t, d.text, i)
	}
	picker := &u.picker
	q := &picker.quick
	if !picker.open || q.token == "" {
		return
	}
	if !a.centerCurrent(s, t) || i != j || cmpRuneByte(d.text, i) < q.start || cmpRuneByte(d.text, i) > q.end {
		picker.close()
		return
	}
	bounds := form.Bounds()
	if bounds.W < 1 {
		c.AnimationFrame()
		return
	}
	const rowH = float32(34)
	h := min(float32(max(1, len(picker.results)))*rowH+14, 490, max(48, bounds.Y-20))
	open := true
	ui.PopoverBase(c.Key("team-complete"), form, &open, func(panel ui.Element) {
		panel.AttachTo(form, ui.AnchorTopStart, ui.AnchorBottomStart).Margin(0, 0, 8, 0).KeepFocus()
		menuPanel(panel, p, bounds.W).Padding(6).Height(h)
		if picker.status == "pattern" {
			centerHint(c, p, centerL("quickRegex", "Invalid pattern. Use /pattern/ to search by regular expression."))
			return
		}
		if centerPickerStatusUI(c, p, picker) {
			return
		}
		if len(picker.results) == 0 {
			centerHint(c, p, centerL("pickerNoResults", "No matching references."))
			return
		}
		moved := q.ptr.moved(panel)
		ui.Scroll(c.Key("team-matches")).FillWidth().Height(h - 14).Children(func() {
			for index, ref := range picker.results {
				title, detail := centerPickerTitle(ref), ref.Repo
				if ref.Path != "" {
					title = path.Base(ref.Path)
					if dir := path.Dir(ref.Path); dir != "." {
						detail = dir
					}
				}
				if ref.Kind == "pr" && ref.ID != "" && !strings.Contains(title, "#"+ref.ID) {
					title = "#" + ref.ID + "  " + title
				}
				kind := centerPickerKindName(ref.Kind)
				if ref.Kind == "paths" {
					kind = centerL("quickPaths", "Files and folders")
				}
				if detail == "" && ref.Project != "" {
					detail = a.roomProjectName(ref.Project)
				}
				row := ui.ButtonBase(c.Key("match-"+strconv.Itoa(index))).FillWidth().Height(rowH).Shrink(0).Radius(7).Padding(0, 10).Gap(9).AlignItems(ui.Center).Label(centerL("pickerAttach", "Add {{name}}", "name", title))
				if moved && row.Hovered() {
					q.selected = index
				}
				if q.selected == index {
					row.Background(p.Foreground.Alpha(.10))
					if q.scroll {
						row.ScrollIntoView()
						q.scroll = false
					}
				} else if row.Hovered() {
					row.Background(p.Foreground.Alpha(.05))
				}
				row.Children(func() {
					ui.Icon(c, centerCompletionIcon(ref.Kind)).Size(15, 15).Shrink(0).TextColor(p.MutedForeground)
					ui.Text(c, title).FontSize(textSm).TextColor(p.PopoverForeground).MaxWidth(max(65, bounds.W*.57)).MinWidth(0).MaxLines(1).Ellipsis("…")
					ui.Text(c, detail).FontSize(textXs).TextColor(p.MutedForeground).Grow(1).MinWidth(0).MaxLines(1).Ellipsis("…")
					ui.Text(c, kind).FontSize(textXs).TextColor(p.MutedForeground).MaxWidth(max(55, bounds.W*.24)).MaxLines(1).Ellipsis("…")
				})
				if row.Clicked() {
					a.chooseCenterCompletion(s, t, index)
					break
				}
			}
		})
	})
	if !open {
		picker.close()
	}
}

package app

import (
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/theme"
)

// CollabPanel design tokens translated 1:1 from DESIGN.md and styles.css.
// Custom ButtonBase helpers in this file intentionally style solely via cp.*
// fields (never p.Primary/p.Border/p.Muted) to keep btn_guard_test.go green.

type cpTone struct {
	fg     ui.Color
	dot    ui.Color
	bg     ui.Color
	border ui.Color
}

type cpTheme struct {
	dark          bool
	compact       bool
	shell         ui.Color
	rail          ui.Color
	surface       ui.Color
	surfaceSubtle ui.Color
	surfaceWell   ui.Color
	surfaceRaised ui.Color
	hover         ui.Color
	ink           ui.Color
	muted         ui.Color
	line          ui.Color
	lineStrong    ui.Color
	primary       ui.Color
	primaryHover  ui.Color
	onPrimary     ui.Color
	brand         ui.Color
	brandSoft     ui.Color
	brandBorder   ui.Color
	canvasDots    ui.Color
	canvasEdge    ui.Color

	locked     cpTone
	ready      cpTone
	inProgress cpTone
	inReview   cpTone
	done       cpTone
	danger     cpTone
	stale      cpTone

	pal *theme.Palette
}

func (a *App) collabTheme(base *theme.Palette) cpTheme {
	ws := &a.collab.native.ws
	dark := base != nil && base.Dark
	switch ws.colorScheme {
	case "light":
		dark = false
	case "dark":
		dark = true
	}
	var cp cpTheme
	cp.dark = dark
	cp.compact = ws.compactDensity
	if !dark {
		// Scheme A: Crisp Architectural Slate & Cobalt
		cp.shell = ui.Hex("#F1F5F9")
		cp.rail = ui.Hex("#F8FAFC")
		cp.surface = ui.Hex("#FFFFFF")
		cp.surfaceSubtle = ui.Hex("#F8FAFC")
		cp.surfaceWell = ui.Hex("#F1F5F9")
		cp.surfaceRaised = ui.Hex("#FFFFFF")
		cp.hover = ui.Hex("#E2E8F0")
		cp.ink = ui.Hex("#0F172A")
		cp.muted = ui.Hex("#475569")
		cp.line = ui.Hex("#E2E8F0")
		cp.lineStrong = ui.Hex("#CBD5E1")
		cp.primary = ui.Hex("#2563EB")
		cp.primaryHover = ui.Hex("#1D4ED8")
		cp.onPrimary = ui.Hex("#FFFFFF")
		cp.brand = ui.Hex("#4F46E5")
		cp.brandSoft = ui.Hex("#EEF2FF")
		cp.brandBorder = ui.Hex("#C7D2FE")
		cp.canvasDots = ui.Hex("#CBD5E1")
		cp.canvasEdge = ui.Hex("#64748B")

		cp.locked = cpTone{fg: ui.Hex("#475569"), dot: ui.Hex("#94A3B8"), bg: ui.Hex("#F1F5F9"), border: ui.Hex("#CBD5E1")}
		cp.ready = cpTone{fg: ui.Hex("#3730A3"), dot: ui.Hex("#4F46E5"), bg: ui.Hex("#EEF2FF"), border: ui.Hex("#C7D2FE")}
		cp.inProgress = cpTone{fg: ui.Hex("#0369A1"), dot: ui.Hex("#0284C7"), bg: ui.Hex("#E0F2FE"), border: ui.Hex("#BAE6FD")}
		cp.inReview = cpTone{fg: ui.Hex("#B45309"), dot: ui.Hex("#EA580C"), bg: ui.Hex("#FFFBEB"), border: ui.Hex("#FDE68A")}
		cp.done = cpTone{fg: ui.Hex("#047857"), dot: ui.Hex("#10B981"), bg: ui.Hex("#ECFDF5"), border: ui.Hex("#A7F3D0")}
		cp.danger = cpTone{fg: ui.Hex("#BE123C"), dot: ui.Hex("#E11D48"), bg: ui.Hex("#FFF1F2"), border: ui.Hex("#FECDD3")}
		cp.stale = cpTone{fg: ui.Hex("#6D28D9"), dot: ui.Hex("#7C3AED"), bg: ui.Hex("#F5F3FF"), border: ui.Hex("#DDD6FE")}
	} else {
		// Scheme D: Monochrome Graphite & Signal Indigo
		cp.shell = ui.Hex("#09090B")
		cp.rail = ui.Hex("#101013")
		cp.surface = ui.Hex("#16161A")
		cp.surfaceSubtle = ui.Hex("#121216")
		cp.surfaceWell = ui.Hex("#111114")
		cp.surfaceRaised = ui.Hex("#1F1F25")
		cp.hover = ui.Hex("#27272E")
		cp.ink = ui.Hex("#F4F4F5")
		cp.muted = ui.Hex("#A1A1AA")
		cp.line = ui.Hex("#27272E")
		cp.lineStrong = ui.Hex("#3F3F46")
		cp.primary = ui.Hex("#F4F4F5")
		cp.primaryHover = ui.Hex("#E4E4E7")
		cp.onPrimary = ui.Hex("#18181B")
		cp.brand = ui.Hex("#818CF8")
		cp.brandSoft = ui.Hex("#1E1F38")
		cp.brandBorder = ui.Hex("#3730A3")
		cp.canvasDots = ui.Hex("#2E2E36")
		cp.canvasEdge = ui.Hex("#71717A")

		cp.locked = cpTone{fg: ui.Hex("#A1A1AA"), dot: ui.Hex("#71717A"), bg: ui.Hex("#222228"), border: ui.Hex("#383842")}
		cp.ready = cpTone{fg: ui.Hex("#A5B4FC"), dot: ui.Hex("#818CF8"), bg: ui.RGBA(99, 102, 241, 0.14), border: ui.RGBA(129, 140, 248, 0.35)}
		cp.inProgress = cpTone{fg: ui.Hex("#7DD3FC"), dot: ui.Hex("#38BDF8"), bg: ui.RGBA(14, 165, 233, 0.14), border: ui.RGBA(56, 189, 248, 0.35)}
		cp.inReview = cpTone{fg: ui.Hex("#FCD34D"), dot: ui.Hex("#FBBF24"), bg: ui.RGBA(245, 158, 11, 0.14), border: ui.RGBA(251, 191, 36, 0.35)}
		cp.done = cpTone{fg: ui.Hex("#6EE7B7"), dot: ui.Hex("#34D399"), bg: ui.RGBA(16, 185, 129, 0.14), border: ui.RGBA(52, 211, 153, 0.35)}
		cp.danger = cpTone{fg: ui.Hex("#FDA4AF"), dot: ui.Hex("#FB7185"), bg: ui.RGBA(244, 63, 94, 0.14), border: ui.RGBA(251, 113, 133, 0.35)}
		cp.stale = cpTone{fg: ui.Hex("#C4B5FD"), dot: ui.Hex("#A78BFA"), bg: ui.RGBA(139, 92, 246, 0.14), border: ui.RGBA(167, 139, 250, 0.35)}
	}
	var cloned theme.Palette
	if base != nil {
		cloned = *base
	}
	cloned.Dark = cp.dark
	cloned.Background = cp.surface
	cloned.Foreground = cp.ink
	cloned.Card = cp.surfaceRaised
	cloned.CardForeground = cp.ink
	cloned.Popover = cp.surfaceRaised
	cloned.PopoverForeground = cp.ink
	cloned.Primary = cp.primary
	cloned.PrimaryForeground = cp.onPrimary
	cloned.Secondary = cp.surfaceWell
	cloned.SecondaryFg = cp.ink
	cloned.Muted = cp.surfaceWell
	cloned.MutedForeground = cp.muted
	cloned.Accent = cp.hover
	cloned.AccentForeground = cp.ink
	cloned.Destructive = cp.danger.dot
	cloned.Border = cp.line
	cloned.Input = cp.lineStrong
	cloned.Ring = cp.brand
	cloned.Sidebar = cp.rail
	cloned.SidebarForeground = cp.muted
	cloned.SidebarAccent = cp.surfaceRaised
	cloned.SidebarAccFg = cp.ink
	cloned.SidebarBorder = cp.line
	cloned.CodeBlockBg = cp.surfaceSubtle
	cloned.CodeBlockEdge = cp.line
	cloned.Sel = cp.hover
	cloned.Radius = 8
	cp.pal = &cloned
	return cp
}

func (cp cpTheme) toneFor(key string) cpTone {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "ready", "brand", "info", "pending_open":
		return cp.ready
	case "inprogress", "in_progress", "progress", "cyan", "active", "open":
		return cp.inProgress
	case "inreview", "in_review", "review", "amber", "warn", "warning", "pending":
		return cp.inReview
	case "done", "success", "green", "approved", "live", "verified", "merged":
		return cp.done
	case "danger", "error", "red", "failed", "failure", "overdue", "rejected", "revoked", "closed":
		return cp.danger
	case "stale", "violet", "purple":
		return cp.stale
	default:
		return cp.locked
	}
}

func (cp cpTheme) rowPadY() float32 {
	if cp.compact {
		return 8
	}
	return 12
}

func (cp cpTheme) cardPad() float32 {
	if cp.compact {
		return 14
	}
	return 18
}

func cpInitial(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return "·"
	}
	r, _ := utf8.DecodeRuneInString(s)
	return strings.ToUpper(string(r))
}

func cpShortID(id string) string {
	id = strings.TrimSpace(id)
	if len(id) <= 12 {
		return id
	}
	return id[:8]
}

// cpDivider draws a crisp 1px horizontal rule.
func cpDivider(c *ui.Context, cp cpTheme) {
	ui.Box(c).Height(1).FillWidth().Background(cp.line).Shrink(0)
}

// cpStatusPill renders CollabPanel's soft-tinted status badge with a 6px dot.
func cpStatusPill(c *ui.Context, cp cpTheme, stateKey, label string) ui.Element {
	t := cp.toneFor(stateKey)
	return ui.Row(c).Shrink(0).Padding(3, 10).Gap(6).AlignItems(ui.Center).
		Radius(999).Background(t.bg).Border(1, t.border).Children(func() {
		ui.Box(c).Size(6, 6).Radius(999).Background(t.dot).Shrink(0)
		ui.Text(c, label).FontSize(11.5).FontWeight(600).TextColor(t.fg).MaxLines(1)
	})
}

// cpTagPill renders a compact neutral or semantic chip without a leading dot.
func cpTagPill(c *ui.Context, cp cpTheme, stateKey, label string) ui.Element {
	t := cp.toneFor(stateKey)
	return ui.Row(c).Shrink(0).Padding(2, 8).AlignItems(ui.Center).
		Radius(999).Background(t.bg).Border(1, t.border).Children(func() {
		ui.Text(c, label).FontSize(11).FontWeight(600).TextColor(t.fg).MaxLines(1)
	})
}

// cpMonoChip renders a compact pill for IDs, SHAs, branches, or timezones.
func cpMonoChip(c *ui.Context, cp cpTheme, text string) ui.Element {
	return ui.Row(c).Shrink(0).Padding(2, 7).AlignItems(ui.Center).
		Radius(6).Background(cp.surfaceWell).Border(1, cp.line).Children(func() {
		ui.Text(c, text).FontSize(11.5).TextColor(cp.muted).MaxLines(1)
	})
}

func cpPageSheetMetrics(cp cpTheme) (py, px, gap float32) {
	if cp.compact {
		return 16, 20, 12
	}
	return 24, 28, 16
}

// cpPageSheet centers content inside a bounded max-width container so ultrawide monitors stay composed.
func cpPageSheet(c *ui.Context, cp cpTheme, maxW float32, fn func()) {
	py, px, gap := cpPageSheetMetrics(cp)
	ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
		ui.Column(c).FillWidth().MaxWidth(maxW).Padding(py, px).Gap(gap).Children(fn)
	})
}

// cpPageSheetFill matches cpPageSheet's exact horizontal centering, padding, and gap
// while stretching vertically to fill the remaining viewport (used by the workflow canvas).
func cpPageSheetFill(c *ui.Context, cp cpTheme, maxW float32, fn func()) {
	py, px, gap := cpPageSheetMetrics(cp)
	ui.Row(c.Key("collab-canvas-host")).Grow(1).FillWidth().FillHeight().MinHeight(0).Justify(ui.Center).Children(func() {
		ui.Column(c).FillWidth().MaxWidth(maxW).FillHeight().MinHeight(0).Padding(py, px).Gap(gap).Children(fn)
	})
}

// cpPageHeader renders CollabPanel's standard 24px/650 heading + subtitle + right action slot.
func cpPageHeader(c *ui.Context, cp cpTheme, title, subtitle string, right func()) {
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Wrap().Children(func() {
		ui.Column(c).Grow(1).MinWidth(200).Gap(4).Children(func() {
			ui.Text(c, title).FontSize(22).FontWeight(650).TextColor(cp.ink)
			if subtitle != "" {
				ui.Text(c, subtitle).FontSize(13).TextColor(cp.muted).Wrap()
			}
		})
		if right != nil {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(right)
		}
	})
}

// cpCard is a crisp elevated white/graphite surface card with 12px radius.
func cpCard(c *ui.Context, cp cpTheme, key string, pad float32, fn func()) ui.Element {
	return ui.Column(c.Key(key)).FillWidth().Padding(pad).Gap(10).
		Radius(12).Background(cp.surface).Border(1, cp.line).Children(fn)
}

// cpSubtleCard is a recessed subtle row/panel card with 10px radius.
func cpSubtleCard(c *ui.Context, cp cpTheme, key string, pad float32, fn func()) ui.Element {
	return ui.Column(c.Key(key)).FillWidth().Padding(pad).Gap(6).
		Radius(10).Background(cp.surfaceSubtle).Border(1, cp.line).Children(fn)
}

// cpHairlineSection renders a de-carded drawer/settings section separated by a 1px top hairline.
func cpHairlineSection(c *ui.Context, cp cpTheme, key, title string, right func(), body func()) {
	ui.Column(c.Key(key)).FillWidth().Gap(8).Children(func() {
		cpDivider(c, cp)
		ui.Row(c).FillWidth().Padding(8, 0, 0, 0).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, title).FontSize(12.5).FontWeight(650).TextColor(cp.ink).Grow(1)
			if right != nil {
				right()
			}
		})
		body()
	})
}

// cpProgressBar draws a 6px pill progress track with proportional fill.
func cpProgressBar(c *ui.Context, cp cpTheme, done, total int, width float32) {
	pct := float32(0)
	if total > 0 {
		pct = float32(done) / float32(total)
		if pct > 1 {
			pct = 1
		}
	}
	fillCol := cp.brand
	if total > 0 && done >= total {
		fillCol = cp.done.dot
	}
	bar := ui.Row(c).Height(6).Radius(999).Background(cp.surfaceWell).Border(1, cp.line).Clip().Shrink(0)
	if width > 0 {
		bar.Width(width)
	} else {
		bar.FillWidth()
	}
	bar.Children(func() {
		if pct > 0 {
			w := width * pct
			if width <= 0 {
				ui.Box(c).FillHeight().Grow(pct).Radius(999).Background(fillCol)
				if pct < 1 {
					ui.Box(c).FillHeight().Grow(1 - pct)
				}
			} else {
				ui.Box(c).FillHeight().Width(w).Radius(999).Background(fillCol)
			}
		}
	})
}

// cpBanner renders a tinted callout bar for announcements, warnings, errors, or confirm prompts.
func cpBanner(c *ui.Context, cp cpTheme, key, kind, title, body string, actions func()) {
	t := cp.toneFor(kind)
	icon := cpIcAlertCircle
	if kind == "info" || kind == "brand" || kind == "announcement" {
		icon = cpIcMegaphone
		t = cp.ready
	}
	ui.Row(c.Key(key)).FillWidth().Padding(10, 14).Gap(10).AlignItems(ui.Center).
		Radius(10).Background(t.bg).Border(1, t.border).Children(func() {
		ui.Icon(c, icon).Size(16, 16).TextColor(t.dot).Shrink(0)
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			if title != "" {
				ui.Text(c, title).FontSize(13).FontWeight(600).TextColor(cp.ink).Wrap()
			}
			if body != "" {
				ui.Text(c, body).FontSize(12.5).TextColor(t.fg).Wrap()
			}
		})
		if actions != nil {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Shrink(0).Wrap().Children(actions)
		}
	})
}

// cpEmptyState draws a centered empty state with a 40x40 icon tile.
func cpEmptyState(c *ui.Context, cp cpTheme, icon *ui.SVG, title, desc string, action func()) {
	ui.Column(c).FillWidth().Padding(28, 16).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Row(c).Size(40, 40).Radius(10).Background(cp.surfaceWell).Border(1, cp.line).
			Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, icon).Size(18, 18).TextColor(cp.muted)
		})
		ui.Text(c, title).FontSize(14).FontWeight(600).TextColor(cp.ink)
		if desc != "" {
			ui.Text(c, desc).FontSize(12.5).TextColor(cp.muted).Wrap()
		}
		if action != nil {
			ui.Row(c).Margin(6, 0, 0, 0).Children(action)
		}
	})
}

type cpSegItem struct {
	id        string
	label     string
	ariaLabel string
	icon      *ui.SVG
	disabled  bool
}

// cpSegTabs renders CollabPanel's connected segmented toggle group pill bar.
func cpSegTabs(c *ui.Context, cp cpTheme, key string, items []cpSegItem, active string, onPick func(string)) {
	ui.Row(c.Key(key)).Shrink(0).Padding(3).Gap(2).AlignItems(ui.Center).Wrap().
		Radius(10).Background(cp.surfaceWell).Border(1, cp.line).Children(func() {
		for _, it := range items {
			item := it
			isActive := item.id == active
			a11y := item.label
			if item.ariaLabel != "" {
				a11y = item.ariaLabel
			}
			b := ui.ButtonBase(c.Key(key+"-"+item.id)).Height(28).Padding(0, 10).Gap(6).
				Radius(7).AlignItems(ui.Center).Justify(ui.Center).
				Label(a11y).Disabled(item.disabled)
			fg := cp.muted
			if isActive {
				b.Background(cp.surfaceRaised).Border(1, cp.line)
				fg = cp.ink
			} else {
				b.Border(1, ui.Transparent)
				if b.Hovered() && !item.disabled {
					b.Background(cp.hover)
					fg = cp.ink
				}
			}
			if b.Clicked() && !isActive && onPick != nil {
				onPick(item.id)
			}
			b.Children(func() {
				if item.icon != nil {
					icCol := fg
					if isActive {
						icCol = cp.brand
					}
					ui.Icon(c, item.icon).Size(14, 14).TextColor(icCol).Shrink(0)
				}
				fw := 500
				if isActive {
					fw = 600
				}
				ui.Text(c, item.label).FontSize(12.5).FontWeight(fw).TextColor(fg).MaxLines(1)
			})
		}
	})
}

// cpSidebarItem renders a 34px-tall left-aligned CollabPanel sidebar navigation row.
func cpSidebarItem(c *ui.Context, cp cpTheme, key, label, ariaLabel string, icon *ui.SVG, active, collapsed bool, badge int, badgeTone string, dot bool) bool {
	a11y := label
	if ariaLabel != "" {
		a11y = ariaLabel
	}
	b := ui.ButtonBase(c.Key(key)).Height(34).FillWidth().Radius(9).AlignItems(ui.Center).Gap(9).
		Label(a11y)
	if collapsed {
		b.Justify(ui.Center).Padding(0, 0).Tooltip(a11y)
	} else {
		b.Justify(ui.Start).Padding(0, 10)
	}
	fg := cp.muted
	icFg := cp.muted
	if active {
		b.Background(cp.surfaceRaised).Border(1, cp.line)
		fg = cp.brand
		icFg = cp.brand
	} else if b.Hovered() {
		b.Background(cp.hover)
		fg = cp.ink
		icFg = cp.ink
	}
	clicked := b.Clicked()
	b.Children(func() {
		if icon != nil {
			ui.Icon(c, icon).Size(16, 16).TextColor(icFg).Shrink(0)
		}
		if !collapsed {
			fw := 500
			if active {
				fw = 620
			}
			ui.Text(c, label).FontSize(13).FontWeight(fw).TextColor(fg).Grow(1).MaxLines(1)
			if badge > 0 {
				t := cp.toneFor(badgeTone)
				if badgeTone == "danger" {
					ui.Row(c).MinWidth(18).Height(18).Padding(0, 5).Radius(999).Background(cp.danger.dot).
						Justify(ui.Center).AlignItems(ui.Center).Shrink(0).Children(func() {
						ui.Text(c, itoa(badge)).FontSize(10.5).FontWeight(650).TextColor(ui.Hex("#FFFFFF"))
					})
				} else {
					ui.Row(c).MinWidth(18).Height(18).Padding(0, 5).Radius(999).Background(t.bg).Border(1, t.border).
						Justify(ui.Center).AlignItems(ui.Center).Shrink(0).Children(func() {
						ui.Text(c, itoa(badge)).FontSize(10.5).FontWeight(650).TextColor(t.fg)
					})
				}
			} else if dot {
				ui.Box(c).Size(7, 7).Radius(999).Background(cp.brand).Shrink(0)
			}
		}
	})
	return clicked
}

// cpMetricCard renders a PersonalWorkspace KPI metric card.
func cpMetricCard(c *ui.Context, cp cpTheme, key, label, toneKey, emptyHint string, value int, icon *ui.SVG) bool {
	t := cp.toneFor(toneKey)
	b := ui.ButtonBase(c.Key(key)).Grow(1).MinWidth(180).Padding(16, 18).Radius(12).
		Background(cp.surface).Border(1, cp.line).AlignItems(ui.Start).Label(label)
	if b.Hovered() {
		b.Background(cp.surfaceSubtle).Border(1, cp.lineStrong)
	}
	clicked := b.Clicked()
	b.Children(func() {
		ui.Column(c).FillWidth().Gap(10).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Row(c).Size(34, 34).Radius(9).Background(t.bg).Border(1, t.border).
					Justify(ui.Center).AlignItems(ui.Center).Shrink(0).Children(func() {
					ui.Icon(c, icon).Size(17, 17).TextColor(t.dot)
				})
				ui.Box(c).Grow(1)
				ui.Icon(c, cpIcArrowUpRight).Size(15, 15).TextColor(cp.muted)
			})
			ui.Column(c).Gap(2).Children(func() {
				ui.Text(c, label).FontSize(12.5).FontWeight(500).TextColor(cp.muted)
				ui.Row(c).Gap(8).AlignItems(ui.End).Children(func() {
					ui.Text(c, itoa(value)).FontSize(26).FontWeight(700).TextColor(cp.ink)
					if value == 0 && emptyHint != "" {
						ui.Text(c, emptyHint).FontSize(12).TextColor(cp.muted).Padding(0, 0, 4, 0)
					}
				})
			})
		})
	})
	return clicked
}

// cpProjectRowItem renders a clickable row inside the PersonalWorkspace or sidebar project tree.
func cpProjectTreeItem(c *ui.Context, cp cpTheme, key, name string, selected, archived bool) bool {
	b := ui.ButtonBase(c.Key(key)).Height(30).FillWidth().Padding(0, 8).Gap(8).Radius(7).
		AlignItems(ui.Center).Justify(ui.Start).Label(name)
	fg := cp.muted
	chipBg := cp.hover
	chipFg := cp.muted
	if selected {
		b.Background(cp.surfaceRaised).Border(1, cp.line)
		fg = cp.brand
		chipBg = cp.brand
		chipFg = ui.Hex("#FFFFFF")
	} else if b.Hovered() {
		b.Background(cp.hover)
		fg = cp.ink
	}
	clicked := b.Clicked()
	b.Children(func() {
		ui.Row(c).Size(20, 20).Radius(5).Background(chipBg).Justify(ui.Center).AlignItems(ui.Center).Shrink(0).Children(func() {
			ui.Text(c, cpInitial(name)).FontSize(11).FontWeight(650).TextColor(chipFg)
		})
		fw := 500
		if selected {
			fw = 600
		}
		ui.Text(c, name).FontSize(12.5).FontWeight(fw).TextColor(fg).Grow(1).MaxLines(1)
		if archived {
			ui.Text(c, "归档").FontSize(10.5).TextColor(cp.muted).Shrink(0)
		}
	})
	return clicked
}

// cpActionRowButton renders a clean borderless interactive row inside overview cards.
func cpActionRowButton(c *ui.Context, cp cpTheme, key, label string, body func()) bool {
	b := ui.ButtonBase(c.Key(key)).FillWidth().Padding(9, 10).Gap(10).Radius(8).
		AlignItems(ui.Center).Justify(ui.Start).Label(label)
	if b.Hovered() {
		b.Background(cp.surfaceWell)
	}
	clicked := b.Clicked()
	b.Children(body)
	return clicked
}

// cpProjectCard draws a crisp CollabPanel ProjectList card with initial emblem, status pill, and enter action.
func cpProjectCard(c *ui.Context, cp cpTheme, key, name string, archived bool, onEnter func()) {
	emblemBg := cp.brandSoft
	emblemBd := cp.brandBorder
	emblemFg := cp.brand
	if archived {
		emblemBg = cp.surfaceWell
		emblemBd = cp.line
		emblemFg = cp.muted
	}
	b := ui.ButtonBase(c.Key(key)).Grow(1).MinWidth(260).Padding(16, 18).Radius(12).
		Background(cp.surface).Border(1, cp.line).AlignItems(ui.Center).Gap(14).Label(name)
	if b.Hovered() {
		b.Background(cp.surfaceSubtle).Border(1, cp.brandBorder)
	}
	if b.Clicked() && onEnter != nil {
		onEnter()
	}
	b.Children(func() {
		ui.Row(c).Size(40, 40).Radius(10).Background(emblemBg).Border(1, emblemBd).
			Justify(ui.Center).AlignItems(ui.Center).Shrink(0).Children(func() {
			ui.Text(c, cpInitial(name)).FontSize(16).FontWeight(700).TextColor(emblemFg)
		})
		ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
			ui.Text(c, name).FontSize(14.5).FontWeight(620).TextColor(cp.ink).MaxLines(1)
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if archived {
					cpTagPill(c, cp, "locked", "已归档 · 只读")
				} else {
					ui.Text(c, "进入项目工作空间").FontSize(12).TextColor(cp.muted)
				}
			})
		})
		ui.Icon(c, cpIcArrowUpRight).Size(16, 16).TextColor(cp.muted).Shrink(0)
	})
}

func cpURLHost(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimSuffix(s, "/")
	if idx := strings.IndexByte(s, '/'); idx > 0 {
		s = s[:idx]
	}
	return s
}

func (a *App) collabProjectTitleByID(projectID string) string {
	if projectID == "" {
		return ""
	}
	if proj := a.collab.native.ws.syncState.Projection; proj != nil && proj.ProjectID == projectID && proj.Name != "" {
		return proj.Name
	}
	for _, p := range a.collab.native.projects {
		if p.ProjectID == projectID && p.Name != "" {
			return p.Name
		}
	}
	return ""
}

func (a *App) collabTaskTitleByID(projectID, taskID string) string {
	if projectID == "" || taskID == "" {
		return ""
	}
	if proj := a.collab.native.ws.syncState.Projection; proj != nil && proj.ProjectID == projectID {
		for _, n := range proj.Nodes {
			if n.ID == taskID && n.Title != "" {
				return n.Title
			}
		}
	}
	return ""
}

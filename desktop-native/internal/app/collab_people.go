package app

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"golang.org/x/text/unicode/norm"
)

func cpField(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func cpMemberInfo(m collab.ProjectMemberView) string {
	name, class := cpField(m.RosterName), cpField(m.RosterClass)
	if name == "" {
		name = "未登记"
	}
	if class == "" {
		class = "未登记"
	}
	role := "学生"
	if m.IsTeacher {
		role = "教师"
	}
	return fmt.Sprintf("账号：%s\n姓名：%s\n班级：%s\n身份：%s", m.UserName, name, class, role)
}

func cpInfo(c *ui.Context, cp cpTheme, anchor ui.Element, info string) {
	ui.TooltipBase(c, anchor, func(tip ui.Element) {
		tip.MaxWidth(320).Radius(10).Padding(12).Background(cp.surfaceRaised).Border(1, cp.lineStrong).Children(func() {
			ui.Text(c, info).FontSize(13).FixedLineHeight(20).Wrap().TextColor(cp.ink)
		})
	})
}

func cpMemberChoice(c *ui.Context, cp cpTheme, m collab.ProjectMemberView, checked, disabled bool) bool {
	row := ui.ButtonBase(c).Height(36).Grow(1).MinWidth(0).Padding(0, 8).Gap(8).AlignItems(ui.Center).Justify(ui.Start).Radius(7).Label(m.UserName).Disabled(disabled)
	if checked {
		row.Background(cp.brandSoft)
	} else if row.Hovered() {
		row.Background(cp.hover)
	}
	if disabled {
		row.Opacity(.55)
	}
	row.Children(func() {
		box := ui.Box(c).Size(15, 15).Radius(4).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Border(1, cp.lineStrong)
		if checked {
			box.Background(cp.primary).BorderColor(cp.primary)
		}
		mcCheckMark(c, box, siCheck, 11, cp.onPrimary, checked)
		ui.Row(c).Size(22, 22).Radius(11).Background(cp.surfaceWell).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() { ui.Text(c, cpInitial(m.UserName)).FontSize(12).TextColor(cp.brand) })
		ui.Text(c, m.UserName).TextColor(cp.ink).FontSize(13).MinWidth(0).Grow(1).MaxLines(1)
		if m.IsTeacher {
			cpTagPill(c, cp, "ready", "教师")
		} else if name := cpField(m.RosterName); name != "" {
			ui.Text(c, name).MaxWidth(90).MaxLines(1).FontSize(12).TextColor(cp.muted)
		}
	})
	cpInfo(c, cp, row, cpMemberInfo(m))
	return row.Clicked()
}

func cpMemberMatch(m collab.ProjectMemberView, q string) bool {
	return q == "" || strings.Contains(strings.ToLower(norm.NFKC.String(m.UserName)), q) || strings.Contains(strings.ToLower(norm.NFKC.String(cpField(m.RosterName))), q)
}

func (ts *collabTaskDrawerState) openSigners(d *collab.ProjectTaskDetail) {
	ts.showSigners = true
	ts.signerFilter = ""
	ts.signersDraft = make(map[string]bool)
	for _, s := range d.Task.Signoffs {
		if !slices.Contains(d.IneligibleSigners, s.UserID) {
			ts.signersDraft[s.UserID] = true
		}
	}
}

func (ts *collabTaskDrawerState) signerPicker(c *ui.Context, cp cpTheme, d *collab.ProjectTaskDetail, blocked bool, save func([]string)) {
	const limit = 10
	cpSubtleCard(c, cp, "signer-picker", 12, func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(c, "设置会签人").FontSize(14).FontWeight(600).TextColor(cp.ink).Grow(1)
			cpTagPill(c, cp, "ready", fmt.Sprintf("已选 %d / %d", len(ts.signersDraft), limit))
		})
		g3Input(c.Key("signer-filter"), cp.pal, &ts.signerFilter, "搜索账号或姓名").Label("搜索会签人").FillWidth()
		q := strings.ToLower(norm.NFKC.String(strings.TrimSpace(ts.signerFilter)))
		found := false
		for _, m := range d.SignerCandidates {
			if slices.Contains(d.IneligibleSigners, m.UserID) || !cpMemberMatch(m, q) {
				continue
			}
			found = true
			selected := ts.signersDraft[m.UserID]
			ui.Row(c.Key("sg-" + m.UserID)).FillWidth().Children(func() {
				if cpMemberChoice(c, cp, m, selected, blocked || !selected && len(ts.signersDraft) >= limit) {
					if selected {
						delete(ts.signersDraft, m.UserID)
					} else {
						ts.signersDraft[m.UserID] = true
					}
				}
			})
		}
		if !found {
			msg := "没有匹配的成员。"
			if q == "" {
				msg = "没有可参与 OA 会签的成员。请检查项目角色权限。"
			}
			ui.Text(c, msg).Wrap().FontSize(12).TextColor(cp.muted)
		}
		if len(d.IneligibleSigners) > 0 {
			ui.Text(c, "保存后会移除已失去会签资格的成员。").Wrap().FontSize(12).TextColor(cp.inReview.fg)
		}
		changed := len(ts.signersDraft) != len(d.Task.Signoffs)
		for _, s := range d.Task.Signoffs {
			changed = changed || !ts.signersDraft[s.UserID]
		}
		ui.Row(c).FillWidth().Justify(ui.End).Gap(8).Children(func() {
			if sButton(c.Key("sg-cancel"), cp.pal, btnOutline, "取消", false).Clicked() {
				ts.showSigners = false
			}
			if sButton(c.Key("sg-save"), cp.pal, btnPrimary, "保存会签人", blocked || !changed || len(ts.signersDraft) > limit).Clicked() {
				ids := make([]string, 0, len(ts.signersDraft))
				for id := range ts.signersDraft {
					ids = append(ids, id)
				}
				slices.Sort(ids)
				save(ids)
			}
		})
	})
}

func cpDependency(c *ui.Context, cp cpTheme, key, arrow, title, threshold string) bool {
	return cpActionRowButton(c, cp, key, arrow+" "+title+"（"+threshold+"）", func() {
		ui.Text(c, arrow).Width(16).Shrink(0).TextColor(cp.brand)
		ui.Text(c, title).FontSize(13).TextColor(cp.ink).MinWidth(0).Grow(1).Wrap()
		cpTagPill(c, cp, "", threshold)
	})
}

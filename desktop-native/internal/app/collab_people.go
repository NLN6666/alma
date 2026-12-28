package app

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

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

func cpPersonRow(c *ui.Context, cp cpTheme, m collab.ProjectMemberView, action string, disabled bool) bool {
	clicked := false
	row := ui.Row(c).FillWidth().MinHeight(36).Padding(4, 8).Gap(8).AlignItems(ui.Center).Radius(7).Background(cp.surfaceWell)
	row.Children(func() {
		ui.Row(c).Size(22, 22).Radius(11).Background(cp.surfaceWell).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() { ui.Text(c, cpInitial(m.UserName)).FontSize(12).TextColor(cp.brand) })
		ui.Text(c, m.UserName).TextColor(cp.ink).FontSize(13).MinWidth(0).Grow(1).MaxLines(1)
		if name := cpField(m.RosterName); name != "" {
			ui.Text(c, name).MaxWidth(90).MaxLines(1).FontSize(12).TextColor(cp.muted)
		}
		if m.IsTeacher {
			cpTagPill(c, cp, "ready", "教师")
		}
		if action != "" {
			clicked = mgBtn(c.Key("action-"+m.UserID), cp.pal, btnOpt{V: btnGhost, Sm: true, Label: action, AriaLabel: action + " " + m.UserName, Disabled: disabled}).Clicked()
		}
	})
	cpInfo(c, cp, row, cpMemberInfo(m))
	return clicked
}

func cpQuery(text string) string { return strings.ToLower(norm.NFKC.String(strings.TrimSpace(text))) }

func cpNameMatch(value, q string) bool {
	if q == "" || value == "" {
		return false
	}
	name := cpQuery(value)
	if strings.Contains(name, q) {
		return true
	}
	if q[0] >= 128 || !strings.ContainsFunc(name, func(r rune) bool { return r >= 0x4e00 && r <= 0x9fff }) {
		return false
	}
	var initials strings.Builder
	for _, ch := range name {
		if ch >= 0x4e00 && ch <= 0x9fff {
			initials.WriteByte(cpHanInitials[ch-0x4e00])
		} else if ch != '-' && ch != '\'' && !unicode.IsSpace(ch) {
			initials.WriteRune(ch)
		}
	}
	return strings.Contains(initials.String(), q)
}

func cpMemberMatch(m collab.ProjectMemberView, q string) bool {
	return cpNameMatch(m.UserName, q) || cpNameMatch(cpField(m.RosterName), q)
}

type cpPeopleQuery struct{ value string }

func cpRosterMatches(proj *collab.ProjectProjection, q string) map[string]bool {
	if q == "" {
		return nil
	}
	names := make(map[string]bool)
	for _, m := range proj.AssignableMembers {
		if cpNameMatch(cpField(m.RosterName), q) {
			names[m.UserID] = true
		}
	}
	return names
}

func cpSearchPeople(c *ui.Context, cp cpTheme, key, label string) *string {
	box := ui.Column(c.Key(key)).FillWidth()
	state := ui.Local(box, cpPeopleQuery{}, func() cpPeopleQuery { return cpPeopleQuery{} })
	box.Children(func() {
		g3Input(c.Key(key+"-input"), cp.pal, &state.value, "搜索账号、姓名或拼音首字母").Label(label).FillWidth()
	})
	return &state.value
}

// Selection is independent of the current search results. A blank query
// never enumerates the roster, including on reopen.
func cpPickPeople(c *ui.Context, cp cpTheme, key, label string, members []collab.ProjectMemberView, selected map[string]bool, exclude []string, limit int, disabled bool, rank *collabTaskDrawerState) {
	query := cpSearchPeople(c, cp, key, label)
	q := cpQuery(*query)
	if q != "" {
		found := 0
		for _, m := range members {
			if selected[m.UserID] || slices.Contains(exclude, m.UserID) || !cpMemberMatch(m, q) {
				continue
			}
			if found == 8 {
				ui.Text(c, "输入更多字符以缩小范围").FontSize(12).TextColor(cp.muted)
				break
			}
			found++
			if cpPersonRow(c.Key(key+"-result-"+m.UserID), cp, m, "添加", disabled || limit > 0 && len(selected) >= limit) {
				selected[m.UserID] = true
				*query = ""
				c.Invalidate()
			}
		}
		if found == 0 {
			ui.Text(c, "没有匹配的未选成员").FontSize(12).TextColor(cp.muted)
		}
	}
	if len(selected) > 0 {
		ui.Text(c, "已选成员").FontSize(12).TextColor(cp.muted)
	}
	for _, m := range members {
		if !selected[m.UserID] {
			continue
		}
		if cpPersonRow(c.Key(key+"-selected-"+m.UserID), cp, m, "移除", disabled) {
			delete(selected, m.UserID)
			if rank != nil {
				if rank.assignPrimary == m.UserID {
					rank.assignPrimary = ""
				}
				delete(rank.assignDeputies, m.UserID)
			}
			continue
		}
		if rank != nil {
			rank.rankPicker(c, cp, m.UserID, disabled)
		}
	}
}

func (ts *collabTaskDrawerState) openSigners(d *collab.ProjectTaskDetail) {
	ts.showSigners = true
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
		cpPickPeople(c, cp, "sg-filter", "搜索会签人", d.SignerCandidates, ts.signersDraft, d.IneligibleSigners, limit, blocked, nil)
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

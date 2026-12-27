package app

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func panelTemplateFields(c *ui.Context, p *theme.Palette, ad *collabAdminState, d *collab.WorkflowTemplateContent, button func(string, string, btnVariant, bool) bool) {
	busy := ad.tplBusy
	ui.Row(c).Gap(8).Wrap().Children(func() {
		artGInput(c.Key("template-role"), p, &ad.tplRoleName, "角色名称", 32).Width(160)
		if button("tpl-role-add", "添加角色", btnOutline, busy || strings.TrimSpace(ad.tplRoleName) == "") {
			index := 1
			for slices.ContainsFunc(d.Roles, func(r collab.WorkflowTemplateRole) bool { return r.Key == fmt.Sprintf("role-%d", index) }) {
				index++
			}
			d.Roles = append(d.Roles, collab.WorkflowTemplateRole{Key: fmt.Sprintf("role-%d", index), Name: strings.TrimSpace(ad.tplRoleName)})
			ad.tplRoleName = ""
		}
		artGInput(c.Key("template-module"), p, &ad.tplModuleName, "模块名称", 32).Width(160)
		if button("tpl-module-add", "添加模块", btnOutline, busy || strings.TrimSpace(ad.tplModuleName) == "") {
			d.Modules = append(d.Modules, collab.WorkflowTemplateModule{ModuleID: collab.NewUUID(), Name: strings.TrimSpace(ad.tplModuleName)})
			ad.tplModuleName = ""
		}
	})
	for i := range d.Roles {
		r := &d.Roles[i]
		ui.Row(c.Key("role-" + r.Key)).Gap(8).Children(func() {
			artGInput(c.Key("name"), p, &r.Name, "角色名称", 30).Width(180)
			if button("tpl-rm-role-"+r.Key, "移除角色", btnGhost, busy) {
				for k := range d.Nodes {
					n := &d.Nodes[k]
					if n.RoleKey != nil && *n.RoleKey == r.Key {
						n.RoleKey = nil
					}
				}
				d.Roles = slices.Delete(d.Roles, i, i+1)
			}
		})
		if i >= len(d.Roles)-1 {
			break
		}
	}
	for i := range d.Modules {
		m := &d.Modules[i]
		ui.Row(c.Key("module-" + m.ModuleID)).Gap(8).Children(func() {
			artGInput(c.Key("name"), p, &m.Name, "模块名称", 30).Width(180)
			if button("tpl-rm-mod-"+m.ModuleID, "移除模块", btnGhost, busy) {
				for k := range d.Nodes {
					n := &d.Nodes[k]
					if n.ModuleID != nil && *n.ModuleID == m.ModuleID {
						n.ModuleID = nil
					}
				}
				d.Modules = slices.Delete(d.Modules, i, i+1)
			}
		})
		if i >= len(d.Modules)-1 {
			break
		}
	}
	titles := map[string]string{}
	for i := range d.Nodes {
		n := &d.Nodes[i]
		key := "tpl-field-" + n.NodeID
		titles[n.NodeID] = n.Title
		ui.Row(c.Key(key)).FillWidth().Gap(6).Wrap().Children(func() {
			artGInput(c.Key(key+"-name"), p, &n.Title, "节点名称", 32).Grow(1).MinWidth(150)
			if button(key+"-edit", "编辑节点", btnOutline, busy) {
				ad.tplSelected = n.NodeID
				ad.tplDates = [3]string{}
				for j, v := range []*int{n.OpenOffsetDays, n.PlannedStartOffsetDays, n.DueOffsetDays} {
					if v != nil {
						ad.tplDates[j] = strconv.Itoa(*v)
					}
				}
			}
			if button(key+"-from", "作为前置", btnGhost, busy) {
				ad.tplEdgeFrom = n.NodeID
			}
			if button(key+"-to", "连接至此", btnGhost, busy || ad.tplEdgeFrom == "" || ad.tplEdgeFrom == n.NodeID) {
				if slices.ContainsFunc(d.Nodes, func(x collab.WorkflowTemplateNode) bool { return x.NodeID == ad.tplEdgeFrom }) && !slices.ContainsFunc(d.Edges, func(e collab.WorkflowTemplateEdge) bool {
					return e.FromNodeID == ad.tplEdgeFrom && e.ToNodeID == n.NodeID
				}) {
					d.Edges = append(d.Edges, collab.WorkflowTemplateEdge{FromNodeID: ad.tplEdgeFrom, ToNodeID: n.NodeID, Threshold: "Done"})
				}
				ad.tplEdgeFrom = ""
			}
			if button(key+"-remove", "移除节点", btnGhost, busy) {
				d.Edges = slices.DeleteFunc(d.Edges, func(e collab.WorkflowTemplateEdge) bool { return e.FromNodeID == n.NodeID || e.ToNodeID == n.NodeID })
				d.Nodes = slices.Delete(d.Nodes, i, i+1)
				ad.tplSelected = ""
				ad.tplEdgeFrom = ""
			}
		})
		if ad.tplSelected != "" && ad.tplSelected == n.NodeID {
			g3Textarea(c.Key(key+"-description"), p, &n.Description, "节点说明", 3).FillWidth()
			ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
				for j, label := range []string{"开放", "计划开始", "截止"} {
					ui.Column(c).Gap(4).Children(func() {
						ui.Text(c, label+"（开始后天数）").FontSize(12).TextColor(p.MutedForeground)
						artGInput(c.Key(key+label), p, &ad.tplDates[j], "不设置", 30).Width(130)
					})
				}
				if button(key+"dates", "应用日期", btnOutline, busy) {
					var dates [3]*int
					for j, s := range ad.tplDates {
						if s == "" {
							continue
						}
						v, err := strconv.Atoi(s)
						if err != nil || v < 0 || v > 3650 {
							ad.tplErr = "天数应为 0–3650 的整数。"
							return
						}
						dates[j] = &v
					}
					n.OpenOffsetDays, n.PlannedStartOffsetDays, n.DueOffsetDays = dates[0], dates[1], dates[2]
					ad.tplErr = ""
				}
			})
			ui.Row(c).Gap(6).Wrap().Children(func() {
				if button(key+"-join", collab.JoinText(n.Join), btnOutline, busy) {
					if n.Join == "ALL" {
						n.Join = "ANY"
					} else {
						n.Join = "ALL"
					}
				}
				if button(key+"-manual", map[bool]string{true: "手动放行", false: "自动放行"}[n.ManualReleaseRequired], btnOutline, busy) {
					n.ManualReleaseRequired = !n.ManualReleaseRequired
				}
				if button(key+"-milestone", map[bool]string{true: "里程碑", false: "任务"}[n.Milestone], btnOutline, busy || len(n.Checklist) > 0) {
					n.Milestone = !n.Milestone
					if n.Milestone {
						n.RoleKey = nil
					}
				}
				if !n.Milestone {
					for _, kind := range []string{"PullRequest", "Text", "Link", "Files"} {
						v := btnGhost
						if n.Deliverable == kind {
							v = btnOutline
						}
						if button(key+kind, collab.DeliverableText(kind), v, busy) {
							n.Deliverable = kind
						}
					}
				}
			})
			ui.Row(c).Gap(6).Wrap().Children(func() {
				choice := func(id, name string, dst **string) {
					v := btnGhost
					if *dst != nil && **dst == id {
						v = btnOutline
					}
					if button(key+"-select-"+id, name, v, busy) {
						if v == btnOutline {
							*dst = nil
						} else {
							*dst = &id
						}
					}
				}
				if !n.Milestone {
					ui.Text(c, "负责角色").TextColor(p.MutedForeground)
					for _, r := range d.Roles {
						choice(r.Key, r.Name, &n.RoleKey)
					}
				}
				ui.Text(c, "所属模块").TextColor(p.MutedForeground)
				for _, m := range d.Modules {
					choice(m.ModuleID, m.Name, &n.ModuleID)
				}
			})
			for j := range n.Checklist {
				item := &n.Checklist[j]
				id := key + strconv.Itoa(j)
				ui.Row(c.Key(id)).Gap(6).Children(func() {
					artGInput(c.Key(id+"-text"), p, &item.Text, "检查项", 30).Grow(1)
					if button(id+"-req", map[bool]string{true: "必做", false: "选做"}[item.Required], btnGhost, busy) {
						item.Required = !item.Required
					}
					if button(id+"-del", "移除检查项", btnGhost, busy) {
						n.Checklist = slices.Delete(n.Checklist, j, j+1)
					}
				})
				if j >= len(n.Checklist)-1 {
					break
				}
			}
			if !n.Milestone && button(key+"-item", "添加检查项", btnOutline, busy) {
				n.Checklist = append(n.Checklist, collab.WorkflowTemplateChecklistItem{Required: true})
			}
		}
		if i >= len(d.Nodes)-1 {
			break
		}
	}
	for i := range d.Edges {
		e := &d.Edges[i]
		id := "tpl-link-" + e.FromNodeID + e.ToNodeID
		ui.Row(c.Key(id)).Gap(8).Children(func() {
			ui.Text(c, titles[e.FromNodeID]+" → "+titles[e.ToNodeID]).Grow(1).TextColor(p.Foreground)
			if button(id+"-threshold", collab.ThresholdText(e.Threshold), btnOutline, busy) {
				if e.Threshold == "Done" {
					e.Threshold = "InReview"
				} else {
					e.Threshold = "Done"
				}
			}
			if button(id+"-delete", "移除依赖", btnGhost, busy) {
				d.Edges = slices.Delete(d.Edges, i, i+1)
			}
		})
		if i >= len(d.Edges)-1 {
			break
		}
	}
}

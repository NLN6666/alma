package app

import (
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func swarmEnabled() bool {
	return os.Getenv("ALMA_DISABLE_SWARM") != "1"
}

var swarmLabels = map[string]string{"online": "在线", "away": "离开", "offline": "离线", "disabled": "已停用", "ask": "可申请", "busy": "忙碌", "pending": "待审批", "running": "已领取", "pause": "已暂停", "exit": "已退出", "human": "等待人工介入", "rejected": "已拒绝", "done": "已发布", "cancelled": "已取消", "note": "离线留言，不执行", "interrupted": "已中断，请核实", "reassigned": "已改派", "discuss": "讨论", "challenge": "提出异议", "evidence": "补充证据", "draft": "起草子任务答复"}

func (a *App) swarmView(c *ui.Context, p *theme.Palette, f *linkFlow) {
	r := f.swarm
	v := r.view
	i := f.target
	text := func(s string) { ui.Text(c, s).FontSize(13).TextColor(p.Foreground).Wrap().FillWidth() }
	btn := func(k, label string) bool {
		return mgBtn(c.Key(k), p, btnOpt{V: btnOutline, Sm: true, Label: label, Disabled: r.busy}).Clicked()
	}
	send := func(q swarmRequest) { a.swarmSend(f, []swarmRequest{q}, nil) }
	cp := a.collabTheme(p)
	hint := func(s string) { ui.Text(c, s).FontSize(13).TextColor(cp.muted).Wrap().FillWidth() }
	ui.Scroll(c.Key("swarm")).Grow(1).FillWidth().MinHeight(0).Background(cp.shell).Children(func() {
		ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
			ui.Column(c).FillWidth().MaxWidth(1080).Padding(20, 18).Gap(14).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					if mgBtn(c.Key("stop-swarm"), p, btnOpt{Label: "停止本机派发并返回", V: btnGhost, Icon: cpIcArrowLeft, Sm: true}).Clicked() {
						r.stop()
						f.swarm = nil
						if f.directFromTask {
							a.collabLeaveFlow()
						}
						return
					}
					ui.Box(c).Grow(1)
					cpMonoChip(c, cp, "任务 "+cpShortID(i.Task)+" · v"+i.Version)
				})
				cpPageHeader(c, cp, "成员与分身 · 任务讨论", "能查看任务的成员都能看到摘录和答复。离开此页后，本机停止续约。", nil)
				if r.notice != "" {
					text(r.notice)
				}
				if r.offline {
					if btn("sync", "核实远端记录") {
						send(swarmRequest{Op: "sync", ID: r.unknown})
					}
					return
				}
				if v.User == "" {
					text("正在核实登录和任务权限…")
					return
				}
				policy, digest := r.policy, r.digest
				device := func() {
					cpSubtleCard(c, cp, "swarm-device", 16, func() {
						ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Wrap().Children(func() {
							avatarHeading(c, cp, "本机分身")
							ui.Box(c).Grow(1)
							ui.Text(c, "服务器时间 "+v.Now.Local().Format(time.DateTime)).FontSize(12).TextColor(cp.muted)
						})
						if group := a.collab.clusters[i.Project]; group != nil && group.online() {
							hint(group.status())
						}
						if r.legacyRelay {
							hint(errSwarmLegacyRelay.Error())
						}
						if r.approval == nil {
							r.boardView(text, btn, func() { a.loadSwarmBoard(f) })
						}
						if v.bound() {
							if btn("leave", "本机下线") {
								send(swarmRequest{Op: "leave"})
								return
							}
						} else if digest != "" && policy.Enabled && !policy.permitted(v.LocalOnly) {
							text("模型地址不符合项目或本机规则，未启用分身。")
						} else if digest != "" && policy.Enabled {
							away := "离开时暂停"
							if policy.AllowAway {
								away = "离开时可工作"
							}
							text(fmt.Sprintf("%s · %s · %s · 模式 %s，%s。绑定会替换旧设备。", policy.Avatar, policy.Model, policy.Endpoint, policy.Mode, away))
							hint(fmt.Sprintf("输出上限（token）：每日 %d，项目 %d，成员 %d，调用链 %d。", policy.Daily, policy.ProjectDaily, policy.MemberDaily, policy.ChainLimit))
							if btn("bind", "绑定本机并启用分身") {
								send(swarmRequest{Op: "bind", Text: policy.Avatar, AllowAway: policy.AllowAway, Revision: v.Revision})
								return
							}
						} else {
							hint("本机未启用分身，仍可邀请其他成员。可在项目概览加入 Bot 集群。")
						}
						ui.Row(c).Gap(8).Wrap().FillWidth().Children(func() {
							for _, op := range []string{"disable", "hide"} {
								if btn(op, map[string]string{"disable": "停用分身并撤销待审批请求", "hide": "隐藏分身"}[op]) {
									r.approval = nil
									send(swarmRequest{Op: op, Revision: v.Revision})
								}
							}
						})
					})
				}
				if r.busy {
					text("正在核实或处理请求。停止派发不会撤回已送出的模型请求。")
				}
				if r.approval != nil {
					ap := r.approval
					x := ap.item
					if digest == "" || digest != ap.digest {
						r.approval = nil
						text("配置已改变，请重新检查。")
						return
					}
					cpCard(c, cp, "swarm-review", 18, func() {
						avatarHeading(c, cp, "确认本次请求")
						text(swarmLabels[x.Purpose] + " → " + policy.Avatar + " · 请求 " + x.ID)
						text("发起成员链：" + strings.Join(x.Chain, " → ") + " · 代理：" + x.Agent + "（全零表示本人）")
						text("仅发送以下摘录和用途，不附带文件、历史或工具权限：\n" + x.Text)
						text(fmt.Sprintf("%s → %s · 截止 %s · 最多输出 %d token。按服务商计费，答复自动发布到本任务。", policy.Model, policy.Endpoint, x.Until.Local().Format(time.DateTime), x.Limit))
						if (ap.bots == nil || ap.bots.choose(x, text, btn)) && btn("once", "仅允许本次并发布建议") {
							r.approval = nil
							a.swarmSend(f, nil, ap)
						}
						if btn("no", "拒绝请求") {
							r.approval = nil
							send(swarmRequest{Op: "reject", ID: x.ID, Revision: x.Revision})
						}
						if btn("back", "返回讨论") {
							r.approval = nil
						}
					})
					device()
					return
				}
				names := map[string]string{}
				var targets []swarmCard
				self := clusterAddress(i.User, v.DeviceID)
				invite := false
				ui.Row(c).FillWidth().Wrap().AlignItems(ui.Start).Gap(14).Children(func() {
					ui.Column(c).Basis(304).Grow(1).MinWidth(0).Children(func() {
						cpCard(c, cp, "swarm-members", 16, func() {
							avatarHeading(c, cp, fmt.Sprintf("成员与设备 · %d", len(v.Cards)))
							query := cpSearchPeople(c, cp, "invite-filter", "搜索邀请成员")
							q := cpQuery(*query)
							matches := 0
							for _, m := range v.Cards {
								id := clusterAddress(m.User, m.DeviceID)
								roster := ""
								if group := a.collab.clusters[i.Project]; group != nil && group.online() {
									for _, node := range group.view.Nodes {
										if node.User == m.User && node.DeviceID == m.DeviceID {
											roster = node.Roster
											break
										}
									}
								}
								label := m.Name
								if id != m.User {
									label += " · " + m.Avatar
								}
								names[id] = label
								if names[m.User] == "" {
									names[m.User] = m.Name
								}
								if id != self && !r.selected[id] {
									if q == "" {
										if id == m.User {
											continue
										}
									} else if matches >= 8 || !cpNameMatch(m.Name, q) && !cpNameMatch(m.Avatar, q) && !cpNameMatch(roster, strings.TrimPrefix(q, "@")) {
										continue
									}
									matches++
								}
								ui.Row(c.Key("member-" + id)).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
									if id == self {
										ui.Text(c, label+"（我）").FontSize(14).TextColor(cp.muted).Wrap().MinWidth(0).Grow(1)
									} else {
										ui.Text(c, label).FontSize(14).TextColor(cp.ink).Wrap().MinWidth(0).Grow(1)
									}
									tone := m.Person
									if m.Person == "online" {
										tone = "live"
									} else if m.Person == "away" {
										tone = "warn"
									}
									cpStatusPill(c, cp, tone, swarmLabels[m.Person])
									if id != self && !(m.User == i.User && id == m.User) {
										action := "添加"
										if r.selected[id] {
											action = "移除"
										}
										if mgBtn(c.Key("select-"+id), p, btnOpt{V: btnOutline, Label: action, AriaLabel: action + " " + label, Sm: true, Disabled: r.busy}).Clicked() {
											if r.selected[id] {
												delete(r.selected, id)
											} else {
												r.selected[id] = true
												*query = ""
											}
										}
										if r.selected[id] {
											targets = append(targets, m)
										}
									}
								})
								if m.Avatar != "" {
									label := m.Avatar + "：" + swarmLabels[m.Status] + " · 设备" + swarmLabels[m.Device]
									if roster != "" {
										label += " · @" + strings.ReplaceAll(roster, " ", " @")
									}
									if !m.Until.IsZero() {
										label += " 至 " + m.Until.Local().Format(time.TimeOnly)
									}
									hint(label)
								}
							}
							cpDivider(c, cp)
							hint("添加在线设备，或搜索其他成员。只有能查看此任务的成员可以参与。")
						})
					})
					ui.Column(c).Basis(460).Grow(2).MinWidth(0).Children(func() {
						cpCard(c, cp, "swarm-compose", 16, func() {
							avatarHeading(c, cp, "发起讨论")
							cpSegTabs(c, cp, "purpose", []cpSegItem{
								{id: "discuss", label: swarmLabels["discuss"]}, {id: "challenge", label: swarmLabels["challenge"]},
								{id: "evidence", label: swarmLabels["evidence"]}, {id: "draft", label: swarmLabels["draft"]},
							}, r.purpose, func(value string) { r.purpose = value })
							agTextArea(c.Key("excerpt"), p, &r.excerpt, 94).Lines(3, 8).Label("个人意见或资料摘录").Placeholder("写下你的意见，或粘贴希望讨论的资料摘录").FillWidth()
							// CollabPanel checks .NET String.Length (UTF-16 code units).
							units := 0
							for _, ch := range r.excerpt {
								units += utf16.RuneLen(ch)
							}
							ui.Row(c).FillWidth().Gap(8).Children(func() {
								ui.Text(c, "可用 @名字 或 @all 点名项目 Bot，多个名字用空格隔开。").FontSize(12).TextColor(cp.muted).Wrap().MinWidth(0).Grow(1)
								count := ui.Text(c, fmt.Sprintf("%d / 1200", units)).FontSize(12).TextColor(cp.muted).Shrink(0)
								if units > 1200 {
									count.TextColor(cp.danger.fg)
								}
							})
							if sCheckbox(c.Key("allow-delegate"), p, "允许接收者另行申请转委托", r.delegate, r.busy) && !r.busy {
								r.delegate = !r.delegate
							}
							cpDivider(c, cp)
							ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
								ui.Text(c, "每人最多输出 256 token").FontSize(13).TextColor(cp.muted).Grow(1)
								label := "请选择成员"
								if len(targets) > 0 {
									label = fmt.Sprintf("邀请 %d 人", len(targets))
								}
								invite = sButton(c.Key("invite"), p, btnPrimary, label, r.busy || len(targets) == 0 || units > 1200 || strings.TrimSpace(r.excerpt) == "").Clicked()
							})
						})
					})
				})
				if invite {
					var commands []swarmRequest
					for _, target := range targets {
						commands = append(commands, swarmRequest{Op: "invite", Target: target.User, TargetDevice: target.DeviceID, ID: qwPaUUID(), Text: r.excerpt, Purpose: r.purpose, Limit: 256, Delegate: r.delegate})
					}
					r.excerpt = ""
					r.selected = map[string]bool{}
					a.swarmSend(f, commands, nil)
					return
				}
				avatarHeading(c, cp, fmt.Sprintf("讨论记录 · %d", len(v.Items)))
				if len(v.Items) == 0 {
					cpSubtleCard(c, cp, "swarm-empty", 16, func() { hint("还没有讨论。发出邀请后，可在这里查看审批进度和答复。") })
				}
				names[self] = "我"
				for _, x := range v.Items {
					cpCard(c, cp, "item-"+x.ID, 16, func() {
						source, target := clusterAddress(x.From, x.FromDevice), clusterAddress(x.Target, x.TargetDevice)
						from := names[source]
						if from == "" {
							from = names[x.From] + "（已离线）"
						}
						to := names[target]
						if to == "" {
							to = names[x.Target] + "（已离线）"
						}
						if x.Agent != swarmZero {
							from += " 的代理 " + x.Agent
						}
						ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(8).Children(func() {
							ui.Text(c, from+" → "+to+" · "+swarmLabels[x.Purpose]+" · v"+x.Version).FontSize(14).TextColor(cp.ink).Wrap().Grow(1).MinWidth(0)
							cpStatusPill(c, cp, x.Status, swarmLabels[x.Status])
						})
						text(x.Text)
						if x.Result != "" {
							s := "分身建议"
							if x.Confirmed {
								s += "（本人已确认）"
							}
							text(s + "：" + x.Result)
						}
						if x.Version != i.Version {
							return
						}
						mine, author := target == self, source == self
						if x.Status == "done" && learningEnabled() && btn(x.ID+"learn", "将摘录和分身建议带入项目学习") {
							a.openLearning(f, x.ID)
							return
						}
						ui.Row(c.Key(x.ID)).Gap(6).Wrap().FillWidth().Children(func() {
							action := func(op, label string) {
								if btn(x.ID+op, label) {
									send(swarmRequest{Op: op, ID: x.ID, Revision: x.Revision})
								}
							}
							if mine && x.Status == "pending" {
								if v.bound() && digest != "" && digest == r.bindingDigest && policy.permitted(v.LocalOnly) && policy.decision(i, x, swarmAway(a), v.Now) == "ask" && btn(x.ID+"review", "检查请求和费用") {
									if policy.usesBots() && r.board == nil {
										a.loadSwarmBoard(f)
										return
									}
									r.approval = &swarmApproval{item: x, digest: digest, lease: v.Lease}
									if policy.usesBots() {
										r.approval.bots = &projectVotes{client: a.client, board: *r.board, selected: map[string]bool{}}
									}
								}
								action("reject", "拒绝")
							}
							if (mine || author) && (x.Status == "pending" || x.Status == "running") {
								action("pause", "暂停")
								action("human", "请求人工介入")
								action("exit", "退出")
							}
							if (mine || author) && x.Status != "done" && x.Status != "reassigned" && x.Status != "cancelled" {
								action("cancel", "取消请求")
							}
							if mine && x.Status == "done" && !x.Confirmed {
								action("confirm", "本人确认建议")
							}
							if len(targets) == 1 && clusterAddress(targets[0].User, targets[0].DeviceID) != target {
								op := ""
								if author && x.Agent == swarmZero && x.Status != "done" && x.Status != "reassigned" && x.Status != "cancelled" {
									op = "reassign"
								} else if mine && v.bound() && x.Status == "done" && x.Delegate {
									op = "delegate"
								}
								if op != "" && btn(x.ID+op, map[string]string{"delegate": "以分身身份转委托给 ", "reassign": "重新分派给 "}[op]+names[clusterAddress(targets[0].User, targets[0].DeviceID)]) {
									send(swarmRequest{Op: op, Target: targets[0].User, TargetDevice: targets[0].DeviceID, Parent: x.ID, ID: qwPaUUID(), Purpose: x.Purpose, Limit: x.Limit, Revision: x.Revision, Delegate: op == "delegate"})
								}
							}
						})
					})
					if f.swarm == nil {
						return
					}
				}
				device()
			})
		})
	})
}

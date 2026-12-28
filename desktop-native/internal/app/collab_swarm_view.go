package app

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func swarmEnabled() bool {
	return os.Getenv("ALMA_DISABLE_SWARM") != "1" && os.Getenv("ALMA_SWARM_FILE") != ""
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
	ui.Scroll(c.Key("swarm")).Grow(1).FillWidth().MinHeight(0).Background(cp.shell).Children(func() {
		ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
		ui.Column(c).FillWidth().MaxWidth(920).Padding(22, 24).Gap(12).Children(func() {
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
			cpPageHeader(c, cp, "成员与分身 · 任务讨论", "围绕当前任务进行受限摘录讨论与逐次审批的分身协助。", nil)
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
			text("服务器时间 " + v.Now.Local().Format(time.DateTime) + " · 离开此页停止续约。讨论仅使用下方摘录，对能查看任务的成员公开。")
			policy, digest := r.policy, r.digest
			if r.peers != nil {
				text(r.peers.status())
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
				text(fmt.Sprintf("%s · %s · %s · 每日最多输出 %d token，项目 %d，成员 %d，调用链 %d。模式 %s，允许离开时工作：%t。绑定会替换旧设备。", policy.Avatar, policy.Model, policy.Endpoint, policy.Daily, policy.ProjectDaily, policy.MemberDaily, policy.ChainLimit, policy.Mode, policy.AllowAway))
				if btn("bind", "绑定本机并启用分身") {
					send(swarmRequest{Op: "bind", Text: policy.Avatar, AllowAway: policy.AllowAway, Revision: v.Revision})
					return
				}
			} else {
				text("本机未启用分身。可邀请其他成员，或在 ALMA_SWARM_FILE 中配置本机模型和限额。")
			}
			ui.Row(c).Gap(8).Wrap().FillWidth().Children(func() {
				for _, op := range []string{"disable", "hide"} {
					if btn(op, map[string]string{"disable": "停用分身并撤销待审批请求", "hide": "隐藏分身"}[op]) {
						r.approval = nil
						send(swarmRequest{Op: op, Revision: v.Revision})
					}
				}
			})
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
				text("逐次确认 · " + swarmLabels[x.Purpose] + " → " + policy.Avatar + " · 请求 " + x.ID)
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
				return
			}
			names := map[string]string{}
			var targets []string
			for _, m := range v.Cards {
				names[m.User] = m.Name
				label := m.Name + " · 本人" + swarmLabels[m.Person]
				if m.Avatar != "" {
					label += " · " + m.Avatar + "：" + swarmLabels[m.Status] + " · 设备" + swarmLabels[m.Device]
					if !m.Until.IsZero() {
						label += " 至 " + m.Until.Local().Format(time.TimeOnly)
					}
				}
				if m.User == i.User {
					text(label)
					continue
				}
				if r.selected[m.User] {
					label = "已选 · " + label
				}
				if btn("member-"+m.User, label) {
					r.selected[m.User] = !r.selected[m.User]
				}
				if r.selected[m.User] {
					targets = append(targets, m.User)
				}
			}
			artGInput(c.Key("excerpt"), p, &r.excerpt, "可用 @名字 @名字 或 @all 点名，空格分隔，最多 1200 字符", 36).Label("个人意见或资料摘录").FillWidth()
			ui.Row(c).Wrap().FillWidth().Gap(6).Children(func() {
				for _, purpose := range []string{"discuss", "challenge", "evidence", "draft"} {
					label := swarmLabels[purpose]
					if r.purpose == purpose {
						label = "已选 · " + label
					}
					if btn(purpose, label) {
						r.purpose = purpose
					}
				}
			})
			if btn("allow-delegate", fmt.Sprintf("允许接收者另行申请转委托：%t", r.delegate)) {
				r.delegate = !r.delegate
			}
			if len(targets) > 0 && strings.TrimSpace(r.excerpt) != "" && btn("invite", fmt.Sprintf("邀请 %d 人 · 每人最多输出 256 token", len(targets))) {
				var commands []swarmRequest
				for _, target := range targets {
					commands = append(commands, swarmRequest{Op: "invite", Target: target, ID: qwPaUUID(), Text: r.excerpt, Purpose: r.purpose, Limit: 256, Delegate: r.delegate})
				}
				r.excerpt = ""
				r.selected = map[string]bool{}
				a.swarmSend(f, commands, nil)
				return
			}
			for _, x := range v.Items {
				from := names[x.From] + "（本人）"
				if x.Agent != swarmZero {
					from = names[x.From] + " 的代理 " + x.Agent
				}
				text(from + " → " + names[x.Target] + " · " + swarmLabels[x.Purpose] + " · " + swarmLabels[x.Status] + " · v" + x.Version + "\n" + x.Text)
				if x.Result != "" {
					s := "分身建议"
					if x.Confirmed {
						s += "（本人已确认）"
					}
					text(s + "：" + x.Result)
				}
				if x.Version != i.Version {
					continue
				}
				mine, author := x.Target == i.User, x.From == i.User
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
					if len(targets) == 1 && targets[0] != x.Target {
						op := ""
						if author && x.Agent == swarmZero && x.Status != "done" && x.Status != "reassigned" && x.Status != "cancelled" {
							op = "reassign"
						} else if mine && v.bound() && x.Status == "done" && x.Delegate {
							op = "delegate"
						}
						if op != "" && btn(x.ID+op, map[string]string{"delegate": "以分身身份转委托给 ", "reassign": "重新分派给 "}[op]+names[targets[0]]) {
							send(swarmRequest{Op: op, Target: targets[0], Parent: x.ID, ID: qwPaUUID(), Purpose: x.Purpose, Limit: x.Limit, Revision: x.Revision, Delegate: op == "delegate"})
						}
					}
				})
			}
		})
		})
	})
}

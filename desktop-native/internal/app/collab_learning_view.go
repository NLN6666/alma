package app

import (
	"fmt"
	"os"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

var learningLevels = map[string]string{"secret": "机密", "restricted": "受限", "internal": "内部", "public": "公开"}

func learningLevelTone(level string) string {
	switch level {
	case "secret":
		return "danger"
	case "restricted":
		return "inreview"
	case "internal":
		return "inprogress"
	case "public":
		return "done"
	default:
		return "locked"
	}
}

func (a *App) learningView(c *ui.Context, p *theme.Palette, f *linkFlow) {
	r := f.learning
	v := r.view
	cp := a.collabTheme(p)
	hint := func(s string) { ui.Text(c, s).FillWidth().Wrap().FontSize(13).TextColor(cp.muted) }
	text := func(s string) { ui.Text(c, s).FontSize(13).TextColor(p.Foreground).Wrap().FillWidth() }
	btn := func(k, s string) bool {
		return mgBtn(c.Key(k), p, btnOpt{V: btnOutline, Sm: true, Label: s, Disabled: r.busy}).AlignSelf(ui.Start).Clicked()
	}
	input := func(label, placeholder string, dst *string) {
		ui.Column(c.Key("field-" + label)).Basis(196).Grow(1).MinWidth(0).Gap(6).Children(func() {
			ui.Text(c, label).FontSize(13).FontWeight(550).TextColor(cp.ink)
			g3Textarea(c.Key(label), p, dst, placeholder, 5).Label(label).FillWidth()
		})
	}
	confirm := func(key, label, notice string, q learningRequest) {
		if r.confirm != key {
			if btn(key, label) {
				r.confirm = key
				r.model = a.pickModelFor(f.current)
			}
			return
		}
		text(notice)
		if btn(key+"-ok", "确认："+label) {
			a.learn(f, q)
		}
		if btn(key+"-back", "取消操作") {
			r.confirm = ""
		}
	}
	ui.Scroll(c.Key("learning")).Grow(1).MinHeight(0).FillWidth().Background(cp.shell).Children(func() {
		ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
			ui.Column(c).FillWidth().MaxWidth(1080).Padding(20, 18).Gap(14).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					if mgBtn(c.Key("leave-learning"), p, btnOpt{Label: "返回任务关联", V: btnGhost, Icon: cpIcArrowLeft, Sm: true}).Clicked() {
						if f.cancel != nil {
							f.cancel()
						}
						r.stop()
						f.learning = nil
						if f.directFromTask {
							a.collabLeaveFlow()
						}
						return
					}
					ui.Box(c).Grow(1)
					cpMonoChip(c, cp, "任务 "+cpShortID(f.target.Task)+" · v"+f.target.Version)
				})
				cpPageHeader(c, cp, "项目学习 · 证据与经验", "在项目内整理证据不调用模型。离开页面会丢弃未保存的草稿。", nil)
				if r.notice != "" {
					text(r.notice)
				}
				if r.busy {
					text("正在核实权限与记录版本…")
				}
				if v.User == "" {
					if btn("reload", "重新读取") {
						a.learn(f, learningRequest{Op: "read"})
					}
					return
				}
				blocked := v.Policy.Level == "secret" || os.Getenv("ALMA_DISABLE_LEARNING_RETURN") == "1"
				destination := "允许个人选择模型"
				if v.Policy.LocalOnly {
					destination = "仅本机模型"
				}
				cpSubtleCard(c, cp, "policy", 14, func() {
					ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
						cpStatusPill(c, cp, learningLevelTone(v.Policy.Level), learningLevels[v.Policy.Level])
						cpTagPill(c, cp, "ready", destination)
						ui.Text(c, "有管理权限的成员可在「项目设置 → AI 与数据安全」修改策略。").FontSize(12).TextColor(cp.muted).Basis(260).Grow(1).Wrap()
					})
					if blocked {
						text("已禁止经验回流。不会向个人库发送学习目标。")
					}
				})
				if v.Owner && !blocked {
					for _, review := range v.Reviews {
						if review.Method == "" {
							continue
						}
						cpCard(c, cp, "review-"+review.ID, 16, func() {
							text("项目审批 · " + learningGoals[review.Method] + " · " + review.ID)
							q := learningRequest{ID: review.ID, Revision: review.Revision}
							if !review.Approved {
								q.Op = "approve"
								confirm("approve-"+review.ID, "批准此学习目标", "只允许固定方法。请核对研究方向、组合识别风险和来源许可，无法确认时不要批准。", q)
							} else {
								q.Op = "revoke"
								confirm("owner-stop-"+review.ID, "撤回项目批准", "同时冻结个人经验和派生 Skill。", q)
							}
						})
					}
				}
				ui.Row(c).FillWidth().Wrap().Gap(14).AlignItems(ui.Start).Children(func() {
					ui.Column(c).Basis(456).Grow(2).MinWidth(0).Children(func() {
						cpCard(c, cp, "learning-form", 16, func() {
							avatarHeading(c, cp, "记录判断")
							hint("私有记录仅你自己可见。发布前需要再次确认。")
							if r.form.Parent != "" || r.form.Discussion != "" {
								if r.form.Parent != "" {
									text("转述原记录：" + r.form.Parent + "，不增加独立来源。")
								} else {
									text("引用已发布的讨论摘录与分身建议：" + r.form.Discussion)
								}
								if btn("unlink", "取消引用") {
									r.form.Parent = ""
									r.form.Discussion = ""
								}
							} else {
								ui.Text(c, "原始证据").FontSize(13).FontWeight(550).TextColor(cp.ink)
								agTextArea(c.Key("原始证据"), p, &r.form.Evidence, 76).Lines(3, 8).Label("原始证据").Placeholder("粘贴观察记录、测试数据或资料摘录").FillWidth()
							}
							ui.Row(c).FillWidth().Gap(12).Wrap().Children(func() {
								input("本人意见", "你如何看待这份证据？", &r.form.Opinion)
								input("候选判断", "提出可验证的判断", &r.form.Claim)
							})
							cpDivider(c, cp)
							avatarHeading(c, cp, "验证与修订")
							ui.Row(c).FillWidth().Gap(12).Wrap().Children(func() {
								input("预期", "预计会发生什么？", &r.form.Expect)
								input("实际结果", "记录实际观察", &r.form.Actual)
							})
							ui.Row(c).FillWidth().Gap(12).Wrap().Children(func() {
								input("适用条件", "判断在什么条件下成立？", &r.form.Conditions)
								input("反例", "什么情况会推翻判断？", &r.form.Counterexample)
							})
							ui.Text(c, "修订原因").FontSize(13).FontWeight(550).TextColor(cp.ink)
							g3Input(c.Key("修订原因"), p, &r.form.Reason, "说明调整判断的依据").Label("修订原因").FillWidth()
							cpDivider(c, cp)
							if sButton(c.Key("save"), p, btnPrimary, "保存为项目私有记录", r.busy).AlignSelf(ui.Start).Clicked() {
								q := r.form
								q.Op = "record"
								q.ID = qwPaUUID()
								a.learn(f, q)
								return
							}
							if r.form.Parent == "" {
								q := r.form
								q.Op = "record"
								q.Shared = true
								if r.confirm == "share" {
									q.ID = qwPaUUID()
								}
								confirm("share", "发布到任务证据区", "能查看该任务的成员将看到全部字段。撤回不能删除已被他人读取的内容。", q)
							}
						})
					})
					ui.Column(c).Basis(364).Grow(1).MinWidth(0).Gap(12).Children(func() {
						cpCard(c, cp, "learning-search", 16, func() {
							avatarHeading(c, cp, "任务证据")
							ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
								g3Input(c.Key("query"), p, &r.query, "检索本任务证据").Label("检索本任务证据").Grow(1).MinWidth(0)
								if sButton(c.Key("search"), p, btnOutline, "重新查权并检索", r.busy).Clicked() {
									a.learn(f, learningRequest{Op: "read"})
									return
								}
							})
							hint(fmt.Sprintf("%d 条记录 · %d 个独立来源", len(r.index.hits), r.index.sources))
							if len(r.index.hits) == 0 {
								cpDivider(c, cp)
								hint("暂无匹配的证据。可更换关键词，或先保存一条判断。")
							}
						})
						if len(v.Receipts) > 0 {
							cpSubtleCard(c, cp, "receipts", 14, func() {
								avatarHeading(c, cp, "我的公开与使用记录")
								hint("撤回不能收回已发出的内容。授权时间不代表模型已收到请求。")
								for _, receipt := range v.Receipts {
									if !receipt.Published.IsZero() {
										text("任务公开 · " + receipt.Published.Local().Format(time.DateTime) + " · " + receipt.ID)
									}
									if receipt.Discussion != swarmZero {
										text("已发布的分身答复 · " + receipt.Discussion)
									}
									if !receipt.Authorized.IsZero() {
										text("最近授权主对话使用 · " + receipt.Authorized.Local().Format(time.DateTime) + " · " + receipt.ID)
									}
								}
							})
						}
						for _, hit := range r.index.hits {
							row := hit.record
							cpCard(c, cp, "record-"+row.ID, 16, func() {
								scope := "项目私有"
								if row.Shared {
									scope = "任务公开"
								}
								ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
									cpTagPill(c, cp, "ready", scope)
									cpMonoChip(c, cp, cpShortID(row.ID)+" · v"+row.Version).Tooltip(row.ID)
								})
								text("原始证据：" + row.Evidence + "\n本人意见：" + row.Opinion)
								if row.Parent != swarmZero {
									text("转述自 " + row.Parent)
								}
								if row.Agent != "" {
									text("分身判断：" + row.Agent + "\n已发布的任务讨论：" + row.Discussion)
								}
								text(hit.summary + "\n适用条件：" + row.Conditions + " · 反例：" + row.Counterexample)
								if hit.skill != "" {
									text("项目内候选 Skill（仅文字，未启用）：" + hit.skill)
								}
								if btn("relay-"+row.ID, "引用此证据作新判断") {
									r.form.Parent = row.ID
									r.form.Discussion = ""
									r.form.Evidence = ""
								}
								review := r.index.reviews[row.ID]
								q := learningRequest{ID: row.ID, Revision: review.Revision}
								if row.Author == v.User && row.Parent == swarmZero {
									q.Op = "withdraw"
									confirm("withdraw-"+row.ID, "撤回原证据", "同一来源的转述、待办、经验和 Skill 将一起失效。已发出的模型请求及已公开的答复不能撤回。", q)
								}
								if row.Author != v.User || blocked {
									return
								}
								if review.Method == "" {
									for _, method := range []string{"roots", "union", "intersection"} {
										q.Op = "propose"
										q.Method = method
										confirm(row.ID+method, "提议："+learningGoals[method], "项目负责人只审核固定学习目标，不会收到私有证据。请排除敏感方向、参数和组合泄露。", q)
									}
									return
								}
								text("学习目标：" + learningGoals[review.Method])
								if !review.Consented {
									q.Op = "consent"
									confirm("consent-"+row.ID, "本人同意验证与回流", "仅在项目批准且独立合成验证通过后，个人经验区才会接收通用方法。", q)
								}
								if !review.Approved {
									text("等待项目负责人批准。")
								}
								if review.Failed {
									text("合成反例推翻了目标，未写入个人经验区。")
								} else if review.Approved && review.Consented && review.Grant == swarmZero {
									if btn("verify-"+row.ID, "用独立合成材料验证") {
										q.Op = "verify"
										a.learn(f, q)
										return
									}
								}
								if m, ok := r.index.personal[review.Grant]; ok {
									text("个人经验 · " + review.Adopted.Local().Format(time.DateTime) + "\n" + m.context())
									q.Grant = review.Grant
									if !review.Skill {
										preview, _ := independentMethod(review.Method, true)
										q.Op = "skill"
										confirm("skill-"+row.ID, "启用文字 Skill", preview.Skill+"\n不含代码、依赖、文件或工具权限。", q)
									}
									if a.tdPersonal() {
										q.Op = "use"
										confirm("use-"+row.ID, "仅本轮交给个人主对话", "模型："+r.model+"。会产生一次对话请求，答复留在个人历史中。只附上方通用方法，不发送项目记录。", q)
									} else {
										text("如需使用，请从个人主对话进入项目学习。")
									}
								}
								q.Op = "revoke"
								confirm("revoke-"+row.ID, "撤销回流", "冻结该经验及文字 Skill，保留项目原始证据。", q)
							})
						}
					})
				})
			})
		})
	})
}

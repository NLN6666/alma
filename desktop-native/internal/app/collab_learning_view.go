package app

import (
	"fmt"
	"os"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

var learningLevels = map[string]string{"secret": "机密", "restricted": "受限", "internal": "内部", "public": "公开"}

func (a *App) learningView(c *ui.Context, p *theme.Palette, f *linkFlow) {
	r := f.learning
	v := r.view
	text := func(s string) { ui.Text(c, s).FontSize(13).TextColor(p.Foreground).Wrap().FillWidth() }
	btn := func(k, s string) bool {
		return mgBtn(c.Key(k), p, btnOpt{V: btnOutline, Sm: true, Label: s, Disabled: r.busy}).Clicked()
	}
	input := func(label string, dst *string) { artGInput(c.Key(label), p, dst, label, 34).Label(label).FillWidth() }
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
	cp := a.collabTheme(p)
	ui.Scroll(c.Key("learning")).Grow(1).MinHeight(0).FillWidth().Background(cp.shell).Children(func() {
		ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
		ui.Column(c).FillWidth().MaxWidth(920).Padding(22, 24).Gap(12).Children(func() {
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
			cpPageHeader(c, cp, "项目学习 · 证据与经验", "记录任务证据、判断与反例，并在受控策略下审批经验回流。", nil)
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
			text(learningLevels[v.Policy.Level] + " · " + destination + "。项目内整理不调用模型。退出页面会丢弃未保存草稿。")
			if v.Owner {
				text("项目策略影响所有任务。更改后，已有回流授权失效。")
				for _, level := range []string{"secret", "restricted", "internal", "public"} {
					if level != v.Policy.Level {
						confirm("level-"+level, "改为"+learningLevels[level], "修改整个项目的资料级别，并恢复仅本机模型。", learningRequest{Op: "policy", Level: level, LocalOnly: true})
					}
				}
				if v.Policy.Level != "secret" {
					label := "限制为本机模型"
					if v.Policy.LocalOnly {
						label = "允许成员自选云端模型"
					}
					confirm("model-policy", label, "此设置影响项目对话和分身，不能放宽成员本机限制。", learningRequest{Op: "policy", Level: v.Policy.Level, LocalOnly: !v.Policy.LocalOnly})
				}
			}
			if blocked {
				text("已禁止经验回流。不会向个人库发送学习目标。")
			}
			if v.Owner && !blocked {
				for _, review := range v.Reviews {
					if review.Method == "" {
						continue
					}
					text("项目审批 · " + learningGoals[review.Method] + " · " + review.ID)
					q := learningRequest{ID: review.ID, Revision: review.Revision}
					if !review.Approved {
						q.Op = "approve"
						confirm("approve-"+review.ID, "批准此学习目标", "只允许固定方法。请核对研究方向、组合识别风险和来源许可，无法确认时不要批准。", q)
					} else {
						q.Op = "revoke"
						confirm("owner-stop-"+review.ID, "撤回项目批准", "同时冻结个人经验和派生 Skill。", q)
					}
				}
			}
			text("记录判断 · 默认仅本人在此任务可见")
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
				input("原始证据", &r.form.Evidence)
			}
			input("本人意见", &r.form.Opinion)
			input("候选判断", &r.form.Claim)
			input("预期", &r.form.Expect)
			input("实际结果", &r.form.Actual)
			input("修订原因", &r.form.Reason)
			input("适用条件", &r.form.Conditions)
			input("反例", &r.form.Counterexample)
			if btn("save", "保存为项目私有记录") {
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
			input("检索本任务证据", &r.query)
			if btn("search", "重新查权并检索") {
				a.learn(f, learningRequest{Op: "read"})
				return
			}
			text(fmt.Sprintf("%d 条记录 · %d 个独立来源", len(r.index.hits), r.index.sources))
			if len(v.Receipts) > 0 {
				text("我的公开与使用记录 · 撤回不能收回已发出的内容。授权时间不代表模型已收到请求。")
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
			}
			for _, hit := range r.index.hits {
				row := hit.record
				scope := "项目私有"
				if row.Shared {
					scope = "任务公开"
				}
				text(scope + " · " + row.ID + " · v" + row.Version + "\n原始证据：" + row.Evidence + "\n本人意见：" + row.Opinion)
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
					continue
				}
				if review.Method == "" {
					for _, method := range []string{"roots", "union", "intersection"} {
						q.Op = "propose"
						q.Method = method
						confirm(row.ID+method, "提议："+learningGoals[method], "项目负责人只审核固定学习目标，不会收到私有证据。请排除敏感方向、参数和组合泄露。", q)
					}
					continue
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
			}
		})
		})
	})
}

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

var avatarActionLabels = map[string]string{
	"read_context":        "读取任务资料",
	"call_model":          "调用成员 BYOK 模型",
	"edit_local":          "本地修改文件",
	"run_tests":           "运行测试命令",
	"git_commit":          "本地 Git 提交",
	"git_push":            "推送开发分支",
	"create_or_reuse_pr":  "创建或复用 PR",
	"upload_files":        "上传交付附件",
	"submit_review":       "首次送审",
	"revise_on_ci":        "CI 失败自动修订",
	"revise_on_rejection": "正式驳回自动修订",
}

func (a *App) avatarInitDesk(f *linkFlow) *avatarDesk {
	d := f.avatar
	if d.loaded {
		return d
	}
	dir := avatarStoreDir()
	deviceID, err := loadOrCreateDeviceID(dir)
	if err != nil {
		d.notice = err.Error()
		d.loaded = true
		return d
	}
	path := avatarGrantPath(dir, f.key, f.target.Project)
	g, exists, err := loadAvatarGrant(path)
	if err != nil {
		d.notice = err.Error()
	}
	if !exists {
		g = defaultAvatarGrant(a.collab.panel, f.target, deviceID)
	} else {
		if g.DeviceID != deviceID {
			d.notice = "此授权属于另一台设备，请重新授权。"
		}
	}
	if f.tree.Root != "" {
		g.WorkspaceRootID = f.tree.Root
		g.WorkspaceRootPath = f.tree.RootPath
		g.WorkspacePath = f.tree.Path
	}
	d.grant = g
	d.writableText = strings.Join(g.WritablePaths, "\n")
	d.dispatchText = strings.Join(g.AllowedDispatchers, "\n")
	if f.target.Task != "" {
		runner := &avatarRunner{StoreDir: dir, DeviceID: deviceID}
		if rec, ok, err := loadAvatarRun(runner.runPath(a.collab.panel, f.target)); err == nil && ok {
			d.run = rec
			d.hasRun = true
		}
	}
	d.loaded = true
	d.verdict = evaluateAvatarAuthority(avatarAuthorityInput{
		Grant:          d.grant,
		Policy:         d.remotePolicy,
		Now:            time.Now().UTC(),
		DeviceID:       deviceID,
		WorkspaceTrust: f.tree.Root != "" && a.tpTrusted(f.tree.Root),
		CurrentHost:    d.grant.ProviderEndpointHost,
		TokenValid:     true,
	})
	return d
}

func (a *App) avatarRunRemote(f *linkFlow, op string) {
	d := f.avatar
	if f.busy || !a.linkActive(f) {
		return
	}
	f.busy = true
	d.notice = ""
	d.stepping = op == "run_step"
	timeout := 15 * time.Second
	if d.stepping {
		timeout = 5 * time.Minute
	}
	if op == "bind" || d.stepping || op == "revoke_sync" {
		a.collab.stopAvatar()
	}
	ctx, cancel := context.WithTimeout(a.ctx, timeout)
	f.cancel = cancel
	panel := a.collab.panel
	target := f.target
	path := avatarGrantPath(avatarStoreDir(), f.key, target.Project)
	g := d.grant
	runner := a.newAvatarRunner(ctx, g.DeviceID)
	policy := d.remotePolicy
	client := a.client
	go func() {
		defer cancel()
		var outNotice string
		var nextPolicy *deliveryPolicyEnvelope
		nextGrant := g
		var err error
		if op == "bot" {
			executor, e := resolveProjectExecutor(ctx, client, panel, target)
			a.update(func() {
				if !a.linkActive(f) || f.avatar != d {
					return
				}
				f.busy = false
				if e != nil || a.client != client {
					d.notice = "未找到可执行的项目 Bot。请核对项目配置、房间状态、目标负责人及前置任务。"
					return
				}
				d.grant.Executor = &executor
				d.notice = "已选择本机 Bot。预览并同步授权后生效。"
			})
			return
		}
		if op == "providers" {
			ps, e := client.ProvList(ctx)
			err = e
			a.update(func() {
				if !a.linkActive(f) || f.avatar != d {
					return
				}
				f.busy = false
				if err != nil {
					d.notice = "读取模型服务失败：" + err.Error()
					return
				}
				d.providers = nil
				for _, p := range ps {
					if a2ProviderReady(p) {
						if _, ok := providerEndpointHost(p); ok {
							d.providers = append(d.providers, p)
						}
					}
				}
				d.notice = fmt.Sprintf("已加载 %d 个可披露接收方主机的可用模型服务。", len(d.providers))
			})
			return
		}
		ag, e := avatarAgent(panel, target)
		if e != nil {
			err = e
		} else {
			call := func(c context.Context, name string, args any, out any) error {
				return avatarCallMCP(ag, c, name, args, out)
			}
			switch op {
			case "run_step":
				summary, e := runner.ReconcileAndStep(ctx, panel, target, path)
				err = e
				a.update(func() {
					if !a.linkActive(f) || f.avatar != d || !d.stepping {
						return
					}
					d.run = summary.Run
					d.hasRun = true
				})
				if err == nil {
					outNotice = fmt.Sprintf("执行器状态：%s（动作：%s，模型调用：%d）", summary.State, summary.Action, summary.ModelCalls)
				}
			case "read_policy":
				if e := verifyAvatarToken(ctx, call, target); e != nil {
					err = e
					break
				}
				var env deliveryPolicyEnvelope
				if e := call(ctx, "get_delivery_policy", map[string]any{"projectId": target.Project, "taskId": target.Task}, &env); e != nil {
					err = e
					break
				}
				nextPolicy = &env
				adapted := adaptDeliveryEnvelope(env)
				if adapted.AutomationDisabled {
					outNotice = "检测到未知契约版本或枚举（" + adapted.Reason + "），已关闭自动策略并保留手动入口。"
				} else {
					outNotice = "已读取服务端节点策略。"
				}
			case "bind":
				if err = g.checkProjectBot(ctx, client, target); err != nil {
					break
				}
				nextGrant, err = syncBindAvatarGrant(ctx, call, path, g, target, policy)
				if err == nil {
					outNotice = "已保存并同步授权引用 v" + fmt.Sprint(nextGrant.GrantVersion) + "。"
				}
			case "revoke_sync":
				var synced bool
				nextGrant, synced, err = syncRevokeAvatarGrant(ctx, call, path, g, target)
				if synced && err == nil {
					outNotice = "已核实并同步撤权。"
				} else if err != nil {
					outNotice = "本机已停用 · 远端撤权待同步：" + err.Error()
					err = nil
				}
			}
		}
		a.update(func() {
			if !a.linkActive(f) || f.avatar != d {
				return
			}
			if op == "run_step" && !d.stepping {
				return
			}
			f.busy = false
			d.stepping = false
			if op == "run_step" {
				if live, ok, e := loadAvatarGrant(path); e == nil && ok {
					nextGrant = live
				}
			}
			d.grant = nextGrant
			if op == "bind" || op == "run_step" || op == "revoke_sync" {
				a.wakeAvatar()
			}
			if nextPolicy != nil {
				d.remotePolicy = nextPolicy
			}
			if err != nil {
				d.notice = err.Error()
			} else if outNotice != "" {
				d.notice = outNotice
			}
			d.verdict = evaluateAvatarAuthority(avatarAuthorityInput{
				Grant:          d.grant,
				Policy:         d.remotePolicy,
				Now:            time.Now().UTC(),
				DeviceID:       d.grant.DeviceID,
				WorkspaceTrust: f.tree.Root != "" && a.tpTrusted(f.tree.Root),
				CurrentHost:    d.grant.ProviderEndpointHost,
				TokenValid:     err == nil,
			})
		})
	}()
}

func (a *App) avatarView(c *ui.Context, p *theme.Palette, f *linkFlow) {
	d := a.avatarInitDesk(f)
	g := &d.grant
	text := func(v string) { ui.Text(c, v).FontSize(13).TextColor(p.Foreground).FillWidth() }
	muted := func(v string) { ui.Text(c, v).FontSize(12).TextColor(p.MutedForeground).FillWidth() }
	button := func(key, label string) bool {
		return mgBtn(c.Key(key), p, btnOpt{Label: label, V: btnOutline, Sm: true, Disabled: f.busy}).Clicked()
	}
	input := func(key, placeholder string, v *string) {
		artGInput(c.Key(key), p, v, placeholder, 34).Label(placeholder).FillWidth()
	}

	ui.Scroll(c.Key("avatar-scroll")).Grow(1).FillWidth().MinHeight(0).Children(func() {
		ui.Column(c).Padding(20).Gap(10).FillWidth().Children(func() {
			if sButton(c.Key("avatar-back"), p, btnGhost, "返回关联页面", f.busy).Clicked() {
				f.avatar = nil
				return
			}
			ui.Text(c, "项目分身与预授权 (ADE)").FontSize(16).TextColor(p.Foreground)
			text("AD2–AD4（MVP）：项目启用自动交付后，按本机预授权在隔离工作树中开发、测试、提 PR 并送审。")
			muted("项目 " + f.target.Project + " · 账号 " + f.target.User)
			muted("本机设备 ID · " + g.DeviceID + " · 授权 " + g.GrantID + " (v" + fmt.Sprint(g.GrantVersion) + ") · 状态 " + g.Status)
			if g.PendingSyncOp == "revoke" {
				text("本机已停用 · 远端撤权待同步（操作 ID：" + g.PendingOperationID + "）")
			}
			if d.notice != "" {
				text(d.notice)
			}
			if g.Status == "Active" && (!f.busy || d.stepping) {
				pause := sButton(c.Key("avatar-pause"), p, btnOutline, "暂停分身", false).Clicked()
				revoke := sButton(c.Key("avatar-revoke"), p, btnOutline, "立即撤销本机授权", false).Clicked()
				if pause || revoke {
					a.collab.stopAvatar()
					if d.stepping {
						f.cancel()
						d.stepping = false
						f.busy = false
					}
					path := avatarGrantPath(avatarStoreDir(), f.key, f.target.Project)
					status := "Paused"
					if revoke {
						status = "Revoked"
					}
					updated, err := stopAvatarGrant(path, *g, status, "member_revoked_local")
					if err != nil {
						d.notice = err.Error()
						return
					}
					d.grant = updated
					d.confirmOp = ""
					d.notice = "已在本机暂停分身，保留所有进度与工作树。"
					if revoke {
						d.notice = "本机已停用 · 正在尝试同步远端撤权…"
						a.avatarRunRemote(f, "revoke_sync")
					}
					return
				}
			}
			if f.busy {
				text("正在核对单项目非管理分身凭据与服务端策略…")
				return
			}

			if d.confirmOp != "" {
				text("请确认以下配置与数据接收范围：")
				text(d.confirmText)
				if button("avatar-confirm-ok", "确认保存授权") {
					op := d.confirmOp
					d.confirmOp = ""
					d.confirmText = ""
					a.avatarRunRemote(f, op)
					return
				}
				if button("avatar-confirm-cancel", "取消") {
					d.confirmOp = ""
					d.confirmText = ""
					d.notice = "已取消，未发送请求或调用模型。"
					return
				}
				return
			}

			if f.target.Task != "" && button("avatar-read-policy", "读取节点派发策略") {
				a.avatarRunRemote(f, "read_policy")
				return
			}
			if button("avatar-load-providers", "读取可用 BYOK 模型服务") {
				a.avatarRunRemote(f, "providers")
				return
			}
			if d.remotePolicy != nil && d.remotePolicy.Policy != nil {
				rp := d.remotePolicy.Policy
				text(fmt.Sprintf("服务端策略 v%s · 模式 %s · 时机 %s · 项目开关 %v · 外部规则 %s",
					rp.PolicyVersion.String(), rp.Mode, rp.Timing, d.remotePolicy.ExecutionEnabled, rp.ExternalRuleStatus))
			}
			if d.hasRun {
				text(fmt.Sprintf("本地执行记录：%s · 周期 %d · 修订 %d/%d · 租约代次 v%d · 执行版本 v%d",
					d.run.LocalState, d.run.ExecutionCycle, d.run.RevisionRound, g.RevisionLimit, d.run.LeaseGeneration, d.run.ExecutionVersion))
				if d.run.FailureCategory != "" {
					muted("最近失败分类：" + d.run.FailureCategory + " · " + d.run.LastRevisionReason)
				}
				if d.run.WorktreePath != "" {
					muted("隔离工作树：" + d.run.WorktreePath + " · 分支 " + d.run.BranchName)
				}
				if d.run.PullNumber != "" {
					repair := ""
					if d.run.RepairsSubmissionID != "" {
						repair = " · 修复提交 " + d.run.RepairsSubmissionID
					}
					muted("工作中 PR #" + d.run.PullNumber + " · HEAD " + d.run.HeadSHA + repair)
				}
				if len(d.run.StagedFiles) > 0 {
					muted(fmt.Sprintf("已暂存提交附件：%d 个（独立于公开评论）", len(d.run.StagedFiles)))
				}
				if d.run.TestPassed {
					muted("本地测试通过（快照 " + d.run.TestedSnapshotDigest + "）")
				}
				muted(fmt.Sprintf("累计用量：请求 %d · Token %d · 费用 %d 微美元",
					d.run.UsedModelRequests, d.run.UsedTotalTokens, d.run.UsedCostUSDMicros))
				if d.run.BlockedReason != "" {
					muted("阻塞原因：" + d.run.BlockedReason + "（可在 CollabPanel 抽屉暂停或人工接管）")
				}
			}
			if f.target.Task != "" && button("avatar-run-step", "执行单步 / 轮询核对") {
				a.avatarRunRemote(f, "run_step")
				return
			}

			trustState := "未信任"
			if f.tree.Root != "" && a.tpTrusted(f.tree.Root) {
				trustState = "已受信任"
			}
			text("工作区根目录：" + g.WorkspaceRootPath + "（" + trustState + "）")
			input("avatar-agent-id", "分身名称标识", &g.AgentID)
			if g.Executor != nil {
				ui.Text(c, "执行 Bot @"+g.Executor.Bot.Slug+" · "+g.Executor.Bot.Brief).FontSize(13).TextColor(p.Foreground).Wrap().FillWidth()
				if button("avatar-unbind-bot", "改用独立分身（重新授权后生效）") {
					g.Executor = nil
				}
			}
			if swarmEnabled() && button("avatar-bind-bot", "选择项目 Bot 或当前目标负责人") {
				a.avatarRunRemote(f, "bot")
				return
			}
			input("avatar-dispatchers", "允许的派发人 UUID（每行一个，留空表示项目授权派发人）", &d.dispatchText)
			input("avatar-writable", "可写相对路径（每行一条，禁止 .. 与 .git）", &d.writableText)
			input("avatar-test-cmd", "测试命令", &g.TestCommand)

			if len(d.providers) > 0 {
				text("选择 BYOK 模型服务（仅列出可披露接收方主机的服务）")
				for _, prov := range d.providers {
					host, ok := providerEndpointHost(prov)
					if !ok {
						continue
					}
					label := prov.Name + " (" + prov.Type + " → " + host + ")"
					if g.ProviderID == prov.ID {
						label = "✓ " + label
					}
					if button("prov-"+prov.ID, label) {
						g.ProviderID = prov.ID
						g.ProviderName = prov.Name
						g.ProviderType = prov.Type
						g.ProviderEndpointHost = host
						if len(prov.Models) > 0 {
							g.ModelKey = prov.ID + ":" + prov.Models[0]
						}
					}
				}
			}

			text("数据接收方与资料范围预览")
			modelTarget := "尚未选择模型服务（未授权不会发起任何模型调用）"
			if g.ProviderEndpointHost != "" {
				modelTarget = fmt.Sprintf("模型服务：%s (%s) → %s", g.ProviderName, g.ProviderType, g.ProviderEndpointHost)
			}
			muted(modelTarget)
			muted("CollabPanel：" + a.collab.panel + "（仅同步无密钥 GrantRef、版本、范围与设备标识）")
			if f.target.URL != "" {
				muted("Gitea：" + f.target.URL + "（仅在预授权 Git/PR 时由本机成员凭据推送开发分支）")
			}

			text("允许发送给模型的任务资料（另含可写文件内容）")
			for _, ref := range []struct{ key, label string }{
				{"title", "任务标题"}, {"description", "任务说明及验收条件"}, {"checklist", "检查清单"},
				{"dependencies", "依赖摘要"}, {"attachments", "任务附件名称与大小"},
			} {
				prefix := "[ ] "
				if g.ReadableRefs[ref.key] {
					prefix = "[x] "
				}
				if button("ref-"+ref.key, prefix+ref.label) {
					g.ReadableRefs[ref.key] = !g.ReadableRefs[ref.key]
				}
			}

			text("预算、有效期与修订上限")
			muted(fmt.Sprintf("请求上限 %d · Token 上限 %d · 费用上限 %d 微美元 · 时长 %d 分钟 · 有效期 %d 天 · 自动修订上限 %d 轮 · 离开策略 %s",
				g.MaxModelRequests, g.MaxTotalTokens, g.MaxCostUSDMicros, g.MaxWallMinutes, g.LifetimeDays, g.RevisionLimit, g.LeavePolicy))
			for _, lim := range []int{0, 1, 2} {
				label := fmt.Sprintf("修订上限 %d 轮", lim)
				if g.RevisionLimit == lim {
					label = "✓ " + label
				}
				if button(fmt.Sprintf("rev-%d", lim), label) {
					g.RevisionLimit = lim
				}
			}
			for _, days := range []int{7, 30, 90} {
				label := fmt.Sprintf("有效期 %d 天", days)
				if g.LifetimeDays == days {
					label = "✓ " + label
				}
				if button(fmt.Sprintf("days-%d", days), label) {
					g.LifetimeDays = days
					g.ExpiresAt = time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour).Format(time.RFC3339)
				}
			}
			muted("个人记忆回流：默认关闭 · 项目经验回流：默认关闭")

			text("逐项预授权动作（未勾选项自动回退人工逐项确认流程）")
			for _, action := range deliveryKnownActions {
				label := avatarActionLabels[action]
				if label == "" {
					label = action
				}
				prefix := "[ ] "
				if g.PreauthorizedActions[action] {
					prefix = "[x] "
				}
				if button("act-"+action, prefix+label) {
					g.PreauthorizedActions[action] = !g.PreauthorizedActions[action]
				}
			}

			if len(d.verdict.BlockedReasons) > 0 {
				muted("当前阻塞原因：" + strings.Join(d.verdict.BlockedReasons, "、"))
			}

			if button("avatar-preview-bind", "预览保存并同步授权引用") {
				writable, err := validateAvatarWritablePaths(d.writableText)
				if err != nil {
					d.notice = err.Error()
					return
				}
				g.WritablePaths = writable
				var dispatchers []string
				for _, line := range strings.Split(d.dispatchText, "\n") {
					id := strings.TrimSpace(line)
					if id != "" {
						dispatchers = append(dispatchers, id)
					}
				}
				g.AllowedDispatchers = dispatchers
				g.Automatic = true
				executor := "独立分身"
				if g.Executor != nil {
					executor = "@" + g.Executor.Bot.Slug + " · " + g.Executor.Bot.Brief
				}
				summary, _ := json.MarshalIndent(map[string]any{
					"本机执行角色（使用本次授权的模型与额度）": executor,
					"自动执行":                 "保存后在当前项目内自动推进；离开项目暂停，重连后重新核对。",
					"任务范围":                 f.target.Task,
					"模型可见资料":               g.ReadableRefs,
					"测试命令":                 g.TestCommand,
					"deviceId":             g.DeviceID,
					"agentId":              g.AgentID,
					"modelRecipientHost":   g.ProviderEndpointHost,
					"writablePaths":        g.WritablePaths,
					"preauthorizedActions": g.enabledActions(),
					"revisionLimit":        g.RevisionLimit,
					"expiresAt":            g.ExpiresAt,
				}, "", "  ")
				d.confirmOp = "bind"
				d.confirmText = string(summary)
				return
			}
			if g.PendingSyncOp == "revoke" && button("avatar-sync-revoke", "同步/核实远端撤权回执") {
				a.avatarRunRemote(f, "revoke_sync")
				return
			}
			if f.target.Task != "" && button("avatar-manual-fallback", "转人工逐项确认流程") {
				if g.Status == "Active" {
					d.notice = "请先暂停分身，再转人工。"
					return
				}
				f.avatar = nil
				f.work = &workState{model: a.pickModelFor(f.chat), op: "preview"}
				a.loadLink(f, f.workspace, "work")
				return
			}
		})
	})
}

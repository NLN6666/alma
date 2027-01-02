package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/delivery"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

var avatarActionLabels = map[string]string{
	"read_context":        "读取任务资料",
	"call_model":          "调用自有模型",
	"edit_local":          "本地修改文件",
	"run_tests":           "运行测试命令",
	"git_commit":          "本地 Git 提交",
	"git_push":            "推送开发分支",
	"create_or_reuse_pr":  "创建或复用 PR",
	"upload_files":        "上传交付附件",
	"submit_review":       "首次送审",
	"revise_on_ci":        "CI 失败自动修订",
	"revise_on_rejection": "驳回后自动修订",
}

var avatarRefKeys = []string{"title", "description", "checklist", "dependencies", "attachments"}
var avatarRefLabels = map[string]string{
	"title": "任务标题", "description": "任务说明及验收条件", "checklist": "检查清单",
	"dependencies": "依赖摘要", "attachments": "附件名称与大小",
}

func avatarHeading(c *ui.Context, cp cpTheme, title string) {
	ui.Text(c, title).FontSize(16).FontWeight(650).TextColor(cp.ink)
}

func avatarChecks(c *ui.Context, p *theme.Palette, prefix string, keys []string, labels map[string]string, values map[string]bool) {
	ui.Row(c.Key(prefix + "options")).FillWidth().Wrap().Gap(10).Children(func() {
		for _, key := range keys {
			ui.Column(c.Key(prefix + key)).Basis(166).Grow(1).Children(func() {
				if sCheckbox(c, p, labels[key], values[key], values == nil) && values != nil {
					values[key] = !values[key]
				}
			})
		}
	})
}

func avatarLimit(c *ui.Context, cp cpTheme, key, label string, current int, choices []cpSegItem, set func(int)) {
	ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(8).Children(func() {
		ui.Text(c, label).FontSize(14).TextColor(cp.ink).Grow(1)
		cpSegTabs(c, cp, key, choices, strconv.Itoa(current), func(value string) {
			if n, err := strconv.Atoi(value); err == nil {
				set(n)
			}
		})
	})
}

func avatarBudget(g *avatarGrant) string {
	leave := g.LeavePolicy
	if leave == "PauseOnLeave" {
		leave = "离开项目时暂停"
	}
	pricing := "价格未核验（自动模型调用将暂停）"
	if g.InputPriceMicrosPer1K > 0 && g.OutputPriceMicrosPer1K > 0 {
		maxOut := g.MaxOutputTokens
		if maxOut <= 0 {
			maxOut = 4096
		}
		pricing = fmt.Sprintf("输入 %d / 输出 %d 微美元每千 Token，单次输出上限 %d Token",
			g.InputPriceMicrosPer1K, g.OutputPriceMicrosPer1K, maxOut)
		if g.PerRequestMaxCostMicros > 0 {
			pricing += fmt.Sprintf("，单次成本上限 %d 微美元", g.PerRequestMaxCostMicros)
		}
	}
	return fmt.Sprintf("上限：%d 次请求，%d Token，%s 美元，%d 分钟。%s。%s。", g.MaxModelRequests, g.MaxTotalTokens, strconv.FormatFloat(float64(g.MaxCostUSDMicros)/1e6, 'f', -1, 64), g.MaxWallMinutes, pricing, leave)
}

func avatarConfirmation(c *ui.Context, cp cpTheme, f *linkFlow, panel string) {
	g := &f.avatar.grant
	line := func(label, value string) {
		if value == "" {
			value = "未设置"
		}
		ui.Row(c).FillWidth().Gap(10).Children(func() {
			ui.Text(c, label).Width(82).Shrink(0).FontSize(13).TextColor(cp.muted)
			ui.Text(c, value).MinWidth(0).Grow(1).Wrap().FontSize(14).TextColor(cp.ink)
		})
	}
	selected := func(keys []string, labels map[string]string, on map[string]bool) string {
		var names []string
		for _, key := range keys {
			if on[key] {
				names = append(names, labels[key])
			}
		}
		if len(names) == 0 {
			return "无"
		}
		return strings.Join(names, "、")
	}
	cpCard(c, cp, "avatar-review", 18, func() {
		avatarHeading(c, cp, "确认授权范围")
		ui.Text(c, "保存后，分身可按以下授权自动执行任务。重连后会重新核对权限。").Wrap().FontSize(14).TextColor(cp.muted)
		line("项目", f.target.Project)
		line("任务", f.target.Task)
		line("本机设备", g.DeviceID)
		line("分身标识", g.AgentID)
		executor := "独立分身"
		if g.Executor != nil {
			executor = "@" + g.Executor.Bot.Slug + " · " + g.Executor.Bot.Brief
		}
		line("执行角色", executor)
		dispatchers := strings.Join(g.AllowedDispatchers, "、")
		if dispatchers == "" {
			dispatchers = "项目授权的派发人"
		}
		line("派发人", dispatchers)
		cpDivider(c, cp)
		line("协作服务", panel)
		if f.target.URL != "" {
			line("代码仓库", f.target.URL)
		}
		line("模型接收方", g.ProviderEndpointHost)
		line("可见资料", selected(avatarRefKeys, avatarRefLabels, g.ReadableRefs)+"（另含可写文件内容）")
		line("可写路径", strings.Join(g.WritablePaths, "\n"))
		line("测试命令", g.TestCommand)
		line("自动操作", selected(deliveryKnownActions, avatarActionLabels, g.PreauthorizedActions))
		line("预算", avatarBudget(g))
		line("修订上限", fmt.Sprintf("%d 轮", g.RevisionLimit))
		line("到期时间", g.ExpiresAt)
	})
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
	if g.InputPriceMicrosPer1K > 0 {
		d.inputPriceText = strconv.FormatInt(g.InputPriceMicrosPer1K, 10)
	}
	if g.OutputPriceMicrosPer1K > 0 {
		d.outputPriceText = strconv.FormatInt(g.OutputPriceMicrosPer1K, 10)
	}
	if g.MaxOutputTokens > 0 {
		d.maxOutputTokText = strconv.Itoa(g.MaxOutputTokens)
	}
	if g.PerRequestMaxCostMicros > 0 {
		d.perReqMaxCostText = strconv.FormatInt(g.PerRequestMaxCostMicros, 10)
	}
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
	policy := d.remotePolicy
	client := a.client
	go func() {
		defer cancel()
		var outNotice string
		var nextPolicy *deliveryPolicyEnvelope
		nextGrant := g
		var err error
		if op == "run_step" {
			// P0-1: NEVER bypass three-tier pilot mode or single-writer via legacy ReconcileAndStep.
			// Route exclusively through the sole alma-delivery worker's reverify command.
			var notice string
			if !a.deliveryManagedBySidecar() {
				notice = "后台交付工作进程未就绪（默认关闭），已拒绝旧路径直接执行。请先开启并连接后台交付宿主后重试。"
			} else {
				sid := delivery.ScopeIDOf(panel, target.User, target.Project)
				res := a.deliverySendCommand(sid, g.GrantVersion, "reverify", map[string]string{
					"taskId": target.Task,
					"reason": "manual_reverify",
				})
				if res.Status == delivery.StatusRejected || res.Status == delivery.StatusConflict {
					notice = "后台重核被拒绝：" + string(res.Data)
				} else {
					notice = fmt.Sprintf("已通过后台唯一执行器提交重核请求（状态：%s）。", res.Status)
				}
			}
			a.update(func() {
				if !a.linkActive(f) || f.avatar != d {
					return
				}
				f.busy = false
				d.stepping = false
				d.notice = notice
			})
			return
		}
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
			if op == "bind" {
				// Explicit bind preview confirmation satisfies non-observe confirmation.
				a.deliverySyncGrantWithConfirm(path, nextGrant, true)
				a.wakeAvatar()
			} else if op == "run_step" || op == "revoke_sync" {
				a.deliverySyncGrant(path, nextGrant)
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
	cp := a.collabTheme(p)
	text := func(v string) { ui.Text(c, v).FontSize(14).TextColor(cp.ink).Wrap().FillWidth() }
	muted := func(v string) { ui.Text(c, v).FontSize(13).TextColor(cp.muted).Wrap().FillWidth() }
	button := func(key, label string) bool {
		return mgBtn(c.Key(key), p, btnOpt{Label: label, V: btnOutline, Sm: true, Disabled: f.busy}).AlignSelf(ui.Start).Clicked()
	}

	ui.Scroll(c.Key("avatar-scroll" + d.confirmOp)).Grow(1).FillWidth().MinHeight(0).Background(cp.shell).Children(func() {
		cpPageSheet(c, cp, 1060, func() {
			ui.Row(c).FillWidth().Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
				if mgBtn(c.Key("avatar-back"), p, btnOpt{Label: "返回关联页面", Icon: cpIcArrowLeft, V: btnGhost, Sm: true, Disabled: f.busy}).Clicked() {
					f.avatar = nil
				}
				ui.Box(c).Grow(1)
				if f.target.Task != "" {
					cpMonoChip(c, cp, "任务 "+cpShortID(f.target.Task))
				}
				label := "身份详情"
				if d.showIDs {
					label = "收起详情"
				}
				if button("avatar-ids", label) {
					d.showIDs = !d.showIDs
				}
			})
			if f.avatar == nil {
				return
			}
			if d.showIDs {
				cpSubtleCard(c, cp, "avatar-identities", 12, func() {
					muted("项目：" + f.target.Project + "　账号：" + f.target.User)
					muted("本机设备：" + g.DeviceID + "　授权：" + g.GrantID + " · v" + fmt.Sprint(g.GrantVersion))
				})
			}
			status := map[string]string{"Active": "已启用", "Draft": "草稿", "Paused": "已暂停", "Revoked": "已撤销"}[g.Status]
			if status == "" {
				status = g.Status
			}
			cpPageHeader(c, cp, "项目分身与预授权", "设置分身可读取的资料和可执行的操作。保存前可以核对授权范围。", func() {
				cpStatusPill(c, cp, g.Status, status)
			})
			if g.PendingSyncOp == "revoke" {
				text("本机已停用 · 远端撤权待同步（操作 ID：" + g.PendingOperationID + "）")
			}
			if d.notice != "" {
				text(d.notice)
			}
			if g.Status == "Active" && (!f.busy || d.stepping) {
				var pause, revoke bool
				ui.Row(c).FillWidth().Gap(8).Wrap().Children(func() {
					pause = sButton(c.Key("avatar-pause"), p, btnOutline, "暂停分身", false).Clicked()
					revoke = sButton(c.Key("avatar-revoke"), p, btnDanger, "立即撤销本机授权", false).Clicked()
				})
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
					sid := delivery.ScopeIDOf(a.collab.panel, f.target.User, f.target.Project)
					var syncRes delivery.Result
					if a.collab.bg != nil || a.client != nil {
						if revoke {
							syncRes = a.deliverySendCommand(sid, updated.GrantVersion, "revoke", map[string]string{
								"remoteOperationId": updated.PendingOperationID,
								"reason":            "member_revoked_local",
							})
						} else {
							syncRes = a.deliverySendCommand(sid, updated.GrantVersion, "pause", map[string]string{
								"reason": "member_paused_settings",
							})
						}
					}
					d.confirmOp = ""
					if revoke {
						if syncRes.Status == delivery.StatusPendingVerify {
							d.notice = "本机已停用，后端/worker 撤权同步待核实；正在尝试同步远端撤权…"
						} else {
							d.notice = "本机已停用 · 正在尝试同步远端撤权…"
						}
						a.avatarRunRemote(f, "revoke_sync")
					} else if syncRes.Status == delivery.StatusPendingVerify || syncRes.Status == delivery.StatusRejected {
						d.notice = "已在本机落盘暂停，但后端/worker 同步待核实（保留所有进度与工作树）。"
					} else {
						d.notice = "已在本机暂停分身，保留所有进度与工作树。"
					}
					return
				}
			}
			if f.busy {
				text("正在核对单项目非管理分身凭据与服务端策略…")
				return
			}

			if d.confirmOp != "" {
				avatarConfirmation(c, cp, f, a.collab.panel)
				var save, cancel bool
				ui.Row(c).Gap(8).Wrap().Children(func() {
					save = sButton(c.Key("avatar-confirm-ok"), p, btnPrimary, "确认保存授权", false).Clicked()
					cancel = sButton(c.Key("avatar-confirm-cancel"), p, btnOutline, "取消", false).Clicked()
				})
				if save {
					op := d.confirmOp
					d.confirmOp = ""
					a.avatarRunRemote(f, op)
					return
				}
				if cancel {
					d.confirmOp = ""
					d.notice = "已取消，未发送请求或调用模型。"
					return
				}
				return
			}

			ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
				if f.target.Task != "" && button("avatar-read-policy", "读取派发策略") {
					a.avatarRunRemote(f, "read_policy")
				}
				if f.target.Task != "" && button("avatar-run-step", "请求后台重核") {
					a.avatarRunRemote(f, "run_step")
				}
				if g.PendingSyncOp == "revoke" && button("avatar-sync-revoke", "核实远端撤权") {
					a.avatarRunRemote(f, "revoke_sync")
				}
			})
			if f.busy {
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
			ui.Row(c).FillWidth().Gap(16).Wrap().AlignItems(ui.Start).Children(func() {
				ui.Column(c.Key("avatar-setup")).Basis(390).MinWidth(0).Grow(1).Gap(14).Children(func() {
					cpCard(c, cp, "avatar-workspace", 18, func() {
						avatarHeading(c, cp, "执行设置")
						ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(8).Children(func() {
							textPath := g.WorkspaceRootPath
							if textPath == "" {
								textPath = "未选择工作区"
							}
							ui.Text(c, textPath).FontSize(13).TextColor(cp.muted).Wrap().MinWidth(0).Grow(1)
							if f.tree.Root != "" && a.tpTrusted(f.tree.Root) {
								cpTagPill(c, cp, "done", "已信任")
							} else {
								cpTagPill(c, cp, "warn", "未信任")
							}
						})
						text("分身标识")
						ui.Row(c).FillWidth().Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
							artGInput(c.Key("avatar-agent-id"), p, &g.AgentID, "输入分身标识", 34).Label("分身标识").Basis(150).Grow(1)
							if swarmEnabled() && button("avatar-bind-bot", "选择项目 Bot 或负责人") {
								a.avatarRunRemote(f, "bot")
							}
						})
						if g.Executor != nil {
							muted("执行 Bot @" + g.Executor.Bot.Slug + " · " + g.Executor.Bot.Brief)
							if button("avatar-unbind-bot", "改用独立分身（重新授权后生效）") {
								g.Executor = nil
							}
						}
						text("允许的派发人")
						agTextArea(c.Key("avatar-dispatchers"), p, &d.dispatchText, 56).Label("允许的派发人").Placeholder("每行一个 UUID，留空使用项目授权的派发人").FillWidth()
						text("可写路径")
						agTextArea(c.Key("avatar-writable"), p, &d.writableText, 56).Label("可写路径").Placeholder("每行一个相对路径，不允许 .. 或 .git").FillWidth()
						text("测试命令")
						artGInput(c.Key("avatar-test-cmd"), p, &g.TestCommand, "例如 npm test", 34).Label("测试命令").FillWidth()
					})
					cpCard(c, cp, "avatar-model", 18, func() {
						ui.Row(c).FillWidth().Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
							avatarHeading(c, cp, "模型与数据接收方")
							ui.Box(c).Grow(1)
							if button("avatar-load-providers", "加载模型服务") {
								a.avatarRunRemote(f, "providers")
							}
						})
						if len(d.providers) > 0 {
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
									if strings.TrimSpace(prov.BaseURL) != "" {
										g.ModelBaseURL = strings.TrimSpace(prov.BaseURL)
									} else {
										g.ModelBaseURL = "https://" + host
									}
									if len(prov.Models) > 0 {
										g.ModelKey = prov.ID + ":" + prov.Models[0]
									}
								}
							}
						}

						modelTarget := "尚未选择模型服务。授权前不会调用模型。"
						if g.ProviderEndpointHost != "" {
							modelTarget = fmt.Sprintf("模型服务：%s (%s) → %s", g.ProviderName, g.ProviderType, g.ProviderEndpointHost)
						}
						muted(modelTarget)
						muted("CollabPanel：" + a.collab.panel + "（同步授权标识、版本、范围和设备标识，不含密钥）")
						if f.target.URL != "" {
							muted("Gitea：" + f.target.URL + "（仅在预授权 Git/PR 时由本机成员凭据推送开发分支）")
						}

					})
				})
				ui.Column(c.Key("avatar-permissions")).Basis(390).MinWidth(0).Grow(1).Gap(14).Children(func() {
					cpCard(c, cp, "avatar-scope", 18, func() {
						avatarHeading(c, cp, "模型可见资料")
						muted("除勾选的任务资料外，模型还会收到可写文件的内容。")
						avatarChecks(c, p, "ref-", avatarRefKeys, avatarRefLabels, g.ReadableRefs)
						cpDivider(c, cp)
						avatarHeading(c, cp, "允许自动执行的操作")
						muted("未勾选的操作需要你逐项确认。")
						avatarChecks(c, p, "act-", deliveryKnownActions, avatarActionLabels, g.PreauthorizedActions)
					})
					cpCard(c, cp, "avatar-limits", 18, func() {
						avatarHeading(c, cp, "预算与有效期")
						muted(avatarBudget(g))
						// P1-2: Verifiable model pricing & per-request output/cost caps; default 0 stays paused on cost unknown.
						artGInput(c.Key("avatar-input-price"), p, &d.inputPriceText, "输入单价（微美元/1K Token，0 表示未核验）", 32).Label("输入单价").FillWidth()
						artGInput(c.Key("avatar-output-price"), p, &d.outputPriceText, "输出单价（微美元/1K Token，0 表示未核验）", 32).Label("输出单价").FillWidth()
						artGInput(c.Key("avatar-max-output-tok"), p, &d.maxOutputTokText, "单次最大输出 Token（默认 4096）", 32).Label("输出上限").FillWidth()
						artGInput(c.Key("avatar-per-req-cost"), p, &d.perReqMaxCostText, "单次成本上限（微美元，可选）", 32).Label("单次上限").FillWidth()
						avatarLimit(c, cp, "rev", "自动修订", g.RevisionLimit, []cpSegItem{{id: "0", label: "不修订"}, {id: "1", label: "1 轮"}, {id: "2", label: "2 轮"}}, func(n int) { g.RevisionLimit = n })
						avatarLimit(c, cp, "days", "授权期限", g.LifetimeDays, []cpSegItem{{id: "7", label: "7 天"}, {id: "30", label: "30 天"}, {id: "90", label: "90 天"}}, func(n int) {
							g.LifetimeDays = n
							g.ExpiresAt = time.Now().UTC().Add(time.Duration(n) * 24 * time.Hour).Format(time.RFC3339)
						})
						muted("个人记忆与项目经验回流默认关闭。")
					})
				})
			})

			if len(d.verdict.BlockedReasons) > 0 {
				muted("当前阻塞原因：" + strings.Join(d.verdict.BlockedReasons, "、"))
			}
			a.avatarDeliveryControlsView(c, p, cp, f)
			var preview, manual bool
			ui.Row(c).FillWidth().Wrap().Gap(10).Justify(ui.End).AlignItems(ui.Center).Children(func() {
				if f.target.Task != "" {
					manual = sButton(c.Key("avatar-manual-fallback"), p, btnGhost, "改为逐项确认", f.busy).Clicked()
				}
				preview = sButton(c.Key("avatar-preview-bind"), p, btnPrimary, "预览授权", f.busy).Clicked()
			})
			if preview {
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
				// P1-2: Parse verifiable pricing & output caps (negative/invalid values rejected; 0 stays unknown-cost paused).
				parseNonNeg := func(raw string, label string) (int64, error) {
					s := strings.TrimSpace(raw)
					if s == "" {
						return 0, nil
					}
					v, perr := strconv.ParseInt(s, 10, 64)
					if perr != nil || v < 0 {
						return 0, fmt.Errorf("%s必须为非负整数", label)
					}
					return v, nil
				}
				inPrice, perr := parseNonNeg(d.inputPriceText, "输入单价")
				if perr != nil {
					d.notice = perr.Error()
					return
				}
				outPrice, perr := parseNonNeg(d.outputPriceText, "输出单价")
				if perr != nil {
					d.notice = perr.Error()
					return
				}
				maxOut, perr := parseNonNeg(d.maxOutputTokText, "输出上限")
				if perr != nil {
					d.notice = perr.Error()
					return
				}
				perReqCap, perr := parseNonNeg(d.perReqMaxCostText, "单次成本上限")
				if perr != nil {
					d.notice = perr.Error()
					return
				}
				g.InputPriceMicrosPer1K = inPrice
				g.OutputPriceMicrosPer1K = outPrice
				g.MaxOutputTokens = int(maxOut)
				g.PerRequestMaxCostMicros = perReqCap
				// Round-2 #1: Only Autonomous mode may set Automatic=true; Observe and Assisted NEVER arm legacy auto-poll.
				g.Automatic = delivery.NormalizePilotMode(g.PilotMode) == delivery.PilotAutonomous
				d.confirmOp = "bind"
				return
			}
			if manual {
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

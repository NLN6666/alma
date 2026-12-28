package app

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) collabNativePane(c *ui.Context, base *theme.Palette) {
	s := &a.collab
	n := &s.native
	if s.shown && !n.wasShown {
		n.wasShown = true
		a.wakeAvatar()
		if n.session != nil {
			a.collabNativeRefreshSession(true)
			a.collabNativeScheduleRenew()
		}
	}
	cp := a.collabTheme(base)
	p := cp.pal
	if s.dark != cp.dark {
		s.dark = cp.dark
	}
	button := func(key, label string, variant btnVariant, disabled bool) bool {
		b := mgBtn(c.Key(key), p, btnOpt{V: variant, Label: label, Sm: true, Disabled: disabled})
		if variant == btnGhost {
			b.Justify(ui.Start)
		}
		return b.Clicked()
	}

	ui.Column(c.Key("collab-native-root")).Grow(1).FillWidth().FillHeight().MinWidth(0).MinHeight(0).Background(cp.shell).Clip().Children(func() {
		// Slim Alma host titlebar strip with guaranteed right clearance for Windows caption buttons.
		rightPad := float32(148)
		if gwmBareCorner() && a.gwmRetroName(cp.dark) == "" {
			rightPad = 16
		}
		ui.Row(c.Key("collab-host-bar")).Shrink(0).FillWidth().Height(40).Padding(0, rightPad, 0, 12).
			AlignItems(ui.Center).Background(cp.rail).Clip().Children(func() {
			ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(6).Clip().Children(func() {
				if mgBtn(c.Key("collab-back"), p, btnOpt{V: btnGhost, Label: "返回对话", Icon: cpIcArrowLeft, Sm: true}).Clicked() {
					s.hide()
					return
				}
				ui.Box(c).Width(1).Height(16).Background(cp.line).Shrink(0)
				if n.session != nil && !n.session.Session.MustChangePassword {
					if mgBtn(c.Key("collab-nav-back"), p, btnOpt{V: btnGhost, Label: "后退", Icon: icChevL, IconOnly: true, Sm: true, Disabled: n.ws.navIdx <= 0}).Clicked() {
						a.collabNavBack()
					}
					if mgBtn(c.Key("collab-nav-fwd"), p, btnOpt{V: btnGhost, Label: "前进", Icon: icChevR, IconOnly: true, Sm: true, Disabled: n.ws.navIdx+1 >= len(n.ws.history)}).Clicked() {
						a.collabNavForward()
					}
					if mgBtn(c.Key("collab-nav-refresh"), p, btnOpt{V: btnGhost, Label: "刷新", Icon: icRefresh, IconOnly: true, Sm: true, Disabled: n.busy}).Clicked() {
						a.collabNavRefresh()
					}
				}
				if s.panel != "" {
					ui.Row(c).Shrink(1).MinWidth(0).Padding(2, 7).AlignItems(ui.Center).
						Radius(6).Background(cp.surfaceWell).Border(1, cp.line).Clip().Children(func() {
						ui.Text(c, cpURLHost(s.panel)).FontSize(11.5).TextColor(cp.muted).MaxLines(1).Ellipsis("…")
					})
				}
				ui.Box(c).Grow(1).MinWidth(12).Height(32).DragWindow()
				if n.session != nil && !n.session.Session.MustChangePassword {
					if mgBtn(c.Key("collab-refresh-proj"), p, btnOpt{V: btnGhost, Label: "刷新项目", Icon: cpIcFolderOpen, IconOnly: true, Sm: true, Disabled: n.busy}).Clicked() {
						a.collabNativeFetchProjects()
					}
					if mgBtn(c.Key("collab-check-sess"), p, btnOpt{V: btnGhost, Label: "核验会话", Icon: cpIcShield, IconOnly: true, Sm: true, Disabled: n.busy}).Clicked() {
						a.collabNativeRefreshSession(false)
					}
				}
				if n.connected && button("collab-switch-inst", "切换实例", btnGhost, false) {
					a.collabNativeSwitchInstance()
				}
				if (n.connected || n.session != nil) && button("collab-close", "关闭集成", btnOutline, false) {
					s.confirmClose = true
				}
			})
		})
		cpDivider(c, cp)

		// Inline host confirmation / alert banners (suppressing idle "已登录协作账号。")
		showStatus := n.status != "" && (n.busy || n.status != "已登录协作账号。")
		if s.confirmClose || showStatus || n.errText != "" || s.status != "" {
			ui.Column(c.Key("collab-host-banners")).Shrink(0).Padding(10, 16, 0, 16).Gap(8).FillWidth().Children(func() {
				if s.confirmClose {
					cpBanner(c, cp, "collab-close-banner", "warn", "确认关闭协作集成？", "关闭将注销本机原生协作会话并清除当前视图。", func() {
						if button("collab-close-cancel", "取消", btnGhost, false) {
							s.confirmClose = false
						}
						if button("collab-close-ok", "确认关闭", btnDestructive, false) {
							s.confirmClose = false
							s.close()
						}
					})
				}
				if n.errText != "" {
					cpBanner(c, cp, "collab-err-banner", "danger", "", n.errText, nil)
				}
				notice := func(key string, message *string) {
					cpBanner(c, cp, key, "info", "", *message, func() {
						if button(key+"-dismiss", "关闭提示", btnGhost, false) {
							*message = ""
						}
					})
				}
				if showStatus {
					notice("collab-status-banner", &n.status)
				}
				if s.status != "" {
					notice("collab-link-status", &s.status)
				}
			})
		}

		if f := s.links.flow; f != nil {
			if f.code != nil {
				a.codeView(c, p, f)
			} else {
				a.linkView(c, p, f)
			}
			return
		}

		if n.connected && n.session != nil && !n.session.Session.MustChangePassword {
			a.collabWorkbenchPane(c, p, button)
			return
		}

		ww, wh := c.Size()
		ui.Scroll(c.Key("collab-native-scroll")).Grow(1).FillWidth().MinHeight(0).Children(func() {
			layout := ui.Row(c).FillWidth().AlignItems(ui.Start)
			if ww <= 960 {
				layout.Wrap()
			}
			layout.Children(func() {
				left := ww * .56
				right := ww - left
				h := max(float32(0), wh-41)
				pad := min(float32(72), max(float32(36), ww*.05))
				if ww <= 960 {
					left = ww
					right = ww
					h = 0
					pad = 24
				}
				top, bottom, brandTop := float32(44), float32(44), float32(36)
				if ww <= 960 {
					top, bottom, brandTop = 72, 28, 24
				}
				visual := ui.Column(c.Key("login-visual")).Width(left).MinHeight(h).Padding(top, pad, bottom, pad).Justify(ui.Center).Clip()
				visual.Draw(func(p *ui.Painter, r ui.Rect) {
					glow := ui.Hex("#dbeafe")
					if cp.dark {
						glow = ui.Hex("#1e1f38")
					}
					stops := [2]ui.GradientStop{{Color: glow.Alpha(.65), At: 0}, {Color: glow.Alpha(0), At: 1}}
					p.FillRadialGradient(r, ui.RadialGradient{Center: ui.Point{X: .32, Y: .14}, Radius: r.W * .62, Stops: stops[:]}, 0)
					p.FillRadialGradient(r, ui.RadialGradient{Center: ui.Point{X: .95, Y: .82}, Radius: r.W * .5, Stops: stops[:]}, 0)
					for x := r.X + 1; x < r.X+r.W; x += 24 {
						for y := r.Y + 1; y < r.Y+r.H; y += 24 {
							p.FillCircle(x, y, 1, cp.canvasDots)
						}
					}
				})
				visual.Children(func() {
					ui.Row(c).Absolute().Top(brandTop).Left(pad).Gap(12).AlignItems(ui.Center).Children(func() {
						ui.Row(c).Size(34, 34).Radius(9).Background(cp.brandSoft).Border(1, cp.brandBorder).Justify(ui.Center).AlignItems(ui.Center).Children(func() { ui.Icon(c, cpIcNetwork).Size(18, 18).TextColor(cp.brand) })
						ui.Text(c, "协同面板").FontSize(16).FontWeight(650).TextColor(cp.ink)
					})
					a.collabAuthShowcase(c, cp)
				})
				ui.Column(c.Key("login-form-wrap")).Width(right).MinHeight(h).Padding(40, 24).Justify(ui.Center).AlignItems(ui.Center).Background(cp.surface).Children(func() {
					ui.Column(c).FillWidth().MaxWidth(384).Gap(24).Children(func() {
						if !n.connected {
							a.collabNativeConnectView(c, cp, button)
						} else if n.session == nil {
							a.collabNativeLoginView(c, cp, button, false)
						} else if n.session.Session.MustChangePassword {
							a.collabNativePasswordChangeView(c, cp, button)
						}
					})
				})
			})
		})
	})
}

func (a *App) collabAuthShowcase(c *ui.Context, cp cpTheme) {
	ww, _ := c.Size()
	compact := ww <= 960
	ui.Column(c.Key("collab-auth-showcase")).FillWidth().MaxWidth(560).Gap(28).Children(func() {
		ui.Column(c).Gap(8).Children(func() {
			ui.Text(c, "让课程工程协作井然有序。").FontSize(36).FontWeight(700).TextColor(cp.ink).Wrap()
			ui.Text(c, "在同一工作空间编排任务依赖、关联 Gitea 交付并推进教师评审。").MaxWidth(350).FontSize(14).TextColor(cp.muted).Wrap()
		})
		// Mini workflow preview card
		ui.Column(c).Padding(18, 20).Gap(14).Radius(16).Background(cp.surface).Border(1, cp.line).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Children(func() {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Grow(1).Children(func() {
					ui.Icon(c, cpIcNetwork).Size(14, 14).TextColor(cp.brand)
					ui.Text(c, "项目流程画布").FontSize(12.5).FontWeight(620).TextColor(cp.ink)
				})
				ui.Text(c, "依赖门控 · 实时同步").FontSize(11.5).TextColor(cp.muted)
			})
			cpDivider(c, cp)
			var flow ui.Element
			if compact {
				flow = ui.Column(c)
			} else {
				flow = ui.Row(c).AlignItems(ui.Center)
			}
			flow.FillWidth().Gap(8).Children(func() {
				previewNode := func(tone, pill, title, sub string, active bool) {
					bc := cp.line
					bg := cp.surfaceSubtle
					if active {
						bc = cp.brandBorder
						bg = cp.surfaceRaised
					}
					card := ui.Column(c).MinWidth(0).Padding(11, 12).Gap(6).Radius(10).Background(bg).Border(1, bc).AlignItems(ui.Start)
					if compact {
						card.FillWidth()
					} else {
						card.Grow(1)
					}
					card.Children(func() {
						cpStatusPill(c, cp, tone, pill)
						ui.Text(c, title).FontSize(12.5).FontWeight(600).TextColor(cp.ink).MaxLines(1)
						ui.Text(c, sub).FontSize(11).TextColor(cp.muted).MaxLines(1)
					})
				}
				previewNode("done", "有效完成", "需求与架构确认", "前置条件已满足", false)
				if !compact {
					ui.Icon(c, cpIcNext).Size(14, 14).TextColor(cp.lineStrong)
				}
				previewNode("inprogress", "进行中", "核心功能交付", "PR 与附件已关联", true)
				if !compact {
					ui.Icon(c, cpIcNext).Size(14, 14).TextColor(cp.lineStrong)
				}
				previewNode("inreview", "待审核", "教师评审解锁", "通过后推进下游", false)
			})
		})

	})
}

func (a *App) collabNativeConnectView(c *ui.Context, cp cpTheme, button func(string, string, btnVariant, bool) bool) {
	n := &a.collab.native
	p := cp.pal
	ui.Column(c.Key("collab-connect-card")).FillWidth().Padding(26).Gap(14).
		Radius(16).Background(cp.surface).Border(1, cp.line).Children(func() {
		ui.Row(c).Size(38, 38).Radius(10).Background(cp.brandSoft).Border(1, cp.brandBorder).
			Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, cpIcNetwork).Size(19, 19).TextColor(cp.brand)
		})
		ui.Column(c).Gap(4).Children(func() {
			ui.Text(c, "连接协作实例").FontSize(24).FontWeight(680).TextColor(cp.ink)
			ui.Text(c, "输入学校或课程提供的 CollabPanel HTTPS 地址。").FontSize(12.5).TextColor(cp.muted).Wrap()
		})
		ui.Column(c).Gap(6).Children(func() {
			ui.Text(c, "CollabPanel HTTPS 地址").FontSize(12.5).FontWeight(550).TextColor(cp.ink)
			artGInput(c.Key("collab-panel"), p, &n.panelInput, "https://panel.example/", 36).FillWidth()
		})
		ui.Column(c).Gap(6).Children(func() {
			ui.Text(c, "Gitea HTTPS 地址（可选，用于代码托管独立核验）").FontSize(12.5).FontWeight(550).TextColor(cp.ink)
			artGInput(c.Key("collab-gitea"), p, &n.giteaInput, "https://gitea.example/", 36).FillWidth()
		})
		if mgBtn(c.Key("collab-connect-btn"), p, btnOpt{V: btnPrimary, Label: "连接实例", Icon: cpIcArrowRight, Disabled: n.busy}).FillWidth().Clicked() {
			a.collabNativeConnect()
		}
	})
}

func (a *App) collabNativeLoginView(c *ui.Context, cp cpTheme, button func(string, string, btnVariant, bool) bool, switching bool) {
	s := &a.collab
	n := &s.native
	p := cp.pal
	title := "登录工作空间"
	sub := "使用学校或课程为你分配的账户进入工作台。"
	if switching {
		title = "切换协作账号"
		sub = "新账号登录成功前将保留当前会话。"
	}
	ui.Column(c.Key("collab-login-card")).FillWidth().Gap(18).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Row(c).Size(38, 38).Radius(10).Background(cp.brandSoft).Border(1, cp.brandBorder).
				Justify(ui.Center).AlignItems(ui.Center).Shrink(0).Children(func() {
				ui.Icon(c, cpIcLock).Size(18, 18).TextColor(cp.brand)
			})

		})
		ui.Column(c).Gap(4).Children(func() {
			ui.Text(c, title).FontSize(24).FontWeight(680).TextColor(cp.ink)
			ui.Text(c, sub).FontSize(12.5).TextColor(cp.muted).Wrap()
		})
		ui.Column(c).Gap(6).Children(func() {
			ui.Text(c, "账户").FontSize(12.5).FontWeight(550).TextColor(cp.ink)
			artGInput(c.Key("collab-user"), p, &n.userName, "请输入学号或教工账号", 42).FillWidth()
		})
		ui.Column(c).Gap(6).Children(func() {
			ui.Text(c, "密码").FontSize(12.5).FontWeight(550).TextColor(cp.ink)
			ui.Row(c).FillWidth().Gap(4).AlignItems(ui.Center).Children(func() {
				pass := g5Input(c.Key("collab-pass"), p, &n.password, "请输入登录密码")
				if !n.revealPassword {
					pass.Password()
				}
				pass.Height(42).Grow(1)
				icon, label := cpIcEye, "显示密码"
				if n.revealPassword {
					icon, label = cpIcEyeOff, "隐藏密码"
				}
				if mgBtn(c.Key("login-reveal"), p, btnOpt{V: btnGhost, IconOnly: true, Icon: icon, Label: label, Disabled: n.busy}).Size(32, 32).Clicked() {
					n.revealPassword = !n.revealPassword
				}
			})
		})
		ui.Column(c).Gap(8).FillWidth().Children(func() {
			if mgBtn(c.Key("collab-login-btn"), p, btnOpt{V: btnPrimary, Label: "登录", AriaLabel: "密码登录", Icon: cpIcArrowRight, Disabled: n.busy || n.oauth != nil}).FillWidth().Height(40).Clicked() {
				a.collabNativeLoginPassword()
			}
			if n.providers.Gitea && n.oauth == nil {
				if mgBtn(c.Key("collab-oauth-btn"), p, btnOpt{V: btnOutline, Label: "使用 Gitea OAuth 登录（系统浏览器）", Disabled: n.busy}).FillWidth().Clicked() {
					a.collabNativeStartOAuth("login")
				}
			}
			if n.oauth != nil && n.oauthKind == "login" {
				if mgBtn(c.Key("collab-oauth-cancel"), p, btnOpt{V: btnOutline, Label: "取消授权"}).FillWidth().Clicked() {
					a.collabNativeCancelOAuth()
				}
			}
			if switching && button("collab-switch-cancel", "取消切换", btnGhost, false) {
				n.cancelSwitch()
			}
		})
		ui.Text(c, "账户由课程教师或管理员统一开通，如需协助请联系课程负责人。").FontSize(11.5).TextColor(cp.muted).Wrap()
	})
}

func (n *nativeCollabState) cancelSwitch() {
	if n.oauthKind == "login" {
		n.stopOAuth()
	}
	n.password = ""
	n.switching = false
}

func (a *App) collabNativePasswordChangeView(c *ui.Context, cp cpTheme, button func(string, string, btnVariant, bool) bool) {
	n := &a.collab.native
	p := cp.pal
	ui.Column(c.Key("collab-pw-card")).FillWidth().Gap(18).Children(func() {
		ui.Row(c).Size(38, 38).Radius(10).Background(cp.inReview.bg).Border(1, cp.inReview.border).
			Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, cpIcKeyRound).Size(18, 18).TextColor(cp.inReview.dot)
		})
		ui.Column(c).Gap(4).Children(func() {
			ui.Text(c, "修改初始密码").FontSize(24).FontWeight(680).TextColor(cp.ink)
			ui.Text(c, "设置不少于 12 个字符的新密码，修改完成后需重新登录。").FontSize(12.5).TextColor(cp.muted).Wrap()
		})
		ui.Column(c).Gap(6).Children(func() {
			ui.Text(c, "当前密码").FontSize(12.5).FontWeight(550).TextColor(cp.ink)
			g5Input(c.Key("collab-pw-cur"), p, &n.curPassword, "请输入当前使用的密码").Password().Height(42).FillWidth()
		})
		ui.Column(c).Gap(6).Children(func() {
			ui.Text(c, "新密码").FontSize(12.5).FontWeight(550).TextColor(cp.ink)
			g5Input(c.Key("collab-pw-new"), p, &n.newPassword, "至少 12 个字符").Password().Height(42).FillWidth()
		})
		ui.Column(c).Gap(6).Children(func() {
			ui.Text(c, "确认新密码").FontSize(12.5).FontWeight(550).TextColor(cp.ink)
			g5Input(c.Key("collab-pw-confirm"), p, &n.confirmPass, "再次输入新密码").Password().Height(42).FillWidth()
		})
		ui.Column(c).Gap(8).FillWidth().Children(func() {
			if mgBtn(c.Key("collab-pw-submit"), p, btnOpt{V: btnPrimary, Label: "更新密码并重新登录", Disabled: n.busy}).FillWidth().Clicked() {
				a.collabNativeChangePassword()
			}
			if mgBtn(c.Key("collab-pw-logout"), p, btnOpt{V: btnOutline, Label: "退出登录"}).FillWidth().Clicked() {
				a.collabNativeLogout()
			}
		})
	})
}

func (a *App) collabAppearanceCard(c *ui.Context, cp cpTheme) {
	ws := &a.collab.native.ws
	scheme := ws.colorScheme
	if scheme == "" {
		scheme = "system"
	}
	density := "comfortable"
	if ws.compactDensity {
		density = "compact"
	}
	cpCard(c, cp, "collab-appearance-card", cp.cardPad(), func() {
		ui.Text(c, "界面外观").FontSize(15.5).FontWeight(640).TextColor(cp.ink)
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(16).Wrap().Children(func() {
			ui.Column(c).Grow(1).MinWidth(220).Gap(2).Children(func() {
				ui.Text(c, "色彩模式").FontSize(13.5).FontWeight(600).TextColor(cp.ink)
				ui.Text(c, "默认跟随操作系统深浅色切换；手动指定后在本窗口保持生效。").FontSize(12.5).TextColor(cp.muted).Wrap()
			})
			cpSegTabs(c, cp, "cp-scheme", []cpSegItem{
				{id: "system", label: "跟随系统", icon: cpIcMonitor},
				{id: "light", label: "浅色", icon: cpIcSun},
				{id: "dark", label: "深色", icon: cpIcMoon},
			}, scheme, func(next string) {
				if next == "system" {
					ws.colorScheme = ""
				} else {
					ws.colorScheme = next
				}
			})
		})
		cpDivider(c, cp)
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(16).Wrap().Children(func() {
			ui.Column(c).Grow(1).MinWidth(220).Gap(2).Children(func() {
				ui.Text(c, "列表与表格密度").FontSize(13.5).FontWeight(600).TextColor(cp.ink)
				ui.Text(c, "巡检大批次项目、审核队列或审计日志时可切换为紧凑行距。").FontSize(12.5).TextColor(cp.muted).Wrap()
			})
			cpSegTabs(c, cp, "cp-density", []cpSegItem{
				{id: "comfortable", label: "舒适"},
				{id: "compact", label: "紧凑"},
			}, density, func(next string) {
				ws.compactDensity = next == "compact"
			})
		})
	})
}

func (a *App) collabNativeAccountCard(c *ui.Context, cp cpTheme, button func(string, string, btnVariant, bool) bool) {
	n := &a.collab.native
	p := cp.pal
	st := n.session
	if st == nil {
		return
	}
	caps := st.Session.Capabilities
	var badges []string
	if caps.CanCreateProject {
		badges = append(badges, "创建项目")
	}
	if caps.CanManageAccounts {
		badges = append(badges, "账号管理")
	}
	if caps.CanManagePlatformRoles {
		badges = append(badges, "平台角色")
	}
	if caps.CanManageWorkflowTemplates {
		badges = append(badges, "模板管理")
	}
	if caps.CanPublishAnnouncements {
		badges = append(badges, "公告发布")
	}
	if caps.Audit.CanView {
		badges = append(badges, "审计查看")
	}
	label := st.UserName
	if label == "" {
		label = "协作用户"
	}

	cpCard(c, cp, "collab-account-card", cp.cardPad(), func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(14).Wrap().Children(func() {
			ui.Row(c).Size(44, 44).Radius(999).Background(cp.brandSoft).Border(1, cp.brandBorder).
				Justify(ui.Center).AlignItems(ui.Center).Shrink(0).Children(func() {
				ui.Text(c, cpInitial(label)).FontSize(18).FontWeight(700).TextColor(cp.brand)
			})
			ui.Column(c).Grow(1).MinWidth(200).Gap(3).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
					ui.Text(c, label).FontSize(16).FontWeight(650).TextColor(cp.ink)
					cpMonoChip(c, cp, st.Base)
				})
				ui.Text(c, fmt.Sprintf("ID: %s", st.Session.UserID)).FontSize(12).TextColor(cp.muted)
				if !st.VerifiedAt.IsZero() {
					ui.Text(c, "最近核验："+st.VerifiedAt.Format("15:04:05")).FontSize(12).TextColor(cp.muted)
				}
			})
			ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(func() {
				if !n.switching && button("collab-switch-acct", "切换账号", btnOutline, n.busy) {
					n.switching = true
					n.errText = ""
				}
				if button("collab-logout", "退出登录", btnOutline, false) {
					a.collabNativeLogout()
				}
			})
		})
		cpDivider(c, cp)
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
			ui.Text(c, "平台权限").FontSize(12).FontWeight(600).TextColor(cp.muted).Padding(0, 4, 0, 0)
			if len(badges) == 0 {
				cpTagPill(c, cp, "locked", "普通成员")
			} else {
				for _, b := range badges {
					cpTagPill(c, cp, "brand", b)
				}
			}
		})
		if st.Providers.Gitea {
			cpDivider(c, cp)
			ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
				ui.Text(c, "Gitea 登录绑定").FontSize(13).FontWeight(600).TextColor(cp.ink)
				if st.Gitea.Linked && st.Gitea.UserName != nil {
					cpStatusPill(c, cp, "done", "已绑定 @"+*st.Gitea.UserName)
					ui.Box(c).Grow(1)
					if button("collab-gitea-unlink", "解除 Gitea 绑定", btnOutline, n.busy) {
						a.collabNativeUnlinkGitea()
					}
				} else {
					cpStatusPill(c, cp, "locked", "未绑定")
					ui.Box(c).Grow(1)
					if n.oauth == nil {
						g5Input(c.Key("collab-link-pw"), p, &n.linkPassword, "输入当前密码以绑定").Password().Height(30).Width(190)
						if button("collab-gitea-link", "通过系统浏览器绑定 Gitea", btnOutline, n.busy) {
							a.collabNativeStartOAuth("link")
						}
					} else if n.oauthKind == "link" {
						if button("collab-gitea-link-cancel", "取消绑定授权", btnOutline, false) {
							a.collabNativeCancelOAuth()
						}
					}
				}
			})
		}
	})
}

func (a *App) collabNativeCodeIdentityCard(c *ui.Context, cp cpTheme, button func(string, string, btnVariant, bool) bool) {
	s := &a.collab
	n := &s.native
	cpCard(c, cp, "collab-code-id-card", cp.cardPad(), func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Icon(c, cpIcGitBranch).Size(16, 16).TextColor(cp.brand)
			ui.Text(c, "代码托管账号（独立核验）").FontSize(15).FontWeight(640).TextColor(cp.ink).Grow(1)
			if s.gitea != "" && button("collab-recheck-gt", "重新核对代码托管账号", btnOutline, false) {
				a.collabNativeCheckGiteaCLI()
			}
		})
		if s.gitea == "" {
			ui.Text(c, "未配置 Gitea 实例。如需直读代码和评审，请在连接时填写 Gitea HTTPS 地址。").FontSize(13).TextColor(cp.muted).Wrap()
		} else {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
				ui.Text(c, "Gitea 实例").FontSize(12.5).TextColor(cp.muted)
				cpMonoChip(c, cp, s.gitea)
			})
			switch {
			case !n.giteaCLICheck:
				ui.Text(c, "正在核验本机 gt CLI 账号…").FontSize(13).TextColor(cp.muted)
			case n.giteaCLI.Error != "":
				cpBanner(c, cp, "gt-id-err", "danger", "", n.giteaCLIErr, nil)
			default:
				ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
					ui.Text(c, fmt.Sprintf("本机 gt 账号：%s（ID: %s）", n.giteaCLI.User, n.giteaCLI.Account)).FontSize(13).FontWeight(550).TextColor(cp.ink)
					if n.session != nil && n.session.Gitea.Linked && n.session.Gitea.UserName != nil {
						if strings.EqualFold(*n.session.Gitea.UserName, n.giteaCLI.User) {
							cpStatusPill(c, cp, "done", "与协作侧绑定的 Gitea 账号一致。")
						} else {
							cpStatusPill(c, cp, "danger", "与协作侧绑定的 Gitea 账号不同")
						}
					}
				})
			}
		}
		if gh := collabGitHubHostsText(); gh != "" {
			ui.Text(c, "GitHub 只读扩展已启用："+gh+"（独立凭据，不借用 Gitea 登录）。").FontSize(12).TextColor(cp.muted).Wrap()
		}
	})
}

func (a *App) collabNativeProjectsCard(c *ui.Context, p *theme.Palette) {
	cp := a.collabTheme(p)
	n := &a.collab.native
	cpCard(c, cp, "collab-projects-card", cp.cardPad(), func() {
		header := "项目列表"
		if !n.projectsAt.IsZero() {
			header = fmt.Sprintf("项目列表（%d 项 · 同步于 %s）", len(n.projects), n.projectsAt.Format("15:04:05"))
		}
		ui.Text(c, header).FontSize(15).FontWeight(640).TextColor(cp.ink)
		if n.projectsErr != "" {
			cpBanner(c, cp, "proj-list-err", "danger", "", n.projectsErr, nil)
			return
		}
		if n.projectsAt.IsZero() {
			ui.Text(c, "正在读取项目列表…").FontSize(13).TextColor(cp.muted)
			return
		}
		if len(n.projects) == 0 {
			cpEmptyState(c, cp, cpIcFolderKanban, "暂无项目", "当前账号暂无可访问的协作项目。", nil)
			return
		}
		for _, proj := range n.projects {
			stateTone, stateLabel := "done", "进行中"
			if proj.ArchivedAt != nil && *proj.ArchivedAt != "" {
				stateTone, stateLabel = "locked", "已归档"
			}
			ui.Row(c.Key("proj-"+proj.ProjectID)).Padding(10, 12).Gap(10).Radius(10).Background(cp.surfaceSubtle).Border(1, cp.line).AlignItems(ui.Center).Children(func() {
				ui.Text(c, proj.Name).FontSize(13.5).FontWeight(560).TextColor(cp.ink).Grow(1)
				cpTagPill(c, cp, stateTone, stateLabel)
				cpMonoChip(c, cp, cpShortID(proj.ProjectID))
			})
		}
	})
}

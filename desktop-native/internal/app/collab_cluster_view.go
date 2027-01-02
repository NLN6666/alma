package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type clusterChoice struct {
	title, bot, room, roomName string
	botModel                   string
	roles                      map[string]string
}
type clusterForm struct {
	away                       bool
	open, busy                 bool
	name, endpoint, model, key string
	choices                    []clusterChoice
	selected                   int
	models                     []clusterModel
	modelOptions               []selOpt
	modelKey                   string
	providerError              bool
}

var clusterVault hoKeychainSealer

func saveClusterProfile(id string, p swarmPolicy) bool {
	raw, err := json.Marshal(p)
	if err != nil {
		return false
	}
	sealed, err := clusterVault.seal(string(raw))
	if err != nil {
		return false
	}
	cvLocalSet(id, sealed)
	return true
}
func (a *App) restoreClusters(rows []collab.ProjectSummary) {
	s := &a.collab
	session := s.native.session
	if webBuild || !swarmEnabled() || session == nil || session.Session.MustChangePassword {
		return
	}
	if s.clusters == nil {
		s.clusters = map[string]*projectCluster{}
	}
	for _, row := range rows {
		project := row.ProjectID
		if row.ArchivedAt != nil || s.clusters[project] != nil {
			continue
		}
		id := clusterKey(session.Base, session.Session.UserID, project)
		sealed, ok := cvLocalGet(id)
		if !ok {
			continue
		}
		g := &projectCluster{notice: "正在恢复本机设置…"}
		s.clusters[project] = g
		go func() {
			raw, err := clusterVault.unseal(sealed)
			var profile swarmProfile
			decoded := err == nil && json.Unmarshal([]byte(raw), &profile) == nil
			p := profile.swarmPolicy
			valid := decoded && p.Project == project && p.Panel == session.Base && p.User == session.Session.UserID && p.Enabled && p.Mode == "ask" && p.destination() && p.usesBots()
			a.update(func() {
				if s.native.session != session || s.clusters[project] != g {
					return
				}
				if !valid {
					g.notice = "本机设置不可用，请重新选择 Bot 和模型。"
					return
				}
				if profile.legacyRelay() {
					g.notice = "项目 Relay 已停用，请清除旧设置并重新加入。"
					return
				}
				a.startCluster(g, p, p.RoomProfile == "")
			})
		}()
	}
}
func clusterChoices(bots []api.BotProfile, rooms []api.BotRoom) []clusterChoice {
	var out []clusterChoice
	names := map[string]string{}
	for _, b := range bots {
		if !b.Enabled || b.DailyBudgetUsd != nil || b.Slug == "" {
			continue
		}
		names[b.ID] = b.Slug
		out = append(out, clusterChoice{title: "@" + b.Slug, bot: b.ID, botModel: clusterBotModel(b), roles: map[string]string{b.ID: "作为项目成员，独立分析本次摘录并给出建议。"}})
	}
	for _, room := range rooms {
		if room.Paused || room.BudgetUsd != nil {
			continue
		}
		roles := map[string]string{}
		for _, m := range room.Members {
			if !m.Enabled || names[m.BotID] == "" {
				continue
			}
			switch m.Role {
			case "lead":
				roles[m.BotID] = "作为负责人，梳理任务目标、分工和依赖。"
			case "reviewer":
				roles[m.BotID] = "作为评审，指出风险和验证方法。"
			case "member":
				roles[m.BotID] = "作为项目成员，给出独立的实施建议。"
			}
		}
		if len(roles) > 0 {
			out = append(out, clusterChoice{title: fmt.Sprintf("房间 · %s（%d 个 Bot）", room.Title, len(roles)), room: room.ThreadID, roomName: room.Title, roles: roles})
		}
	}
	return out
}

func fetchClusterChoices(ctx context.Context, c *api.Client) ([]clusterChoice, string, error) {
	list, err := c.ListBotsWithDefault(ctx)
	if err != nil {
		return nil, "", err
	}
	rooms, err := c.ListRooms(ctx)
	if err != nil {
		return nil, "", err
	}
	return clusterChoices(list.Bots, rooms), list.DefaultModel, nil
}

func (a *App) loadClusterChoices(project string, g *projectCluster) {
	c := a.client
	if c == nil || c.Remote || !loopbackLink(c.Base) {
		g.notice = "请先连接本机 Alma 服务。"
		return
	}
	g.form = clusterForm{busy: true, selected: -1, endpoint: "http://127.0.0.1:1234/v1/chat/completions"}
	g.notice = "正在读取本机 Bot、房间和模型服务…"
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		choices, _, err := fetchClusterChoices(ctx, c)
		var models []clusterModel
		var providerErr error
		if len(choices) != 0 {
			var providers []api.ProvConfig
			providers, providerErr = c.ProvList(ctx)
			models = clusterModels(providers)
		}
		a.update(func() {
			if a.collab.clusters[project] != g || a.client != c {
				return
			}
			g.form.busy = false
			if err != nil {
				g.notice = "无法读取本机 Bot 或房间。"
				return
			}
			if len(choices) == 0 {
				g.notice = "请先启用本机 Bot。暂停或设有美元限额的 Bot 和房间不能加入。"
				return
			}
			g.notice = ""
			g.form.open = true
			g.form.choices = choices
			g.form.providerError = providerErr != nil
			g.form.setModels(models)
		})
	}()
}
func (a *App) leaveCluster(project string, g *projectCluster) {
	s := &a.collab
	client := s.native.session.Client
	q := clusterRemoval(g.view)
	cvLocalDel(clusterKey(s.native.session.Base, s.native.session.Session.UserID, project))
	if f := s.links.flow; f != nil && f.swarm != nil && f.swarm.cluster != nil && f.swarm.cluster == g.policy {
		f.swarm.disconnect(errSwarm)
	}
	g.stop()
	delete(s.clusters, project)
	a.sbTouch()
	if q.DeviceID == "" {
		return
	}
	ctx := a.collabNativeCtx()
	go func() {
		if err := retireCluster(ctx, client, project, q); err != nil {
			a.update(func() {
				if s.native.session != nil && s.native.session.Client == client {
					a.pushToast(toastError, "本机已退出", "未确认远端下线，在线记录将在心跳到期后失效。")
				}
			})
		}
	}()
}
func (a *App) clusterView(c *ui.Context, p *theme.Palette, project string) {
	s := &a.collab
	if s.native.session == nil || s.native.ws.preview.client != nil || webBuild || !swarmEnabled() {
		return
	}
	if s.clusters == nil {
		s.clusters = map[string]*projectCluster{}
	}
	g := s.clusters[project]
	if g == nil {
		g = &projectCluster{}
		s.clusters[project] = g
	}
	f := &g.form
	cp := a.collabTheme(p)
	cpCard(c, cp, "cluster-"+project, 18, func() {
		btn := func(k, label string, disabled bool) bool {
			return mgBtn(c.Key(k), p, btnOpt{Label: label, V: btnOutline, Sm: true, Disabled: disabled}).Clicked()
		}
		hint := func(t string) { ui.Text(c, t).FontSize(13).Wrap().FillWidth().TextColor(cp.muted) }
		avatarHeading(c, cp, "Bot 集群")
		a.collabP13IdentityCard(c, p, cp)
		if g.notice != "" {
			hint(g.notice)
		}
		if g.online() {
			if len(g.view.Rooms) > 0 {
				a.collabP14ClusterRoomsCard(c, p, cp, project, g.view.Rooms)
			}
			hint(g.status())
			if g.policy != nil && g.policy.policy.ProviderID != "" {
				policy := g.policy.policy
				hint("项目模型：" + policy.ProviderID + " · " + policy.Model + " → " + policy.Endpoint)
			}
			for _, n := range g.view.Nodes {
				owner := cpShortID(n.User)
				if n.User == g.view.User {
					owner = "我的设备"
				}
				if n.User == g.view.User && n.DeviceID == g.view.DeviceID {
					owner = "本机"
				}
				ui.Text(c, fmt.Sprintf("%s · %s · %d 个 Bot", n.Name, owner, n.Bots)).Wrap().FillWidth().TextColor(cp.ink)
			}
			if g.view.SupportsRooms {
				hint("在聊天侧栏的「房间」或「机器人」旁点 +，选择此项目即可建群。")
			} else {
				hint("当前服务器只支持任务讨论。更新 CollabPanel 后可跨设备建群。")
			}
			hint("任务邀请仍在「成员与分身」里处理。加入集群不会授权执行任务。")
			if g.task != "" && btn("open-event", "查看最近通知的任务", false) {
				a.collabOpenNativeTaskSubflow(project, g.task, "swarm", workQuote{})
			}
			if btn("leave", "退出集群并清除本机设置", false) {
				a.leaveCluster(project, g)
			}
			return
		}
		if g.cancel != nil {
			return
		}
		if !f.open {
			hint("加入后自动发现项目设备。每次发言仍需本机批准。")
			if btn("open", "加入 Bot 集群", f.busy) {
				a.loadClusterChoices(project, g)
			}
			if g.notice != "" && !f.busy && btn("forget", "清除本机设置", false) {
				a.leaveCluster(project, g)
			}
			return
		}
		hint("选择一个 Bot 或房间。项目成员可见设备名称和所选 Bot 的 @名字，不共享私聊、私人指令和工具。")
		ui.Row(c).Wrap().FillWidth().Gap(8).Children(func() {
			for j, entry := range f.choices {
				label := entry.title
				if f.selected == j {
					label = "已选 · " + label
				}
				if btn(fmt.Sprint("node-", j), label, false) {
					f.selected = j
				}
			}
		})
		g5Input(c.Key("device"), p, &f.name, "设备名称，项目成员可见").Height(34).FillWidth()
		if len(f.models) > 0 {
			hint("项目模型 · 所选 Bot 或房间共用，密钥从本机 Provider 读取。")
			if key, ok := a.sw.sSelect(c, p, "cluster-model-"+project, f.modelKey, f.modelOptions); ok {
				f.modelKey = key
			}
		} else if f.providerError {
			hint("无法读取本机 Provider。可取消后重试，或手动填写。")
		} else {
			hint("未找到可用的 BYOK 模型。可在设置中启用兼容的 Provider 和模型，或手动填写。")
		}
		target := f.target()
		if f.modelKey == "" {
			hint("手动填写 · OpenAI Chat Completions")
			g5Input(c.Key("endpoint"), p, &f.endpoint, "完整接口地址").Height(34).FillWidth()
			g5Input(c.Key("model"), p, &f.model, "模型名称").Height(34).FillWidth()
			g5Input(c.Key("key"), p, &f.key, "模型密钥（可选）").Password().Height(34).FillWidth()
		} else if target.ProviderID != "" {
			hint("接收地址：" + target.Endpoint)
		}
		if sCheckbox(c.Key("cluster-away"), p, "离开时允许执行已批准的发言", f.away, false) {
			f.away = !f.away
		}
		hint("无法检测桌面锁定状态时按离开处理。再次登录后自动上线。每天最多输出 50000 token，单项目 30000，单成员 10000，单条调用链 4096。")
		if btn("connect", "确认加入", f.selected < 0 || strings.TrimSpace(f.name) == "" || target.Model == "") {
			entry := f.choices[f.selected]
			policy := swarmPolicy{Panel: s.native.session.Base, User: s.native.session.Session.UserID, Project: project, Enabled: true, Avatar: strings.TrimSpace(f.name), ProviderID: target.ProviderID, Endpoint: target.Endpoint, Model: target.Model, Mode: "ask", BotID: entry.bot, RoomID: entry.room, BotRoles: entry.roles, Daily: 50000, ProjectDaily: 30000, MemberDaily: 10000, ChainLimit: 4096, MaxOutput: 1024, Purposes: []string{"discuss", "challenge", "evidence", "draft"}}
			if policy.ProviderID == "" {
				policy.Key = f.key
			}
			policy.AllowAway = f.away
			if !policy.destination() || len([]rune(policy.Avatar)) > 40 {
				g.notice = "请使用不超过 40 个字符的名称和允许的模型地址。"
				return
			}
			*f = clusterForm{}
			a.startCluster(g, policy, true)
			return
		}
		if btn("cancel", "取消", false) {
			*f = clusterForm{}
			g.notice = ""
		}
	})
}

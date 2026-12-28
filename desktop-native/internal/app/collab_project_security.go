package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

type projectSecurityState struct {
	permission             collab.ProjectPermissionVersion
	scope                  linkIdentity
	policy                 learningPolicy
	legacy, editable, busy bool
	problem, localStatus   string
	pending                *learningRequest
}

// A nil capability identifies the legacy task-only endpoint. It can authorize
// an owner, never a delegate. Stay on the same task/version through confirmation.
func (a *App) loadProjectSecurity(proj *collab.ProjectProjection) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	s := &projectSecurityState{permission: proj.PermissionVersion, scope: linkIdentity{Project: proj.ProjectID, User: n.session.Session.UserID, Task: swarmZero, Version: "0"}}
	n.ws.admin.security = s
	if cap := proj.Capabilities.CanManageAiSecurity; cap != nil {
		s.editable = *cap
	} else {
		s.legacy = true
		for _, node := range proj.Nodes {
			if node.ArchivedAt == nil {
				s.scope.Task = node.ID
				s.scope.Version = fmt.Sprint(int64(node.Version))
				break
			}
		}
		if s.scope.Task == swarmZero {
			s.problem = "旧版协作服务需要一个可访问的未归档任务才能读取策略。请升级协作服务。"
			return
		}
	}
	a.requestProjectSecurity(s, learningRequest{Op: "scope"})
}

func (a *App) requestProjectSecurity(s *projectSecurityState, q learningRequest) {
	n := &a.collab.native
	if s.busy || n.session == nil || n.ws.admin.security != s || n.ws.preview.client != nil {
		return
	}
	if q.Op == "policy" && (!s.editable || s.pending == nil || q != *s.pending || q.Policy != s.policy.Revision) {
		return
	}
	s.busy = true
	s.pending = nil
	gen, client, local := n.gen, n.session.Client, a.client
	id := s.scope
	q.User, q.Task, q.Version = id.User, id.Task, id.Version
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
	go func() {
		defer cancel()
		var view learningSnapshot
		err := client.PostProjectJSON(ctx, id.Project, "learning", q, func(body io.Reader) error { return decodeLearningPages(body, &view) })
		status := "无法核实本机模型限制。仅本机项目在核实前不会向模型发送节点资料。"
		if err == nil && local != nil {
			if only, localErr := local.CollabModelPolicy(ctx); localErr == nil {
				if only {
					status = "此 Alma 服务已限制为仅本机模型，项目设置不能放宽此限制。"
				} else if view.Policy.LocalOnly {
					status = "此 Alma 服务未启用仅本机模型，关联对话不能发送节点资料。"
				} else {
					status = "此 Alma 服务未限制为仅本机模型。"
				}
			}
		}
		a.update(func() {
			if n.gen != gen || n.ws.admin.security != s || n.ws.syncProjID != id.Project {
				return
			}
			s.busy = false
			if collab.IsUnauthorized(err) {
				a.collabNativeRevoked()
				return
			}
			if err != nil || !view.matches(id) || learningLevels[view.Policy.Level] == "" {
				s.problem = "无法读取当前策略，请检查项目权限后刷新。"
				if q.Op == "policy" {
					s.problem = "未能确认保存结果。权限或策略可能已变更，请刷新核对，不要重复提交。"
				}
				return
			}
			if s.legacy {
				s.editable = view.Owner
			}
			s.policy, s.localStatus = view.Policy, status
		})
	}()
}

func (a *App) collabSettingsSecurity(c *ui.Context, cp cpTheme, proj *collab.ProjectProjection, button func(string, string, btnVariant, bool) bool) {
	ad := &a.collab.native.ws.admin
	s := ad.security
	if s == nil || s.permission != proj.PermissionVersion {
		a.loadProjectSecurity(proj)
		s = ad.security
	}
	if s == nil || s.busy {
		ui.Text(c, "正在核实项目策略…").TextColor(cp.muted)
		return
	}
	text := func(msg string) { ui.Text(c, msg).FontSize(13).TextColor(cp.muted).Wrap() }
	if s.problem != "" {
		text(s.problem)
		if button("ai-retry", "刷新策略", btnOutline, false) {
			a.loadProjectSecurity(proj)
		}
		return
	}
	policy := s.policy
	model := "允许成员自选云端模型"
	if policy.LocalOnly {
		model = "仅本机模型"
	}
	ui.Row(c).FillWidth().Gap(8).Wrap().Children(func() {
		cpStatusPill(c, cp, learningLevelTone(policy.Level), "资料级别："+learningLevels[policy.Level])
		cpTagPill(c, cp, "locked", model)
	})
	if policy.Level == "secret" {
		text("机密项目只能使用本机模型，禁止经验回流。")
	} else {
		text("经验回流仍需项目所有者审批和本人同意。")
	}
	if os.Getenv("ALMA_DISABLE_LEARNING_RETURN") == "1" {
		text("本机已禁用经验回流。")
	}
	text(s.localStatus)
	if s.legacy {
		text("旧版协作服务仅允许项目所有者修改，升级后才能按角色授权。")
	}
	if !s.editable {
		if !s.legacy {
			text("仅可查看。如需修改，请联系项目所有者在「角色与权限」中授予「管理 AI 与数据安全」。")
		}
	} else if q := s.pending; q != nil {
		target := "仅本机模型"
		if !q.LocalOnly {
			target = "允许成员自选云端模型。项目资料可能发送给模型提供商"
		}
		cpBanner(c, cp, "ai-confirm", "warn", "确认修改整个项目？", "资料级别："+learningLevels[q.Level]+"，"+target+"。已有的经验回流授权将失效。", func() {
			if button("ai-cancel", "取消", btnGhost, false) {
				s.pending = nil
			}
			if button("ai-save", "确认修改", btnPrimary, false) {
				a.requestProjectSecurity(s, *q)
			}
		})
		return
	} else {
		cpDivider(c, cp)
		text("更改资料级别后，所有任务都会恢复为仅本机模型。")
		ui.Row(c).FillWidth().Gap(8).Wrap().Children(func() {
			for _, level := range []string{"secret", "restricted", "internal", "public"} {
				if level != policy.Level && button("ai-"+level, "改为"+learningLevels[level], btnOutline, false) {
					s.pending = &learningRequest{Op: "policy", Policy: policy.Revision, Level: level, LocalOnly: true}
				}
			}
			if policy.Level != "secret" {
				label := "限制为本机模型"
				if policy.LocalOnly {
					label = "允许成员自选云端模型"
				}
				if button("ai-model", label, btnOutline, false) {
					s.pending = &learningRequest{Op: "policy", Policy: policy.Revision, Level: policy.Level, LocalOnly: !policy.LocalOnly}
				}
			}
		})
	}
	if button("ai-refresh", "刷新策略", btnGhost, false) {
		a.loadProjectSecurity(proj)
	}
}

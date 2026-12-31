package app

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

// The project owns the prompt and the model. Never resume the room thread,
// read a SOUL, or dispatch the personal goal (which can run local tools).
type projectBot struct{ ID, Slug, Role, Brief string }
type projectBoard struct {
	Room, Goal, State string
	Owner             string
	Completed         bool
	Tasks             []string
	Bots              []projectBot
}
type projectVotes struct {
	client   *api.Client
	board    projectBoard
	selected map[string]bool
}

func (p swarmPolicy) usesBots() bool { return p.RoomID != "" || p.BotID != "" }

func loadProjectBoard(ctx context.Context, c *api.Client, p swarmPolicy, i linkIdentity) (*projectBoard, error) {
	return projectRoster(ctx, c, p, i, true)
}

func roomBinding(p swarmPolicy, node string) string {
	return linkDigest("project-task-v1", p.Panel, p.User, p.Project, node, p.RoomID, p.GoalTasks[node])
}

func projectTaskReady(task *api.BotGoalTask, tasks map[string]*api.BotGoalTask) bool {
	if task.Status != "todo" || task.RunID != nil || task.RunThreadID != nil || task.HerdrPaneID != nil {
		return false
	}
	for _, dep := range task.DependsOn {
		if prev := tasks[dep]; prev == nil || prev.Status != "done" {
			return false
		}
	}
	return true
}

// The runner revalidates on each side effect; it never needs UI strings.
func projectRoster(ctx context.Context, c *api.Client, p swarmPolicy, i linkIdentity, display bool) (*projectBoard, error) {
	if c == nil || c.Remote || !loopbackLink(c.Base) || (p.RoomID == "") == (p.BotID == "") || p.Project != i.Project || p.User != i.User || i.Archived {
		return nil, errSwarm
	}
	list, err := c.ListBots(ctx, false)
	if err != nil {
		return nil, errSwarm
	}
	profiles := map[string]api.BotProfile{}
	for _, bot := range list.Bots {
		if bot.Enabled && bot.DailyBudgetUsd == nil {
			profiles[bot.ID] = bot
		}
	}
	out := &projectBoard{Room: p.RoomID}
	members := []api.BotRoomMember{{BotID: p.BotID, Enabled: true, Role: "member"}}
	if p.RoomID != "" {
		room, err := c.GetRoom(ctx, p.RoomID)
		if err != nil || room.ThreadID != p.RoomID || room.Paused || room.BudgetUsd != nil {
			return nil, errSwarm
		}
		members = room.Members
		if g := room.Goal; g != nil {
			if g.RoomThreadID != p.RoomID || g.ID == "" || g.Status == "cancelled" {
				return nil, errSwarm
			}
			out.Goal, out.State = g.ID, g.Status
			tasks := make(map[string]*api.BotGoalTask, len(g.Tasks))
			for j := range g.Tasks {
				task := &g.Tasks[j]
				if task.GoalID != g.ID || task.ID == "" || tasks[task.ID] != nil {
					return nil, errSwarm
				}
				tasks[task.ID] = task
			}
			for panelTask, id := range p.GoalTasks {
				task := tasks[id]
				if task == nil {
					return nil, errSwarm
				}
				mark := ""
				bound := task.ProjectBinding == roomBinding(p, panelTask)
				if !bound && !display {
					return nil, errSwarm
				}
				if panelTask == i.Task {
					mark = "当前 · "
					out.Completed = bound && task.Status == "done"
					if bound && (out.Completed || g.Status == "executing" && projectTaskReady(task, tasks)) {
						out.Owner = task.OwnerBotID
					}
				}
				if display {
					if !bound {
						mark += "未取得项目派发权 · "
					}
					out.Tasks = append(out.Tasks, fmt.Sprintf("%s%s → %s · @%s · %s · 依赖 %d", mark, cpShortID(panelTask), task.Title, profiles[task.OwnerBotID].Slug, task.Status, len(task.DependsOn)))
				}
			}
			sort.Strings(out.Tasks)
		} else if len(p.GoalTasks) > 0 {
			return nil, errSwarm
		}
	}
	seen := map[string]bool{}
	for _, m := range members {
		b, ok := profiles[m.BotID]
		if !ok || !m.Enabled {
			continue
		}
		brief := strings.TrimSpace(p.BotRoles[b.ID])
		if brief == "" {
			continue
		}
		if len(brief) > 1024 || b.Slug == "" || len(b.Slug) > 64 || strings.ContainsAny(b.Slug, "@ \r\n\t") || seen[b.Slug] || m.Role != "member" && m.Role != "reviewer" && m.Role != "lead" {
			return nil, errSwarm
		}
		seen[b.Slug] = true
		out.Bots = append(out.Bots, projectBot{b.ID, b.Slug, m.Role, brief})
	}
	if len(out.Bots) == 0 {
		return nil, errSwarm
	}
	return out, nil
}

// Execution is an independent, task-scoped ADE grant. A discussion vote is
// never a write grant. Pin the role and the active goal's owner at preview.
type projectExecutor struct {
	Bot                      projectBot
	Room, Goal, Task, Policy string
}

var errRoomCompleted = errors.New("项目任务验收已同步到目标看板")

func resolveProjectExecutor(ctx context.Context, c *api.Client, panel string, i linkIdentity) (projectExecutor, error) {
	p, d, err := swarmSettings(panel, i)
	if errors.Is(err, errSwarmLegacyRelay) {
		return projectExecutor{}, err
	}
	if err != nil || !p.Enabled || i.Task == "" {
		return projectExecutor{}, errSwarm
	}
	board, err := projectRoster(ctx, c, p, i, false)
	if err != nil {
		return projectExecutor{}, err
	}
	id := p.BotID
	if p.RoomID != "" {
		id = board.Owner
	}
	for _, b := range board.Bots {
		if b.ID == id && b.Role != "reviewer" {
			e := projectExecutor{b, board.Room, board.Goal, i.Task, d}
			if board.Completed {
				return e, errRoomCompleted
			}
			return e, nil
		}
	}
	return projectExecutor{}, errSwarm
}

func (g avatarGrant) checkProjectBot(ctx context.Context, c *api.Client, i linkIdentity) error {
	if g.Executor == nil {
		p, _, err := swarmSettings(g.Panel, i)
		if errors.Is(err, errSwarmLegacyRelay) {
			return err
		}
		if err == nil && p.RoomID != "" && p.GoalTasks[i.Task] != "" {
			return errors.New("该任务已映射到房间，请先选择当前目标负责人并重新授权。")
		}
		return nil
	}
	live, err := resolveProjectExecutor(ctx, c, g.Panel, i)
	if errors.Is(err, errSwarmLegacyRelay) {
		return err
	}
	if live == *g.Executor && errors.Is(err, errRoomCompleted) {
		return err
	}
	if err != nil || live != *g.Executor {
		return errors.New("项目 Bot、目标负责人或授权已改变，已暂停执行。请重新核对并授权。")
	}
	return nil
}

func (a *App) loadSwarmBoard(f *linkFlow) {
	r, c := f.swarm, a.client
	policy, digest, i := r.policy, r.digest, f.target
	r.board, r.approval, r.busy = nil, nil, true
	r.serial++
	serial := r.serial
	ctx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
	r.cancel = cancel
	go func() {
		defer cancel()
		board, err := loadProjectBoard(ctx, c, policy, i)
		a.update(func() {
			if f.swarm != r || r.serial != serial || !a.linkActive(f) {
				return
			}
			r.busy, r.cancel = false, nil
			if err != nil || a.client != c || digest != r.digest || !r.view.bound() {
				r.notice = "无法核实本机 Bot、房间、目标映射或预算。暂停、停用或设有美元限额的对象不能参与。"
				return
			}
			r.board, r.notice = board, ""
		})
	}()
}

func (b projectBot) requested(x swarmItem) bool {
	words := strings.Fields(x.Text)
	named := false
	for _, word := range words {
		if strings.HasPrefix(word, "@") {
			named = true
		}
		if word == "@all" || word == "@"+b.Slug {
			return true
		}
	}
	return !named
}
func (v *projectVotes) speakers(x swarmItem) []projectBot {
	var out []projectBot
	for _, b := range v.board.Bots {
		if v.selected[b.ID] && b.requested(x) {
			out = append(out, b)
		}
	}
	return out
}
func (v *projectVotes) valid(ctx context.Context, p swarmPolicy, i linkIdentity, x swarmItem) bool {
	n := len(v.speakers(x))
	if n == 0 || n > 8 || n > x.Limit {
		return false
	}
	board, err := loadProjectBoard(ctx, v.client, p, i)
	return err == nil && reflect.DeepEqual(v.board, *board)
}

// One durable reservation and one publication per invitation. Divide the
// approved ceiling, never multiply it by the number of mentions.
func (v *projectVotes) discuss(ctx context.Context, p swarmPolicy, x swarmItem, check func() error) (string, int, error) {
	members := v.speakers(x)
	if len(members) == 0 {
		return "", 0, errSwarm
	}
	x.Limit /= len(members)
	var lines []string
	used := 0
	for _, b := range members {
		if err := check(); err != nil {
			return "", 0, err
		}
		text, n, err := swarmRoleInfer(ctx, v.client, p, x, "\nProject Bot @"+b.Slug+" ("+b.Role+"): "+b.Brief)
		if err != nil {
			return "", 0, err
		}
		if n <= 0 || n > x.Limit {
			n = x.Limit
		}
		used += n
		lines = append(lines, "@"+b.Slug+" · "+b.Role+"\n"+text)
	}
	if err := check(); err != nil {
		return "", 0, err
	}
	result := strings.Join(lines, "\n\n")
	if len(result) > 3200 {
		return "", 0, errSwarm
	}
	return result, used, nil
}

func (r *swarmRoom) boardView(text func(string), btn func(string, string) bool, refresh func()) {
	if !r.policy.usesBots() || !r.view.bound() {
		return
	}
	text("项目 Bot · 只使用项目角色和本次摘录，不读取私聊或个人记忆。")
	if btn("room-refresh", "加载或刷新本机 Bot 与目标看板") {
		refresh()
		return
	}
	if r.board == nil {
		return
	}
	var names []string
	for _, b := range r.board.Bots {
		names = append(names, "@"+b.Slug+" · "+b.Role)
	}
	text(strings.Join(names, "　"))
	if r.board.Goal != "" {
		text("本机目标 " + cpShortID(r.board.Goal) + " · " + r.board.State + "（本机状态不代替项目验收）")
		for _, row := range r.board.Tasks {
			text(row)
		}
	}
}

func (v *projectVotes) choose(x swarmItem, text func(string), btn func(string, string) bool) bool {
	text("逐个允许本次发言。仅发布所选 Bot 的署名和答复，合计不超过邀请上限。")
	for _, b := range v.board.Bots {
		if !b.requested(x) {
			continue
		}
		label := "允许 @" + b.Slug
		if v.selected[b.ID] {
			label = "取消 @" + b.Slug
		}
		if btn("vote-"+b.ID, label) {
			v.selected[b.ID] = !v.selected[b.ID]
		}
		text(b.Role + " · " + b.Brief)
	}
	n := len(v.speakers(x))
	if n == 0 || n > 8 || n > x.Limit {
		text("请选择 1 至 8 个获点名的 Bot。无匹配时请拒绝请求。 ")
		return false
	}
	text(fmt.Sprintf("已选 %d 个，每个最多输出 %d token。", n, x.Limit/n))
	return true
}

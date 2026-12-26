//go:build !js

package app

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// A second window or a manual tick must not advance the same grant concurrently.
var runningAvatars sync.Map

func currentAvatarGrant(ctx context.Context, path string, expected avatarGrant, now time.Time) (avatarGrant, error) {
	if err := ctx.Err(); err != nil {
		return avatarGrant{}, err
	}
	live, ok, err := loadAvatarGrant(path)
	if err != nil {
		return avatarGrant{}, err
	}
	expires, e := time.Parse(time.RFC3339, live.ExpiresAt)
	if !ok || e != nil || !expires.After(now) || !avatarExecutionAllowed() || live.Status != "Active" || live.PendingSyncOp != "" || live.GrantID != expected.GrantID || live.GrantVersion != expected.GrantVersion || live.User != expected.User || live.DeviceID != expected.DeviceID || live.Project != expected.Project || live.Panel != expected.Panel || live.Task != expected.Task {
		return avatarGrant{}, errors.New("授权已失效或变更，停止执行。")
	}
	return live, nil
}

func reserveAvatarCall(ctx context.Context, path string, g *avatarGrant, now time.Time) error {
	avatarGrantMu.Lock()
	defer avatarGrantMu.Unlock()
	live, err := currentAvatarGrant(ctx, path, *g, now)
	if err != nil {
		return err
	}
	if live.UsedModelRequests != g.UsedModelRequests || live.UsedTotalTokens != g.UsedTotalTokens || live.BudgetUnknown {
		return errors.New("模型预算已变化，请重新核对。")
	}
	live.UsedModelRequests++
	live.BudgetUnknown = true
	*g = live
	return writeAvatarGrant(path, live)
}

func finishAvatarCall(path string, g *avatarGrant, tokens int64) error {
	avatarGrantMu.Lock()
	defer avatarGrantMu.Unlock()
	live, ok, err := loadAvatarGrant(path)
	if err != nil {
		return err
	}
	if !ok || live.GrantID != g.GrantID || live.GrantVersion != g.GrantVersion || !live.BudgetUnknown || live.UsedModelRequests != g.UsedModelRequests {
		return errors.New("模型调用期间授权或预算已变更。")
	}
	live.UsedTotalTokens += tokens
	live.BudgetUnknown = false
	*g = live
	return writeAvatarGrant(path, live)
}

func avatarTaskContext(ctx context.Context, call avatarCallFn, i linkIdentity, g avatarGrant, policy *deliveryPolicyEnvelope) (map[string]any, error) {
	var task struct {
		ProjectID, TaskID, Title string
		Version                  json.Number
		Description              struct {
			Text string `json:"untrusted_text"`
		}
		Checklist []struct {
			Text              string
			Required, Checked bool
		}
		AwaitingUpstream, CompletionStale bool
		DescriptionFiles                  []struct {
			Name string
			Size int64
		}
	}
	if err := call(ctx, "get_task", map[string]string{"projectId": i.Project, "taskId": i.Task}, &task); err != nil {
		return nil, err
	}
	if task.ProjectID != i.Project || task.TaskID != i.Task || task.Version == "" || task.Version != policy.TaskVersion {
		return nil, errors.New("任务身份或版本发生变化，请重新核对。")
	}
	refs := g.ReadableRefs
	data := map[string]any{}
	if refs["title"] && task.Title != "" {
		data["title"] = task.Title
	}
	if refs["description"] {
		if task.Description.Text != "" {
			data["description"] = task.Description.Text
		}
		if len(policy.Policy.AcceptanceCriteria) > 0 {
			data["acceptanceCriteria"] = policy.Policy.AcceptanceCriteria
		}
	}
	if refs["checklist"] && len(task.Checklist) > 0 {
		data["checklist"] = task.Checklist
	}
	if len(data) == 0 {
		return nil, errors.New("没有获准发送的任务要求。")
	}
	if refs["dependencies"] {
		data["awaitingUpstream"] = task.AwaitingUpstream
		data["completionStale"] = task.CompletionStale
	}
	if refs["attachments"] {
		data["attachments"] = task.DescriptionFiles
	}
	return data, nil
}

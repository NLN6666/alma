package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func panelAuditRange(from, to string, loc *time.Location) (*string, *string, error) {
	var dates [2]*string
	for i, s := range []string{from, to} {
		if strings.TrimSpace(s) == "" {
			continue
		}
		t, err := time.ParseInLocation(time.DateOnly, strings.TrimSpace(s), loc)
		if err != nil {
			return nil, nil, errors.New("日期格式应为 YYYY-MM-DD。")
		}
		value := t.AddDate(0, 0, i).UTC().Format(time.RFC3339)
		dates[i] = &value
	}
	if dates[0] != nil && dates[1] != nil && *dates[0] >= *dates[1] {
		return nil, nil, errors.New("开始日期不能晚于结束日期。")
	}
	return dates[0], dates[1], nil
}
func (a *App) applyPanelAudit(as *collabAuditState, account bool) {
	f := as.filter
	from, to, err := panelAuditRange(f.from, f.through, time.Local)
	if err != nil {
		as.errText = err.Error()
		return
	}
	field := func(s string) *string {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil
		}
		return &s
	}
	as.applied = collab.AuditFilter{From: from, Through: to, IncludeSecurity: f.includeSecurity, ExcludeAnonymous: account && !as.anonymous, ActorID: field(f.actorID), TargetID: field(f.targetID), Action: field(f.action), Result: field(f.result), CommandID: field(f.commandID), Category: field(f.category)}
	as.cursors = []*collab.AuditCursor{nil}
	as.undo = nil
	a.collabAuditLoad(as)
}
func (a *App) panelAuditUndo(c *ui.Context, p *theme.Palette, e collab.AuditEntry, button func(string, string, btnVariant, bool) bool) {
	n := &a.collab.native
	as := &n.ws.admin.accountAudit
	if n.session == nil || !n.session.Session.Capabilities.CanManageAccounts || as.detail == nil {
		return
	}
	gitea := e.Action == "auth.gitea.link"
	user, name := e.TargetID, e.TargetName
	var disabled bool
	if gitea {
		user, name = e.ActorID, e.ActorName
	} else {
		pc := as.detail.PermissionChange
		if pc == nil || pc.Kind != "account.availability" || pc.After == nil || len(pc.After.Values) != 1 {
			return
		}
		switch pc.After.Values[0] {
		case "Disabled":
			disabled = true
		case "Active":
		default:
			return
		}
	}
	if user == nil || name == nil {
		return
	}
	label := "撤回"
	previous := as.undo
	if previous != nil {
		label = "确认恢复 " + *name
		if gitea {
			label = "确认解除 " + *name + " 的 Gitea 绑定"
		} else if !disabled {
			label = "确认停用 " + *name + " 并撤销会话"
		}
		if button("undo-cancel", "取消", btnGhost, as.undoBusy) {
			as.undo = nil
			return
		}
	}
	if !button("undo-"+e.AuditID, label, btnOutline, as.undoBusy) {
		return
	}
	as.undoBusy = true
	as.detailErr = ""
	gen, client, request := n.gen, n.session.Client, as.requestedAt
	go func() {
		ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
		defer cancel()
		account, err := client.LookupManagedAccount(ctx, *name)
		if err == nil && (account.UserID != *user || gitea && !account.GiteaLinked || !gitea && account.Disabled != disabled || previous != nil && account.Revision != previous.Revision) {
			err = errors.New("账号或状态已变化，请重新核对。")
		}
		if err == nil && previous != nil {
			if gitea {
				_, err = client.ResetAccountGitea(ctx, *user)
			} else {
				_, err = client.SetAccountAvailability(ctx, *user, !disabled, account.Revision, collab.NewUUID())
			}
		}
		a.update(func() {
			if gen != n.gen {
				return
			}
			as.undoBusy = false
			if as.requestedAt != request || as.selID != e.AuditID {
				return
			}
			as.undo = nil
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				as.detailErr = err.Error()
				return
			}
			if previous == nil {
				as.undo = &account
				return
			}
			a.applyPanelAudit(as, true)
			a.collabLoadManagedAccounts()
		})
	}()
}

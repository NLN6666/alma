package app

import (
	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (p *panelAccess) view(c *ui.Context, cp cpTheme) {
	ui.Column(c.Key("panel-access")).FillWidth().Gap(6).Children(func() {
		ui.Text(c, i18n.T("chat.tools.collab.linkAccessSummary", "By default, the agent can read this task but cannot change it. Opening a linked chat does not send a message.")).FontSize(12).TextColor(cp.muted).Wrap()
		p.choices(c, cp.pal, false)
	})
}

func (p *panelAccess) choices(c *ui.Context, pal *theme.Palette, archived bool) {
	ui.Row(c).FillWidth().Gap(6).Wrap().Children(func() {
		for _, opt := range []struct {
			name string
			val  *bool
		}{
			{i18n.T("chat.tools.collab.noAccess", "Disable agent access"), &p.off},
			{i18n.T("chat.tools.collab.start", "Start task"), &p.start},
			{i18n.T("chat.tools.collab.comment", "Post comment"), &p.comment},
			{i18n.T("chat.tools.collab.check", "Update checklist"), &p.check},
			{i18n.T("chat.tools.collab.submit", "Submit work"), &p.submit},
		} {
			if opt.val != &p.off && (p.off || archived) {
				continue
			}
			v := btnOutline
			if *opt.val {
				v = btnPrimary
			}
			if mgBtn(c.Key("access-"+opt.name), pal, btnOpt{V: v, Label: opt.name, Sm: true}).Clicked() {
				*opt.val = !*opt.val
				if p.off {
					*p = panelAccess{off: true}
				}
			}
		}
	})
	ui.Text(c, i18n.T("chat.tools.collab.accessHint", "Saved on this device for this account and linked task chat. Alma checks your account's permissions and the project's AI data policy on each send.")).FontSize(12).TextColor(pal.MutedForeground).Wrap()
}

type panelAccessDraft struct {
	panelAccessTarget
	access panelAccess
}

type panelAccessTarget struct {
	key, thread string
	service     *collab.Client
	scope       panelTaskScope
	revision    uint64
}

func (a *App) panelAccessTarget(thread string) (panelAccessTarget, linkBook, bool) {
	s := &a.collab
	key := a.linkKey()
	if key == "" || a.client == nil || a.current != thread || !a.panelAgentConfig().native || s.native.session.Client == nil {
		return panelAccessTarget{}, linkBook{}, false
	}
	chat := a.threadByID(thread)
	if chat == nil || chat.IsIncognito || chat.WorkspaceID == nil {
		return panelAccessTarget{}, linkBook{}, false
	}
	book, err := readLinks(key)
	scope, ok := book.panelTaskScope(thread)
	if err != nil || !ok || scope.Edge.Workspace != *chat.WorkspaceID {
		return panelAccessTarget{}, linkBook{}, false
	}
	return panelAccessTarget{key, thread, s.native.session.Client, scope, book.Revision}, book, true
}

func panelAccessActions(c *ui.Context, pal *theme.Palette, access panelAccess, archived bool) (next panelAccess, save, close bool) {
	next = access
	ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
		save = mgBtn(c.Key("grant"), pal, btnOpt{Label: i18n.T("chat.tools.collab.allowWrites", "Confirm permissions"), V: btnPrimary, Sm: true, Disabled: !access.off && (archived || !access.writes())}).Clicked()
		revoke := mgBtn(c.Key("revoke"), pal, btnOpt{Label: i18n.T("chat.tools.collab.restoreReadOnly", "Read only"), V: btnOutline, Sm: true}).Clicked()
		cancel := mgBtn(c.Key("cancel"), pal, btnOpt{Label: i18n.T("common.cancel", "Cancel"), V: btnGhost, Sm: true}).Clicked()
		if revoke {
			next, save = panelAccess{}, true
		}
		close = save || cancel
	})
	return next, save, close
}

func (a *App) panelAccessButton(c *ui.Context, pal *theme.Palette, key string) {
	s := &a.collab
	d := s.accessDraft
	if d != nil && (d.thread != key || a.current != key || d.key != a.linkKey() || d.service != s.native.session.Client) {
		s.accessDraft = nil
		d = nil
	}
	if d == nil {
		if mgBtn(c.Key("panel-permissions"), pal, btnOpt{Label: i18n.T("chat.tools.collab.taskPermissions", "Task permissions"), V: btnOutline, Sm: true}).Clicked() {
			if target, book, ok := a.panelAccessTarget(key); ok {
				s.accessDraft = &panelAccessDraft{target, book.panelTaskAccess(key)}
			}
		}
		return
	}
	ui.Column(c.Key("panel-permissions-edit")).FillWidth().Gap(6).Children(func() {
		d.access.choices(c, pal, false)
		next, save, close := panelAccessActions(c, pal, d.access, false)
		if save {
			target, book, ok := a.panelAccessTarget(key)
			if ok && target == d.panelAccessTarget && book.setPanelTaskAccess(key, next) && book.save(target.key) {
				s.invalidatePanelAccess()
				a.cmp.capsLinks = cmpCapsLinkCache{}
			} else {
				a.showToast(i18n.T("chat.tools.collab.accessChanged", "The link has changed. Reopen task permissions and try again."))
			}
		}
		if close {
			s.accessDraft = nil
		}
	})
}

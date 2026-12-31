package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

// One editor per chat. Switching projects or leaving the pane discards the
// selection; no confirmation may carry over to another project or account.
type centerRepoManage struct {
	edit *centerRepoEdit
}

type centerRepoEdit struct {
	project string
	team    centerTeam
	session *collab.SessionState
	gen     uint64
	ctx     context.Context
	cancel  context.CancelFunc

	busy, denied, archived bool
	binding                *collab.GiteaBindingView
	owned                  collab.GiteaOwnedRepositories
	ownedFailed            bool
	notice                 string
	choice                 *collab.SetGiteaBindingPayload
}

func (m *centerRepoManage) reset() {
	if m.edit != nil {
		m.edit.cancel()
		m.edit = nil
	}
}

func (a *App) centerRepoAccess(s *centerState, t centerTeam, project string) bool {
	n := &a.collab.native
	if n.session == nil || n.session.Client == nil || n.session.Session.MustChangePassword ||
		n.ws.preview.client != nil || !a.centerCurrent(s, t) || !t.bound(s.project, project) {
		return false
	}
	for _, p := range n.projects {
		if p.ProjectID == project {
			return p.ArchivedAt == nil
		}
	}
	return false
}

func (a *App) centerRepoCurrent(s *centerState, e *centerRepoEdit) bool {
	n := &a.collab.native
	return s.resources.repoManage.edit == e && e.ctx.Err() == nil && n.session == e.session &&
		n.gen == e.gen && a.centerRepoAccess(s, e.team, e.project)
}

func (a *App) centerRepoOpen(s *centerState, t centerTeam, project string) {
	if !a.centerRepoAccess(s, t, project) {
		return
	}
	m := &s.resources.repoManage
	m.reset()
	ctx, cancel := context.WithCancel(s.resources.ctx)
	e := &centerRepoEdit{project: project, team: t, session: a.collab.native.session, gen: a.collab.native.gen, ctx: ctx, cancel: cancel}
	m.edit = e
	a.centerRepoLoad(s, e)
}

func (a *App) centerRepoLoad(s *centerState, e *centerRepoEdit) {
	if !a.centerRepoCurrent(s, e) || e.busy {
		return
	}
	e.busy, e.denied, e.archived, e.binding, e.choice = true, false, false, nil, nil
	go func() {
		ctx, cancel := context.WithTimeout(e.ctx, 15*time.Second)
		defer cancel()
		client := e.session.Client
		snapshot, err := client.Snapshot(ctx, e.project)
		denied := false
		var binding collab.GiteaBindingView
		var owned collab.GiteaOwnedRepositories
		var ownedErr error
		if err == nil {
			if snapshot.ProjectID != e.project {
				err = errCenterResource
			} else {
				canManage := snapshot.Capabilities.CanManageGitea
				denied = snapshot.ArchivedAt != nil || canManage == nil || !*canManage
			}
		}
		if err == nil && !denied {
			// Platform Binding's owner-only endpoint also checks access,
			// and supplies the expected binding ID for the eventual write.
			binding, err = client.GiteaBinding(ctx, e.project)
			if err == nil && binding.OwnedRepositories {
				owned, ownedErr = client.GiteaOwnedRepositories(ctx)
			}
		}
		a.update(func() {
			if !a.centerRepoCurrent(s, e) {
				return
			}
			if collab.IsUnauthorized(err) || collab.IsUnauthorized(ownedErr) {
				a.collabNativeRevoked()
				return
			}
			e.busy = false
			if denied || err != nil {
				var apiErr *collab.APIError
				e.archived = snapshot.ArchivedAt != nil
				e.denied = denied || errors.As(err, &apiErr) && (apiErr.Status == http.StatusForbidden || apiErr.Status == http.StatusNotFound)
				return
			}
			e.binding, e.owned, e.ownedFailed = &binding, owned, ownedErr != nil || owned.Error != nil
		})
	}()
}

func (a *App) centerRepoSave(s *centerState, e *centerRepoEdit) {
	if !a.centerRepoCurrent(s, e) || e.busy || e.binding == nil || e.choice == nil || s.pending != nil {
		return
	}
	payload := *e.choice
	e.busy, e.choice, e.notice = true, nil, ""
	go func() {
		ctx, cancel := context.WithTimeout(e.ctx, 15*time.Second)
		defer cancel()
		var receipt collab.CommandReceipt
		err := e.session.Client.ExecuteCommand(ctx, "project.gitea.set", collab.NewUUID(), payload, "", &receipt)
		a.update(func() {
			if !a.centerRepoCurrent(s, e) {
				return
			}
			if collab.IsUnauthorized(err) {
				a.collabNativeRevoked()
				return
			}
			if err == nil && receipt.OK {
				e.notice = centerL("repoSaved", "Repository binding updated.")
				if a.collab.links.selection.Project == e.project {
					a.collab.links.selection.Epoch++
					a.collab.dropFlow()
				}
			} else {
				e.notice = centerL("repoSaveFailed", "The change was not confirmed. Check the current binding before trying again.")
			}
			// Reload, never replay a stale or uncertain write. A new
			// confirmation will use the binding ID the owner sees next.
			e.busy = false
			a.centerRepoLoad(s, e)
		})
	}()
}

func centerRepoStatus(status string) string {
	switch status {
	case "unbound":
		return centerL("repoUnbound", "No repository bound")
	case "connected":
		return centerL("repoConnected", "Connected")
	case "pending":
		return centerL("repoPending", "Waiting for sync")
	case "disabled":
		return centerL("repoDisabled", "Disabled")
	case "error":
		return centerL("repoSyncFailed", "Sync failed")
	default:
		return centerL("repoStatusUnknown", "Status unavailable")
	}
}

func centerRepoOptions(b *collab.GiteaBindingView, owned []collab.GiteaRepositoryOption) []collab.GiteaRepositoryOption {
	var options []collab.GiteaRepositoryOption
	seen := make(map[string]bool, len(b.AvailableRepositories)+len(owned))
	add := func(option collab.GiteaRepositoryOption) {
		key := strings.ToLower(option.Repository)
		if key == "" || seen[key] || b.Repository != nil && strings.EqualFold(option.Repository, *b.Repository) && b.Status != "disabled" {
			return
		}
		seen[key] = true
		options = append(options, option)
	}
	for _, repo := range b.AvailableRepositories {
		add(collab.GiteaRepositoryOption{Repository: repo})
	}
	for _, repo := range owned {
		if repo.RepositoryID > 0 {
			add(repo)
		}
	}
	return options
}

func (v centerControls) teamRepo(a *App, t centerTeam, id string) {
	s, c, p := v.s, v.c, v.p
	m := &s.resources.repoManage
	e := m.edit
	if e != nil && e.project == id && !a.centerRepoCurrent(s, e) {
		m.reset()
		e = nil
	}
	if !a.centerRepoAccess(s, t, id) {
		return
	}
	if e == nil || e.project != id {
		if centerButton(c, p, "repo-open-"+id, centerL("repoSettings", "Gitea repository"), btnOutline, false) {
			a.centerRepoOpen(s, t, id)
		}
		return
	}
	ui.Column(c.Key("repo-edit-" + id)).FillWidth().Gap(6).Children(func() {
		if centerButton(c, p, "close", centerL("repoClose", "Close repository settings"), btnGhost, false) {
			m.reset()
			return
		}
		if e.notice != "" {
			centerHint(c, p, e.notice)
		}
		if e.busy {
			centerHint(c, p, centerL("repoWorking", "Checking repository binding…"))
			return
		}
		if e.archived {
			centerHint(c, p, centerL("repoArchived", "Archived projects cannot change their Gitea binding."))
			return
		}
		if e.denied {
			centerHint(c, p, centerL("repoOwnerOnly", "Only the CollabPanel project owner can manage its Gitea binding."))
			return
		}
		if e.binding == nil {
			centerHint(c, p, centerL("repoLoadFailed", "Could not load the repository binding."))
			if centerButton(c, p, "reload", centerL("repoReload", "Reload repository binding"), btnOutline, false) {
				a.centerRepoLoad(s, e)
			}
			return
		}
		v.teamRepoChoices(a, e)
	})
}

func (v centerControls) teamRepoChoices(a *App, e *centerRepoEdit) {
	c, p := v.c, v.p
	b := e.binding
	current := centerRepoStatus("unbound")
	if b.Repository != nil {
		current = *b.Repository
		centerHint(c, p, current+" · "+centerRepoStatus(b.Status))
	} else {
		centerHint(c, p, current)
	}
	if e.choice != nil {
		next := centerRepoStatus("unbound")
		if e.choice.Repository != nil {
			next = *e.choice.Repository
		}
		centerHint(c, p, centerL("repoConfirmImpact", "Change the Gitea binding for {{project}} from {{current}} to {{next}}? This affects everyone who uses the project, not just this team.",
			"project", a.roomProjectName(e.project), "current", current, "next", next))
		v.actions("repo-confirm-actions", func() {
			if centerButton(c, p, "cancel", centerL("cancel", "Cancel"), btnGhost, false) {
				e.choice = nil
			}
			if v.button("confirm", centerL("repoConfirm", "Confirm binding change"), btnPrimary, e.choice == nil) {
				a.centerRepoSave(v.s, e)
			}
		})
		return
	}
	choose := func(name *string, id *collab.Int64) {
		e.choice = &collab.SetGiteaBindingPayload{ProjectID: e.project, ExpectedBindingID: b.BindingID, Repository: name, RepositoryID: id}
		e.notice = ""
	}
	var owned []collab.GiteaRepositoryOption
	if e.ownedFailed {
		centerHint(c, p, centerL("repoOwnedFailed", "Could not load repositories from your Gitea account."))
		if centerButton(c, p, "reload-owned", centerL("repoReload", "Reload repository binding"), btnOutline, false) {
			a.centerRepoLoad(v.s, e)
			return
		}
	} else if b.OwnedRepositories {
		if !e.owned.Linked {
			centerHint(c, p, centerL("repoLinkAccount", "Link a Gitea account in CollabPanel to choose one of your own repositories."))
		} else {
			owned = e.owned.Repositories
		}
	}
	options := centerRepoOptions(b, owned)
	for _, option := range options {
		source := centerL("repoProjectOption", "Available to this project")
		var id *collab.Int64
		if option.RepositoryID > 0 {
			source, id = centerL("repoOwnedOption", "Your Gitea repository"), &option.RepositoryID
		}
		name := option.Repository
		if v.option("repo-"+strings.ToLower(name), cpIcGitBranch, name, name, source, false, v.s.pending != nil) {
			choose(&name, id)
		}
	}
	if len(options) == 0 && !e.ownedFailed {
		centerHint(c, p, centerL("repoNoChoices", "No repositories are available to bind."))
	}
	if b.BindingID != nil && v.button("unbind", centerL("repoUnbind", "Unbind repository"), btnOutline, false) {
		choose(nil, nil)
	}
}

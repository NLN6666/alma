//go:build !js

package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func centerRepoManageFixture(t *testing.T, denied, archived bool) (*App, *centerState, centerTeam, chan func(), *centerRepoManagePanel) {
	t.Helper()
	a, s, team, posts := centerPickerFixture(t)
	panel := &centerRepoManagePanel{project: team.DefaultProject, writes: make(chan collab.SetGiteaBindingPayload, 4)}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		out := json.NewEncoder(w)
		switch req.Method + " " + req.URL.Path {
		case "GET /auth/providers":
			_ = out.Encode(collab.AuthProviders{})
		case "GET /auth/csrf":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Csrf", Value: "csrf", Secure: true, HttpOnly: true, Path: "/"})
			_ = out.Encode(map[string]string{"token": "csrf"})
		case "POST /auth/login":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "session", Secure: true, HttpOnly: true, Path: "/"})
			w.WriteHeader(http.StatusNoContent)
		case "GET /api/session":
			_ = out.Encode(collab.SessionView{UserID: "member"})
		case "GET /api/snapshot":
			if req.URL.Query().Get("projectId") != panel.project {
				t.Error("project capability read used the wrong project")
				w.WriteHeader(http.StatusNotFound)
				return
			}
			canManage := !denied
			projection := collab.ProjectProjection{ProjectID: panel.project,
				Capabilities: collab.ProjectCapabilities{CanManageGitea: &canManage}}
			if archived {
				at := "2026-12-31T00:00:00Z"
				projection.ArchivedAt = &at
			}
			_ = out.Encode(collab.ProjectSnapshot{ProjectProjection: projection})
		case "GET /api/projects/" + panel.project + "/gitea":
			panel.bindings.Add(1)
			id, repo := "binding-1", "org/old"
			if panel.changed.Load() {
				id, repo = "binding-2", "org/remote"
			} else if panel.saved.Load() {
				id, repo = "binding-2", "me/chosen"
			}
			_ = out.Encode(collab.GiteaBindingView{BindingID: &id, Repository: &repo, Status: "connected",
				AvailableRepositories: []string{"org/available"}, OwnedRepositories: true})
		case "GET /api/account/gitea/repositories":
			panel.owned.Add(1)
			_ = out.Encode(collab.GiteaOwnedRepositories{Linked: true, Repositories: []collab.GiteaRepositoryOption{{Repository: "me/chosen", RepositoryID: 73}}})
		case "POST /api/cmd":
			var command struct {
				Type           string
				IdempotencyKey string
				Payload        collab.SetGiteaBindingPayload
			}
			if json.NewDecoder(req.Body).Decode(&command) != nil || command.Type != "project.gitea.set" || command.IdempotencyKey == "" {
				t.Error("invalid binding command")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			panel.cmds.Add(1)
			panel.writes <- command.Payload
			if panel.changed.Load() {
				w.WriteHeader(http.StatusConflict)
				_ = out.Encode(map[string]string{"code": "VERSION_CONFLICT"})
				return
			}
			panel.saved.Store(true)
			_ = out.Encode(collab.CommandReceipt{OK: true})
		default:
			t.Errorf("unexpected panel request: %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	session, err := collab.LoginPassword(t.Context(), server.URL, "", "test", "unused", collab.ClientOptions{Transport: server.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Client.Close)
	a.collab.native.session = session
	s.binding.Scope = centerKey(session, s.project)
	s.view.Teams[0].Owner, team.Owner = "other-desk", "other-desk"
	a.cv.page = s.chatRoute(team)
	return a, s, team, posts, panel
}

type centerRepoManagePanel struct {
	project  string
	writes   chan collab.SetGiteaBindingPayload
	bindings atomic.Int32
	owned    atomic.Int32
	cmds     atomic.Int32
	changed  atomic.Bool
	saved    atomic.Bool
}

func centerRepoManageView(a *App, s *centerState, team centerTeam, project string) *ui.Tester {
	p := theme.Dark()
	return ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Gap(8).Children(func() {
			centerControls{c: c, p: p, s: s}.teamRepo(a, team, project)
		})
	}, 340, 580)
}

func TestCollabCenterRepoManageRequiresProjectOwnerAndConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name, notice     string
		denied, archived bool
	}{
		{name: "project-owner"},
		{name: "not-project-owner", notice: "Only the CollabPanel project owner can manage its Gitea binding.", denied: true},
		{name: "newly-archived", notice: "Archived projects cannot change their Gitea binding.", archived: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, s, team, posts, panel := centerRepoManageFixture(t, tc.denied, tc.archived)
			view := centerRepoManageView(a, s, team, panel.project)
			centerPickerClick(t, view, "Gitea repository")
			centerPickerAwait(t, posts)()
			view.Frame()
			if tc.notice != "" {
				if !view.HasText(tc.notice) {
					t.Fatal(view.Texts())
				}
				if panel.bindings.Load() != 0 || panel.owned.Load() != 0 || panel.cmds.Load() != 0 || view.HasText("Unbind repository") || view.HasText("me/chosen") {
					t.Fatal("nonowner or newly archived project exposed repository binding management")
				}
				return
			}
			centerPickerClick(t, view, "me/chosen")
			if _, ok := view.Find("Change the Gitea binding for Other Project from org/old to me/chosen? This affects everyone who uses the project, not just this team."); !ok {
				t.Fatal(view.Texts())
			}
			centerPickerClick(t, view, "Cancel")
			if panel.cmds.Load() != 0 {
				t.Fatal("opening, choosing or canceling sent a write")
			}
			centerPickerClick(t, view, "me/chosen")
			centerPickerClick(t, view, "Confirm binding change")
			got := centerPickerAwait(t, panel.writes)
			if got.ProjectID != panel.project || got.ExpectedBindingID == nil || *got.ExpectedBindingID != "binding-1" ||
				got.Repository == nil || *got.Repository != "me/chosen" || got.RepositoryID == nil || *got.RepositoryID != 73 {
				t.Fatalf("confirmation did not write the chosen owned repository against the shown project and binding: %+v", got)
			}
			centerPickerAwait(t, posts)()
			centerPickerAwait(t, posts)()
			view.Frame()
			if !view.HasText("me/chosen · Connected") || panel.cmds.Load() != 1 {
				t.Fatal("successful change did not display the newly read repository binding", view.Texts())
			}
		})
	}
}

func TestCollabCenterRepoManageStaleConfirmation(t *testing.T) {
	a, s, team, posts, panel := centerRepoManageFixture(t, false, false)
	view := centerRepoManageView(a, s, team, panel.project)
	centerPickerClick(t, view, "Gitea repository")
	centerPickerAwait(t, posts)()
	centerPickerClick(t, view, "Unbind repository")
	panel.changed.Store(true)
	centerPickerClick(t, view, "Confirm binding change")
	got := centerPickerAwait(t, panel.writes)
	if got.ExpectedBindingID == nil || *got.ExpectedBindingID != "binding-1" || got.Repository != nil {
		t.Fatalf("stale confirmation did not carry the shown binding ID and explicit unbind: %+v", got)
	}
	centerPickerAwait(t, posts)()
	centerPickerAwait(t, posts)()
	view.Frame()
	if _, ok := view.Find("org/remote · Connected"); !ok || panel.cmds.Load() != 1 {
		t.Fatal("a conflict must display the fresh binding without replaying the write", view.Texts())
	}
	centerPickerClick(t, view, "org/available")
	e := s.resources.repoManage.edit
	originalPage := a.cv.page
	a.cv.page = "/other-chat"
	a.centerRepoSave(s, e)
	a.cv.page = originalPage
	a.collab.native.gen++
	a.centerRepoSave(s, e)
	a.collab.native.gen--
	s.view.Teams[0].Projects = []string{s.project}
	a.centerRepoSave(s, e)
	if e.busy || panel.cmds.Load() != 1 {
		t.Fatal("confirmation survived the chat, actor or bound-project scope changing")
	}
}

func TestCollabCenterRepoManageOptionsExcludeCurrentAndPreferProjectGrant(t *testing.T) {
	current := "org/current"
	binding := &collab.GiteaBindingView{Repository: &current, Status: "connected", AvailableRepositories: []string{current}}
	owned := []collab.GiteaRepositoryOption{{Repository: "ORG/current", RepositoryID: 3}}
	if got := centerRepoOptions(binding, owned); len(got) != 0 {
		t.Fatalf("the current repository is not a replacement option: %+v", got)
	}
	binding.AvailableRepositories = append(binding.AvailableRepositories, "org/shared")
	owned = append(owned, collab.GiteaRepositoryOption{Repository: "org/Shared", RepositoryID: 4})
	if got := centerRepoOptions(binding, owned); len(got) != 1 || got[0].Repository != "org/shared" || got[0].RepositoryID != 0 {
		t.Fatalf("the shared repository must use the project grant only: %+v", got)
	}
}

package app

import (
	"context"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"strconv"
	"strings"
	"time"
)

type centerDetail struct {
	item          centerResource
	busy, editing bool
	status, text  string
	guard         func(context.Context) error
}

func centerKind(k string) string {
	switch k {
	case "project":
		return centerL("refProject", "Project")
	case "node":
		return centerL("refNode", "Task")
	case "knowledge":
		return centerL("refKnowledge", "Knowledge")
	case "file":
		return centerL("refFile", "File")
	case "message":
		return centerL("refMessage", "Message")
	case "folder":
		return centerL("refFolder", "Folder")
	case "commit":
		return centerL("refCommit", "Commit")
	case "member":
		return centerL("refMember", "Member")
	case "everyone":
		return centerL("everyone", "@everyone")
	case "bot":
		return centerL("refBotKind", "Bot")
	case "lines":
		return centerL("refLines", "Lines")
	case "pr":
		return centerL("refPR", "Pull request")
	case "issue":
		return centerL("refIssue", "Issue")
	case "code":
		return centerL("codeRefs", "Code")
	}
	return k
}
func centerRefName(x centerRef) string {
	label := x.Title
	if label == "" {
		label = x.ID
		if x.Path != "" {
			label = x.Path
		}
		if x.Kind == "pr" || x.Kind == "issue" || x.Kind == "message" {
			label = "#" + x.ID
		}
		if x.Repo != "" {
			label = x.Repo + " · " + label
		}
		if x.Kind == "lines" {
			label += ":" + strconv.Itoa(x.Start) + "–" + strconv.Itoa(x.End)
		}
	}
	label = strings.TrimSpace(centerKind(x.Kind) + " · " + label)
	label = strings.TrimSuffix(label, " ·")
	for i := range label {
		if i >= 86 {
			return label[:i] + "…"
		}
	}
	return label
}
func (v centerControls) resourceCard(a *App, t centerTeam, x centerRef, key string) {
	c, p := v.c, v.p
	if x.Kind == "member" {
		x.Title = "@" + v.device(x.Device)
	}
	b := ui.ButtonBase(c.Key("ref-"+key)).Label(centerRefName(x)).MaxWidth(300).Padding(8, 12).Radius(9).Border(1, p.Border).Background(p.Background)
	b.Children(func() {
		ui.Column(c).MinWidth(0).Gap(3).Children(func() {
			ui.Text(c, centerRefName(x)).FontSize(13).FontWeight(600).TextColor(p.Foreground).MaxLines(2).Ellipsis("…")
			label := a.roomProjectName(x.Project)
			if x.Version != "" {
				label += " · " + shortHash(x.Version)
			}
			d6Xs(c, p, label).MaxLines(1).Ellipsis("…")
		})
	})
	if b.Clicked() {
		a.openCenterDetail(v.s, t, x)
	}
}
func (a *App) openCenterDetail(s *centerState, t centerTeam, x centerRef) {
	if !a.centerCurrent(s, t) {
		return
	}
	d := &centerDetail{busy: true}
	s.closeTeamManagement()
	s.resources.detail = d
	r, scope := a.centerReader(s, t), s.resources.ctx
	go func() {
		ctx, cancel := context.WithTimeout(scope, 18*time.Second)
		defer cancel()
		item, err := r.resolve(ctx, x, false)
		a.update(func() {
			if !a.centerCurrent(s, t) || s.resources.detail != d {
				return
			}
			d.busy = false
			if err != nil {
				d.status = centerUnavailable()
				return
			}
			d.item = item
		})
	}()
}
func (a *App) centerReviewDraft(s *centerState, t centerTeam, x centerRef, text string, guard func(context.Context) error) {
	if !a.centerCurrent(s, t) {
		return
	}
	s.closeTeamManagement()
	s.resources.detail = &centerDetail{item: centerResource{Ref: x, Title: centerRefName(x)}, editing: true, text: text, guard: guard}
}
func (r centerReader) publishComment(ctx context.Context, x centerRef, text string, guard func(context.Context) error) error {
	if guard != nil {
		if err := guard(ctx); err != nil {
			return err
		}
	}
	item, err := r.resolve(ctx, x, false)
	if err != nil {
		return err
	}
	switch x.Kind {
	case "node":
		if !item.CanComment || x.Version == "" {
			return errCenterResource
		}
		var receipt collab.CommandReceipt
		err = r.client.ExecuteCommand(ctx, "task.comment.add", qwPaUUID(), map[string]any{"projectId": x.Project, "nodeId": x.ID, "body": text, "expectedVersion": x.Version}, "", &receipt)
		if err != nil {
			return err
		}
		if !receipt.OK {
			return errCenterResource
		}
		return nil
	case "pr":
		if x.Provider == "gitea" {
			return r.postReview(ctx, x, text)
		}
	}
	return errCenterResource
}
func (v centerControls) projectBindings(a *App, t centerTeam) {
	s, c, p := v.s, v.c, v.p
	centerHeading(c, p, centerL("boundProjects", "Team projects"))
	centerHint(c, p, centerL("bindingHelp", "Linking a project does not grant access. Repositories follow the project configuration."))
	row := func(id string) {
		centerDivider(c, p, "sep-"+id)
		centerHeading(c, p, a.roomProjectName(id))
		bound := t.bound(s.project, id)
		if id == t.defaultProject(s.project) {
			centerHint(c, p, centerL("currentProject", "Default"))
		}
		if bound {
			v.teamRepo(a, t, id)
		}
		if t.Owner != s.view.Device {
			return
		}
		q := centerCommand{Team: t.ID, Target: id}
		if !bound {
			if v.button("bind-"+id, centerL("bindProject", "Link project"), btnOutline, false) {
				q.Op = "bindProject"
				v.do(q)
			}
			return
		}
		if id != t.defaultProject(s.project) && v.button("default-"+id, centerL("defaultProject", "Make default"), btnOutline, false) {
			q.Op = "defaultProject"
			v.do(q)
		}
		if id != s.project {
			q.Op = "unbindProject"
			v.confirm("unlink-"+id, centerL("unbindProject", "Unlink"), centerL("unlinkHelp", "References to this project will no longer open in this team."), q)
		}
	}
	for _, id := range t.projects(s.project) {
		row(id)
	}
	if t.Owner == s.view.Device {
		for _, pr := range a.collab.native.projects {
			if pr.ArchivedAt == nil && !t.bound(s.project, pr.ProjectID) {
				row(pr.ProjectID)
			}
		}
	}
}
func (v centerControls) resourcePanel(a *App, t centerTeam) {
	s, c, p := v.s, v.c, v.p
	u := &s.resources
	if u.bindings {
		v.teamManagement(a, t)
		return
	}
	if centerButton(c, p, "close-details", centerL("refClose", "Close details"), btnGhost, false) {
		u.detail = nil
		return
	}
	d := u.detail
	if d == nil {
		return
	}
	if d.busy {
		centerHint(c, p, centerL("refLoading", "Checking access…"))
		return
	}
	if d.status != "" {
		centerHint(c, p, d.status)
	}
	item := d.item
	x := item.Ref
	if x.Kind == "" {
		return
	}
	centerHeading(c, p, item.Title)
	centerHint(c, p, a.roomProjectName(x.Project)+" · "+centerRefName(x))
	if x.Version != "" {
		centerHint(c, p, x.Version)
	}
	if d.editing {
		if d.guard != nil && x.Kind == "pr" {
			centerHint(c, p, centerL("refPublicPR", "This PR is public. Confirm only if you authorize everyone to read this draft, including any project details it contains."))
		} else {
			centerHint(c, p, centerL("refTarget", "Publish as your signed-in account. This comment will be visible outside the team."))
		}
		ui.TextAreaBase(c.Key("review-text"), &d.text).Label(centerL("refComment", "Comment")).MinHeight(150).FillWidth().TextColor(p.Foreground).Padding(8).Border(1, p.Border)
		text := strings.TrimSpace(d.text)
		if v.button("publish-review", centerL("refConfirm", "Confirm publication"), btnPrimary, text == "") {
			d.busy = true
			r, ctx, guard := a.centerReader(s, t), u.ctx, d.guard
			go func() {
				deadline, cancel := context.WithTimeout(ctx, 45*time.Second)
				defer cancel()
				err := r.publishComment(deadline, x, text, guard)
				a.update(func() {
					if a.centerCurrent(s, t) && u.detail == d {
						d.busy = false
						d.editing = false
						d.status = centerL("refPublished", "Comment published.")
						if err != nil {
							d.status = centerL("refFailed", "Publication was not confirmed. Check the destination before trying again.")
						}
					}
				})
			}()
		}
		return
	}
	ui.Row(c).FillWidth().Gap(4).Wrap().Children(func() {
		add := centerButton(c, p, "insert", centerL("refAdd", "Add to message"), btnOutline, false)
		ask := x.Kind != "bot" && x.Kind != "member" && x.Kind != "everyone" && centerButton(c, p, "ask", centerL("refBot", "Ask a Bot"), btnOutline, false)
		if add || ask {
			x.Title = item.Title
			if a.addCenterRefs(s, t, x) {
				u.detail = nil
				if ask {
					a.centerOpenPicker(s, t, "bot", "")
				}
			} else {
				d.status = centerL("refRejected", "Cannot add this reference. Check the project, duplicates and the 16-reference limit.")
			}
			return
		}
		if (x.Kind == "node" && item.CanComment || x.Kind == "pr" && x.Provider == "gitea") && centerButton(c, p, "review", centerL("refReview", "Write a comment"), btnOutline, false) {
			d.editing = true
			return
		}
		if x.Repo != "" && x.Version != "" && (x.Kind == "code" || x.Kind == "lines" || x.Kind == "folder") && centerButton(c, p, "local-path", centerL("refLocal", "Show in local workspace"), btnGhost, false) {
			r, scope := a.centerReader(s, t), u.ctx
			d.busy = true
			go func() {
				ctx, cancel := context.WithTimeout(scope, 15*time.Second)
				defer cancel()
				path, err := r.repoLocalPath(ctx, x, "")
				a.update(func() {
					if a.centerCurrent(s, t) && u.detail == d {
						d.busy = false
						if err != nil || path == "" {
							d.status = centerUnavailable()
							return
						}
						mygo.Shell.ShowItemInFolder(path)
					}
				})
			}()
		}
		if item.URL != "" && webURL(item.URL) && centerButton(c, p, "external", centerL("refBrowser", "Open in browser"), btnGhost, false) {
			openExternalWeb(item.URL)
		}
		if (x.Kind == "file" || x.Kind == "knowledge") && !strings.HasSuffix(item.Title, "/") && (x.Path == "" || len(item.Children) == 0) && centerButton(c, p, "download", centerL("refSave", "Save attachment"), btnGhost, false) {
			r, scope := a.centerReader(s, t), u.ctx
			d.busy = true
			go func() {
				ctx, cancel := context.WithTimeout(scope, 20*time.Second)
				defer cancel()
				path, err := r.saveResource(ctx, x)
				a.update(func() {
					if a.centerCurrent(s, t) && u.detail == d {
						d.busy = false
						if err != nil {
							d.status = centerL("saveFailed", "Could not save this file.")
							return
						}
						d.status = centerL("savedFile", "Saved in Downloads/Alma-Collab.")
						mygo.Shell.ShowItemInFolder(path)
					}
				})
			}()
		}
		task, tab, label := item.Task, "overview", centerL("openPanel", "Open CollabPanel")
		if x.Kind == "node" {
			task = x.ID
		}
		if task != "" {
			tab, label = "tasks", centerL("refTask", "Open task")
		} else if x.Kind == "knowledge" {
			tab = "knowledge"
		}
		if (task != "" || x.Kind == "knowledge" || x.Kind == "project") && centerButton(c, p, "jump", label, btnGhost, false) {
			a.collab.shown = true
			a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: x.Project, Tab: tab, TaskID: task, Filter: "active", DeadlineFilter: "all"})
			u.detail = nil
		}
		if x.Kind == "pr" && x.Provider == "gitea" && item.URL != "" && centerButton(c, p, "native", centerL("refNative", "Open code review"), btnGhost, false) {
			a.collab.shown = true
			a.collabOpenNativeCode(x.Project, task, item.TaskVersion, item.URL)
			if f := a.collab.links.flow; f != nil && f.code != nil && f.code.url == item.URL {
				f.code.teamPull = &x
			}
			u.detail = nil
		}
	})
	for i, child := range item.Children {
		v.resourceCard(a, t, child, "child-"+strconv.Itoa(i))
	}
	if item.Body != "" {
		ui.Text(c, item.Body).FontSize(13).TextColor(p.Foreground).FillWidth().Wrap().Selectable()
	}
}

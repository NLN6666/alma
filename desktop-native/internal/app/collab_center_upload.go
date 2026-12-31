package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type centerUpload struct{ draft *centerUploadDraft }

type centerUploadDraft struct {
	busy, attached bool
	groups         []centerLocalGroup
	included       [][]bool
	skipped        int
	projects       []collab.ProjectSummary
	project, query string
	tasks          []centerRef
	target         centerUploadTarget
	plan           *centerUploadPlan
	refs           []centerRef
	result         error
	previewKey     string
	previewText    string
}

func (a *App) centerBeginUpload(s *centerState, t centerTeam, pick func() ([]string, error)) bool {
	if webBuild || !a.centerCurrent(s, t) || s.resources.upload.draft != nil {
		return false
	}
	r := a.centerReader(s, t)
	if r.client == nil {
		return false
	}
	ctx := s.resources.ctx
	d := &centerUploadDraft{busy: true}
	s.resources.upload.draft = d
	go func() {
		paths, err := pick()
		var groups []centerLocalGroup
		var skipped int
		var projects []collab.ProjectSummary
		if err == nil && len(paths) > 0 {
			groups, skipped, err = centerScanUpload(ctx, paths)
			centerSortUpload(groups)
			if err == nil && len(groups) > 0 {
				projects, err = r.client.ListProjects(ctx)
				if err != nil {
					err = centerUploadError(err)
				}
			}
		}
		a.update(func() {
			if !centerUploadResultCurrent(s, d, ctx) {
				return
			}
			d.busy, d.result = false, err
			if err == nil && len(paths) == 0 {
				s.resources.upload.draft = nil
				return
			}
			d.groups, d.skipped = groups, skipped
			d.included = make([][]bool, len(groups))
			for i, group := range groups {
				d.included[i] = make([]bool, len(group.files))
				for j := range group.files {
					d.included[i][j] = true
				}
			}
			var defaultProject string
			d.projects, defaultProject = centerUploadProjects(s.project, t, projects)
			if defaultProject != "" {
				a.centerUploadTasks(s, t, d, defaultProject)
			}
		})
	}()
	return true
}

func (a *App) centerUploadCurrent(s *centerState, t centerTeam, d *centerUploadDraft) bool {
	return s.resources.upload.draft == d && a.centerCurrent(s, t)
}

func centerUploadResultCurrent(s *centerState, d *centerUploadDraft, ctx context.Context) bool {
	return s.resources.upload.draft == d && s.resources.ctx == ctx && ctx.Err() == nil
}

func centerUploadProjects(home string, team centerTeam, projects []collab.ProjectSummary) ([]collab.ProjectSummary, string) {
	var choices []collab.ProjectSummary
	var target string
	for _, project := range projects {
		if project.ArchivedAt == nil && team.bound(home, project.ProjectID) {
			choices = append(choices, project)
			if project.ProjectID == team.defaultProject(home) {
				target = project.ProjectID
			}
		}
	}
	if len(choices) == 1 {
		target = choices[0].ProjectID
	}
	return choices, target
}

func (a *App) centerPickLocal(s *centerState, t centerTeam, folder bool) {
	if a.win != nil {
		win := a.win
		a.centerBeginUpload(s, t, func() ([]string, error) {
			return mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: win, Directory: folder, Multiple: !folder})
		})
	}
}

func (a *App) centerDrop(s *centerState, t centerTeam, paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	return a.centerBeginUpload(s, t, func() ([]string, error) { return paths, nil })
}

func (a *App) centerUploadTasks(s *centerState, t centerTeam, d *centerUploadDraft, project string) {
	if !a.centerUploadCurrent(s, t, d) || d.busy || d.plan != nil || !t.bound(s.project, project) {
		return
	}
	if d.project != project {
		d.query = ""
	}
	d.project, d.tasks, d.target, d.busy, d.result = project, nil, centerUploadTarget{}, true, nil
	r, ctx, query := a.centerReader(s, t), s.resources.ctx, strings.TrimSpace(d.query)
	go func() {
		tasks, err := r.catalog(ctx, project, "node", query)
		a.update(func() {
			if !centerUploadResultCurrent(s, d, ctx) {
				return
			}
			d.busy = false
			if err != nil {
				d.result = errCenterUploadDenied
				return
			}
			for _, task := range tasks {
				if task.Project == project && task.Kind == "node" && validLinkID.MatchString(task.ID) {
					d.tasks = append(d.tasks, task)
				}
			}
		})
	}()
}

func (a *App) centerUploadSelect(s *centerState, t centerTeam, d *centerUploadDraft, task centerRef) {
	if !a.centerUploadCurrent(s, t, d) || d.busy || d.plan != nil || task.Project != d.project || !t.bound(s.project, d.project) {
		return
	}
	d.target, d.busy, d.result = centerUploadTarget{}, true, nil
	r, ctx := a.centerReader(s, t), s.resources.ctx
	go func() {
		detail, err := r.client.TaskDetail(ctx, task.Project, task.ID, nil)
		a.update(func() {
			if !centerUploadResultCurrent(s, d, ctx) {
				return
			}
			d.busy = false
			if err != nil || !centerCanUpload(detail, task.Project, task.ID) {
				d.result = errCenterUploadDenied
				return
			}
			d.target = centerUploadTarget{project: task.Project, task: task.ID, title: detail.Task.Title,
				version: detail.Task.Version, limited: detail.Task.AccessLimited}
		})
	}()
}

func (d *centerUploadDraft) selection() (count, attachments int, size int64) {
	for i, group := range d.groups {
		var any bool
		for j, file := range group.files {
			if d.included[i][j] {
				count++
				size += int64(len(file.data))
				any = true
			}
		}
		if any {
			attachments++
		}
	}
	return count, attachments, size
}

func (d *centerUploadDraft) approvedFiles() []centerLocalGroup {
	var groups []centerLocalGroup
	for i, group := range d.groups {
		var files []centerLocalFile
		for j, file := range group.files {
			if d.included[i][j] {
				files = append(files, file)
			}
		}
		if len(files) != 0 {
			groups = append(groups, centerLocalGroup{name: group.name, folder: group.folder, files: files})
		}
	}
	return groups
}

func (a *App) centerUploadApprove(s *centerState, t centerTeam, d *centerUploadDraft) {
	if !a.centerUploadCurrent(s, t, d) || d.busy || len(d.refs) > 0 ||
		!t.bound(s.project, d.target.project) || !validLinkID.MatchString(d.target.task) {
		return
	}
	r, ctx := a.centerReader(s, t), s.resources.ctx
	plan := d.plan
	var groups []centerLocalGroup
	if plan == nil {
		_, count, _ := d.selection()
		if count == 0 || count+len(s.draft(t).refs) > 16 {
			return
		}
		groups = d.approvedFiles()
	} else if d.result != errCenterUploadRetry {
		return
	}
	target, body := d.target, centerL("uploadComment", "Files shared from Alma.")
	d.busy, d.result = true, nil
	go func() {
		var refs []centerRef
		var err error
		if plan == nil {
			plan, err = centerBuildUploadPlan(ctx, target, body, groups)
			if err == nil {
				plan.checkScope = func(ctx context.Context) error { return r.centerUploadScope(ctx, target.project) }
			}
		}
		if err == nil {
			refs, err = plan.publish(ctx, r.client)
		}
		a.update(func() {
			if !centerUploadResultCurrent(s, d, ctx) {
				return
			}
			d.busy, d.plan, d.result, d.refs = false, plan, err, refs
			if len(refs) != 0 {
				d.plan, d.groups, d.included = nil, nil, nil
				d.previewKey, d.previewText = "", ""
				a.centerUploadAttach(s, t, d)
			}
		})
	}()
}

func (r centerReader) centerUploadScope(ctx context.Context, project string) error {
	q := r.proof
	q.Op, q.Team, q.Generation = "sync", r.team.ID, r.team.Generation
	q.After = max(r.team.Start, r.team.Last)
	v, err := centerExchange(ctx, r.client, r.home, q)
	if err != nil {
		return centerUploadError(err)
	}
	t, ok := v.team(q.Team)
	if !v.Resources || !ok || !t.bound(r.home, project) {
		return errCenterUploadDenied
	}
	return nil
}

func (a *App) centerUploadAttach(s *centerState, t centerTeam, d *centerUploadDraft) {
	if !a.centerUploadCurrent(s, t, d) || len(d.refs) == 0 {
		return
	}
	var missing []centerRef
	for _, ref := range d.refs {
		found := false
		for _, already := range s.draft(t).refs {
			if centerSameRef(already, ref) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, ref)
		}
	}
	d.attached = len(missing) == 0 || a.addCenterRefs(s, t, missing...)
}

func centerUploadStatus(err error) string {
	switch {
	case errors.Is(err, errCenterUploadLimit):
		return centerL("uploadLimit", "Choose a smaller selection: up to 10 attachments, 256 files and 50 MiB in total.")
	case errors.Is(err, errCenterUploadCollision):
		return centerL("uploadCollision", "Selected folder paths differ only in case. Deselect the conflicting entries.")
	case errors.Is(err, errCenterUploadDenied):
		return centerL("uploadDenied", "This task is unavailable or does not allow you to publish these files.")
	case errors.Is(err, errCenterUploadStale):
		return centerL("uploadStale", "The task changed. Close this preview and check the destination before publishing again.")
	case errors.Is(err, errCenterUploadRetry):
		return centerL("uploadRetryStatus", "Alma could not confirm the request. Retry the same request to avoid publishing twice.")
	default:
		return centerL("uploadReadFailure", "Alma could not read the selection safely. Choose the files again.")
	}
}

func centerUploadBytesLabel(size int64) string {
	return centerL("uploadSize", "{{size}} MiB", "size", fmt.Sprintf("%.2f", float64(size)/(1<<20)))
}

func (d *centerUploadDraft) togglePreview(key string, data []byte) {
	if d.previewKey == key {
		d.previewKey, d.previewText = "", ""
		return
	}
	d.previewKey = key
	cut := min(len(data), 8192)
	for cut < len(data) && cut > 0 && !utf8.RuneStart(data[cut]) {
		cut--
	}
	if cut == 0 || !utf8.Valid(data[:cut]) || bytes.IndexByte(data[:cut], 0) >= 0 {
		d.previewText = centerL("uploadNoTextPreview", "No text preview for this file.")
		return
	}
	d.previewText = string(data[:cut])
	if cut < len(data) {
		d.previewText += "\n" + centerL("uploadPreviewTruncated", "Preview truncated.")
	}
}

func (a *App) centerUploadUI(c *ui.Context, p *theme.Palette, s *centerState, t centerTeam) {
	d := s.resources.upload.draft
	if webBuild || d == nil {
		return
	}
	ui.Column(c.Key("center-upload")).FillWidth().Shrink(0).Gap(6).Padding(8).Radius(8).Border(1, p.Border).Children(func() {
		centerHeading(c, p, centerL("uploadTitle", "Review local files"))
		if d.result != nil {
			centerHint(c, p, centerUploadStatus(d.result))
		}
		if d.busy {
			centerHint(c, p, centerL("uploadWorking", "Working…"))
		}
		if len(d.refs) > 0 {
			if d.attached {
				centerHint(c, p, centerL("uploadDone", "Published on the task and added to your draft. The team message has not been sent."))
			} else {
				centerHint(c, p, centerL("uploadDoneWithoutRefs", "Published on the task. Free space in your draft to add the references."))
				if centerButton(c, p, "upload-add-refs", centerL("uploadAddRefs", "Add references"), btnPrimary, false) {
					a.centerUploadAttach(s, t, d)
				}
			}
		} else if len(d.groups) > 0 {
			a.centerUploadPreview(c, p, s, t, d)
		} else if !d.busy && d.result == nil {
			centerHint(c, p, centerL("uploadNoFiles", "No eligible files in this selection. Hidden, private, linked and unsupported files are excluded."))
		}
		if centerButton(c, p, "upload-close", centerL("uploadClose", "Close"), btnGhost, d.busy) {
			s.resources.upload.draft = nil
		}
	})
}

func (a *App) centerUploadPreview(c *ui.Context, p *theme.Palette, s *centerState, t centerTeam, d *centerUploadDraft) {
	count, attachments, size := d.selection()
	locked := d.busy || d.plan != nil
	if d.skipped > 0 {
		centerHint(c, p, centerL("uploadExcluded", "Skipped {{count}} hidden, private, linked, duplicate or unsupported entries.", "count", strconv.Itoa(d.skipped)))
	}
	ui.Scroll(c.Key("upload-preview-list")).FillWidth().MaxHeight(290).Children(func() {
		ui.Column(c).FillWidth().Gap(6).Children(func() {
			centerHint(c, p, centerL("uploadContentWarning", "Review the selected names and contents. Alma cannot tell whether an ordinary document contains private information."))
			for i, group := range d.groups {
				if group.folder {
					centerHeading(c, p, group.name)
				}
				for j, file := range group.files {
					name := file.name + " · " + centerUploadBytesLabel(int64(len(file.data)))
					key := fmt.Sprintf("upload-file-%d-%d", i, j)
					ui.Row(c.Key(key)).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Checkbox(c.Key("include"), &d.included[i][j], name).Disabled(locked).Grow(1).MinWidth(0)
						if centerButton(c, p, "preview", centerL("uploadPreview", "Preview"), btnGhost, false) {
							d.togglePreview(key, file.data)
						}
					})
					if d.previewKey == key {
						centerHint(c, p, d.previewText)
					}
				}
			}
			if d.plan == nil {
				centerHeading(c, p, centerL("uploadProject", "Destination project"))
				if len(d.projects) == 0 && !d.busy {
					centerHint(c, p, centerL("uploadNoProjects", "No accessible active project is bound to this team."))
				}
				for _, project := range d.projects {
					if centerButton(c, p, "upload-project-"+project.ProjectID, project.Name, btnOutline, locked || project.ProjectID == d.project) {
						a.centerUploadTasks(s, t, d, project.ProjectID)
					}
				}
				if d.project != "" {
					centerHeading(c, p, centerL("uploadTask", "Destination task"))
					ui.Row(c.Key("upload-task-search-row")).FillWidth().Gap(6).Children(func() {
						label := centerL("uploadTaskSearch", "Search tasks")
						ui.SearchField(c.Key("upload-task-query"), &d.query).Placeholder(label).Label(label).Grow(1).MinWidth(0).Disabled(locked)
						if centerButton(c, p, "upload-task-search", label, btnOutline, locked) {
							a.centerUploadTasks(s, t, d, d.project)
						}
					})
					if len(d.tasks) == 0 && !d.busy && d.result == nil {
						centerHint(c, p, centerL("uploadNoTasks", "No matching tasks you can read."))
					}
					for _, task := range d.tasks {
						if centerButton(c, p, "upload-task-"+task.ID, task.Title, btnOutline, locked || task.ID == d.target.task) {
							a.centerUploadSelect(s, t, d, task)
							break
						}
					}
				}
			}
		})
	})
	centerHint(c, p, centerL("uploadSelected", "{{count}} files selected · {{size}} · {{attachments}} project attachments", "count", strconv.Itoa(count), "size", centerUploadBytesLabel(size), "attachments", strconv.Itoa(attachments)))
	if d.target.task == "" {
		return
	}
	centerHint(c, p, centerL("uploadDestination", "Publish to {{project}} / {{task}}", "project", a.roomProjectName(d.target.project), "task", d.target.title))
	centerHint(c, p, centerL("uploadVisibility", "Files are published in a task comment. Anyone who can view the task can read them, even if they are not in this team."))
	if d.plan != nil {
		if d.result == errCenterUploadRetry && centerButton(c, p, "upload-retry", centerL("uploadRetry", "Retry the same publication"), btnPrimary, d.busy) {
			a.centerUploadApprove(s, t, d)
		}
		return
	}
	full := attachments+len(s.draft(t).refs) > 16
	if full {
		centerHint(c, p, centerL("uploadDraftFull", "Remove some draft references or select fewer attachments."))
	}
	if centerButton(c, p, "upload-approve", centerL("uploadApprove", "Approve and publish files"), btnPrimary, d.busy || count == 0 || full) {
		a.centerUploadApprove(s, t, d)
	}
}

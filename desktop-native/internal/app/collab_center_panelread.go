package app

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

const (
	centerPanelBodyLimit    = 24 << 10
	centerPanelCatalogLimit = 80
)

var centerPanelUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func centerPanelID(id string) bool {
	return id != "00000000-0000-0000-0000-000000000000" && centerPanelUUID.MatchString(id)
}

type centerWorkspaceRead struct {
	User      string `json:"user"`
	Project   string `json:"project"`
	LocalOnly bool   `json:"localOnly"`
	Op        string `json:"op"`
	Task      string `json:"task,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
	FileID    string `json:"fileId,omitempty"`
}

func (r centerReader) panelReadable(ctx context.Context, project string) bool {
	return ctx.Err() == nil && centerPanelID(project) && r.team.bound(r.home, project) && r.client != nil && r.client.HasSession()
}

func (r centerReader) panelWorkspace(ctx context.Context, q centerWorkspaceRead, out any) error {
	if !r.panelReadable(ctx, q.Project) || !centerPanelID(r.user) {
		return errCenterResource
	}
	q.User, q.LocalOnly = r.user, r.localModel
	raw, err := r.client.WorkspaceAgent(ctx, q, func() bool { return r.panelReadable(ctx, q.Project) })
	if err != nil || ctx.Err() != nil || len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, out) != nil {
		return errCenterResource
	}
	return nil
}

// Policy is a server decision. Local model capability is set by the caller
// only after verifying the model transport, never read from a team reference.
func (r centerReader) checkProjectAI(ctx context.Context, project string) error {
	var policy struct {
		Level     string `json:"level"`
		LocalOnly *bool  `json:"localOnly"`
	}
	if r.panelWorkspace(ctx, centerWorkspaceRead{Project: project, Op: "policy"}, &policy) != nil ||
		policy.Level != "public" || policy.LocalOnly == nil || *policy.LocalOnly && !r.localModel {
		return errCenterResource
	}
	return nil
}

func (r centerReader) panelSnapshot(ctx context.Context, project string, ai bool) (collab.ProjectSnapshot, error) {
	var snapshot collab.ProjectSnapshot
	var err error
	if ai {
		err = r.panelWorkspace(ctx, centerWorkspaceRead{Project: project, Op: "project"}, &snapshot)
	} else {
		snapshot, err = r.client.Snapshot(ctx, project)
	}
	if err != nil || snapshot.ProjectID != project || snapshot.Name == "" {
		return collab.ProjectSnapshot{}, errCenterResource
	}
	return snapshot, nil
}

func (r centerReader) panelDescription(ctx context.Context, project string, ai bool) (collab.ProjectDescriptionView, error) {
	if !ai {
		return r.client.ProjectDescription(ctx, project)
	}
	var d collab.ProjectDescriptionView
	err := r.panelWorkspace(ctx, centerWorkspaceRead{Project: project, Op: "description"}, &d)
	return d, err
}

func (r centerReader) panelKnowledge(ctx context.Context, project, cursor string, ai bool) (collab.ProjectKnowledge, error) {
	if !ai {
		return r.client.ProjectKnowledge(ctx, project, cursor)
	}
	var page collab.ProjectKnowledge
	err := r.panelWorkspace(ctx, centerWorkspaceRead{Project: project, Op: "knowledge", Cursor: cursor}, &page)
	return page, err
}

func (r centerReader) panelWalkKnowledge(ctx context.Context, project string, ai bool, visit func(collab.KnowledgeFile) bool) error {
	return r.panelWalkKnowledgePages(ctx, project, ai, 0, visit)
}

func (r centerReader) panelWalkKnowledgePages(ctx context.Context, project string, ai bool, limit int, visit func(collab.KnowledgeFile) bool) error {
	var cursor string
	seen := make(map[string]struct{})
	for n := 0; ctx.Err() == nil; n++ {
		if limit > 0 && n == limit {
			return nil
		}
		page, err := r.panelKnowledge(ctx, project, cursor, ai)
		if err != nil {
			return errCenterResource
		}
		for _, item := range page.Items {
			if centerPanelID(item.File.FileID) && !visit(item) {
				return nil
			}
		}
		if page.NextBefore == nil {
			return nil
		}
		cursor = *page.NextBefore
		if _, duplicate := seen[cursor]; duplicate || !centerPanelID(cursor) {
			return errCenterResource
		}
		seen[cursor] = struct{}{}
	}
	return errCenterResource
}

func (r centerReader) panelWalkProjectAttachments(ctx context.Context, project string, visit func(collab.AttachmentView) bool) error {
	desc, err := r.panelDescription(ctx, project, false)
	if err != nil {
		return errCenterResource
	}
	announcements, err := r.client.ProjectAnnouncements(ctx, project)
	if err != nil {
		return errCenterResource
	}
	for _, file := range desc.Attachments {
		if centerPanelID(file.FileID) && !visit(file) {
			return nil
		}
	}
	for _, announcement := range announcements.Items {
		for _, file := range announcement.Attachments {
			if centerPanelID(file.FileID) && !visit(file) {
				return nil
			}
		}
	}
	return nil
}

func (r centerReader) panelCatalog(ctx context.Context, project, kind, query string) ([]centerRef, error) {
	if !r.panelReadable(ctx, project) {
		return nil, errCenterResource
	}
	query = strings.ToLower(strings.TrimSpace(query))
	var refs []centerRef
	seen := make(map[string]struct{})
	add := func(ref centerRef) bool {
		if len(refs) == centerPanelCatalogLimit {
			return false
		}
		if _, exists := seen[ref.ID]; !exists && (query == "" || strings.Contains(strings.ToLower(ref.Title), query) ||
			strings.Contains(ref.ID, query) || ref.Kind == "project" && strings.Contains(project, query)) {
			seen[ref.ID] = struct{}{}
			refs = append(refs, ref)
		}
		return len(refs) < centerPanelCatalogLimit
	}
	switch kind {
	case "project", "node", "projectChildren":
		s, err := r.panelSnapshot(ctx, project, false)
		if err != nil {
			return nil, errCenterResource
		}
		if kind == "project" {
			add(centerRef{Kind: kind, Project: project, Title: s.Name})
			break
		}
		if kind == "projectChildren" {
			desc, err := r.panelDescription(ctx, project, false)
			if err != nil {
				return nil, errCenterResource
			}
			for _, f := range desc.Attachments {
				if centerPanelID(f.FileID) && !add(centerRef{Kind: "file", Project: project, ID: f.FileID, Title: f.Name}) {
					break
				}
			}
		}
		for _, node := range s.Nodes {
			if centerPanelNodeShareable(node) && !add(centerPanelNodeRef(project, node)) {
				break
			}
		}
	case "file", "knowledge":
		if kind == "file" {
			if err := r.panelWalkProjectAttachments(ctx, project, func(file collab.AttachmentView) bool {
				return add(centerRef{Kind: kind, Project: project, ID: file.FileID, Title: file.Name})
			}); err != nil {
				return nil, errCenterResource
			}
		}
		if len(refs) < centerPanelCatalogLimit {
			if err := r.panelWalkKnowledge(ctx, project, false, func(item collab.KnowledgeFile) bool {
				return add(centerRef{Kind: kind, Project: project, ID: item.File.FileID, Title: item.File.Name})
			}); err != nil {
				return nil, errCenterResource
			}
		}
	default:
		return nil, errCenterResource
	}
	if ctx.Err() != nil {
		return nil, errCenterResource
	}
	return refs, nil
}

func centerPanelNodeShareable(node collab.ProjectTaskView) bool {
	return node.ArchivedAt == nil && node.Version > 0 && centerPanelID(node.ID)
}

func centerPanelNodeRef(project string, node collab.ProjectTaskView) centerRef {
	return centerRef{Kind: "node", Project: project, ID: node.ID, Title: node.Title, Version: strconv.FormatInt(int64(node.Version), 10)}
}

func (r centerReader) panelResource(ctx context.Context, ref centerRef, ai bool) (centerResource, error) {
	if !r.panelReadable(ctx, ref.Project) {
		return centerResource{}, errCenterResource
	}
	ref.Title = ""
	switch ref.Kind {
	case "project":
		if ref.ID == "" && ref.Version == "" {
			return r.panelProject(ctx, ref, ai)
		}
	case "node":
		if centerPanelID(ref.ID) {
			return r.panelNode(ctx, ref, ai)
		}
	case "file", "knowledge":
		if centerPanelID(ref.ID) {
			return r.panelFile(ctx, ref, ai)
		}
	}
	return centerResource{}, errCenterResource
}

func (r centerReader) panelProject(ctx context.Context, ref centerRef, ai bool) (centerResource, error) {
	s, err := r.panelSnapshot(ctx, ref.Project, ai)
	if err != nil {
		return centerResource{}, errCenterResource
	}
	d, err := r.panelDescription(ctx, ref.Project, ai)
	if err != nil || ctx.Err() != nil {
		return centerResource{}, errCenterResource
	}
	ref.Title = s.Name
	out := centerResource{Ref: ref, Title: s.Name}
	var body centerPanelBody
	if s.ArchivedAt != nil {
		body.line(centerL("readArchived", "Archived"))
	}
	body.line(centerL("readProjectProgress", "Tasks completed: {{done}} / {{total}}", "done", s.Progress.EffectiveDone, "total", s.Progress.ActiveTasks))
	body.line(d.Text)
	if !ai {
		for _, m := range s.AssignableMembers {
			body.entry(centerL("refMembers", "Project members"), m.UserName)
		}
	}
	centerPanelAttachments(&out, &body, d.Attachments)
	for _, node := range s.Nodes {
		if len(out.Children) == centerPanelCatalogLimit {
			break
		}
		if centerPanelNodeShareable(node) {
			out.Children = append(out.Children, centerPanelNodeRef(ref.Project, node))
		}
	}
	out.Body = body.String()
	return out, nil
}

func (r centerReader) panelNode(ctx context.Context, ref centerRef, ai bool) (centerResource, error) {
	var d collab.ProjectTaskDetail
	var err error
	if ai {
		err = r.panelWorkspace(ctx, centerWorkspaceRead{Project: ref.Project, Task: ref.ID, Op: "task"}, &d)
	} else {
		d, err = r.client.TaskDetail(ctx, ref.Project, ref.ID, nil)
	}
	if err != nil || d.ProjectID != ref.Project || d.Task.ID != ref.ID || !centerPanelNodeShareable(d.Task) {
		return centerResource{}, errCenterResource
	}
	resolved := centerPanelNodeRef(ref.Project, d.Task)
	if ref.Version != "" && ref.Version != resolved.Version || ai && ref.Version == "" {
		return centerResource{}, errCenterResource
	}
	s, err := r.panelSnapshot(ctx, ref.Project, ai)
	if err != nil || ctx.Err() != nil {
		return centerResource{}, errCenterResource
	}
	byID := make(map[string]collab.ProjectTaskView, len(s.Nodes))
	for _, node := range s.Nodes {
		byID[node.ID] = node
	}
	node, ok := byID[ref.ID]
	if !ok || !centerPanelNodeShareable(node) || node.Version != d.Task.Version {
		return centerResource{}, errCenterResource
	}
	out := centerResource{Ref: resolved, Title: resolved.Title, CanComment: d.Capabilities.CanComment, Task: ref.ID, TaskVersion: resolved.Version,
		limitedTask:         d.Task.AccessLimited || node.AccessLimited,
		privateTaskMaterial: d.CurrentNote != nil || len(d.CurrentAttachments) != 0}
	var body centerPanelBody
	body.entry(centerL("readStatus", "Status"), centerPanelNodeStatus(d.Task))
	for _, id := range d.Task.AssigneeIDs {
		name := cpShortID(id)
		for _, m := range d.Mentionable {
			if m.UserID == id {
				name = m.UserName
				break
			}
		}
		body.entry(centerL("refAssignees", "Assignees"), name)
	}
	addPull := func(pr collab.SubmittedPullRequestView) {
		provider := strings.ToLower(pr.Provider)
		if !pr.Verified || pr.PrNumber <= 0 || pr.Repo == "" || (provider != "gitea" && provider != "github") || len(out.Children) >= centerPanelCatalogLimit {
			return
		}
		x := centerRef{Kind: "pr", Project: ref.Project, ID: strconv.FormatInt(int64(pr.PrNumber), 10), Provider: provider, Repo: pr.Repo}
		for _, child := range out.Children {
			if centerSameRef(child, x) {
				return
			}
		}
		out.Children = append(out.Children, x)
		body.line(centerRefName(x))
		out.privateTaskMaterial = true
	}
	if d.CurrentPullRequest != nil {
		addPull(*d.CurrentPullRequest)
	}
	for _, pr := range d.CurrentPullRequests {
		addPull(pr)
	}
	if d.CurrentNote != nil {
		body.entry(centerL("refDelivery", "Submission"), *d.CurrentNote)
	}
	if d.Task.DueAt != nil {
		body.entry(centerL("readDue", "Due"), *d.Task.DueAt)
	}
	body.entry(centerL("readDeliverable", "Deliverable"), d.Task.Deliverable)
	for _, edge := range s.EffectiveEdges {
		var other, label string
		switch {
		case edge.ToNodeID == ref.ID:
			other, label = edge.FromNodeID, centerL("readDependsOn", "Depends on")
		case edge.FromNodeID == ref.ID:
			other, label = edge.ToNodeID, centerL("readRequiredBy", "Required by")
		}
		if node, found := byID[other]; found && centerPanelID(other) {
			out.privateTaskMaterial = out.privateTaskMaterial || node.AccessLimited
			body.entry(label, node.Title+" ("+centerPanelNodeStatus(node)+"; "+edge.Threshold+")")
		}
	}
	body.line(d.Task.Description)
	for _, item := range d.Task.Checklist {
		mark := "[ ] "
		if item.Checked {
			mark = "[x] "
		}
		body.line(mark + item.Text)
	}
	centerPanelAttachments(&out, &body, d.DescriptionAttachments)
	centerPanelAttachments(&out, &body, d.CurrentAttachments)
	for _, comment := range d.Comments {
		label := centerL("readComment", "Comment") + " · " + comment.At
		if comment.AuthorName != nil {
			label += " · " + *comment.AuthorName
		}
		body.entry(label, comment.Body)
		centerPanelAttachments(&out, &body, comment.Attachments)
	}
	for _, submission := range d.History {
		// Submission and review read permission is separate from task access.
		// Mark the exact projected material, not a second read of task detail.
		if submission.Note != nil || len(submission.Attachments) != 0 || submission.Review != nil {
			out.privateTaskMaterial = true
		}
		if submission.Note != nil {
			body.entry(centerL("refDelivery", "Submission"), *submission.Note)
		}
		if submission.PullRequest != nil {
			addPull(*submission.PullRequest)
		}
		for _, pr := range submission.PullRequests {
			addPull(pr)
		}
		centerPanelAttachments(&out, &body, submission.Attachments)
		if submission.Review != nil {
			body.entry(centerL("refVerdict", "Review"), submission.Review.Verdict)
			if submission.Review.Reason != nil {
				body.line(*submission.Review.Reason)
			}
			centerPanelAttachments(&out, &body, submission.Review.Attachments)
		}
	}
	for _, confirmation := range d.MilestoneConfirmations {
		centerPanelAttachments(&out, &body, confirmation.Attachments)
	}
	out.Body = body.String()
	return out, nil
}

func centerPanelNodeStatus(t collab.ProjectTaskView) string {
	switch {
	case t.ArchivedAt != nil:
		return centerL("readArchived", "Archived")
	case t.CompletionStale:
		return centerL("readRevalidation", "Needs revalidation")
	case t.AwaitingUpstream:
		return t.State + " · " + centerL("readAwaitingUpstream", "Waiting for dependencies")
	default:
		return t.State
	}
}

func centerPanelAttachments(out *centerResource, body *centerPanelBody, files []collab.AttachmentView) {
	for _, file := range files {
		if len(out.Children) == centerPanelCatalogLimit {
			return
		}
		if !centerPanelID(file.FileID) {
			continue
		}
		duplicate := false
		for _, child := range out.Children {
			if child.Kind == "file" && child.ID == file.FileID {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		out.Children = append(out.Children, centerRef{Kind: "file", Project: out.Ref.Project, ID: file.FileID, Title: file.Name})
		body.entry(centerL("readAttachment", "Attachment"), file.Name+" ("+file.FileID+")")
	}
}

type centerPanelBody struct {
	strings.Builder
	full bool
}

func (b *centerPanelBody) entry(label, value string) {
	if value != "" && !b.full {
		b.line(label + ": " + value)
	}
}

func (b *centerPanelBody) line(value string) {
	if value == "" || b.full {
		return
	}
	const omitted = "\n…"
	remaining := centerPanelBodyLimit - b.Len() - len(omitted) - 1
	if remaining <= 0 {
		b.WriteString(omitted)
		b.full = true
		return
	}
	if b.Len() != 0 {
		b.WriteByte('\n')
	}
	if len(value) <= remaining {
		b.WriteString(value)
		return
	}
	for remaining > 0 && !utf8.RuneStart(value[remaining]) {
		remaining--
	}
	b.WriteString(value[:remaining])
	b.WriteString(omitted)
	b.full = true
}

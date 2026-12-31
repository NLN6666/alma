package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func (r centerReader) repoResource(ctx context.Context, ref centerRef, ai bool) (centerResource, error) {
	if ai {
		if ref.Anchor == "" || ref.Provider == "" || ref.Repo == "" || ref.Kind != "commit" && ref.Version == "" ||
			r.local == nil || r.checkProjectAI(ctx, ref.Project) != nil {
			return centerResource{}, errCenterResource
		}
		localOnly, err := r.local.CollabModelPolicy(ctx)
		if err != nil || localOnly && !r.localModel {
			return centerResource{}, errCenterResource
		}
	}
	s, err := r.repoAuthority(ctx, ref.Project, ref.Provider)
	if err != nil {
		return centerResource{}, err
	}
	ref, ok := s.pin(ref)
	if !ok {
		return centerResource{}, errCenterResource
	}
	s.publicOnly = ai
	s, err = s.withAccount(ctx)
	if err != nil {
		return centerResource{}, err
	}
	out, err := s.resource(ctx, ref)
	if err != nil || !r.repoScopeCurrent(ctx, ref.Project, s) ||
		ai && r.checkProjectAI(ctx, ref.Project) != nil {
		return centerResource{}, errCenterResource
	}
	if ref.Kind == "pr" && !ai {
		out.Task, out.TaskVersion = r.repoPRTask(ctx, out.Ref, out.URL)
	}
	return out, nil
}

func (s centerRepo) resource(ctx context.Context, ref centerRef) (centerResource, error) {
	switch ref.Kind {
	case "pr":
		return s.pull(ctx, ref)
	case "issue":
		p, err := s.page(ctx, api.CodeQuery{Kind: "issue", Number: ref.ID})
		if err != nil || p.Text == "" {
			return centerResource{}, errCenterResource
		}
		version := linkDigest(p.Text)
		if ref.Version != "" && ref.Version != version {
			return centerResource{}, errCenterResource
		}
		ref.Version = version
		return centerResource{Ref: ref, Title: centerRepoTitle(p.Text), Body: centerRepoBound(p.Text, centerRepoBodyMax),
			URL: s.url() + "/issues/" + ref.ID}, nil
	case "commit":
		p, err := s.page(ctx, api.CodeQuery{Kind: "commit", Ref: ref.ID})
		if err != nil || p.Empty || s.provider == "github" && p.Ref != ref.ID {
			return centerResource{}, errCenterResource
		}
		title := centerRepoTitle(p.Text)
		if title == "" {
			title = ref.ID
		}
		return centerResource{Ref: ref, Title: title, Body: centerRepoBound(p.Text, centerRepoBodyMax),
			URL: s.url() + "/commit/" + ref.ID}, nil
	default:
		return s.file(ctx, ref, "")
	}
}

func (s centerRepo) pull(ctx context.Context, ref centerRef) (centerResource, error) {
	q := api.CodeQuery{Kind: "pull", Number: ref.ID}
	p, err := s.page(ctx, q)
	if err != nil || !s.sha(p.Head) || !s.sha(p.Base) ||
		ref.Version != "" && (ref.Version != p.Head || ref.Base != p.Base) {
		return centerResource{}, errCenterResource
	}
	ref.Version, ref.Base = p.Head, p.Base
	var b strings.Builder
	b.WriteString(centerRepoBound(p.Text, 3000))
	q.Head, q.Base, q.Kind = p.Head, p.Base, "diff"
	diff, err := s.page(ctx, q)
	b.WriteString("\n\n" + centerL("repoDiff", "Diff") + "\n")
	switch {
	case err == nil && diff.Head == q.Head && diff.Base == q.Base &&
		(diff.Text == "" || strings.HasPrefix(diff.Text, "diff --git ")):
		b.WriteString(centerRepoBound(diff.Text, 15000))
	case !s.publicOnly && diff.Error == "large":
		b.WriteString(centerL("repoTruncated", "[More content not included]"))
	default:
		return centerResource{}, errCenterResource
	}
	b.WriteString("\n\n" + centerL("repoReviews", "Reviews") + "\n")
	q.Kind = "reviews"
	more := false
	reviewBudget := 5500
	for q.Page = 1; q.Page <= 3; q.Page++ {
		pg, err := s.page(ctx, q)
		if err != nil || pg.Head != q.Head || pg.Base != q.Base {
			return centerResource{}, errCenterResource
		}
		more = pg.More
		for _, row := range pg.Rows {
			text := centerRepoCut(row.Label, 256) + "\n" + row.Note + "\n"
			if len(text) > reviewBudget {
				b.WriteString(centerRepoCut(text, reviewBudget))
				more = true
				reviewBudget = 0
				break
			}
			reviewBudget -= len(text)
			b.WriteString(text)
		}
		if !more || reviewBudget == 0 {
			break
		}
	}
	if more {
		b.WriteString("\n" + centerL("repoTruncated", "[More content not included]"))
	}
	prefix := "/pulls/"
	if s.provider == "github" {
		prefix = "/pull/"
	}
	return centerResource{Ref: ref, Title: centerRepoTitle(p.Text), Body: b.String(), URL: s.url() + prefix + ref.ID}, nil
}

func (s centerRepo) revision(ctx context.Context, revision string) (string, string, error) {
	p, err := s.page(ctx, api.CodeQuery{Kind: "center_revision", Revision: revision})
	if err != nil || !s.sha(p.Ref) || s.sha(revision) && p.Ref != revision ||
		len(p.Rows) != 1 || p.Rows[0].Kind != "center_tree" || !s.sha(p.Rows[0].Ref) {
		return "", "", errCenterResource
	}
	return p.Ref, p.Rows[0].Ref, nil
}

func (s centerRepo) tree(ctx context.Context, tree, match string, visit func(api.CodeRow)) (api.CodeRow, bool, error) {
	pages := centerRepoPages
	if match != "" {
		pages = 1 // The sidecar finds an exact entry beyond the catalog pages.
	}
	for n := 1; n <= pages; n++ {
		p, err := s.page(ctx, api.CodeQuery{Kind: "center_tree", Ref: tree, Page: n, Entry: match})
		if err != nil || p.Empty {
			return api.CodeRow{}, false, errCenterResource
		}
		for _, row := range p.Rows {
			if !s.sha(row.Ref) || strings.Contains(row.Label, "/") || !centerRepoPath(row.Label, false) ||
				row.Kind != "center_blob" && row.Kind != "center_tree" {
				continue
			}
			if match != "" {
				if row.Label == match {
					return row, false, nil
				}
			} else {
				visit(row)
			}
		}
		if !p.More {
			return api.CodeRow{}, false, nil
		}
	}
	return api.CodeRow{}, true, nil
}

func (s centerRepo) locate(ctx context.Context, ref centerRef, revision string) (centerRef, string, error) {
	if ref.Version != "" {
		revision = ref.Version
	}
	version, object, err := s.revision(ctx, revision)
	if err != nil {
		return centerRef{}, "", err
	}
	ref.Version = version
	kind := "center_tree"
	if ref.Path != "" {
		for segment := range strings.SplitSeq(ref.Path, "/") {
			if kind != "center_tree" {
				return centerRef{}, "", errCenterResource
			}
			row, _, err := s.tree(ctx, object, segment, nil)
			if err != nil || row.Ref == "" {
				return centerRef{}, "", errCenterResource
			}
			kind, object = row.Kind, row.Ref
		}
	}
	if (ref.Kind == "folder") != (kind == "center_tree") {
		return centerRef{}, "", errCenterResource
	}
	return ref, object, nil
}

func (s centerRepo) file(ctx context.Context, ref centerRef, revision string) (centerResource, error) {
	ref, object, err := s.locate(ctx, ref, revision)
	if err != nil {
		return centerResource{}, err
	}
	out := centerResource{Ref: ref, Title: ref.Path, URL: centerRepoFileURL(s, ref)}
	if ref.Kind == "folder" {
		if out.Title == "" {
			out.Title = ref.Repo
		}
		var entries []api.CodeRow
		_, more, err := s.tree(ctx, object, "", func(row api.CodeRow) {
			kind := "code"
			if row.Kind == "center_tree" {
				kind = "folder"
			}
			path := row.Label
			if ref.Path != "" {
				path = ref.Path + "/" + path
			}
			if !centerRepoPath(path, false) {
				return
			}
			child := ref
			child.Kind, child.Path, child.Title = kind, path, row.Label
			out.Children = append(out.Children, child)
			if s.publicOnly {
				row.Label = path
				entries = append(entries, row)
			}
		})
		if err != nil {
			return centerResource{}, err
		}
		if s.publicOnly {
			out.Body, err = s.folderBody(ctx, entries, more)
			if err != nil {
				return centerResource{}, err
			}
		} else if more {
			out.Body = centerL("repoTruncated", "[More content not included]")
		}
		return out, nil
	}
	p, err := s.page(ctx, api.CodeQuery{Kind: "center_blob", Ref: object})
	if err != nil || p.Ref != object {
		if !s.publicOnly && ref.Kind == "code" && (p.Error == "binary" || p.Error == "large") {
			out.Body = centerL("repoFilePreviewUnavailable", "This file cannot be previewed as text.")
			return out, nil
		}
		return centerResource{}, errCenterResource
	}
	out.Body = centerRepoBound(p.Text, centerRepoBodyMax)
	if ref.Kind == "lines" {
		var ok bool
		out.Body, ok = centerRepoRangeBody(p.Text, ref.Start, ref.End)
		if !ok {
			return centerResource{}, errCenterResource
		}
		out.Title += fmt.Sprintf(":%d–%d", ref.Start, ref.End)
	}
	return out, nil
}

func (s centerRepo) folderBody(ctx context.Context, entries []api.CodeRow, skipped bool) (string, error) {
	var b strings.Builder
	files, folders := 0, 0
	// Visit direct files first, then at most four subdirectories two levels deep.
	for depth := 0; depth <= 2 && len(entries) != 0; depth++ {
		var next []api.CodeRow
		for _, row := range entries {
			if row.Kind == "center_tree" {
				next = append(next, row)
				continue
			}
			if files >= 6 || b.Len() >= centerRepoBodyMax {
				skipped = true
				break
			}
			files++
			p, err := s.page(ctx, api.CodeQuery{Kind: "center_blob", Ref: row.Ref})
			if p.Error == "binary" || p.Error == "large" {
				skipped = true
				continue
			}
			if err != nil || p.Ref != row.Ref {
				return "", errCenterResource
			}
			text := "\n--- " + row.Label + " ---\n" + centerRepoBound(p.Text, centerRepoFileMax)
			b.WriteString(centerRepoBound(text, centerRepoBodyMax-b.Len()))
		}
		entries = nil
		for _, row := range next {
			if depth == 2 || folders >= 4 || files >= 6 || b.Len() >= centerRepoBodyMax {
				skipped = true
				break
			}
			folders++
			_, more, err := s.tree(ctx, row.Ref, "", func(child api.CodeRow) {
				child.Label = row.Label + "/" + child.Label
				if centerRepoPath(child.Label, false) {
					entries = append(entries, child)
				}
			})
			if err != nil {
				return "", err
			}
			skipped = skipped || more
		}
	}
	if skipped && b.Len() == 0 {
		return "", errCenterResource
	}
	if skipped {
		b.WriteString("\n" + centerL("repoTruncated", "[More content not included]"))
	}
	return b.String(), nil
}

// Optional review jump: a companion task reference is only a candidate. Use
// fresh visible task details to prove a current association, never its title.
func (r centerReader) repoPRTask(ctx context.Context, ref centerRef, link string) (string, string) {
	n, _ := strconv.ParseInt(ref.ID, 10, 64)
	if n <= 0 {
		return "", ""
	}
	var seen [6]string
	next := 0
	task, version := "", ""
	for _, m := range r.messages {
		if m.Retracted || m.Seq <= r.team.Start {
			continue
		}
		hasPR := false
		for _, other := range m.Refs {
			if other.Kind == "pr" && other.Project == ref.Project && other.Provider == ref.Provider &&
				other.Repo == ref.Repo && other.Anchor == ref.Anchor && other.ID == ref.ID {
				hasPR = true
				break
			}
		}
		if !hasPR {
			continue
		}
		for _, other := range m.Refs {
			if other.Kind != "node" || other.Project != ref.Project || !validLinkID.MatchString(other.ID) {
				continue
			}
			dupe := false
			for _, id := range seen[:next] {
				dupe = dupe || id == other.ID
			}
			if dupe {
				continue
			}
			if next == len(seen) {
				return "", ""
			}
			seen[next] = other.ID
			next++
			d, err := r.client.TaskDetail(ctx, ref.Project, other.ID, nil)
			if err != nil || d.ProjectID != ref.Project || d.Task.ID != other.ID || d.Task.ArchivedAt != nil {
				continue
			}
			matches := false
			for _, pr := range d.CurrentPullRequests {
				matches = matches || pr.Verified && pr.Provider == ref.Provider && pr.Repo == ref.Repo && int64(pr.PrNumber) == n && pr.Url == link
			}
			if pr := d.CurrentPullRequest; pr != nil {
				matches = matches || pr.Verified && pr.Provider == ref.Provider && pr.Repo == ref.Repo && int64(pr.PrNumber) == n && pr.Url == link
			}
			if matches {
				if task != "" {
					return "", ""
				}
				task, version = other.ID, strconv.FormatInt(int64(d.Task.Version), 10)
			}
		}
	}
	return task, version
}

func (r centerReader) postReview(ctx context.Context, ref centerRef, text string) error {
	if ref.Kind != "pr" || ref.Provider != "gitea" || ref.Anchor == "" || ref.Version == "" || ref.Base == "" ||
		strings.TrimSpace(text) == "" {
		return errCenterResource
	}
	s, err := r.repoAuthority(ctx, ref.Project, "gitea")
	if err != nil {
		return err
	}
	ref, ok := s.pin(ref)
	if !ok {
		return errCenterResource
	}
	s, err = s.withAccount(ctx)
	if err != nil || !r.repoScopeCurrent(ctx, ref.Project, s) {
		return errCenterResource
	}
	p, err := r.local.MutateGitea(ctx, api.GiteaMutateQuery{Host: s.host, Repo: s.name, Repository: s.id,
		User: s.user, Account: s.account, Op: "review_create", Event: "COMMENT", Body: text,
		Number: ref.ID, ExpectedHead: ref.Version, ExpectedBase: ref.Base})
	if err != nil || p.Error != "" || !p.OK || p.Provider != s.provider || p.Host != s.host || p.Repo != s.name ||
		p.Repository != s.id || p.User != s.user || p.Account != s.account || p.Head != ref.Version || p.Base != ref.Base {
		return errCenterResource
	}
	return nil
}

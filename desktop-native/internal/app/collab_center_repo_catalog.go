package app

import (
	"context"
	"strconv"
	"strings"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func (r centerReader) repoCatalog(ctx context.Context, project, kind, query string) ([]centerRef, error) {
	query = strings.TrimSpace(query)
	provider := ""
	for _, name := range []string{"github", "gitea"} {
		if next, ok := strings.CutPrefix(query, name+":"); ok {
			provider, query = name, strings.TrimSpace(next)
			break
		}
	}
	s, err := r.repoAuthority(ctx, project, provider)
	if err != nil {
		return nil, err
	}
	s, err = s.withAccount(ctx)
	if err != nil {
		return nil, err
	}
	ref := centerRef{Project: project, Kind: kind, Provider: s.provider, Repo: s.name, Anchor: s.anchor()}
	var rows []centerRef
	switch kind {
	case "issue", "pr", "commit":
		rows, err = s.search(ctx, ref, query)
	case "folder", "code", "lines":
		rows, err = s.searchPath(ctx, ref, query)
	default:
		err = errCenterResource
	}
	if err != nil || !r.repoScopeCurrent(ctx, project, s) {
		return nil, errCenterResource
	}
	return rows, nil
}

func (s centerRepo) search(ctx context.Context, ref centerRef, query string) ([]centerRef, error) {
	kind := "issues"
	revision := ""
	id := strings.TrimPrefix(query, "#")
	if ref.Kind == "pr" {
		kind = "pulls"
	}
	if ref.Kind != "commit" && centerRepoNumber.MatchString(id) {
		ref.ID, ref.Title = id, "#"+id
		return []centerRef{ref}, nil
	}
	if ref.Kind == "commit" {
		kind, id = "commits", strings.ToLower(query)
		if len(id) >= 7 && len(id) <= 64 && centerRepoHex.MatchString(id) {
			sha, _, err := s.revision(ctx, id)
			if err != nil || !strings.HasPrefix(sha, id) {
				return nil, errCenterResource
			}
			ref.ID, ref.Title = sha, sha
			return []centerRef{ref}, nil
		}
		var err error
		revision, _, err = s.revision(ctx, "")
		if err != nil {
			return nil, err
		}
	}
	query = strings.ToLower(query)
	var rows []centerRef
	for n := 1; n <= centerRepoPages && len(rows) < 30; n++ {
		p, err := s.page(ctx, api.CodeQuery{Kind: kind, Ref: revision, Page: n})
		if err != nil {
			return nil, err
		}
		for _, row := range p.Rows {
			item := ref
			item.Title = centerRepoTitle(row.Label)
			if !strings.Contains(strings.ToLower(item.Title), query) {
				continue
			}
			switch ref.Kind {
			case "commit":
				if row.Kind != "commit" || !s.sha(row.Ref) {
					continue
				}
				item.ID = row.Ref
			case "pr", "issue":
				if row.Kind != "issue" && ref.Kind == "issue" || row.Kind != "pull" && ref.Kind == "pr" ||
					!centerRepoNumber.MatchString(row.Number) {
					continue
				}
				item.ID = row.Number
			}
			if item.Title == "" {
				item.Title = item.ID
			}
			rows = append(rows, item)
			if len(rows) == 30 {
				break
			}
		}
		if !p.More {
			break
		}
	}
	return rows, nil
}

func centerRepoLines(ref centerRef, fragment string) (centerRef, bool) {
	m := centerRepoFragment.FindStringSubmatch(fragment)
	if m == nil {
		return centerRef{}, false
	}
	start, e := strconv.ParseInt(m[1], 10, 32)
	end := start
	if e == nil && m[2] != "" {
		end, e = strconv.ParseInt(m[2], 10, 32)
	}
	ref.Kind, ref.Start, ref.End = "lines", int(start), int(end)
	return ref, e == nil && end >= start && end-start < centerRepoMaxLines
}

func (s centerRepo) searchPath(ctx context.Context, ref centerRef, query string) ([]centerRef, error) {
	if before, after, ok := strings.Cut(query, ":"); ok {
		if !s.sha(before) {
			return nil, errCenterResource
		}
		ref.Version, query = before, after
	}
	if ref.Kind == "lines" {
		path, fragment, ok := strings.Cut(query, "#")
		if !ok {
			return nil, nil
		}
		ref.Path = path
		ref, ok = centerRepoLines(ref, fragment)
		if !ok {
			return nil, errCenterResource
		}
	} else {
		ref.Path = query
	}
	browse := ref.Path == "" && ref.Kind != "lines"
	original := ref.Kind
	if browse {
		ref.Kind = "folder"
	}
	ref, ok := s.pin(ref)
	if !ok {
		return nil, errCenterResource
	}
	if browse {
		out, err := s.file(ctx, ref, "")
		if err != nil {
			return nil, err
		}
		if original == "folder" {
			root := out.Ref
			root.Title = out.Title
			return append([]centerRef{root}, out.Children...), nil
		}
		return out.Children, nil
	}
	ref, _, err := s.locate(ctx, ref, "")
	if err != nil {
		return nil, err
	}
	ref.Title = query
	return []centerRef{ref}, nil
}

func (r centerReader) repoLink(ctx context.Context, project, rawURL string) (centerRef, error) {
	rawURL = strings.TrimSpace(rawURL)
	u := centerRepoURL(rawURL)
	if len(rawURL) > 2048 || u == nil || u.ForceQuery || u.RawQuery != "" ||
		strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") {
		return centerRef{}, errCenterResource
	}
	for _, provider := range []string{"gitea", "github"} {
		s, err := r.repoAuthority(ctx, project, provider)
		if err != nil {
			continue
		}
		route, ok := strings.CutPrefix("https://"+u.Host+u.Path, s.url()+"/")
		if !ok || !centerRepoPath(route, false) {
			continue
		}
		ref := centerRef{Project: project, Provider: provider, Repo: s.name, Anchor: s.anchor()}
		ref, revision, ok := s.linkRef(ref, route, u.Fragment)
		if !ok {
			return centerRef{}, errCenterResource
		}
		s, err = s.withAccount(ctx)
		if err != nil {
			return centerRef{}, err
		}
		var out centerResource
		if revision != "" {
			for {
				out, err = s.file(ctx, ref, revision)
				if err != nil && provider == "gitea" && ref.Kind == "code" {
					dir := ref
					dir.Kind = "folder"
					out, err = s.file(ctx, dir, revision)
				}
				if err == nil || s.sha(revision) || ref.Path == "" || ctx.Err() != nil {
					break
				}
				// A branch may contain slashes. Check the increasing revision
				// prefix without ever accepting the link as an HTTP endpoint.
				part, path, _ := strings.Cut(ref.Path, "/")
				revision, ref.Path = revision+"/"+part, path
			}
		} else {
			out, err = s.resource(ctx, ref)
		}
		if err != nil || !r.repoScopeCurrent(ctx, project, s) {
			return centerRef{}, errCenterResource
		}
		out.Ref.Title = out.Title
		return out.Ref, nil
	}
	return centerRef{}, errCenterResource
}

func (s centerRepo) linkRef(ref centerRef, route, fragment string) (centerRef, string, bool) {
	page, rest, ok := strings.Cut(route, "/")
	if !ok {
		return centerRef{}, "", false
	}
	switch {
	case page == "issues":
		ref.Kind, ref.ID = "issue", rest
	case page == "commit":
		ref.Kind, ref.ID = "commit", rest
	case page == "pull" && s.provider == "github" || page == "pulls" && s.provider == "gitea":
		ref.Kind, ref.ID = "pr", rest
	default:
		if s.provider == "gitea" && page == "src" {
			var prefix string
			prefix, rest, ok = strings.Cut(rest, "/")
			if !ok || prefix != "branch" && prefix != "commit" && prefix != "tag" {
				return centerRef{}, "", false
			}
		} else if s.provider != "github" || page != "blob" && page != "tree" {
			return centerRef{}, "", false
		}
		revision, path, _ := strings.Cut(rest, "/")
		ref.Kind, ref.Path = "code", path
		if page == "tree" || path == "" && page == "src" {
			ref.Kind = "folder"
		}
		if fragment != "" {
			if ref.Kind != "code" {
				return centerRef{}, "", false
			}
			ref, ok = centerRepoLines(ref, fragment)
			if !ok {
				return centerRef{}, "", false
			}
		}
		ref, ok = s.pin(ref)
		return ref, revision, ok && revision != ""
	}
	if fragment != "" {
		return centerRef{}, "", false
	}
	ref, ok = s.pin(ref)
	return ref, "", ok
}

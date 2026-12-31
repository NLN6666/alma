package app

import (
	"context"
	"strings"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

const centerQuickTreePages = 24

type centerQuickTreePage struct {
	path, tree string
	page       int
}

type centerQuickTreeQueue struct {
	prefix          string
	pages, directed []centerQuickTreePage
}

func (q *centerQuickTreeQueue) push(p centerQuickTreePage) {
	if q.prefix != "" && (p.path == "" || strings.HasPrefix(q.prefix, strings.ToLower(p.path)+"/")) {
		q.directed = append(q.directed, p)
	} else {
		q.pages = append(q.pages, p)
	}
}

func (q *centerQuickTreeQueue) pop() (centerQuickTreePage, bool) {
	if n := len(q.directed); n > 0 {
		p := q.directed[n-1]
		q.directed = q.directed[:n-1]
		return p, true
	}
	if len(q.pages) > 0 {
		p := q.pages[0]
		q.pages = q.pages[1:]
		return p, true
	}
	return centerQuickTreePage{}, false
}

func (r centerReader) quickRepo(ctx context.Context, project, kind, query string, match centerQuickMatcher) (centerQuickHits, error) {
	s, err := r.repoAuthority(ctx, project, "gitea")
	if err != nil {
		return nil, err
	}
	s, err = s.withAccount(ctx)
	if err != nil {
		return nil, err
	}
	ref := centerRef{Project: project, Kind: kind, Provider: s.provider, Repo: s.name, Anchor: s.anchor()}
	var hits centerQuickHits
	if kind == "pr" {
		hits, err = s.quickPulls(ctx, ref, query, match)
	} else {
		hits, err = s.quickPaths(ctx, ref, query, match)
	}
	if err != nil || ctx.Err() != nil || !r.repoScopeCurrent(ctx, project, s) {
		return nil, errCenterResource
	}
	return hits, nil
}

func (s centerRepo) quickPulls(ctx context.Context, ref centerRef, query string, match centerQuickMatcher) (centerQuickHits, error) {
	number := strings.TrimPrefix(query, "#")
	if centerRepoNumber.MatchString(number) {
		// Only a validated numeric coordinate is passed, never search text.
		p, err := s.page(ctx, api.CodeQuery{Kind: "pull", Number: number})
		if err != nil || !s.sha(p.Head) || !s.sha(p.Base) {
			return nil, errCenterResource
		}
		ref.ID, ref.Version, ref.Base, ref.Title = number, p.Head, p.Base, centerRepoTitle(p.Text)
		if ref.Title == "" {
			ref.Title = "#" + number
		}
		return centerQuickHits{{ref: ref, score: 4}}, nil
	}
	var hits centerQuickHits
	for n := 1; n <= centerRepoPages; n++ {
		p, err := s.page(ctx, api.CodeQuery{Kind: "pulls", Page: n})
		if err != nil {
			return nil, err
		}
		for _, row := range p.Rows {
			if row.Kind != "pull" || !centerRepoNumber.MatchString(row.Number) {
				continue
			}
			item := ref
			item.ID, item.Title = row.Number, centerRepoTitle(row.Label)
			title := strings.TrimPrefix(item.Title, "#"+item.ID+" ")
			hits.add(match, item, title)
		}
		if !p.More || match.text == "" && match.regex == nil && len(hits) == centerQuickLimit {
			break
		}
	}
	return hits, nil
}

func (s centerRepo) quickPaths(ctx context.Context, ref centerRef, query string, match centerQuickMatcher) (centerQuickHits, error) {
	// The sidecar verifies repository and account on every request, so leave
	// time to revalidate the panel association after a partial browse.
	browse, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	version, tree, err := s.revision(browse, "")
	if err != nil {
		return nil, err
	}
	ref.Version = version
	exact := strings.ToLower(strings.TrimSuffix(query, "/"))
	if match.regex != nil || !centerRepoPath(exact, false) {
		exact = ""
	}
	queue := centerQuickTreeQueue{}
	// A bare filename is not a path hint. Browse fairly instead of spending
	// the entire budget on root continuations before looking in subfolders.
	if strings.Contains(query, "/") {
		queue.prefix = exact
	}
	queue.push(centerQuickTreePage{tree: tree, page: 1})
	var hits centerQuickHits
	empty := match.text == "" && match.regex == nil
	if empty && ref.Kind == "folder" {
		root := ref
		root.Title = ref.Repo
		hits.add(match, root)
	}
	for pages := 0; pages < centerQuickTreePages; pages++ {
		next, ok := queue.pop()
		if !ok || browse.Err() != nil {
			break
		}
		// The traversal uses authorized tree SHAs, never raw paths supplied
		// by the user. A typed path changes local visit order only.
		p, err := s.page(browse, api.CodeQuery{Kind: "center_tree", Ref: next.tree, Page: next.page})
		if err != nil || p.Empty {
			if browse.Err() != nil && ctx.Err() == nil {
				break
			}
			return nil, errCenterResource
		}
		if p.More {
			queue.push(centerQuickTreePage{next.path, next.tree, next.page + 1})
		}
		for _, row := range p.Rows {
			if !s.sha(row.Ref) || strings.Contains(row.Label, "/") ||
				row.Kind != "center_blob" && row.Kind != "center_tree" {
				continue
			}
			item := ref
			item.Kind, item.Title, item.Path = "code", row.Label, row.Label
			if next.path != "" {
				item.Path = next.path + "/" + row.Label
			}
			if !centerRepoPath(item.Path, false) {
				continue
			}
			lower := strings.ToLower(item.Path)
			if row.Kind == "center_tree" {
				item.Kind = "folder"
				if strings.Count(item.Path, "/") < 15 {
					queue.push(centerQuickTreePage{item.Path, row.Ref, 1})
				}
			}
			if item.Kind != ref.Kind && ref.Kind != "paths" {
				continue
			}
			if exact != "" && lower == exact {
				hits.insert(centerQuickHit{ref: item, score: 5})
				if queue.prefix != "" {
					return hits, nil
				}
			} else {
				hits.add(match, item)
			}
		}
		if empty && len(hits) == centerQuickLimit {
			break
		}
	}
	return hits, nil
}

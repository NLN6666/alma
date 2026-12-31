package app

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	centerPickerDebounce = 180 * time.Millisecond
	centerPickerTimeout  = 8 * time.Second
	centerPickerLimit    = 40
	centerPickerQueryMax = 4096
	centerPickerLinkMax  = 2048
)

type centerPicker struct {
	open, automatic, attaching bool
	project, kind, query       string
	provider                   string
	lastMention, lastLink      string
	mentionToken               string
	parent, rangeFile          centerRef
	firstLine, lastLine        string
	results, parentRows        []centerRef
	status                     string
	active, wanted             *centerPickerWork
}

// Only one call runs at a time, even when cancellation is still propagating
// through a provider. A burst replaces the queued work rather than stacking it.
type centerPickerWork struct {
	scope  context.Context
	cancel context.CancelFunc
	delay  time.Duration
	read   func(context.Context) (centerResource, error)
	apply  func(centerResource, error)
}

func (p *centerPicker) cancel() {
	if p.active != nil && p.active == p.wanted {
		p.active.cancel()
	}
	p.wanted = nil
	p.attaching = false
}

func (p *centerPicker) openFor(project, kind, query string) {
	p.cancel()
	p.open, p.automatic = true, false
	p.project, p.kind, p.query = project, kind, query
	p.provider, p.mentionToken = "", ""
	p.resetResults()
}

func (p *centerPicker) resetResults() {
	p.parent, p.rangeFile = centerRef{}, centerRef{}
	p.firstLine, p.lastLine = "", ""
	p.results, p.parentRows, p.status = nil, nil, ""
}

func (p *centerPicker) close() {
	p.cancel()
	p.resetResults()
	p.open, p.automatic, p.mentionToken = false, false, ""
}

func (a *App) centerPickerQueue(s *centerState, t centerTeam, delay time.Duration, read func(context.Context) (centerResource, error), apply func(centerResource, error)) {
	p := &s.resources.picker
	p.cancel()
	p.wanted = &centerPickerWork{scope: s.resources.ctx, delay: delay, read: read, apply: apply}
	a.centerPickerRun(s, t)
}

func (a *App) centerPickerRun(s *centerState, t centerTeam) {
	p := &s.resources.picker
	w := p.wanted
	if p.active != nil || w == nil || w.scope == nil || w.scope.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(w.scope, centerPickerTimeout+w.delay)
	w.cancel, p.active = cancel, w
	go func() {
		var out centerResource
		err := ctx.Err()
		if err == nil && w.delay > 0 {
			timer := time.NewTimer(w.delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
			}
			timer.Stop()
			err = ctx.Err()
		}
		if err == nil {
			out, err = w.read(ctx)
			if err == nil {
				err = ctx.Err()
			}
		}
		cancel()
		a.update(func() {
			if p.active != w {
				return
			}
			p.active = nil
			if !p.open || w.scope.Err() != nil || !a.centerCurrent(s, t) {
				p.close()
				return
			}
			if p.wanted == w {
				p.wanted = nil
				p.attaching = false
				if current, ok := s.view.team(t.ID); ok && current.bound(s.project, p.project) {
					w.apply(out, err)
				} else {
					p.close()
				}
			}
			a.centerPickerRun(s, t)
		})
	}()
}

func centerPickerHomeKind(kind string) bool {
	return kind == "mention" || kind == "member" || kind == "bot" || kind == "message"
}

func centerPickerRepoKind(kind string) bool {
	switch kind {
	case "pr", "issue", "commit", "code", "folder", "lines":
		return true
	default:
		return false
	}
}

func (a *App) centerOpenPicker(s *centerState, t centerTeam, kind, query string) {
	if !a.centerCurrent(s, t) {
		return
	}
	if kind == "" {
		kind = "project"
	}
	if kind == "@" {
		kind = "mention"
	}
	project := t.defaultProject(s.project)
	if centerPickerHomeKind(kind) {
		project = s.project
	}
	s.resources.picker.openFor(project, kind, query)
	a.centerPickerSearch(s, t, 0)
}

func (a *App) centerPickerSearch(s *centerState, t centerTeam, delay time.Duration) {
	p := &s.resources.picker
	query, kind, project := strings.TrimSpace(p.query), p.kind, p.project
	p.status = ""
	p.cancel()
	if p.parent.Kind != "" && p.parent.Kind != "project" {
		return // Directory and task listings are filtered locally.
	}
	if p.parent.Kind == "project" {
		if query == "" {
			p.results = p.parentRows
			return
		}
		// The project preview only contains a bounded sample. Search the
		// project's authorized task catalog before limiting the matches.
		project, kind = p.parent.Project, "projectChildren"
	}
	p.results = nil
	if len(query) > centerPickerQueryMax || kind == "link" && len(query) > centerPickerLinkMax {
		p.status = "query"
		return
	}
	if query == "" && (kind == "link" || kind == "lines") {
		return
	}
	if centerPickerRepoKind(kind) && p.provider != "" {
		query = strings.TrimPrefix(strings.TrimPrefix(query, "gitea:"), "github:")
		query = p.provider + ":" + query
	}
	r := a.centerReader(s, t)
	a.centerPickerQueue(s, t, delay, func(ctx context.Context) (centerResource, error) {
		switch kind {
		case "projectChildren":
			rows, err := r.panelCatalog(ctx, project, kind, query)
			return centerResource{Children: rows}, err
		case "link":
			ref, err := r.repoLink(ctx, project, query)
			if err != nil {
				return centerResource{}, err
			}
			// repoLink already authorizes and pins the preview. Clicking the row
			// enters the normal selection path and revalidates the immutable pin.
			return centerResource{Children: []centerRef{ref}}, nil
		case "mention":
			members, err := r.catalog(ctx, project, "member", query)
			bots, botErr := r.catalog(ctx, project, "bot", query)
			if err != nil && botErr != nil {
				return centerResource{}, err
			}
			// Reserve room for both kinds when there are many members.
			nb := min(len(bots), centerPickerLimit/2)
			nm := min(len(members), centerPickerLimit-nb)
			return centerResource{Children: append(members[:nm:nm], bots[:nb]...)}, nil
		default:
			rows, err := r.catalog(ctx, project, kind, query)
			return centerResource{Children: rows}, err
		}
	}, func(out centerResource, err error) {
		if err != nil {
			p.status = "read"
			return
		}
		p.results = out.Children
	})
}

func centerPickerResolved(out centerResource) centerRef {
	ref := out.Ref
	if out.Title != "" {
		ref.Title = out.Title
	}
	return ref
}

func (a *App) centerPickerResolve(s *centerState, t centerTeam, ref centerRef, browse bool) {
	p := &s.resources.picker
	r := a.centerReader(s, t)
	p.status = ""
	a.centerPickerQueue(s, t, 0, func(ctx context.Context) (centerResource, error) {
		return r.resolve(ctx, ref, false)
	}, func(out centerResource, err error) {
		if err != nil {
			p.status = "read"
			return
		}
		resolved := centerPickerResolved(out)
		if browse {
			p.parent, p.rangeFile = resolved, centerRef{}
			p.query = ""
			p.results, p.parentRows = out.Children, out.Children
			return
		}
		if !a.addCenterRefs(s, t, resolved) {
			p.status = "add"
			return
		}
		if p.mentionToken != "" {
			// Names and titles belong to the chip, not the transmitted prose.
			d := s.draft(t)
			if centerPickerMention(d.text) == p.mentionToken {
				d.text = strings.TrimSuffix(d.text, p.mentionToken)
			}
			p.lastMention = ""
		}
		p.close()
	})
	p.attaching = !browse
}

func centerPickerLineRef(ref centerRef, first, last string) (centerRef, bool) {
	if ref.Kind != "code" {
		return centerRef{}, false
	}
	start, err := strconv.Atoi(strings.TrimSpace(first))
	if err != nil || start < 1 {
		return centerRef{}, false
	}
	end := start
	if last = strings.TrimSpace(last); last != "" {
		end, err = strconv.Atoi(last)
		if err != nil || end < start {
			return centerRef{}, false
		}
	}
	if end-start >= centerRepoMaxLines {
		return centerRef{}, false
	}
	ref.Kind, ref.Start, ref.End = "lines", start, end
	return ref, true
}

func centerPickerMention(text string) string {
	i := strings.LastIndexByte(text, '@')
	if i < 0 || len(text)-i > 128 {
		return ""
	}
	if i > 0 {
		r, _ := utf8.DecodeLastRuneInString(text[:i])
		if !unicode.IsSpace(r) && !strings.ContainsRune("([{,;:，；：、（【", r) {
			return ""
		}
	}
	for _, r := range text[i+1:] {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) && !strings.ContainsRune("_.-", r) {
			return ""
		}
	}
	return text[i:]
}

var centerPickerURL = regexp.MustCompile(`https://[^\s<>"'` + "`" + `\x{3000}\x{3002}\x{ff0c}\x{ff09}\x{3011}]+`)

// Match a Git-shaped URL for the suggestion only. Origin, project mapping,
// revision, and access are all verified by repoLink/resolve before selection.
func centerPickerGitLink(text string) string {
	if len(text) > 64000 {
		text = text[len(text)-64000:]
	}
	if !strings.Contains(text, "://") {
		return ""
	}
	last := ""
urls:
	for _, raw := range centerPickerURL.FindAllString(text, -1) {
		raw = strings.TrimRight(raw, ".,;)]}")
		if len(raw) > centerPickerLinkMax {
			continue
		}
		u := centerRepoURL(raw)
		if u == nil || u.ForceQuery || u.RawQuery != "" {
			continue
		}
		// A self-hosted forge may be mounted under a path prefix.
		parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
		for i := 2; i+1 < len(parts); i++ {
			target := parts[i+1]
			if target == "" {
				continue
			}
			switch parts[i] {
			case "pull", "pulls", "issues":
				id, err := strconv.ParseInt(target, 10, 64)
				if i+2 != len(parts) || err != nil || id < 1 {
					continue
				}
			case "commit", "blob", "tree":
			case "src":
				if i+2 >= len(parts) || target != "branch" && target != "commit" && target != "tag" {
					continue
				}
			default:
				continue
			}
			last = raw
			continue urls
		}
	}
	return last
}

func (a *App) centerPickerChanged(s *centerState, t centerTeam, text string) {
	if !a.centerCurrent(s, t) {
		return
	}
	p := &s.resources.picker
	mention, link := centerPickerMention(text), centerPickerGitLink(text)
	newMention, newLink := mention != p.lastMention, link != p.lastLink
	p.lastMention, p.lastLink = mention, link
	if p.open && !p.automatic {
		return
	}
	switch {
	case newMention && mention != "":
		p.openFor(s.project, "mention", mention[1:])
		p.automatic, p.mentionToken = true, mention
	case newLink && link != "":
		p.openFor(t.defaultProject(s.project), "link", link)
		p.automatic = true
	case p.open && p.automatic && (p.kind == "mention" && newMention || p.kind == "link" && newLink):
		p.close()
		return
	default:
		return
	}
	a.centerPickerSearch(s, t, centerPickerDebounce)
}

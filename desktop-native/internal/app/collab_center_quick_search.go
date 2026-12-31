package app

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

const (
	centerQuickLimit          = 40
	centerQuickKnowledgePages = 8
	centerQuickDeadline       = 4 * time.Second
)

var errCenterPattern = errors.New("invalid search pattern")

type centerQuickMatcher struct {
	text  string
	regex *regexp.Regexp
}

func centerQuickPattern(query string) (centerQuickMatcher, error) {
	query = strings.TrimSpace(query)
	if len(query) > 1024 {
		return centerQuickMatcher{}, errCenterPattern
	}
	if len(query) >= 2 && query[0] == '/' && query[len(query)-1] == '/' {
		re, err := regexp.Compile(query[1 : len(query)-1])
		if err != nil {
			return centerQuickMatcher{}, errCenterPattern
		}
		return centerQuickMatcher{regex: re}, nil
	}
	return centerQuickMatcher{text: strings.ToLower(query)}, nil
}

func (m centerQuickMatcher) score(value string) int {
	if m.regex != nil {
		if m.regex.MatchString(value) {
			return 1
		}
		return 0
	}
	if m.text == "" {
		return 1
	}
	value = strings.ToLower(value)
	switch {
	case value == m.text:
		return 4
	case strings.HasPrefix(value, m.text):
		return 3
	case strings.Contains(value, m.text):
		return 2
	}
	remaining := m.text
	char, width := utf8.DecodeRuneInString(remaining)
	for _, r := range value {
		if r == char {
			remaining = remaining[width:]
			if remaining == "" {
				return 1
			}
			char, width = utf8.DecodeRuneInString(remaining)
		}
	}
	return 0
}

type centerQuickHit struct {
	ref   centerRef
	score int
}

// Keep the best bounded set while visiting potentially large catalogs.
func (h *centerQuickHits) add(m centerQuickMatcher, ref centerRef, aliases ...string) {
	score := m.score(ref.Title)
	if ref.Path != "" {
		score = max(score, m.score(ref.Path))
	}
	for _, alias := range aliases {
		if alias != "" {
			score = max(score, m.score(alias))
		}
	}
	if score > 0 {
		h.insert(centerQuickHit{ref: ref, score: score})
	}
}

type centerQuickHits []centerQuickHit

func (h *centerQuickHits) insert(hit centerQuickHit) {
	rows := *h
	at := len(rows)
	for i, row := range rows {
		if centerSameRef(hit.ref, row.ref) || hit.ref.ID != "" && hit.ref.ID == row.ref.ID &&
			(hit.ref.Kind == "knowledge" && row.ref.Kind == "file" || hit.ref.Kind == "file" && row.ref.Kind == "knowledge") {
			return
		}
		if at == len(rows) && hit.score > row.score {
			at = i
		}
	}
	if at == centerQuickLimit {
		return
	}
	if len(rows) < centerQuickLimit {
		rows = append(rows, centerQuickHit{})
	}
	copy(rows[at+1:], rows[at:])
	rows[at] = hit
	*h = rows
}

func (h centerQuickHits) refs() []centerRef {
	if len(h) == 0 {
		return nil
	}
	refs := make([]centerRef, len(h))
	for i, hit := range h {
		refs[i] = hit.ref
	}
	return refs
}

func (r centerReader) quickSearch(ctx context.Context, project, kind, query string) ([]centerRef, error) {
	if project == "" {
		project = r.team.defaultProject(r.home)
	}
	if ctx.Err() != nil || !r.team.bound(r.home, project) {
		return nil, errCenterResource
	}
	match, err := centerQuickPattern(query)
	if err != nil {
		return nil, err
	}
	budget, cancel := context.WithTimeout(ctx, centerQuickDeadline)
	defer cancel()
	switch kind {
	case "pr", "code", "folder", "paths":
		hits, err := r.quickRepo(budget, project, kind, strings.TrimSpace(query), match)
		return hits.refs(), err
	case "member", "bot":
		return r.quickPeople(budget, match, kind).refs(), nil
	case "file":
		if !r.panelReadable(budget, project) {
			return nil, errCenterResource
		}
		files, err := r.quickPanelFiles(budget, project, match)
		if len(files) > 0 {
			return files.refs(), nil
		}
		return nil, err
	case "mention":
		var people, files, pulls centerQuickHits
		var filesErr error
		var wg sync.WaitGroup
		wg.Go(func() { people = r.quickPeople(budget, match, kind) })
		if r.panelReadable(budget, project) {
			wg.Go(func() { files, filesErr = r.quickPanelFiles(budget, project, match) })
			if r.local != nil && r.gitea != "" {
				// A mixed numeric query is a search term, not a PR coordinate.
				wg.Go(func() { pulls, _ = r.quickRepo(budget, project, "pr", "", match) })
			}
		}
		wg.Wait()
		if ctx.Err() != nil {
			return nil, errCenterResource
		}
		if len(people)+len(files)+len(pulls) == 0 && filesErr != nil {
			return nil, filesErr
		}
		return centerOrderedResults(people, files, pulls), nil
	default:
		return nil, errCenterResource
	}
}

// Allocate slots fairly before flattening. A large roster must not push
// matching files or pull requests past the result limit.
func centerOrderedResults(groups ...centerQuickHits) []centerRef {
	counts := make([]int, len(groups))
	total := 0
	for total < centerQuickLimit {
		before := total
		for i, g := range groups {
			if counts[i] < len(g) && total < centerQuickLimit {
				counts[i]++
				total++
			}
		}
		if before == total {
			break
		}
	}
	rows := make([]centerRef, 0, total)
	for i, g := range groups {
		for _, hit := range g[:counts[i]] {
			rows = append(rows, hit.ref)
		}
	}
	return rows
}

func (r centerReader) quickMemberNames(ctx context.Context) map[string]string {
	if !r.panelReadable(ctx, r.home) {
		return nil
	}
	s, err := r.panelSnapshot(ctx, r.home, false)
	if err != nil || !r.panelReadable(ctx, r.home) {
		return nil
	}
	names := make(map[string]string, len(s.AssignableMembers))
	add := func(id, name string) {
		if name != "" {
			names[id] = name
		}
	}
	for _, p := range s.RemovableMembers {
		add(p.UserID, p.UserName)
	}
	if s.Ownership != nil {
		for _, p := range s.Ownership.Candidates {
			add(p.UserID, p.UserName)
		}
	}
	for _, p := range s.AssignableMembers {
		add(p.UserID, p.UserName)
	}
	return names
}

func (r centerReader) quickMemberRef(m centerMember, names map[string]string, deviceName string) centerRef {
	name := m.UserName
	if name == "" {
		name = names[m.User]
	}
	if name == "" {
		name = deviceName
	}
	if name == "" {
		name = cpShortID(m.Device)
	}
	return centerRef{Project: r.home, Kind: "member", ID: m.User, Device: m.Device,
		Title: "@" + name + " · " + cpShortID(m.User)}
}

func (r centerReader) quickPeople(ctx context.Context, match centerQuickMatcher, kind string) centerQuickHits {
	var hits centerQuickHits
	if kind == "bot" {
		for _, b := range r.botCatalog() {
			hits.add(match, b, strings.TrimPrefix(b.Title, "@"))
		}
		return hits
	}
	var names map[string]string
	for _, m := range r.team.Members {
		if m.UserName == "" {
			names = r.quickMemberNames(ctx)
			break
		}
	}
	devices := make(map[string]string, len(r.view.Devices))
	for _, d := range r.view.Devices {
		devices[d.Device] = d.Name
	}
	if kind == "mention" {
		hits.add(match, centerRef{Project: r.home, Kind: "everyone", Title: centerL("everyone", "@everyone")}, "@everyone", "@所有人")
	}
	for _, m := range r.team.Members {
		device := devices[m.Device]
		hits.add(match, r.quickMemberRef(m, names, device), m.UserName, names[m.User], device)
	}
	if kind == "member" {
		return hits
	}
	for _, b := range r.botCatalog() {
		hits.add(match, b, strings.TrimPrefix(b.Title, "@"))
	}
	return hits
}

func (r centerReader) quickPanelFiles(ctx context.Context, project string, match centerQuickMatcher) (centerQuickHits, error) {
	var hits centerQuickHits
	add := func(kind string, file collab.AttachmentView) {
		if !centerPanelID(file.FileID) || file.Name == "" || strings.ContainsAny(file.Name, `/\`) {
			return
		}
		// Published folders are ZIP attachments. Keep the file kind used by
		// the existing authorized archive preview so its entries can be picked.
		if strings.HasSuffix(strings.ToLower(file.Name), ".zip") {
			kind = "file"
		}
		hits.add(match, centerRef{Kind: kind, Project: project, ID: file.FileID, Title: file.Name})
	}
	attachmentErr := r.panelWalkProjectAttachments(ctx, project, func(file collab.AttachmentView) bool {
		add("file", file)
		return true
	})
	knowledgeErr := r.panelWalkKnowledgePages(ctx, project, false, centerQuickKnowledgePages, func(item collab.KnowledgeFile) bool {
		add("knowledge", item.File)
		return true
	})
	if !r.panelReadable(ctx, project) {
		return nil, errCenterResource
	}
	return hits, errors.Join(attachmentErr, knowledgeErr)
}

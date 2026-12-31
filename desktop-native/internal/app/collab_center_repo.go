package app

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yetone/alma/desktop-native/internal/api"
)

const (
	centerRepoPages    = 5
	centerRepoBodyMax  = 24000
	centerRepoFileMax  = 7000
	centerRepoMaxLines = 500
)

var (
	centerRepoName     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}/[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)
	centerRepoNumber   = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
	centerRepoHex      = regexp.MustCompile(`^[a-f0-9]+$`)
	centerRepoFragment = regexp.MustCompile(`^L([1-9][0-9]{0,9})(?:-L?([1-9][0-9]{0,9}))?$`)
)

type centerRepo struct {
	provider, host, name, id, binding, user, account string
	publicOnly                                       bool
	read                                             func(context.Context, api.CodeQuery) (api.CodePage, error)
}

// GitHub must be explicitly associated with this CollabPanel origin and
// project by the local deployment. The shared wire never supplies a host.
type centerGitHubBinding struct {
	Panel, Project, URL, RepositoryID string
}

func centerRepoURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Opaque != "" ||
		u.Host != strings.ToLower(u.Host) || strings.Contains(u.Host, "..") {
		return nil
	}
	return u
}

func centerRepoBase(raw string) string {
	u := centerRepoURL(raw)
	if u == nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return ""
	}
	p := strings.TrimSuffix(u.Path, "/")
	if p != "" && !centerRepoPath(strings.TrimPrefix(p, "/"), false) {
		return ""
	}
	return "https://" + u.Host + p
}

func (r centerReader) repoAuthority(ctx context.Context, project, provider string) (centerRepo, error) {
	if r.client == nil || r.local == nil || !r.team.bound(r.home, project) {
		return centerRepo{}, errCenterResource
	}
	assoc, err := r.client.Association(ctx, project, "")
	if err != nil || assoc.UserID != r.user || assoc.ProjectID != project || assoc.Archived {
		return centerRepo{}, errCenterResource
	}
	if provider == "gitea" || provider == "" && assoc.RepositoryURL != nil {
		host := centerRepoBase(r.gitea)
		if host == "" || assoc.RepositoryURL == nil || assoc.RepositoryID == nil || assoc.BindingID == nil || *assoc.BindingID == "" {
			return centerRepo{}, errCenterResource
		}
		base := centerRepoBase(*assoc.RepositoryURL)
		name, ok := strings.CutPrefix(base, host+"/")
		if !ok || !centerRepoName.MatchString(name) || !centerRepoNumber.MatchString(*assoc.RepositoryID) {
			return centerRepo{}, errCenterResource
		}
		account, err := r.client.GiteaAccount(ctx)
		if err != nil || !account.Linked || account.UserName == nil || *account.UserName == "" {
			return centerRepo{}, errCenterResource
		}
		return centerRepo{provider: "gitea", host: host, name: name, id: *assoc.RepositoryID, binding: *assoc.BindingID,
			user: *account.UserName, read: r.local.ReadCode}, nil
	}
	if provider != "" && provider != "github" {
		return centerRepo{}, errCenterResource
	}
	panel := centerRepoBase(r.panel)
	var cfg []centerGitHubBinding
	raw := os.Getenv("ALMA_CENTER_GITHUB_REPOS")
	if panel == "" || len(raw) > 65536 || json.Unmarshal([]byte(raw), &cfg) != nil {
		return centerRepo{}, errCenterResource
	}
	var verified centerRepo
	for _, m := range cfg {
		if centerRepoBase(m.Panel) != panel || m.Project != project {
			continue
		}
		base := centerRepoBase(m.URL)
		u := centerRepoURL(base)
		if verified.id != "" || u == nil {
			return centerRepo{}, errCenterResource
		}
		host, name := "https://"+u.Host, strings.TrimPrefix(u.Path, "/")
		if !githubAllowed(host, r.gitea) || !githubRepoName.MatchString(name) ||
			!centerRepoPath(name, false) || !centerRepoNumber.MatchString(m.RepositoryID) {
			return centerRepo{}, errCenterResource
		}
		verified = centerRepo{provider: "github", host: host, name: name, id: m.RepositoryID, read: r.local.ReadGitHub}
	}
	if verified.id == "" {
		return centerRepo{}, errCenterResource
	}
	return verified, nil
}

func (s centerRepo) anchor() string {
	return linkDigest(s.provider, s.host, s.name, s.id, s.binding)
}

func (s centerRepo) url() string { return s.host + "/" + s.name }

func (s centerRepo) sha(value string) bool {
	return (len(value) == 40 || s.provider == "gitea" && len(value) == 64) && centerRepoHex.MatchString(value)
}

func (s centerRepo) withAccount(ctx context.Context) (centerRepo, error) {
	q := api.CodeQuery{Kind: "identity", Host: s.host, Repo: s.name, Repository: s.id, User: s.user}
	p, err := s.read(ctx, q)
	if err != nil || p.Error != "" || p.Provider != s.provider || p.Host != s.host || !centerRepoNumber.MatchString(p.Account) ||
		p.User == "" || s.user != "" && p.User != s.user {
		return centerRepo{}, errCenterResource
	}
	s.user, s.account = p.User, p.Account
	return s, nil
}

func (s centerRepo) page(ctx context.Context, q api.CodeQuery) (api.CodePage, error) {
	q.Host, q.Repo, q.Repository, q.User, q.Account, q.PublicOnly = s.host, s.name, s.id, s.user, s.account, s.publicOnly
	p, err := s.read(ctx, q)
	if err != nil || p.Error != "" || p.Provider != s.provider || p.Host != s.host || p.Repo != s.name ||
		p.Repository != s.id || p.User != s.user || p.Account != s.account {
		return p, errCenterResource
	}
	return p, nil
}

func (r centerReader) repoScopeCurrent(ctx context.Context, project string, s centerRepo) bool {
	now, err := r.repoAuthority(ctx, project, s.provider)
	return err == nil && now.anchor() == s.anchor() && (s.provider != "gitea" || now.user == s.user)
}

func (s centerRepo) pin(ref centerRef) (centerRef, bool) {
	if ref.Provider != "" && ref.Provider != s.provider || ref.Repo != "" && ref.Repo != s.name ||
		ref.Anchor != "" && ref.Anchor != s.anchor() || ref.Device != "" ||
		ref.Kind != "pr" && ref.Base != "" || ref.Kind != "lines" && (ref.Start != 0 || ref.End != 0) {
		return centerRef{}, false
	}
	ref.Provider, ref.Repo, ref.Anchor, ref.Title = s.provider, s.name, s.anchor(), ""
	switch ref.Kind {
	case "issue":
		return ref, ref.Path == "" && centerRepoNumber.MatchString(ref.ID) &&
			(ref.Version == "" || len(ref.Version) == 64 && centerRepoHex.MatchString(ref.Version))
	case "pr":
		return ref, ref.Path == "" && centerRepoNumber.MatchString(ref.ID) &&
			(ref.Version == "" && ref.Base == "" || s.sha(ref.Version) && s.sha(ref.Base))
	case "commit":
		return ref, ref.Path == "" && ref.Version == "" && s.sha(ref.ID)
	case "code", "folder", "lines":
		return ref, ref.ID == "" && (ref.Version == "" || s.sha(ref.Version)) &&
			centerRepoPath(ref.Path, ref.Kind == "folder") &&
			(ref.Kind != "lines" || ref.Start >= 1 && ref.End >= ref.Start && ref.End-ref.Start < centerRepoMaxLines)
	}
	return centerRef{}, false
}

func centerRepoPath(value string, rootAllowed bool) bool {
	if value == "" {
		return rootAllowed
	}
	if len(value) > 512 || !utf8.ValidString(value) || strings.Count(value, "/") > 15 ||
		strings.ContainsAny(value, "\\:%") || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return false
	}
	for segment := range strings.SplitSeq(value, "/") {
		if segment == "" || segment == "." || segment == ".." || strings.EqualFold(segment, ".git") {
			return false
		}
	}
	return true
}

func centerRepoTitle(text string) string {
	title, _, _ := strings.Cut(text, "\n")
	return centerRepoCut(strings.TrimSpace(title), 256)
}

func centerRepoCut(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

func centerRepoBound(text string, limit int) string {
	if len(text) > limit {
		return centerRepoCut(text, limit) + "\n" + centerL("repoTruncated", "[More content not included]")
	}
	return text
}

func centerRepoRangeBody(text string, start, end int) (string, bool) {
	if text == "" || start < 1 || end < start || end-start >= centerRepoMaxLines {
		return "", false
	}
	var b strings.Builder
	line := 0
	for s := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		line++
		if line >= start {
			if line > start {
				b.WriteByte('\n')
			}
			b.WriteString(strconv.Itoa(line))
			b.WriteString(": ")
			b.WriteString(s)
		}
		if line == end {
			return centerRepoBound(b.String(), centerRepoBodyMax), true
		}
	}
	return "", false
}

func centerRepoFileURL(s centerRepo, ref centerRef) string {
	segments := strings.Split(ref.Path, "/")
	for i := range segments {
		segments[i] = url.PathEscape(segments[i])
	}
	part := "blob"
	if ref.Kind == "folder" {
		part = "tree"
	}
	if s.provider == "gitea" {
		part = "src/commit"
	}
	link := s.url() + "/" + part + "/" + ref.Version
	if ref.Path != "" {
		link += "/" + strings.Join(segments, "/")
	}
	if ref.Kind == "lines" {
		link += "#L" + strconv.Itoa(ref.Start)
		if ref.End > ref.Start {
			link += "-L" + strconv.Itoa(ref.End)
		}
	}
	return link
}

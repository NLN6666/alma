package app

import (
	"context"
	"errors"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"slices"
	"strconv"
	"strings"
)

// Only coordinates cross the team boundary. Labels and contents are resolved by each viewer.
type centerRef struct {
	Kind     string `json:"kind,omitempty"`
	Project  string `json:"project,omitempty"`
	ID       string `json:"id,omitempty"`
	Version  string `json:"version,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Path     string `json:"path,omitempty"`
	Device   string `json:"device,omitempty"`
	Provider string `json:"provider,omitempty"`
	Anchor   string `json:"anchor,omitempty"`
	Base     string `json:"base,omitempty"`
	Start    int    `json:"start,omitempty"`
	End      int    `json:"end,omitempty"`
	Title    string `json:"-"`
}
type centerRefBatch []centerRef
type centerResource struct {
	Ref                                            centerRef
	Title, Body, URL, Task, TaskVersion, LocalPath string
	Children                                       []centerRef
	CanComment                                     bool
	limitedTask                                    bool
	privateTaskMaterial                            bool
	Data                                           []byte
}
type centerReader struct {
	client                   *collab.Client
	local                    *api.Client
	panel, user, gitea, home string
	team                     centerTeam
	view                     centerView
	messages                 []centerMessage
	cluster                  clusterView
	localModel               bool
	proof                    centerCommand
}
type centerResources struct {
	ctx            context.Context
	cancel         context.CancelFunc
	picker         centerPicker
	upload         centerUpload
	bots           centerBots
	readFrame      uint64
	seen           []centerReadRange
	replies        []*centerBotRun
	detail         *centerDetail
	bindings       bool
	section        string
	repoManage     centerRepoManage
	grants         map[string]*centerBotGrants
	lastText       string
	caretAfterEdit int
	restoreCaret   bool
}

func (u *centerResources) reset() {
	if u.cancel != nil {
		u.cancel()
	}
	*u = centerResources{}
}
func (t centerTeam) projects(home string) []string {
	if len(t.Projects) == 0 {
		return []string{home}
	}
	return t.Projects
}
func (t centerTeam) bound(home, p string) bool {
	return p != "" && (p == home || slices.Contains(t.Projects, p))
}
func (t centerTeam) defaultProject(home string) string {
	if t.bound(home, t.DefaultProject) {
		return t.DefaultProject
	}
	return home
}
func sameCenterScope(a, b centerTeam) bool {
	return a.ID == b.ID && a.Generation == b.Generation && a.Start == b.Start && a.Revision == b.Revision && a.DefaultProject == b.DefaultProject && slices.Equal(a.Projects, b.Projects) && slices.EqualFunc(a.Members, b.Members, func(x, y centerMember) bool {
		return x.User == y.User && x.Device == y.Device && x.Generation == y.Generation && x.Start == y.Start
	})
}
func (a *App) centerCurrent(s *centerState, t centerTeam) bool {
	return s.view.Resources && a.centerChatCurrent(s, t)
}
func (a *App) centerChatCurrent(s *centerState, t centerTeam) bool {
	cur, ok := s.view.team(t.ID)
	return ok && s.connected && s.selected == t.ID && s.resources.ctx != nil && s.resources.ctx.Err() == nil && sameCenterScope(cur, t) && a.collab.centers[s.project] == s && a.centerChatAllowed(s) && a.cv.page == s.chatRoute(t) && !a.collab.shown && !a.settingsOpen
}
func (a *App) centerReader(s *centerState, t centerTeam) centerReader {
	r := centerReader{local: a.client, home: s.project, team: t, view: s.view, messages: s.messages, user: s.view.User, proof: centerCommand{User: s.view.User, Device: s.view.Device, Presence: s.view.Presence, Profile: s.binding.Profile, Team: t.ID, Generation: t.Generation}}
	if st := a.collab.native.session; st != nil {
		r.client, r.panel, r.gitea = st.Client, st.Base, st.GiteaBase
	}
	if g := a.collab.clusters[s.project]; g != nil && g.online() && g.view.User == r.user {
		r.cluster = g.view
	}
	return r
}

var errCenterResource = errors.New("resource unavailable")

func centerUpgrade() string {
	return centerL("upgradeResources", "Update Center to share project references.")
}
func centerUnavailable() string {
	return centerL("refUnavailable", "The resource changed or is no longer accessible. Refresh and check permissions.")
}
func (r centerReader) catalog(ctx context.Context, project, kind, query string) ([]centerRef, error) {
	if !r.team.bound(r.home, project) || ctx.Err() != nil {
		return nil, errCenterResource
	}
	var rows []centerRef
	add := func(ref centerRef) {
		if strings.Contains(strings.ToLower(ref.Title+" "+ref.ID), strings.ToLower(strings.TrimSpace(query))) {
			rows = append(rows, ref)
		}
	}
	switch kind {
	case "member":
		add(centerRef{Project: r.home, Kind: "everyone", Title: centerL("everyone", "@everyone")})
		for _, m := range r.team.Members {
			name := cpShortID(m.Device)
			for _, d := range r.view.Devices {
				if d.Device == m.Device && d.Name != "" {
					name = d.Name
					break
				}
			}
			add(r.quickMemberRef(m, nil, name))
		}
	case "bot":
		for _, b := range r.botCatalog() {
			add(b)
		}
	case "message":
		for i := len(r.messages) - 1; i >= 0 && len(rows) < 50; i-- {
			m := r.messages[i]
			if m.Retracted || m.Seq <= r.team.Start {
				continue
			}
			id := strconv.FormatInt(m.Seq, 10)
			add(centerRef{Project: r.home, Kind: kind, ID: id, Title: "#" + id + " · " + centerExcerpt(m.Text)})
		}
	case "node", "project", "file", "knowledge":
		return r.panelCatalog(ctx, project, kind, query)
	case "pr", "issue", "commit", "code", "folder", "lines":
		return r.repoCatalog(ctx, project, kind, query)
	default:
		return nil, errCenterResource
	}
	return rows, nil
}
func centerExcerpt(text string) string {
	n := 0
	for i := range text {
		if n == 80 {
			return text[:i] + "…"
		}
		n++
	}
	return text
}
func (r centerReader) resolve(ctx context.Context, ref centerRef, ai bool) (centerResource, error) {
	var empty centerResource
	if ctx.Err() != nil || !r.team.bound(r.home, ref.Project) {
		return empty, errCenterResource
	}
	ref.Title = ""
	switch ref.Kind {
	case "message":
		seq, e := strconv.ParseInt(ref.ID, 10, 64)
		if e != nil || seq <= r.team.Start || ref.Project != r.home {
			return empty, errCenterResource
		}
		q := r.proof
		q.Op, q.After, q.Team, q.Generation = "sync", seq-1, r.team.ID, r.team.Generation
		v, e := centerExchange(ctx, r.client, r.home, q)
		if e != nil || len(v.Messages) == 0 || v.Messages[0].Retracted || v.Messages[0].Seq != seq || ai && v.Messages[0].DerivedFrom > 0 {
			return empty, errCenterResource
		}
		m := v.Messages[0]
		return centerResource{Ref: ref, Title: "#" + ref.ID + " · " + centerTime(m.At), Body: m.Text, Children: m.Refs}, nil
	case "member", "bot", "everyone":
		k := ref.Kind
		if k == "everyone" {
			k = "member"
		}
		rows, _ := r.catalog(ctx, r.home, k, "")
		for _, b := range rows {
			title := b.Title
			b.Title = ""
			if b == ref {
				out := centerResource{Ref: b, Title: title}
				if !ai && b.Kind == "member" {
					out.Body = r.memberInfo(b)
				}
				return out, nil
			}
		}
		return empty, errCenterResource
	}
	if ai && ref.Repo == "" {
		if err := r.checkProjectAI(ctx, ref.Project); err != nil {
			return empty, err
		}
	}
	switch ref.Kind {
	case "node", "project", "file", "knowledge":
		return r.panelResource(ctx, ref, ai)
	case "pr", "issue", "commit", "code", "folder", "lines":
		return r.repoResource(ctx, ref, ai)
	}
	return empty, errCenterResource
}
func centerSameRef(a, b centerRef) bool { a.Title, b.Title = "", ""; return a == b }
func (a *App) addCenterRefs(s *centerState, t centerTeam, refs ...centerRef) bool {
	if !a.centerCurrent(s, t) || len(refs) == 0 {
		return false
	}
	d := s.draft(t)
	if len(d.refs)+len(refs) > 16 {
		return false
	}
	for i, x := range refs {
		if !t.bound(s.project, x.Project) || x.Kind == "" {
			return false
		}
		for _, set := range [][]centerRef{d.refs, refs[:i]} {
			for _, y := range set {
				if centerSameRef(x, y) {
					return false
				}
			}
		}
	}
	d.refs = append(d.refs, refs...)
	return true
}
func (d *centerDraft) matches(q centerCommand) bool {
	if strings.TrimSpace(d.text) != q.Text {
		return false
	}
	if q.Refs == nil {
		return len(d.refs) == 0
	}
	return slices.EqualFunc(d.refs, *q.Refs, centerSameRef)
}
func (d *centerDraft) batch() *centerRefBatch {
	if len(d.refs) == 0 {
		return nil
	}
	b := centerRefBatch(slices.Clone(d.refs))
	for i := range b {
		b[i].Title = ""
	}
	return &b
}

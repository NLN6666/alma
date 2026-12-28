package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

const maxCodeDisplayLineRunes = 4000

// collabCodeSelectionRef carries a verified (or explicitly manual read-only GitHub)
// line citation back into the native task drawer without embedding any web page.
type collabCodeSelectionRef struct {
	Provider       string
	Host           string
	User           string
	Account        string
	Repo           string
	RepositoryID   string
	Kind           string
	Number         string
	HeadSHA        string
	BaseSHA        string
	RefSHA         string
	Location       string
	LineText       string
	ProjectID      string
	TaskID         string
	TaskVersion    string
	ReadOnlyManual bool
}

func truncateCodeLineDisplay(s string, maxRunes int) (string, bool) {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s, false
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i] + " …[单行已截断]", true
		}
		count++
	}
	return s, false
}

func (s *collabState) hasActiveSession() bool {
	return s.native.connected && s.native.session != nil &&
		!s.native.session.Session.MustChangePassword &&
		s.native.ws.preview.client == nil
}

func (s *collabState) activeUserID() string {
	if !s.hasActiveSession() {
		return ""
	}
	if s.native.session.Session.UserID != "" {
		return s.native.session.Session.UserID
	}
	return ""
}

func (a *App) collabReadGiteaFn() func(context.Context, api.CodeQuery) (api.CodePage, error) {
	if a.collab.native.readCode != nil {
		return a.collab.native.readCode
	}
	if a.client == nil {
		return func(context.Context, api.CodeQuery) (api.CodePage, error) {
			return api.CodePage{Error: "offline"}, nil
		}
	}
	return a.client.ReadCode
}

func (a *App) collabReadGitHubFn() func(context.Context, api.CodeQuery) (api.CodePage, error) {
	if a.collab.native.readGitHub != nil {
		return a.collab.native.readGitHub
	}
	if a.client == nil {
		return func(context.Context, api.CodeQuery) (api.CodePage, error) {
			return api.CodePage{Error: "offline"}, nil
		}
	}
	return a.client.ReadGitHub
}

func (a *App) collabLeaveFlow() {
	s := &a.collab
	restoreY := s.links.returnScrollY
	s.dropFlow()
	if s.native.session != nil && s.native.ws.current() != nil {
		y := restoreY
		s.native.ws.restoreY = &y
	}
}

func (a *App) collabOpenNativeCode(projectID, taskID, taskVer, rawURL string) {
	s := &a.collab
	n := &s.native
	if n.session == nil || n.session.Session.MustChangePassword || n.ws.preview.client != nil || s.gitea == "" {
		return
	}
	if rawURL != "" && !strings.HasPrefix(rawURL, s.gitea) {
		n.errText = "拒绝打开非当前配置 Gitea 实例的链接。"
		return
	}
	s.dropFlow()
	s.links.selection.Epoch++
	s.links.selection.User = n.session.Session.UserID
	s.links.selection.Project = projectID
	s.links.selection.Task = taskID
	s.links.selection.Version = taskVer
	s.links.returnScrollY = n.ws.mainScroll.Y
	n.errText = ""
	s.links.flow = &linkFlow{
		target: linkIdentity{
			User:    n.session.Session.UserID,
			Project: projectID,
			Task:    taskID,
			Version: taskVer,
		},
		code: &codeBrowser{
			url: rawURL,
		},
	}
}

func (a *App) collabOpenNativeGitHub(projectID, taskID, taskVer, host, repo, pullNumber string) {
	s := &a.collab
	n := &s.native
	if n.session == nil || n.session.Session.MustChangePassword || n.ws.preview.client != nil {
		return
	}
	s.dropFlow()
	s.links.selection.Epoch++
	s.links.selection.User = n.session.Session.UserID
	s.links.selection.Project = projectID
	s.links.selection.Task = taskID
	s.links.selection.Version = taskVer
	s.links.returnScrollY = n.ws.mainScroll.Y
	n.errText = ""
	f := &linkFlow{
		target: linkIdentity{
			User:    n.session.Session.UserID,
			Project: projectID,
			Task:    taskID,
			Version: taskVer,
		},
	}
	if host != "" && repo != "" && githubAllowed(host, s.gitea) {
		g := &githubTarget{host: host, repo: repo}
		f.githubHost = host
		f.githubRepo = repo
		f.code = &codeBrowser{
			github:       g,
			url:          host + "/" + repo + "/",
			autoOpenPull: pullNumber,
			here:         codeLocation{kind: "identity"},
		}
	}
	s.links.flow = f
}

func assocToLinkIdentity(assoc collab.ProjectAssociation) linkIdentity {
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	return linkIdentity{
		User:       assoc.UserID,
		Project:    assoc.ProjectID,
		Task:       str(assoc.TaskID),
		Version:    str(assoc.TaskVersion),
		Archived:   assoc.Archived,
		Binding:    str(assoc.BindingID),
		Repository: str(assoc.RepositoryID),
		URL:        str(assoc.RepositoryURL),
	}
}

func (a *App) collabResolveFlowNative(f *linkFlow, withGiteaLogin bool) {
	s := &a.collab
	n := &s.native
	if n.session == nil || n.session.Client == nil || n.ws.preview.client != nil {
		s.dropFlow()
		s.status = "当前会话不可用或处于只读预览模式。"
		return
	}
	if f.cancel != nil {
		f.cancel()
	}
	gen := n.gen
	epoch := s.links.selection.Epoch
	expectedUser := n.session.Session.UserID
	client := n.session.Client
	providers := n.providers
	projID := f.target.Project
	taskID := f.target.Task
	f.busy = true
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
	f.cancel = cancel
	go func() {
		defer cancel()
		assoc, err := client.Association(ctx, projID, taskID)
		var giteaAcc collab.GiteaAccountView
		if err == nil && withGiteaLogin && providers.Gitea {
			giteaAcc, err = client.GiteaAccount(ctx)
		}
		a.update(func() {
			if n.gen != gen || s.links.selection.Epoch != epoch || !a.linkActive(f) || n.ws.preview.client != nil {
				return
			}
			f.busy = false
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				s.dropFlow()
				s.status = "无法核对协作权限或仓库绑定：" + err.Error()
				return
			}
			if withGiteaLogin && providers.Gitea {
				if giteaAcc.Linked && (giteaAcc.UserName == nil || *giteaAcc.UserName == "") {
					s.dropFlow()
					s.status = "无法核实协作侧绑定的 Gitea 账号。"
					return
				}
				n.session.Gitea = giteaAcc
			}
			ident := assocToLinkIdentity(assoc)
			if ident.User != expectedUser {
				s.dropFlow()
				s.status = "协作账号已变化，请重新打开。"
				return
			}
			login := ""
			if withGiteaLogin && providers.Gitea && giteaAcc.UserName != nil {
				login = *giteaAcc.UserName
			}
			if f.code != nil {
				a.applyCodeResolved(f, ident, login, true)
			} else {
				a.applyLinkResolved(f, ident, true)
			}
		})
	}()
}

func (a *App) collabResolveWorkNative(f *linkFlow) {
	s := &a.collab
	n := &s.native
	if n.session == nil || n.session.Client == nil || n.ws.preview.client != nil {
		s.dropFlow()
		s.status = "当前会话不可用或处于只读预览模式。"
		return
	}
	if f.cancel != nil {
		f.cancel()
	}
	gen := n.gen
	epoch := s.links.selection.Epoch
	expectedUser := n.session.Session.UserID
	client := n.session.Client
	providers := n.providers
	projID := f.target.Project
	taskID := f.target.Task
	f.busy = true
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 15*time.Second)
	f.cancel = cancel
	go func() {
		defer cancel()
		assoc, err := client.Association(ctx, projID, taskID)
		var giteaAcc collab.GiteaAccountView
		if err == nil && providers.Gitea {
			giteaAcc, err = client.GiteaAccount(ctx)
		}
		var detail collab.ProjectTaskDetail
		if err == nil {
			detail, err = client.TaskDetail(ctx, projID, taskID, nil)
		}
		var snap collab.ProjectSnapshot
		if err == nil {
			snap, err = client.Snapshot(ctx, projID)
		}
		a.update(func() {
			if n.gen != gen || s.links.selection.Epoch != epoch || !a.linkActive(f) || n.ws.preview.client != nil {
				return
			}
			f.busy = false
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				s.dropFlow()
				s.status = "无法核实任务工作引用：" + err.Error()
				return
			}
			ident := assocToLinkIdentity(assoc)
			if ident.User != expectedUser || detail.ProjectID != projID || snap.ProjectID != projID || detail.Task.ID != taskID {
				s.dropFlow()
				s.status = "任务、账号或授权已变化，请重新打开。"
				return
			}
			var snapVer *collab.Int64
			names := make(map[string]string, len(snap.Nodes))
			for i := range snap.Nodes {
				names[snap.Nodes[i].ID] = snap.Nodes[i].Title
				if snap.Nodes[i].ID == taskID {
					v := snap.Nodes[i].Version
					snapVer = &v
				}
			}
			if snapVer == nil || *snapVer != detail.Task.Version {
				s.dropFlow()
				s.status = "任务版本已变化，请重新打开。"
				return
			}
			var clLines []string
			for _, item := range detail.Task.Checklist {
				mark := "[ ]"
				if item.Checked {
					mark = "[x]"
				}
				clLines = append(clLines, mark+" "+item.Text)
			}
			var depLines []string
			for _, edge := range snap.EffectiveEdges {
				if edge.ToNodeID == taskID {
					if name, ok := names[edge.FromNodeID]; ok {
						depLines = append(depLines, name+" → "+edge.Threshold)
					}
				}
			}
			login := ""
			if providers.Gitea {
				if giteaAcc.Linked && (giteaAcc.UserName == nil || *giteaAcc.UserName == "") {
					s.dropFlow()
					s.status = "无法核实协作侧绑定的 Gitea 账号。"
					return
				}
				n.session.Gitea = giteaAcc
				if giteaAcc.UserName != nil {
					login = *giteaAcc.UserName
				}
			}
			verStr := strconv.FormatInt(int64(detail.Task.Version), 10)
			proof := workProof{
				linkIdentity: ident,
				Login:        login,
				Reference: workReference{
					Version:      verStr,
					Cycle:        strconv.FormatInt(int64(detail.ExecutionCycle), 10),
					Submit:       detail.Capabilities.CanSubmit && detail.Task.Deliverable == "PullRequest",
					Title:        detail.Task.Title,
					Description:  detail.Task.Description,
					Checklist:    strings.Join(clLines, "\n"),
					Dependencies: strings.Join(depLines, "\n"),
				},
			}
			raw, _ := json.Marshal(proof)
			a.workResolved(f, string(raw))
		})
	}()
}

// collabGiteaReferencesSection renders authorized CollabPanel Gitea reference cards
// matched against text and wired directly to native code browsing.
func (a *App) collabGiteaReferencesSection(c *ui.Context, p *theme.Palette, keyPrefix, projectID, taskID, taskVer, text string, refs []collab.GiteaReferenceView, button func(string, string, btnVariant, bool) bool) {
	if text == "" || len(refs) == 0 {
		return
	}
	var taskTitles map[string]bool
	if proj := a.collab.native.ws.syncState.Projection; proj != nil && proj.ProjectID == projectID && strings.Contains(text, "#") {
		taskTitles = make(map[string]bool)
		for _, n := range proj.Nodes {
			if n.Title != "" && n.Title[0] >= '1' && n.Title[0] <= '9' {
				taskTitles[n.Title] = true
			}
		}
	}
	matched := collab.MatchGiteaReferences(text, refs, taskTitles, nil)
	if len(matched) == 0 {
		return
	}
	ui.Column(c.Key(keyPrefix)).Gap(4).Children(func() {
		ui.Text(c, "Gitea 引用").FontSize(11).FontWeight(600).TextColor(p.MutedForeground)
		for i, ref := range matched {
			targetURL, btnLabel, summary := collab.GiteaRefAction(ref)
			title := ref.Target
			if ref.Title != nil && *ref.Title != "" {
				title = *ref.Title
			}
			ui.Column(c.Key(fmt.Sprintf("%s-%d", keyPrefix, i))).Padding(6, 8).Gap(3).Radius(swCardRadius).Background(p.Muted).Children(func() {
				anchor := ui.Text(c, title).FontSize(12).TextColor(p.Foreground).Wrap()
				cpInfo(c, a.collabTheme(p), anchor, cpRefSummary(ref))
				ui.Text(c, summary).FontSize(11).TextColor(p.MutedForeground).Wrap()
				if !webBuild && targetURL != "" && a.collab.gitea != "" && strings.HasPrefix(targetURL, a.collab.gitea) {
					u := targetURL
					if button(fmt.Sprintf("%s-open-%d", keyPrefix, i), btnLabel, btnOutline, false) {
						a.collabOpenNativeCode(projectID, taskID, taskVer, u)
					}
				}
			})
		}
	})
}

func (a *App) collabTaskLinks(projectID, taskID string) (roots []string, chats int, known bool) {
	key := a.linkKey()
	if key == "" {
		return nil, 0, false
	}
	book, err := readLinks(key)
	if err != nil {
		return nil, 0, false
	}
	for root, b := range book.Roots {
		if b.Project == projectID {
			name := root
			if ws := a.sbWorkspace(root); ws != nil && ws.Name != "" {
				name = ws.Name
			}
			if b.Remote != "" {
				name += " · 远端 " + b.Remote
			}
			roots = append(roots, name)
		}
	}
	slices.Sort(roots)
	for _, edge := range book.Chats {
		if edge.Task == taskID && book.Roots[edge.Root].Project == projectID {
			chats++
		}
	}
	return roots, chats, true
}

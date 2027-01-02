package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/delivery"
)

type collabRouteKind int

const (
	routeWorkspace collabRouteKind = iota
	routeMyTasks
	routeReviews
	routeProjects
	routeNotifications
	routeAnnouncements
	routeAccount
	routeProject
	routeTemplates
	routeBatches
	routeAccounts
	routePlatformRoles
	routeGlobalAudit
	routeAccountAudit
)

type collabNavEntry struct {
	Kind           collabRouteKind
	ProjectID      string
	Tab            string // overview | canvas | timeline | tasks | knowledge | contributions | settings | audit
	TaskID         string
	Page           int
	Search         string
	Filter         string // notifications: all|unread ; projects: active|archived ; tasks: active|archived
	DeadlineFilter string // all|overdue|none
	SortByDue      bool
	ScrollY        float32
	noticeKind     string
	noticeTitle    string
}

type collabWorkspaceState struct {
	history    []collabNavEntry
	navIdx     int
	mainScroll ui.ScrollState
	restoreY   *float32

	notifSync   *collab.NotificationSync
	projectSync *collab.ProjectSync
	syncProjID  string
	syncState   collab.ProjectSyncState

	// Workbench data
	summary       collab.WorkspaceSummary
	summaryLoaded bool
	summaryErr    string
	wsPage        collab.WorkspacePage
	wsLoaded      bool
	wsErr         string
	notifPage     collab.NotificationPage
	notifLoaded   bool
	notifErr      string
	notifOffline  bool
	notices       collabNoticeState
	alertPrefs    collabAlertPrefs
	alerts        map[string]*collabAlertDelivery
	siteAnn       collab.SiteAnnouncementList
	siteAnnLoaded bool
	siteAnnErr    string

	// Create project state (kept across dialog close on unknown outcome)
	createOpen    bool
	createName    string
	createDesc    string
	createKey     string
	createUnknown bool
	createBusy    bool
	createErr     string

	// Site announcement compose/withdraw
	siteAnnTitle      string
	siteAnnBody       string
	siteAnnBusy       bool
	siteAnnWithdrawID string

	// Command retry state for mark-read etc.
	marking map[string]bool
	cmdErr  string

	// Project sub-view caches (scoped to syncProjID)
	noteUploads       uploadQueues
	desc              *collab.ProjectDescriptionView
	descErr           string
	descEditing       bool
	descDraft         string
	descCommitReadme  bool
	descConflict      *collab.ReadmeConflict
	descBusy          bool
	descNotice        string
	trendTable        bool
	knowledgeHistory  string
	contributionOrder string
	contributionAsc   bool

	projAnn           *collab.ProjectAnnouncementList
	projAnnErr        string
	projAnnAll        bool
	projAnnOpenID     string
	projAnnComposing  bool
	projAnnTitle      string
	projAnnBody       string
	projAnnBusy       bool
	projAnnWithdrawID string

	know            *collab.ProjectKnowledge
	knowErr         string
	knowLoadingMore bool
	knowGiteaOpen   bool
	knowGiteaDir    string
	knowGiteaPrefix string
	knowGiteaData   *collab.GiteaPaths
	knowGiteaErr    string

	timelineWidth     float32
	timeDrag          panelTimeDrag
	timelineVersion   collab.Int64
	timelineSel       string
	timelineShiftDays string
	timelineMoveStart bool
	timelineShiftLat  bool
	timelineBusy      bool
	timelineNotice    string

	canvasShowEffective bool
	canvas              collabCanvasState
	task                collabTaskDrawerState
	drawerScroll        ui.ScrollState
	drawerNode          string
	admin               collabAdminState
	preview             collabPreviewState
	attachNotice        string

	// UI presentation preferences (preserved across route/account switches).
	sidebarCollapsed  bool
	projectsCollapsed bool
	colorScheme       string // "" ("system") | "light" | "dark"
	compactDensity    bool

	// Optional test hooks for saving/picking attachments without a system modal dialog.
	saveFileHook func(name string, data []byte) (string, error)
	pickFileHook func() (string, []byte, error)

	dlMu      sync.Mutex
	dlSeq     uint64
	dlCancels map[uint64]context.CancelFunc
}

func (ws *collabWorkspaceState) newDownloadCtx(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	ws.dlMu.Lock()
	if ws.dlCancels == nil {
		ws.dlCancels = map[uint64]context.CancelFunc{}
	}
	ws.dlSeq++
	id := ws.dlSeq
	ws.dlCancels[id] = cancel
	ws.dlMu.Unlock()
	return ctx, func() {
		ws.dlMu.Lock()
		delete(ws.dlCancels, id)
		ws.dlMu.Unlock()
		cancel()
	}
}

func (ws *collabWorkspaceState) cancelActiveDownloads() {
	ws.dlMu.Lock()
	for id, fn := range ws.dlCancels {
		fn()
		delete(ws.dlCancels, id)
	}
	ws.dlMu.Unlock()
}

func (ws *collabWorkspaceState) clearProjectCaches() {
	ws.noteUploads = nil
	ws.desc = nil
	ws.descErr = ""
	ws.descEditing = false
	ws.descDraft = ""
	ws.descCommitReadme = false
	ws.descConflict = nil
	ws.descBusy = false
	ws.descNotice = ""
	ws.projAnn = nil
	ws.projAnnErr = ""
	ws.projAnnAll = false
	ws.projAnnOpenID = ""
	ws.projAnnComposing = false
	ws.projAnnTitle = ""
	ws.projAnnBody = ""
	ws.projAnnBusy = false
	ws.projAnnWithdrawID = ""
	ws.know = nil
	ws.knowErr = ""
	ws.knowLoadingMore = false
	ws.knowGiteaOpen = false
	ws.knowGiteaDir = ""
	ws.knowGiteaPrefix = ""
	ws.knowGiteaData = nil
	ws.knowGiteaErr = ""
	ws.timeDrag = panelTimeDrag{}
	ws.timelineSel = ""
	ws.timelineShiftDays = "1"
	ws.timelineMoveStart = false
	ws.timelineShiftLat = false
	ws.timelineBusy = false
	ws.timelineNotice = ""
	ws.canvas.reset()
	ws.task.reset()
	ws.admin.clearProjectAll()
	ws.attachNotice = ""
}

func (ws *collabWorkspaceState) stopStreams() {
	if ws.projectSync != nil {
		ps := ws.projectSync
		ws.projectSync = nil
		ws.syncProjID = ""
		ws.syncState = collab.ProjectSyncState{}
		ps.Stop()
	}
	if ws.notifSync != nil {
		ns := ws.notifSync
		ws.notifSync = nil
		ns.Stop()
	}
}

func (ws *collabWorkspaceState) resetAll() {
	ws.cancelActiveDownloads()
	ws.preview.stop()
	ws.stopStreams()
	ws.history = nil
	ws.navIdx = 0
	ws.mainScroll = ui.ScrollState{}
	ws.restoreY = nil
	ws.summary = collab.WorkspaceSummary{}
	ws.summaryLoaded = false
	ws.summaryErr = ""
	ws.wsPage = collab.WorkspacePage{}
	ws.wsLoaded = false
	ws.wsErr = ""
	ws.notifPage = collab.NotificationPage{}
	ws.notifLoaded = false
	ws.notifErr = ""
	ws.notifOffline = false
	ws.notices.stop()
	ws.alertPrefs = collabAlertPrefs{}
	ws.alerts = nil
	ws.siteAnn = collab.SiteAnnouncementList{}
	ws.siteAnnLoaded = false
	ws.siteAnnErr = ""
	ws.createOpen = false
	ws.createName = ""
	ws.createDesc = ""
	ws.createKey = ""
	ws.createUnknown = false
	ws.createBusy = false
	ws.createErr = ""
	ws.siteAnnTitle = ""
	ws.siteAnnBody = ""
	ws.siteAnnBusy = false
	ws.siteAnnErr = ""
	ws.siteAnnWithdrawID = ""
	ws.marking = nil
	ws.cmdErr = ""
	ws.admin.resetAll()
	ws.clearProjectCaches()
}

func (ws *collabWorkspaceState) current() *collabNavEntry {
	if len(ws.history) == 0 {
		return nil
	}
	if ws.navIdx < 0 {
		ws.navIdx = 0
	}
	if ws.navIdx >= len(ws.history) {
		ws.navIdx = len(ws.history) - 1
	}
	return &ws.history[ws.navIdx]
}

func (a *App) collabNavStartSession() {
	n := &a.collab.native
	ws := &n.ws
	ws.resetAll()
	ws.history = []collabNavEntry{{Kind: routeProjects, Page: 1, Filter: "active"}}
	ws.projectsCollapsed = true
	ws.navIdx = 0
	if n.session == nil || n.session.Session.MustChangePassword {
		return
	}
	ws.notices.restore(n.session)
	gen := n.gen
	client := n.session.Client
	var ns *collab.NotificationSync
	ns = collab.NewNotificationSync(
		client,
		func() {
			a.update(func() {
				if n.gen != gen || n.ws.notifSync != ns {
					return
				}
				n.ws.notifOffline = false
				a.collabRefreshNotices()
				a.collabLoadSiteAnnouncements()
				a.collabLoadSummary()
			})
		},
		func() {
			a.update(func() {
				if n.gen != gen || n.ws.notifSync != ns {
					return
				}
				n.ws.notifOffline = true
				a.collabRetryNotices()
			})
		},
		func() {
			a.update(func() {
				if n.gen != gen || n.ws.notifSync != ns {
					return
				}
				a.collabNativeRevoked()
			})
		},
	)
	ws.notifSync = ns
	ns.Start()
	a.collabLoadSummary()
	a.collabLoadSiteAnnouncements()
	a.collabLoadNotifications(1)
	a.collabLoadWorkspacePage("tasks", 1)
	a.deliveryRefresh(true)
}

func (a *App) collabNavStopSession() {
	a.collab.native.ws.resetAll()
}

func (a *App) collabNavTo(entry collabNavEntry) {
	n := &a.collab.native
	ws := &n.ws
	if entry.Page < 1 {
		entry.Page = 1
	}
	if entry.Kind == routeProject && entry.Tab == "" {
		entry.Tab = "canvas"
	}
	if entry.Filter == "" {
		switch entry.Kind {
		case routeProjects, routeProject:
			entry.Filter = "active"
		default:
			entry.Filter = "all"
		}
	}
	if entry.DeadlineFilter == "" {
		entry.DeadlineFilter = "all"
	}
	if cur := ws.current(); cur != nil {
		cur.ScrollY = ws.mainScroll.Y
	}
	if ws.navIdx+1 < len(ws.history) {
		ws.history = ws.history[:ws.navIdx+1]
	}
	ws.history = append(ws.history, entry)
	ws.navIdx = len(ws.history) - 1
	y := entry.ScrollY
	ws.restoreY = &y
	ws.mainScroll.Y = y
	a.collabNavActivate(entry)
}

func (a *App) collabNavBack() {
	ws := &a.collab.native.ws
	if ws.navIdx <= 0 || len(ws.history) == 0 {
		return
	}
	ws.history[ws.navIdx].ScrollY = ws.mainScroll.Y
	ws.navIdx--
	target := ws.history[ws.navIdx]
	y := target.ScrollY
	ws.restoreY = &y
	ws.mainScroll.Y = y
	a.collabNavActivate(target)
}

func (a *App) collabNavForward() {
	ws := &a.collab.native.ws
	if ws.navIdx+1 >= len(ws.history) {
		return
	}
	ws.history[ws.navIdx].ScrollY = ws.mainScroll.Y
	ws.navIdx++
	target := ws.history[ws.navIdx]
	y := target.ScrollY
	ws.restoreY = &y
	ws.mainScroll.Y = y
	a.collabNavActivate(target)
}

func (a *App) collabNavRefresh() {
	ws := &a.collab.native.ws
	cur := ws.current()
	if cur == nil {
		return
	}
	if cur.Kind == routeProject && ws.projectSync != nil {
		ws.projectSync.RefreshAuthorization()
		a.collabLoadProjectTabData(cur.ProjectID, cur.Tab)
		return
	}
	a.collabNavActivate(*cur)
}

func (a *App) collabNavActivate(entry collabNavEntry) {
	ws := &a.collab.native.ws
	if entry.Kind != routeBatches && ws.admin.batchPlan != nil {
		if ws.admin.batchCancel != nil {
			ws.admin.batchCancel()
			ws.admin.batchCancel = nil
		}
		ws.admin.batchPlan = nil
	}
	if entry.Kind == routeProject {
		a.collab.native.ws.admin.clearSecrets()
		a.collabReconcileProjectSync(entry.ProjectID)
		a.collabLoadProjectTabData(entry.ProjectID, entry.Tab)
		return
	}
	a.collab.native.ws.admin.clearSecrets()
	a.collabReconcileProjectSync("")
	switch entry.Kind {
	case routeWorkspace:
		a.collabLoadSummary()
		a.collabNativeFetchProjects()
		a.collabLoadWorkspacePage("tasks", 1)
	case routeMyTasks:
		a.collabLoadWorkspacePage("tasks", entry.Page)
	case routeReviews:
		a.collabLoadWorkspacePage("reviews", entry.Page)
	case routeProjects:
		a.collabNativeFetchProjects()
	case routeNotifications:
		a.collabLoadNotifications(entry.Page)
	case routeAnnouncements:
		a.collabLoadSiteAnnouncements()
	case routeAccount:
		a.collabLoadAgentTokens()
		if a.collab.gitea != "" {
			a.collabNativeCheckGiteaCLI()
		}
	case routeTemplates:
		a.collabLoadTemplates()
	case routeBatches:
		a.collabLoadBatches()
		a.collabLoadTemplates()
	case routeAccounts:
		a.collabLoadManagedAccounts()
	case routePlatformRoles:
		a.collabLoadPlatformRoles()
	case routeAccountAudit:
		if n := a.collab.native.session; n != nil && n.Session.Capabilities.CanManageAccounts {
			as := &ws.admin.accountAudit
			as.resetForScope("")
			as.filter.from = time.Now().Format(time.DateOnly)
			as.filter.through = as.filter.from
			as.filter.includeSecurity = true
			a.applyPanelAudit(as, true)
			a.collabLoadManagedAccounts()
		}
	case routeGlobalAudit:
		if ws.admin.globalAudit.page == nil && !ws.admin.globalAudit.loading {
			ws.admin.globalAudit.resetForScope("")
			a.collabAuditLoad(&ws.admin.globalAudit)
		}
	}
	_ = ws
}

func (a *App) collabReconcileProjectSync(projectID string) {
	n := &a.collab.native
	ws := &n.ws
	if n.session == nil || projectID == "" {
		prevProj := ws.syncProjID
		a.collab.stopAvatar()
		if prevProj != "" {
			a.deliveryNoteForegroundForProject(prevProj, false, delivery.LeaveReasonSwitchProject)
		}
		if ws.projectSync != nil {
			ps := ws.projectSync
			ws.projectSync = nil
			ws.syncProjID = ""
			ws.syncState = collab.ProjectSyncState{}
			ws.clearProjectCaches()
			ps.Stop()
		}
		return
	}
	// Share exactly one live POST /api/events subscription across tabs of the same project.
	if ws.projectSync != nil && ws.syncProjID == projectID {
		return
	}
	prevProj := ws.syncProjID
	if prevProj != "" && prevProj != projectID {
		a.deliveryNoteForegroundForProject(prevProj, false, delivery.LeaveReasonSwitchProject)
	}
	if ws.projectSync != nil {
		old := ws.projectSync
		ws.projectSync = nil
		old.Stop()
	}
	ws.clearProjectCaches()
	a.collab.stopAvatar()
	ws.syncProjID = projectID
	a.deliveryNoteForegroundForProject(projectID, true, delivery.LeaveReasonNone)
	ws.syncState = collab.ProjectSyncState{Phase: collab.SyncLoading}
	gen := n.gen
	client := n.session.Client
	if client == nil {
		return
	}
	var ps *collab.ProjectSync
	ps = collab.NewProjectSync(client, projectID, collab.ProjectSyncOptions{
		OnChange: func(state collab.ProjectSyncState) {
			a.update(func() {
				if n.gen != gen || n.ws.projectSync != ps {
					return
				}
				previous := n.ws.syncState.Phase
				n.ws.syncState = state
				if previous != state.Phase {
					a.wakeAvatar()
				}
				switch state.Phase {
				case collab.SyncLive:
					if previous != collab.SyncLive {
						a.deliveryIngestProjectEvent(projectID, "sync.ready", "", "project_sync_live")
					} else {
						a.deliveryIngestProjectEvent(projectID, "sync.batch", "", "project_sync_batch")
					}
				case collab.SyncReconnecting:
					a.deliveryIngestProjectEvent(projectID, "sse_disconnected", "", "project_sse_reconnecting")
				case collab.SyncSessionExpired:
					a.deliveryIngestProjectEvent(projectID, "session.expired", "", "project_session_expired")
				case collab.SyncRevoked:
					a.deliveryIngestProjectEvent(projectID, "view.revoked", "", "project_view_revoked")
				}
				if state.Phase == collab.SyncSessionExpired {
					n.ws.cancelActiveDownloads()
					a.collabExitRolePreview(true)
					a.collab.dropFlow()
					a.collabNativeRevoked()
					return
				}
				if state.Phase == collab.SyncRevoked {
					a.collabRevokeNotices(projectID)
					n.ws.cancelActiveDownloads()
					a.collabExitRolePreview(true)
					a.collab.dropFlow()
					n.ws.clearProjectCaches()
					if cur := n.ws.current(); cur != nil && cur.Kind == routeProject && cur.ProjectID == projectID {
						cur.TaskID = ""
					}
					return
				}
				if state.Projection != nil {
					n.ws.reconcileAuthorizedDrafts(a, state.Projection)
				}
				if cur := n.ws.current(); cur != nil && cur.Kind == routeProject && cur.ProjectID == projectID && cur.TaskID != "" && state.Projection != nil {
					found := false
					for _, node := range state.Projection.Nodes {
						if node.ID == cur.TaskID {
							found = true
							break
						}
					}
					if !found {
						cur.TaskID = ""
					}
				}
			})
		},
		OnClearAuthorized: func(next *collab.ProjectProjection, phase collab.SyncPhase) {
			a.update(func() {
				if n.gen != gen || n.ws.projectSync != ps {
					return
				}
				if phase == collab.SyncRevoked || phase == collab.SyncSessionExpired {
					n.ws.cancelActiveDownloads()
					a.collabExitRolePreview(true)
					a.collab.dropFlow()
					n.ws.clearProjectCaches()
				} else if next == nil || phase == collab.SyncResync {
					// Normal refresh / resync: clear fetched server caches while preserving
					// valid uncommitted drafts and unknown-outcome pending commands.
					// reconcileAuthorizedDrafts will immediately drop any draft if its
					// capability was removed when the fresh projection arrives.
					n.ws.know = nil
					n.ws.projAnn = nil
					n.ws.desc = nil
					n.ws.task.clearForResync()
					n.ws.admin.clearProjectServerCaches()
				} else {
					n.ws.reconcileAuthorizedDrafts(a, next)
				}
			})
		},
		OnGiteaChange: func() {
			a.update(func() {
				if n.gen != gen || n.ws.projectSync != ps {
					return
				}
				a.deliveryIngestProjectEvent(projectID, "gitea.changed", "", "gitea_changed")
				if cur := n.ws.current(); cur != nil && cur.Kind == routeProject && cur.ProjectID == projectID {
					a.collabLoadProjectTabData(projectID, cur.Tab)
				}
			})
		},
	})
	ws.projectSync = ps
	ps.Start()
}

func (a *App) collabLoadProjectTabData(projectID, tab string) {
	switch tab {
	case "overview":
		a.collabLoadProjectDescription(projectID)
		a.collabLoadProjectAnnouncements(projectID)
	case "knowledge":
		a.collabLoadProjectKnowledge(projectID, "")
	case "settings":
		a.collabLoadProjectSettingsData(projectID)
	case "audit":
		as := &a.collab.native.ws.admin.projAudit
		if as.scope != projectID || (as.page == nil && !as.loading) {
			as.resetForScope(projectID)
			a.collabAuditLoad(as)
		}
	}
}

func (a *App) collabLoadSummary() {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		sum, err := client.WorkspaceSummary(ctx)
		a.update(func() {
			if n.gen != gen || n.session == nil {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.summaryErr = err.Error()
				return
			}
			n.ws.summary = sum
			n.ws.summaryLoaded = true
			n.ws.summaryErr = ""
		})
	}()
}

func (a *App) collabLoadWorkspacePage(kind string, page int) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		var data collab.WorkspacePage
		var err error
		if kind == "reviews" {
			data, err = client.WorkspaceReviews(ctx, page)
		} else {
			data, err = client.WorkspaceTasks(ctx, page)
		}
		a.update(func() {
			if n.gen != gen || n.session == nil {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.wsErr = err.Error()
				return
			}
			n.ws.wsPage = data
			n.ws.wsLoaded = true
			n.ws.wsErr = ""
		})
	}()
}

func (a *App) collabLoadSiteAnnouncements() {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	n.ws.notices.siteRequest++
	request := n.ws.notices.siteRequest
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		data, err := client.SiteAnnouncements(ctx)
		a.update(func() {
			if n.gen != gen || n.session == nil || n.ws.notices.siteRequest != request {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.siteAnnErr = err.Error()
				a.collabRetryNotices()
				return
			}
			a.collabSyncSiteAlert(data)
			n.ws.siteAnn = data
			n.ws.siteAnnLoaded = true
			n.ws.siteAnnErr = ""
		})
	}()
}

func (a *App) collabLoadProjectDescription(projectID string) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		data, err := client.ProjectDescription(ctx, projectID)
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != projectID {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.descErr = err.Error()
				return
			}
			n.ws.desc = &data
			n.ws.descErr = ""
		})
	}()
}

func (a *App) collabLoadProjectAnnouncements(projectID string) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		data, err := client.ProjectAnnouncements(ctx, projectID)
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != projectID {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.projAnnErr = err.Error()
				return
			}
			n.ws.projAnn = &data
			n.ws.projAnnErr = ""
		})
	}()
}

func (a *App) collabLoadProjectKnowledge(projectID, before string) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	if before != "" {
		n.ws.knowLoadingMore = true
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
	go func() {
		defer cancel()
		data, err := client.ProjectKnowledge(ctx, projectID, before)
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != projectID {
				return
			}
			n.ws.knowLoadingMore = false
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.knowErr = err.Error()
				return
			}
			if before == "" || n.ws.know == nil {
				n.ws.know = &data
			} else {
				n.ws.know.Items = append(n.ws.know.Items, data.Items...)
				n.ws.know.NextBefore = data.NextBefore
			}
			n.ws.knowErr = ""
		})
	}()
}

func (a *App) collabLoadGiteaPaths(projectID, dir, prefix string) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	query := dir + prefix
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		data, err := client.ProjectGiteaPaths(ctx, projectID, query)
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != projectID {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.knowGiteaErr = err.Error()
				return
			}
			n.ws.knowGiteaData = &data
			n.ws.knowGiteaErr = ""
		})
	}()
}

func (a *App) collabExecCreateProject(retry bool) {
	n := &a.collab.native
	ws := &n.ws
	if n.session == nil || ws.createBusy {
		return
	}
	name := strings.TrimSpace(ws.createName)
	desc := strings.TrimSpace(ws.createDesc)
	if name == "" {
		ws.createErr = "请输入项目名称。"
		return
	}
	if !retry || ws.createKey == "" {
		ws.createKey = qwPaUUID()
	}
	payload := map[string]string{"name": name}
	if desc != "" {
		payload["description"] = desc
	}
	ws.createBusy = true
	ws.createErr = ""
	gen, client, key := n.gen, n.session.Client, ws.createKey
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
	go func() {
		defer cancel()
		var receipt struct {
			Result json.RawMessage `json:"result"`
		}
		err := client.ExecuteCommand(ctx, "project.create", key, payload, "", &receipt)
		a.update(func() {
			if n.gen != gen {
				return
			}
			ws.createBusy = false
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				var apiErr *collab.APIError
				if !errors.As(err, &apiErr) || apiErr.Status >= 500 {
					ws.createUnknown = true
				}
				ws.createErr = err.Error()
				return
			}
			var created struct {
				ProjectID string `json:"projectId"`
			}
			_ = json.Unmarshal(receipt.Result, &created)
			ws.createOpen = false
			ws.createName = ""
			ws.createDesc = ""
			ws.createKey = ""
			ws.createUnknown = false
			ws.createErr = ""
			a.collabNativeFetchProjects()
			if created.ProjectID != "" {
				a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: created.ProjectID, Tab: "overview", Filter: "active", DeadlineFilter: "all"})
			}
		})
	}()
}

func (a *App) collabMarkNotificationRead(projectID, notifID string) {
	n := &a.collab.native
	ws := &n.ws
	if n.session == nil || ws.marking[notifID] {
		return
	}
	if ws.marking == nil {
		ws.marking = make(map[string]bool)
	}
	ws.marking[notifID] = true
	ws.cmdErr = ""
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		err := client.ExecuteCommand(ctx, "notification.mark_read", qwPaUUID(), map[string]string{
			"projectId":      projectID,
			"notificationId": notifID,
		}, "", nil)
		a.update(func() {
			if n.gen != gen {
				return
			}
			delete(ws.marking, notifID)
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ws.cmdErr = err.Error()
				return
			}
			a.collabDismissAlert(notifID)
			a.collabRefreshNotices()
			a.collabLoadSummary()
		})
	}()
}

func (a *App) collabAckSiteAnnouncement(id string) {
	n := &a.collab.native
	if n.session == nil || id == "" {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		err := client.ExecuteCommand(ctx, "site.announcement.acknowledge", qwPaUUID(), map[string]string{"announcementId": id}, "", nil)
		a.update(func() {
			if n.gen != gen {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.siteAnnErr = err.Error()
				return
			}
			a.collabLoadSiteAnnouncements()
		})
	}()
}

func (a *App) collabPublishSiteAnnouncement() {
	n := &a.collab.native
	ws := &n.ws
	title, body := strings.TrimSpace(ws.siteAnnTitle), strings.TrimSpace(ws.siteAnnBody)
	if n.session == nil || ws.siteAnnBusy || title == "" || body == "" {
		return
	}
	ws.siteAnnBusy = true
	ws.siteAnnErr = ""
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		err := client.ExecuteCommand(ctx, "site.announcement.publish", qwPaUUID(), map[string]string{"title": title, "body": body}, "", nil)
		a.update(func() {
			if n.gen != gen {
				return
			}
			ws.siteAnnBusy = false
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ws.siteAnnErr = err.Error()
				return
			}
			ws.siteAnnTitle = ""
			ws.siteAnnBody = ""
			a.collabLoadSiteAnnouncements()
		})
	}()
}

func (a *App) collabWithdrawSiteAnnouncement(id string) {
	n := &a.collab.native
	ws := &n.ws
	if n.session == nil || ws.siteAnnBusy || id == "" {
		return
	}
	ws.siteAnnBusy = true
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		err := client.ExecuteCommand(ctx, "site.announcement.withdraw", qwPaUUID(), map[string]string{"announcementId": id}, "", nil)
		a.update(func() {
			if n.gen != gen {
				return
			}
			ws.siteAnnBusy = false
			ws.siteAnnWithdrawID = ""
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ws.siteAnnErr = err.Error()
				return
			}
			a.collabLoadSiteAnnouncements()
		})
	}()
}

func (a *App) collabDownloadAttachment(projectID string, att collab.AttachmentView) {
	n := &a.collab.native
	ws := &n.ws
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	saveHook := ws.saveFileHook
	ws.attachNotice = "正在下载 " + att.Name + "…"
	ctx, done := ws.newDownloadCtx(a.collabNativeCtx())
	go func() {
		defer done()
		data, err := client.DownloadFile(ctx, projectID, att.FileID)
		if ctx.Err() != nil {
			return
		}
		if err == nil && saveHook != nil {
			var dest string
			dest, err = saveHook(att.Name, data)
			if err == nil {
				a.update(func() {
					if n.gen == gen && ctx.Err() == nil {
						n.ws.attachNotice = "已保存附件：" + dest
					}
				})
				return
			}
		} else if err == nil {
			// Save into a safe Downloads subfolder without overwriting existing files arbitrarily.
			home, herr := os.UserHomeDir()
			if herr != nil {
				err = herr
			} else {
				dir := filepath.Join(home, "Downloads", "Alma-Collab")
				if err = os.MkdirAll(dir, 0700); err == nil {
					dest := filepath.Join(dir, filepath.Base(att.Name))
					if err = k1DlCopy(strings.NewReader(string(data)), dest); err == nil {
						a.update(func() {
							if n.gen == gen && ctx.Err() == nil {
								n.ws.attachNotice = "已保存附件：" + dest
							}
						})
						return
					}
				}
			}
		}
		a.update(func() {
			if n.gen != gen || ctx.Err() != nil {
				return
			}
			if collab.IsUnauthorized(err) {
				a.collabNativeRevoked()
				return
			}
			n.ws.attachNotice = "下载失败：" + err.Error()
		})
	}()
}

func (a *App) collabOpenLocalWorkspaceLink(projectID, taskID string) {
	s := &a.collab
	n := &s.native
	if n.session == nil || n.session.Session.MustChangePassword || n.ws.preview.client != nil {
		return
	}
	gen, client := n.gen, n.session.Client
	s.links.returnScrollY = n.ws.mainScroll.Y
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		assoc, err := client.Association(ctx, projectID, taskID)
		a.update(func() {
			if n.gen != gen || n.session == nil || n.ws.preview.client != nil {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.errText = "读取关联信息失败：" + err.Error()
				return
			}
			ident := assocToLinkIdentity(assoc)
			s.dropFlow()
			s.links.selection.Epoch++
			s.links.selection.User = ident.User
			s.links.selection.Project = ident.Project
			s.links.selection.Task = ident.Task
			s.links.selection.Version = ident.Version
			s.links.flow = &linkFlow{target: ident}
		})
	}()
}

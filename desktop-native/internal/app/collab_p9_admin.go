package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

type collabPreviewState struct {
	client        *collab.PreviewClient
	sync          *collab.PreviewSync
	state         collab.ProjectSyncState
	summary       *collab.ProjectPreviewSummary
	summaryErr    string
	tab           string // canvas | tasks
	canvas        collabCanvasState
	taskID        string
	detail        *collab.ProjectTaskDetail
	detailBefore  *collab.Int64
	detailLoading bool
	detailErr     string
	detailReqKey  string
	exitBusy      bool
	exitErr       string
	expiryTimer   *time.Timer
	returnEntry   collabNavEntry
	gen           uint64
}

func (ps *collabPreviewState) stop() {
	if ps.expiryTimer != nil {
		ps.expiryTimer.Stop()
		ps.expiryTimer = nil
	}
	if ps.sync != nil {
		s := ps.sync
		ps.sync = nil
		s.Stop()
	}
	if ps.client != nil {
		ps.client.Forget()
		ps.client = nil
	}
	ps.state = collab.ProjectSyncState{}
	ps.summary = nil
	ps.summaryErr = ""
	ps.canvas.reset()
	ps.taskID = ""
	ps.detail = nil
	ps.detailBefore = nil
	ps.detailLoading = false
	ps.detailErr = ""
	ps.detailReqKey = ""
	ps.exitBusy = false
	ps.exitErr = ""
	ps.gen++
}

type collabAuditFilterDraft struct {
	from            string
	through         string
	action          string
	category        string
	result          string
	actorID         string
	targetID        string
	commandID       string
	includeSecurity bool
}

type collabAuditState struct {
	scope       string // "" for global, or projectID
	filter      collabAuditFilterDraft
	applied     collab.AuditFilter
	cursors     []*collab.AuditCursor // stack of page cursors; index 0 is nil
	page        *collab.AuditPage
	loading     bool
	errText     string
	selID       string
	detail      *collab.AuditEntryDetail
	detailErr   string
	detailBusy  bool
	exportBusy  bool
	exportErr   string
	exportNote  string
	requestedAt string
	anonymous   bool
	undo        *collab.ManagedAccount
	undoBusy    bool
}

func (as *collabAuditState) resetForScope(scope string) {
	*as = collabAuditState{
		scope:   scope,
		cursors: []*collab.AuditCursor{nil},
	}
}

type roleDraftState struct {
	active        string // "Owner" | "Member" | "new" | "tools" | <roleID>
	expertMode    bool
	newName       string
	newTemplateID string
	newTZ         bool
	newDue        bool
	newBiz        map[string]bool

	editRoleID string
	editName   string
	editTZ     bool
	editDue    bool
	editBiz    map[string]bool

	assignUserID string
	assignExpiry string

	inheritRoleID string
	directUserID  string
	directDeny    bool
	directExpiry  string

	orderIDs      []string
	orderPermVer  collab.Int64
	orderPreview  *collab.ProjectRoleOrderPreview
	tplRoleID     string
	tplID         string
	tplPreview    *collab.ProjectRoleTemplatePreview
	previewRoles  []collab.ProjectPreviewRole
	previewOptsOK bool
	previewErr    string
}

func (rd *roleDraftState) ensureMaps() {
	if rd.newBiz == nil {
		rd.newBiz = map[string]bool{}
	}
	if rd.editBiz == nil {
		rd.editBiz = map[string]bool{}
	}
}

type collabAdminState struct {
	// Project settings sub-tab & caches (scoped to syncProjID).
	settingsTab     string // general | members | permissions | security | automation | gitea | management
	security        *projectSecurityState
	settingsBusy    bool
	settingsNotice  string
	settingsErr     string
	confirmPassword string
	tzDraft         string
	tzDraftRev      collab.Int64
	tzDraftInit     bool
	memberSearch    string
	memberResults   []collab.ProjectMemberView
	memberSearched  bool
	rosterFileName  string
	rosterBytes     []byte
	rosterWithGitea bool
	rosterPreview   *collab.RosterPreview
	rosterBatchID   string
	rosterGitea     *collab.RosterGiteaStatus
	rosterNotice    string
	roles           roleDraftState
	permExplain     *collab.ProjectPermissionExplanation
	permExplainVer  collab.ProjectPermissionVersion
	permExplainErr  string
	permExplainBusy bool
	automation      *collab.ProjectAutomationView
	automationErr   string
	autoTrigger     string
	autoAllTasks    bool
	autoNodeIDs     map[string]bool
	autoRecipients  map[string]bool
	autoNotifyOwner bool
	giteaBinding    *collab.GiteaBindingView
	giteaOwned      *collab.GiteaOwnedRepositories
	giteaErr        string
	giteaChoice     string
	transferUserID  string
	transferNewName string
	deleteProjName  string
	projAudit       collabAuditState

	// Workspace-level admin states.
	globalAudit  collabAuditState
	accountAudit collabAuditState

	templates       *collab.WorkflowTemplateList
	tplErr          string
	tplBusy         bool
	tplNotice       string
	tplEditingID    string
	tplEditingVer   collab.Int64
	tplDraft        *collab.WorkflowTemplateContent
	tplNodeTitle    string
	tplSelected     string
	tplModuleName   string
	tplDates        [3]string
	tplRoleName     string
	tplEdgeFrom     string
	tplInstID       string
	tplInstName     string
	tplInstDate     string
	tplInstTZ       string
	tplInstDesc     string
	tplDelConfirmID string

	batches             *collab.ProjectBatchList
	batchErr            string
	batchBusy           bool
	batchNotice         string
	batchTplID          string
	batchName           string
	batchCancel         context.CancelFunc
	batchDate           string
	batchTZ             string
	batchPassword       string
	batchRoster         []byte
	batchContinue       string
	batchGroups         []courseGroup
	batchPreviewVersion collab.Int64
	batchPlan           *panelBatchPlan
	batchCreateOpen     bool

	accounts     *collab.ManagedAccountDirectory
	acctErr      string
	acctBusy     bool
	acctNotice   string
	acctLookupIn string
	acctQuery    string
	acctMatches  []collab.ManagedAccountEntry
	acctSelected *collab.ManagedAccount
	acctRenameIn string
	acctPassword string
	acctTempPass string // one-time reset temp password; cleared on route change/logout
	acctPending  string

	platformRoles   *collab.PlatformRoleList
	prErr           string
	prBusy          bool
	prNotice        string
	prPassword      string
	prNewName       string
	prNewCreateProj bool
	prMemberIn      string
	prMemberFound   *collab.PlatformRoleAccount
	prSelectedID    string
	prOrderIDs      []string
	prOrderPreview  *collab.PlatformRoleOrderPreview

	agentTokens     *collab.AgentTokenList
	atErr           string
	atBusy          bool
	atNotice        string
	atName          string
	atWrite         bool
	atManage        bool
	atDays          int
	atProjectIDs    map[string]bool
	atOneTimeSecret string // shown once on creation; cleared on route leave/logout
	atRevokeConfirm string
}

func (ad *collabAdminState) clearSecrets() {
	ad.acctPending = ""
	ad.security = nil
	ad.confirmPassword = ""
	ad.acctPassword = ""
	ad.acctTempPass = ""
	ad.prPassword = ""
	ad.atOneTimeSecret = ""
	ad.batchPassword = ""
}

func (ad *collabAdminState) clearProjectServerCaches() {
	ad.security = nil
	ad.permExplain = nil
	ad.permExplainErr = ""
	ad.permExplainBusy = false
	ad.automation = nil
	ad.automationErr = ""
	ad.giteaBinding = nil
	ad.giteaOwned = nil
	ad.giteaErr = ""
	ad.memberResults = nil
	ad.memberSearched = false
	ad.rosterGitea = nil
	ad.roles.previewOptsOK = false
	ad.roles.previewRoles = nil
	ad.roles.previewErr = ""
}

func (ad *collabAdminState) clearProjectAll() {
	ad.clearProjectServerCaches()
	ad.settingsTab = "general"
	ad.settingsBusy = false
	ad.settingsNotice = ""
	ad.settingsErr = ""
	ad.confirmPassword = ""
	ad.tzDraft = ""
	ad.tzDraftInit = false
	ad.memberSearch = ""
	ad.rosterFileName = ""
	ad.rosterBytes = nil
	ad.rosterPreview = nil
	ad.rosterBatchID = ""
	ad.rosterNotice = ""
	ad.roles = roleDraftState{active: "Owner", tplID: collab.RoleTemplateTimeZoneID}
	ad.roles.ensureMaps()
	ad.autoTrigger = "Submitted"
	ad.autoAllTasks = true
	ad.autoNodeIDs = map[string]bool{}
	ad.autoRecipients = map[string]bool{}
	ad.autoNotifyOwner = true
	ad.giteaChoice = ""
	ad.transferUserID = ""
	ad.transferNewName = ""
	ad.deleteProjName = ""
	ad.projAudit.resetForScope("")
}

func (ad *collabAdminState) resetAll() {
	if ad.batchCancel != nil {
		ad.batchCancel()
	}
	tplKeep := ad.tplDraft
	*ad = collabAdminState{
		settingsTab:     "general",
		autoTrigger:     "Submitted",
		autoAllTasks:    true,
		autoNodeIDs:     map[string]bool{},
		autoRecipients:  map[string]bool{},
		autoNotifyOwner: true,
		atDays:          30,
		atProjectIDs:    map[string]bool{},
		roles:           roleDraftState{active: "Owner", tplID: collab.RoleTemplateTimeZoneID},
		tplDraft:        tplKeep,
	}
	ad.roles.ensureMaps()
	ad.projAudit.resetForScope("")
	ad.globalAudit.resetForScope("")
}

func (ad *collabAdminState) ensureInit() {
	if ad.settingsTab == "" {
		ad.settingsTab = "general"
	}
	if ad.autoTrigger == "" {
		ad.autoTrigger = "Submitted"
	}
	if ad.autoNodeIDs == nil {
		ad.autoNodeIDs = map[string]bool{}
	}
	if ad.autoRecipients == nil {
		ad.autoRecipients = map[string]bool{}
	}
	if ad.atDays == 0 {
		ad.atDays = 30
	}
	if ad.atProjectIDs == nil {
		ad.atProjectIDs = map[string]bool{}
	}
	if len(ad.projAudit.cursors) == 0 {
		ad.projAudit.cursors = []*collab.AuditCursor{nil}
	}
	if len(ad.globalAudit.cursors) == 0 {
		ad.globalAudit.cursors = []*collab.AuditCursor{nil}
	}
	ad.roles.ensureMaps()
}

// Reconcile drafts after an authorized projection refresh: preserve drafts whose
// capability and revision remain valid; drop drafts whose authority was revoked.
func (ws *collabWorkspaceState) reconcileAuthorizedDrafts(a *App, proj *collab.ProjectProjection) {
	if proj == nil {
		return
	}
	if !proj.Capabilities.CanEditGraph || proj.ArchivedAt != nil {
		if ws.canvas.editor != nil {
			ws.canvas.editor = nil
			ws.canvas.nodeNote, ws.canvas.nodeUploads, ws.canvas.draftFiles = nil, nil, nil
			ws.canvas.nodeEditMode = false
			ws.canvas.inspectorKind = ""
			ws.canvas.notice = "编辑权限已失效，草稿已清除。"
		}
	}
	if proj.Capabilities.CanEditDescription == nil || !*proj.Capabilities.CanEditDescription || proj.ArchivedAt != nil {
		ws.descEditing = false
		delete(ws.noteUploads, "description")
		ws.descConflict = nil
	}
	if proj.Capabilities.CanPublishAnnouncements == nil || !*proj.Capabilities.CanPublishAnnouncements || proj.ArchivedAt != nil {
		ws.projAnnComposing = false
		delete(ws.noteUploads, "announcement")
	}
	if !proj.Capabilities.CanEditSettings || (ws.admin.tzDraftInit && ws.admin.tzDraftRev != proj.SettingsRevision) {
		ws.admin.tzDraftInit = false
		ws.admin.tzDraft = proj.TimeZone
		ws.admin.tzDraftRev = proj.SettingsRevision
	}
	if !proj.Capabilities.CanManageRoles {
		ws.admin.roles.orderIDs = nil
		ws.admin.roles.orderPreview = nil
		ws.admin.roles.tplPreview = nil
	}
	if f := a.collab.links.flow; f != nil && f.target.Project == proj.ProjectID {
		if proj.ArchivedAt != nil {
			a.collab.dropFlow()
		} else if f.target.Task != "" {
			found := false
			for _, nd := range proj.Nodes {
				if nd.ID == f.target.Task {
					found = true
					break
				}
			}
			if !found {
				a.collab.dropFlow()
			}
		}
	}
}

// Project Settings Loaders & Commands

func (a *App) collabLoadProjectSettingsData(projectID string) {
	ad := &a.collab.native.ws.admin
	ad.ensureInit()
	proj := a.collab.native.ws.syncState.Projection
	if proj == nil {
		return
	}
	if !ad.tzDraftInit {
		ad.tzDraft = proj.TimeZone
		ad.tzDraftRev = proj.SettingsRevision
		ad.tzDraftInit = true
	}
	if proj.Capabilities.CanManageGitea != nil && *proj.Capabilities.CanManageGitea {
		a.collabLoadGiteaBinding(projectID)
		if proj.Capabilities.CanEditGraph {
			a.collabLoadProjectAutomation(projectID)
		}
	}
	if proj.Capabilities.CanPreviewRoles {
		a.collabLoadPreviewOptions(projectID)
	}
}

func (a *App) collabLoadPreviewOptions(projectID string) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		opts, err := client.PreviewOptions(ctx, projectID)
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != projectID {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.admin.roles.previewErr = collab.DescribeError(err)
				return
			}
			n.ws.admin.roles.previewRoles = opts
			n.ws.admin.roles.previewOptsOK = true
			n.ws.admin.roles.previewErr = ""
		})
	}()
}

func (a *App) collabExecSettingsCmd(cmdType, label, currentPassword string, payload any, onDone func()) {
	n := &a.collab.native
	ws := &n.ws
	ad := &ws.admin
	if n.session == nil || ad.settingsBusy {
		return
	}
	ad.settingsBusy = true
	ad.settingsErr = ""
	ad.settingsNotice = "正在提交：" + label + "…"
	gen, client := n.gen, n.session.Client
	projID := ws.syncProjID
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 15*time.Second)
	go func() {
		defer cancel()
		var receipt collab.CommandReceipt
		err := client.ExecuteCommand(ctx, cmdType, collab.NewUUID(), payload, currentPassword, &receipt)
		a.update(func() {
			if n.gen != gen {
				return
			}
			ad.settingsBusy = false
			ad.confirmPassword = ""
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ad.settingsNotice = ""
				ad.settingsErr = collab.DescribeError(err)
				if ws.projectSync != nil {
					ws.projectSync.RefreshAuthorization()
				}
				return
			}
			ad.settingsErr = ""
			ad.settingsNotice = label + "已保存。"
			if onDone != nil {
				onDone()
			}
			if ws.projectSync != nil && projID != "" {
				ws.projectSync.RefreshAuthorization()
			}
		})
	}()
}

func (a *App) collabSearchMembers(projectID, prefix string) {
	n := &a.collab.native
	ad := &n.ws.admin
	if n.session == nil || ad.settingsBusy {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		res, err := client.SearchProjectMembers(ctx, projectID, strings.TrimSpace(prefix))
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != projectID || ad.memberSearch != prefix {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ad.settingsErr = collab.DescribeError(err)
				return
			}
			ad.memberResults = res
			ad.memberSearched = true
			ad.settingsErr = ""
		})
	}()
}

func (a *App) collabExplainPermissions(projectID string) {
	n := &a.collab.native
	ad := &n.ws.admin
	if n.session == nil || ad.permExplainBusy {
		return
	}
	ad.permExplainBusy = true
	ad.permExplainErr = ""
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		res, err := client.ExplainProjectPermissions(ctx, projectID)
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != projectID {
				return
			}
			ad.permExplainBusy = false
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ad.permExplainErr = collab.DescribeError(err)
				return
			}
			ad.permExplain = &res
			ad.permExplainVer = res.PermissionVersion
		})
	}()
}

func (a *App) collabLoadProjectAutomation(projectID string) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		res, err := client.ProjectAutomation(ctx, projectID)
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != projectID {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.admin.automationErr = collab.DescribeError(err)
				return
			}
			n.ws.admin.automation = &res
			n.ws.admin.automationErr = ""
		})
	}()
}

func (a *App) collabLoadGiteaBinding(projectID string) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		res, err := client.GiteaBinding(ctx, projectID)
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != projectID {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.admin.giteaErr = collab.DescribeError(err)
				return
			}
			n.ws.admin.giteaBinding = &res
			n.ws.admin.giteaErr = ""
			if res.Repository != nil && n.ws.admin.giteaChoice == "" {
				n.ws.admin.giteaChoice = *res.Repository
			}
			if res.OwnedRepositories {
				a.collabLoadGiteaOwned(projectID)
			}
		})
	}()
}

func (a *App) collabLoadGiteaOwned(projectID string) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		res, err := client.GiteaOwnedRepositories(ctx)
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != projectID {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				return
			}
			n.ws.admin.giteaOwned = &res
		})
	}()
}

// Roster Import helpers

func (a *App) collabSaveBytes(name string, data []byte, onDone func(string), onErr func(error)) {
	n := &a.collab.native
	ws := &n.ws
	saveHook := ws.saveFileHook
	gen := n.gen
	ctx, done := ws.newDownloadCtx(a.collabNativeCtx())
	go func() {
		defer done()
		if ctx.Err() != nil {
			return
		}
		var dest string
		var err error
		if saveHook != nil {
			dest, err = saveHook(name, data)
		} else {
			home, herr := os.UserHomeDir()
			if herr != nil {
				err = herr
			} else {
				dir := filepath.Join(home, "Downloads", "Alma-Collab")
				if err = os.MkdirAll(dir, 0700); err == nil {
					dest = filepath.Join(dir, filepath.Base(name))
					err = os.WriteFile(dest, data, 0600)
				}
			}
		}
		a.update(func() {
			if n.gen != gen || ctx.Err() != nil {
				return
			}
			if err != nil {
				if onErr != nil {
					onErr(err)
				}
				return
			}
			if onDone != nil {
				onDone(dest)
			}
		})
	}()
}

func (a *App) collabDownloadRosterTemplate(projectID string) {
	n := &a.collab.native
	ws := &n.ws
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, done := ws.newDownloadCtx(a.collabNativeCtx())
	go func() {
		defer done()
		data, err := client.RosterTemplate(ctx, projectID)
		a.update(func() {
			if n.gen != gen || ctx.Err() != nil {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ws.admin.settingsErr = collab.DescribeError(err)
				return
			}
			a.collabSaveBytes("collabpanel-roster.csv", data,
				func(dest string) { ws.admin.rosterNotice = "已保存名单模板：" + dest },
				func(e error) { ws.admin.settingsErr = "保存模板失败：" + e.Error() })
		})
	}()
}

func (a *App) collabPickRosterFile() {
	n := &a.collab.native
	course := n.ws.current() != nil && n.ws.current().Kind == routeBatches
	ws := &n.ws
	pickHook := ws.pickFileHook
	win := a.win
	gen := n.gen
	go func() {
		var name string
		var data []byte
		var err error
		if pickHook != nil {
			name, data, err = pickHook()
		} else {
			paths, derr := mygo.Dialog.Open(mygo.OpenDialogOptions{
				Parent:  win,
				Title:   "选择名单文件（CSV/XLSX）",
				Filters: []mygo.FileFilter{{Name: "Roster", Extensions: []string{"csv", "xlsx"}}},
			})
			if derr != nil || len(paths) == 0 || paths[0] == "" {
				return
			}
			name = filepath.Base(paths[0])
			data, err = os.ReadFile(paths[0])
		}
		a.update(func() {
			if n.gen != gen {
				return
			}
			if err != nil {
				if course {
					ws.admin.batchErr = "读取名单失败：" + err.Error()
				} else {
					ws.admin.settingsErr = "读取名单失败：" + err.Error()
				}
				return
			}
			if course {
				if cur := ws.current(); cur == nil || cur.Kind != routeBatches || !ws.admin.batchCreateOpen || ws.admin.batchBusy {
					return
				}
				ws.admin.batchGroups = nil
				ws.admin.batchRoster = nil
				if !strings.EqualFold(filepath.Ext(name), ".csv") {
					ws.admin.batchErr = "批量生成只支持 CSV 课程名单。"
					return
				}
				ws.admin.batchErr = ""
				ws.admin.batchRoster = data
				return
			}
			ws.admin.rosterFileName = name
			ws.admin.rosterBytes = data
			ws.admin.rosterPreview = nil
			ws.admin.rosterNotice = "已选择名单：" + name
		})
	}()
}

func (a *App) collabPreviewRoster(projectID string) {
	n := &a.collab.native
	ad := &n.ws.admin
	if n.session == nil || len(ad.rosterBytes) == 0 || ad.settingsBusy {
		return
	}
	ad.settingsBusy = true
	ad.settingsErr = ""
	gen, client := n.gen, n.session.Client
	name, data, withGitea := ad.rosterFileName, ad.rosterBytes, ad.rosterWithGitea
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 90*time.Second)
	go func() {
		defer cancel()
		prev, err := client.PreviewRoster(ctx, projectID, name, data, withGitea)
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != projectID {
				return
			}
			ad.settingsBusy = false
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ad.settingsErr = collab.DescribeError(err)
				return
			}
			ad.rosterPreview = &prev
			ad.rosterNotice = fmt.Sprintf("预览完成：共 %d 行。", len(prev.Rows))
		})
	}()
}

func (a *App) collabCommitRoster(projectID string) {
	n := &a.collab.native
	ws := &n.ws
	ad := &ws.admin
	if n.session == nil || ad.rosterPreview == nil || ad.rosterPreview.Token == nil || ad.settingsBusy {
		return
	}
	ad.settingsBusy = true
	ad.settingsErr = ""
	gen, client := n.gen, n.session.Client
	name, data := ad.rosterFileName, ad.rosterBytes
	tok, pw := *ad.rosterPreview.Token, ad.confirmPassword
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 90*time.Second)
	go func() {
		defer cancel()
		res, err := client.CommitRoster(ctx, projectID, name, data, tok, pw)
		a.update(func() {
			if n.gen != gen || ws.syncProjID != projectID {
				return
			}
			ad.settingsBusy = false
			ad.confirmPassword = ""
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				var apiErr *collab.APIError
				if errors.As(err, &apiErr) && apiErr.Code == "ROSTER_PREVIEW_STALE" {
					ad.rosterPreview = nil
				}
				ad.settingsErr = collab.DescribeError(err)
				return
			}
			ad.rosterPreview = nil
			ad.rosterNotice = fmt.Sprintf("名单已提交：新建 %d，复用 %d，新增成员 %d，分配角色 %d。",
				res.Receipt.CreatedAccounts, res.Receipt.ReusedAccounts, res.Receipt.AddedMembers, res.Receipt.AssignedRoles)
			if res.GiteaBatch != nil && *res.GiteaBatch != "" {
				ad.rosterBatchID = *res.GiteaBatch
				a.collabLoadRosterGitea(projectID, *res.GiteaBatch)
			}
			if len(res.InitialAccounts) > 0 {
				var sb strings.Builder
				sb.WriteString("\uFEFF学号\t初始密码\r\n")
				for _, acc := range res.InitialAccounts {
					sb.WriteString(acc.UserName)
					sb.WriteByte('\t')
					sb.WriteString(acc.InitialPassword)
					sb.WriteString("\r\n")
				}
				a.collabSaveBytes("collabpanel-initial-accounts.tsv", []byte(sb.String()),
					func(dest string) { ad.rosterNotice += " 初始账号单已保存：" + dest },
					func(e error) { ad.settingsErr = "保存初始账号单失败：" + e.Error() })
			}
			if ws.projectSync != nil {
				ws.projectSync.RefreshAuthorization()
			}
		})
	}()
}

func (a *App) collabLoadRosterGitea(projectID, batchID string) {
	n := &a.collab.native
	if n.session == nil || batchID == "" {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		res, err := client.RosterGiteaStatus(ctx, projectID, batchID)
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != projectID {
				return
			}
			if err != nil {
				return
			}
			n.ws.admin.rosterGitea = &res
		})
	}()
}

// Role Preview Lifecycle (Strictly Isolated)

func (a *App) collabStartRolePreview(projectID string, roleKeys []string, returnEntry collabNavEntry) {
	n := &a.collab.native
	ws := &n.ws
	if n.session == nil || len(roleKeys) == 0 {
		return
	}
	// Strictly isolate preview: drop any AI/link flow and abort in-flight downloads.
	a.collab.dropFlow()
	ws.cancelActiveDownloads()
	ws.preview.stop()
	ws.admin.roles.previewErr = ""
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
	go func() {
		defer cancel()
		pc, err := client.StartPreview(ctx, projectID, roleKeys)
		if err != nil {
			a.update(func() {
				if n.gen != gen {
					return
				}
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ws.admin.roles.previewErr = collab.DescribeError(err)
			})
			return
		}
		a.update(func() {
			if n.gen != gen {
				go pc.End(context.Background())
				return
			}
			pv := &ws.preview
			pv.stop()
			a.collab.stopAvatar()
			pv.client = pc
			pv.tab = "canvas"
			pv.returnEntry = returnEntry
			pv.state = collab.ProjectSyncState{Phase: collab.SyncLoading}
			pvGen := pv.gen
			ps := collab.NewPreviewSync(pc, collab.ProjectSyncOptions{
				OnChange: func(st collab.ProjectSyncState) {
					a.update(func() {
						if n.gen != gen || pv.gen != pvGen {
							return
						}
						pv.state = st
						if st.Phase == collab.SyncSessionExpired {
							a.collabExitRolePreview(false)
							a.collabNativeRevoked()
							return
						}
						if st.Phase == collab.SyncRevoked {
							pv.detail = nil
							pv.taskID = ""
							pv.summary = nil
							return
						}
						if st.Projection != nil && pv.taskID != "" {
							found := false
							for _, nd := range st.Projection.Nodes {
								if nd.ID == pv.taskID {
									found = true
									break
								}
							}
							if !found {
								pv.taskID = ""
								pv.detail = nil
							}
						}
					})
				},
				OnClearAuthorized: func(_ *collab.ProjectProjection, _ collab.SyncPhase) {
					a.update(func() {
						if n.gen != gen || pv.gen != pvGen {
							return
						}
						pv.detail = nil
						pv.detailReqKey = ""
						pv.detailLoading = false
						pv.detailErr = ""
					})
				},
			})
			pv.sync = ps
			ps.Start()
			if rem := time.Until(pc.ExpiresAt()); rem > 0 {
				pv.expiryTimer = time.AfterFunc(rem, func() {
					a.update(func() {
						if n.gen != gen || pv.gen != pvGen {
							return
						}
						a.collabExitRolePreview(false)
					})
				})
			}
			a.collabLoadPreviewSummary()
		})
	}()
}

func (a *App) collabLoadPreviewSummary() {
	n := &a.collab.native
	pv := &n.ws.preview
	if pv.client == nil {
		return
	}
	pc, gen, pvGen := pv.client, n.gen, pv.gen
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		sum, err := pc.Summary(ctx)
		a.update(func() {
			if n.gen != gen || pv.gen != pvGen {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabExitRolePreview(false)
					a.collabNativeRevoked()
					return
				}
				pv.summaryErr = collab.DescribeError(err)
				return
			}
			pv.summary = &sum
			pv.summaryErr = ""
		})
	}()
}

func (a *App) collabEnsurePreviewTaskDetail(nodeID string) {
	n := &a.collab.native
	pv := &n.ws.preview
	if pv.client == nil || pv.state.Projection == nil || nodeID == "" {
		return
	}
	beforeStr := ""
	if pv.detailBefore != nil {
		beforeStr = strconv.FormatInt(int64(*pv.detailBefore), 10)
	}
	key := fmt.Sprintf("%s:%d:%s", nodeID, pv.state.Projection.Seq, beforeStr)
	if pv.detailReqKey == key {
		return
	}
	pv.detailReqKey = key
	pv.detailLoading = true
	pv.detailErr = ""
	pc, gen, pvGen := pv.client, n.gen, pv.gen
	var beforePtr *collab.Int64
	if pv.detailBefore != nil {
		cp := *pv.detailBefore
		beforePtr = &cp
	}
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		detail, err := pc.TaskDetail(ctx, nodeID, beforePtr)
		a.update(func() {
			if n.gen != gen || pv.gen != pvGen || pv.detailReqKey != key {
				return
			}
			pv.detailLoading = false
			if err != nil {
				pv.detailErr = collab.DescribeError(err)
				return
			}
			pv.detail = &detail
		})
	}()
}

func (a *App) collabExitRolePreview(skipServer bool) {
	ws := &a.collab.native.ws
	ws.cancelActiveDownloads()
	pc := ws.preview.client
	ws.preview.stop()
	if pc != nil && !skipServer {
		a.wakeAvatar()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = pc.End(ctx)
		}()
	}
}

// Shared Audit Loaders & Export (Global when scope == "", Project when scope != "")

func (a *App) collabAuditLoad(as *collabAuditState) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	var before *collab.AuditCursor
	if len(as.cursors) > 0 {
		before = as.cursors[len(as.cursors)-1]
	}
	as.requestedAt = collab.NewUUID()
	request := as.requestedAt
	as.page = nil
	as.detailBusy = false
	as.loading = true
	as.errText = ""
	as.selID = ""
	as.detail = nil
	gen, client := n.gen, n.session.Client
	scope, filter := as.scope, as.applied
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
	go func() {
		defer cancel()
		page, err := client.ListAudit(ctx, scope, filter, before)
		a.update(func() {
			if n.gen != gen || request != as.requestedAt {
				return
			}
			as.loading = false
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				as.errText = collab.DescribeError(err)
				return
			}
			as.page = &page
		})
	}()
}

func (a *App) collabAuditLoadDetail(as *collabAuditState, auditID string) {
	n := &a.collab.native
	if n.session == nil || auditID == "" {
		return
	}
	as.selID = auditID
	as.undo = nil
	as.detailBusy = true
	as.detailErr = ""
	as.detail = nil
	gen, client := n.gen, n.session.Client
	scope, incSec := as.scope, as.applied.IncludeSecurity
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		d, err := client.AuditEntryDetail(ctx, scope, auditID, incSec)
		a.update(func() {
			if n.gen != gen || as.selID != auditID {
				return
			}
			as.detailBusy = false
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				as.detailErr = collab.DescribeError(err)
				return
			}
			as.detail = &d
		})
	}()
}

func (a *App) collabAuditExport(as *collabAuditState) {
	n := &a.collab.native
	ws := &n.ws
	if n.session == nil || as.exportBusy {
		return
	}
	as.exportBusy = true
	as.exportErr = ""
	as.exportNote = ""
	gen, client := n.gen, n.session.Client
	scope, filter := as.scope, as.applied
	ctx, done := ws.newDownloadCtx(a.collabNativeCtx())
	go func() {
		defer done()
		csvBytes, err := client.ExportAudit(ctx, scope, filter)
		a.update(func() {
			if n.gen != gen || ctx.Err() != nil {
				as.exportBusy = false
				return
			}
			if err != nil {
				as.exportBusy = false
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				as.exportErr = collab.DescribeError(err)
				return
			}
			a.collabSaveBytes("collabpanel-audit.csv", csvBytes,
				func(dest string) {
					as.exportBusy = false
					as.exportNote = "已导出审计 CSV：" + dest
				},
				func(e error) {
					as.exportBusy = false
					as.exportErr = "保存 CSV 失败：" + e.Error()
				})
		})
	}()
}

// Templates, Batches, Accounts, Platform Roles & Agent Tokens Loaders

func (a *App) collabLoadTemplates() {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		res, err := client.ListWorkflowTemplates(ctx)
		a.update(func() {
			if n.gen != gen {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.admin.tplErr = collab.DescribeError(err)
				return
			}
			n.ws.admin.templates = &res
			n.ws.admin.tplErr = ""
		})
	}()
}

func (a *App) collabLoadBatches() {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		res, err := client.ListProjectBatches(ctx)
		a.update(func() {
			if n.gen != gen {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.admin.batchErr = collab.DescribeError(err)
				return
			}
			n.ws.admin.batches = &res
			n.ws.admin.batchErr = ""
		})
	}()
}

func (a *App) collabLoadManagedAccounts() {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		res, err := client.ListManagedAccounts(ctx)
		a.update(func() {
			if n.gen != gen {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.admin.acctErr = collab.DescribeError(err)
				return
			}
			n.ws.admin.accounts = &res
			n.ws.admin.acctQuery = ""
			n.ws.admin.acctMatches = nil
			n.ws.admin.acctErr = ""
		})
	}()
}

func (a *App) collabLoadPlatformRoles() {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		res, err := client.ListPlatformRoles(ctx)
		a.update(func() {
			if n.gen != gen {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.admin.prErr = collab.DescribeError(err)
				return
			}
			n.ws.admin.platformRoles = &res
			n.ws.admin.prErr = ""
		})
	}()
}

func (a *App) collabLoadAgentTokens() {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		res, err := client.ListAgentTokens(ctx)
		a.update(func() {
			if n.gen != gen {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.ws.admin.atErr = collab.DescribeError(err)
				return
			}
			n.ws.admin.agentTokens = &res
			n.ws.admin.atErr = ""
		})
	}()
}

func (a *App) collabExecWorkspaceCmd(cmdType, label, currentPassword string, payload any, onDone func(json.RawMessage)) {
	n := &a.collab.native
	ad := &n.ws.admin
	if n.session == nil || ad.tplBusy {
		return
	}
	ad.tplBusy = true
	ad.tplErr = ""
	gen, client := n.gen, n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 15*time.Second)
	go func() {
		defer cancel()
		var receipt collab.CommandReceipt
		err := client.ExecuteCommand(ctx, cmdType, collab.NewUUID(), payload, currentPassword, &receipt)
		a.update(func() {
			if n.gen != gen {
				return
			}
			ad.tplBusy = false
			ad.prPassword = ""
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ad.tplErr = collab.DescribeError(err)
				ad.prErr = collab.DescribeError(err)
				return
			}
			ad.tplNotice = label + "成功。"
			if onDone != nil {
				onDone(receipt.Result)
			}
		})
	}()
}

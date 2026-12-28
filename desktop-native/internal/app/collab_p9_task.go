package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/egoist/mygo"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

type taskDetailKey struct {
	projID       string
	nodeID       string
	version      collab.Int64
	graphRev     collab.Int64
	archRev      collab.Int64
	commentCount int
	workCount    int
	signoffCount int
	signedCount  int
	hasBefore    bool
	before       collab.Int64
}

type pendingTaskCmd struct {
	cmdType        string
	idempotencyKey string
	payload        any
	label          string
	summary        string
	unknown        bool
	verified       bool
	verifyNote     string
	remoteSeq      collab.Int64
	remoteVersion  collab.Int64
	clearScope     string // "submission" | "comment" | "review" | "milestone" | ""
	onDone         func()
}

type uploadQueues map[string][]*pendingUpload

func (q uploadQueues) full(scope string) bool {
	if scope == "submission" {
		return len(q[scope]) >= 20
	}
	return len(q[scope]) >= 10
}

// A project editor must not lose its files when a task drawer opens or resets.
func (ws *collabWorkspaceState) queues(scope string) uploadQueues {
	switch scope {
	case "description", "announcement":
		if ws.noteUploads == nil {
			ws.noteUploads = make(uploadQueues)
		}
		return ws.noteUploads
	case "node-description":
		return ws.canvas.nodeUploads
	default:
		ws.task.ensureMaps()
		return ws.task.uploads
	}
}

func (q uploadQueues) restore(scope string, files []collab.AttachmentView) {
	delete(q, scope)
	for _, file := range files {
		q[scope] = append(q[scope], &pendingUpload{id: file.FileID, fileName: file.Name, attachment: &file})
	}
}

type pendingUpload struct {
	id              string
	fileName        string
	content         []byte
	idempotencyKey  string
	expectedVersion *collab.Int64 // non-nil only for "submission"
	attachment      *collab.AttachmentView
	busy            bool
	errText         string
	expired         bool
}

type collabTaskDrawerState struct {
	activeNodeID string
	requestedKey taskDetailKey
	hasRequested bool
	loadedKey    taskDetailKey
	hasLoaded    bool
	detail       *collab.ProjectTaskDetail
	loading      bool
	errText      string
	before       *collab.Int64

	gateTimer   *time.Timer
	gateExpired bool
	gateForKey  string

	pending   *pendingTaskCmd
	busy      bool
	notice    string
	actionErr string

	// Scoped attachment upload queues: "submission", "comment", "review", "milestone".
	uploads uploadQueues

	// Form buffers (reset when switching nodeID).
	subNote        string
	subLink        string
	subManualPRURL string
	subConfirm     bool

	commentBody   string
	knowledgeNote string

	reviewApprove        bool
	reviewReason         string
	reviewDraftLoadedFor string
	reviewScopeConfirm   bool

	reopenReason string
	gateReason   string

	planSource, dueSource string
	scheduleZone          string
	planLocal             string
	dueLocal              string
	shiftDownstream       bool

	milestoneNote string

	assignDraft    map[string]bool
	assignPrimary  string
	assignDeputies map[string]bool
	assignInitFor  string

	accessLimited bool
	accessViewers map[string]bool
	accessInitFor string

	signersDraft map[string]bool

	workMinutes string
	workDate    string
	workNote    string

	deleteConfirmName string
	lastCodeRef       *collabCodeSelectionRef

	// Collapsible section toggles.
	showHistory  bool
	showActivity bool
	showWork     bool
	showAssign   bool
	showAccess   bool
	showSchedule bool
	showSigners  bool
	showDanger   bool
}

// Bind each input to its own server value. Unrelated SSE updates must not discard an edit.
func (ts *collabTaskDrawerState) bindSchedule(task *collab.ProjectTaskView, zone string) bool {
	value := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	plan, due := value(task.PlannedStartAt), value(task.DueAt)
	if zone != "" && ts.scheduleZone == zone && plan == ts.planSource && due == ts.dueSource {
		return true
	}
	loc, err := time.LoadLocation(zone)
	if err != nil || zone == "" {
		return false
	}
	local := func(raw string) (string, bool) {
		if raw == "" {
			return "", true
		}
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return "", false
		}
		return t.In(loc).Format("2006-01-02T15:04:05.999"), true
	}
	p, ok := local(plan)
	if !ok {
		return false
	}
	d, ok := local(due)
	if !ok {
		return false
	}
	if ts.scheduleZone != zone || ts.planSource != plan {
		ts.planLocal, ts.planSource = p, plan
	}
	if ts.scheduleZone != zone || ts.dueSource != due {
		ts.dueLocal, ts.dueSource = d, due
		ts.shiftDownstream = false
	}
	ts.scheduleZone = zone
	return true
}

func (ts *collabTaskDrawerState) stopTimer() {
	if ts.gateTimer != nil {
		ts.gateTimer.Stop()
		ts.gateTimer = nil
	}
}

func (ts *collabTaskDrawerState) reset() {
	ts.stopTimer()
	*ts = collabTaskDrawerState{
		uploads:        map[string][]*pendingUpload{},
		assignDraft:    map[string]bool{},
		assignDeputies: map[string]bool{},
		accessViewers:  map[string]bool{},
		reviewApprove:  true,
		showSchedule:   true,
	}
}

// clearForResync clears cached server detail during an authorized SyncResync while
// retaining an in-flight/unknown-outcome pending command so the user can verify & retry
// with its original idempotencyKey. SyncRevoked/SyncSessionExpired still call full reset().
func (ts *collabTaskDrawerState) clearForResync() {
	keepPending := ts.pending != nil && ts.pending.unknown
	pend := ts.pending
	nodeID := ts.activeNodeID
	notice := ts.notice
	actionErr := ts.actionErr
	codeRef := ts.lastCodeRef
	ts.stopTimer()
	ts.hasRequested = false
	ts.hasLoaded = false
	ts.loading = false
	ts.detail = nil
	ts.errText = ""
	if codeRef != nil && codeRef.TaskID == nodeID {
		ts.lastCodeRef = codeRef
	} else {
		ts.lastCodeRef = nil
	}
	if !keepPending {
		ts.pending = nil
		ts.uploads = map[string][]*pendingUpload{}
	} else {
		ts.activeNodeID = nodeID
		ts.pending = pend
		ts.notice = notice
		ts.actionErr = actionErr
	}
}

func (ts *collabTaskDrawerState) resetForNode(nodeID string) {
	ts.stopTimer()
	*ts = collabTaskDrawerState{
		activeNodeID:   nodeID,
		uploads:        map[string][]*pendingUpload{},
		assignDraft:    map[string]bool{},
		assignDeputies: map[string]bool{},
		accessViewers:  map[string]bool{},
		reviewApprove:  true,
		showSchedule:   true,
	}
}

func (ts *collabTaskDrawerState) ensureMaps() {
	if ts.uploads == nil {
		ts.uploads = map[string][]*pendingUpload{}
	}
	if ts.assignDraft == nil {
		ts.assignDraft = map[string]bool{}
	}
	if ts.assignDeputies == nil {
		ts.assignDeputies = map[string]bool{}
	}
	if ts.accessViewers == nil {
		ts.accessViewers = map[string]bool{}
	}
}

func (ts *collabTaskDrawerState) uploadedIDs(scope string) []string {
	return ts.uploads.ids(scope)
}

func (q uploadQueues) ids(scope string) []string {
	ids := make([]string, 0, len(q[scope]))
	for _, u := range q[scope] {
		if u.attachment != nil && u.attachment.FileID != "" {
			ids = append(ids, u.attachment.FileID)
		}
	}
	return ids
}

func (ts *collabTaskDrawerState) hasBusyUpload(scope string) bool {
	return ts.uploads.blocked(scope)
}

func (q uploadQueues) blocked(scope string) bool {
	for _, u := range q[scope] {
		if u.busy || u.errText != "" {
			return true
		}
	}
	return false
}

func (ts *collabTaskDrawerState) clearUploads(scope string) {
	if scope != "" && ts.uploads != nil {
		delete(ts.uploads, scope)
	}
}

func makeTaskDetailKey(proj *collab.ProjectProjection, node *collab.ProjectTaskView, before *collab.Int64) taskDetailKey {
	signed := 0
	for _, s := range node.Signoffs {
		if s.SignedAt != nil && *s.SignedAt != "" {
			signed++
		}
	}
	workCount := 0
	for _, w := range node.WorkTotals {
		workCount += w.Minutes
	}
	k := taskDetailKey{
		projID:       proj.ProjectID,
		nodeID:       node.ID,
		version:      node.Version,
		graphRev:     proj.GraphRevision,
		archRev:      proj.ArchiveRevision,
		commentCount: node.CommentCount,
		workCount:    workCount,
		signoffCount: len(node.Signoffs),
		signedCount:  signed,
	}
	if before != nil {
		k.hasBefore = true
		k.before = *before
	}
	return k
}

func (a *App) collabEnsureTaskDetail(proj *collab.ProjectProjection, node *collab.ProjectTaskView) {
	n := &a.collab.native
	ts := &n.ws.task
	if node.ID != ts.activeNodeID {
		ts.resetForNode(node.ID)
	}
	ts.ensureMaps()
	key := makeTaskDetailKey(proj, node, ts.before)
	if ts.hasRequested && ts.requestedKey == key {
		return
	}
	if n.session == nil {
		return
	}
	// Record requestedKey BEFORE launching the request so a 404/error never causes an infinite loop.
	ts.requestedKey = key
	ts.hasRequested = true
	ts.loading = true
	ts.errText = ""
	gen := n.gen
	client := n.session.Client
	projID, nodeID := proj.ProjectID, node.ID
	var beforePtr *collab.Int64
	if ts.before != nil {
		cp := *ts.before
		beforePtr = &cp
	}
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
	go func() {
		defer cancel()
		detail, err := client.TaskDetail(ctx, projID, nodeID, beforePtr)
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != projID || ts.activeNodeID != nodeID || ts.requestedKey != key {
				return
			}
			ts.loading = false
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ts.errText = collab.DescribeError(err)
				return
			}
			ts.errText = ""
			// Append older history/validations when paginating with before.
			if beforePtr != nil && ts.detail != nil && ts.detail.Task.ID == nodeID {
				seenSub := map[string]bool{}
				for _, h := range ts.detail.History {
					seenSub[h.ID] = true
				}
				mergedH := append([]collab.TaskSubmissionView{}, ts.detail.History...)
				for _, h := range detail.History {
					if !seenSub[h.ID] {
						mergedH = append(mergedH, h)
					}
				}
				seenVal := map[string]bool{}
				for _, v := range ts.detail.Validations {
					seenVal[v.SubmissionID+":"+strconv.FormatInt(int64(v.DecidedVersion), 10)] = true
				}
				mergedV := append([]collab.TaskValidationView{}, ts.detail.Validations...)
				for _, v := range detail.Validations {
					vk := v.SubmissionID + ":" + strconv.FormatInt(int64(v.DecidedVersion), 10)
					if !seenVal[vk] {
						mergedV = append(mergedV, v)
					}
				}
				detail.History = mergedH
				detail.Validations = mergedV
			}
			ts.detail = &detail
			ts.loadedKey = key
			ts.hasLoaded = true
			a.collabSyncTaskDerivedState(gen, projID, nodeID, &detail)
		})
	}()
}

func (a *App) collabSyncTaskDerivedState(gen uint64, projID, nodeID string, detail *collab.ProjectTaskDetail) {
	ts := &a.collab.native.ws.task
	// Load review draft once per submission ID if present.
	curSub := ""
	if detail.CurrentSubmissionID != nil {
		curSub = *detail.CurrentSubmissionID
	}
	if detail.ReviewDraft != nil && curSub != "" && ts.reviewDraftLoadedFor != curSub {
		ts.reviewApprove = detail.ReviewDraft.Approve
		ts.reviewReason = detail.ReviewDraft.Reason
		ts.reviewDraftLoadedFor = curSub
	}
	// Initialize assignee editor when switching node.
	if ts.assignInitFor != nodeID {
		ts.assignInitFor = nodeID
		ts.assignDraft = map[string]bool{}
		for _, uid := range detail.Task.AssigneeIDs {
			ts.assignDraft[uid] = true
		}
		if detail.Task.PrimaryAssigneeID != nil {
			ts.assignPrimary = *detail.Task.PrimaryAssigneeID
		} else {
			ts.assignPrimary = ""
		}
		ts.assignDeputies = map[string]bool{}
		for _, uid := range detail.Task.DeputyAssigneeIDs {
			ts.assignDeputies[uid] = true
		}
	}
	if ts.accessInitFor != nodeID {
		ts.accessInitFor = nodeID
		ts.accessLimited = detail.Task.AccessLimited
		ts.accessViewers = map[string]bool{}
		for _, uid := range detail.Task.ViewerIDs {
			ts.accessViewers[uid] = true
		}
	}
	if ts.workDate == "" {
		tz := "UTC"
		if a.collab.native.ws.syncState.Projection != nil && a.collab.native.ws.syncState.Projection.TimeZone != "" {
			tz = a.collab.native.ws.syncState.Projection.TimeZone
		}
		loc, err := time.LoadLocation(tz)
		if err != nil {
			loc = time.UTC
		}
		ts.workDate = time.Now().In(loc).Format("2006-01-02")
	}
	// Arm GateOverride expiry timer.
	if detail.GateOverride != nil && detail.GateOverride.RemainingMilliseconds > 0 {
		goKey := nodeID + ":" + detail.GateOverride.ExpiresAt
		if ts.gateForKey != goKey {
			ts.stopTimer()
			ts.gateForKey = goKey
			ts.gateExpired = false
			ms := detail.GateOverride.RemainingMilliseconds
			ts.gateTimer = time.AfterFunc(time.Duration(ms)*time.Millisecond, func() {
				a.update(func() {
					if a.collab.native.gen != gen || a.collab.native.ws.syncProjID != projID || ts.activeNodeID != nodeID || ts.gateForKey != goKey {
						return
					}
					ts.gateExpired = true
					ts.hasRequested = false
				})
			})
		}
	} else {
		ts.stopTimer()
		ts.gateForKey = ""
		ts.gateExpired = false
	}
}

func (a *App) collabForceReloadTaskDetail() {
	ts := &a.collab.native.ws.task
	ts.hasRequested = false
	if proj := a.collab.native.ws.syncState.Projection; proj != nil && ts.activeNodeID != "" {
		for i := range proj.Nodes {
			if proj.Nodes[i].ID == ts.activeNodeID {
				a.collabEnsureTaskDetail(proj, &proj.Nodes[i])
				return
			}
		}
	}
}

// collabExecTaskCmd sends a task mutation command with idempotency tracking and lost-receipt recovery.
func (a *App) collabExecTaskCmd(cmdType, label, summary, clearScope string, payload any, onDone func()) {
	ts := &a.collab.native.ws.task
	if ts.busy {
		return
	}
	if ts.pending != nil && ts.pending.unknown {
		ts.actionErr = "上一个操作的结果未知，请先核实远端状态并处理挂起请求。"
		return
	}
	p := &pendingTaskCmd{
		cmdType:        cmdType,
		idempotencyKey: collab.NewUUID(),
		payload:        payload,
		label:          label,
		summary:        summary,
		clearScope:     clearScope,
		onDone:         onDone,
	}
	a.collabRunTaskCmd(p)
}

func (a *App) collabRunTaskCmd(p *pendingTaskCmd) {
	n := &a.collab.native
	ws := &n.ws
	ts := &ws.task
	if n.session == nil || ts.busy {
		return
	}
	projID := ws.syncProjID
	nodeID := ts.activeNodeID
	gen := n.gen
	client := n.session.Client
	ts.busy = true
	ts.actionErr = ""
	ts.notice = "正在提交：" + p.label + "…"
	ts.pending = p

	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 20*time.Second)
	go func() {
		defer cancel()
		var receipt collab.CommandReceipt
		err := client.ExecuteCommand(ctx, p.cmdType, p.idempotencyKey, p.payload, "", &receipt)
		a.update(func() {
			if n.gen != gen {
				return
			}
			ts.busy = false
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				if collab.IsUncertainCommandError(err) {
					// Recovery actions are above the form that submitted the command.
					if ts.activeNodeID == nodeID && ws.syncProjID == projID {
						ws.drawerScroll.Y = 0
					}
					p.unknown = true
					p.verified = false
					p.verifyNote = ""
					ts.pending = p
					ts.notice = ""
					ts.actionErr = "提交结果未知（" + p.label + "），请先核实远端状态。"
					return
				}
				ts.pending = nil
				ts.notice = ""
				ts.actionErr = collab.DescribeError(err)
				if ws.projectSync != nil {
					ws.projectSync.RefreshAuthorization()
				}
				if ts.activeNodeID == nodeID && ws.syncProjID == projID {
					ts.hasRequested = false
				}
				return
			}
			ts.pending = nil
			ts.actionErr = ""
			ts.notice = p.label + "已提交。"
			if p.clearScope != "" {
				ts.clearUploads(p.clearScope)
			}
			if p.onDone != nil {
				p.onDone()
			}
			if ws.projectSync != nil {
				ws.projectSync.RefreshAuthorization()
			}
			if ts.activeNodeID == nodeID && ws.syncProjID == projID {
				ts.hasRequested = false
			}
		})
	}()
}

// collabVerifyPendingTaskCmd fetches a fresh snapshot + task detail before allowing retry/adopt.
func (a *App) collabVerifyPendingTaskCmd() {
	n := &a.collab.native
	ws := &n.ws
	ts := &ws.task
	p := ts.pending
	if n.session == nil || p == nil || !p.unknown || ts.busy {
		return
	}
	projID := ws.syncProjID
	nodeID := ts.activeNodeID
	gen := n.gen
	client := n.session.Client
	ts.busy = true
	ts.actionErr = ""
	ts.notice = "正在向服务器核实远端状态…"
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 15*time.Second)
	go func() {
		defer cancel()
		snap, err := client.Snapshot(ctx, projID)
		if err != nil {
			a.update(func() {
				if n.gen != gen {
					return
				}
				ts.busy = false
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				ts.notice = ""
				ts.actionErr = "核实远端状态失败：" + collab.DescribeError(err)
			})
			return
		}
		var detail *collab.ProjectTaskDetail
		if nodeID != "" {
			if d, derr := client.TaskDetail(ctx, projID, nodeID, nil); derr == nil {
				detail = &d
			}
		}
		a.update(func() {
			if n.gen != gen || ws.syncProjID != projID {
				return
			}
			ts.busy = false
			p.verified = true
			p.remoteSeq = snap.Seq
			var nodeState string
			for _, nd := range snap.Nodes {
				if nd.ID == nodeID {
					p.remoteVersion = nd.Version
					nodeState = nd.State
					break
				}
			}
			if detail != nil {
				ts.detail = detail
				ts.hasRequested = false
				ts.notice = ""
				p.verifyNote = fmt.Sprintf("已核实远端状态：快照 #%d · 任务状态 %s · 版本 v%d。若远端尚未反映本次操作，可使用原请求安全重试（服务端将按原幂等键去重）。",
					snap.Seq, collabTaskStateText(detail.Task), detail.Task.Version)
			} else {
				p.verifyNote = fmt.Sprintf("已核实远端快照 #%d · 当前状态 %s · 版本 v%d。", snap.Seq, nodeState, p.remoteVersion)
			}
			if ws.projectSync != nil {
				ws.projectSync.RefreshAuthorization()
			}
		})
	}()
}

// collabRetryPendingTaskCmd retries using the exact original idempotencyKey and payload.
func (a *App) collabRetryPendingTaskCmd() {
	ts := &a.collab.native.ws.task
	p := ts.pending
	if p == nil || !p.unknown || !p.verified || ts.busy {
		return
	}
	a.collabRunTaskCmd(p)
}

func (a *App) collabAdoptRemoteAfterUnknown() {
	ts := &a.collab.native.ws.task
	if ts.pending == nil {
		return
	}
	ts.pending = nil
	ts.actionErr = ""
	ts.notice = "已采纳当前远端状态并结束挂起。"
	a.collabForceReloadTaskDetail()
	if a.collab.native.ws.projectSync != nil {
		a.collab.native.ws.projectSync.RefreshAuthorization()
	}
}

// Scoped attachment picking & upload queue.

func (a *App) collabPickAndUploadAttachment(scope, projectID, nodeID string, expectedVersion *collab.Int64) {
	n := &a.collab.native
	ws := &n.ws
	if n.session == nil || ws.preview.client != nil {
		return
	}
	q := ws.queues(scope)
	if q == nil || q.full(scope) {
		return
	}
	up := &pendingUpload{id: collab.NewUUID(), idempotencyKey: collab.NewUUID(), busy: true, fileName: "选择附件"}
	q[scope] = append(q[scope], up)
	pickHook := ws.pickFileHook
	win := a.win
	gen := n.gen
	var verCopy *collab.Int64
	if scope == "submission" && expectedVersion != nil {
		cp := *expectedVersion
		verCopy = &cp
	}
	go func() {
		var name string
		var data []byte
		var err error
		if pickHook != nil {
			name, data, err = pickHook()
		} else {
			paths, derr := mygo.Dialog.Open(mygo.OpenDialogOptions{
				Parent: win,
				Title:  "选择附件",
			})
			if derr != nil {
				err = derr
			} else if len(paths) > 0 && paths[0] != "" {
				name = filepath.Base(paths[0])
				data, err = os.ReadFile(paths[0])
			}
		}
		a.update(func() {
			if n.gen != gen || ws.syncProjID != projectID || ws.preview.client != nil || !slices.Contains(ws.queues(scope)[scope], up) {
				return
			}
			up.busy = false
			if err != nil {
				up.errText = "读取附件失败，请移除后重新选择：" + err.Error()
				return
			}
			if name == "" {
				a.collabRemoveUpload(scope, up.id)
				return
			}
			up.fileName, up.content, up.expectedVersion = name, data, verCopy
			a.collabStartUpload(scope, projectID, nodeID, up, false)
		})
	}()
}

func (a *App) collabStartUpload(scope, projectID, nodeID string, up *pendingUpload, freshKey bool) {
	n := &a.collab.native
	ws := &n.ws
	if n.session == nil || ws.preview.client != nil || up.busy {
		return
	}
	if freshKey {
		up.idempotencyKey = collab.NewUUID()
		up.expired = false
	}
	up.busy = true
	up.errText = ""
	gen := n.gen
	client := n.session.Client
	var verPtr *collab.Int64
	if scope == "submission" && up.expectedVersion != nil {
		cp := *up.expectedVersion
		verPtr = &cp
	}
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 150*time.Second)
	go func() {
		defer cancel()
		att, err := client.UploadAttachment(ctx, projectID, nodeID, verPtr, up.idempotencyKey, up.fileName, up.content)
		a.update(func() {
			if n.gen != gen || ws.syncProjID != projectID || !slices.Contains(ws.queues(scope)[scope], up) {
				return
			}
			up.busy = false
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				var apiErr *collab.APIError
				if errors.As(err, &apiErr) && apiErr.Code == "FILE_UPLOAD_EXPIRED" {
					up.expired = true
				}
				up.errText = collab.DescribeError(err)
				return
			}
			up.attachment = &att
			up.content = nil
			up.errText = ""
			up.expired = false
		})
	}()
}

func (a *App) collabRemoveUpload(scope, uploadID string) {
	q := a.collab.native.ws.queues(scope)
	q[scope] = slices.DeleteFunc(q[scope], func(u *pendingUpload) bool { return u.id == uploadID })
}

func taskMemberName(proj *collab.ProjectProjection, detail *collab.ProjectTaskDetail, userID string) string {
	for _, m := range proj.AssignableMembers {
		if m.UserID == userID {
			return m.UserName
		}
	}
	if detail != nil {
		for _, m := range detail.Mentionable {
			if m.UserID == userID {
				return m.UserName
			}
		}
		for _, m := range detail.SignerCandidates {
			if m.UserID == userID {
				return m.UserName
			}
		}
	}
	return "已离开的成员"
}

func taskNodeTitle(proj *collab.ProjectProjection, nodeID string) string {
	for _, n := range proj.Nodes {
		if n.ID == nodeID {
			return n.Title
		}
	}
	return nodeID
}

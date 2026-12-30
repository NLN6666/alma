package delivery

import (
	"slices"
	"sort"
	"strings"
	"time"
)

// RecapApprovedTask is deduplicated by (Panel, ProjectID, TaskID, ExecutionCycle, ReceiptID).
type RecapApprovedTask struct {
	DedupeKey      string `json:"dedupeKey"`
	Panel          string `json:"panel"`
	User           string `json:"user"`
	ProjectID      string `json:"projectId"`
	ProjectName    string `json:"projectName,omitempty"`
	TaskID         string `json:"taskId"`
	TaskTitle      string `json:"taskTitle,omitempty"`
	ExecutionCycle int64  `json:"executionCycle"`
	ReceiptID      string `json:"receiptId"`
	AvatarName     string `json:"avatarName,omitempty"`
	OccurredAt     string `json:"occurredAt"`
}

// RecapPullRequest is deduplicated by (Panel, ProjectID, RepositoryID, PRNumber)
// so creating and subsequently updating the same PR counts as ONE new PR (P12-11a).
type RecapPullRequest struct {
	DedupeKey    string `json:"dedupeKey"`
	Panel        string `json:"panel"`
	User         string `json:"user"`
	ProjectID    string `json:"projectId"`
	ProjectName  string `json:"projectName,omitempty"`
	RepositoryID string `json:"repositoryId"`
	PRNumber     string `json:"prNumber"`
	TaskID       string `json:"taskId,omitempty"`
	HeadSHA      string `json:"headSha,omitempty"`
	AvatarName   string `json:"avatarName,omitempty"`
	CreatedAt    string `json:"createdAt"`
	UpdatedAt    string `json:"updatedAt"`
}

// RecapBillingEntry is deduplicated by (User, Provider, OperationID).
// Replays never double-count; late receipts backfill; different currencies stay separate;
// UnknownCost is never treated as 0 (P12-11a).
type RecapBillingEntry struct {
	DedupeKey   string `json:"dedupeKey"`
	Panel       string `json:"panel"`
	User        string `json:"user"`
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName,omitempty"`
	Provider    string `json:"provider"`
	OperationID string `json:"operationId"`
	Currency    string `json:"currency"` // e.g. "USD", "CNY"
	CostMicros  int64  `json:"costMicros"`
	Tokens      int64  `json:"tokens"`
	UnknownCost bool   `json:"unknownCost"`
	AvatarName  string `json:"avatarName,omitempty"`
	OccurredAt  string `json:"occurredAt"`
}

// AccountAwayCursor stores per-account away tracking. Consecutive page switches
// or minimizing to tray do NOT reset AwaySince (ARC 2026-12-30).
type AccountAwayCursor struct {
	User         string `json:"user"`
	AwaySince    string `json:"awaySince,omitempty"`
	ReturnedAt   string `json:"returnedAt,omitempty"`
	ReadCursorAt string `json:"readCursorAt,omitempty"`
	CurrentlyAway bool  `json:"currentlyAway"`
}

// RecapLedger holds durable deduplicated records per account for Away Recap.
type RecapLedger struct {
	Cursors       map[string]AccountAwayCursor `json:"cursors"`
	ApprovedTasks map[string]RecapApprovedTask `json:"approvedTasks"`
	PullRequests  map[string]RecapPullRequest  `json:"pullRequests"`
	Billing       map[string]RecapBillingEntry `json:"billing"`
}

func newRecapLedger() RecapLedger {
	return RecapLedger{
		Cursors:       make(map[string]AccountAwayCursor),
		ApprovedTasks: make(map[string]RecapApprovedTask),
		PullRequests:  make(map[string]RecapPullRequest),
		Billing:       make(map[string]RecapBillingEntry),
	}
}

func normalizeRecapLedger(l *RecapLedger) {
	if l.Cursors == nil {
		l.Cursors = make(map[string]AccountAwayCursor)
	}
	if l.ApprovedTasks == nil {
		l.ApprovedTasks = make(map[string]RecapApprovedTask)
	}
	if l.PullRequests == nil {
		l.PullRequests = make(map[string]RecapPullRequest)
	}
	if l.Billing == nil {
		l.Billing = make(map[string]RecapBillingEntry)
	}
}

// RecapPendingApproval is a live unresolved outbound approval shown first in recap.
// Clicking opens the approval UI without approving.
type RecapPendingApproval struct {
	ScopeID        string   `json:"scopeId"`
	ProjectID      string   `json:"projectId"`
	ProjectName    string   `json:"projectName,omitempty"`
	TaskID         string   `json:"taskId"`
	ApprovalID     string   `json:"approvalId"`
	Target         string   `json:"target"`
	ArtifactDigest string   `json:"artifactDigest"`
	Actions        []string `json:"actions"`
}

// RecapPausedItem is a live paused scope or task shown first in recap.
// Clicking opens the resume/control entry without auto-resuming.
type RecapPausedItem struct {
	ScopeID     string `json:"scopeId"`
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName,omitempty"`
	TaskID      string `json:"taskId,omitempty"`
	Reason      string `json:"reason"`
}

// RecapProjectSummary aggregates visible changes for one project.
type RecapProjectSummary struct {
	ScopeID           string           `json:"scopeId"`
	ProjectID         string           `json:"projectId"`
	ProjectName       string           `json:"projectName"`
	Avatars           []string         `json:"avatars,omitempty"`
	ApprovedTaskCount int              `json:"approvedTaskCount"`
	ApprovedTasks     []RecapApprovedTask `json:"approvedTasks,omitempty"`
	CreatedPRCount    int              `json:"createdPrCount"`
	PullRequests      []RecapPullRequest `json:"pullRequests,omitempty"`
	CostByCurrency    map[string]int64 `json:"costByCurrency,omitempty"` // currency -> micros
	HasUnknownCost    bool             `json:"hasUnknownCost"`
}

// AwayRecapSnapshot is the pure-data snapshot rendered on the personal home page.
// Generated with ZERO model calls; re-checks permissions on display and navigation.
type AwayRecapSnapshot struct {
	User             string                 `json:"user"`
	AwaySince        string                 `json:"awaySince,omitempty"`
	GeneratedAt      string                 `json:"generatedAt"`
	HasChanges       bool                   `json:"hasChanges"`
	Offline          bool                   `json:"offline"`
	DataGaps         []string               `json:"dataGaps,omitempty"`
	PendingApprovals []RecapPendingApproval `json:"pendingApprovals,omitempty"`
	PausedItems      []RecapPausedItem      `json:"pausedItems,omitempty"`
	Projects         []RecapProjectSummary  `json:"projects,omitempty"`
	TotalApproved    int                    `json:"totalApproved"`
	TotalCreatedPRs  int                    `json:"totalCreatedPrs"`
	TotalByCurrency  map[string]int64       `json:"totalByCurrency,omitempty"`
	HasUnknownCost   bool                   `json:"hasUnknownCost"`
}

// MarkAway records the start of an away period for user.
// Consecutive leaves (e.g. switch chat -> minimize to tray) preserve the original AwaySince.
func (l *RecapLedger) MarkAway(user string, at time.Time) {
	if strings.TrimSpace(user) == "" {
		return
	}
	normalizeRecapLedger(l)
	cur := l.Cursors[user]
	cur.User = user
	if !cur.CurrentlyAway || cur.AwaySince == "" {
		cur.AwaySince = at.UTC().Format(time.RFC3339)
		cur.CurrentlyAway = true
	}
	l.Cursors[user] = cur
}

// MarkReturned records return to foreground while keeping AwaySince intact for review
// until the user explicitly acknowledges or a new away session begins after acknowledgment.
func (l *RecapLedger) MarkReturned(user string, at time.Time) {
	if strings.TrimSpace(user) == "" {
		return
	}
	normalizeRecapLedger(l)
	cur := l.Cursors[user]
	cur.User = user
	cur.CurrentlyAway = false
	cur.ReturnedAt = at.UTC().Format(time.RFC3339)
	l.Cursors[user] = cur
}

// MarkRead advances the user's read cursor so already-reviewed historical items are not
// repeated on future silent returns (live pending approvals & pauses still stay visible).
func (l *RecapLedger) MarkRead(user string, at time.Time) {
	if strings.TrimSpace(user) == "" {
		return
	}
	normalizeRecapLedger(l)
	cur := l.Cursors[user]
	cur.User = user
	cur.ReadCursorAt = at.UTC().Format(time.RFC3339)
	if !cur.CurrentlyAway {
		cur.AwaySince = ""
	}
	l.Cursors[user] = cur
}

// RecordApprovedTask inserts or updates an approved task receipt with strict dedup.
func (l *RecapLedger) RecordApprovedTask(item RecapApprovedTask) {
	normalizeRecapLedger(l)
	if item.DedupeKey == "" {
		item.DedupeKey = strings.Join([]string{
			strings.ToLower(strings.TrimSpace(item.Panel)),
			strings.TrimSpace(item.ProjectID),
			strings.TrimSpace(item.TaskID),
			int64Str(item.ExecutionCycle),
			strings.TrimSpace(item.ReceiptID),
		}, "\x00")
	}
	if item.OccurredAt == "" {
		item.OccurredAt = time.Now().UTC().Format(time.RFC3339)
	}
	if prev, ok := l.ApprovedTasks[item.DedupeKey]; ok {
		if prev.OccurredAt != "" && item.OccurredAt > prev.OccurredAt {
			item.OccurredAt = prev.OccurredAt
		}
	}
	l.ApprovedTasks[item.DedupeKey] = item
}

// RecordPullRequest inserts or updates a PR event; create + subsequent updates
// collapse onto the same (Panel, ProjectID, RepositoryID, PRNumber) key.
func (l *RecapLedger) RecordPullRequest(item RecapPullRequest) {
	normalizeRecapLedger(l)
	if item.DedupeKey == "" {
		item.DedupeKey = strings.Join([]string{
			strings.ToLower(strings.TrimSpace(item.Panel)),
			strings.TrimSpace(item.ProjectID),
			strings.TrimSpace(item.RepositoryID),
			strings.TrimSpace(item.PRNumber),
		}, "\x00")
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	if item.CreatedAt == "" {
		item.CreatedAt = nowStr
	}
	if item.UpdatedAt == "" {
		item.UpdatedAt = item.CreatedAt
	}
	if prev, ok := l.PullRequests[item.DedupeKey]; ok {
		if prev.CreatedAt != "" {
			item.CreatedAt = prev.CreatedAt
		}
		if prev.ProjectName != "" && item.ProjectName == "" {
			item.ProjectName = prev.ProjectName
		}
		if prev.AvatarName != "" && item.AvatarName == "" {
			item.AvatarName = prev.AvatarName
		}
	}
	l.PullRequests[item.DedupeKey] = item
}

// RecordBilling inserts or settles a billing ledger item deduplicated by (User, Provider, OperationID).
// Replaying the exact same event never double-counts; a late settled receipt replaces an unknown entry.
func (l *RecapLedger) RecordBilling(item RecapBillingEntry) {
	normalizeRecapLedger(l)
	if item.DedupeKey == "" {
		item.DedupeKey = strings.Join([]string{
			strings.TrimSpace(item.User),
			strings.ToLower(strings.TrimSpace(item.Provider)),
			strings.TrimSpace(item.OperationID),
		}, "\x00")
	}
	if item.OccurredAt == "" {
		item.OccurredAt = time.Now().UTC().Format(time.RFC3339)
	}
	if prev, ok := l.Billing[item.DedupeKey]; ok {
		// If already settled, ignore duplicate replay or stale unknown overwrite.
		if !prev.UnknownCost && (item.UnknownCost || prev.CostMicros == item.CostMicros) {
			return
		}
		if prev.OccurredAt != "" && item.OccurredAt > prev.OccurredAt {
			item.OccurredAt = prev.OccurredAt
		}
	}
	l.Billing[item.DedupeKey] = item
}

// BuildAwayRecap computes the user's away recap strictly filtered by allowedProjects
// (revoked projects are stripped from BOTH details and totals). Zero model calls.
// P0-5: empty user or nil allowedProjects returns an empty snapshot (fail-closed, never allow-all).
func BuildAwayRecap(st StoreSnapshot, user string, allowedProjects map[string]bool, offline bool, now time.Time) AwayRecapSnapshot {
	return BuildAwayRecapForPanel(st, "", user, allowedProjects, offline, now)
}

// BuildAwayRecapForPanel scopes away recap strictly by panel instance (when provided),
// verified user identity, and explicit non-nil allowedProjects set.
func BuildAwayRecapForPanel(st StoreSnapshot, panel, user string, allowedProjects map[string]bool, offline bool, now time.Time) AwayRecapSnapshot {
	normalizeStoreSnapshot(&st)
	user = strings.TrimSpace(user)
	panel = strings.TrimSpace(panel)
	snap := AwayRecapSnapshot{
		User:            user,
		GeneratedAt:     now.UTC().Format(time.RFC3339),
		Offline:         offline,
		TotalByCurrency: make(map[string]int64),
	}
	if offline {
		snap.DataGaps = append(snap.DataGaps, "offline_data_incomplete")
	}
	// P0-5 fail-closed: unlogged user or missing permission snapshot hides all items & totals.
	if user == "" || allowedProjects == nil {
		snap.TotalByCurrency = nil
		return snap
	}
	cur := st.Recap.Cursors[user]
	snap.AwaySince = cur.AwaySince

	windowStart := parseCutoff(cur.AwaySince, cur.ReadCursorAt)
	isVisibleProject := func(itemPanel, projectID string) bool {
		if projectID == "" {
			return false
		}
		if panel != "" && itemPanel != "" && itemPanel != panel {
			return false
		}
		if !allowedProjects[projectID] {
			return false
		}
		for _, sc := range st.Scopes {
			if sc.User == user && sc.Project == projectID && (panel == "" || sc.Panel == panel) && sc.AuthState == "revoked" {
				return false
			}
		}
		return true
	}

	// 1. Live pending approvals and paused items come FIRST (persist across recaps until resolved).
	scopeByProject := make(map[string]ScopeRecord)
	for _, sc := range st.Scopes {
		if sc.User != user || (panel != "" && sc.Panel != panel) || !isVisibleProject(sc.Panel, sc.Project) {
			continue
		}
		scopeByProject[sc.Project] = sc
		if sc.PendingApproval != nil && sc.PendingApproval.Status == "pending" {
			snap.PendingApprovals = append(snap.PendingApprovals, RecapPendingApproval{
				ScopeID:        sc.ScopeID,
				ProjectID:      sc.Project,
				ProjectName:    displayProjectName(sc.ProjectName, sc.Project),
				TaskID:         sc.PendingApproval.TaskID,
				ApprovalID:     sc.PendingApproval.ApprovalID,
				Target:         sc.PendingApproval.Target,
				ArtifactDigest: sc.PendingApproval.ArtifactDigest,
				Actions:        slices.Clone(sc.PendingApproval.Actions),
			})
		}
		if sc.ExplicitlyPaused || sc.PausedReason != "" || sc.AuthState == "expired" {
			reason := sc.PausedReason
			if reason == "" && sc.AuthState == "expired" {
				reason = "session_expired"
			}
			if reason == "" {
				reason = "paused"
			}
			snap.PausedItems = append(snap.PausedItems, RecapPausedItem{
				ScopeID:     sc.ScopeID,
				ProjectID:   sc.Project,
				ProjectName: displayProjectName(sc.ProjectName, sc.Project),
				Reason:      reason,
			})
		}
		for taskID, reason := range sc.PausedTasks {
			snap.PausedItems = append(snap.PausedItems, RecapPausedItem{
				ScopeID:     sc.ScopeID,
				ProjectID:   sc.Project,
				ProjectName: displayProjectName(sc.ProjectName, sc.Project),
				TaskID:      taskID,
				Reason:      reason,
			})
		}
		if sc.DegradedReason != "" {
			snap.DataGaps = appendUnique(snap.DataGaps, "degraded:"+sc.Project+":"+sc.DegradedReason)
		}
	}
	sort.Slice(snap.PendingApprovals, func(i, j int) bool {
		if snap.PendingApprovals[i].ProjectID != snap.PendingApprovals[j].ProjectID {
			return snap.PendingApprovals[i].ProjectID < snap.PendingApprovals[j].ProjectID
		}
		return snap.PendingApprovals[i].TaskID < snap.PendingApprovals[j].TaskID
	})
	sort.Slice(snap.PausedItems, func(i, j int) bool {
		if snap.PausedItems[i].ProjectID != snap.PausedItems[j].ProjectID {
			return snap.PausedItems[i].ProjectID < snap.PausedItems[j].ProjectID
		}
		return snap.PausedItems[i].TaskID < snap.PausedItems[j].TaskID
	})

	// 2. Per-project deduplicated rollups (approved tasks, PRs, multi-currency billing).
	byProj := make(map[string]*RecapProjectSummary)
	ensureProj := func(projectID, projectName string) *RecapProjectSummary {
		ps := byProj[projectID]
		if ps == nil {
			sc := scopeByProject[projectID]
			ps = &RecapProjectSummary{
				ScopeID:        sc.ScopeID,
				ProjectID:      projectID,
				ProjectName:    displayProjectName(firstNonEmpty(projectName, sc.ProjectName), projectID),
				CostByCurrency: make(map[string]int64),
			}
			byProj[projectID] = ps
		}
		return ps
	}

	for _, t := range st.Recap.ApprovedTasks {
		if t.User != user || !isVisibleProject(t.Panel, t.ProjectID) || !afterCutoff(t.OccurredAt, windowStart) {
			continue
		}
		ps := ensureProj(t.ProjectID, t.ProjectName)
		ps.ApprovedTaskCount++
		ps.ApprovedTasks = append(ps.ApprovedTasks, t)
		if t.AvatarName != "" {
			ps.Avatars = appendUnique(ps.Avatars, t.AvatarName)
		}
		snap.TotalApproved++
	}

	for _, pr := range st.Recap.PullRequests {
		if pr.User != user || !isVisibleProject(pr.Panel, pr.ProjectID) || (!afterCutoff(pr.CreatedAt, windowStart) && !afterCutoff(pr.UpdatedAt, windowStart)) {
			continue
		}
		ps := ensureProj(pr.ProjectID, pr.ProjectName)
		ps.CreatedPRCount++
		ps.PullRequests = append(ps.PullRequests, pr)
		if pr.AvatarName != "" {
			ps.Avatars = appendUnique(ps.Avatars, pr.AvatarName)
		}
		snap.TotalCreatedPRs++
	}

	for _, b := range st.Recap.Billing {
		if b.User != user || !isVisibleProject(b.Panel, b.ProjectID) || !afterCutoff(b.OccurredAt, windowStart) {
			continue
		}
		ps := ensureProj(b.ProjectID, b.ProjectName)
		if b.AvatarName != "" {
			ps.Avatars = appendUnique(ps.Avatars, b.AvatarName)
		}
		if b.UnknownCost {
			ps.HasUnknownCost = true
			snap.HasUnknownCost = true
			snap.DataGaps = appendUnique(snap.DataGaps, "unsettled_cost:"+b.ProjectID)
			continue
		}
		ccy := strings.ToUpper(strings.TrimSpace(b.Currency))
		if ccy == "" {
			ccy = "USD"
		}
		ps.CostByCurrency[ccy] += b.CostMicros
		snap.TotalByCurrency[ccy] += b.CostMicros
	}

	// Include unsettled/unknown shared usage reservations for visible scopes.
	for _, res := range st.UsageReservations {
		if res.Owner != user || res.State != "unknown" {
			continue
		}
		sc, ok := st.Scopes[res.ScopeID]
		if !ok || !isVisibleProject(sc.Panel, sc.Project) {
			continue
		}
		ps := ensureProj(sc.Project, sc.ProjectName)
		ps.HasUnknownCost = true
		snap.HasUnknownCost = true
		snap.DataGaps = appendUnique(snap.DataGaps, "unsettled_cost:"+sc.Project)
	}

	for _, ps := range byProj {
		sort.Strings(ps.Avatars)
		sort.Slice(ps.ApprovedTasks, func(i, j int) bool { return ps.ApprovedTasks[i].OccurredAt < ps.ApprovedTasks[j].OccurredAt })
		sort.Slice(ps.PullRequests, func(i, j int) bool { return ps.PullRequests[i].PRNumber < ps.PullRequests[j].PRNumber })
		snap.Projects = append(snap.Projects, *ps)
	}
	sort.Slice(snap.Projects, func(i, j int) bool { return snap.Projects[i].ProjectID < snap.Projects[j].ProjectID })

	if len(snap.TotalByCurrency) == 0 {
		snap.TotalByCurrency = nil
	}
	snap.HasChanges = len(snap.PendingApprovals) > 0 || len(snap.PausedItems) > 0 || len(snap.Projects) > 0
	return snap
}

func parseCutoff(awaySince, readCursor string) time.Time {
	var best time.Time
	for _, raw := range []string{awaySince, readCursor} {
		if raw == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339, raw); err == nil && t.After(best) {
			best = t
		}
	}
	return best
}

func afterCutoff(ts string, cutoff time.Time) bool {
	if cutoff.IsZero() {
		return true
	}
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return true
	}
	return !t.Before(cutoff)
}

func appendUnique(items []string, v string) []string {
	if v == "" || slices.Contains(items, v) {
		return items
	}
	return append(items, v)
}

func displayProjectName(name, id string) string {
	if strings.TrimSpace(name) != "" {
		return name
	}
	return id
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func int64Str(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

//go:build !js

package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const storeSchemaVersion = 1

var (
	ErrStoreCorrupt     = errors.New("delivery: state store corrupted")
	ErrStoreWriteFailed = errors.New("delivery: state store write failed")
)

// ScopeRecord mirrors ARC 2.3 table `scopes`.
// Keys always include panel + user + project; never addressed by name alone.
type ScopeRecord struct {
	ScopeID               string                   `json:"scopeId"`
	Panel                 string                   `json:"panel"`
	User                  string                   `json:"user"`
	Project               string                   `json:"project"`
	ProjectName           string                   `json:"projectName,omitempty"`
	Task                  string                   `json:"task,omitempty"`
	DeviceID              string                   `json:"deviceId"`
	MemberEpoch           int64                    `json:"memberEpoch"`
	GrantRef              string                   `json:"grantRef"`
	GrantVersion          int64                    `json:"grantVersion"`
	PanelGrantVersion     int64                    `json:"panelGrantVersion,omitempty"`
	PilotMode             PilotMode                `json:"pilotMode"`
	LeavePolicy           LeavePolicy              `json:"leavePolicy"`
	AllowOnLockScreen     bool                     `json:"allowOnLockScreen"`
	AuthState             string                   `json:"authState"` // active | expired | revoked | degraded_sse | unknown
	SessionEpoch          int64                    `json:"sessionEpoch,omitempty"`
	SessionExpiresAt      string                   `json:"sessionExpiresAt,omitempty"`
	Generation            int64                    `json:"generation"`
	ExplicitlyPaused      bool                     `json:"explicitlyPaused"`
	PausedReason          string                   `json:"pausedReason,omitempty"`
	PausedTasks           map[string]string        `json:"pausedTasks,omitempty"` // taskId -> reason
	FrozenClaimedCycles   []ClaimedCycleRef                  `json:"frozenClaimedCycles,omitempty"`
	PendingApproval       *OutboundApprovalBinding           `json:"pendingApproval,omitempty"`
	PendingApprovals      map[string]OutboundApprovalBinding `json:"pendingApprovals,omitempty"` // taskId\x00cycle -> approval
	PreviewPlans          map[string]ObservePlan             `json:"previewPlans,omitempty"` // taskId -> read-only plan
	LastVerifiedAt        string                   `json:"lastVerifiedAt,omitempty"`
	NextRetryAt           string                   `json:"nextRetryAt,omitempty"`
	DegradedReason        string                   `json:"degradedReason,omitempty"`
	DependsOnGroup        bool                     `json:"dependsOnGroup,omitempty"`
	PreparingCheckpoint   bool                     `json:"preparingCheckpoint,omitempty"`
	Priority              int                      `json:"priority,omitempty"`
	AvatarName            string                   `json:"avatarName,omitempty"`
	ModelRecipient        string                   `json:"modelRecipient,omitempty"`
	GrantExpiresAt        string                   `json:"grantExpiresAt,omitempty"`
	WorktreePath          string                   `json:"worktreePath,omitempty"`
	LastPRNumber          string                   `json:"lastPrNumber,omitempty"`
	LastPRHeadSHA         string                   `json:"lastPrHeadSha,omitempty"`
	PendingRemoteRevokeOp string                   `json:"pendingRemoteRevokeOp,omitempty"`
	UpdatedAt             string                   `json:"updatedAt"`
}

// ObservePlan holds read-only preview output produced in Observe mode (zero writes/calls).
type ObservePlan struct {
	TaskID         string   `json:"taskId"`
	TaskVersion    string   `json:"taskVersion,omitempty"`
	PlannedSteps   []string `json:"plannedSteps"`
	BlockedReasons []string `json:"blockedReasons,omitempty"`
	ObservedAt     string   `json:"observedAt"`
}

// CheckpointRecord mirrors ARC 2.3 table `checkpoints`.
// Committed atomically in the same Store transaction as Pending updates.
type CheckpointRecord struct {
	ScopeID         string `json:"scopeId"`
	Stream          string `json:"stream"` // project_sse | gitea | fallback_poll
	Cursor          string `json:"cursor,omitempty"`
	ValidUntil      string `json:"validUntil,omitempty"`
	SnapshotVersion int64  `json:"snapshotVersion"`
	NeedsFullSync   bool   `json:"needsFullSync"`
	LastEventAt     string `json:"lastEventAt,omitempty"`
}

// PendingItem mirrors ARC 2.3 table `pending`.
// Coalesced per (scopeId, objectType, objectId); cleared ONLY if dirtyVersion is unchanged.
type PendingItem struct {
	Key           string `json:"key"`
	ScopeID       string `json:"scopeId"`
	ObjectType    string `json:"objectType"` // project | task | pr | revoke
	ObjectID      string `json:"objectId"`
	DirtyVersion  int64  `json:"dirtyVersion"`
	DueAt         string `json:"dueAt"`
	Attempt       int    `json:"attempt"`
	Reason        string `json:"reason"`
	OwnerDeadline string `json:"ownerDeadline,omitempty"`
	BackoffUntil  string `json:"backoffUntil,omitempty"`
	LastError     string `json:"lastError,omitempty"`
}

// RunIndexRecord mirrors ARC 2.3 table `run_index`.
// Purely a rebuildable index; durable source of truth stays in runs/*.json + C04.
type RunIndexRecord struct {
	ScopeID          string `json:"scopeId"`
	TaskID           string `json:"taskId"`
	Cycle            int64  `json:"cycle"`
	ExecutionID      string `json:"executionId"`
	ExecutionVersion int64  `json:"executionVersion,omitempty"`
	LeaseGeneration  int64  `json:"leaseGeneration,omitempty"`
	DeviceID         string `json:"deviceId"`
	RunRef           string `json:"runRef"`
	LocalState       string `json:"localState"`
	BlockedReason    string `json:"blockedReason,omitempty"`
	PendingOpType    string `json:"pendingOpType,omitempty"`
	LastVerifiedAt   string `json:"lastVerifiedAt"`
}

// ControlRecord mirrors ARC 2.3 table `controls`.
// Persists local stop/revoke intent BEFORE remote dispatch and enforces commandId idempotency.
type ControlRecord struct {
	CommandID         string          `json:"commandId"`
	ScopeID           string          `json:"scopeId"`
	GrantVersion      int64           `json:"grantVersion"`
	Intent            string          `json:"intent"`
	Status            string          `json:"status"`
	RemoteOperationID string          `json:"remoteOperationId,omitempty"`
	PayloadHash       string          `json:"payloadHash"`
	Result            *Result         `json:"result,omitempty"`
	CreatedAt         string          `json:"createdAt"`
	UpdatedAt         string          `json:"updatedAt"`
}

// UsageReservationRecord mirrors ARC 2.3 table `usage_reservations`.
// Enforces cross-project shared quota reservation per (owner, provider, budgetPeriod).
type UsageReservationRecord struct {
	ReservationKey string `json:"reservationKey"`
	Owner          string `json:"owner"`
	Provider       string `json:"provider"`
	BudgetPeriod   string `json:"budgetPeriod"` // e.g. YYYY-MM-DD
	OperationID    string `json:"operationId"`
	ScopeID        string `json:"scopeId"`
	TaskID         string `json:"taskId,omitempty"`
	Currency       string `json:"currency"` // USD | CNY | UNKNOWN
	ReservedMicros int64  `json:"reservedMicros"`
	SettledMicros  int64  `json:"settledMicros"`
	ReservedTokens int64  `json:"reservedTokens"`
	SettledTokens  int64  `json:"settledTokens"`
	State          string `json:"state"` // reserved | settled | unknown | released
	CreatedAt      string `json:"createdAt"`
	UpdatedAt      string `json:"updatedAt"`
}

// QuarantineRecord records corrupted legacy run files isolated without blocking other scopes (B10).
type QuarantineRecord struct {
	OriginalFile   string `json:"originalFile"`
	QuarantineFile string `json:"quarantineFile"`
	Error          string `json:"error"`
	QuarantinedAt  string `json:"quarantinedAt"`
}

// StoreSnapshot is the single atomically persisted state image.
type StoreSnapshot struct {
	SchemaVersion     int                               `json:"schemaVersion"`
	ExplicitStopAll   bool                              `json:"explicitStopAll"`
	ExplicitStopAt    string                            `json:"explicitStopAt,omitempty"`
	GlobalGeneration  int64                             `json:"globalGeneration"`
	Scopes            map[string]ScopeRecord            `json:"scopes"`
	Checkpoints       map[string]CheckpointRecord       `json:"checkpoints"`
	Pending           map[string]PendingItem            `json:"pending"`
	RunIndex          map[string]RunIndexRecord         `json:"runIndex"`
	Controls          map[string]ControlRecord          `json:"controls"`
	UsageReservations map[string]UsageReservationRecord `json:"usageReservations"`
	Quarantined       []QuarantineRecord                `json:"quarantined,omitempty"`
	Recap             RecapLedger                       `json:"recap"`
	UpdatedAt         string                            `json:"updatedAt"`
}

// PendingKey builds a deterministic coalescing key per (scopeId, objectType, objectId).
func PendingKey(scopeID, objectType, objectID string) string {
	return scopeID + "\x00" + objectType + "\x00" + objectID
}

// Store provides serialized, crash-consistent transactional reads and writes
// backed by atomic write-temp + fsync + rename (zero external dependencies).
type Store struct {
	mu      sync.Mutex
	dir     string
	path    string
	state   StoreSnapshot
	writeFn func(path string, data []byte) error // injectable for disk-full B23 testing
}

// OpenStore loads or initializes the transactional delivery store inside dir.
func OpenStore(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("%w: empty store dir", ErrStoreWriteFailed)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStoreWriteFailed, err)
	}
	s := &Store{
		dir:     dir,
		path:    filepath.Join(dir, "delivery_state.json"),
		writeFn: atomicWriteFileFsync,
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// SetWriteHook overrides the underlying atomic persistence writer (used in B23 disk-full tests).
func (s *Store) SetWriteHook(fn func(path string, data []byte) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn == nil {
		s.writeFn = atomicWriteFileFsync
	} else {
		s.writeFn = fn
	}
}

// Dir returns the store directory.
func (s *Store) Dir() string { return s.dir }

func emptyStoreSnapshot() StoreSnapshot {
	return StoreSnapshot{
		SchemaVersion:     storeSchemaVersion,
		GlobalGeneration:  1,
		Scopes:            make(map[string]ScopeRecord),
		Checkpoints:       make(map[string]CheckpointRecord),
		Pending:           make(map[string]PendingItem),
		RunIndex:          make(map[string]RunIndexRecord),
		Controls:          make(map[string]ControlRecord),
		UsageReservations: make(map[string]UsageReservationRecord),
		Recap:             newRecapLedger(),
		UpdatedAt:         time.Now().UTC().Format(time.RFC3339),
	}
}

func (s *Store) load() error {
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		s.state = emptyStoreSnapshot()
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStoreCorrupt, err)
	}
	var snap StoreSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return fmt.Errorf("%w: %v", ErrStoreCorrupt, err)
	}
	if snap.SchemaVersion != storeSchemaVersion {
		return fmt.Errorf("%w: unsupported schema %d", ErrStoreCorrupt, snap.SchemaVersion)
	}
	normalizeStoreSnapshot(&snap)
	s.state = snap
	return nil
}

func normalizeStoreSnapshot(snap *StoreSnapshot) {
	if snap.GlobalGeneration <= 0 {
		snap.GlobalGeneration = 1
	}
	if snap.Scopes == nil {
		snap.Scopes = make(map[string]ScopeRecord)
	}
	if snap.Checkpoints == nil {
		snap.Checkpoints = make(map[string]CheckpointRecord)
	}
	if snap.Pending == nil {
		snap.Pending = make(map[string]PendingItem)
	}
	if snap.RunIndex == nil {
		snap.RunIndex = make(map[string]RunIndexRecord)
	}
	if snap.Controls == nil {
		snap.Controls = make(map[string]ControlRecord)
	}
	if snap.UsageReservations == nil {
		snap.UsageReservations = make(map[string]UsageReservationRecord)
	}
	normalizeRecapLedger(&snap.Recap)
}

// Snapshot returns a deep copy of the current committed store state.
func (s *Store) Snapshot() StoreSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneSnapshot(s.state)
}

// Update runs fn against a deep copy of the store and commits atomically on nil error.
// If disk write fails (e.g. ENOSPC), in-memory state is NOT mutated and the error is returned,
// guaranteeing no external side effect proceeds without durable persistence (B23).
func (s *Store) Update(fn func(st *StoreSnapshot) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	draft := cloneSnapshot(s.state)
	if err := fn(&draft); err != nil {
		return err
	}
	draft.SchemaVersion = storeSchemaVersion
	draft.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	data, err := json.MarshalIndent(draft, "", "  ")
	if err != nil {
		return fmt.Errorf("%w: marshal: %v", ErrStoreWriteFailed, err)
	}
	if err := s.writeFn(s.path, data); err != nil {
		return fmt.Errorf("%w: %v", ErrStoreWriteFailed, err)
	}
	s.state = draft
	return nil
}

func cloneSnapshot(src StoreSnapshot) StoreSnapshot {
	b, _ := json.Marshal(src)
	var out StoreSnapshot
	_ = json.Unmarshal(b, &out)
	normalizeStoreSnapshot(&out)
	return out
}

func atomicWriteFileFsync(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// LegacyGrantDoc represents the existing collab-avatars/<digest>.json file schema
// read during idempotent B01 migration without expanding permissions.
type LegacyGrantDoc struct {
	GrantID            string          `json:"grantId"`
	GrantVersion       int64           `json:"grantVersion"`
	DeviceID           string          `json:"deviceId"`
	Panel              string          `json:"panel"`
	User               string          `json:"user"`
	Project            string          `json:"project"`
	Task               string          `json:"task,omitempty"`
	Status             string          `json:"status"`
	Automatic          bool            `json:"automatic,omitempty"`
	PilotMode          string          `json:"pilotMode,omitempty"`
	LeavePolicy        string          `json:"leavePolicy,omitempty"`
	AllowOnLockScreen  bool            `json:"allowOnLockScreen,omitempty"`
	PendingSyncOp      string          `json:"pendingSyncOp,omitempty"`
	PendingOperationID string          `json:"pendingOperationId,omitempty"`
	UsedModelRequests  int             `json:"usedModelRequests"`
	UsedTotalTokens    int64           `json:"usedTotalTokens"`
	UsedCostUSDMicros  int64           `json:"usedCostUsdMicros"`
	BudgetUnknown      bool            `json:"budgetUnknown"`
	ExpiresAt          string          `json:"expiresAt,omitempty"`
	ProviderHost       string          `json:"providerEndpointHost,omitempty"`
	WorkspacePath      string          `json:"workspacePath,omitempty"`
	Preauthorized      map[string]bool `json:"preauthorizedActions,omitempty"`
}

// LegacyRunDoc represents the existing collab-avatars/runs/<digest>.json file schema.
type LegacyRunDoc struct {
	GrantID        string `json:"grantId"`
	Panel          string `json:"panel"`
	User           string `json:"user"`
	Project        string `json:"project"`
	Task           string `json:"task"`
	DeviceID       string `json:"deviceId"`
	LocalState       string `json:"localState"`
	ExecutionID      string `json:"executionId,omitempty"`
	ExecutionCycle   int64  `json:"executionCycle"`
	ExecutionVersion int64  `json:"executionVersion,omitempty"`
	LeaseGeneration  int64  `json:"leaseGeneration,omitempty"`
	BlockedReason    string `json:"blockedReason,omitempty"`
	UpdatedAt      string `json:"updatedAt,omitempty"`
	PendingOp      *struct {
		OperationID string `json:"operationId"`
		OpType      string `json:"opType"`
	} `json:"pendingOp,omitempty"`
}

// MigrationReport summarizes an idempotent legacy store scan (B01 & B10).
type MigrationReport struct {
	ScopesMigrated  int
	RunsIndexed     int
	RunsQuarantined int
	PendingRevokes  int
}

// MigrateLegacy idempotently scans legacy grant files and runs/*.json inside legacyDir,
// preserving original files untouched (except quarantining unreadable/corrupt runs into
// runs/quarantine/), keeping existing operationIds/usage untouched, and conservatively
// defaulting missing P12 fields to PilotObserve + LeavePauseOnLeave + AllowOnLockScreen=false.
func (s *Store) MigrateLegacy(legacyDir string) (MigrationReport, error) {
	var rep MigrationReport
	if strings.TrimSpace(legacyDir) == "" {
		return rep, nil
	}
	entries, err := os.ReadDir(legacyDir)
	if os.IsNotExist(err) {
		return rep, nil
	}
	if err != nil {
		return rep, err
	}

	var grants []struct {
		path string
		doc  LegacyGrantDoc
	}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" || e.Name() == "device.json" || e.Name() == "delivery_state.json" {
			continue
		}
		full := filepath.Join(legacyDir, e.Name())
		raw, rerr := os.ReadFile(full)
		if rerr != nil {
			continue
		}
		var g LegacyGrantDoc
		if json.Unmarshal(raw, &g) != nil || g.GrantID == "" || g.Panel == "" || g.User == "" || g.Project == "" {
			continue
		}
		grants = append(grants, struct {
			path string
			doc  LegacyGrantDoc
		}{path: full, doc: g})
	}

	runsDir := filepath.Join(legacyDir, "runs")
	runEntries, rerr := os.ReadDir(runsDir)
	if rerr != nil && !os.IsNotExist(rerr) {
		return rep, rerr
	}

	var runs []struct {
		path string
		doc  LegacyRunDoc
	}
	var newQuarantine []QuarantineRecord
	for _, e := range runEntries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		full := filepath.Join(runsDir, e.Name())
		raw, readErr := os.ReadFile(full)
		if readErr != nil {
			continue
		}
		var rec LegacyRunDoc
		if uerr := json.Unmarshal(raw, &rec); uerr != nil || rec.Panel == "" || rec.User == "" || rec.Project == "" || rec.Task == "" {
			qDir := filepath.Join(runsDir, "quarantine")
			_ = os.MkdirAll(qDir, 0o700)
			qDst := filepath.Join(qDir, e.Name())
			_ = os.Rename(full, qDst)
			reason := "missing required fields"
			if uerr != nil {
				reason = uerr.Error()
			}
			newQuarantine = append(newQuarantine, QuarantineRecord{
				OriginalFile:   full,
				QuarantineFile: qDst,
				Error:          reason,
				QuarantinedAt:  time.Now().UTC().Format(time.RFC3339),
			})
			rep.RunsQuarantined++
			continue
		}
		runs = append(runs, struct {
			path string
			doc  LegacyRunDoc
		}{path: full, doc: rec})
	}

	err = s.Update(func(st *StoreSnapshot) error {
		nowStr := time.Now().UTC().Format(time.RFC3339)
		for _, item := range grants {
			g := item.doc
			sid := ScopeIDOf(g.Panel, g.User, g.Project)
			existing, exists := st.Scopes[sid]
			pilot := NormalizePilotMode(g.PilotMode)
			leave := NormalizeLeavePolicy(g.LeavePolicy)
			if exists {
				// Never silently upgrade an existing scope during repeated migration (B01).
				if PilotModeRank(existing.PilotMode) <= PilotModeRank(pilot) {
					pilot = existing.PilotMode
				}
				if g.LeavePolicy == "" {
					leave = existing.LeavePolicy
				}
			}
			authState := "active"
			if g.Status == "Revoked" || g.PendingSyncOp == "revoke" {
				authState = "revoked"
			} else if g.Status != "Active" {
				authState = "paused"
			}
			gen := existing.Generation
			if gen <= 0 {
				gen = st.GlobalGeneration
			}
			rec := ScopeRecord{
				ScopeID:               sid,
				Panel:                 g.Panel,
				User:                  g.User,
				Project:               g.Project,
				Task:                  g.Task,
				DeviceID:              g.DeviceID,
				MemberEpoch:           max(existing.MemberEpoch, 1),
				GrantRef:              item.path,
				GrantVersion:          g.GrantVersion,
				PilotMode:             pilot,
				LeavePolicy:           leave,
				AllowOnLockScreen:     g.AllowOnLockScreen,
				AuthState:             authState,
				Generation:            gen,
				ExplicitlyPaused:      existing.ExplicitlyPaused || g.Status == "Paused",
				PausedReason:          existing.PausedReason,
				PausedTasks:           existing.PausedTasks,
				FrozenClaimedCycles:   existing.FrozenClaimedCycles,
				PendingApproval:       existing.PendingApproval,
				PreviewPlans:          existing.PreviewPlans,
				ModelRecipient:        g.ProviderHost,
				GrantExpiresAt:        g.ExpiresAt,
				WorktreePath:          g.WorkspacePath,
				PendingRemoteRevokeOp: g.PendingOperationID,
				UpdatedAt:             nowStr,
			}
			if g.PendingSyncOp != "revoke" {
				rec.PendingRemoteRevokeOp = existing.PendingRemoteRevokeOp
			} else {
				rep.PendingRevokes++
				// Enqueue high-priority revoke reconciliation preserving the original operationId.
				pKey := PendingKey(sid, "revoke", g.GrantID)
				prev := st.Pending[pKey]
				st.Pending[pKey] = PendingItem{
					Key:          pKey,
					ScopeID:      sid,
					ObjectType:   "revoke",
					ObjectID:     g.GrantID,
					DirtyVersion: prev.DirtyVersion + 1,
					DueAt:        nowStr,
					Reason:       "pending_remote_revoke:" + g.PendingOperationID,
				}
			}
			st.Scopes[sid] = rec
			rep.ScopesMigrated++
		}

		for _, item := range runs {
			r := item.doc
			sid := ScopeIDOf(r.Panel, r.User, r.Project)
			idxKey := sid + "\x00" + r.Task
			popType := ""
			if r.PendingOp != nil {
				popType = r.PendingOp.OpType
			}
			st.RunIndex[idxKey] = RunIndexRecord{
				ScopeID:          sid,
				TaskID:           r.Task,
				Cycle:            r.ExecutionCycle,
				ExecutionID:      r.ExecutionID,
				ExecutionVersion: r.ExecutionVersion,
				LeaseGeneration:  r.LeaseGeneration,
				DeviceID:         r.DeviceID,
				RunRef:           item.path,
				LocalState:       r.LocalState,
				BlockedReason:    r.BlockedReason,
				PendingOpType:    popType,
				LastVerifiedAt:   r.UpdatedAt,
			}
			rep.RunsIndexed++
			if r.LocalState != "Completed" {
				pKey := PendingKey(sid, "task", r.Task)
				if _, already := st.Pending[pKey]; !already {
					st.Pending[pKey] = PendingItem{
						Key:          pKey,
						ScopeID:      sid,
						ObjectType:   "task",
						ObjectID:     r.Task,
						DirtyVersion: 1,
						DueAt:        nowStr,
						Reason:       "startup_unfinished_reconcile",
					}
				}
			}
		}

		for _, q := range newQuarantine {
			if !slices.ContainsFunc(st.Quarantined, func(x QuarantineRecord) bool { return x.QuarantineFile == q.QuarantineFile }) {
				st.Quarantined = append(st.Quarantined, q)
			}
		}
		return nil
	})
	return rep, err
}

// ReserveSharedBudget atomically checks and reserves shared quota across projects
// keyed by (owner, provider, budgetPeriod). Unknown prior reservations retain
// their hold and block duplicate spend or silent provider fallback (B15).
func (s *Store) ReserveSharedBudget(owner, provider, period, opID, scopeID, taskID, currency string, reqMicros, reqTokens, limitMicros, limitTokens int64) (UsageReservationRecord, error) {
	if currency == "" {
		currency = "USD"
	}
	resKey := owner + "\x00" + provider + "\x00" + period + "\x00" + opID
	var out UsageReservationRecord
	err := s.Update(func(st *StoreSnapshot) error {
		if existing, ok := st.UsageReservations[resKey]; ok {
			// Idempotent retry: never double-reserve for the same operationId.
			out = existing
			return nil
		}
		var usedMicros, usedTokens int64
		for _, rec := range st.UsageReservations {
			if rec.Owner != owner || rec.Provider != provider || rec.BudgetPeriod != period {
				continue
			}
			switch rec.State {
			case "unknown":
				return errors.New("budget_unknown: prior request outcome unverified")
			case "reserved":
				usedMicros += rec.ReservedMicros
				usedTokens += rec.ReservedTokens
			case "settled":
				usedMicros += rec.SettledMicros
				usedTokens += rec.SettledTokens
			}
		}
		if limitMicros > 0 && usedMicros+reqMicros > limitMicros {
			return errors.New("budget_exhausted: shared cost cap exceeded")
		}
		if limitTokens > 0 && usedTokens+reqTokens > limitTokens {
			return errors.New("budget_exhausted: shared token cap exceeded")
		}
		nowStr := time.Now().UTC().Format(time.RFC3339)
		out = UsageReservationRecord{
			ReservationKey: resKey,
			Owner:          owner,
			Provider:       provider,
			BudgetPeriod:   period,
			OperationID:    opID,
			ScopeID:        scopeID,
			TaskID:         taskID,
			Currency:       currency,
			ReservedMicros: reqMicros,
			ReservedTokens: reqTokens,
			State:          "reserved",
			CreatedAt:      nowStr,
			UpdatedAt:      nowStr,
		}
		st.UsageReservations[resKey] = out
		return nil
	})
	return out, err
}

// SettleSharedBudget transitions a reservation to settled (with verified usage) or
// unknown (retaining reservation hold when response was lost after provider accepted, B15).
// Per-request state transitions are strictly verified: an already settled or unknown
// reservation cannot be silently cleared or overwritten, and settling request B NEVER
// clears request A's unknown hold.
func (s *Store) SettleSharedBudget(owner, provider, period, opID string, settledMicros, settledTokens int64, unknown bool) error {
	resKey := owner + "\x00" + provider + "\x00" + period + "\x00" + opID
	return s.Update(func(st *StoreSnapshot) error {
		rec, ok := st.UsageReservations[resKey]
		if !ok {
			return errors.New("delivery: reservation not found")
		}
		if rec.Owner != owner || rec.Provider != provider || rec.BudgetPeriod != period || rec.OperationID != opID {
			return errors.New("delivery: reservation scope mismatch")
		}
		if rec.State == "unknown" {
			if unknown {
				return nil
			}
			return errors.New("delivery: unknown budget hold cannot be cleared by ordinary settlement")
		}
		if rec.State == "settled" {
			if !unknown && rec.SettledMicros == settledMicros && rec.SettledTokens == settledTokens {
				return nil
			}
			return errors.New("delivery: budget reservation already settled")
		}
		if unknown {
			rec.State = "unknown"
		} else {
			if settledMicros < 0 || settledTokens < 0 {
				return errors.New("delivery: negative settlement usage rejected")
			}
			rec.State = "settled"
			rec.SettledMicros = settledMicros
			rec.SettledTokens = settledTokens
		}
		rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		st.UsageReservations[resKey] = rec
		return nil
	})
}

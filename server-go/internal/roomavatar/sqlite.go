package roomavatar

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// Migrate creates the SQLite tables for P14 roomavatar persistence if absent.
func Migrate(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS room_avatar_drafts (
			draft_id TEXT PRIMARY KEY,
			group_id TEXT NOT NULL,
			project_id TEXT NOT NULL,
			draft_version INTEGER NOT NULL,
			expected_project_version INTEGER NOT NULL DEFAULT 0,
			source_refs TEXT NOT NULL DEFAULT '[]',
			confirmed INTEGER NOT NULL DEFAULT 0,
			formal_task_id TEXT NOT NULL DEFAULT '',
			idempotency_key TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS room_avatar_candidates (
			candidate_id TEXT PRIMARY KEY,
			source_refs TEXT NOT NULL DEFAULT '[]',
			independently_passed INTEGER NOT NULL DEFAULT 0,
			project_approved INTEGER NOT NULL DEFAULT 0,
			user_approved INTEGER NOT NULL DEFAULT 0,
			revoked INTEGER NOT NULL DEFAULT 0,
			derived_ids TEXT NOT NULL DEFAULT '[]'
		)`,
		`CREATE TABLE IF NOT EXISTS room_avatar_revoked_sources (
			source_ref TEXT PRIMARY KEY
		)`,
		`CREATE TABLE IF NOT EXISTS room_avatar_blocked_ids (
			artifact_id TEXT PRIMARY KEY
		)`,
		`CREATE TABLE IF NOT EXISTS room_avatar_summaries (
			group_id TEXT NOT NULL,
			from_seq INTEGER NOT NULL,
			to_seq INTEGER NOT NULL,
			revision INTEGER NOT NULL,
			summary_type TEXT NOT NULL,
			owner_bot_id TEXT NOT NULL,
			status TEXT NOT NULL,
			source_refs TEXT NOT NULL DEFAULT '[]',
			revoked INTEGER NOT NULL DEFAULT 0,
			lease_expires_at TEXT NOT NULL,
			PRIMARY KEY (group_id, from_seq, to_seq, revision, summary_type)
		)`,
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// AttachDB binds a SQLite DB, migrates schema, and loads persisted state.
func (e *Engine) AttachDB(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	if err := Migrate(ctx, db); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.db = db
	return e.loadFromDBLocked(ctx)
}

func (e *Engine) loadFromDBLocked(ctx context.Context) error {
	if e.db == nil {
		return nil
	}
	rRows, err := e.db.QueryContext(ctx, `SELECT source_ref FROM room_avatar_revoked_sources`)
	if err != nil {
		return err
	}
	for rRows.Next() {
		var ref string
		if rRows.Scan(&ref) == nil {
			e.revokedSrc[ref] = true
		}
	}
	_ = rRows.Close()

	bRows, err := e.db.QueryContext(ctx, `SELECT artifact_id FROM room_avatar_blocked_ids`)
	if err != nil {
		return err
	}
	for bRows.Next() {
		var id string
		if bRows.Scan(&id) == nil {
			e.blockedIDs[id] = true
		}
	}
	_ = bRows.Close()

	dRows, err := e.db.QueryContext(ctx, `SELECT draft_id, group_id, project_id, draft_version, expected_project_version, source_refs, confirmed, formal_task_id, idempotency_key FROM room_avatar_drafts`)
	if err != nil {
		return err
	}
	for dRows.Next() {
		var d Draft
		var refs string
		var conf int
		if dRows.Scan(&d.DraftID, &d.GroupID, &d.ProjectID, &d.DraftVersion, &d.ExpectedProjectVersion, &refs, &conf, &d.FormalTaskID, &d.IdempotencyKey) == nil {
			_ = json.Unmarshal([]byte(refs), &d.SourceRefs)
			d.Confirmed = conf != 0
			cp := d
			e.drafts[d.DraftID] = &cp
			if d.IdempotencyKey != "" && d.FormalTaskID != "" {
				e.dispatchKeys[d.IdempotencyKey] = d.FormalTaskID
			}
		}
	}
	_ = dRows.Close()

	cRows, err := e.db.QueryContext(ctx, `SELECT candidate_id, source_refs, independently_passed, project_approved, user_approved, revoked, derived_ids FROM room_avatar_candidates`)
	if err != nil {
		return err
	}
	for cRows.Next() {
		var c MemoryCandidate
		var refs, ders string
		var ind, pa, ua, rev int
		if cRows.Scan(&c.CandidateID, &refs, &ind, &pa, &ua, &rev, &ders) == nil {
			_ = json.Unmarshal([]byte(refs), &c.SourceRefs)
			_ = json.Unmarshal([]byte(ders), &c.DerivedIDs)
			c.IndependentlyPassed = ind != 0
			c.ProjectApproved = pa != 0
			c.UserApproved = ua != 0
			c.Revoked = rev != 0
			cp := c
			e.candidates[c.CandidateID] = &cp
			for _, ref := range c.SourceRefs {
				e.derivedFrom[ref] = append(e.derivedFrom[ref], c.CandidateID)
			}
		}
	}
	_ = cRows.Close()

	sRows, err := e.db.QueryContext(ctx, `SELECT group_id, from_seq, to_seq, revision, summary_type, owner_bot_id, status, source_refs, revoked, lease_expires_at FROM room_avatar_summaries`)
	if err != nil {
		return err
	}
	for sRows.Next() {
		var sl summaryLease
		var refs, exp string
		var rev int
		if sRows.Scan(&sl.Key.GroupID, &sl.Key.FromSeq, &sl.Key.ToSeq, &sl.Key.Revision, &sl.Key.SummaryType, &sl.OwnerBotID, &sl.Status, &refs, &rev, &exp) == nil {
			_ = json.Unmarshal([]byte(refs), &sl.SourceRefs)
			sl.Revoked = rev != 0
			sl.LeaseExpiresAt, _ = time.Parse(time.RFC3339Nano, exp)
			cp := sl
			e.summaries[sl.Key] = &cp
			for _, ref := range sl.SourceRefs {
				e.derivedFrom[ref] = append(e.derivedFrom[ref], summaryID(sl.Key))
			}
		}
	}
	_ = sRows.Close()
	return nil
}

func (e *Engine) saveDraftLocked(d *Draft) {
	if e.db == nil || d == nil {
		return
	}
	refs, _ := json.Marshal(d.SourceRefs)
	conf := 0
	if d.Confirmed {
		conf = 1
	}
	_, _ = e.db.Exec(`INSERT OR REPLACE INTO room_avatar_drafts
		(draft_id, group_id, project_id, draft_version, expected_project_version, source_refs, confirmed, formal_task_id, idempotency_key)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.DraftID, d.GroupID, d.ProjectID, d.DraftVersion, d.ExpectedProjectVersion, string(refs), conf, d.FormalTaskID, d.IdempotencyKey)
}

func (e *Engine) saveCandidateLocked(c *MemoryCandidate) {
	if e.db == nil || c == nil {
		return
	}
	refs, _ := json.Marshal(c.SourceRefs)
	ders, _ := json.Marshal(c.DerivedIDs)
	b2i := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	_, _ = e.db.Exec(`INSERT OR REPLACE INTO room_avatar_candidates
		(candidate_id, source_refs, independently_passed, project_approved, user_approved, revoked, derived_ids)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		c.CandidateID, string(refs), b2i(c.IndependentlyPassed), b2i(c.ProjectApproved), b2i(c.UserApproved), b2i(c.Revoked), string(ders))
}

func (e *Engine) saveSummaryLocked(sl *summaryLease) {
	if e.db == nil || sl == nil {
		return
	}
	refs, _ := json.Marshal(sl.SourceRefs)
	rev := 0
	if sl.Revoked {
		rev = 1
	}
	_, _ = e.db.Exec(`INSERT OR REPLACE INTO room_avatar_summaries
		(group_id, from_seq, to_seq, revision, summary_type, owner_bot_id, status, source_refs, revoked, lease_expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sl.Key.GroupID, sl.Key.FromSeq, sl.Key.ToSeq, sl.Key.Revision, sl.Key.SummaryType,
		sl.OwnerBotID, sl.Status, string(refs), rev, sl.LeaseExpiresAt.Format(time.RFC3339Nano))
}

func (e *Engine) saveRevokedSourceLocked(ref string) {
	if e.db == nil {
		return
	}
	_, _ = e.db.Exec(`INSERT OR IGNORE INTO room_avatar_revoked_sources(source_ref) VALUES (?)`, ref)
}

func (e *Engine) saveBlockedIDLocked(id string) {
	if e.db == nil {
		return
	}
	_, _ = e.db.Exec(`INSERT OR IGNORE INTO room_avatar_blocked_ids(artifact_id) VALUES (?)`, id)
}

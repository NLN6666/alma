// Package clusterserver implements the P13 center HTTP service backed by a
// shared SQLite database (WAL mode, busy_timeout, BEGIN IMMEDIATE transactions)
// so multiple independent center gateway instances share authoritative devices,
// member epochs, invites, strictly monotonic message sequences, idempotency,
// offline catch-up, delivery/read cursors, and revocations.
//
// Security boundaries:
//   - Never stores personal model credentials, passwords, or execution permissions.
//   - Issues opaque random session tokens scoped to (instanceId, userId, deviceId, memberEpoch).
//   - Revoking a device immediately invalidates its session across ALL instances.
//   - Message revocation is scoped by (groupId, instanceId, seq) to prevent cross-group collisions.
package clusterserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// HeartbeatInterval is the expected device liveness ping interval (CEN02).
	HeartbeatInterval = 15 * time.Second
	// OfflineThreshold marks a device offline/unknown when silent past 45s (CEN02).
	OfflineThreshold = 45 * time.Second
)

// Server serves the P13 center HTTP API against a shared SQLite *sql.DB.
type Server struct {
	db           *sql.DB
	mux          *http.ServeMux
	now          func() time.Time
	panelAuthURL string
	httpClient   *http.Client
}

// Option configures a Server instance.
type Option func(*Server)

// WithPanelAuthURL configures the trusted CollabPanel base URL used by
// /v1/auth/exchange to verify panelToken via GET /api/auth/whoami.
// Must be HTTPS or loopback HTTP. When unset, /v1/auth/exchange fails closed (503).
func WithPanelAuthURL(raw string) Option {
	return func(s *Server) {
		s.panelAuthURL = strings.TrimRight(strings.TrimSpace(raw), "/")
	}
}

// New constructs a Server and ensures the shared schema exists.
func New(ctx context.Context, db *sql.DB, opts ...Option) (*Server, error) {
	if db == nil {
		return nil, errors.New("clusterserver: shared db is required")
	}
	hc := &http.Client{
		Timeout:       8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	s := &Server{
		db:         db,
		mux:        http.NewServeMux(),
		now:        time.Now,
		httpClient: hc,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if s.panelAuthURL != "" {
		u, err := url.Parse(s.panelAuthURL)
		if err != nil || u.User != nil || (u.Scheme != "https" && (u.Scheme != "http" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1"))) {
			return nil, errors.New("clusterserver: panelAuthURL must be https or loopback http")
		}
	}
	if err := s.migrate(ctx); err != nil {
		return nil, err
	}
	s.registerRoutes()
	return s, nil
}

// ServeHTTP dispatches center HTTP requests.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) migrate(ctx context.Context) error {
	stmts := []string{
		`PRAGMA journal_mode = WAL`,
		`PRAGMA busy_timeout = 5000`,
		`CREATE TABLE IF NOT EXISTS center_devices (
			instance_id  TEXT NOT NULL,
			user_id      TEXT NOT NULL,
			device_id    TEXT NOT NULL,
			member_epoch INTEGER NOT NULL DEFAULT 1,
			revoked      INTEGER NOT NULL DEFAULT 0,
			discoverable INTEGER NOT NULL DEFAULT 0,
			proof_hash   TEXT NOT NULL DEFAULT '',
			last_seen_at TEXT NOT NULL DEFAULT '',
			updated_at   TEXT NOT NULL,
			PRIMARY KEY (instance_id, user_id, device_id)
		)`,
		`CREATE TABLE IF NOT EXISTS center_sessions (
			token_hash   TEXT PRIMARY KEY,
			instance_id  TEXT NOT NULL,
			user_id      TEXT NOT NULL,
			device_id    TEXT NOT NULL,
			member_epoch INTEGER NOT NULL,
			expires_at   TEXT NOT NULL,
			revoked      INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS center_members (
			instance_id      TEXT NOT NULL,
			group_id         TEXT NOT NULL,
			user_id          TEXT NOT NULL,
			device_id        TEXT NOT NULL,
			role             TEXT NOT NULL DEFAULT 'member',
			member_epoch     INTEGER NOT NULL DEFAULT 1,
			visible_from_seq INTEGER NOT NULL DEFAULT 0,
			active           INTEGER NOT NULL DEFAULT 1,
			PRIMARY KEY (instance_id, group_id, user_id, device_id)
		)`,
		`CREATE TABLE IF NOT EXISTS center_invites (
			invite_id       TEXT PRIMARY KEY,
			instance_id     TEXT NOT NULL,
			group_id        TEXT NOT NULL,
			inviter_user_id TEXT NOT NULL,
			invitee_user_id TEXT NOT NULL,
			invitee_dev_id  TEXT NOT NULL,
			status          TEXT NOT NULL DEFAULT 'pending',
			expires_at      TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS center_group_seqs (
			instance_id TEXT NOT NULL,
			group_id    TEXT NOT NULL,
			last_seq    INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (instance_id, group_id)
		)`,
		`CREATE TABLE IF NOT EXISTS center_messages (
			instance_id   TEXT NOT NULL,
			group_id      TEXT NOT NULL,
			seq           INTEGER NOT NULL,
			client_msg_id TEXT NOT NULL,
			body_hash     TEXT NOT NULL DEFAULT '',
			sender_user   TEXT NOT NULL,
			sender_device TEXT NOT NULL,
			member_epoch  INTEGER NOT NULL,
			body          TEXT NOT NULL,
			revoked       INTEGER NOT NULL DEFAULT 0,
			created_at    TEXT NOT NULL,
			PRIMARY KEY (instance_id, group_id, seq),
			UNIQUE (instance_id, group_id, sender_user, client_msg_id)
		)`,
		`CREATE TABLE IF NOT EXISTS center_cursors (
			instance_id   TEXT NOT NULL,
			group_id      TEXT NOT NULL,
			user_id       TEXT NOT NULL,
			device_id     TEXT NOT NULL,
			member_epoch  INTEGER NOT NULL,
			delivered_seq INTEGER NOT NULL DEFAULT 0,
			read_seq      INTEGER NOT NULL DEFAULT 0,
			updated_at    TEXT NOT NULL,
			PRIMARY KEY (instance_id, group_id, user_id, device_id)
		)`,
		`CREATE TABLE IF NOT EXISTS center_summary_leases (
			instance_id   TEXT NOT NULL,
			project_id    TEXT NOT NULL,
			group_id      TEXT NOT NULL,
			topic_id      TEXT NOT NULL,
			root_event_id TEXT NOT NULL,
			owner_user    TEXT NOT NULL,
			owner_device  TEXT NOT NULL,
			owner_bot_id  TEXT NOT NULL,
			source_ref    TEXT NOT NULL DEFAULT '',
			status        TEXT NOT NULL,
			expires_at    TEXT NOT NULL,
			updated_at    TEXT NOT NULL,
			PRIMARY KEY (instance_id, project_id, group_id, topic_id, root_event_id)
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return s.migrateLegacyTables(ctx)
}

func (s *Server) hasColumn(ctx context.Context, table, col string) (bool, error) {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == col {
			return true, nil
		}
	}
	return false, rows.Err()
}

// migrateLegacyTables upgrades pre-device-binding schemas fail-closed:
// legacy user-wide center_members rows are copied with device_id='' and active=0
// so an old account grant never silently expands to uninvited devices.
func (s *Server) migrateLegacyTables(ctx context.Context) error {
	if ok, err := s.hasColumn(ctx, "center_devices", "discoverable"); err == nil && !ok {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE center_devices ADD COLUMN discoverable INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if ok, err := s.hasColumn(ctx, "center_devices", "last_seen_at"); err == nil && !ok {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE center_devices ADD COLUMN last_seen_at TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if ok, err := s.hasColumn(ctx, "center_devices", "proof_hash"); err == nil && !ok {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE center_devices ADD COLUMN proof_hash TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if ok, err := s.hasColumn(ctx, "center_messages", "body_hash"); err == nil && !ok {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE center_messages ADD COLUMN body_hash TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if hasDev, err := s.hasColumn(ctx, "center_members", "device_id"); err == nil && !hasDev {
		tx, terr := s.db.BeginTx(ctx, nil)
		if terr != nil {
			return terr
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `ALTER TABLE center_members RENAME TO center_members_legacy`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE TABLE center_members (
			instance_id      TEXT NOT NULL,
			group_id         TEXT NOT NULL,
			user_id          TEXT NOT NULL,
			device_id        TEXT NOT NULL,
			role             TEXT NOT NULL DEFAULT 'member',
			member_epoch     INTEGER NOT NULL DEFAULT 1,
			visible_from_seq INTEGER NOT NULL DEFAULT 0,
			active           INTEGER NOT NULL DEFAULT 1,
			PRIMARY KEY (instance_id, group_id, user_id, device_id)
		)`); err != nil {
			return err
		}
		// Fail-closed: migrated legacy user-only rows stay inactive until explicitly bound to a device.
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO center_members (instance_id, group_id, user_id, device_id, role, member_epoch, visible_from_seq, active)
			SELECT instance_id, group_id, user_id, '', 'member', member_epoch, 0, 0 FROM center_members_legacy`); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /health", s.handleHealth)
	s.mux.HandleFunc("POST /v1/auth/exchange", s.handleAuthExchange)
	s.mux.HandleFunc("GET /v1/devices", s.handleDeviceList)
	s.mux.HandleFunc("GET /v1/devices/discover", s.handleDeviceDiscover)
	s.mux.HandleFunc("POST /v1/devices/discoverability", s.handleDeviceDiscoverability)
	s.mux.HandleFunc("POST /v1/devices/heartbeat", s.handleDeviceHeartbeat)
	s.mux.HandleFunc("POST /v1/devices/revoke", s.handleDeviceRevoke)
	s.mux.HandleFunc("POST /v1/invites", s.handleInviteCreate)
	s.mux.HandleFunc("POST /v1/invites/accept", s.handleInviteAccept)
	s.mux.HandleFunc("POST /v1/invites/reject", s.handleInviteReject)
	s.mux.HandleFunc("POST /v1/invites/revoke", s.handleInviteRevoke)
	s.mux.HandleFunc("POST /v1/members/remove", s.handleMemberRemove)
	s.mux.HandleFunc("GET /v1/members/self", s.handleMemberSelf)
	s.mux.HandleFunc("POST /v1/messages", s.handleMessageSend)
	s.mux.HandleFunc("POST /v1/messages/catchup", s.handleMessageCatchup)
	s.mux.HandleFunc("POST /v1/messages/ack", s.handleMessageAck)
	s.mux.HandleFunc("GET /v1/messages/receipts", s.handleMessageReceipts)
	s.mux.HandleFunc("POST /v1/messages/revoke", s.handleMessageRevoke)
	s.mux.HandleFunc("POST /v1/summary-leases/acquire", s.handleSummaryLeaseAcquire)
	s.mux.HandleFunc("POST /v1/summary-leases/settle", s.handleSummaryLeaseSettle)
}

type sessionInfo struct {
	InstanceID  string
	UserID      string
	DeviceID    string
	MemberEpoch int64
}

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func newOpaqueToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return "ctr_" + hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "error": msg})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if err := s.db.PingContext(r.Context()); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "shared store unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "role": "center_relay_only", "execAuthority": false})
}

func (s *Server) authenticate(r *http.Request) (sessionInfo, error) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return sessionInfo{}, errors.New("missing bearer token")
	}
	raw := strings.TrimSpace(auth[7:])
	if raw == "" {
		return sessionInfo{}, errors.New("empty bearer token")
	}
	var sess sessionInfo
	var expiresAt string
	var sessRevoked, devRevoked int
	var devEpoch int64
	err := s.db.QueryRowContext(r.Context(), `
		SELECT s.instance_id, s.user_id, s.device_id, s.member_epoch, s.expires_at, s.revoked, d.revoked, d.member_epoch
		FROM center_sessions s
		JOIN center_devices d ON d.instance_id=s.instance_id AND d.user_id=s.user_id AND d.device_id=s.device_id
		WHERE s.token_hash=?`, hashToken(raw),
	).Scan(&sess.InstanceID, &sess.UserID, &sess.DeviceID, &sess.MemberEpoch, &expiresAt, &sessRevoked, &devRevoked, &devEpoch)
	if err != nil {
		return sessionInfo{}, errors.New("invalid session")
	}
	if sessRevoked != 0 || devRevoked != 0 || sess.MemberEpoch != devEpoch {
		return sessionInfo{}, errors.New("session or device revoked")
	}
	exp, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil || !s.now().UTC().Before(exp) {
		return sessionInfo{}, errors.New("session expired")
	}
	return sess, nil
}

// handleAuthExchange verifies panelToken strictly against the configured trusted
// panelAuthURL (/api/auth/whoami) and NEVER trusts client self-claimed instanceId/userId.
func (s *Server) handleAuthExchange(w http.ResponseWriter, r *http.Request) {
	if s.panelAuthURL == "" {
		writeErr(w, http.StatusServiceUnavailable, "panel auth verifier not configured")
		return
	}
	var in struct {
		PanelToken  string `json:"panelToken"`
		DeviceID    string `json:"deviceId"`
		DeviceProof string `json:"deviceProof,omitempty"`
		TTLSeconds  int    `json:"ttlSeconds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	panelTok := strings.TrimSpace(in.PanelToken)
	devID := strings.TrimSpace(in.DeviceID)
	if panelTok == "" || devID == "" {
		writeErr(w, http.StatusBadRequest, "panelToken and deviceId are required")
		return
	}
	wReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, s.panelAuthURL+"/api/auth/whoami", nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "build whoami request failed")
		return
	}
	wReq.Header.Set("Authorization", "Bearer "+panelTok)
	wResp, err := s.httpClient.Do(wReq)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "panel auth verifier unreachable")
		return
	}
	defer wResp.Body.Close()
	if wResp.StatusCode != http.StatusOK {
		writeErr(w, http.StatusUnauthorized, "panel auth rejected")
		return
	}
	var who struct {
		InstanceID string `json:"instanceId"`
		UserID     string `json:"userId"`
	}
	if err := json.NewDecoder(wResp.Body).Decode(&who); err != nil || strings.TrimSpace(who.InstanceID) == "" || strings.TrimSpace(who.UserID) == "" {
		writeErr(w, http.StatusUnauthorized, "invalid panel whoami identity")
		return
	}
	instID := strings.TrimSpace(who.InstanceID)
	userID := strings.TrimSpace(who.UserID)

	ttl := 24 * time.Hour
	if in.TTLSeconds > 0 && in.TTLSeconds <= 7*24*3600 {
		ttl = time.Duration(in.TTLSeconds) * time.Second
	}
	now := s.now().UTC()
	nowStr := now.Format(time.RFC3339)
	exp := now.Add(ttl)

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "tx begin failed")
		return
	}
	defer tx.Rollback()

	var epoch int64
	var revoked int
	var storedProofHash string
	var issuedProof string
	err = tx.QueryRowContext(r.Context(),
		`SELECT member_epoch, revoked, proof_hash FROM center_devices WHERE instance_id=? AND user_id=? AND device_id=?`,
		instID, userID, devID,
	).Scan(&epoch, &revoked, &storedProofHash)
	if errors.Is(err, sql.ErrNoRows) {
		epoch = 1
		issuedProof = "dp_" + newOpaqueToken()[4:]
		if _, err = tx.ExecContext(r.Context(),
			`INSERT INTO center_devices (instance_id, user_id, device_id, member_epoch, revoked, discoverable, proof_hash, last_seen_at, updated_at) VALUES (?, ?, ?, 1, 0, 0, ?, ?, ?)`,
			instID, userID, devID, hashToken(issuedProof), nowStr, nowStr,
		); err != nil {
			writeErr(w, http.StatusInternalServerError, "device insert failed")
			return
		}
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "device lookup failed")
		return
	} else if revoked != 0 {
		writeErr(w, http.StatusForbidden, "device revoked; re-enrollment required")
		return
	} else {
		// Re-exchanging an existing registered device requires its independent deviceProof.
		gotProof := strings.TrimSpace(in.DeviceProof)
		if storedProofHash == "" || gotProof == "" || hashToken(gotProof) != storedProofHash {
			writeErr(w, http.StatusForbidden, "valid deviceProof required for registered device")
			return
		}
		_, _ = tx.ExecContext(r.Context(),
			`UPDATE center_devices SET last_seen_at=?, updated_at=? WHERE instance_id=? AND user_id=? AND device_id=?`,
			nowStr, nowStr, instID, userID, devID,
		)
	}

	tok := newOpaqueToken()
	if _, err = tx.ExecContext(r.Context(),
		`INSERT INTO center_sessions (token_hash, instance_id, user_id, device_id, member_epoch, expires_at, revoked) VALUES (?, ?, ?, ?, ?, ?, 0)`,
		hashToken(tok), instID, userID, devID, epoch, exp.Format(time.RFC3339),
	); err != nil {
		writeErr(w, http.StatusInternalServerError, "session insert failed")
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, "commit failed")
		return
	}
	resp := map[string]any{
		"ok":          true,
		"instanceId":  instID,
		"userId":      userID,
		"deviceId":    devID,
		"sessionTok":  tok,
		"memberEpoch": epoch,
		"expiresAt":   exp.Format(time.RFC3339),
	}
	if issuedProof != "" {
		// Returned ONCE on initial device enrollment; only SHA-256 hash is persisted.
		resp["deviceProof"] = issuedProof
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDeviceHeartbeat(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	nowStr := s.now().UTC().Format(time.RFC3339)
	if _, err := s.db.ExecContext(r.Context(),
		`UPDATE center_devices SET last_seen_at=?, updated_at=? WHERE instance_id=? AND user_id=? AND device_id=? AND revoked=0`,
		nowStr, nowStr, sess.InstanceID, sess.UserID, sess.DeviceID,
	); err != nil {
		writeErr(w, http.StatusInternalServerError, "heartbeat update failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"lastSeenAt":         nowStr,
		"heartbeatSeconds":   int(HeartbeatInterval.Seconds()),
		"offlineAfterSecond": int(OfflineThreshold.Seconds()),
	})
}

func (s *Server) handleDeviceList(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	rows, err := s.db.QueryContext(r.Context(),
		`SELECT device_id, member_epoch, revoked, last_seen_at FROM center_devices WHERE instance_id=? AND user_id=?`,
		sess.InstanceID, sess.UserID,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "device list query failed")
		return
	}
	defer rows.Close()
	now := s.now().UTC()
	type devView struct {
		DeviceID    string `json:"deviceId"`
		MemberEpoch int64  `json:"memberEpoch"`
		Revoked     bool   `json:"revoked"`
		LastSeenAt  string `json:"lastSeenAt"`
		Presence    string `json:"presence"` // online | stale | offline | revoked
	}
	out := make([]devView, 0)
	for rows.Next() {
		var d devView
		var rev int
		if err := rows.Scan(&d.DeviceID, &d.MemberEpoch, &rev, &d.LastSeenAt); err != nil {
			continue
		}
		d.Revoked = rev != 0
		if d.Revoked {
			d.Presence = "revoked"
		} else if ts, perr := time.Parse(time.RFC3339, d.LastSeenAt); perr != nil {
			d.Presence = "offline"
		} else if age := now.Sub(ts); age <= HeartbeatInterval {
			d.Presence = "online"
		} else if age <= OfflineThreshold {
			d.Presence = "stale"
		} else {
			d.Presence = "offline"
		}
		out = append(out, d)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "devices": out})
}

func (s *Server) handleDeviceDiscoverability(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var in struct {
		Discoverable bool `json:"discoverable"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	val := 0
	if in.Discoverable {
		val = 1
	}
	if _, err := s.db.ExecContext(r.Context(),
		`UPDATE center_devices SET discoverable=?, updated_at=? WHERE instance_id=? AND user_id=? AND device_id=? AND revoked=0`,
		val, s.now().UTC().Format(time.RFC3339), sess.InstanceID, sess.UserID, sess.DeviceID,
	); err != nil {
		writeErr(w, http.StatusInternalServerError, "discoverability update failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "discoverable": in.Discoverable})
}

// handleDeviceDiscover lists ONLY opted-in (discoverable=1) devices belonging to
// users who share an active group with the caller's authorized device. Never dumps
// a global directory.
func (s *Server) handleDeviceDiscover(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	groupID := strings.TrimSpace(r.URL.Query().Get("groupId"))
	if groupID == "" {
		writeErr(w, http.StatusBadRequest, "groupId is required for scoped discovery")
		return
	}
	var active int
	if err := s.db.QueryRowContext(r.Context(),
		`SELECT active FROM center_members WHERE instance_id=? AND group_id=? AND user_id=? AND device_id=?`,
		sess.InstanceID, groupID, sess.UserID, sess.DeviceID,
	).Scan(&active); err != nil || active == 0 {
		writeErr(w, http.StatusForbidden, "caller device not active in group")
		return
	}
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT DISTINCT d.user_id, d.device_id, d.last_seen_at
		FROM center_devices d
		JOIN center_members m ON m.instance_id=d.instance_id AND m.user_id=d.user_id AND m.device_id=d.device_id
		WHERE m.instance_id=? AND m.group_id=? AND m.active=1 AND d.revoked=0 AND d.discoverable=1`,
		sess.InstanceID, groupID,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "discover query failed")
		return
	}
	defer rows.Close()
	type item struct {
		UserID     string `json:"userId"`
		DeviceID   string `json:"deviceId"`
		LastSeenAt string `json:"lastSeenAt"`
	}
	out := make([]item, 0)
	for rows.Next() {
		var it item
		if rows.Scan(&it.UserID, &it.DeviceID, &it.LastSeenAt) == nil {
			out = append(out, it)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "groupId": groupID, "devices": out})
}

// handleMessageReceipts returns delivery/read receipts derived strictly from
// receiver devices' actual center_cursors rows (never sender self-report).
func (s *Server) handleMessageReceipts(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	groupID := strings.TrimSpace(r.URL.Query().Get("groupId"))
	var seq int64
	if _, err := json.Marshal(0); err == nil {
		_ = json.Unmarshal([]byte(strings.TrimSpace(r.URL.Query().Get("seq"))), &seq)
	}
	if groupID == "" || seq <= 0 {
		writeErr(w, http.StatusBadRequest, "groupId and positive seq are required")
		return
	}
	var active int
	if err := s.db.QueryRowContext(r.Context(),
		`SELECT active FROM center_members WHERE instance_id=? AND group_id=? AND user_id=? AND device_id=?`,
		sess.InstanceID, groupID, sess.UserID, sess.DeviceID,
	).Scan(&active); err != nil || active == 0 {
		writeErr(w, http.StatusForbidden, "caller device not active in group")
		return
	}
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT c.user_id, c.device_id, c.member_epoch, c.delivered_seq, c.read_seq
		FROM center_cursors c
		JOIN center_members m ON m.instance_id=c.instance_id AND m.group_id=c.group_id AND m.user_id=c.user_id AND m.device_id=c.device_id
		JOIN center_devices d ON d.instance_id=c.instance_id AND d.user_id=c.user_id AND d.device_id=c.device_id
		WHERE c.instance_id=? AND c.group_id=? AND NOT (c.user_id=? AND c.device_id=?)
		  AND m.active=1 AND d.revoked=0 AND c.member_epoch=d.member_epoch`,
		sess.InstanceID, groupID, sess.UserID, sess.DeviceID,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "receipts query failed")
		return
	}
	defer rows.Close()
	type rcpt struct {
		UserID      string `json:"userId"`
		DeviceID    string `json:"deviceId"`
		MemberEpoch int64  `json:"memberEpoch"`
		Delivered   bool   `json:"delivered"`
		Read        bool   `json:"read"`
	}
	out := make([]rcpt, 0)
	for rows.Next() {
		var it rcpt
		var delSeq, readSeq int64
		if rows.Scan(&it.UserID, &it.DeviceID, &it.MemberEpoch, &delSeq, &readSeq) == nil {
			it.Delivered = delSeq >= seq
			it.Read = readSeq >= seq
			out = append(out, it)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "groupId": groupID, "seq": seq, "receipts": out})
}

func (s *Server) handleDeviceRevoke(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var in struct {
		TargetDeviceID string `json:"targetDeviceId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	target := strings.TrimSpace(in.TargetDeviceID)
	if target == "" {
		target = sess.DeviceID
	}
	now := s.now().UTC().Format(time.RFC3339)

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "tx begin failed")
		return
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(r.Context(),
		`UPDATE center_devices SET revoked=1, member_epoch=member_epoch+1, updated_at=? WHERE instance_id=? AND user_id=? AND device_id=?`,
		now, sess.InstanceID, sess.UserID, target,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "device revoke failed")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeErr(w, http.StatusNotFound, "device not found")
		return
	}
	_, _ = tx.ExecContext(r.Context(),
		`UPDATE center_sessions SET revoked=1 WHERE instance_id=? AND user_id=? AND device_id=?`,
		sess.InstanceID, sess.UserID, target,
	)
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, "commit failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revokedDeviceId": target})
}

func (s *Server) handleInviteCreate(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var in struct {
		GroupID         string `json:"groupId"`
		InviteeUserID   string `json:"inviteeUserId"`
		InviteeDeviceID string `json:"inviteeDeviceId"`
		TTLSeconds      int    `json:"ttlSeconds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if strings.TrimSpace(in.GroupID) == "" || strings.TrimSpace(in.InviteeUserID) == "" || strings.TrimSpace(in.InviteeDeviceID) == "" {
		writeErr(w, http.StatusBadRequest, "groupId, inviteeUserId, and inviteeDeviceId are required")
		return
	}
	ttl := 24 * time.Hour
	if in.TTLSeconds > 0 {
		ttl = time.Duration(in.TTLSeconds) * time.Second
	}
	exp := s.now().UTC().Add(ttl).Format(time.RFC3339)
	inviteID := "inv_" + newOpaqueToken()[4:20]

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "tx begin failed")
		return
	}
	defer tx.Rollback()
	// Ensure inviter is an active member on THIS device (auto-seat as admin if group has no members yet).
	var memberCount int
	_ = tx.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM center_members WHERE instance_id=? AND group_id=? AND active=1`, sess.InstanceID, in.GroupID).Scan(&memberCount)
	if memberCount == 0 {
		_, _ = tx.ExecContext(r.Context(),
			`INSERT OR REPLACE INTO center_members (instance_id, group_id, user_id, device_id, role, member_epoch, visible_from_seq, active) VALUES (?, ?, ?, ?, 'admin', ?, 0, 1)`,
			sess.InstanceID, in.GroupID, sess.UserID, sess.DeviceID, sess.MemberEpoch,
		)
	} else {
		var active int
		if err := tx.QueryRowContext(r.Context(),
			`SELECT active FROM center_members WHERE instance_id=? AND group_id=? AND user_id=? AND device_id=?`,
			sess.InstanceID, in.GroupID, sess.UserID, sess.DeviceID,
		).Scan(&active); err != nil || active == 0 {
			writeErr(w, http.StatusForbidden, "inviter device not active in group")
			return
		}
	}
	if _, err := tx.ExecContext(r.Context(),
		`INSERT INTO center_invites (invite_id, instance_id, group_id, inviter_user_id, invitee_user_id, invitee_dev_id, status, expires_at) VALUES (?, ?, ?, ?, ?, ?, 'pending', ?)`,
		inviteID, sess.InstanceID, in.GroupID, sess.UserID, in.InviteeUserID, in.InviteeDeviceID, exp,
	); err != nil {
		writeErr(w, http.StatusInternalServerError, "invite insert failed")
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, "commit failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "inviteId": inviteID, "expiresAt": exp})
}

func (s *Server) handleInviteAccept(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var in struct {
		InviteID string `json:"inviteId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "tx begin failed")
		return
	}
	defer tx.Rollback()

	var instID, groupID, inviter, invitee, inviteeDev, status, expStr string
	err = tx.QueryRowContext(r.Context(),
		`SELECT instance_id, group_id, inviter_user_id, invitee_user_id, invitee_dev_id, status, expires_at FROM center_invites WHERE invite_id=?`,
		strings.TrimSpace(in.InviteID),
	).Scan(&instID, &groupID, &inviter, &invitee, &inviteeDev, &status, &expStr)
	if err != nil {
		writeErr(w, http.StatusNotFound, "invite not found")
		return
	}
	if instID != sess.InstanceID || invitee != sess.UserID || inviteeDev != sess.DeviceID {
		writeErr(w, http.StatusForbidden, "invite does not match caller identity/device")
		return
	}
	if status != "pending" {
		writeErr(w, http.StatusConflict, "invite already "+status)
		return
	}
	if exp, perr := time.Parse(time.RFC3339, expStr); perr != nil || !s.now().UTC().Before(exp) {
		writeErr(w, http.StatusConflict, "invite expired")
		return
	}
	// Verify inviter is still an active member of the group.
	var inviterActive int
	if err := tx.QueryRowContext(r.Context(),
		`SELECT active FROM center_members WHERE instance_id=? AND group_id=? AND user_id=? AND active=1 LIMIT 1`,
		instID, groupID, inviter,
	).Scan(&inviterActive); err != nil || inviterActive == 0 {
		writeErr(w, http.StatusForbidden, "inviter no longer eligible")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE center_invites SET status='accepted' WHERE invite_id=?`, in.InviteID); err != nil {
		writeErr(w, http.StatusInternalServerError, "invite update failed")
		return
	}
	var curSeq int64
	_ = tx.QueryRowContext(r.Context(), `SELECT last_seq FROM center_group_seqs WHERE instance_id=? AND group_id=?`, instID, groupID).Scan(&curSeq)
	if _, err := tx.ExecContext(r.Context(),
		`INSERT INTO center_members (instance_id, group_id, user_id, device_id, role, member_epoch, visible_from_seq, active) VALUES (?, ?, ?, ?, 'member', ?, ?, 1)
		 ON CONFLICT(instance_id, group_id, user_id, device_id) DO UPDATE SET member_epoch=center_members.member_epoch+1, visible_from_seq=excluded.visible_from_seq, active=1`,
		instID, groupID, sess.UserID, sess.DeviceID, sess.MemberEpoch, curSeq,
	); err != nil {
		writeErr(w, http.StatusInternalServerError, "member insert failed")
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, "commit failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "groupId": groupID, "status": "accepted", "visibleFromSeq": curSeq})
}

func (s *Server) handleInviteReject(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var in struct {
		InviteID string `json:"inviteId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	res, err := s.db.ExecContext(r.Context(),
		`UPDATE center_invites SET status='rejected' WHERE invite_id=? AND instance_id=? AND invitee_user_id=? AND invitee_dev_id=? AND status='pending'`,
		strings.TrimSpace(in.InviteID), sess.InstanceID, sess.UserID, sess.DeviceID,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "invite reject failed")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusConflict, "invite not pending or not owned by caller")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "rejected"})
}

func (s *Server) handleInviteRevoke(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var in struct {
		InviteID string `json:"inviteId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	res, err := s.db.ExecContext(r.Context(),
		`UPDATE center_invites SET status='revoked' WHERE invite_id=? AND instance_id=? AND inviter_user_id=? AND status='pending'`,
		strings.TrimSpace(in.InviteID), sess.InstanceID, sess.UserID,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "invite revoke failed")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusConflict, "invite not pending or not created by caller")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "revoked"})
}

func (s *Server) handleMemberRemove(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var in struct {
		GroupID string `json:"groupId"`
		UserID  string `json:"userId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	var active int
	var role string
	if err := s.db.QueryRowContext(r.Context(),
		`SELECT active, role FROM center_members WHERE instance_id=? AND group_id=? AND user_id=? AND device_id=?`,
		sess.InstanceID, in.GroupID, sess.UserID, sess.DeviceID,
	).Scan(&active, &role); err != nil || active == 0 {
		writeErr(w, http.StatusForbidden, "caller device not active in group")
		return
	}
	if role != "admin" {
		writeErr(w, http.StatusForbidden, "only group admin may remove members")
		return
	}
	res, err := s.db.ExecContext(r.Context(),
		`UPDATE center_members SET active=0, member_epoch=member_epoch+1 WHERE instance_id=? AND group_id=? AND user_id=? AND active=1`,
		sess.InstanceID, in.GroupID, in.UserID,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "member remove failed")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusNotFound, "member not active in group")
		return
	}
	var newEpoch int64
	_ = s.db.QueryRowContext(r.Context(), `SELECT MAX(member_epoch) FROM center_members WHERE instance_id=? AND group_id=? AND user_id=?`, sess.InstanceID, in.GroupID, in.UserID).Scan(&newEpoch)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "groupId": in.GroupID, "removedUserId": in.UserID,
		"memberEpoch": newEpoch, "event": "member_removed",
		"sourceRef": "member:" + sess.InstanceID + ":" + in.GroupID + ":" + in.UserID,
	})
}

// handleMemberSelf returns the authenticated device's authoritative membership,
// role, and memberEpoch for a single group directly from center_members.
func (s *Server) handleMemberSelf(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	groupID := strings.TrimSpace(r.URL.Query().Get("groupId"))
	if groupID == "" {
		writeErr(w, http.StatusBadRequest, "groupId is required")
		return
	}
	var role string
	var epoch int64
	var active int
	if err := s.db.QueryRowContext(r.Context(),
		`SELECT role, member_epoch, active FROM center_members WHERE instance_id=? AND group_id=? AND user_id=? AND device_id=?`,
		sess.InstanceID, groupID, sess.UserID, sess.DeviceID,
	).Scan(&role, &epoch, &active); err != nil || active == 0 {
		writeErr(w, http.StatusForbidden, "caller device not active in group")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "instanceId": sess.InstanceID, "userId": sess.UserID,
		"deviceId": sess.DeviceID, "groupId": groupID, "role": role,
		"memberEpoch": sess.MemberEpoch, "groupEpoch": epoch, "active": true,
	})
}

func (s *Server) handleMessageSend(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var in struct {
		GroupID     string `json:"groupId"`
		ClientMsgID string `json:"clientMsgId"`
		Body        string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if strings.TrimSpace(in.GroupID) == "" || strings.TrimSpace(in.ClientMsgID) == "" {
		writeErr(w, http.StatusBadRequest, "groupId and clientMsgId are required")
		return
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "tx begin failed")
		return
	}
	defer tx.Rollback()

	var active int
	if err := tx.QueryRowContext(r.Context(),
		`SELECT active FROM center_members WHERE instance_id=? AND group_id=? AND user_id=? AND device_id=?`,
		sess.InstanceID, in.GroupID, sess.UserID, sess.DeviceID,
	).Scan(&active); err != nil || active == 0 {
		writeErr(w, http.StatusForbidden, "device not an active member of group")
		return
	}

	bodyHash := hashToken(in.Body)
	// Idempotent replay check inside transaction: reject same clientMsgId with different content (409).
	var existingSeq int64
	var existingHash string
	if err := tx.QueryRowContext(r.Context(),
		`SELECT seq, body_hash FROM center_messages WHERE instance_id=? AND group_id=? AND sender_user=? AND client_msg_id=?`,
		sess.InstanceID, in.GroupID, sess.UserID, in.ClientMsgID,
	).Scan(&existingSeq, &existingHash); err == nil {
		if existingHash != "" && existingHash != bodyHash {
			writeErr(w, http.StatusConflict, "clientMsgId reused with different body")
			return
		}
		_ = tx.Commit()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "seq": existingSeq, "duplicate": true})
		return
	}

	// Shared SQLite transactional sequence allocation across ALL center instances.
	if _, err := tx.ExecContext(r.Context(),
		`INSERT INTO center_group_seqs (instance_id, group_id, last_seq) VALUES (?, ?, 0) ON CONFLICT(instance_id, group_id) DO NOTHING`,
		sess.InstanceID, in.GroupID,
	); err != nil {
		writeErr(w, http.StatusInternalServerError, "seq init failed")
		return
	}
	if _, err := tx.ExecContext(r.Context(),
		`UPDATE center_group_seqs SET last_seq = last_seq + 1 WHERE instance_id=? AND group_id=?`,
		sess.InstanceID, in.GroupID,
	); err != nil {
		writeErr(w, http.StatusInternalServerError, "seq bump failed")
		return
	}
	var seq int64
	if err := tx.QueryRowContext(r.Context(),
		`SELECT last_seq FROM center_group_seqs WHERE instance_id=? AND group_id=?`,
		sess.InstanceID, in.GroupID,
	).Scan(&seq); err != nil {
		writeErr(w, http.StatusInternalServerError, "seq read failed")
		return
	}

	now := s.now().UTC().Format(time.RFC3339)
	if _, err := tx.ExecContext(r.Context(),
		`INSERT INTO center_messages (instance_id, group_id, seq, client_msg_id, body_hash, sender_user, sender_device, member_epoch, body, revoked, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		sess.InstanceID, in.GroupID, seq, in.ClientMsgID, bodyHash, sess.UserID, sess.DeviceID, sess.MemberEpoch, in.Body, now,
	); err != nil {
		writeErr(w, http.StatusInternalServerError, "message insert failed")
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, "commit failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "seq": seq, "duplicate": false, "state": "center_received"})
}

func (s *Server) handleMessageCatchup(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var in struct {
		GroupID  string `json:"groupId"`
		AfterSeq int64  `json:"afterSeq"`
		Limit    int    `json:"limit"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if in.Limit <= 0 || in.Limit > 200 {
		in.Limit = 100
	}
	var active int
	var visibleFromSeq int64
	if err := s.db.QueryRowContext(r.Context(),
		`SELECT active, visible_from_seq FROM center_members WHERE instance_id=? AND group_id=? AND user_id=? AND device_id=?`,
		sess.InstanceID, in.GroupID, sess.UserID, sess.DeviceID,
	).Scan(&active, &visibleFromSeq); err != nil || active == 0 {
		writeErr(w, http.StatusForbidden, "device not an active member of group")
		return
	}
	afterSeq := in.AfterSeq
	if visibleFromSeq > afterSeq {
		afterSeq = visibleFromSeq
	}
	rows, err := s.db.QueryContext(r.Context(),
		`SELECT seq, client_msg_id, sender_user, sender_device, member_epoch, body, revoked, created_at
		 FROM center_messages
		 WHERE instance_id=? AND group_id=? AND seq>?
		 ORDER BY seq ASC LIMIT ?`,
		sess.InstanceID, in.GroupID, afterSeq, in.Limit+1,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "catchup query failed")
		return
	}
	defer rows.Close()

	type msgView struct {
		Seq          int64  `json:"seq"`
		ClientMsgID  string `json:"clientMsgId"`
		SenderUser   string `json:"senderUser"`
		SenderDevice string `json:"senderDevice"`
		MemberEpoch  int64  `json:"memberEpoch"`
		Body         string `json:"body,omitempty"`
		Revoked      bool   `json:"revoked"`
		CreatedAt    string `json:"createdAt"`
	}
	msgs := make([]msgView, 0)
	for rows.Next() {
		var m msgView
		var rev int
		if err := rows.Scan(&m.Seq, &m.ClientMsgID, &m.SenderUser, &m.SenderDevice, &m.MemberEpoch, &m.Body, &rev, &m.CreatedAt); err != nil {
			continue
		}
		m.Revoked = rev != 0
		if m.Revoked {
			m.Body = ""
		}
		msgs = append(msgs, m)
	}
	hasMore := false
	if len(msgs) > in.Limit {
		hasMore = true
		msgs = msgs[:in.Limit]
	}
	nextAfter := afterSeq
	if len(msgs) > 0 {
		nextAfter = msgs[len(msgs)-1].Seq
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "messages": msgs, "hasMore": hasMore, "nextAfterSeq": nextAfter})
}

func (s *Server) handleMessageAck(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var in struct {
		GroupID      string `json:"groupId"`
		DeliveredSeq int64  `json:"deliveredSeq"`
		ReadSeq      int64  `json:"readSeq"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	var active int
	var visibleFromSeq int64
	if err := s.db.QueryRowContext(r.Context(),
		`SELECT active, visible_from_seq FROM center_members WHERE instance_id=? AND group_id=? AND user_id=? AND device_id=?`,
		sess.InstanceID, in.GroupID, sess.UserID, sess.DeviceID,
	).Scan(&active, &visibleFromSeq); err != nil || active == 0 {
		writeErr(w, http.StatusForbidden, "caller device not active in group")
		return
	}
	var maxSeq int64
	_ = s.db.QueryRowContext(r.Context(), `SELECT last_seq FROM center_group_seqs WHERE instance_id=? AND group_id=?`, sess.InstanceID, in.GroupID).Scan(&maxSeq)
	if in.DeliveredSeq < 0 || in.ReadSeq < 0 || in.DeliveredSeq > maxSeq || in.ReadSeq > maxSeq {
		writeErr(w, http.StatusBadRequest, "ack cursor exceeds group max seq")
		return
	}
	if (in.DeliveredSeq > 0 && in.DeliveredSeq <= visibleFromSeq) || (in.ReadSeq > 0 && in.ReadSeq <= visibleFromSeq) {
		writeErr(w, http.StatusForbidden, "ack cursor before member visible range")
		return
	}
	now := s.now().UTC().Format(time.RFC3339)
	_, err = s.db.ExecContext(r.Context(), `
		INSERT INTO center_cursors (instance_id, group_id, user_id, device_id, member_epoch, delivered_seq, read_seq, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(instance_id, group_id, user_id, device_id) DO UPDATE SET
			member_epoch = excluded.member_epoch,
			delivered_seq = MAX(center_cursors.delivered_seq, excluded.delivered_seq),
			read_seq = MAX(center_cursors.read_seq, excluded.read_seq),
			updated_at = excluded.updated_at`,
		sess.InstanceID, in.GroupID, sess.UserID, sess.DeviceID, sess.MemberEpoch, in.DeliveredSeq, in.ReadSeq, now,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "cursor update failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleMessageRevoke scopes revocation strictly by (instanceId, groupId, seq)
// and sender identity so revoking msg seq=1 in group A NEVER affects group B.
func (s *Server) handleMessageRevoke(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var in struct {
		GroupID string `json:"groupId"`
		Seq     int64  `json:"seq"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	res, err := s.db.ExecContext(r.Context(),
		`UPDATE center_messages SET revoked=1, body='' WHERE instance_id=? AND group_id=? AND seq=? AND sender_user=?`,
		sess.InstanceID, in.GroupID, in.Seq, sess.UserID,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "message revoke failed")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeErr(w, http.StatusNotFound, "message not found or not owned by caller")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "groupId": in.GroupID, "seq": in.Seq, "revoked": true,
		"event":     "source_revoked",
		"sourceRef": "msg:" + sess.InstanceID + ":" + in.GroupID + ":" + jsonInt64(in.Seq),
	})
}

func jsonInt64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// handleSummaryLeaseAcquire atomically grants a single shared summary lease per
// (instanceId, projectId, groupId, topicId, rootEventId) across ALL center
// instances. Active leases held by another owner or leases in unknown_hold
// return 409 Conflict so two bots never generate duplicate paid summaries.
func (s *Server) handleSummaryLeaseAcquire(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var in struct {
		ProjectID    string `json:"projectId"`
		GroupID      string `json:"groupId"`
		TopicID      string `json:"topicId"`
		RootEventID  string `json:"rootEventId"`
		BotID        string `json:"botId"`
		SourceRef    string `json:"sourceRef"`
		LeaseSeconds int    `json:"leaseSeconds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	in.ProjectID = strings.TrimSpace(in.ProjectID)
	in.GroupID = strings.TrimSpace(in.GroupID)
	in.TopicID = strings.TrimSpace(in.TopicID)
	in.RootEventID = strings.TrimSpace(in.RootEventID)
	in.BotID = strings.TrimSpace(in.BotID)
	if in.ProjectID == "" || in.GroupID == "" || in.TopicID == "" || in.RootEventID == "" || in.BotID == "" {
		writeErr(w, http.StatusBadRequest, "projectId, groupId, topicId, rootEventId, and botId are required")
		return
	}
	ttl := 120 * time.Second
	if in.LeaseSeconds > 0 && in.LeaseSeconds <= 600 {
		ttl = time.Duration(in.LeaseSeconds) * time.Second
	}
	now := s.now().UTC()
	exp := now.Add(ttl)

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "tx begin failed")
		return
	}
	defer tx.Rollback()

	var active int
	if err := tx.QueryRowContext(r.Context(),
		`SELECT active FROM center_members WHERE instance_id=? AND group_id=? AND user_id=? AND device_id=?`,
		sess.InstanceID, in.GroupID, sess.UserID, sess.DeviceID,
	).Scan(&active); err != nil || active == 0 {
		writeErr(w, http.StatusForbidden, "caller device not an active member of group")
		return
	}

	var curUser, curDev, curBot, curStatus, curExpStr string
	qerr := tx.QueryRowContext(r.Context(),
		`SELECT owner_user, owner_device, owner_bot_id, status, expires_at FROM center_summary_leases
		 WHERE instance_id=? AND project_id=? AND group_id=? AND topic_id=? AND root_event_id=?`,
		sess.InstanceID, in.ProjectID, in.GroupID, in.TopicID, in.RootEventID,
	).Scan(&curUser, &curDev, &curBot, &curStatus, &curExpStr)
	if qerr == nil {
		if curStatus == "unknown_hold" {
			writeErr(w, http.StatusConflict, "summary outcome unknown; refusing to re-bill")
			return
		}
		if curStatus == "completed" {
			writeErr(w, http.StatusConflict, "summary already completed for root event")
			return
		}
		if curStatus == "held" {
			if curExp, perr := time.Parse(time.RFC3339, curExpStr); perr == nil && now.Before(curExp) {
				if curUser != sess.UserID || curDev != sess.DeviceID || curBot != in.BotID {
					writeErr(w, http.StatusConflict, "summary lease already held by another owner")
					return
				}
			}
		}
	} else if !errors.Is(qerr, sql.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, "summary lease lookup failed")
		return
	}

	nowStr := now.Format(time.RFC3339)
	expStr := exp.Format(time.RFC3339)
	if _, err := tx.ExecContext(r.Context(),
		`INSERT INTO center_summary_leases (instance_id, project_id, group_id, topic_id, root_event_id, owner_user, owner_device, owner_bot_id, source_ref, status, expires_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'held', ?, ?)
		 ON CONFLICT(instance_id, project_id, group_id, topic_id, root_event_id) DO UPDATE SET
		   owner_user=excluded.owner_user, owner_device=excluded.owner_device, owner_bot_id=excluded.owner_bot_id,
		   source_ref=excluded.source_ref, status='held', expires_at=excluded.expires_at, updated_at=excluded.updated_at`,
		sess.InstanceID, in.ProjectID, in.GroupID, in.TopicID, in.RootEventID,
		sess.UserID, sess.DeviceID, in.BotID, in.SourceRef, expStr, nowStr,
	); err != nil {
		writeErr(w, http.StatusInternalServerError, "summary lease write failed")
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, "commit failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "ownerUserId": sess.UserID, "ownerDeviceId": sess.DeviceID,
		"ownerBotId": in.BotID, "status": "held", "expiresAt": expStr,
	})
}

func (s *Server) handleSummaryLeaseSettle(w http.ResponseWriter, r *http.Request) {
	sess, err := s.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var in struct {
		ProjectID   string `json:"projectId"`
		GroupID     string `json:"groupId"`
		TopicID     string `json:"topicId"`
		RootEventID string `json:"rootEventId"`
		BotID       string `json:"botId"`
		Outcome     string `json:"outcome"` // completed | unknown | released
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	var target string
	switch in.Outcome {
	case "completed":
		target = "completed"
	case "unknown":
		target = "unknown_hold"
	case "released":
		target = "released"
	default:
		writeErr(w, http.StatusBadRequest, "outcome must be completed, unknown, or released")
		return
	}
	res, err := s.db.ExecContext(r.Context(),
		`UPDATE center_summary_leases SET status=?, updated_at=?
		 WHERE instance_id=? AND project_id=? AND group_id=? AND topic_id=? AND root_event_id=?
		   AND owner_user=? AND owner_device=? AND owner_bot_id=? AND status='held'`,
		target, s.now().UTC().Format(time.RFC3339),
		sess.InstanceID, in.ProjectID, in.GroupID, in.TopicID, in.RootEventID,
		sess.UserID, sess.DeviceID, in.BotID,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "summary lease settle failed")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusConflict, "lease not held by caller or already finalized/unknown")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": target})
}

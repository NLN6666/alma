package clusterstate

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// Migrate creates the SQLite tables for P13 cluster state if absent.
func Migrate(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS cluster_meta (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS cluster_bindings (
			alma_user_id TEXT PRIMARY KEY,
			panel_instance TEXT NOT NULL,
			panel_user_id TEXT NOT NULL,
			panel_username TEXT NOT NULL,
			gitea_instance TEXT NOT NULL DEFAULT '',
			gitea_user_id TEXT NOT NULL DEFAULT '',
			gitea_username TEXT NOT NULL DEFAULT '',
			generation INTEGER NOT NULL DEFAULT 1,
			revoked INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS cluster_devices (
			device_id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			org_id TEXT NOT NULL,
			project_ids TEXT NOT NULL DEFAULT '[]',
			discoverable INTEGER NOT NULL DEFAULT 0,
			route_id TEXT NOT NULL DEFAULT '',
			gateway_id TEXT NOT NULL DEFAULT '',
			session_gen INTEGER NOT NULL DEFAULT 1,
			last_seen TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			revoked INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS cluster_invites (
			invite_id TEXT PRIMARY KEY,
			group_id TEXT NOT NULL,
			sender_user_id TEXT NOT NULL,
			target_user_id TEXT NOT NULL,
			target_device_id TEXT NOT NULL,
			history_from_seq INTEGER NOT NULL DEFAULT 0,
			expires_at TEXT NOT NULL,
			member_epoch INTEGER NOT NULL DEFAULT 1,
			status TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS cluster_members (
			group_id TEXT NOT NULL,
			user_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			member_epoch INTEGER NOT NULL DEFAULT 1,
			history_from_seq INTEGER NOT NULL DEFAULT 0,
			read_cursor INTEGER NOT NULL DEFAULT 0,
			delivered_seq INTEGER NOT NULL DEFAULT 0,
			active INTEGER NOT NULL DEFAULT 1,
			PRIMARY KEY (group_id, user_id, device_id)
		)`,
		`CREATE TABLE IF NOT EXISTS cluster_messages (
			group_id TEXT NOT NULL,
			seq INTEGER NOT NULL,
			sender_user_id TEXT NOT NULL,
			sender_device_id TEXT NOT NULL,
			client_message_id TEXT NOT NULL,
			body TEXT NOT NULL,
			recalled INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			PRIMARY KEY (group_id, seq),
			UNIQUE (group_id, sender_device_id, client_message_id)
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
func (s *Store) AttachDB(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	if err := Migrate(ctx, db); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.db = db
	return s.loadFromDBLocked(ctx)
}

func (s *Store) loadFromDBLocked(ctx context.Context) error {
	if s.db == nil {
		return nil
	}
	// Load localOnly / centerHealth metadata.
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM cluster_meta`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil {
			switch k {
			case "local_only":
				s.localOnly = v == "1"
			case "center_health":
				s.centerHealth = CenterHealth(v)
			case "last_sync_at":
				if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
					s.lastSyncAt = t
				}
			}
		}
	}
	_ = rows.Close()

	// Load bindings.
	bRows, err := s.db.QueryContext(ctx, `SELECT alma_user_id, panel_instance, panel_user_id, panel_username, gitea_instance, gitea_user_id, gitea_username, generation, revoked FROM cluster_bindings`)
	if err != nil {
		return err
	}
	for bRows.Next() {
		var b IdentityBinding
		var rev int
		if bRows.Scan(&b.AlmaUserID, &b.PanelInstance, &b.PanelUserID, &b.PanelUsername, &b.GiteaInstance, &b.GiteaUserID, &b.GiteaUsername, &b.Generation, &rev) == nil {
			b.Revoked = rev != 0
			cp := b
			s.bindings[b.AlmaUserID] = &cp
		}
	}
	_ = bRows.Close()

	// Load devices.
	dRows, err := s.db.QueryContext(ctx, `SELECT device_id, user_id, org_id, project_ids, discoverable, route_id, gateway_id, session_gen, last_seen, expires_at, revoked FROM cluster_devices`)
	if err != nil {
		return err
	}
	for dRows.Next() {
		var d DeviceRecord
		var projs, ls, exp string
		var disc, rev int
		if dRows.Scan(&d.DeviceID, &d.UserID, &d.OrgID, &projs, &disc, &d.RouteID, &d.GatewayID, &d.SessionGen, &ls, &exp, &rev) == nil {
			d.Discoverable = disc != 0
			d.Revoked = rev != 0
			d.LastSeen, _ = time.Parse(time.RFC3339Nano, ls)
			d.ExpiresAt, _ = time.Parse(time.RFC3339Nano, exp)
			var list []string
			_ = json.Unmarshal([]byte(projs), &list)
			d.ProjectIDs = make(map[string]bool, len(list))
			for _, p := range list {
				d.ProjectIDs[p] = true
			}
			cp := d
			s.devices[d.DeviceID] = &cp
		}
	}
	_ = dRows.Close()

	// Load invites.
	iRows, err := s.db.QueryContext(ctx, `SELECT invite_id, group_id, sender_user_id, target_user_id, target_device_id, history_from_seq, expires_at, member_epoch, status FROM cluster_invites`)
	if err != nil {
		return err
	}
	for iRows.Next() {
		var inv Invite
		var exp string
		if iRows.Scan(&inv.InviteID, &inv.GroupID, &inv.SenderUserID, &inv.TargetUserID, &inv.TargetDeviceID, &inv.HistoryFromSeq, &exp, &inv.MemberEpoch, &inv.Status) == nil {
			inv.ExpiresAt, _ = time.Parse(time.RFC3339Nano, exp)
			cp := inv
			s.invites[inv.InviteID] = &cp
		}
	}
	_ = iRows.Close()

	// Load members.
	mRows, err := s.db.QueryContext(ctx, `SELECT group_id, user_id, device_id, member_epoch, history_from_seq, read_cursor, delivered_seq, active FROM cluster_members`)
	if err != nil {
		return err
	}
	for mRows.Next() {
		var m GroupMember
		var act int
		if mRows.Scan(&m.GroupID, &m.UserID, &m.DeviceID, &m.MemberEpoch, &m.HistoryFromSeq, &m.ReadCursor, &m.DeliveredSeq, &act) == nil {
			m.Active = act != 0
			cp := m
			s.members[memberKey(m.GroupID, m.UserID, m.DeviceID)] = &cp
		}
	}
	_ = mRows.Close()

	// Load messages.
	msgRows, err := s.db.QueryContext(ctx, `SELECT group_id, seq, sender_user_id, sender_device_id, client_message_id, body, recalled, created_at FROM cluster_messages ORDER BY group_id, seq`)
	if err != nil {
		return err
	}
	for msgRows.Next() {
		var msg GroupMessage
		var rec int
		var ts string
		if msgRows.Scan(&msg.GroupID, &msg.Seq, &msg.SenderUserID, &msg.SenderDeviceID, &msg.ClientMessageID, &msg.Body, &rec, &ts) == nil {
			msg.Recalled = rec != 0
			msg.CreatedAt, _ = time.Parse(time.RFC3339Nano, ts)
			s.messages[msg.GroupID] = append(s.messages[msg.GroupID], msg)
			s.dedup[dedupKey(msg.GroupID, msg.SenderDeviceID, msg.ClientMessageID)] = msg.Seq
			if msg.Seq > s.nextSeq[msg.GroupID] {
				s.nextSeq[msg.GroupID] = msg.Seq
			}
		}
	}
	_ = msgRows.Close()
	return nil
}

func (s *Store) saveMetaLocked(k, v string) error {
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO cluster_meta(key, value) VALUES (?, ?)`, k, v)
	return err
}

func (s *Store) saveBindingLocked(b *IdentityBinding) error {
	if s.db == nil || b == nil {
		return nil
	}
	rev := 0
	if b.Revoked {
		rev = 1
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO cluster_bindings
		(alma_user_id, panel_instance, panel_user_id, panel_username, gitea_instance, gitea_user_id, gitea_username, generation, revoked)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		b.AlmaUserID, b.PanelInstance, b.PanelUserID, b.PanelUsername, b.GiteaInstance, b.GiteaUserID, b.GiteaUsername, b.Generation, rev)
	return err
}

func (s *Store) saveDeviceLocked(d *DeviceRecord) error {
	if s.db == nil || d == nil {
		return nil
	}
	list := make([]string, 0, len(d.ProjectIDs))
	for p := range d.ProjectIDs {
		list = append(list, p)
	}
	pj, _ := json.Marshal(list)
	disc, rev := 0, 0
	if d.Discoverable {
		disc = 1
	}
	if d.Revoked {
		rev = 1
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO cluster_devices
		(device_id, user_id, org_id, project_ids, discoverable, route_id, gateway_id, session_gen, last_seen, expires_at, revoked)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.DeviceID, d.UserID, d.OrgID, string(pj), disc, d.RouteID, d.GatewayID, d.SessionGen,
		d.LastSeen.Format(time.RFC3339Nano), d.ExpiresAt.Format(time.RFC3339Nano), rev)
	return err
}

func (s *Store) saveInviteLocked(inv *Invite) error {
	if s.db == nil || inv == nil {
		return nil
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO cluster_invites
		(invite_id, group_id, sender_user_id, target_user_id, target_device_id, history_from_seq, expires_at, member_epoch, status)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		inv.InviteID, inv.GroupID, inv.SenderUserID, inv.TargetUserID, inv.TargetDeviceID, inv.HistoryFromSeq,
		inv.ExpiresAt.Format(time.RFC3339Nano), inv.MemberEpoch, inv.Status)
	return err
}

func (s *Store) saveMemberLocked(m *GroupMember) error {
	if s.db == nil || m == nil {
		return nil
	}
	act := 0
	if m.Active {
		act = 1
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO cluster_members
		(group_id, user_id, device_id, member_epoch, history_from_seq, read_cursor, delivered_seq, active)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		m.GroupID, m.UserID, m.DeviceID, m.MemberEpoch, m.HistoryFromSeq, m.ReadCursor, m.DeliveredSeq, act)
	return err
}

func (s *Store) saveMessageLocked(msg GroupMessage) error {
	if s.db == nil {
		return nil
	}
	rec := 0
	if msg.Recalled {
		rec = 1
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO cluster_messages
		(group_id, seq, sender_user_id, sender_device_id, client_message_id, body, recalled, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		msg.GroupID, msg.Seq, msg.SenderUserID, msg.SenderDeviceID, msg.ClientMessageID, msg.Body, rec, msg.CreatedAt.Format(time.RFC3339Nano))
	return err
}

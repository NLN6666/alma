package app

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

// No Team or legacy room reads occur during login, refresh or discovery.
func centerSources(ctx context.Context, local *api.Client, client *collab.Client, cluster clusterView) []centerLegacySource {
	var sources []centerLegacySource
	if me, seats, err := legacyRoster(ctx, local, true); err == nil {
		if channels, err := local.CVTeamChannels(ctx); err == nil {
			for _, ch := range channels {
				if snap, err := legacySnapshot(ctx, local, ch, seats, me); err == nil {
					sources = append(sources, snap.centerLegacySource)
				}
			}
		}
	}
	for _, summary := range cluster.Rooms {
		result, err := roomExchange(ctx, client, cluster, clusterAction{Op: "read", Room: summary.ID})
		if err != nil {
			continue
		}
		room := result.Room
		if room.CreatorSeat != result.Seat {
			continue
		}
		src := centerLegacySource{Kind: "p11", Source: room.ID, Title: room.Title, Revision: room.Revision, Count: len(room.Posts)}
		for _, member := range room.Members {
			src.Seats = append(src.Seats, centerLegacySeat{ID: member.Seat, Name: member.Name, User: member.User})
			if member.Seat == result.Seat {
				last := len(src.Seats) - 1
				src.Seats[0], src.Seats[last] = src.Seats[last], src.Seats[0]
			}
		}
		if len(src.Seats) > 0 && src.Seats[0].ID == result.Seat {
			sources = append(sources, src)
		}
	}
	return sources
}

func (s *centerState) migrationRequest(q centerCommand) (centerCommand, bool) {
	q.User, q.Device, q.Profile, q.Presence = s.view.User, s.view.Device, s.binding.Profile, s.view.Presence
	if q.Op != "migrate" {
		return q, true
	}
	if q.Migration == nil {
		return q, false
	}
	for _, src := range s.migration.Sources {
		if q.Migration.Kind != src.Kind || q.Migration.Source != src.Source {
			continue
		}
		q.ClientMessageID = qwPaUUID()
		m := &centerMigration{Kind: src.Kind, Source: src.Source, Title: src.Title, Digest: src.Digest, Revision: src.Revision, Seats: slices.Clone(src.Seats)}
		seen := map[string]bool{}
		for i := range m.Seats {
			seat := &m.Seats[i]
			seat.Device = s.migration.Mapping[seat.ID]
			if i == 0 {
				seat.Device = q.Device
			} else if src.Kind == "team" {
				seat.Proof = linkDigest(legacyChallenge(q.Profile, q.ClientMessageID, seat.Device, src.Digest))
			}
			if seat.Device == "" || seen[seat.Device] {
				return q, false
			}
			seen[seat.Device] = true
		}
		q.Migration = m
		return q, true
	}
	return q, false
}

func (v centerView) migrationByID(id string) (centerMigrationView, bool) {
	for _, m := range v.Migrations {
		if m.ID == id && m.Status == "pending" && m.Until.After(v.Now) {
			return m, true
		}
	}
	return centerMigrationView{}, false
}

func prepareMigration(ctx context.Context, local *api.Client, client *collab.Client, cluster clusterView, v centerView, q centerCommand) (*centerMigration, error) {
	if q.Op == "migrate" {
		m := q.Migration
		if m.Kind == "team" {
			_, err := verifyOldTeam(ctx, local, centerMigrationView{Source: m.Source, Title: m.Title, Digest: m.Digest, Seats: m.Seats}, true)
			return m, err
		}
		if m.Kind != "p11" || len(m.Seats) == 0 || cluster.selfSeat() != m.Seats[0].ID {
			return nil, errCenterSource
		}
		m.LegacyDevice, m.LegacyPresence = cluster.DeviceID, cluster.Presence
		return m, nil
	}
	request, ok := v.migrationByID(q.Invite)
	if !ok {
		return nil, errCenterSource
	}
	if request.Kind == "team" {
		return oldTeamAction(ctx, local, request, q)
	}
	if request.Kind != "p11" || cluster.Project != v.Project || cluster.User != v.User || !slices.ContainsFunc(request.Seats, func(s centerLegacySeat) bool { return s.Device == v.Device && s.ID == cluster.selfSeat() }) {
		return nil, errCenterSource
	}
	if q.Op == "proveMigration" {
		_, err := roomExchange(ctx, client, cluster, clusterAction{Op: "migrationConsent", Room: request.Source, ID: q.Invite, Text: "Alma Center: " + q.Invite + " " + q.Device})
		return nil, err
	}
	if q.Op != "confirmMigration" && q.Op != "finishMigration" {
		return nil, errCenterSource
	}
	return &centerMigration{Kind: "p11", LegacyDevice: cluster.DeviceID, LegacyPresence: cluster.Presence}, nil
}

func (a *App) centerMigrate(s *centerState, q centerCommand) {
	if !s.connected || s.pending != nil {
		return
	}
	st := a.collab.native.session
	var cluster clusterView
	if g := a.collab.clusters[s.project]; a.sharedRoomOnline(g) {
		cluster = g.view
		cluster.Rooms = slices.Clone(cluster.Rooms)
	}
	q, ok := s.migrationRequest(q)
	if !ok {
		s.migration.Notice = centerL("migrationFailed", "Cannot verify this migration. Check the original channel, identities and history.")
		return
	}
	s.busy = true
	local, client, v := a.client, st.Client, s.view
	go func() {
		ctx, cancel := context.WithTimeout(s.ctx, 12*time.Second)
		defer cancel()
		var sources []centerLegacySource
		var m *centerMigration
		var err error
		if q.Op == "scanMigration" {
			sources = centerSources(ctx, local, client, cluster)
		} else {
			m, err = prepareMigration(ctx, local, client, cluster, v, q)
		}
		a.update(func() {
			if a.collab.centers[s.project] != s || st != a.collab.native.session || s.ctx.Err() != nil {
				return
			}
			s.busy = false
			switch {
			case errors.Is(err, errCenterTopics):
				s.migration.Notice = centerL("migrationTopics", "Turn off topic-triggered replies for the original team before posting migration confirmations.")
			case err != nil || q.Op == "scanMigration" && len(sources) == 0:
				if q.Op == "scanMigration" {
					s.migration.Sources = nil
				}
				s.migration.Notice = centerL("migrationFailed", "Cannot verify this migration. Check the original channel, identities and history.")
			case q.Op == "scanMigration":
				s.migration.Sources = sources
				s.migration.Mapping = map[string]string{}
				s.migration.Selected = ""
				s.migration.Notice = centerL("migrationReady", "Verify the original members and their target devices before requesting approval.")
			case q.Op == "proveMigration":
				if s.migration.Proved == nil {
					s.migration.Proved = map[string]bool{}
				}
				s.migration.Proved[q.Invite] = true
				s.migration.Notice = centerL("migrationProofSent", "Confirmed in the original channel. Now confirm on this device.")
			case q.Op == "announceMigration":
				s.migration.Notice = centerL("migrationPosted", "Request posted. Each member must approve in both places.")
			default:
				q.Migration = m
				a.centerDispatch(s, st, q)
				return
			}
			if s.refresh {
				s.refresh = false
				a.centerDo(s, centerCommand{Op: "pulse"})
			}
		})
	}()
}

func (a *App) centerMigrationApplied(s *centerState, q centerCommand) {
	maps.DeleteFunc(s.migration.Proved, func(id string, _ bool) bool { _, ok := s.view.migrationByID(id); return !ok })
	switch q.Op {
	case "migrate":
		s.migration.Sources = nil
		if q.Migration.Kind == "team" {
			a.centerDo(s, centerCommand{Op: "announceMigration", Invite: q.ClientMessageID})
		} else {
			s.migration.Notice = centerL("migrationPosted", "Request posted. Each member must approve in both places.")
		}
	case "finishMigration":
		s.migration = centerMigrationDraft{Notice: centerL("migrationDone", "Team history imported.")}
	case "declineMigration", "cancelMigration", "confirmMigration":
		s.migration.Notice = ""
	}
}

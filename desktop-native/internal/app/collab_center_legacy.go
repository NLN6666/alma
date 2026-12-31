package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

type centerMigration struct {
	Kind           string             `json:"kind"`
	Source         string             `json:"source,omitempty"`
	Title          string             `json:"title,omitempty"`
	Revision       int                `json:"revision,omitempty"`
	Seats          []centerLegacySeat `json:"seats,omitempty"`
	Digest         string             `json:"digest,omitempty"`
	LegacyDevice   string             `json:"legacyDevice,omitempty"`
	LegacyPresence string             `json:"legacyPresence,omitempty"`
	Code           string             `json:"code,omitempty"`
	Transcript     string             `json:"transcript,omitempty"`
}

type centerLegacySeat struct {
	ID        string `json:"id"`
	Device    string `json:"device"`
	Name      string `json:"-"`
	User      string `json:"-"`
	Proof     string `json:"proof,omitempty"`
	Confirmed bool   `json:"confirmed,omitempty"`
}

type centerLegacyPost struct {
	ID     string    `json:"id"`
	Author string    `json:"author"`
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
}

type centerMigrationView struct {
	ID, Kind, Title, Source, Owner, Digest, Status, Team string
	Revision                                             int
	Seats                                                []centerLegacySeat
	Until                                                time.Time
}

type centerLegacySource struct {
	Kind, Source, Title, Digest string
	Revision, Count             int
	Seats                       []centerLegacySeat
}

type centerMigrationDraft struct {
	Sources          []centerLegacySource
	Selected, Notice string
	Mapping          map[string]string
	Proved           map[string]bool
}

var errCenterSource = errors.New("cannot verify migration source")
var errCenterTopics = errors.New("legacy channel may trigger topic replies")

const legacyAnnouncement = "Alma Center / migrate "
const legacyApproval = "Alma Center / approve "

// The desktop can attest only its own original channel. The center has no
// access to local Team bearer tokens. Bind every approval to the same frozen
// text snapshot, old author ID, target device and one request, not a name.
type legacyChannel struct {
	centerLegacySource
	me, transcript string
	markers        map[string]string
}

func legacyRoster(ctx context.Context, local *api.Client, host bool) (string, []centerLegacySeat, error) {
	if local == nil {
		return "", nil, errCenterSource
	}
	status, err := local.TeamStatus(ctx)
	if err != nil || status.Me == nil || status.Me.ID == "" || host && status.Mode != "host" || !host && status.Mode != "member" {
		return "", nil, errCenterSource
	}
	roster, err := local.TeamMembers(ctx)
	if err != nil || roster.Organizer.ID != "organizer" {
		return "", nil, errCenterSource
	}
	seats := []centerLegacySeat{{ID: roster.Organizer.ID, Name: roster.Organizer.Name}}
	for _, m := range roster.Members {
		if m.Status == "active" {
			seats = append(seats, centerLegacySeat{ID: m.ID, Name: m.Name})
		}
	}
	if !slices.ContainsFunc(seats, func(s centerLegacySeat) bool { return s.ID == status.Me.ID }) || (seats[0].ID == status.Me.ID) != host {
		return "", nil, errCenterSource
	}
	return status.Me.ID, seats, nil
}

func legacySnapshot(ctx context.Context, local *api.Client, ch api.CVTeamChannel, seats []centerLegacySeat, me string) (legacyChannel, error) {
	var out legacyChannel
	if ch.Kind != "channel" || ch.ArchivedAt != nil || ch.Generating || ch.ThreadID == "" {
		return out, errCenterSource
	}
	rows, err := local.CVTeamMessages(ctx, ch.ThreadID)
	if err != nil {
		return out, errCenterSource
	}
	out.me = me
	out.markers = make(map[string]string)
	posts := make([]centerLegacyPost, 0, len(rows))
	for _, m := range rows {
		if m.ThreadID != ch.ThreadID || m.ID == "" {
			return out, errCenterSource
		}
		author := "alma"
		if m.Role == "user" && m.Metadata.TeamAuthor != nil {
			author = m.Metadata.TeamAuthor.MemberID
			if !slices.ContainsFunc(seats, func(s centerLegacySeat) bool { return s.ID == author }) {
				return out, errCenterSource
			}
		} else if m.Role != "assistant" {
			return out, errCenterSource
		}
		text := cvTeamTextOf(&m)
		if strings.HasPrefix(text, legacyAnnouncement) || strings.HasPrefix(text, legacyApproval) {
			out.markers[author+"\x00"+text] = m.ID
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, m.Timestamp)
		if err != nil || text == "" || centerTextLength(text) > 16000 {
			return out, errCenterSource
		}
		posts = append(posts, centerLegacyPost{ID: m.ID, Author: author, At: at.UTC(), Text: text})
	}
	raw, err := json.Marshal(posts)
	if err != nil || len(raw) > 2<<20 {
		return out, errCenterSource
	}
	out.transcript = string(raw)
	out.centerLegacySource = centerLegacySource{Kind: "team", Source: ch.ThreadID, Title: ch.Name, Count: len(posts), Seats: seats, Digest: linkDigest(out.transcript)}
	return out, nil
}

func verifyOldTeam(ctx context.Context, local *api.Client, v centerMigrationView, host bool) (legacyChannel, error) {
	me, seats, err := legacyRoster(ctx, local, host)
	if err != nil || len(seats) != len(v.Seats) {
		return legacyChannel{}, errCenterSource
	}
	for _, s := range seats {
		if !slices.ContainsFunc(v.Seats, func(row centerLegacySeat) bool { return row.ID == s.ID }) {
			return legacyChannel{}, errCenterSource
		}
	}
	chs, err := local.CVTeamChannels(ctx)
	if err == nil {
		for _, ch := range chs {
			if ch.ThreadID != v.Source || ch.Name != v.Title {
				continue
			}
			snapshot, err := legacySnapshot(ctx, local, ch, seats, me)
			if err == nil && snapshot.Digest == v.Digest {
				return snapshot, nil
			}
		}
	}
	return legacyChannel{}, errCenterSource
}

func legacyChallenge(profile, id, device, digest string) string {
	return linkDigest("center-team-consent-v1", profile, id, device, digest)
}
func legacyMarker(prefix string, v centerMigrationView, device, code string) string {
	return prefix + v.ID + " " + device + " " + v.Digest + " " + code
}
func (old legacyChannel) post(ctx context.Context, local *api.Client, text string) error {
	if old.markers[old.me+"\x00"+text] != "" {
		return nil
	}
	policy, err := local.TeamPolicy(ctx)
	if err != nil || policy.Mode == "topics" {
		return errCenterTopics
	}
	_, err = local.CVTeamSubmit(ctx, old.Source, api.CVTeamSubmit{Text: text})
	return err
}

func (old legacyChannel) code(v centerMigrationView, device string) string {
	if !slices.ContainsFunc(v.Seats, func(s centerLegacySeat) bool { return s.Device == device && s.ID == old.me }) {
		return ""
	}
	prefix := "organizer\x00" + legacyMarker(legacyAnnouncement, v, device, "")
	for k := range old.markers {
		if code, ok := strings.CutPrefix(k, prefix); ok && len(code) == 64 {
			return code
		}
	}
	return ""
}

func oldTeamAction(ctx context.Context, local *api.Client, v centerMigrationView, q centerCommand) (*centerMigration, error) {
	host := v.Owner == q.Device
	old, err := verifyOldTeam(ctx, local, v, host)
	if err != nil {
		return nil, err
	}
	m := &centerMigration{Kind: "team"}
	if !host {
		code := old.code(v, q.Device)
		if code == "" {
			return nil, errCenterSource
		}
		marker := legacyMarker(legacyApproval, v, q.Device, code)
		if q.Op == "proveMigration" {
			return nil, old.post(ctx, local, marker)
		}
		if q.Op != "confirmMigration" || old.markers[old.me+"\x00"+marker] == "" {
			return nil, errCenterSource
		}
		m.Code = code
		return m, nil
	}
	if q.Op != "finishMigration" && q.Op != "announceMigration" {
		return nil, errCenterSource
	}
	for _, seat := range v.Seats {
		if seat.Device == q.Device {
			if seat.ID != old.me {
				return nil, errCenterSource
			}
			continue
		}
		code := legacyChallenge(q.Profile, v.ID, seat.Device, v.Digest)
		announcement := legacyMarker(legacyAnnouncement, v, seat.Device, code)
		if q.Op == "announceMigration" {
			if err := old.post(ctx, local, announcement); err != nil {
				return nil, err
			}
			continue
		}
		if !seat.Confirmed || old.markers[old.me+"\x00"+announcement] == "" || old.markers[seat.ID+"\x00"+legacyMarker(legacyApproval, v, seat.Device, code)] == "" {
			return nil, errCenterSource
		}
		m.Seats = append(m.Seats, centerLegacySeat{ID: seat.ID, Device: seat.Device, Confirmed: true})
	}
	if q.Op == "announceMigration" {
		return nil, nil
	}
	m.Digest = v.Digest
	m.Transcript = old.transcript
	return m, nil
}

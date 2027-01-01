package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

// Profile proves possession of a local binding. Neither Profile nor Presence
// is a directory address; both stay out of the UI and invitations.
type centerCommand struct {
	User             string                       `json:"user"`
	Op               string                       `json:"op"`
	Profile          string                       `json:"profile"`
	Device           string                       `json:"device,omitempty"`
	Presence         string                       `json:"presence,omitempty"`
	Name             string                       `json:"name,omitempty"`
	Discoverable     bool                         `json:"discoverable"`
	Team             string                       `json:"team,omitempty"`
	Target           string                       `json:"target,omitempty"`
	Invite           string                       `json:"invite,omitempty"`
	Text             string                       `json:"text,omitempty"`
	ClientMessageID  string                       `json:"clientMessageId,omitempty"`
	After            int64                        `json:"after,string,omitempty"`
	Seq              int64                        `json:"seq,string,omitempty"`
	Attachment       string                       `json:"attachment,omitempty"`
	DerivedFrom      int64                        `json:"derivedFrom,string,omitempty"`
	BotAuthor        *centerRef                   `json:"botAuthor,omitempty"`
	Replies          *centerReplyIntent           `json:"-"`
	Generation       string                       `json:"generation,omitempty"`
	TargetGeneration string                       `json:"targetGeneration,omitempty"`
	Migration        *centerMigration             `json:"migration,omitempty"`
	Refs             *centerRefBatch              `json:"refs,omitempty"`
	Revision         *int64                       `json:"revision,string,omitempty"`
	Guard            *func(context.Context) error `json:"-"`
}

type centerView struct {
	User, Project, AlmaID, Device, Presence, Gateway string
	Live                                             bool
	Resources                                        bool
	BotAuthors                                       bool
	ReadRanges                                       bool
	Now, Until                                       time.Time
	Devices                                          []centerDevice
	Teams                                            []centerTeam
	Invites                                          []centerInvite
	Migrations                                       []centerMigrationView
	Messages                                         []centerMessage
	More                                             bool
}

type centerDevice struct {
	User, Device, Name   string
	Discoverable, Online bool
	Until                time.Time
}

type centerTeam struct {
	ID, Name, Owner, Generation string
	Last                        int64 `json:"last,string"`
	Start                       int64 `json:"start,string"`
	Revision                    int64 `json:"revision,string"`
	Imported                    int64 `json:"imported,string"`
	Members                     []centerMember
	Projects                    []string
	DefaultProject              string
}

type centerMember struct {
	User, Device, Generation, UserName string
	Start                              int64 `json:"start,string"`
	Delivered                          int64 `json:"delivered,string"`
	Read                               int64 `json:"read,string"`
	ReadRanges                         []centerReadRange
}

type centerReadRange struct {
	After int64 `json:"after,string"`
	Seq   int64 `json:"seq,string"`
}

func (m centerMember) hasRead(seq int64) bool {
	return m.covers(seq-1, seq)
}

func (m centerMember) covers(after, seq int64) bool {
	if seq <= m.Read {
		return true
	}
	for _, span := range m.ReadRanges {
		if after < span.After {
			return false
		}
		if seq <= span.Seq {
			return true
		}
	}
	return false
}

type centerInvite struct {
	ID, Team, Name, From, Target string
	After                        int64 `json:"after,string"`
	Until                        time.Time
}

type centerMessage struct {
	Seq                                       int64 `json:"seq,string"`
	Device, Text, ClientMessageID, Attachment string
	DerivedFrom                               int64      `json:"derivedFrom,string,omitempty"`
	BotAuthor                                 *centerRef `json:"botAuthor,omitempty"`
	At                                        time.Time
	Retracted, CanRetract                     bool
	Source                                    string
	Refs                                      []centerRef
	UnavailableRefs                           int
}

func (v centerView) team(id string) (centerTeam, bool) {
	for _, t := range v.Teams {
		if t.ID == id {
			return t, true
		}
	}
	return centerTeam{}, false
}

var errCenterView = errors.New("invalid center snapshot")

func centerExchange(ctx context.Context, c *collab.Client, project string, q centerCommand) (centerView, error) {
	var v centerView
	err := c.PostProjectJSON(ctx, project, "center", q, func(body io.Reader) error {
		return json.NewDecoder(io.LimitReader(body, 8<<20)).Decode(&v)
	})
	if err != nil {
		return centerView{}, err
	}
	if v.User != q.User || v.Project != project || !validLinkID.MatchString(v.Device) ||
		(q.Device != "" && v.Device != q.Device) || (q.Op != "register" && v.Presence != q.Presence && !q.endsSession()) {
		return centerView{}, errCenterView
	}
	if !q.endsSession() && (!validLinkID.MatchString(v.Presence) || v.Presence == swarmZero || !v.Until.After(v.Now)) {
		return centerView{}, errCenterView
	}
	if q.Op == "sync" {
		t, ok := v.team(q.Team)
		if !ok || t.Generation != q.Generation || q.After < t.Start || len(v.Messages) > 50 {
			return centerView{}, errCenterView
		}
		cursor := q.After
		for _, m := range v.Messages {
			cursor++
			if b := m.BotAuthor; b != nil && (!v.BotAuthors || m.DerivedFrom <= t.Start || m.DerivedFrom >= m.Seq || m.Retracted || m.UnavailableRefs != 0 || b.Kind != "bot" || b.Project != project || !clusterID(b.Device) || !centerBotSlug(b.ID)) {
				return centerView{}, errCenterView
			}
			if m.Seq != cursor || m.Seq > t.Last || len(m.Refs)+m.UnavailableRefs > 16 || m.UnavailableRefs < 0 || (m.Retracted && (len(m.Refs)+m.UnavailableRefs > 0 || m.Text != "" || m.Attachment != "")) {
				return centerView{}, errCenterView
			}
		}
		if v.More != (cursor < t.Last) || (v.More && cursor == q.After) {
			return centerView{}, errCenterView
		}
	}
	return v, nil
}

func (q centerCommand) endsSession() bool {
	return q.Op == "offline" || q.Op == "revokeAll" || (q.Op == "revoke" && q.Device == q.Target)
}

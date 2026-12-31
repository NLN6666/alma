package app

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/yetone/alma/desktop-native/internal/i18n"
)

// A route is a short-lived capability to request a refresh, not to read a
// message or execute a command. All data is fetched over the panel session.
func centerWire(project string, d centerDevice) projectWire {
	return pairedWire([]byte(d.Route), "alma-center-v1", linkIdentity{Project: project}, "center", "", d.User, d.Device)
}

func (a *App) centerRelay(s *centerState, q centerCommand, v centerView) {
	base := strings.TrimSuffix(collabBase(v.Relay), "/")
	var self centerDevice
	for _, d := range v.Devices {
		if d.Device == v.Device {
			self = d
			break
		}
	}
	if base == "https://relay.alma.now" || v.Token == "" || !self.Online || self.Route == "" {
		base = ""
	}
	if s.relay != nil && (base != s.relay.base || self.Route != s.relay.digest) {
		s.relay.cancel()
		s.relay = nil
	}
	if base == "" {
		return
	}
	if s.relay == nil {
		ctx, cancel := context.WithCancel(s.ctx)
		peer := &projectPeer{in: centerWire(v.Project, self)}
		ps := &projectPeers{ctx: ctx, cancel: cancel, base: base, digest: self.Route, http: &http.Client{CheckRedirect: swarmNoRedirect}, links: map[string]*projectPeer{v.Device: peer}}
		s.relay = ps
		ps.token.Store(v.Token)
		digest := linkDigest("center", v.Project, v.Device)
		go peer.listen(ps, "", func(e projectEvent) {
			if e.Digest != digest {
				return
			}
			a.update(func() {
				if s.relay != ps || ps.ctx.Err() != nil || time.Since(s.lastWake) < time.Second {
					return
				}
				s.lastWake = time.Now()
				if s.busy {
					s.refresh = true
					return
				}
				a.centerDo(s, centerCommand{Op: "pulse"})
			})
		})
	} else {
		s.relay.token.Store(v.Token)
		if !s.relay.links[v.Device].online.Load() && s.status == "" {
			s.status = i18n.T("center.relay", "Connected via panel. Relay notifications unavailable.")
		}
	}
	var targets []centerMember
	switch q.Op {
	case "migrate", "confirmMigration", "declineMigration", "cancelMigration", "finishMigration":
		request, _ := s.view.migrationByID(q.Invite)
		if q.Op == "migrate" {
			request, _ = v.migrationByID(q.ClientMessageID)
		}
		for _, seat := range request.Seats {
			targets = append(targets, centerMember{Device: seat.Device})
		}
	case "invite", "remove", "revoke":
		targets = []centerMember{{Device: q.Target}}
	case "accept", "decline", "cancel":
		for _, inv := range s.view.Invites {
			if inv.ID == q.Invite {
				targets = []centerMember{{Device: inv.From}, {Device: inv.Target}}
				break
			}
		}
	case "send", "retract", "leave":
		t, _ := s.view.team(q.Team)
		targets = t.Members
	default:
		return
	}
	for _, m := range targets {
		if m.Device == v.Device {
			continue
		}
		for _, d := range v.Devices {
			if d.Device == m.Device && d.Online && d.Route != "" {
				go centerWake(s.relay, v.Project, d)
				break
			}
		}
	}
}

func centerWake(ps *projectPeers, project string, d centerDevice) {
	w := centerWire(project, d)
	ctx, cancel := context.WithTimeout(ps.ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ps.base+"/c/"+w.code+projectInbox, nil)
	if err != nil {
		return
	}
	req.Header.Set(projectHeader, w.encode(projectEvent{ID: qwPaUUID(), Revision: 1, Status: "pending", Time: time.Now().Unix(), Digest: linkDigest("center", project, d.Device)}))
	if res, err := ps.http.Do(req); err == nil {
		res.Body.Close()
	}
}

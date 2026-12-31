package app

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

func TestCollabCenterSendDuringBackgroundPulse(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		rejoined, identityChanged bool
	}{
		{name: "sends after pulse"},
		{name: "rejects a replacement seat", rejoined: true},
		{name: "unlocks reconnect after identity denial", identityChanged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const text = "Send while the lease refreshes"
			device, profile, presence := qwPaUUID(), qwPaUUID(), qwPaUUID()
			team := centerTeam{ID: qwPaUUID(), Generation: qwPaUUID(), Members: []centerMember{{Device: device}}}
			now := time.Now()
			v := centerView{User: centerReadTestUser, Project: centerReadTestProject, AlmaID: qwPaUUID(),
				Device: device, Presence: presence, Resources: true, Now: now, Until: now.Add(time.Minute),
				Teams: []centerTeam{team}}
			requests, releasePulse := make(chan centerCommand, 8), make(chan struct{})
			var sent atomic.Pointer[centerMessage]
			reader := centerPanelTestReader(t, func(w http.ResponseWriter, r *http.Request) {
				var q centerCommand
				if r.URL.Path != "/api/projects/"+v.Project+"/center" || json.NewDecoder(r.Body).Decode(&q) != nil ||
					q.User != v.User || q.Device != device || q.Presence != presence || q.Profile != profile {
					t.Error("request used the wrong bound seat")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				requests <- q
				view, current := v, team
				current.Members = []centerMember{{Device: device}}
				switch q.Op {
				case "pulse":
					select {
					case <-releasePulse:
					case <-r.Context().Done():
						return
					}
					if tc.rejoined {
						current.Generation = qwPaUUID()
					}
					if tc.identityChanged {
						view.AlmaID = qwPaUUID()
					}
				case "send":
					if tc.rejoined || tc.identityChanged || q.Team != team.ID || q.Generation != team.Generation || q.Text != text || q.ClientMessageID == "" {
						t.Error("deferred send lost its identity or authority")
					}
					sent.Store(&centerMessage{Seq: 1, Device: device, ClientMessageID: q.ClientMessageID, Text: q.Text})
					current.Last = 1
				case "sync":
					message := sent.Load()
					if message == nil {
						t.Error("history requested before the queued send")
						w.WriteHeader(http.StatusConflict)
						return
					}
					current.Last = message.Seq
					view.Messages = []centerMessage{*message}
				case "delivered":
					current.Last, current.Members[0].Delivered = 1, q.Seq
				default:
					t.Errorf("unexpected request: %s", q.Op)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				view.Teams = []centerTeam{current}
				_ = json.NewEncoder(w).Encode(view)
			})

			posts := make(chan func(), 8)
			a := &App{ctx: t.Context(), post: func(f func()) { posts <- f }}
			st := &collab.SessionState{Client: reader.client, Session: collab.SessionView{UserID: v.User}}
			a.collab.native.session = st
			s := a.newCenter(v.Project)
			t.Cleanup(a.collab.stopCenters)
			s.bound, s.connected, s.view, s.selected = true, true, v, team.ID
			s.binding = centerBinding{Scope: centerKey(st, s.project), Profile: profile, Device: device, AlmaID: v.AlmaID}
			d := s.draft(team)
			d.text = text

			a.centerDo(s, centerCommand{Op: "pulse"})
			if q := centerPickerAwait(t, requests); q.Op != "pulse" || s.foregroundBusy() {
				t.Fatal("passive lease refresh made the composer unavailable")
			}
			a.centerDo(s, centerCommand{Op: "send", Team: team.ID, Text: d.text})
			if !s.foregroundBusy() || len(s.messages) != 0 || d.text != text {
				t.Fatal("deferred send was either dropped or shown as confirmed before reaching the server")
			}
			close(releasePulse)
			centerPickerAwait(t, posts)()

			if tc.rejoined || tc.identityChanged {
				select {
				case q := <-requests:
					t.Fatalf("unexpected write after membership changed: %s", q.Op)
				default:
				}
				if s.foregroundBusy() || s.selected != "" || s.status == "" || len(s.messages) != 0 || tc.identityChanged && s.connected {
					t.Fatal("denied seat did not clear the queued send and unlock the controls")
				}
				return
			}
			for _, op := range []string{"send", "sync", "delivered"} {
				if q := centerPickerAwait(t, requests); q.Op != op {
					t.Fatalf("expected %s after pulse, got %s", op, q.Op)
				}
				if s.foregroundBusy() != (op == "send") {
					t.Fatalf("wrong composer state during %s", op)
				}
				centerPickerAwait(t, posts)()
			}
			if d.text != "" || len(s.messages) != 1 || s.messages[0].Text != text {
				t.Fatal("confirmed send was not shown exactly once or left the original draft")
			}
		})
	}
}

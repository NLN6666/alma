//go:build !js

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabCenterMentionReply(t *testing.T) {
	for _, modern := range []bool{true, false} {
		name := "server-author"
		if !modern {
			name = "legacy-derived"
		}
		t.Run(name, func(t *testing.T) {
			a, _, _, posts := centerPickerFixture(t)
			f := newCenterBotTest(t, true)
			r := f.job.reader
			view := r.view
			view.BotAuthors = modern
			view.AlmaID = qwPaUUID()
			view.Teams[0].Last = 0
			var messages []centerMessage
			var mu sync.Mutex
			handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				var q centerCommand
				if json.NewDecoder(req.Body).Decode(&q) != nil || q.Device != view.Device || q.Team != r.team.ID && q.Op != "pulse" {
					t.Error("invalid seat")
					http.Error(w, "invalid", 400)
					return
				}
				v := view
				v.Teams = []centerTeam{r.team}
				v.Teams[0].Members = append([]centerMember(nil), r.team.Members...)
				switch q.Op {
				case "send":
					if q.Refs == nil || q.ClientMessageID == "" || len(messages) > 1 {
						t.Error("unexpected send")
						http.Error(w, "invalid", 400)
						return
					}
					if len(messages) == 1 && (q.DerivedFrom != 1 || modern != (q.BotAuthor != nil) || modern && (!centerSameRef(*q.BotAuthor, f.job.bot) || q.Text != "The two gauges disagree by 1 kPa.")) {
						t.Error("Bot attribution lost on wire")
					}
					messages = append(messages, centerMessage{Seq: int64(len(messages) + 1), Device: q.Device, Text: q.Text, At: view.Now, ClientMessageID: q.ClientMessageID, Refs: *q.Refs, BotAuthor: q.BotAuthor, DerivedFrom: q.DerivedFrom, CanRetract: true})
				case "sync":
					v.Messages = messages[q.After:]
				case "pulse":
				default:
					t.Errorf("unexpected operation: %s", q.Op)
				}
				v.Teams[0].Last = int64(len(messages))
				v.Teams[0].Members[0].Delivered = int64(len(messages))
				_ = json.NewEncoder(w).Encode(v)
			})
			f.centerHandler.Store(&handler)
			a.ctx = t.Context()
			a.client = r.local
			st := &collab.SessionState{Base: r.panel, Client: r.client, Session: collab.SessionView{UserID: r.user}}
			a.collab.native.session = st
			a.collab.clusters = map[string]*projectCluster{r.home: {ctx: t.Context(), policy: f.job.policy, view: r.cluster}}
			s := a.newCenter(r.home)
			t.Cleanup(a.collab.stopCenters)
			s.bound, s.connected, s.view, s.selected = true, true, view, r.team.ID
			s.binding = centerBinding{Scope: centerKey(st, s.project), Device: view.Device, Profile: r.proof.Profile, AlmaID: view.AlmaID}
			a.cv.page = s.chatRoute(r.team)
			d := s.draft(r.team)
			d.text = "Hello"
			d.refs = []centerRef{f.job.bot}
			p := theme.Dark()
			tt := ui.NewTester(func(c *ui.Context) {
				ui.Column(c).Fill().Background(p.Background).Children(func() { a.centerChatPage(c, p) })
			}, 880, 630)
			tt.SetRendering(true)
			if modern {
				// A failed call left its panel open. Switching the host model
				// cancels that policy even when no callback is still running.
				old := f.job
				stale := *old.policy
				ctx, cancel := context.WithCancel(t.Context())
				stale.ctx, stale.policy.Model = ctx, "previous-model"
				old.policy = &stale
				s.resources.bots = centerBots{job: &old, err: "previous call failed"}
				cancel()
			}
			centerPickerClick(t, tt, "Send to team")
			if len(f.requests) > 0 {
				t.Fatal("inference before receipt")
			}
			for n := 0; n < 8 && len(s.messages) < 2; n++ {
				centerPickerAwait(t, posts)()
				tt.Frame()
				if s.status != "" || s.resources.bots.err != "" {
					t.Fatal(s.status, s.resources.bots.err)
				}
			}
			if len(s.messages) != 2 || len(f.requests) != 1 {
				t.Fatal("expected one reply", len(s.messages), len(f.requests))
			}
			payload := <-f.requests
			if payload.BotSlug != f.job.bot.ID || payload.Message != "Hello" || len(payload.Evidence) != 1 {
				t.Fatal("wrong participant or context")
			}
			team, _ := s.view.team(s.selected)
			v := centerControls{s: s}
			sender := v.chatSender(a, team, s.messages[1])
			if sender.self || sender.slug != f.job.bot.ID || !v.chatSender(a, team, s.messages[0]).self {
				t.Fatal("Bot reply rendered as human", sender)
			}
			if !tt.HasText("The two gauges disagree by 1 kPa.") || tt.HasText("Confirm and post to team") {
				t.Fatal(tt.Texts())
			}
			tt.Advance(time.Second)
			tt.Frame()
			tt.Frame()
			overviewShot(t, tt, "team-reply-"+name)
			before := bytes.Clone(tt.Image().Pix)
			for range 3 {
				a.centerDo(s, centerCommand{Op: "pulse"})
				tt.Frame()
				if !bytes.Equal(before, tt.Image().Pix) {
					t.Fatal("passive pulse changed a rendered chat frame")
				}
				centerPickerAwait(t, posts)()
				tt.Frame()
				if !bytes.Equal(before, tt.Image().Pix) {
					t.Fatal("unchanged heartbeat altered chat layout")
				}
			}
			if len(f.requests) != 0 || s.resources.bots.job != nil || len(s.resources.replies) != 0 {
				t.Fatal("pulse replayed an @mention")
			}
			spoof := s.messages[1]
			spoof.DerivedFrom = 0
			spoof.Text = "@fixture-reviewer · fake"
			if s.messageBot(team, spoof) != nil {
				t.Fatal("human prefix impersonated a Bot")
			}
		})
	}
}

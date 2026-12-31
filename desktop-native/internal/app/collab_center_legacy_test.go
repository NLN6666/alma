//go:build !js

package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

// Keep the old Team origin independent of the panel. Both the local-only
// regression and the optional real PostgreSQL gate drive these same clients.
type legacyFixture struct {
	mu           sync.Mutex
	host, member *api.Client
	messages     []map[string]any
	privateReads int
}

func legacyFixtureFor(t *testing.T) *legacyFixture {
	t.Helper()
	f := &legacyFixture{}
	post := func(who, text string) {
		f.messages = append(f.messages, map[string]any{"threadId": "old-channel", "id": qwPaUUID(), "role": "user", "parts": []map[string]any{{"type": "text", "text": text}}, "metadata": map[string]any{"teamAuthor": map[string]string{"memberId": who}}, "timestamp": "2026-01-02T04:05:06.000Z"})
	}
	post("member-1", "Original message · 原频道")
	client := func(mode, id string) *api.Client {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			out := json.NewEncoder(w)
			switch r.URL.Path {
			case "/api/team/status":
				out.Encode(map[string]any{"mode": mode, "me": map[string]string{"id": id}})
			case "/api/team/members":
				out.Encode(map[string]any{"organizer": map[string]string{"id": "organizer", "name": "Same"}, "members": []map[string]string{{"id": "member-1", "name": "Same", "status": "active"}}})
			case "/api/team/channels":
				out.Encode(map[string]any{"channels": []map[string]string{{"kind": "thread", "threadId": "private", "name": "Personal"}, {"kind": "channel", "threadId": "old-channel", "name": "Project"}}})
			case "/api/team/channels/old-channel/messages":
				out.Encode(map[string]any{"messages": f.messages})
			case "/api/team/policy":
				out.Encode(map[string]any{"policy": map[string]string{"mode": "on_mention"}})
			case "/api/team/channels/old-channel/submit":
				var q api.CVTeamSubmit
				if json.NewDecoder(r.Body).Decode(&q) != nil || q.AskTeamAlma || strings.Contains(q.Text, "Original message") {
					t.Error("invalid public marker")
					w.WriteHeader(400)
					return
				}
				post(id, q.Text)
				out.Encode(map[string]any{"asked": false})
			default:
				f.privateReads++
				w.WriteHeader(403)
			}
		}))
		t.Cleanup(srv.Close)
		return api.NewClient(srv.URL)
	}
	f.host = client("host", "organizer")
	f.member = client("member", "member-1")
	return f
}

func (f *legacyFixture) begin(t *testing.T, owner centerView, profile, target string) centerCommand {
	t.Helper()
	src := centerSources(t.Context(), f.host, nil, clusterView{})
	if len(src) != 1 || src[0].Source != "old-channel" || src[0].Count != 1 || f.privateReads != 0 {
		t.Fatal("shared private thread or wrong source set")
	}
	s := centerState{view: owner, binding: centerBinding{Profile: profile}, migration: centerMigrationDraft{Sources: src, Mapping: map[string]string{"member-1": target}}}
	q, ok := s.migrationRequest(centerCommand{Op: "migrate", Migration: &centerMigration{Kind: "team", Source: src[0].Source}})
	if !ok || q.Migration.Transcript != "" || q.Migration.Seats[1].Proof == "" {
		t.Fatal("history sent before both confirmations")
	}
	return q
}

func TestCollabCenterLegacyTeamConsent(t *testing.T) {
	f := legacyFixtureFor(t)
	ctx := t.Context()
	owner := centerView{Device: qwPaUUID(), User: qwPaUUID()}
	target := qwPaUUID()
	q := f.begin(t, owner, qwPaUUID(), target)
	m := q.Migration
	v := centerMigrationView{ID: q.ClientMessageID, Kind: "team", Title: m.Title, Source: m.Source, Owner: q.Device, Seats: m.Seats, Digest: m.Digest, Until: time.Now().Add(time.Hour), Status: "pending"}
	q.Op = "announceMigration"
	if _, err := oldTeamAction(ctx, f.host, v, q); err != nil {
		t.Fatal(err)
	}
	member := centerCommand{Op: "confirmMigration", Device: target}
	if _, err := oldTeamAction(ctx, f.member, v, member); err == nil {
		t.Fatal("new device bypassed old member consent")
	}
	member.Op = "proveMigration"
	if _, err := oldTeamAction(ctx, f.member, v, member); err != nil {
		t.Fatal(err)
	}
	member.Op = "confirmMigration"
	confirmation, err := oldTeamAction(ctx, f.member, v, member)
	if err != nil || linkDigest(confirmation.Code) != m.Seats[1].Proof {
		t.Fatal("challenge did not bind the selected member")
	}
	q.Op = "finishMigration"
	if _, err := oldTeamAction(ctx, f.host, v, q); err == nil {
		t.Fatal("old marker alone released the transcript")
	}
	v.Seats[1].Confirmed = true
	finish, err := oldTeamAction(ctx, f.host, v, q)
	if err != nil || !strings.Contains(finish.Transcript, "Original message") || strings.Contains(finish.Transcript, "Alma Center") || linkDigest(finish.Transcript) != m.Digest {
		t.Fatal("wrong transcript or control message leaked")
	}
	f.mu.Lock()
	f.messages[2]["metadata"] = map[string]any{"teamAuthor": map[string]string{"memberId": "organizer"}}
	f.mu.Unlock()
	if _, err := oldTeamAction(ctx, f.host, v, q); err == nil {
		t.Fatal("same-name owner impersonated member")
	}
	f.mu.Lock()
	f.messages[0]["id"] = "replaced"
	f.mu.Unlock()
	if _, err := oldTeamAction(ctx, f.host, v, q); err == nil {
		t.Fatal("changed history reused consent")
	}
}

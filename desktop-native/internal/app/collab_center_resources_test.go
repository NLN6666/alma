//go:build !js

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCollabCenterResourceBindingsAndCard(t *testing.T) {
	a, s, team, events := centerPickerFixture(t)
	team.Owner = s.view.Device
	team.Members = []centerMember{{User: s.view.User, Device: s.view.Device}}
	s.view.Teams[0] = team
	s.messages = []centerMessage{{Seq: 1, Device: s.view.Device, Text: "Please check", Refs: []centerRef{{Kind: "everyone", Project: s.project}}}}
	team.Last = 1
	var sent []centerCommand
	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Background(p.Background).Children(func() { a.centerConversation(c, p, s, team, func(q centerCommand) { sent = append(sent, q) }) })
	}, 1040, 810)
	click := func(label string) { t.Helper(); centerPickerClick(t, tt, label) }
	click("Manage team")
	click("Projects and repositories")
	click("Make default")
	if len(sent) != 1 || sent[0].Op != "defaultProject" || sent[0].Target != s.project {
		t.Fatal(sent)
	}
	click("Unlink")
	if len(sent) != 1 {
		t.Fatal("unlinked without confirmation")
	}
	click("Confirm")
	if len(sent) != 2 || sent[1].Op != "unbindProject" || sent[1].Target != team.DefaultProject {
		t.Fatal(sent)
	}
	click("Close team settings")
	click("@everyone")
	centerPickerAwait(t, events)()
	tt.Frame()
	tt.Frame()
	tt.SetRendering(true)
	tt.Frame()
	overviewShot(t, tt, "center-inspector")
	click("Add to message")
	d := s.draft(team)
	if len(d.refs) != 1 || d.refs[0].Kind != "everyone" {
		t.Fatal("could not quote resource")
	}
	click(centerRefName(d.refs[0]) + " ×")
	if len(d.refs) != 0 {
		t.Fatal("removal did not update draft")
	}
}
func TestCollabCenterResourceImmutableDraft(t *testing.T) {
	a, s, team, _ := centerPickerFixture(t)
	d := s.draft(team)
	x := centerRef{Project: s.project, Kind: "message", ID: "3", Title: "private preview"}
	if !a.addCenterRefs(s, team, x) || a.addCenterRefs(s, team, x) {
		t.Fatal("duplicate or dropped reference")
	}
	q := centerCommand{Team: team.ID, Generation: team.Generation, Op: "send", Refs: d.batch()}
	d.refs[0].ID = "4"
	s.centerConfirmed(q)
	raw, _ := json.Marshal(q)
	if strings.Contains(string(raw), "private") || (*q.Refs)[0].ID != "3" || len(d.refs) != 1 {
		t.Fatal("edited draft leaked or lost during retry")
	}
	team.Generation = "new"
	if a.addCenterRefs(s, team, x) {
		t.Fatal("stale callback crossed seats")
	}
}
func TestCollabCenterResourceComment(t *testing.T) {
	var writes atomic.Int32
	var revoked atomic.Bool
	r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/api/projects/" + centerReadTestProject + "/tasks/" + centerReadTestNode:
			fmt.Fprintf(w, `{"projectId":%q,"task":{"id":%q,"title":"Test","version":"7"},"capabilities":{"canComment":%t}}`, centerReadTestProject, centerReadTestNode, !revoked.Load())
		case "/api/snapshot":
			fmt.Fprintf(w, `{"projectId":%q,"name":"Test","nodes":[{"id":%q,"version":"7"}]}`, centerReadTestProject, centerReadTestNode)
		case "/api/cmd":
			writes.Add(1)
			var q struct {
				Type    string
				Payload map[string]string
			}
			if json.NewDecoder(req.Body).Decode(&q) != nil || q.Type != "task.comment.add" || q.Payload["expectedVersion"] != "7" || q.Payload["body"] != "Approved" || q.Payload["nodeId"] != centerReadTestNode {
				t.Error("lost target, comment or version")
			}
			fmt.Fprint(w, `{"ok":true}`)
		default:
			t.Error(req.URL.Path)
			w.WriteHeader(404)
		}
	})
	x := centerRef{Kind: "node", Project: r.home, ID: centerReadTestNode, Version: "7"}
	if r.publishComment(t.Context(), x, "Approved", func(context.Context) error { return errCenterResource }) == nil {
		t.Fatal("ignored lost context")
	}
	if err := r.publishComment(t.Context(), x, "Approved", nil); err != nil {
		t.Fatal(err)
	}
	revoked.Store(true)
	if r.publishComment(t.Context(), x, "Approved", nil) == nil || writes.Load() != 1 {
		t.Fatal("permission loss was ignored")
	}
}
func TestCollabCenterResourceDownload(t *testing.T) {
	d := t.TempDir()
	x := centerResource{Title: "leaf.txt", Body: "selected file"}
	path, e := saveCenterFile(t.Context(), d, x)
	if e != nil {
		t.Fatal(e)
	}
	x.Body = "replacement"
	if _, e := saveCenterFile(t.Context(), d, x); e == nil {
		t.Fatal("replaced download")
	}
	data, e := os.ReadFile(path)
	if e != nil || string(data) != "selected file" {
		t.Fatal("wrong selection")
	}
	x.Title = "../outside"
	if _, e := saveCenterFile(t.Context(), d, x); e == nil {
		t.Fatal("unsafe download")
	}
}

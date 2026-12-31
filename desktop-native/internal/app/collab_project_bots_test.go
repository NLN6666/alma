//go:build !js

package app

import (
	"context"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabProjectBotRoom(t *testing.T) {
	i, p, x := swarmFixture(t)
	p.RoomID = "room"
	p.BotRoles = map[string]string{"b1": "Review design", "b2": "Check evidence"}
	p.GoalTasks = map[string]string{i.Task: "task"}
	p.AllowAway = true
	x.Text = "@lead @check review the selected excerpt"
	var paused, blocked, revoke atomic.Bool
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/bots":
			fmt.Fprint(w, `{"bots":[{"id":"b1","slug":"lead","enabled":true,"soul":"PRIVATE"},{"id":"b2","slug":"check","enabled":true},{"id":"b3","slug":"extra","enabled":true}]}`)
		case "/api/rooms/room":
			dep := "done"
			if blocked.Load() {
				dep = "todo"
			}
			fmt.Fprintf(w, `{"threadId":"room","paused":%t,"members":[{"botId":"b1","enabled":true,"role":"lead"},{"botId":"b2","enabled":true,"role":"reviewer"},{"botId":"b3","enabled":true,"role":"member"}],"goal":{"id":"g","roomThreadId":"room","status":"executing","tasks":[{"id":"task","projectBinding":%q,"goalId":"g","title":"PRIVATE board","ownerBotId":"b1","status":"todo","dependsOn":["prev"]},{"id":"prev","goalId":"g","status":%q}]}}`, paused.Load(), roomBinding(p, i.Task), dep)
		case "/infer":
			body, _ := io.ReadAll(r.Body)
			raw := string(body)
			if strings.Contains(raw, "PRIVATE") || !strings.Contains(raw, `"max_tokens":64`) || !strings.Contains(raw, x.Text) || strings.Contains(raw, "tools") {
				t.Error("scope or budget leak")
			}
			calls.Add(1)
			if revoke.Load() {
				paused.Store(true)
			}
			if strings.Contains(raw, "Review design") {
				fmt.Fprint(w, `{"choices":[{"message":{"content":"design advice"}}]}`)
			} else if strings.Contains(raw, "Check evidence") {
				fmt.Fprint(w, `{"choices":[{"message":{"content":"evidence advice"}}]}`)
			} else {
				t.Error("missing role")
			}
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	p.Endpoint = srv.URL + "/infer"
	d := swarmSave(t, p)
	client := api.NewClient(srv.URL)
	ctx := t.Context()
	board, err := loadProjectBoard(ctx, client, p, i)
	if err != nil || len(board.Bots) != 2 || len(board.Tasks) != 1 {
		t.Fatalf("board %#v %v", board, err)
	}
	exec, err := resolveProjectExecutor(ctx, client, p.Panel, i)
	if err != nil || exec.Bot.ID != "b1" {
		t.Fatalf("owner %v %v", exec, err)
	}
	g := avatarGrant{Panel: p.Panel, Executor: &exec}
	blocked.Store(true)
	if g.checkProjectBot(ctx, client, i) == nil {
		t.Fatal("dependency revoked")
	}
	blocked.Store(false)
	if g.checkProjectBot(ctx, client, i) != nil {
		t.Fatal("ready owner denied")
	}
	a, _ := liveApp()
	a.client = client
	a.collab.panel = p.Panel
	lease := qwPaUUID()
	r := &swarmRoom{policy: p, board: board, selected: map[string]bool{}, digest: d, bindingDigest: d, view: swarmSnapshot{User: i.User, Now: time.Now(), Lease: lease, Items: []swarmItem{x}}}
	f := &linkFlow{target: i, swarm: r}
	tt := ui.NewTester(func(c *ui.Context) { a.swarmView(c, theme.Light(), f) }, 1100, 1250)
	click := func(s string) {
		t.Helper()
		tt.Frame()
		tt.Frame()
		if err := tt.Click(s); err != nil {
			t.Fatal(err, tt.Texts())
		}
		tt.Frame()
		tt.Frame()
	}
	click("检查请求和费用")
	if _, ok := tt.Find("仅允许本次并发布建议"); ok {
		t.Fatal("approved without speakers")
	}
	click("允许 @lead")
	click("允许 @check")
	if _, ok := tt.Find("仅允许本次并发布建议"); !ok {
		t.Fatal(tt.Texts())
	}
	if dir := os.Getenv("ALMA_BOT_SHOTS"); dir != "" {
		tt.Advance(time.Second)
		tt.Frame()
		file, err := os.Create(filepath.Join(dir, "project-vote.png"))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err := png.Encode(file, tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
	ap := *r.approval
	click("返回讨论")
	if r.approval != nil || calls.Load() != 0 {
		t.Fatal("cancel submitted a turn")
	}
	if !strings.Contains(strings.Join(tt.Texts(), " "), "PRIVATE board") {
		t.Fatal(tt.Texts())
	}
	asked := x
	asked.Text = "@check only"
	if s := ap.bots.speakers(asked); len(s) != 1 || s[0].ID != "b2" {
		t.Fatal(s)
	}
	asked.Text = "@all group"
	if len(ap.bots.speakers(asked)) != 2 {
		t.Fatal("group selection lost")
	}
	published := ""
	call := func(_ context.Context, q swarmRequest) (swarmSnapshot, error) {
		row := ap.item
		row.Status = "running"
		row.Revision++
		if q.Op == "publish" {
			published = q.Text
			row.Status = "done"
		}
		return swarmSnapshot{Now: time.Now(), Lease: lease, Items: []swarmItem{row}}, nil
	}
	run := func() error { _, err := ap.run(ctx, p.Panel, i, call, func() bool { return false }); return err }
	if err := run(); err != nil || calls.Load() != 2 || !strings.Contains(published, "@lead · lead\ndesign advice") || !strings.Contains(published, "@check · reviewer\nevidence advice") {
		t.Fatal(err, calls.Load(), published)
	}
	if run() == nil || calls.Load() != 2 {
		t.Fatal("replayed invitation")
	}
	p.Daily, p.ProjectDaily, p.MemberDaily = 256, 256, 256
	ap.digest = swarmSave(t, p)
	ap.item.ID = qwPaUUID()
	ap.item.Root = ap.item.ID
	published = ""
	revoke.Store(true)
	if run() == nil || calls.Load() != 3 || published != "" {
		t.Fatal("pause did not abort remaining speakers", calls.Load(), published)
	}
	paused.Store(false)
	p.RoomID = ""
	p.GoalTasks = nil
	p.BotID = "b1"
	swarmSave(t, p)
	if g.checkProjectBot(ctx, client, i) == nil {
		t.Fatal("old grant survived rebind")
	}
	if bot, err := resolveProjectExecutor(ctx, client, p.Panel, i); err != nil || bot.Bot.Slug != "lead" {
		t.Fatal("single Bot", err)
	}
}

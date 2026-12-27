//go:build !js

package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabAvatarTaskDisclosure(t *testing.T) {
	i := linkIdentity{Project: "p", Task: "t"}
	g := defaultAvatarGrant("panel", i, "device")
	policy := &deliveryPolicyEnvelope{TaskVersion: "3", Policy: &deliveryPolicyPayload{AcceptanceCriteria: []string{"compile"}}}
	call := func(_ context.Context, name string, args, out any) error {
		if name != "get_task" {
			t.Fatal(name)
		}
		return json.Unmarshal([]byte(`{"projectId":"p","taskId":"t","version":3,"title":"fix","description":{"untrusted_text":"do this"},"checklist":[{"text":"check"}],"comments":["personal"],"descriptionFiles":[{"name":"secret"}]}`), out)
	}
	data, err := avatarTaskContext(t.Context(), call, i, g, policy)
	raw, _ := json.Marshal(data)
	if err != nil || data["description"] != "do this" || !strings.Contains(string(raw), "compile") || !strings.Contains(string(raw), "check") || strings.Contains(string(raw), "personal") || strings.Contains(string(raw), "secret") {
		t.Fatalf("%s: %v", raw, err)
	}
	g.ReadableRefs = map[string]bool{"title": true}
	data, err = avatarTaskContext(t.Context(), call, i, g, policy)
	if err != nil || len(data) != 1 || data["title"] != "fix" {
		t.Fatalf("unexpected disclosure %v", data)
	}
	policy.TaskVersion = "4"
	if _, err := avatarTaskContext(t.Context(), call, i, g, policy); err == nil {
		t.Fatal("accepted stale task")
	}
}

func TestCollabAvatarBusyStop(t *testing.T) {
	old := cvLocalPath
	local := filepath.Join(t.TempDir(), "local.json")
	cvLocalPath = func() string { return local }
	defer func() { cvLocalPath = old }()
	for _, status := range []string{"Paused", "Revoked"} {
		a, _ := liveApp()
		id := linkIdentity{User: "u", Project: status, Task: "t"}
		g := defaultAvatarGrant("https://panel.invalid/", id, "d")
		g.Status = "Active"
		g.GrantVersion = 1
		d := &avatarDesk{loaded: true, stepping: true, grant: g}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := &linkFlow{key: "key", target: id, busy: true, cancel: cancel, avatar: d}
		path := avatarGrantPath(avatarStoreDir(), f.key, id.Project)
		if err := saveAvatarGrant(path, g); err != nil {
			t.Fatal(err)
		}
		if err := reserveAvatarCall(ctx, path, &g, time.Now()); err != nil {
			t.Fatal(err)
		}
		tt := ui.NewTester(func(c *ui.Context) { a.avatarView(c, theme.Light(), f) }, 1050, 1200)
		tt.Frame()
		tt.Frame()
		label := "暂停分身"
		if status == "Revoked" {
			label = "立即撤销本机授权"
		}
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if ctx.Err() == nil {
			t.Fatal("in-flight step not cancelled")
		}
		if err := finishAvatarCall(path, &g, 42); err != nil {
			t.Fatal(err)
		}
		live, ok, err := loadAvatarGrant(path)
		if err != nil || !ok || live.Status != status || live.UsedTotalTokens != 42 || live.UsedModelRequests != 1 {
			t.Fatalf("late usage overwrote stop: %+v %v", live, err)
		}
		if _, err := currentAvatarGrant(t.Context(), path, g, time.Now()); err == nil {
			t.Fatal("late write allowed")
		}
	}
}

func TestCollabAvatarWakeWithoutDrawer(t *testing.T) {
	old := cvLocalPath
	local := filepath.Join(t.TempDir(), "local.json")
	cvLocalPath = func() string { return local }
	defer func() { cvLocalPath = old }()
	a, _ := liveApp()
	a.ctx = t.Context()
	a.client = api.NewClient("http://127.0.0.1:23001")
	updates := make(chan func(), 8)
	a.post = func(fn func()) { updates <- fn }
	s := &a.collab
	s.host = a
	s.native.connected = true
	s.native.session = &collab.SessionState{Session: collab.SessionView{UserID: "u"}}
	s.shown = true
	s.native.ws.syncProjID = "p"
	s.native.ws.syncState.Phase = collab.SyncLive
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Params struct{ Name string } }
		json.NewDecoder(r.Body).Decode(&req)
		v := map[string]any{}
		switch req.Params.Name {
		case "whoami":
			v = map[string]any{"userId": "u", "token": map[string]any{"scopes": []string{"panel:write", "panel:read"}, "projectIds": []string{"p"}}}
		case "get_delivery_policy":
			v = map[string]any{"schemaVersion": 1, "projectId": "p", "taskId": "t", "taskVersion": "1", "assignmentVersion": "0", "deliverable": "PullRequest", "executionEnabled": true, "policy": map[string]any{"mode": "Agent", "policyVersion": "1", "assignmentVersion": "0", "executorMemberId": "u", "deliverable": "PullRequest", "timing": "ChecksPassed", "allowedActions": []string{"read_context"}, "checkMode": "Required"}}
		case "get_task_execution":
			v = map[string]any{"taskState": "Locked"}
		default:
			t.Errorf("unexpected operation %s", req.Params.Name)
		}
		b, _ := json.Marshal(v)
		json.NewEncoder(w).Encode(map[string]any{"id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(b)}}}})
	}))
	defer srv.Close()
	s.panel = srv.URL + "/"
	dir := avatarStoreDir()
	device, err := loadOrCreateDeviceID(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := linkIdentity{User: "u", Project: "p", Task: "t"}
	g := defaultAvatarGrant(s.panel, id, device)
	g.Automatic = true
	g.Status = "Active"
	t.Setenv("ALMA_AVATAR_MCP_FILE", writeTestMCPFile(t, t.TempDir(), s.panel, "u", "p", "cpat_fixture"))
	if err := saveAvatarGrant(a.avatarSessionPath(), g); err != nil {
		t.Fatal(err)
	}
	a.wakeAvatar()
	defer s.stopAvatar()
	for range 2 {
		select {
		case fn := <-updates:
			fn()
		case <-time.After(3 * time.Second):
			t.Fatal("scheduler failed to reconcile")
		}
	}
	r := avatarRunner{StoreDir: dir}
	rec, ok, err := loadAvatarRun(r.runPath(s.panel, id))
	if err != nil || !ok || rec.BlockedReason != "task_locked" {
		t.Fatalf("not waiting on dependency: %+v %v", rec, err)
	}
	s.native.session.Session.UserID = "other"
	a.wakeAvatar()
	if s.delivery != nil && s.delivery.path == avatarGrantPath(dir, linkStoreKey(a.client.Base, s.panel, "u"), "p") {
		t.Fatal("old identity still scheduled")
	}
}

package app

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

func TestCollabProjectSecurity(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		owner, delegate, legacy bool
	}{
		{"owner", true, false, false}, {"member", false, false, false}, {"delegate", false, true, false}, {"legacyOwner", true, false, true}, {"legacyMember", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newP905MockServer(t, tc.owner)
			var writes atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/snapshot":
					snap := m.snapshot("cccccccc-0000-4000-8000-000000000005")
					if !tc.legacy {
						cap := tc.owner || tc.delegate
						snap.Capabilities.CanManageAiSecurity = &cap
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(snap)
				case "/api/projects/" + m.projID + "/learning":
					var q learningRequest
					if json.NewDecoder(r.Body).Decode(&q) != nil || q.User != m.userID || tc.legacy && (q.Task != m.nodeID || q.Version != "1") || !tc.legacy && (q.Task != swarmZero || q.Version != "0") {
						http.Error(w, "scope", 400)
						return
					}
					policy := learningPolicy{Revision: 3, Level: "secret", LocalOnly: true}
					if q.Op == "policy" {
						writes.Add(1)
						if q.Policy != 3 || q.Level != "internal" || !q.LocalOnly {
							http.Error(w, "stale", 409)
							return
						}
						policy.Level = "internal"
						policy.Revision++
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode([]learningSnapshot{{User: m.userID, Project: m.projID, Task: q.Task, Version: q.Version, Owner: tc.owner, Policy: policy}})
				default:
					m.serve(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]bool{"localOnly": false})
			}))
			t.Cleanup(backend.Close)
			a, tt, wait := newP903Harness(t, 1440, 1150)
			a.client = api.NewClient(backend.URL)
			n := &a.collab.native
			n.clientOpts = collab.ClientOptions{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
			n.panelInput = srv.URL
			click := func(label string) {
				t.Helper()
				tt.Frame()
				if err := tt.Click(label); err != nil {
					t.Fatal(err)
				}
			}
			click("连接实例")
			if !wait(func() bool { return n.connected }) {
				t.Fatal("connect")
			}
			n.userName, n.password = "alice", "pw"
			click("密码登录")
			if !wait(func() bool { return n.session != nil && n.ws.summaryLoaded }) {
				t.Fatal("login")
			}
			a.collabNavTo(collabNavEntry{Kind: routeProject, ProjectID: m.projID, Tab: "settings", Filter: "active", DeadlineFilter: "all"})
			if !wait(func() bool { return n.ws.syncState.Phase == collab.SyncLive }) {
				t.Fatal("sync")
			}
			click("AI 与数据安全")
			if !wait(func() bool { return tt.HasText("资料级别：机密") }) {
				t.Fatalf("policy unavailable: %+v", n.ws.admin.security)
			}
			if tt.HasText("允许成员自选云端模型") {
				t.Fatal("secret offered cloud")
			}
			if !tc.owner && !tc.delegate {
				if tt.HasText("改为内部") || writes.Load() != 0 {
					t.Fatal("member editing")
				}
				return
			}
			click("改为内部")
			click("取消")
			if writes.Load() != 0 {
				t.Fatal("cancel wrote policy")
			}
			click("改为内部")
			click("确认修改")
			if !wait(func() bool {
				return tt.HasText("资料级别：内部") && tt.HasText("允许成员自选云端模型")
			}) || writes.Load() != 1 {
				t.Fatalf("save: %+v", n.ws.admin.security)
			}
		})
	}
}

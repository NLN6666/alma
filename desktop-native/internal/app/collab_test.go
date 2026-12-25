package app

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCollabSites(t *testing.T) {
	for _, raw := range []string{"http://panel.test", "https://a@panel.test", "https://panel.test/?code=x", "https://panel.test:65536", "https://panel.test/a/../", "https://panel.test/%2e%2e", "https://panel.test/a\\b"} {
		if collabBase(raw) != "" {
			t.Errorf("accepted %q", raw)
		}
	}
	s := collabState{panel: collabBase("https://PANEL.test:443/cp"), gitea: collabBase("https://git.test:3443")}
	if s.panel != "https://panel.test/cp/" || !s.allow(s.panel+"workspace/tasks") {
		t.Fatal("wrong deployment path")
	}
	for _, raw := range []string{"https://panel.test/cp2/", "https://panel.test.evil/cp/", "https://panel.test:8888/cp/", s.panel + "api/files", s.gitea + "user/login", s.gitea + "login/oauth/authorize?redirect_uri=https://wrong.test/"} {
		if s.allow(raw) {
			t.Errorf("allowed %q", raw)
		}
	}
	if !s.allow(s.panel+"auth/gitea/login") || !s.allow(s.gitea+"login/oauth/authorize?redirect_uri=https%3A%2F%2Fpanel.test%2Fcp%2Fauth%2Fgitea%2Fcallback") ||
		!s.allow(s.gitea+"user/login") || s.allow(s.panel+"workspace") || !s.allow(s.panel+"auth/gitea/callback?error=access_denied") || !s.allow(s.panel+"login") || s.oauth {
		t.Fatal("OAuth cancellation did not return to login")
	}
}

func TestCollabLeaveReplies(t *testing.T) {
	s := collabState{panel: "https://panel.test/", generation: 3, ready: true,
		pending: collabMessage{1, "request", 3, "canLeave", ""}, timer: time.NewTimer(time.Hour)}
	defer s.timer.Stop()
	const cancel = `{"v":1,"id":"request","generation":3,"type":"leaveResult","payload":"cancel"}`
	for _, source := range []string{"https://foreign.test/", s.panel + "auth/gitea/callback", s.panel + "api/files"} {
		s.receive(source, cancel)
	}
	for _, body := range []string{"{", `{"v":1,"id":"request","generation":2,"type":"leaveResult","payload":"cancel"}`, `{"v":1,"id":"request","generation":3,"type":"exec","payload":"cancel"}`} {
		s.receive(s.panel, body)
	}
	if s.pending.ID == "" {
		t.Fatal("invalid response consumed the request")
	}
	s.receive(s.panel, cancel)
	if s.pending.ID != "" || !s.ready {
		t.Fatal("cancel must keep the session")
	}
	s.pending = collabMessage{1, "next", 3, "canLeave", ""}
	s.receive(s.panel, cancel)
	if s.pending.ID != "next" {
		t.Fatal("replayed cancellation")
	}
	b, _ := json.Marshal(collabMessage{2, "next", 3, "leaveResult", "allow"})
	s.receive(s.panel, string(b))
	if s.ready || s.pending.ID != "" || s.status == "" {
		t.Fatal("incompatible peer stayed connected")
	}
}

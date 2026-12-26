package app

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestCollabSaveReplacement(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "report.txt")
	if err := os.WriteFile(dest, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	broken := io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(io.ErrUnexpectedEOF))
	if err := k1DlCopy(broken, dest); err != io.ErrUnexpectedEOF {
		t.Fatalf("copy error: %v", err)
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "original" {
		t.Fatalf("lost original: %q %v", data, err)
	}
	if err := k1DlCopy(strings.NewReader("replacement"), dest); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "replacement" {
		t.Fatalf("replacement: %q %v", data, err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatalf("leftover downloads: %v %v", files, err)
	}
}

func TestCollabDownload(t *testing.T) {
	const base = "https://panel.test/cp/"
	const id = "10000000-0000-4000-8000-000000000001"
	const page = base + "projects/" + id + "/tasks?task=" + id
	const file = base + "api/files/" + id + "/content?projectId=" + id
	s := collabState{panel: base}
	if s.canDownload(page, file) {
		t.Fatal("file allowed before handshake")
	}
	s.ready = true
	if !s.canDownload(page, file) {
		t.Fatal("project attachment blocked")
	}
	for _, from := range []string{base + "preview/" + id, base + "login", base + "projects/" + id[:35] + "2/canvas"} {
		if s.canDownload(from, file) {
			t.Errorf("file allowed from %s", from)
		}
	}
	for _, target := range []string{file + "&projectId=" + id, file + "&path=x", "blob:" + file, "https://other.test/" + file[len(base):], base + "api/files/bad/content?projectId=" + id} {
		if s.canDownload(page, target) {
			t.Errorf("allowed %s", target)
		}
	}
	s.oauth = true
	if s.canDownload(page, file) {
		t.Fatal("file allowed during OAuth")
	}
}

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

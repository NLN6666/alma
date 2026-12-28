package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type p9FakeUser struct {
	id, password, giteaUser string
	projects                []collab.ProjectSummary
	delayProjects           time.Duration
}

type p9PendingOAuth struct {
	purpose, challenge, ownerSid string
	port                         int
}

type p9Ticket struct {
	state, purpose, challenge, ownerSid, giteaUser string
}

type p9FakePanel struct {
	mu           sync.Mutex
	server       *httptest.Server
	giteaBase    string
	users        map[string]p9FakeUser
	sessions     map[string]string
	csrf         map[string]string
	pending      map[string]p9PendingOAuth
	tickets      map[string]p9Ticket
	revoked      bool
	reqCount     atomic.Int64
	htmlRequests atomic.Int64
}

func p9Token() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func newP9FakePanel(t *testing.T, users map[string]p9FakeUser) *p9FakePanel {
	t.Helper()
	f := &p9FakePanel{
		giteaBase: "https://gitea.p9.test/",
		users:     users,
		sessions:  map[string]string{},
		csrf:      map[string]string{},
		pending:   map[string]p9PendingOAuth{},
		tickets:   map[string]p9Ticket{},
	}
	f.server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *p9FakePanel) serve(w http.ResponseWriter, r *http.Request) {
	f.reqCount.Add(1)
	if strings.Contains(r.Header.Get("Accept"), "text/html") || strings.HasSuffix(r.URL.Path, ".html") || strings.HasSuffix(r.URL.Path, ".js") || strings.HasSuffix(r.URL.Path, ".css") {
		f.htmlRequests.Add(1)
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodPost {
		if r.Header.Get("Origin") != "https://"+r.Host {
			http.Error(w, `{"code":"ORIGIN_DENIED"}`, http.StatusForbidden)
			return
		}
		ck, err := r.Cookie("__Host-CollabPanel.Csrf")
		f.mu.Lock()
		tok := ""
		if err == nil {
			tok = f.csrf[ck.Value]
		}
		f.mu.Unlock()
		if tok == "" || r.Header.Get("X-CSRF-Token") != tok {
			http.Error(w, `{"code":"CSRF_INVALID"}`, http.StatusBadRequest)
			return
		}
	}
	sess := func() (string, string, bool) {
		ck, err := r.Cookie("__Host-CollabPanel.Session")
		if err != nil {
			return "", "", false
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.revoked {
			return "", "", false
		}
		u, ok := f.sessions[ck.Value]
		return ck.Value, u, ok
	}
	switch r.URL.Path {
	case "/auth/providers":
		_ = json.NewEncoder(w).Encode(collab.AuthProviders{Gitea: true})
	case "/auth/csrf":
		cid, tok := p9Token(), p9Token()
		f.mu.Lock()
		f.csrf[cid] = tok
		f.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Csrf", Value: cid, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		_ = json.NewEncoder(w).Encode(map[string]string{"token": tok})
	case "/auth/login":
		var body struct{ UserName, Password string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		u, ok := f.users[body.UserName]
		if !ok || u.password != body.Password {
			f.mu.Unlock()
			http.Error(w, `{"code":"INVALID_CREDENTIALS","message":"用户名或密码错误"}`, http.StatusUnauthorized)
			return
		}
		sid := p9Token()
		f.sessions[sid] = body.UserName
		f.revoked = false
		f.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: sid, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		w.WriteHeader(http.StatusNoContent)
	case "/auth/logout":
		if sid, _, ok := sess(); ok {
			f.mu.Lock()
			delete(f.sessions, sid)
			f.mu.Unlock()
		}
		http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "", Path: "/", MaxAge: -1, Secure: true, HttpOnly: true})
		w.WriteHeader(http.StatusNoContent)
	case "/api/session":
		_, name, ok := sess()
		if !ok {
			http.Error(w, `{"code":"AUTH_REQUIRED"}`, http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		u := f.users[name]
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(collab.SessionView{UserID: u.id, Capabilities: collab.WorkspaceCapabilities{CanCreateProject: true}})
	case "/api/account/gitea":
		_, name, ok := sess()
		if !ok {
			http.Error(w, `{"code":"AUTH_REQUIRED"}`, http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		g := f.users[name].giteaUser
		f.mu.Unlock()
		if g == "" {
			_ = json.NewEncoder(w).Encode(collab.GiteaAccountView{Linked: false})
		} else {
			_ = json.NewEncoder(w).Encode(collab.GiteaAccountView{Linked: true, UserName: &g})
		}
	case "/api/projects":
		_, name, ok := sess()
		if !ok {
			http.Error(w, `{"code":"AUTH_REQUIRED"}`, http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		u := f.users[name]
		f.mu.Unlock()
		if u.delayProjects > 0 {
			time.Sleep(u.delayProjects)
		}
		_ = json.NewEncoder(w).Encode(u.projects)
	case "/auth/gitea/native/start":
		var body struct {
			Purpose         string
			CodeChallenge   string
			LoopbackPort    int
			CurrentPassword string
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		state := p9Token()
		f.mu.Lock()
		f.pending[state] = p9PendingOAuth{purpose: body.Purpose, challenge: body.CodeChallenge, port: body.LoopbackPort}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{
			"state":        state,
			"authorizeUrl": f.giteaBase + "login/oauth/authorize?state=" + url.QueryEscape(state),
		})
	case "/auth/gitea/native/complete":
		var body struct{ State, Ticket, CodeVerifier string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		tk, ok := f.tickets[body.Ticket]
		delete(f.tickets, body.Ticket)
		f.mu.Unlock()
		if !ok {
			http.Error(w, `{"code":"OAUTH_EXPIRED"}`, http.StatusUnauthorized)
			return
		}
		sum := sha256.Sum256([]byte(body.CodeVerifier))
		chal := base64.RawURLEncoding.EncodeToString(sum[:])
		if subtle.ConstantTimeCompare([]byte(body.State), []byte(tk.state)) != 1 || subtle.ConstantTimeCompare([]byte(chal), []byte(tk.challenge)) != 1 {
			http.Error(w, `{"code":"OAUTH_INVALID"}`, http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		target := ""
		for name, u := range f.users {
			if u.giteaUser == tk.giteaUser {
				target = name
				break
			}
		}
		if target == "" {
			f.mu.Unlock()
			http.Error(w, `{"code":"GITEA_UNLINKED"}`, http.StatusUnauthorized)
			return
		}
		sid := p9Token()
		f.sessions[sid] = target
		f.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: sid, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		_ = json.NewEncoder(w).Encode(map[string]string{"outcome": "authenticated", "userName": tk.giteaUser})
	default:
		http.NotFound(w, r)
	}
}

func (f *p9FakePanel) completeLoopback(t *testing.T, authURL, giteaUser string) {
	t.Helper()
	u, _ := url.Parse(authURL)
	state := u.Query().Get("state")
	f.mu.Lock()
	pend, ok := f.pending[state]
	delete(f.pending, state)
	if !ok {
		f.mu.Unlock()
		t.Fatal("missing pending oauth")
	}
	tk := p9Token()
	f.tickets[tk] = p9Ticket{state: state, purpose: pend.purpose, challenge: pend.challenge, giteaUser: giteaUser}
	f.mu.Unlock()
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(pend.port) + "/callback?state=" + url.QueryEscape(state) + "&ticket=" + url.QueryEscape(tk))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

func newP9Harness(t *testing.T) (*App, *ui.Tester, func(func() bool) bool) {
	t.Helper()
	t.Setenv("ALMA_NATIVE_PREFS", t.TempDir()+"/ui-prefs.json")
	collabWebViewsCreated.Store(0)
	a, _ := liveApp()
	a.collab.shown = true
	a.collab.native.wasShown = true
	postCh := make(chan func(), 64)
	a.post = func(fn func()) { postCh <- fn }
	t.Cleanup(func() { a.collab.close() })

	tt := ui.NewTester(func(c *ui.Context) {
		a.collabPane(c, theme.Light())
	}, 1100, 900)

	drain := func() {
		for {
			select {
			case fn := <-postCh:
				fn()
			default:
				return
			}
		}
	}
	waitFor := func(cond func() bool) bool {
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			drain()
			tt.Frame()
			if cond() {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}
	tt.Frame()
	return a, tt, waitFor
}

func TestCollabEndpointPreferences(t *testing.T) {
	panel := newP9FakePanel(t, nil)
	a, tt, waitFor := newP9Harness(t)
	n := &a.collab.native
	n.clientOpts = collab.ClientOptions{Transport: panel.server.Client().Transport}
	n.readCode = func(context.Context, api.CodeQuery) (api.CodePage, error) {
		return api.CodePage{User: "alice", Account: "42"}, nil
	}
	n.panelInput, n.giteaInput = panel.server.URL, " https://GIT.test:443/team "
	n.password = "not-a-saved-password"
	connect := func() {
		t.Helper()
		tt.Frame()
		if err := tt.Click("连接实例"); err != nil {
			t.Fatal(err)
		}
		if !waitFor(func() bool { return n.connected }) {
			t.Fatal(n.errText)
		}
	}
	restart := func(wantGitea string) {
		t.Helper()
		LocalFlush()
		raw, err := os.ReadFile(artPrefsPath())
		if err != nil || strings.Contains(string(raw), "not-a-saved-password") {
			t.Fatal("invalid preferences file", err)
		}
		artPrefsMu.Lock()
		artPrefsData = nil
		artPrefsMu.Unlock()
		before := panel.reqCount.Load()
		next := New()
		defer next.Close()
		next.collab.shown = true
		view := ui.NewTester(func(c *ui.Context) { next.collabPane(c, theme.Light()) }, 1100, 900)
		view.Frame()
		view.Frame()
		form := &next.collab.native
		if form.panelInput != panel.server.URL+"/" || form.giteaInput != wantGitea ||
			form.connected || form.busy || form.session != nil || next.collab.panel != "" || next.collab.gitea != "" ||
			panel.reqCount.Load() != before {
			t.Fatal("expected prefilled form without a connection", form.panelInput, form.giteaInput)
		}
		if wantGitea != "" {
			overviewShot(t, view, "collab-endpoints")
		}
	}
	connect()
	restart("https://git.test/team/")
	a.collabNativeSwitchInstance()
	n.panelInput = "https://user@invalid.test/"
	a.collabNativeConnect()
	if n.errText == "" || n.busy {
		t.Fatal("accepted credentials in address")
	}
	restart("https://git.test/team/")
	n.panelInput, n.giteaInput = panel.server.URL, ""
	connect()
	restart("")
}

func TestCollabP9NoWebViewEmptyStartupAndLogin(t *testing.T) {
	panel := newP9FakePanel(t, map[string]p9FakeUser{
		"alice": {
			id: "11111111-1111-4111-8111-111111111111", password: "alice-password-123", giteaUser: "alice-git",
			projects: []collab.ProjectSummary{{ProjectID: "aaaaaaaa-0000-4000-8000-000000000001", Name: "课程示例 Alpha"}},
		},
	})
	a, tt, waitFor := newP9Harness(t)
	if panel.reqCount.Load() != 0 || collabWebViewsCreated.Load() != 0 {
		t.Fatal("empty startup contacted server or created WebView")
	}

	a.collab.native.clientOpts = collab.ClientOptions{Transport: panel.server.Client().Transport}
	a.collab.native.readCode = func(_ context.Context, _ api.CodeQuery) (api.CodePage, error) {
		return api.CodePage{User: "alice-git", Account: "42"}, nil
	}
	a.collab.native.panelInput = panel.server.URL
	a.collab.native.giteaInput = panel.giteaBase
	tt.Frame()
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected && a.collab.native.giteaCLICheck }) {
		t.Fatalf("did not connect: %q %q", a.collab.native.status, a.collab.native.errText)
	}

	a.collab.native.userName = "alice"
	a.collab.native.password = "alice-password-123"
	tt.Frame()
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil && len(a.collab.native.projects) == 1 }) {
		t.Fatalf("did not load projects: %q %q", a.collab.native.status, a.collab.native.errText)
	}
	tt.Frame()
	if !gwmBareCorner() {
		for _, w := range []int{760, 1100} {
			tt.SetSize(w, 900)
			tt.Frame()
			closeRect, ok := tt.Find("关闭集成")
			if !ok {
				t.Fatalf("width %d: missing 关闭集成 button", w)
			}
			if closeRect.X+closeRect.W > float32(w)-144 {
				t.Fatalf("width %d: 关闭集成 right=%.1f overlaps caption buttons limit=%.1f", w, closeRect.X+closeRect.W, float32(w)-144)
			}
		}
		tt.SetSize(1100, 900)
		tt.Frame()
	}
	if !strings.Contains(strings.Join(tt.Texts(), "\n"), "课程示例 Alpha") {
		t.Fatalf("missing project in workspace:\n%s", strings.Join(tt.Texts(), "\n"))
	}
	if err := tt.Click("账号与连接"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	texts := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{"11111111-1111-4111-8111-111111111111", "alice-git", "与协作侧绑定的 Gitea 账号一致"} {
		if !strings.Contains(texts, want) {
			t.Fatalf("missing %q in UI:\n%s", want, texts)
		}
	}
	if collabNativeClient(a.collab.panel, "11111111-1111-4111-8111-111111111111") == nil {
		t.Fatal("native session not registered for Swarm/Learning panelPost")
	}
	if collabWebViewsCreated.Load() != 0 || panel.htmlRequests.Load() != 0 {
		t.Fatalf("WebView=%d HTML=%d", collabWebViewsCreated.Load(), panel.htmlRequests.Load())
	}
}

func TestCollabP9TwoInstancesSameUsernameIsolation(t *testing.T) {
	panelA := newP9FakePanel(t, map[string]p9FakeUser{
		"alice": {
			id: "11111111-1111-4111-8111-111111111111", password: "pw-a",
			projects:      []collab.ProjectSummary{{ProjectID: "aaaaaaaa-0000-4000-8000-000000000001", Name: "Project Alpha"}},
			delayProjects: 120 * time.Millisecond,
		},
	})
	panelB := newP9FakePanel(t, map[string]p9FakeUser{
		"alice": {
			id: "22222222-2222-4222-8222-222222222222", password: "pw-b",
			projects: []collab.ProjectSummary{{ProjectID: "bbbbbbbb-0000-4000-8000-000000000002", Name: "Project Beta"}},
		},
	})
	a, tt, waitFor := newP9Harness(t)

	// Connect and sign into instance A.
	a.collab.native.clientOpts = collab.ClientOptions{Transport: panelA.server.Client().Transport}
	a.collab.native.panelInput = panelA.server.URL
	a.collabNativeConnect()
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("connect A failed")
	}
	a.collab.native.userName, a.collab.native.password = "alice", "pw-a"
	a.collabNativeLoginPassword()
	if !waitFor(func() bool { return a.collab.native.session != nil }) {
		t.Fatal("login A failed")
	}

	// Switch to instance B while A's delayed project fetch may still be in flight.
	a.collabNativeSwitchInstance()
	a.collab.native.clientOpts = collab.ClientOptions{Transport: panelB.server.Client().Transport}
	a.collab.native.panelInput = panelB.server.URL
	a.collabNativeConnect()
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("connect B failed")
	}
	a.collab.native.userName, a.collab.native.password = "alice", "pw-b"
	a.collabNativeLoginPassword()
	if !waitFor(func() bool { return a.collab.native.session != nil && len(a.collab.native.projects) == 1 }) {
		t.Fatal("login B failed")
	}
	// Wait past A's delayed fetch to confirm stale response cannot overwrite B.
	time.Sleep(180 * time.Millisecond)
	tt.Frame()
	if a.collab.native.session.Session.UserID != "22222222-2222-4222-8222-222222222222" || a.collab.native.projects[0].Name != "Project Beta" {
		t.Fatalf("stale instance A leaked into B: %+v %+v", a.collab.native.session, a.collab.native.projects)
	}
	if collabNativeClient(panelA.server.URL+"/", "11111111-1111-4111-8111-111111111111") != nil {
		t.Fatal("instance A session remained registered after switch")
	}
}

func TestCollabP9OAuthCancelPreservesCurrentAccount(t *testing.T) {
	panel := newP9FakePanel(t, map[string]p9FakeUser{
		"alice": {
			id: "11111111-1111-4111-8111-111111111111", password: "alice-password-123", giteaUser: "alice-git",
			projects: []collab.ProjectSummary{{ProjectID: "aaaaaaaa-0000-4000-8000-000000000001", Name: "Alpha"}},
		},
		"bob": {
			id: "22222222-2222-4222-8222-222222222222", password: "bob-password-123", giteaUser: "bob-git",
			projects: []collab.ProjectSummary{{ProjectID: "bbbbbbbb-0000-4000-8000-000000000002", Name: "Beta"}},
		},
	})
	a, tt, waitFor := newP9Harness(t)
	authCh := make(chan string, 4)
	a.collab.native.clientOpts = collab.ClientOptions{Transport: panel.server.Client().Transport}
	a.collab.native.openBrowser = func(u string) { authCh <- u }
	a.collab.native.panelInput = panel.server.URL
	a.collab.native.giteaInput = panel.giteaBase
	a.collabNativeConnect()
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("connect failed")
	}
	a.collab.native.userName, a.collab.native.password = "alice", "alice-password-123"
	a.collabNativeLoginPassword()
	if !waitFor(func() bool { return a.collab.native.session != nil && len(a.collab.native.projects) == 1 }) {
		t.Fatal("alice login failed")
	}

	// Navigate to account settings, open switcher, start OAuth, then cancel -> alice must remain active!
	if err := tt.Click("账号与连接"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("切换账号"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("使用 Gitea OAuth 登录（系统浏览器）"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.oauth != nil }) {
		t.Fatal("oauth did not start")
	}
	<-authCh
	if err := tt.Click("取消授权"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.oauth == nil }) {
		t.Fatal("oauth did not cancel")
	}
	if a.collab.native.session == nil || a.collab.native.session.Session.UserID != "11111111-1111-4111-8111-111111111111" || a.collab.native.projects[0].Name != "Alpha" {
		t.Fatal("cancel altered active alice session")
	}

	// Complete OAuth login as bob -> atomic swap + logout clears bob completely.
	if err := tt.Click("使用 Gitea OAuth 登录（系统浏览器）"); err != nil {
		t.Fatal(err)
	}
	var authURL string
	select {
	case authURL = <-authCh:
	case <-time.After(3 * time.Second):
		t.Fatal("missing authorize URL")
	}
	panel.completeLoopback(t, authURL, "bob-git")
	if !waitFor(func() bool {
		return a.collab.native.session != nil && a.collab.native.session.Session.UserID == "22222222-2222-4222-8222-222222222222" && len(a.collab.native.projects) == 1 && a.collab.native.projects[0].Name == "Beta"
	}) {
		t.Fatalf("bob OAuth login failed: %q %q", a.collab.native.status, a.collab.native.errText)
	}
	tt.Frame()
	if err := tt.Click("账号与连接"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("退出登录"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.collab.native.session != nil || len(a.collab.native.projects) != 0 {
		t.Fatal("logout did not clear bob state immediately")
	}
	if collabNativeClient(panel.server.URL+"/", "22222222-2222-4222-8222-222222222222") != nil {
		t.Fatal("bob native client still registered after logout")
	}
}

func TestCollabP9SessionRevocationClearsView(t *testing.T) {
	panel := newP9FakePanel(t, map[string]p9FakeUser{
		"alice": {
			id: "11111111-1111-4111-8111-111111111111", password: "alice-password-123",
			projects: []collab.ProjectSummary{{ProjectID: "aaaaaaaa-0000-4000-8000-000000000001", Name: "Secret"}},
		},
	})
	a, tt, waitFor := newP9Harness(t)
	a.collab.native.clientOpts = collab.ClientOptions{Transport: panel.server.Client().Transport}
	a.collab.native.panelInput = panel.server.URL
	a.collabNativeConnect()
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatal("connect failed")
	}
	a.collab.native.userName, a.collab.native.password = "alice", "alice-password-123"
	a.collabNativeLoginPassword()
	if !waitFor(func() bool { return len(a.collab.native.projects) == 1 }) {
		t.Fatal("login failed")
	}

	panel.mu.Lock()
	panel.revoked = true
	panel.mu.Unlock()
	if err := tt.Click("核验会话"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session == nil && len(a.collab.native.projects) == 0 }) {
		t.Fatal("revocation did not clear view")
	}
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), "\n"), "已过期或被撤销") {
		t.Fatalf("missing revocation explanation: %v", tt.Texts())
	}
}

func TestCollabP9RealKestrel(t *testing.T) {
	kestrel := os.Getenv("ALMA_P9_KESTREL_URL")
	if kestrel == "" {
		t.Skip("set ALMA_P9_KESTREL_URL to run cross-process CollabPanel HTTPS drill")
	}
	user := os.Getenv("ALMA_P9_USER")
	pass := os.Getenv("ALMA_P9_PASS")
	wantProject := os.Getenv("ALMA_P9_PROJECT")
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	var htmlHits atomic.Int64
	var reqHits atomic.Int64
	a, tt, waitFor := newP9Harness(t)
	a.collab.native.clientOpts = collab.ClientOptions{
		Transport: tr,
		OnRequest: func(_, rawURL, accept string) {
			reqHits.Add(1)
			if strings.Contains(accept, "text/html") || strings.HasSuffix(rawURL, ".html") || strings.HasSuffix(rawURL, ".js") || strings.HasSuffix(rawURL, ".css") {
				htmlHits.Add(1)
			}
		},
	}
	a.collab.native.panelInput = kestrel
	if err := tt.Click("连接实例"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.connected }) {
		t.Fatalf("connect failed: %s", a.collab.native.errText)
	}
	a.collab.native.userName, a.collab.native.password = user, pass
	if err := tt.Click("密码登录"); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return a.collab.native.session != nil }) {
		t.Fatalf("login failed: %s %s", a.collab.native.status, a.collab.native.errText)
	}
	if a.collab.native.session.Session.MustChangePassword {
		freshPass := "P9NativeVerify-Password-99!"
		a.collab.native.curPassword = pass
		a.collab.native.newPassword = freshPass
		a.collab.native.confirmPass = freshPass
		tt.Frame()
		if err := tt.Click("更新密码并重新登录"); err != nil {
			t.Fatal(err)
		}
		if !waitFor(func() bool { return a.collab.native.session == nil && a.collab.native.status != "" }) {
			t.Fatalf("password change failed: %s %s", a.collab.native.status, a.collab.native.errText)
		}
		a.collab.native.userName, a.collab.native.password = user, freshPass
		tt.Frame()
		if err := tt.Click("密码登录"); err != nil {
			t.Fatal(err)
		}
		if !waitFor(func() bool { return a.collab.native.session != nil && !a.collab.native.session.Session.MustChangePassword }) {
			t.Fatalf("re-login failed: %s %s", a.collab.native.status, a.collab.native.errText)
		}
	}
	if !waitFor(func() bool { return !a.collab.native.projectsAt.IsZero() }) {
		t.Fatalf("projects read failed: %s %s", a.collab.native.projectsErr, a.collab.native.errText)
	}
	if wantProject != "" && len(a.collab.native.projects) == 0 {
		if err := a.collab.native.session.Client.ExecuteCommand(context.Background(), "project.create", qwPaUUID(), map[string]string{"name": wantProject}, "", nil); err != nil {
			t.Fatalf("project.create failed: %v", err)
		}
		tt.Frame()
		if err := tt.Click("刷新项目"); err != nil {
			t.Fatal(err)
		}
		if !waitFor(func() bool { return len(a.collab.native.projects) == 1 }) {
			t.Fatalf("project refresh failed: %s %s", a.collab.native.projectsErr, a.collab.native.errText)
		}
	}
	if wantProject != "" {
		found := false
		for _, p := range a.collab.native.projects {
			if p.Name == wantProject {
				found = true
			}
		}
		if !found {
			t.Fatalf("project %q not found in %+v", wantProject, a.collab.native.projects)
		}
		tt.Frame()
		if !strings.Contains(strings.Join(tt.Texts(), "\n"), wantProject) {
			t.Fatalf("project %q not rendered in native UI: %v", wantProject, tt.Texts())
		}
	}
	projCount := len(a.collab.native.projects)
	if err := tt.Click("账号与连接"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("退出登录"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.collab.native.session != nil || len(a.collab.native.projects) != 0 {
		t.Fatal("logout failed to clear Kestrel state")
	}
	if wantProject != "" && strings.Contains(strings.Join(tt.Texts(), "\n"), wantProject) {
		t.Fatalf("project %q remained visible after logout", wantProject)
	}
	if collabWebViewsCreated.Load() != 0 || htmlHits.Load() != 0 {
		t.Fatalf("unexpected WebView=%d HTML=%d", collabWebViewsCreated.Load(), htmlHits.Load())
	}
	fmt.Printf("PASS TestCollabP9RealKestrel: projects=%d requests=%d webviews=0 htmlHits=0\n", projCount, reqHits.Load())
}

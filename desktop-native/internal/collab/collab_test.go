package collab

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakePanelServer struct {
	mu            sync.Mutex
	server        *httptest.Server
	giteaEnabled  bool
	giteaBase     string
	users         map[string]fakeUser
	sessions      map[string]string // cookie -> userName
	csrfTokens    map[string]string // cookie -> token
	pendingOAuth  map[string]fakePending
	tickets       map[string]fakeTicket
	htmlRequests  int
	otherRequests int
	revoked       bool
}

type fakeUser struct {
	id, password, giteaUser string
	mustChange              bool
	projects                []ProjectSummary
	delayProjects           time.Duration
}

type fakePending struct {
	purpose, challenge string
	port               int
	ownerSession       string
}

type fakeTicket struct {
	state, purpose, challenge, ownerSession, giteaUser string
}

func newFakePanel(t *testing.T, giteaEnabled bool, users map[string]fakeUser) *fakePanelServer {
	t.Helper()
	f := &fakePanelServer{
		giteaEnabled: giteaEnabled,
		giteaBase:    "https://gitea.example.test/",
		users:        users,
		sessions:     map[string]string{},
		csrfTokens:   map[string]string{},
		pendingOAuth: map[string]fakePending{},
		tickets:      map[string]fakeTicket{},
	}
	f.server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func randToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (f *fakePanelServer) serve(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.Header.Get("Accept"), "text/html") || strings.HasSuffix(r.URL.Path, ".html") || strings.HasSuffix(r.URL.Path, ".js") || strings.HasSuffix(r.URL.Path, ".css") {
		f.mu.Lock()
		f.htmlRequests++
		f.mu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodPost {
		expectedOrigin := "https://" + r.Host
		if r.Header.Get("Origin") != expectedOrigin {
			http.Error(w, `{"code":"ORIGIN_DENIED"}`, http.StatusForbidden)
			return
		}
		ck, err := r.Cookie(csrfCookieName)
		f.mu.Lock()
		tok := ""
		if err == nil {
			tok = f.csrfTokens[ck.Value]
		}
		f.mu.Unlock()
		if tok == "" || r.Header.Get(csrfHeaderName) != tok {
			http.Error(w, `{"code":"CSRF_INVALID"}`, http.StatusBadRequest)
			return
		}
	}

	sessUser := func() (string, string, bool) {
		ck, err := r.Cookie(sessionCookieName)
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
		_ = json.NewEncoder(w).Encode(AuthProviders{Gitea: f.giteaEnabled})
	case "/auth/csrf":
		cid, tok := randToken(), randToken()
		f.mu.Lock()
		f.csrfTokens[cid] = tok
		f.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: csrfCookieName, Value: cid, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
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
		sid := randToken()
		f.sessions[sid] = body.UserName
		f.revoked = false
		f.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: sid, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		w.WriteHeader(http.StatusNoContent)
	case "/auth/logout":
		if sid, _, ok := sessUser(); ok {
			f.mu.Lock()
			delete(f.sessions, sid)
			f.mu.Unlock()
		}
		http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: "", Path: "/", MaxAge: -1, Secure: true, HttpOnly: true})
		w.WriteHeader(http.StatusNoContent)
	case "/auth/password/change":
		sid, name, ok := sessUser()
		if !ok {
			http.Error(w, `{"code":"AUTH_REQUIRED"}`, http.StatusUnauthorized)
			return
		}
		var body struct{ CurrentPassword, NewPassword string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		u := f.users[name]
		if u.password != body.CurrentPassword || len(body.NewPassword) < 12 {
			f.mu.Unlock()
			http.Error(w, `{"code":"PASSWORD_CHANGE_DENIED"}`, http.StatusUnauthorized)
			return
		}
		u.password = body.NewPassword
		u.mustChange = false
		f.users[name] = u
		delete(f.sessions, sid)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "/api/session":
		_, name, ok := sessUser()
		if !ok {
			http.Error(w, `{"code":"AUTH_REQUIRED"}`, http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		u := f.users[name]
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(SessionView{
			UserID:             u.id,
			MustChangePassword: u.mustChange,
			Capabilities:       WorkspaceCapabilities{CanCreateProject: true},
		})
	case "/api/account/gitea":
		_, name, ok := sessUser()
		if !ok {
			http.Error(w, `{"code":"AUTH_REQUIRED"}`, http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		g := f.users[name].giteaUser
		f.mu.Unlock()
		if g == "" {
			_ = json.NewEncoder(w).Encode(GiteaAccountView{Linked: false})
		} else {
			_ = json.NewEncoder(w).Encode(GiteaAccountView{Linked: true, UserName: &g})
		}
	case "/auth/gitea/unlink":
		_, name, ok := sessUser()
		if !ok {
			http.Error(w, `{"code":"AUTH_REQUIRED"}`, http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		u := f.users[name]
		u.giteaUser = ""
		f.users[name] = u
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "/auth/gitea/native/start":
		var body struct {
			Purpose         string
			CodeChallenge   string
			LoopbackPort    int
			CurrentPassword string
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		ownerSid := ""
		if body.Purpose == "link" {
			sid, name, ok := sessUser()
			if !ok {
				http.Error(w, `{"code":"AUTH_REQUIRED"}`, http.StatusUnauthorized)
				return
			}
			f.mu.Lock()
			valid := f.users[name].password == body.CurrentPassword
			f.mu.Unlock()
			if !valid {
				http.Error(w, `{"code":"PASSWORD_CONFIRMATION_REQUIRED"}`, http.StatusForbidden)
				return
			}
			ownerSid = sid
		}
		state := randToken()
		f.mu.Lock()
		f.pendingOAuth[state] = fakePending{purpose: body.Purpose, challenge: body.CodeChallenge, port: body.LoopbackPort, ownerSession: ownerSid}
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
		if tk.purpose == "link" {
			sid, name, ok := sessUser()
			if !ok || sid != tk.ownerSession {
				http.Error(w, `{"code":"AUTH_REQUIRED"}`, http.StatusUnauthorized)
				return
			}
			f.mu.Lock()
			u := f.users[name]
			u.giteaUser = tk.giteaUser
			f.users[name] = u
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"outcome": "linked", "userName": tk.giteaUser})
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
		sid := randToken()
		f.sessions[sid] = target
		f.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: sid, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		_ = json.NewEncoder(w).Encode(map[string]string{"outcome": "authenticated", "userName": tk.giteaUser})
	case "/api/projects":
		_, name, ok := sessUser()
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
	default:
		f.mu.Lock()
		f.otherRequests++
		f.mu.Unlock()
		http.NotFound(w, r)
	}
}

func (f *fakePanelServer) approveCallback(t *testing.T, authURL, giteaUser string) {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	state := u.Query().Get("state")
	f.mu.Lock()
	pend, ok := f.pendingOAuth[state]
	delete(f.pendingOAuth, state)
	if ok {
		tk := randToken()
		f.tickets[tk] = fakeTicket{state: state, purpose: pend.purpose, challenge: pend.challenge, ownerSession: pend.ownerSession, giteaUser: giteaUser}
		f.mu.Unlock()
		cb := "http://127.0.0.1:" + strconvPort(pend.port) + "/callback?state=" + url.QueryEscape(state) + "&ticket=" + url.QueryEscape(tk)
		resp, err := http.Get(cb)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return
	}
	f.mu.Unlock()
	t.Fatal("missing pending OAuth state")
}

func (f *fakePanelServer) denyCallback(t *testing.T, authURL string) {
	t.Helper()
	u, _ := url.Parse(authURL)
	state := u.Query().Get("state")
	f.mu.Lock()
	pend := f.pendingOAuth[state]
	delete(f.pendingOAuth, state)
	f.mu.Unlock()
	cb := "http://127.0.0.1:" + strconvPort(pend.port) + "/callback?state=" + url.QueryEscape(state) + "&error=access_denied"
	resp, err := http.Get(cb)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

func strconvPort(p int) string {
	return (&url.URL{Host: "127.0.0.1:" + string(itoa(p))}).Port()
}

func itoa(n int) []byte {
	if n == 0 {
		return []byte{'0'}
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return buf[i:]
}

func TestValidateEndpoints(t *testing.T) {
	p, g, err := ValidateEndpoints("https://PANEL.TEST:443/cp", "https://git.test:3443")
	if err != nil || p != "https://panel.test/cp/" || g != "https://git.test:3443/" {
		t.Fatalf("unexpected %q %q %v", p, g, err)
	}
	for _, pair := range [][2]string{
		{"http://panel.test", ""},
		{"https://user@panel.test", ""},
		{"https://panel.test/?a=1", ""},
		{"https://panel.test", "https://panel.test:3443"},
	} {
		if _, _, err := ValidateEndpoints(pair[0], pair[1]); err == nil {
			t.Errorf("expected rejection for %v", pair)
		}
	}
}

func TestClientLoginIsolationAndRevocation(t *testing.T) {
	panelA := newFakePanel(t, true, map[string]fakeUser{
		"alice": {id: "11111111-1111-4111-8111-111111111111", password: "secret-password-a", projects: []ProjectSummary{{ProjectID: "aaaaaaaa-0000-4000-8000-000000000001", Name: "Alpha"}}},
	})
	panelB := newFakePanel(t, true, map[string]fakeUser{
		"alice": {id: "22222222-2222-4222-8222-222222222222", password: "secret-password-b", mustChange: true, projects: []ProjectSummary{{ProjectID: "bbbbbbbb-0000-4000-8000-000000000002", Name: "Beta"}}},
	})

	optsA := ClientOptions{Transport: panelA.server.Client().Transport}
	optsB := ClientOptions{Transport: panelB.server.Client().Transport}

	ctx := context.Background()
	stA, err := LoginPassword(ctx, panelA.server.URL, "", "alice", "secret-password-a", optsA)
	if err != nil {
		t.Fatal(err)
	}
	defer stA.Client.Close()

	stB, err := LoginPassword(ctx, panelB.server.URL, "", "alice", "secret-password-b", optsB)
	if err != nil {
		t.Fatal(err)
	}
	defer stB.Client.Close()

	if stA.Session.UserID == stB.Session.UserID || !stB.Session.MustChangePassword {
		t.Fatalf("instances collided: %+v vs %+v", stA.Session, stB.Session)
	}

	projsA, err := stA.Client.ListProjects(ctx)
	if err != nil || len(projsA) != 1 || projsA[0].Name != "Alpha" {
		t.Fatalf("unexpected projects A: %+v %v", projsA, err)
	}

	if err := stB.Client.ChangePassword(ctx, "secret-password-b", "new-strong-password-123"); err != nil {
		t.Fatal(err)
	}
	if stB.Client.HasSession() {
		t.Fatal("password change must wipe local session")
	}

	// Revoking A must clear session and return unauthorized.
	panelA.mu.Lock()
	panelA.revoked = true
	panelA.mu.Unlock()
	if _, err := stA.Client.ListProjects(ctx); !IsUnauthorized(err) {
		t.Fatalf("expected 401 after revocation, got %v", err)
	}
	if stA.Client.HasSession() {
		t.Fatal("401 must wipe sealed session")
	}
	if panelA.htmlRequests != 0 || panelB.htmlRequests != 0 {
		t.Fatalf("unexpected HTML requests: A=%d B=%d", panelA.htmlRequests, panelB.htmlRequests)
	}
}

func TestNativeGiteaOAuthMissingRoute(t *testing.T) {
	for _, missing := range []string{"/auth/gitea/native/start", "/auth/gitea/native/complete"} {
		t.Run(missing, func(t *testing.T) {
			panel := newFakePanel(t, true, nil)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == missing {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				panel.serve(w, r)
			}))
			defer srv.Close()
			opts := ClientOptions{Transport: srv.Client().Transport}
			opened := make(chan string, 1)
			attempt, err := StartNativeGiteaOAuth(t.Context(), srv.URL+"/", panel.giteaBase, "login", "", nil, opts, func(u string) { opened <- u })
			if err == nil {
				panel.approveCallback(t, <-opened, "alice")
				_, err = attempt.Wait(t.Context())
			}
			if err == nil || !strings.Contains(err.Error(), missing) || !strings.Contains(err.Error(), "404") {
				t.Fatalf("expected missing endpoint %s, got %v", missing, err)
			}
		})
	}
}

func TestNativeGiteaOAuthFlow(t *testing.T) {
	panel := newFakePanel(t, true, map[string]fakeUser{
		"alice": {id: "11111111-1111-4111-8111-111111111111", password: "alice-password-123", giteaUser: "alice-git", projects: []ProjectSummary{{ProjectID: "aaaaaaaa-0000-4000-8000-000000000001", Name: "Alpha"}}},
		"bob":   {id: "22222222-2222-4222-8222-222222222222", password: "bob-password-123", giteaUser: "bob-git", projects: []ProjectSummary{{ProjectID: "bbbbbbbb-0000-4000-8000-000000000002", Name: "Beta"}}},
	})
	opts := ClientOptions{Transport: panel.server.Client().Transport}
	ctx := context.Background()

	// Cancel / deny preserves existing alice session.
	alice, err := LoginPassword(ctx, panel.server.URL, panel.giteaBase, "alice", "alice-password-123", opts)
	if err != nil {
		t.Fatal(err)
	}
	defer alice.Client.Close()

	authCh := make(chan string, 1)
	attempt, err := StartNativeGiteaOAuth(ctx, panel.server.URL+"/", panel.giteaBase, "login", "", nil, opts, func(u string) { authCh <- u })
	if err != nil {
		t.Fatal(err)
	}
	panel.denyCallback(t, <-authCh)
	if _, err := attempt.Wait(ctx); err == nil {
		t.Fatal("denied callback must fail")
	}
	if projs, err := alice.Client.ListProjects(ctx); err != nil || len(projs) != 1 || projs[0].Name != "Alpha" {
		t.Fatalf("alice session lost after cancelled OAuth: %+v %v", projs, err)
	}

	// Wrong state is rejected by loopback callback.
	attempt, err = StartNativeGiteaOAuth(ctx, panel.server.URL+"/", panel.giteaBase, "login", "", nil, opts, func(u string) { authCh <- u })
	if err != nil {
		t.Fatal(err)
	}
	authURL := <-authCh
	resp, err := http.Get("http://127.0.0.1:" + strconvPort(attempt.listener.Addr().(*net.TCPAddr).Port) + "/callback?state=wrong&ticket=fake")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on wrong state, got %d", resp.StatusCode)
	}
	panel.approveCallback(t, authURL, "bob-git")
	done, err := attempt.Wait(ctx)
	if err != nil || done.Session == nil || done.Session.Session.UserID != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("native OAuth login failed: %+v %v", done, err)
	}
	defer done.Session.Client.Close()
	projs, err := done.Session.Client.ListProjects(ctx)
	if err != nil || len(projs) != 1 || projs[0].Name != "Beta" {
		t.Fatalf("unexpected bob projects: %+v %v", projs, err)
	}
	if err := done.Session.Client.Logout(ctx); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if done.Session.Client.HasSession() {
		t.Fatal("logout must wipe sealed session")
	}
	if panel.htmlRequests != 0 {
		t.Fatalf("unexpected HTML requests: %d", panel.htmlRequests)
	}
}

func TestPostProjectJSONStreamsBeyondSinglePageLimit(t *testing.T) {
	const pageCount = 6
	const pagePayloadBytes = 900 * 1024 // ~5.4 MiB total (> maxResponseBytes 4 MiB)
	const sessionCookie = "sess-stream-test"
	const csrfToken = "csrf-stream-test"
	mux := http.NewServeMux()
	mux.HandleFunc("/auth/providers", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"giteaEnabled": false})
	})
	mux.HandleFunc("/auth/csrf", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"token": csrfToken})
	})
	mux.HandleFunc("/auth/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: sessionCookie, Path: "/", Secure: true, HttpOnly: true})
		_ = json.NewEncoder(w).Encode(map[string]any{"userId": "11111111-1111-4111-8111-111111111111", "userName": "alice"})
	})
	mux.HandleFunc("/api/session", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"userId": "11111111-1111-4111-8111-111111111111", "userName": "alice", "kind": "Student",
			"platformRoles": []string{}, "mustChangePassword": false,
		})
	})
	mux.HandleFunc("/api/projects/aaaaaaaa-0000-4000-8000-000000000001/learning", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-CSRF-Token") != csrfToken {
			http.Error(w, "csrf mismatch", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		chunk := strings.Repeat("a", pagePayloadBytes)
		_, _ = io.WriteString(w, "[")
		for i := 0; i < pageCount; i++ {
			if i > 0 {
				_, _ = io.WriteString(w, ",")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"page": i, "data": chunk})
		}
		_, _ = io.WriteString(w, "]")
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()

	ctx := context.Background()
	st, err := LoginPassword(ctx, srv.URL, "", "alice", "secret-password-123", ClientOptions{Transport: srv.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Client.Close()

	var totalBytes int
	var decodedPages int
	err = st.Client.PostProjectJSON(ctx, "aaaaaaaa-0000-4000-8000-000000000001", "learning", map[string]any{"op": "read"}, func(body io.Reader) error {
		raw, rerr := io.ReadAll(body)
		if rerr != nil {
			return rerr
		}
		totalBytes = len(raw)
		var pages []struct {
			Page int    `json:"page"`
			Data string `json:"data"`
		}
		if jerr := json.Unmarshal(raw, &pages); jerr != nil {
			return jerr
		}
		decodedPages = len(pages)
		return nil
	})
	if err != nil {
		t.Fatalf("PostProjectJSON failed on >4MiB stream: %v", err)
	}
	if totalBytes <= maxResponseBytes || decodedPages != pageCount {
		t.Fatalf("expected >%d bytes across %d pages, got bytes=%d pages=%d", maxResponseBytes, pageCount, totalBytes, decodedPages)
	}
}

func TestIssueProjectSessionTokenGrantAndBlocked404(t *testing.T) {
	const csrfToken = "csrf-delivery-session"
	mux := http.NewServeMux()
	mux.HandleFunc("/auth/csrf", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: csrfCookieName, Value: csrfToken, Path: "/", Secure: true, HttpOnly: true})
		_ = json.NewEncoder(w).Encode(map[string]string{"token": csrfToken})
	})
	mux.HandleFunc("/auth/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: "native-sealed-sess", Path: "/", Secure: true, HttpOnly: true})
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/auth/providers", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(AuthProviders{})
	})
	mux.HandleFunc("/api/session", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"userId": "u-alice", "mustChangePassword": false})
	})
	mux.HandleFunc("/api/projects/proj-ok/delivery-session", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-CSRF-Token") != csrfToken {
			http.Error(w, "bad csrf", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(ProjectSessionGrant{
			Token: "psess_renewable_proj_ok", Kind: "renewable_project", ProjectID: "proj-ok", TTLSec: 1800,
		})
	})
	mux.HandleFunc("/api/projects/proj-mcp/delivery-session", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(ProjectSessionGrant{
			Token: "cpat_forbidden_mcp", Kind: "renewable_project", ProjectID: "proj-mcp", TTLSec: 1800,
		})
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()

	ctx := context.Background()
	st, err := LoginPassword(ctx, srv.URL, "", "alice", "secret-password-123", ClientOptions{Transport: srv.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Client.Close()

	// 1. Supported panel grants a renewable_project token via native sealed session (no browser cookies!).
	grant, err := st.Client.IssueProjectSessionToken(ctx, "proj-ok", "dev-1")
	if err != nil || grant.Token != "psess_renewable_proj_ok" || grant.TTLSec != 1800 {
		t.Fatalf("IssueProjectSessionToken(proj-ok) failed: grant=%+v err=%v", grant, err)
	}
	// 2. Panel lacking /delivery-session (404) MUST return ErrProjectSessionGrantUnsupported!
	if _, err := st.Client.IssueProjectSessionToken(ctx, "proj-unsupported", "dev-1"); !errors.Is(err, ErrProjectSessionGrantUnsupported) {
		t.Fatalf("expected ErrProjectSessionGrantUnsupported on 404, got %v", err)
	}
	// 3. MCP token returned by misbehaving server MUST be rejected!
	if _, err := st.Client.IssueProjectSessionToken(ctx, "proj-mcp", "dev-1"); err == nil {
		t.Fatal("MCP cpat_* token must be rejected as project session token")
	}
}

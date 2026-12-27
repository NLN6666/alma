package collab

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func strPtr(s string) *string { return &s }

func TestReferenceRepositoryURLAndMatching(t *testing.T) {
	const repo = "https://git.test/team/demo/"
	if got := ReferenceRepositoryURL(repo + "pulls/4"); got != repo {
		t.Fatalf("got %q want %q", got, repo)
	}
	if got := ReferenceRepositoryURL(repo + "issues/12"); got != repo {
		t.Fatalf("got %q want %q", got, repo)
	}
	if got := ReferenceRepositoryURL(repo + "commit/" + strings.Repeat("a", 40)); got != repo {
		t.Fatalf("got %q want %q", got, repo)
	}
	if got := ReferenceRepositoryURL(repo + "pulls/4?x=1"); got != "" {
		t.Fatalf("expected empty for query URL, got %q", got)
	}

	fullSHA := strings.Repeat("a", 40)
	refs := []GiteaReferenceView{
		{Kind: "number", Target: "4", URL: repo + "pulls/4", Type: strPtr("pull"), State: strPtr("open"), HeadSha: strPtr(fullSHA), CI: strPtr("failed"), LastSyncedAt: strPtr("2026-12-27T00:00:00Z")},
		{Kind: "number", Target: "7", URL: repo + "issues/7", Type: strPtr("issue"), State: strPtr("closed")},
		{Kind: "number", Target: "9", URL: repo + "issues/9", Type: strPtr("issue"), State: strPtr("open")},
		{Kind: "commit", Target: fullSHA[:7], URL: repo + "commit/" + fullSHA[:7], Type: strPtr("commit"), HeadSha: strPtr(fullSHA)},
	}
	text := "参见 #4、#7（忽略 #9），重复 #4，以及 " + repo + "issues/9 和 " + fullSHA[:7] + " " + repo + "commit/" + fullSHA[:7] + " foo#7"
	matched := MatchGiteaReferences(text, refs, map[string]bool{"9": true}, nil)
	if len(matched) != 4 {
		t.Fatalf("expected 4 matched refs (4, 7, 9-via-url, commit), got %d: %+v", len(matched), matched)
	}
	wantOrder := []string{"4", "7", "9", fullSHA[:7]}
	for i, w := range wantOrder {
		if matched[i].Target != w {
			t.Fatalf("pos %d: got %q want %q", i, matched[i].Target, w)
		}
	}
	// skipNumber hides bare and URL references for #4.
	skipped := MatchGiteaReferences("看 #4 和 "+repo+"pulls/4", refs, nil, func(n string) bool { return n == "4" })
	if len(skipped) != 0 {
		t.Fatalf("expected skipNumber to exclude #4, got %+v", skipped)
	}
}

func TestGiteaRefActionCommitRequiresFullSHA(t *testing.T) {
	const repo = "https://git.test/team/demo/"
	fullSHA := strings.Repeat("Ab", 20)
	u, lbl, sum := GiteaRefAction(GiteaReferenceView{
		Kind: "commit", Target: "abcdef0", URL: repo + "commit/abcdef0", Type: strPtr("commit"), HeadSha: strPtr(fullSHA),
	})
	if u != repo+"commit/"+strings.ToLower(fullSHA) || lbl != "在 Alma 查看提交 abababa" || !strings.Contains(sum, "协作摘要") {
		t.Fatalf("unexpected commit action: %q %q %q", u, lbl, sum)
	}
	uShort, lblShort, sumShort := GiteaRefAction(GiteaReferenceView{
		Kind: "commit", Target: "abcdef0", URL: repo + "commit/abcdef0", Type: strPtr("commit"), HeadSha: strPtr("abcdef0"),
	})
	if uShort != "" || lblShort != "" || !strings.Contains(sumShort, "abcdef0") {
		t.Fatalf("short SHA must be summary-only: %q %q %q", uShort, lblShort, sumShort)
	}
	pu, pl, _ := GiteaRefAction(GiteaReferenceView{
		Kind: "number", Target: "4", URL: repo + "pulls/4", Type: strPtr("pull"), State: strPtr("open"),
	})
	if pu != repo+"pulls/4" || pl != "在 Alma 查看 PR #4" {
		t.Fatalf("unexpected pull action: %q %q", pu, pl)
	}
}

func TestParseGitHubPullURL(t *testing.T) {
	h, r, n, ok := ParseGitHubPullURL("https://GitHub.test/team/demo/pull/42/")
	if !ok || h != "https://github.test" || r != "team/demo" || n != "42" {
		t.Fatalf("unexpected parse: %q %q %q %v", h, r, n, ok)
	}
	for _, bad := range []string{
		"http://github.test/team/demo/pull/42",
		"https://github.test:8443/team/demo/pull/42",
		"https://user:pw@github.test/team/demo/pull/42",
		"https://github.test/team/demo/pull/42?tab=files",
		"https://github.test/team/demo/pulls/42",
		"https://github.test/team/../pull/42",
		"https://github.test/team/demo/pull/0",
	} {
		if _, _, _, ok := ParseGitHubPullURL(bad); ok {
			t.Fatalf("expected invalid URL %q", bad)
		}
	}
}

func TestClientGiteaAccountAnd401Close(t *testing.T) {
	unauth := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/csrf":
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "csrf"})
		case "/auth/login":
			http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: "sess", Path: "/", Secure: true, HttpOnly: true})
			w.WriteHeader(http.StatusNoContent)
		case "/auth/providers":
			_ = json.NewEncoder(w).Encode(AuthProviders{Gitea: true})
		case "/api/session":
			_ = json.NewEncoder(w).Encode(SessionView{UserID: "10000000-0000-4000-8000-000000000001"})
		case "/api/account/gitea":
			if unauth {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(GiteaAccountView{Linked: true, UserName: strPtr("gt-alice")})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st, err := LoginPassword(context.Background(), srv.URL, "https://git.test/", "alice", "pw", ClientOptions{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	acc, err := st.Client.GiteaAccount(context.Background())
	if err != nil || !acc.Linked || acc.UserName == nil || *acc.UserName != "gt-alice" {
		t.Fatalf("unexpected gitea account: %+v %v", acc, err)
	}
	unauth = true
	if _, err := st.Client.GiteaAccount(context.Background()); !IsUnauthorized(err) {
		t.Fatalf("expected 401, got %v", err)
	}
	if st.Client.HasSession() {
		t.Fatal("client session must be closed after 401")
	}
}

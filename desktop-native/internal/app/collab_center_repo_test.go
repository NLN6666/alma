package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

func testCenterRepo(read func(api.CodeQuery) api.CodePage) centerRepo {
	s := centerRepo{provider: "github", host: "https://github.test", name: "demo/example", id: "5", user: "dev", account: "42"}
	s.read = func(_ context.Context, q api.CodeQuery) (api.CodePage, error) {
		p := read(q)
		p.Provider, p.Host, p.Repo, p.Repository, p.User, p.Account = s.provider, s.host, s.name, s.id, s.user, s.account
		return p, nil
	}
	return s
}

func TestCollabCenterRepoPinnedPRReadsDiffAndReviews(t *testing.T) {
	ctx := context.Background()
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	var actualReads int
	s := testCenterRepo(func(q api.CodeQuery) api.CodePage {
		p := api.CodePage{Head: head, Base: base}
		switch q.Kind {
		case "pull":
			p.Text = "#7 Correct flag\nPR summary"
		case "diff", "reviews":
			actualReads++
			if q.Head != head || q.Base != base || q.Number != "7" || !q.PublicOnly {
				t.Fatalf("revision or public-only gate missing from %s", q.Kind)
			}
			if q.Kind == "diff" {
				p.Text = "diff --git a/flag b/flag\n-old\n+new"
			} else {
				p.Rows = []api.CodeRow{{Label: "reviewer", Note: "Check this branch"}}
			}
		default:
			t.Fatalf("unexpected operation %s", q.Kind)
		}
		return p
	})
	s.publicOnly = true
	ref := centerRef{Kind: "pr", ID: "7", Version: head, Base: base}
	out, err := s.resource(ctx, ref)
	if err != nil || !strings.Contains(out.Body, "+new") || !strings.Contains(out.Body, "Check this branch") || actualReads != 2 {
		t.Fatalf("PR context omitted actual diff or reviews: %v, %q", err, out.Body)
	}
	base = strings.Repeat("c", 40)
	if out, err := s.resource(ctx, ref); err == nil || out.Body != "" || actualReads != 2 {
		t.Fatalf("a rebased PR was read under the old base: %v, %q", err, out.Body)
	}
}

func TestCollabCenterRepoLinePinAndFolderContext(t *testing.T) {
	ctx := context.Background()
	sha, tree, sub, blob := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	s := testCenterRepo(func(q api.CodeQuery) api.CodePage {
		if !q.PublicOnly {
			t.Fatal("folder or line content read without public-only policy")
		}
		switch q.Kind {
		case "center_revision":
			if q.Revision != sha {
				t.Fatalf("followed mutable branch: %s", q.Revision)
			}
			return api.CodePage{Ref: sha, Rows: []api.CodeRow{{Kind: "center_tree", Ref: tree}}}
		case "center_tree":
			if q.Ref == tree {
				return api.CodePage{Rows: []api.CodeRow{{Kind: "center_tree", Label: "src", Ref: sub}}}
			}
			if q.Ref == sub {
				return api.CodePage{Rows: []api.CodeRow{{Kind: "center_blob", Label: "../unsafe", Ref: blob},
					{Kind: "center_blob", Label: "a.go", Ref: blob}}}
			}
		case "center_blob":
			if q.Ref == blob {
				return api.CodePage{Ref: blob, Text: "skip\nkeep this\nalso omit\n"}
			}
		}
		t.Fatalf("unexpected object request %+v", q)
		return api.CodePage{}
	})
	s.publicOnly = true
	folder := centerRef{Kind: "folder", Version: sha}
	out, err := s.resource(ctx, folder)
	if err != nil || !strings.Contains(out.Body, "src/a.go") || !strings.Contains(out.Body, "keep this") ||
		strings.Contains(out.Body, "unsafe") || len(out.Children) != 1 || out.Children[0].Version != sha || out.Children[0].Kind != "folder" {
		t.Fatalf("invalid bounded folder context: %v, %+v", err, out)
	}
	line := centerRef{Kind: "lines", Version: sha, Path: "src/a.go", Start: 2, End: 2}
	out, err = s.resource(ctx, line)
	if err != nil || out.Body != "2: keep this" || !strings.HasSuffix(out.URL, "/src/a.go#L2") {
		t.Fatalf("wrong line pin: %v, %+v", err, out)
	}
	line.Start, line.End = 4, 4
	if out, err := s.resource(ctx, line); err == nil || out.Body != "" {
		t.Fatalf("accepted a line beyond the file: %v, %+v", err, out)
	}
}

func TestCollabCenterRepoIssueFingerprintRejectsEdits(t *testing.T) {
	body := "#3 Corrupt input\nFirst reproduction"
	s := testCenterRepo(func(q api.CodeQuery) api.CodePage {
		if q.Kind != "issue" || q.Number != "3" {
			t.Fatalf("unexpected issue lookup %+v", q)
		}
		return api.CodePage{Text: body}
	})
	out, err := s.resource(context.Background(), centerRef{Kind: "issue", ID: "3"})
	if err != nil || out.Body != body || len(out.Ref.Version) != 64 {
		t.Fatalf("issue was not pinned: %v, %+v", err, out)
	}
	body = "#3 Corrupt input\nEdited reproduction"
	if changed, err := s.resource(context.Background(), out.Ref); err == nil || changed.Body != "" {
		t.Fatalf("edited issue was presented as the old reference: %v, %+v", err, changed)
	}
}

func TestCollabCenterRepoReferenceCannotFollowRecreatedRepo(t *testing.T) {
	s := testCenterRepo(nil)
	stale := centerRef{Kind: "commit", ID: strings.Repeat("a", 40), Repo: s.name, Provider: s.provider, Anchor: s.anchor()}
	s.id = "6"
	if _, ok := s.pin(stale); ok {
		t.Fatal("same-name replacement accepted the old commit reference")
	}
	for _, route := range []string{"blob/main/sub/../secret", "blob/main/.Git/config", "blob/main/C:/secret"} {
		if centerRepoPath(route, false) {
			t.Fatalf("untrusted path accepted: %q", route)
		}
	}
}

func TestCollabCenterRepoGitHubRequiresPanelAssociationAndCurrentScope(t *testing.T) {
	const user = "10000000-0000-0000-0000-000000000001"
	const project = "20000000-0000-0000-0000-000000000002"
	var revoked atomic.Bool
	panel := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path != "/api/projects/"+project+"/association" || revoked.Load() {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"userId": user, "projectId": project})
	}))
	defer panel.Close()
	panelClient, err := collab.NewClient(panel.URL, collab.ClientOptions{Transport: panel.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(panelClient.Close)
	var forgeCalls atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		forgeCalls.Add(1)
		var in api.CodeQuery
		if q.URL.Path != "/api/collab/github/read" || json.NewDecoder(q.Body).Decode(&in) != nil ||
			in.Host != "https://github.test" || in.Repository != "42" {
			http.Error(w, "wrong scope", http.StatusBadRequest)
			return
		}
		out := api.CodePage{Provider: "github", Host: in.Host, Repo: in.Repo, User: "lee", Account: "13"}
		if in.Kind == "issue" {
			out.Repository, out.Text = "42", "#8 Tool runtime"
			revoked.Store(true)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer local.Close()
	t.Setenv("ALMA_COLLAB_GITHUB_HOSTS", "github.test")
	r := centerReader{client: panelClient, local: api.NewClient(local.URL), panel: panel.URL, home: project, user: user}
	t.Setenv("ALMA_CENTER_GITHUB_REPOS", `[{"panel":"https://other-panel.test","project":"`+project+
		`","url":"https://github.test/team/repo","repositoryId":"42"}]`)
	ctx := context.Background()
	if _, err := r.repoLink(ctx, project, "https://github.test/team/repo/issues/8"); err == nil || forgeCalls.Load() != 0 {
		t.Fatal("mapping leaked across panel instances")
	}
	t.Setenv("ALMA_CENTER_GITHUB_REPOS", `[{"panel":"`+panel.URL+`","project":"`+project+
		`","url":"https://github.test/team/repo","repositoryId":"42"}]`)
	if _, err := r.repoLink(ctx, project, "https://github.test.evil/team/repo/issues/8"); err == nil || forgeCalls.Load() != 0 {
		t.Fatal("untrusted link retargeted the mapped repository")
	}
	if out, err := r.repoLink(ctx, project, "https://github.test/team/repo/issues/8"); err == nil || out.Title != "" || forgeCalls.Load() != 2 {
		t.Fatalf("repository authorization was not rechecked after content read: %v (%d forge calls)", err, forgeCalls.Load())
	}
}

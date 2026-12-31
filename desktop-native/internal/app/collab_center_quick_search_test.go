package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

func TestCollabCenterQuickSearchBalancesHomeMembersAndBoundFiles(t *testing.T) {
	const selected = "66666666-6666-4666-8666-666666666666"
	const outsider = "77777777-7777-4777-8777-777777777777"
	route := "/api/projects/" + selected
	var people []collab.ProjectMemberView
	var members []centerMember
	for i := 0; i < 60; i++ {
		user := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		people = append(people, collab.ProjectMemberView{UserID: user, UserName: fmt.Sprintf("Workshop 2025 Member %d", i)})
		members = append(members, centerMember{User: user, Device: fmt.Sprintf("Device %d", i)})
	}
	people = append(people, collab.ProjectMemberView{UserID: outsider, UserName: "2025 outsider"})
	r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/api/snapshot":
			if req.URL.Query().Get("projectId") != centerReadTestProject {
				t.Error("member aliases were not scoped to the home project")
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(collab.ProjectSnapshot{ProjectProjection: collab.ProjectProjection{
				ProjectID: centerReadTestProject, Name: "Home", AssignableMembers: people,
			}})
		case route + "/description":
			fmt.Fprintf(w, `{"attachments":[{"fileId":%q,"name":"Welcome letter.txt"}]}`, centerReadTestFile)
		case route + "/announcements":
			fmt.Fprint(w, `{"items":[]}`)
		case route + "/knowledge":
			if req.URL.Query().Get("before") == "" {
				fmt.Fprintf(w, `{"items":[{"file":{"fileId":%q,"name":"Workshop 2025 files.zip"}}],"nextBefore":%q}`, centerReadTestParent, centerReadTestParent)
			} else {
				fmt.Fprintf(w, `{"items":[{"file":{"fileId":%q,"name":"Archive 2025.txt"}}]}`, centerReadTestNode)
			}
		default:
			t.Errorf("unexpected search request %s", req.URL)
			w.WriteHeader(http.StatusNotFound)
		}
		for k := range req.URL.Query() {
			if k != "before" && k != "projectId" {
				t.Errorf("search text sent to panel: %s", req.URL)
			}
		}
	})
	r.team = centerTeam{Members: members, Projects: []string{selected}, DefaultProject: selected}
	contains := func(rows []centerRef, kind, project, title string) bool {
		return slices.ContainsFunc(rows, func(ref centerRef) bool {
			return ref.Kind == kind && ref.Project == project && strings.Contains(ref.Title, title)
		})
	}
	got, err := r.quickSearch(t.Context(), "", "mention", "2025")
	if err != nil || len(got) != centerQuickLimit || !contains(got, "member", r.home, "Workshop 2025") ||
		!contains(got, "knowledge", selected, "Archive 2025.txt") || !contains(got, "file", selected, "Workshop 2025 files.zip") ||
		contains(got, "member", r.home, "outsider") {
		t.Fatalf("a large roster crowded out files or exposed nonmembers: %v, %+v", err, got)
	}
	got, err = r.quickSearch(t.Context(), selected, "mention", `/^(?:Workshop|Archive) 20\d{2}\b/`)
	// The displayed member title starts with @, but its actual account name is
	// independently matched without mention punctuation or the device suffix.
	if err != nil || !contains(got, "member", r.home, "Workshop 2025") || !contains(got, "knowledge", selected, "Archive 2025") {
		t.Fatalf("regex did not match both authorized aliases and files: %v, %+v", err, got)
	}
	if got, err := r.quickSearch(t.Context(), outsider, "mention", "2025"); err == nil || len(got) != 0 {
		t.Fatalf("unbound project was searched: %v, %+v", err, got)
	}
	for _, kind := range []string{"member", "file"} {
		only, err := r.quickSearch(t.Context(), selected, kind, "2025")
		if err != nil || len(only) == 0 {
			t.Fatalf("missing %s matches: %v", kind, err)
		}
		for _, ref := range only {
			if ref.Kind != kind && !(kind == "file" && ref.Kind == "knowledge") {
				t.Fatalf("%s query returned %s", kind, ref.Kind)
			}
		}
	}
}

func TestCollabCenterQuickSearchInvalidPatternAndEveryoneOffline(t *testing.T) {
	r := centerReader{home: centerReadTestProject}
	for _, query := range []string{"every", "所有", `/^@everyone$/`} {
		got, err := r.quickSearch(t.Context(), "", "mention", query)
		if err != nil || len(got) != 1 || got[0].Kind != "everyone" {
			t.Fatalf("%q failed to find everyone without a panel client: %+v, %v", query, got, err)
		}
	}
	if got, err := r.quickSearch(t.Context(), "", "mention", `/[bad/`); !errors.Is(err, errCenterPattern) || len(got) != 0 {
		t.Fatalf("invalid regex did not produce the pattern error: %+v, %v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := r.quickSearch(ctx, "", "mention", ""); err == nil || len(got) != 0 {
		t.Fatalf("canceled search returned results: %+v, %v", got, err)
	}
}

func TestCollabCenterQuickSearchBasenameVisitsNestedTreeWithPagedRoot(t *testing.T) {
	head, tree, src, blob := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	s := testCenterRepo(func(q api.CodeQuery) api.CodePage {
		switch {
		case q.Kind == "center_revision":
			return api.CodePage{Ref: head, Rows: []api.CodeRow{{Kind: "center_tree", Ref: tree}}}
		case q.Ref == tree && q.Page == 1:
			return api.CodePage{More: true, Rows: []api.CodeRow{{Kind: "center_tree", Label: "src", Ref: src}}}
		case q.Ref == tree:
			return api.CodePage{More: true}
		case q.Ref == src:
			return api.CodePage{Rows: []api.CodeRow{{Kind: "center_blob", Label: "report.go", Ref: blob}}}
		default:
			t.Fatalf("unexpected tree read: %+v", q)
			return api.CodePage{}
		}
	})
	got, err := s.quickPaths(t.Context(), centerRef{Kind: "code"}, "report.go", centerQuickMatcher{text: "report.go"})
	if err != nil || len(got) != 1 || got[0].ref.Path != "src/report.go" || got[0].ref.Version != head {
		t.Fatalf("root pagination crowded out a nested filename match: %+v, %v", got, err)
	}
}

func TestCollabCenterQuickSearchGiteaPullsAndNestedPaths(t *testing.T) {
	const host = "https://gitea.test"
	const repo = "course/project"
	const basePath = "/api/projects/" + centerReadTestProject
	head, tree, src, sub, body := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40)
	var revoked atomic.Bool
	var selecting atomic.Bool
	r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case basePath + "/association":
			if revoked.Load() {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fmt.Fprintf(w, `{"userId":%q,"projectId":%q,"repositoryId":"42","repositoryUrl":%q,"bindingId":"binding"}`,
				centerReadTestUser, centerReadTestProject, host+"/"+repo)
		case "/api/account/gitea":
			fmt.Fprint(w, `{"linked":true,"userName":"dev"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var q api.CodeQuery
		if req.URL.Path != "/api/collab/gitea/read" || json.NewDecoder(req.Body).Decode(&q) != nil ||
			q.Repo != repo || q.Host != host || q.Repository != "42" || q.User != "dev" ||
			!selecting.Load() && (q.Entry != "" || q.Revision != "") || q.Kind != "pull" && q.Number != "" {
			t.Errorf("search text leaked or scope changed: %+v", q)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		out := api.CodePage{Provider: "gitea", Host: host, Repo: repo, Repository: "42", User: "dev", Account: "9"}
		switch q.Kind {
		case "identity":
		case "pull":
			if q.Number != "12" {
				t.Errorf("unexpected numeric lookup %q", q.Number)
			}
			out.Text, out.Head, out.Base = "#12 Pipeline Runner", head, tree
		case "pulls":
			out.Rows = []api.CodeRow{
				{Kind: "pull", Number: "12", Label: "#12 Pipeline Runner"},
				{Kind: "pull", Number: "11", Label: "#11 Stream audit"},
			}
		case "center_revision":
			if selecting.Load() && q.Revision != head {
				t.Errorf("selection followed mutable branch instead of pinned revision: %+v", q)
			}
			out.Ref, out.Rows = head, []api.CodeRow{{Kind: "center_tree", Ref: tree}}
		case "center_tree":
			switch q.Ref {
			case tree:
				out.Rows = []api.CodeRow{{Kind: "center_tree", Label: "src", Ref: src}}
			case src:
				out.Rows = []api.CodeRow{{Kind: "center_tree", Label: "tools", Ref: sub}}
			case sub:
				out.Rows = []api.CodeRow{{Kind: "center_blob", Label: "Report2025.go", Ref: body},
					{Kind: "center_blob", Label: "../unsafe.go", Ref: body}}
			default:
				t.Errorf("tree lookup used an invalid object %q", q.Ref)
			}
		case "center_blob":
			if !selecting.Load() || q.Ref != body {
				t.Errorf("autocomplete read a file body or selected the wrong blob: %+v", q)
			}
			out.Ref, out.Text = body, "selected source\n"
		default:
			t.Errorf("autocomplete fetched unexpected content: %+v", q)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(forge.Close)
	r.local, r.gitea = api.NewClient(forge.URL), host
	for _, tc := range []struct{ kind, query, wantKind, wantPath, wantID string }{
		{"pr", "", "pr", "", "12"},
		{"pr", "#12", "pr", "", "12"},
		{"pr", "ppln rnr", "pr", "", "12"},
		{"pr", `/Stream audit$/`, "pr", "", "11"},
		{"code", "src/tools/Report2025.go", "code", "src/tools/Report2025.go", ""},
		{"folder", "SRC/TOOLS/", "folder", "src/tools", ""},
		{"paths", `/^src\/tools$/`, "folder", "src/tools", ""},
		{"paths", "rpt25", "code", "src/tools/Report2025.go", ""},
	} {
		got, err := r.quickSearch(t.Context(), "", tc.kind, tc.query)
		if err != nil || len(got) == 0 {
			t.Fatalf("%s %q did not find a match: %+v, %v", tc.kind, tc.query, got, err)
		}
		first := got[0]
		if first.Kind != tc.wantKind || first.Path != tc.wantPath || first.ID != tc.wantID ||
			first.Provider != "gitea" || first.Repo != repo || first.Anchor == "" ||
			(tc.wantPath != "" || tc.query == "#12") && first.Version != head ||
			tc.query == "#12" && first.Base != tree {
			t.Fatalf("%s %q returned a different or unpinned reference: %+v", tc.kind, tc.query, got)
		}
		if tc.wantPath != "" {
			selecting.Store(true)
			resolved, err := r.resolve(t.Context(), first, false)
			selecting.Store(false)
			if err != nil || resolved.Ref.Version != head || resolved.Ref.Path != tc.wantPath {
				t.Fatalf("could not select matching %s %q: %+v, %v", tc.wantKind, tc.wantPath, resolved, err)
			}
			if tc.wantKind == "code" && resolved.Body != "selected source\n" ||
				tc.wantKind == "folder" && (len(resolved.Children) != 1 || resolved.Children[0].Path != tc.wantPath+"/Report2025.go") {
				t.Fatalf("resolved a different source/folder: %+v", resolved)
			}
		}
	}
	revoked.Store(true)
	if got, err := r.quickSearch(t.Context(), "", "paths", "src"); err == nil || len(got) != 0 {
		t.Fatalf("revoked association still exposed paths: %+v, %v", got, err)
	}
}

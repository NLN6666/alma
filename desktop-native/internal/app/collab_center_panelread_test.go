package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

const (
	centerReadTestUser    = "11111111-1111-4111-8111-111111111111"
	centerReadTestProject = "22222222-2222-4222-8222-222222222222"
	centerReadTestNode    = "33333333-3333-4333-8333-333333333333"
	centerReadTestParent  = "44444444-4444-4444-8444-444444444444"
	centerReadTestFile    = "55555555-5555-4555-8555-555555555555"
)

func centerPanelTestReader(t *testing.T, panel http.HandlerFunc) centerReader {
	t.Helper()
	srv := panelTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth/providers":
			fmt.Fprint(w, `{}`)
		case "/auth/csrf":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Csrf", Value: "csrf", Secure: true, HttpOnly: true, Path: "/"})
			fmt.Fprint(w, `{"token":"csrf"}`)
		case "/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "__Host-CollabPanel.Session", Value: "session", Secure: true, HttpOnly: true, Path: "/"})
			w.WriteHeader(http.StatusNoContent)
		case "/api/session":
			fmt.Fprintf(w, `{"userId":%q}`, centerReadTestUser)
		default:
			panel(w, r)
		}
	})
	state, err := collab.LoginPassword(t.Context(), srv.URL, "", "alice", "pw", collab.ClientOptions{Transport: srv.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(state.Client.Close)
	return centerReader{client: state.Client, home: centerReadTestProject, user: centerReadTestUser}
}

func TestCollabCenterPanelReadPolicyAndNoHumanFallback(t *testing.T) {
	var human, local atomic.Int32
	r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/api/workspace-agent" {
			human.Add(1)
			fmt.Fprintf(w, `{"projectId":%q,"name":"human-only"}`, centerReadTestProject)
			return
		}
		var q centerWorkspaceRead
		if json.NewDecoder(req.Body).Decode(&q) != nil || q.User != centerReadTestUser || q.Project != centerReadTestProject {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if q.LocalOnly {
			local.Add(1)
		}
		if q.Op == "policy" && q.LocalOnly {
			fmt.Fprint(w, `{"level":"public","localOnly":true}`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
	})
	ctx := t.Context()
	if r.checkProjectAI(ctx, centerReadTestProject) == nil {
		t.Fatal("cloud model passed the panel's local-only decision")
	}
	r.localModel = true
	if err := r.checkProjectAI(ctx, centerReadTestProject); err != nil {
		t.Fatal(err)
	}
	if _, err := r.panelResource(ctx, centerRef{Kind: "project", Project: centerReadTestProject}, true); err == nil {
		t.Fatal("revoked project read unexpectedly succeeded")
	}
	if human.Load() != 0 || local.Load() != 2 {
		t.Fatalf("human requests=%d, local workspace requests=%d", human.Load(), local.Load())
	}
}

func TestCollabCenterPanelReadNodeStatusAndStaleVersion(t *testing.T) {
	var version atomic.Int32
	version.Store(7)
	r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		var q centerWorkspaceRead
		if req.URL.Path != "/api/workspace-agent" || json.NewDecoder(req.Body).Decode(&q) != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch q.Op {
		case "task":
			if q.Task != centerReadTestNode {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fmt.Fprintf(w, `{"projectId":%q,"task":{"id":%q,"title":"Fix drain","state":"InReview","version":"%d","description":"repair the drain"},"comments":[{"body":"Wet floor in hall","attachments":[{"fileId":%q,"name":"notes.txt"}]}]}`, centerReadTestProject, centerReadTestNode, version.Load(), centerReadTestFile)
		case "project":
			fmt.Fprintf(w, `{"projectId":%q,"name":"Lab","nodes":[{"id":%q,"version":"%d"},{"id":%q,"title":"Survey hall","state":"Done","version":"1"}],"effectiveEdges":[{"fromNodeId":%q,"toNodeId":%q,"threshold":"Done"}]}`, centerReadTestProject, centerReadTestNode, version.Load(), centerReadTestParent, centerReadTestParent, centerReadTestNode)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ref := centerRef{Kind: "node", Project: centerReadTestProject, ID: centerReadTestNode, Version: "7", Title: "forged title"}
	got, err := r.panelResource(t.Context(), ref, true)
	if err != nil || got.Title != "Fix drain" || len(got.Children) != 1 || got.Children[0].ID != centerReadTestFile {
		t.Fatalf("unexpected task: %+v %v", got, err)
	}
	for _, want := range []string{"InReview", "repair the drain", "Survey hall", "Wet floor in hall", "notes.txt"} {
		if !strings.Contains(got.Body, want) {
			t.Errorf("missing %q in %q", want, got.Body)
		}
	}
	version.Store(8)
	if _, err := r.panelResource(t.Context(), ref, true); err == nil {
		t.Fatal("old reference silently followed an edited task")
	}
}

func TestCollabCenterPanelReadArchivedNodeCannotBeShared(t *testing.T) {
	projectRoute := "/api/projects/" + centerReadTestProject
	archived := fmt.Sprintf(`{"id":%q,"title":"Archived pump","version":"7","archivedAt":"2026-01-01T00:00:00Z"}`, centerReadTestNode)
	r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/api/snapshot":
			fmt.Fprintf(w, `{"projectId":%q,"name":"Lab","nodes":[%s,{"id":%q,"title":"Active pump","version":"8"}]}`, centerReadTestProject, archived, centerReadTestParent)
		case projectRoute + "/description":
			fmt.Fprint(w, `{"text":"Maintenance"}`)
		case "/api/workspace-agent":
			var q centerWorkspaceRead
			if json.NewDecoder(req.Body).Decode(&q) != nil || q.Op != "task" || q.Task != centerReadTestNode {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprintf(w, `{"projectId":%q,"task":%s}`, centerReadTestProject, archived)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := t.Context()
	p, err := r.panelResource(ctx, centerRef{Kind: "project", Project: centerReadTestProject}, false)
	if err != nil || len(p.Children) != 1 || p.Children[0].ID != centerReadTestParent {
		t.Fatalf("archived task exposed as project child: %+v %v", p.Children, err)
	}
	refs, err := r.panelCatalog(ctx, centerReadTestProject, "node", "pump")
	if err != nil || len(refs) != 1 || refs[0].ID != centerReadTestParent {
		t.Fatalf("archived task exposed by the picker: %+v %v", refs, err)
	}
	if _, err := r.panelResource(ctx, centerRef{Kind: "node", Project: centerReadTestProject, ID: centerReadTestNode, Version: "7"}, true); err == nil {
		t.Fatal("archived task was accepted when opened directly")
	}
}

func TestCollabCenterPanelReadKnowledgeContentAndRemovedEntry(t *testing.T) {
	document := []byte("confirmed: three valves open")
	hash := sha256.Sum256(document)
	var removed atomic.Bool
	r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		var q centerWorkspaceRead
		if req.URL.Path != "/api/workspace-agent" || json.NewDecoder(req.Body).Decode(&q) != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch q.Op {
		case "knowledge":
			if removed.Load() {
				fmt.Fprint(w, `{"items":[]}`)
			} else {
				fmt.Fprintf(w, `{"items":[{"nodeId":%q,"file":{"fileId":%q,"name":"valves.txt","size":%d}}]}`, centerReadTestNode, centerReadTestFile, len(document))
			}
		case "file":
			if q.FileID != centerReadTestFile {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "valves.txt", "size": strconv.Itoa(len(document)), "offset": 0, "bytes": document})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ref := centerRef{Kind: "knowledge", Project: centerReadTestProject, ID: centerReadTestFile, Version: hex.EncodeToString(hash[:])}
	got, err := r.panelResource(t.Context(), ref, true)
	if err != nil || got.Body != string(document) || got.Task != centerReadTestNode || len(got.Data) != 0 {
		t.Fatalf("unexpected knowledge content: %+v %v", got, err)
	}
	stale := ref
	stale.Version = strings.Repeat("1", 64)
	if _, err := r.panelResource(t.Context(), stale, true); err == nil {
		t.Fatal("different file hash accepted")
	}
	removed.Store(true)
	if _, err := r.panelResource(t.Context(), ref, true); err == nil {
		t.Fatal("removed knowledge entry fell back to attachment")
	}
}

func TestCollabCenterPanelReadArchiveSelectionAndTraversal(t *testing.T) {
	pack := func(name, content string) []byte {
		t.Helper()
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	archive := pack("notes/run.txt", "reset three valves")
	out := centerResource{Ref: centerRef{Kind: "file", Title: "notes.zip"}, Title: "notes.zip"}
	root, err := centerPanelZip(t.Context(), out, archive, false)
	if err != nil || len(root.Children) != 1 || root.Children[0].Path != "notes" || root.Children[0].Title != "notes/" {
		t.Fatalf("unexpected folder root: %+v %v", root.Children, err)
	}
	out.Ref.Path = "notes/run.txt"
	leaf, err := centerPanelZip(t.Context(), out, archive, true)
	if err != nil || leaf.Body != "reset three valves" || leaf.Title != "run.txt" {
		t.Fatalf("unexpected archive leaf: %+v %v", leaf, err)
	}
	out.Ref.Path = ""
	if _, err := centerPanelZip(t.Context(), out, pack("../outside.txt", "bad"), true); err == nil {
		t.Fatal("path traversal accepted as a folder member")
	}
	if _, err := centerPanelZip(t.Context(), out, pack(strings.Repeat("d/", 64)+"leaf.txt", "bad"), true); err == nil {
		t.Fatal("over-deep path accepted as a folder member")
	}
	if _, err := centerPanelZip(t.Context(), out, pack(strings.Repeat("🚀", 128)+".txt", "bad"), true); err == nil {
		t.Fatal("overlong UTF-16 segment accepted")
	}
	if _, err := centerPanelZip(t.Context(), out, pack("notes/run.txt", "\x00\x80"), true); err == nil {
		t.Fatal("binary folder content entered the model projection")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := centerPanelZip(canceled, out, archive, false); err == nil {
		t.Fatal("canceled folder read returned a result")
	}
}

func TestCollabCenterPanelReadHumanAttachmentAndBoundScope(t *testing.T) {
	const unbound = "66666666-6666-4666-8666-666666666666"
	binary := []byte{0, 1, 128, 255}
	var downloads atomic.Int32
	r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/api/files/"+centerReadTestFile+"/content" || req.URL.Query().Get("projectId") != centerReadTestProject {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		downloads.Add(1)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="authoritative.bin"`)
		_, _ = w.Write(binary)
	})
	ref := centerRef{Kind: "file", Project: centerReadTestProject, ID: centerReadTestFile, Title: "guess.txt"}
	got, err := r.panelResource(t.Context(), ref, false)
	if err != nil || !bytes.Equal(got.Data, binary) || got.Title != "authoritative.bin" || got.Body != "" {
		t.Fatalf("not the authorized attachment: %+v %v", got, err)
	}
	ref.Project = unbound
	if _, err := r.panelResource(t.Context(), ref, false); err == nil || downloads.Load() != 1 {
		t.Fatal("unbound reference read reached attachment storage")
	}
}

func TestCollabCenterPanelReadCatalogSearchesAuthorizedKnowledgePages(t *testing.T) {
	projectRoute := "/api/projects/" + centerReadTestProject
	r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case projectRoute + "/description":
			fmt.Fprintf(w, `{"attachments":[{"fileId":%q,"name":"Valve Guide.txt"}]}`, centerReadTestFile)
		case projectRoute + "/announcements":
			fmt.Fprint(w, `{"items":[]}`)
		case projectRoute + "/knowledge":
			switch req.URL.Query().Get("before") {
			case "":
				fmt.Fprintf(w, `{"items":[{"file":{"fileId":%q,"name":"Service Log.txt"}}],"nextBefore":%q}`, centerReadTestParent, centerReadTestParent)
			case centerReadTestParent:
				fmt.Fprintf(w, `{"items":[{"file":{"fileId":%q,"name":"Valve Guide.txt"}}]}`, centerReadTestFile)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	for _, kind := range []string{"knowledge", "file"} {
		refs, err := r.panelCatalog(t.Context(), centerReadTestProject, kind, "  VALVE  ")
		if err != nil || len(refs) != 1 || refs[0].ID != centerReadTestFile || refs[0].Kind != kind {
			t.Fatalf("%s catalog did not find a unique matching attachment: %+v %v", kind, refs, err)
		}
	}
}

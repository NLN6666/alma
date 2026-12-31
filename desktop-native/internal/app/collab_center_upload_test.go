package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

const (
	centerUploadTestProject = "26666666-6666-4666-8666-666666666666"
	centerUploadTestTask    = "27777777-7777-4777-8777-777777777777"
	centerUploadTestFile    = "28888888-8888-4888-8888-888888888888"
	centerUploadTestComment = "29999999-9999-4999-8999-999999999999"
)

func centerUploadTestDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func centerUploadTestWrite(t *testing.T, root, rel, body string) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return full
}

func centerUploadTestArchive(t *testing.T, data []byte) map[string]string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string, len(z.File))
	for _, file := range z.File {
		f, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		out[file.Name] = string(b)
	}
	return out
}

func TestCollabCenterUploadPrivatePathsAndSnapshot(t *testing.T) {
	parent := centerUploadTestDir(t)
	root := filepath.Join(parent, "report")
	selected := centerUploadTestWrite(t, root, "nested/approved.md", "previewed bytes")
	centerUploadTestWrite(t, root, "nested/not-selected.pdf", "%PDF")
	centerUploadTestWrite(t, root, ".env", "hidden")
	centerUploadTestWrite(t, root, ".git/config.md", "git private")
	centerUploadTestWrite(t, root, "keys/private.key", "key private")
	centerUploadTestWrite(t, root, "credentials/plain.md", "credential private")
	centerUploadTestWrite(t, root, "nested/archive.zip", "opaque archive")
	groups, skipped, err := centerScanUpload(t.Context(), []string{root})
	if err != nil || skipped != 5 || len(groups) != 1 || len(groups[0].files) != 2 {
		t.Fatalf("unsafe or incomplete scan: %v groups, skipped %d, %v", len(groups), skipped, err)
	}
	centerSortUpload(groups)
	centerUploadTestWrite(t, filepath.Dir(selected), filepath.Base(selected), "new unapproved bytes")
	d := centerUploadDraft{groups: groups, included: [][]bool{{true, false}}}
	plan, err := centerBuildUploadPlan(t.Context(), centerUploadTarget{project: centerUploadTestProject, task: centerUploadTestTask}, "Files", d.approvedFiles())
	if err != nil {
		t.Fatal(err)
	}
	if plan.assets[0].name != "report.zip" {
		t.Fatalf("unexpected attachment name %q", plan.assets[0].name)
	}
	if got := centerUploadTestArchive(t, plan.assets[0].data); !reflect.DeepEqual(got, map[string]string{"nested/approved.md": "previewed bytes"}) {
		t.Fatalf("archive differs from approved preview: %+v", got)
	}
}

func TestCollabCenterUploadRejectsSymlinksAndLinkedAncestors(t *testing.T) {
	parent := centerUploadTestDir(t)
	inside := filepath.Join(parent, "source")
	outside := filepath.Join(parent, "outside")
	centerUploadTestWrite(t, inside, "safe.md", "safe")
	leak := centerUploadTestWrite(t, outside, "leak.md", "must not be shared")
	linkedDir := filepath.Join(inside, "linked-dir")
	linkedFile := filepath.Join(inside, "linked.md")
	if err := os.Symlink(outside, linkedDir); err != nil {
		t.Skipf("symlink creation is not permitted: %v", err)
	}
	if err := os.Symlink(leak, linkedFile); err != nil {
		t.Fatal(err)
	}
	groups, skipped, err := centerScanUpload(t.Context(), []string{inside, linkedDir, linkedFile, filepath.Join(linkedDir, "leak.md")})
	if err != nil || skipped != 5 || len(groups) != 1 || len(groups[0].files) != 1 || groups[0].files[0].name != "safe.md" {
		t.Fatalf("a link was followed: %d groups, skipped %d, %v", len(groups), skipped, err)
	}
}

func TestCollabCenterUploadBoundActiveProjectChoices(t *testing.T) {
	archived := "yesterday"
	team := centerTeam{Projects: []string{"bound", "archive"}, DefaultProject: "bound"}
	choices, target := centerUploadProjects("home", team, []collab.ProjectSummary{
		{ProjectID: "unbound"}, {ProjectID: "home"}, {ProjectID: "archive", ArchivedAt: &archived}, {ProjectID: "bound"},
	})
	if len(choices) != 2 || choices[0].ProjectID != "home" || choices[1].ProjectID != "bound" || target != "bound" {
		t.Fatalf("wrong destination choices: %+v, %q", choices, target)
	}
}

func TestCollabCenterUploadScopedPublicationAndRetry(t *testing.T) {
	const taskPath = "/api/projects/" + centerUploadTestProject + "/tasks/" + centerUploadTestTask
	var mu sync.Mutex
	var uploadBody []byte
	var uploadKey string
	var commandBody []byte
	var uploads, commands int
	r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch req.URL.Path {
		case taskPath:
			fmt.Fprintf(w, `{"projectId":%q,"task":{"id":%q,"version":"17"},"capabilities":{"canComment":true,"canAttachCommentFiles":true}}`, centerUploadTestProject, centerUploadTestTask)
		case "/api/files":
			uploads++
			q := req.URL.Query()
			if req.Method != http.MethodPost || len(q) != 2 || q.Get("projectId") != centerUploadTestProject || q.Get("nodeId") != centerUploadTestTask {
				t.Errorf("upload not scoped to selected task comments: %s %s", req.Method, req.URL)
			}
			f, h, err := req.FormFile("file")
			if err != nil {
				t.Errorf("missing native multipart attachment: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			b, err := io.ReadAll(f)
			f.Close()
			if err != nil || h.Filename != "project.zip" {
				t.Errorf("unsafe or unreadable multipart attachment: %q, %v", h.Filename, err)
			}
			if uploads == 1 {
				uploadBody, uploadKey = b, req.Header.Get("Idempotency-Key")
				w.WriteHeader(http.StatusBadGateway) // Stored, but reply was lost.
				return
			}
			if uploadKey == "" || req.Header.Get("Idempotency-Key") != uploadKey || !bytes.Equal(b, uploadBody) {
				t.Error("retry did not replay the approved upload")
			}
			fmt.Fprintf(w, `{"fileId":%q,"name":"project.zip","size":%d}`, centerUploadTestFile, len(b))
		case "/api/cmd":
			commands++
			b, _ := io.ReadAll(req.Body)
			var q struct {
				Type           string              `json:"type"`
				IdempotencyKey string              `json:"idempotencyKey"`
				Payload        centerUploadComment `json:"payload"`
			}
			if err := json.Unmarshal(b, &q); err != nil || q.Type != "task.comment.add" || !validLinkID.MatchString(q.IdempotencyKey) ||
				q.Payload.ProjectID != centerUploadTestProject || q.Payload.NodeID != centerUploadTestTask || q.Payload.ExpectedVersion != 17 ||
				q.Payload.Body != "Approved files" || !reflect.DeepEqual(q.Payload.AttachmentIDs, []string{centerUploadTestFile}) || !bytes.Contains(b, []byte(`"expectedVersion":"17"`)) {
				t.Errorf("publish did not use exact scoped native command: %s", b)
			}
			if commands == 1 {
				commandBody = b
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if !bytes.Equal(b, commandBody) {
				t.Error("recovery did not use the same comment command and key")
			}
			fmt.Fprintf(w, `{"ok":true,"commandId":%q,"result":{"nodeId":%q,"commentId":%q}}`, centerUploadTestComment, centerUploadTestTask, centerUploadTestComment)
		default:
			http.NotFound(w, req)
		}
	})
	target := centerUploadTarget{project: centerUploadTestProject, task: centerUploadTestTask, version: 17}
	plan, err := centerBuildUploadPlan(t.Context(), target, "Approved files", []centerLocalGroup{
		{name: "project.zip", folder: true, files: []centerLocalFile{{name: "docs/report.md", data: []byte("approved")}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if refs, err := plan.publish(t.Context(), r.client); !errors.Is(err, errCenterUploadRetry) || len(refs) != 0 {
			t.Fatalf("attempt %d created a ref before publication confirmation: %+v, %v", i, refs, err)
		}
	}
	refs, err := plan.publish(t.Context(), r.client)
	mu.Lock()
	defer mu.Unlock()
	digest := sha256.Sum256(uploadBody)
	want := centerRef{Kind: "file", Project: centerUploadTestProject, ID: centerUploadTestFile, Version: hex.EncodeToString(digest[:]), Title: "project.zip"}
	if err != nil || !reflect.DeepEqual(refs, []centerRef{want}) || uploads != 2 || commands != 2 {
		t.Fatalf("unexpected replay result: %+v, %v, %d uploads, %d commands", refs, err, uploads, commands)
	}
	if got := centerUploadTestArchive(t, uploadBody); !reflect.DeepEqual(got, map[string]string{"docs/report.md": "approved"}) {
		t.Fatalf("wire archive lost its relative folder structure: %+v", got)
	}
}

func TestCollabCenterUploadDeniedAndStaleBeforeWrite(t *testing.T) {
	for _, tc := range []struct {
		name    string
		allowed bool
		version int
		want    error
	}{
		{name: "attachment denied", version: 17, want: errCenterUploadDenied},
		{name: "task changed", allowed: true, version: 18, want: errCenterUploadStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet || req.URL.Path != "/api/projects/"+centerUploadTestProject+"/tasks/"+centerUploadTestTask {
					t.Errorf("unexpected write after denial or task change: %s %s", req.Method, req.URL)
					http.NotFound(w, req)
					return
				}
				fmt.Fprintf(w, `{"projectId":%q,"task":{"id":%q,"version":"%d"},"capabilities":{"canComment":true,"canAttachCommentFiles":%t}}`, centerUploadTestProject, centerUploadTestTask, tc.version, tc.allowed)
			})
			target := centerUploadTarget{project: centerUploadTestProject, task: centerUploadTestTask, version: 17}
			plan, err := centerBuildUploadPlan(t.Context(), target, "Approved files", []centerLocalGroup{
				{name: "report.md", files: []centerLocalFile{{name: "report.md", data: []byte("approved")}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if refs, err := plan.publish(t.Context(), r.client); !errors.Is(err, tc.want) || len(refs) != 0 {
				t.Fatalf("unexpected authorization result: %+v, %v", refs, err)
			}
		})
	}
}

func TestCollabCenterUploadRechecksAfterStaging(t *testing.T) {
	var staged bool
	var mu sync.Mutex
	r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch req.URL.Path {
		case "/api/projects/" + centerUploadTestProject + "/tasks/" + centerUploadTestTask:
			version := 17
			if staged {
				version++
			}
			fmt.Fprintf(w, `{"projectId":%q,"task":{"id":%q,"version":"%d"},"capabilities":{"canComment":true,"canAttachCommentFiles":true}}`, centerUploadTestProject, centerUploadTestTask, version)
		case "/api/files":
			staged = true
			fmt.Fprintf(w, `{"fileId":%q,"name":"report.md","size":8}`, centerUploadTestFile)
		default:
			t.Errorf("file was published to a task that changed during staging: %s %s", req.Method, req.URL)
			http.NotFound(w, req)
		}
	})
	target := centerUploadTarget{project: centerUploadTestProject, task: centerUploadTestTask, version: 17}
	plan, err := centerBuildUploadPlan(t.Context(), target, "Approved files", []centerLocalGroup{
		{name: "report.md", files: []centerLocalFile{{name: "report.md", data: []byte("approved")}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	refs, err := plan.publish(t.Context(), r.client)
	mu.Lock()
	defer mu.Unlock()
	if !staged || !errors.Is(err, errCenterUploadStale) || len(refs) != 0 {
		t.Fatalf("staging race was not denied: staged=%v, %+v, %v", staged, refs, err)
	}
}

func TestCollabCenterUploadRemoteUnbindBeforePublication(t *testing.T) {
	const teamID = "31111111-1111-4111-8111-111111111111"
	const generation = "32222222-2222-4222-8222-222222222222"
	const device = "33333333-3333-4333-8333-333333333333"
	const presence = "34444444-4444-4444-8444-444444444444"
	var staged bool
	var mu sync.Mutex
	r := centerPanelTestReader(t, func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch req.URL.Path {
		case "/api/projects/" + centerUploadTestProject + "/tasks/" + centerUploadTestTask:
			fmt.Fprintf(w, `{"projectId":%q,"task":{"id":%q,"version":"17"},"capabilities":{"canComment":true,"canAttachCommentFiles":true}}`, centerUploadTestProject, centerUploadTestTask)
		case "/api/projects/" + centerReadTestProject + "/center":
			var q centerCommand
			if err := json.NewDecoder(req.Body).Decode(&q); err != nil || q.Op != "sync" || q.Team != teamID || q.Generation != generation || q.Presence != presence {
				t.Errorf("incorrect fresh Center sync proof: %+v, %v", q, err)
			}
			projects := []string{centerReadTestProject}
			if !staged {
				projects = append(projects, centerUploadTestProject)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"user": centerReadTestUser, "project": centerReadTestProject, "device": device, "presence": presence,
				"resources": true, "now": "2026-01-01T00:00:00Z", "until": "2026-01-01T00:01:00Z",
				"teams": []centerTeam{{ID: teamID, Generation: generation, Projects: projects}},
			})
		case "/api/files":
			staged = true
			fmt.Fprintf(w, `{"fileId":%q,"name":"report.md","size":8}`, centerUploadTestFile)
		default:
			t.Errorf("unexpected request after remote project unbind: %s %s", req.Method, req.URL)
			http.NotFound(w, req)
		}
	})
	r.team = centerTeam{ID: teamID, Generation: generation, Projects: []string{r.home, centerUploadTestProject}}
	r.proof = centerCommand{User: r.user, Device: device, Presence: presence}
	target := centerUploadTarget{project: centerUploadTestProject, task: centerUploadTestTask, version: 17}
	plan, err := centerBuildUploadPlan(t.Context(), target, "Approved files", []centerLocalGroup{
		{name: "report.md", files: []centerLocalFile{{name: "report.md", data: []byte("approved")}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	plan.checkScope = func(ctx context.Context) error { return r.centerUploadScope(ctx, target.project) }
	refs, err := plan.publish(t.Context(), r.client)
	mu.Lock()
	defer mu.Unlock()
	if !staged || !errors.Is(err, errCenterUploadDenied) || len(refs) != 0 {
		t.Fatalf("fresh binding guard did not stop publication: staged=%v, %+v, %v", staged, refs, err)
	}
}

//go:build !js

package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func writeTestMCPFile(t *testing.T, dir, panelURL, user, project, token string) string {
	t.Helper()
	path := filepath.Join(dir, "mcp.json")
	data, _ := json.Marshal([]map[string]any{{
		"panel":   panelURL,
		"user":    user,
		"project": project,
		"token":   token,
	}})
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatalf("write mcp file: %v", err)
	}
	return path
}

func TestCollabAvatarRunnerGatesAndIdentitySwitch(t *testing.T) {
	tmp := t.TempDir()
	var modelCalls atomic.Int32
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		w.WriteHeader(500)
	}))
	defer modelSrv.Close()

	const projectID = "11111111-1111-4111-8111-111111111111"
	const taskID = "22222222-2222-4222-8222-222222222222"
	const userID = "70000000-0000-4000-8000-000000000001"
	var whoamiUser atomic.Value
	whoamiUser.Store(userID)
	var execEnabled atomic.Bool
	execEnabled.Store(false)
	var taskState atomic.Value
	taskState.Store("Locked")

	panelSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		reply := func(v any) {
			b, _ := json.Marshal(v)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": 1,
				"result": map[string]any{
					"isError": false,
					"content": []map[string]string{{"type": "text", "text": string(b)}},
				},
			})
		}
		execID := userID
		branch := "main"
		switch req.Params.Name {
		case "whoami":
			reply(map[string]any{
				"userId": whoamiUser.Load().(string),
				"token":  map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{projectID}},
			})
		case "get_delivery_policy":
			reply(map[string]any{
				"schemaVersion":    1,
				"projectId":        projectID,
				"taskId":           taskID,
				"taskVersion":      "1",
				"assignmentVersion": "0",
				"deliverable":      "PullRequest",
				"executionEnabled": execEnabled.Load(),
				"policy": map[string]any{
					"mode":              "Agent",
					"policyVersion":     "1",
					"assignmentVersion": "0",
					"executorMemberId":  execID,
					"deliverable":       "PullRequest",
					"timing":            "ChecksPassed",
					"allowedActions":    []string{"read_context", "call_model", "edit_local", "run_tests"},
					"targetBranch":      branch,
					"checkMode":         "Required",
					"requiredChecks":    []string{"ci/test"},
				},
			})
		case "get_task_execution":
			reply(map[string]any{
				"schemaVersion":         1,
				"projectId":             projectID,
				"taskId":                taskID,
				"taskVersion":           "1",
				"taskState":             taskState.Load().(string),
				"currentExecutionCycle": "0",
				"execution":             nil,
				"pulls":                 []any{},
				"serverTime":            time.Now().UTC().Format(time.RFC3339),
			})
		}
	}))
	defer panelSrv.Close()

	// Convert http URL to valid panel format (callMCP uses ag.Panel + "mcp").
	panelURL := panelSrv.URL + "/"
	id := linkIdentity{User: userID, Project: projectID, Task: taskID}
	mcpFile := writeTestMCPFile(t, tmp, panelURL, userID, projectID, "cpat_test_secret_123456789012345678901234567890123")

	grantPath := filepath.Join(tmp, "grant.json")
	g := defaultAvatarGrant(panelURL, id, "dev-1")
	g.Status = "Active"
	g.WorkspaceRootID = "root-1"
	g.WorkspaceRootPath = tmp
	g.PreauthorizedActions["read_context"] = true
	g.PreauthorizedActions["call_model"] = true
	if err := saveAvatarGrant(grantPath, g); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(modelSrv.URL)
	runner := &avatarRunner{
		StoreDir:     tmp,
		DeviceID:     "dev-1",
		MCPFile:      mcpFile,
		HTTPClient:   panelSrv.Client(),
		TrustChecker: func(string) bool { return true },
		ProviderLookup: func(context.Context, string) (api.ProvConfig, bool) {
			return api.ProvConfig{ID: "p1", Type: "openai", BaseURL: modelSrv.URL, Models: []string{"mock"}}, true
		},
	}
	_ = u

	// Case 1: ExecutionEnabled=false -> EXECUTION_DISABLED, 0 model calls.
	s1, err := runner.ReconcileAndStep(context.Background(), panelURL, id, grantPath)
	if err != nil || s1.Blocked != "EXECUTION_DISABLED" || modelCalls.Load() != 0 {
		t.Fatalf("case 1 failed: s=%+v err=%v calls=%d", s1, err, modelCalls.Load())
	}

	// Case 2: Locked task -> WaitingAuthorization, 0 model calls.
	execEnabled.Store(true)
	s2, err := runner.ReconcileAndStep(context.Background(), panelURL, id, grantPath)
	if err != nil || s2.Blocked != "task_locked" || modelCalls.Load() != 0 {
		t.Fatalf("case 2 failed: s=%+v err=%v calls=%d", s2, err, modelCalls.Load())
	}

	// Case 3: Identity switched -> stops immediately with identity_changed, 0 model calls.
	whoamiUser.Store("99999999-9999-4999-8999-999999999999")
	s3, err := runner.ReconcileAndStep(context.Background(), panelURL, id, grantPath)
	if err != nil || s3.Blocked != "identity_changed" || !s3.Stopped || modelCalls.Load() != 0 {
		t.Fatalf("case 3 failed: s=%+v err=%v calls=%d", s3, err, modelCalls.Load())
	}
}

func TestCollabAvatarIsolatedWorktreeAndSnapshotInvalidation(t *testing.T) {
	tmp := t.TempDir()
	primary := filepath.Join(tmp, "primary")
	wt := filepath.Join(tmp, "wt-c1")
	if err := os.MkdirAll(primary, 0700); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, primary, "init", "-b", "main")
	runGitTest(t, primary, "config", "user.name", "Tester")
	runGitTest(t, primary, "config", "user.email", "tester@example.invalid")
	if err := os.WriteFile(filepath.Join(primary, "app.txt"), []byte("v1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, primary, "add", "app.txt")
	runGitTest(t, primary, "commit", "-m", "init")
	baseSHA := runGitTest(t, primary, "rev-parse", "HEAD")

	// Member's dirty uncommitted edit in primary checkout MUST remain untouched.
	dirtyContent := "member-local-dirty-edit\n"
	if err := os.WriteFile(filepath.Join(primary, "app.txt"), []byte(dirtyContent), 0644); err != nil {
		t.Fatal(err)
	}

	gc := &avatarGitClient{cred: &avatarGitCred{Host: "https://gitea.local", User: "dev", Token: "tok"}}
	if err := gc.EnsureIsolatedWorktree(context.Background(), primary, wt, "alma/ad-test-c1", baseSHA); err != nil {
		t.Fatalf("create worktree: %v", err)
	}

	// Verify primary dirty file was NOT touched and worktree started clean at baseSHA.
	gotPrimary, _ := os.ReadFile(filepath.Join(primary, "app.txt"))
	if string(gotPrimary) != dirtyContent {
		t.Fatalf("primary dirty file corrupted: %q", string(gotPrimary))
	}
	gotWT, _ := os.ReadFile(filepath.Join(wt, "app.txt"))
	if strings.ReplaceAll(string(gotWT), "\r\n", "\n") != "v1\n" {
		t.Fatalf("worktree did not start from clean baseSHA: %q", string(gotWT))
	}

	// Compute snapshot, mutate file, verify snapshot digest changes (invalidating prior test result).
	s1, err := workSnapshot(context.Background(), wt)
	if err != nil {
		t.Fatalf("snapshot 1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wt, "app.txt"), []byte("v2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	s2, err := workSnapshot(context.Background(), wt)
	if err != nil {
		t.Fatalf("snapshot 2: %v", err)
	}
	if s1.Digest == s2.Digest {
		t.Fatal("snapshot digest failed to change after modifying worktree")
	}

	// Verify writablePaths rejects traversal and .git paths.
	if _, err := validateAvatarWritablePaths("../escape.txt"); err == nil {
		t.Fatal("expected traversal path rejection")
	}
	if _, err := validateAvatarWritablePaths(".git/config"); err == nil {
		t.Fatal("expected .git path rejection")
	}
}

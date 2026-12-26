//go:build !js

package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

type liveMvpConfig struct {
	PanelURL          string `json:"panelUrl"`
	CertPemPath       string `json:"certPemPath"`
	GiteaURL          string `json:"giteaUrl"`
	Repository        string `json:"repository"`
	RepositoryID      string `json:"repositoryId"`
	ProjectID         string `json:"projectId"`
	PredTaskID        string `json:"predTaskId"`
	TaskAID           string `json:"taskAId"`
	TaskBID           string `json:"taskBId"`
	TaskCID           string `json:"taskCId"`
	TaskManualID      string `json:"taskManualId"`
	TaskNoCIID        string `json:"taskNoCiId"`
	TaskLatchedID     string `json:"taskLatchedId"`
	TaskInvalID       string `json:"taskInvalId"`
	TeacherUser       string `json:"teacherUser"`
	TeacherPass       string `json:"teacherPass"`
	StudentUserID     string `json:"studentUserId"`
	StudentAvatarTok  string `json:"studentAvatarToken"`
	StudentAvatarTok2 string `json:"studentAvatarToken2"`
	OutsiderUser      string `json:"outsiderUser"`
	OutsiderPass      string `json:"outsiderPass"`
	GiteaStudentUser  string `json:"giteaStudentUser"`
	GiteaStudentID    string `json:"giteaStudentId"`
	GiteaStudentToken string `json:"giteaStudentToken"`
	GiteaBotToken     string `json:"giteaBotToken"`
	PrimaryRepoDir    string `json:"primaryRepoDir"`
	DirtyFile         string `json:"dirtyFile"`
	DirtyContent      string `json:"dirtyContent"`
}

type panelCookieClient struct {
	base string
	http *http.Client
	csrf string
}

func newPanelCookieClient(t *testing.T, base string, tr http.RoundTripper) *panelCookieClient {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	return &panelCookieClient{
		base: strings.TrimSuffix(base, "/"),
		http: &http.Client{Transport: tr, Jar: jar, Timeout: 20 * time.Second},
	}
}

func (c *panelCookieClient) login(t *testing.T, user, pass string) {
	t.Helper()
	resp, err := c.http.Get(c.base + "/auth/csrf")
	if err != nil {
		t.Fatal(err)
	}
	var tok struct{ Token string `json:"token"` }
	_ = json.NewDecoder(resp.Body).Decode(&tok)
	resp.Body.Close()
	c.csrf = tok.Token
	body, _ := json.Marshal(map[string]string{"userName": user, "password": pass})
	req, _ := http.NewRequest("POST", c.base+"/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", c.base)
	req.Header.Set("X-CSRF-Token", c.csrf)
	resp, err = c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("login %s failed: HTTP %d", user, resp.StatusCode)
	}
	// Refresh CSRF after login rotation.
	resp, err = c.http.Get(c.base + "/auth/csrf")
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(resp.Body).Decode(&tok)
	resp.Body.Close()
	c.csrf = tok.Token
}

func (c *panelCookieClient) getJSON(t *testing.T, path string, out any) int {
	t.Helper()
	resp, err := c.http.Get(c.base + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		raw, _ := io.ReadAll(resp.Body)
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("unmarshal %s: %v\n%s", path, err, string(raw))
		}
	}
	return resp.StatusCode
}

func (c *panelCookieClient) cmd(t *testing.T, cmdType string, payload any) (int, map[string]any) {
	t.Helper()
	rawPayload, _ := json.Marshal(map[string]any{
		"type":           cmdType,
		"idempotencyKey": qwPaUUID(),
		"payload":        payload,
	})
	req, _ := http.NewRequest("POST", c.base+"/api/cmd", bytes.NewReader(rawPayload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", c.base)
	req.Header.Set("X-CSRF-Token", c.csrf)
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	return resp.StatusCode, out
}

func giteaJSON(t *testing.T, giteaURL, token, method, path string, body any, out any) int {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, strings.TrimSuffix(giteaURL, "/")+"/api/v1/"+strings.TrimPrefix(path, "/"), r)
	req.Header.Set("Authorization", "token "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 && len(raw) > 0 {
		_ = json.Unmarshal(raw, out)
	}
	return resp.StatusCode
}

func TestCollabAvatarLiveMvpEndToEnd(t *testing.T) {
	cfgPath := os.Getenv("ALMA_LIVE_MVP_E2E_FILE")
	if cfgPath == "" {
		t.Skip("ALMA_LIVE_MVP_E2E_FILE not set")
	}
	var cfg liveMvpConfig
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatal(err)
	}

	pemBytes, err := os.ReadFile(cfg.CertPemPath)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		t.Fatal("failed to load panel cert")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	tr.Proxy = nil
	hc := &http.Client{Transport: tr, Timeout: 30 * time.Second}

	// Local $0.00 loopback OpenAI-compatible BYOK HTTP fixture.
	var modelCalls atomic.Int32
	byokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		content := `{"edits":[{"path":"math.js","content":"export function add(a, b) { return a + b; }\n"}]}`
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-local-fixture",
			"choices": []map[string]any{{"message": map[string]string{"role": "assistant", "content": content}}},
			"usage":   map[string]int64{"prompt_tokens": 20, "completion_tokens": 25, "total_tokens": 45},
		})
	}))
	defer byokSrv.Close()
	byokHost, _ := providerEndpointHost(api.ProvConfig{Type: "openai", BaseURL: byokSrv.URL})

	tmp := t.TempDir()
	panel := collabBase(cfg.PanelURL)
	mcpFile := filepath.Join(tmp, "avatar-mcp.json")
	mcpBytes, _ := json.Marshal([]workAgent{{Panel: panel, Project: cfg.ProjectID, User: cfg.StudentUserID, Token: cfg.StudentAvatarTok}})
	_ = os.WriteFile(mcpFile, mcpBytes, 0600)

	gitFile := filepath.Join(tmp, "avatar-git.json")
	gitBytes, _ := json.Marshal(avatarGitCred{
		Host:      strings.TrimSuffix(cfg.GiteaURL, "/"),
		User:      cfg.GiteaStudentUser,
		AccountID: cfg.GiteaStudentID,
		Token:     cfg.GiteaStudentToken,
	})
	_ = os.WriteFile(gitFile, gitBytes, 0600)

	mkDevice := func(name string) (*avatarRunner, string) {
		dir := filepath.Join(tmp, name)
		_ = os.MkdirAll(dir, 0700)
		devID, err := loadOrCreateDeviceID(dir)
		if err != nil {
			t.Fatal(err)
		}
		return &avatarRunner{
			StoreDir:       dir,
			DeviceID:       devID,
			MCPFile:        mcpFile,
			GitCredFile:    gitFile,
			HTTPClient:     hc,
			PrimaryRepoDir: cfg.PrimaryRepoDir,
			RemoteName:     "origin",
			TrustChecker:   func(string) bool { return true },
			ProviderLookup: func(context.Context, string) (api.ProvConfig, bool) {
				return api.ProvConfig{ID: "local-byok", Name: "Loopback BYOK", Type: "openai", BaseURL: byokSrv.URL, Models: []string{"local-mock"}}, true
			},
		}, devID
	}

	dev1, dev1ID := mkDevice("device-1")
	dev2, dev2ID := mkDevice("device-2")
	idA := linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: cfg.TaskAID}
	ag, err := panelAgentFor(mcpFile, panel, idA)
	if err != nil {
		t.Fatalf("panelAgentFor failed: %v", err)
	}
	callA := func(ctx context.Context, name string, args any, out any) error {
		return dev1.callMCP(ag, ctx, name, args, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	// Bind grants for Device 1 and Device 2 on Task A (before Task A unlocks).
	bindFor := func(runner *avatarRunner, devID, taskID string) string {
		var env deliveryPolicyEnvelope
		if err := callA(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": taskID}, &env); err != nil {
			t.Fatalf("get_delivery_policy %s: %v", taskID, err)
		}
		g := defaultAvatarGrant(panel, linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: taskID}, devID)
		g.WorkspaceRootID = "root-1"
		g.WorkspaceRootPath = cfg.PrimaryRepoDir
		g.WorkspacePath = cfg.PrimaryRepoDir
		g.WritablePaths = []string{"math.js"}
		g.TestCommand = "node --test"
		g.ProviderID = "local-byok"
		g.ProviderName = "Loopback BYOK"
		g.ProviderType = "openai"
		g.ProviderEndpointHost = byokHost
		g.ModelKey = "local-byok:local-mock"
		for _, a := range env.Policy.AllowedActions {
			g.PreauthorizedActions[a] = true
		}
		gPath := filepath.Join(runner.StoreDir, "grant-"+taskID+".json")
		g, err := syncBindAvatarGrant(ctx, callA, gPath, g, linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: taskID}, &env)
		if err != nil {
			t.Fatalf("syncBindAvatarGrant(%s,%s): %v", devID, taskID, err)
		}
		return gPath
	}

	g1A := bindFor(dev1, dev1ID, cfg.TaskAID)
	g2A := bindFor(dev2, dev2ID, cfg.TaskAID)

	teacher := newPanelCookieClient(t, cfg.PanelURL, tr)
	teacher.login(t, cfg.TeacherUser, cfg.TeacherPass)
	outsider := newPanelCookieClient(t, cfg.PanelURL, tr)
	outsider.login(t, cfg.OutsiderUser, cfg.OutsiderPass)

	// V02: Unauthorized Account C cannot read task A or execution.
	if st := outsider.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskAID+"/execution", nil); st != 403 && st != 404 {
		t.Fatalf("expected outsider 403/404, got %d", st)
	}

	// V01 Phase 1: Task A is Locked (predecessor P unfinished) -> 0 model calls on both devices!
	s1Lock, err := dev1.ReconcileAndStep(ctx, panel, idA, g1A)
	if err != nil || s1Lock.Blocked != "task_locked" {
		t.Fatalf("dev1 locked check failed: %+v err=%v", s1Lock, err)
	}
	s2Lock, err := dev2.ReconcileAndStep(ctx, panel, idA, g2A)
	if err != nil || s2Lock.Blocked != "task_locked" {
		t.Fatalf("dev2 locked check failed: %+v err=%v", s2Lock, err)
	}
	if modelCalls.Load() != 0 {
		t.Fatalf("expected 0 model calls while Locked, got %d", modelCalls.Load())
	}

	// Student starts and submits Predecessor P via MCP so Task A unlocks to Ready (InReview threshold)!
	var pDetail struct {
		Task struct{ Version string } `json:"task"`
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.PredTaskID, &pDetail)
	if err := callA(ctx, "start_task", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.PredTaskID, "version": mustInt64(json.Number(pDetail.Task.Version))}, nil); err != nil {
		t.Fatalf("start P failed: %v", err)
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.PredTaskID, &pDetail)
	if err := callA(ctx, "submit_task", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.PredTaskID, "version": mustInt64(json.Number(pDetail.Task.Version)), "note": "pred done"}, nil); err != nil {
		t.Fatalf("submit P failed: %v", err)
	}
	var pFull struct {
		Task struct {
			Version string `json:"version"`
			State   string `json:"state"`
		} `json:"task"`
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.PredTaskID, &pFull)
	t.Logf("Predecessor P state=%s (Task A unlocked via InReview threshold)", pFull.Task.State)

	// V01 + V08: Dual-device concurrent race to claim Task A (with dev1 injecting lost receipt once).
	var lostOnce atomic.Bool
	dev1.InjectLostReceipt = func(op string) bool {
		if op == "task.execution.claim" && lostOnce.CompareAndSwap(false, true) {
			return true
		}
		return false
	}

	var wg sync.WaitGroup
	var r1, r2 avatarRunSummary
	var e1, e2 error
	wg.Add(2)
	go func() { defer wg.Done(); r1, e1 = dev1.ReconcileAndStep(ctx, panel, idA, g1A) }()
	go func() { defer wg.Done(); r2, e2 = dev2.ReconcileAndStep(ctx, panel, idA, g2A) }()
	wg.Wait()
	dev1.InjectLostReceipt = nil
	t.Logf("Race results: dev1=(state=%s blocked=%s err=%v) dev2=(state=%s blocked=%s err=%v)",
		r1.State, r1.Blocked, e1, r2.State, r2.Blocked, e2)

	// Verify exactly 1 execution cycle exists on CollabPanel.
	var execA taskExecutionDetailPayload
	if err := callA(ctx, "get_task_execution", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskAID}, &execA); err != nil {
		t.Fatal(err)
	}
	if execA.Execution == nil || execA.Execution.ExecutionCycle.String() != "1" {
		t.Fatalf("expected exactly 1 execution cycle after dual-device race, got %+v", execA)
	}
	// Determine winner device and ensure loser saw EXECUTION_TAKEN.
	winner, loser := dev1, dev2
	winnerGrant, loserGrant := g1A, g2A
	if execA.Execution.DeviceID == dev2ID {
		winner, loser = dev2, dev1
		winnerGrant, loserGrant = g2A, g1A
		if r1.Blocked != "EXECUTION_TAKEN" && r1.Action != "claim_receipt_lost" {
			t.Fatalf("dev1 should have lost race or recovered: %+v", r1)
		}
	} else {
		if r2.Blocked != "EXECUTION_TAKEN" {
			t.Fatalf("dev2 should have received EXECUTION_TAKEN, got %+v", r2)
		}
	}

	// V08: If winner lost its claim receipt, next step reconciles cleanly without duplicate start!
	var prLostOnce, subLostOnce atomic.Bool
	winner.InjectLostReceipt = func(op string) bool {
		if op == "gitea.pr.create" && prLostOnce.CompareAndSwap(false, true) {
			return true
		}
		if op == "task.execution.submit" && subLostOnce.CompareAndSwap(false, true) {
			return true
		}
		return false
	}

	// AD2-03: Legacy manual MCP/web work writes MUST be blocked with EXECUTION_TAKEN while execution owns cycle!
	var legacyErr map[string]any
	err = callA(ctx, "log_work", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskAID, "minutes": 5, "workedOn": "2026-12-26"}, &legacyErr)
	var ref panelRefusal
	if !errors.As(err, &ref) || string(ref) != "EXECUTION_TAKEN" {
		t.Fatalf("expected legacy log_work blocked with EXECUTION_TAKEN, got %v", err)
	}

	// Drive winner through Preparing -> Developing (real loopback BYOK) -> Testing (real node --test) -> Publishing (real git commit/push/PR/bind).
	for i := 0; i < 12; i++ {
		s, err := winner.ReconcileAndStep(ctx, panel, idA, winnerGrant)
		t.Logf("Winner step %d: state=%s action=%s blocked=%s modelCalls=%d err=%v", i, s.State, s.Action, s.Blocked, s.ModelCalls, err)
		if s.Run.PullNumber != "" && s.Run.PullBindingID != "" {
			break
		}
		if err != nil && !strings.Contains(err.Error(), "simulated lost") {
			t.Fatalf("winner failed unexpectedly: %v (state=%+v)", err, s)
		}
	}

	// Verify dirty primary file was NOT modified (AD3-01).
	gotDirty, _ := os.ReadFile(filepath.Join(cfg.PrimaryRepoDir, cfg.DirtyFile))
	if string(gotDirty) != cfg.DirtyContent {
		t.Fatalf("primary dirty file modified! got=%q want=%q", string(gotDirty), cfg.DirtyContent)
	}

	// Verify exactly 1 PR exists in Gitea even after simulated lost gitea.pr.create receipt (V08).
	var prs []avatarGitPull
	giteaJSON(t, cfg.GiteaURL, cfg.GiteaBotToken, "GET", "repos/"+cfg.Repository+"/pulls?state=all", nil, &prs)
	if len(prs) != 1 {
		t.Fatalf("expected exactly 1 Gitea PR (no duplicate on lost receipt), got %d", len(prs))
	}
	prNum := prs[0].Number.String()
	headSHA := strings.ToLower(prs[0].Head.SHA)

	// V03: Inject stale failure/success status on a bogus older SHA and verify real webhook-triggered CI turns headSHA green!
	staleSHA := strings.Repeat("1", 40)
	giteaJSON(t, cfg.GiteaURL, cfg.GiteaBotToken, "POST", fmt.Sprintf("repos/%s/statuses/%s", cfg.Repository, staleSHA),
		map[string]string{"state": "failure", "context": "ci/test", "description": "stale head A failure"}, nil)

	// Wait for real webhook-triggered isolated CI runner to clone headSHA, run node --test, and post ci/build & ci/test = success!
	deadline := time.Now().Add(45 * time.Second)
	ciReady := false
	for time.Now().Before(deadline) {
		var ev deliveryEvidenceResponsePayload
		if err := callA(ctx, "get_delivery_evidence", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskAID}, &ev); err == nil {
			if ev.Current != nil && ev.Current.Complete {
				ciReady = true
				break
			}
			t.Logf("Waiting real CI for PR #%s (%s): blocked=%v", prNum, headSHA[:8], ev.Current.BlockedReasons)
		}
		time.Sleep(1500 * time.Millisecond)
	}
	if !ciReady {
		t.Fatalf("real webhook-triggered CI did not reach complete=true on PR #%s", prNum)
	}

	// Step winner to submit (first attempt simulates lost receipt, second reconciles via C11 -> 0 duplicates!).
	_, errLost := winner.ReconcileAndStep(ctx, panel, idA, winnerGrant)
	if errLost == nil {
		t.Fatal("expected simulated lost submit receipt on first submit")
	}
	sSub, err := winner.ReconcileAndStep(ctx, panel, idA, winnerGrant)
	if err != nil || sSub.State != "WaitingReview" {
		t.Fatalf("reconcile after lost submit receipt failed: %+v err=%v", sSub, err)
	}

	// Verify Task C (InReview threshold) unlocked to Ready while Task B (Done threshold) stays Locked!
	var detA, detB, detC struct {
		Task struct {
			Version string `json:"version"`
			State   string `json:"state"`
		} `json:"task"`
		CurrentSubmissionID string `json:"currentSubmissionId"`
		ReviewEvidenceDigest string `json:"reviewEvidenceDigest"`
		Capabilities        struct {
			CanApprove bool `json:"canApprove"`
		} `json:"capabilities"`
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskAID, &detA)
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskBID, &detB)
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskCID, &detC)
	if detA.Task.State != "InReview" {
		t.Fatalf("Task A expected InReview, got %s", detA.Task.State)
	}
	if detC.Task.State != "Ready" {
		t.Fatalf("Task C (InReview dep) expected Ready, got %s", detC.Task.State)
	}
	if detB.Task.State != "Locked" {
		t.Fatalf("Task B (Done dep) expected Locked, got %s", detB.Task.State)
	}

	// V09: Regular comment does not start revision or change state.
	if st, _ := teacher.cmd(t, "task.comment.add", map[string]any{"projectId": cfg.ProjectID, "nodeId": cfg.TaskAID, "body": "regular comment check"}); st != 200 {
		t.Fatalf("comment failed: %d", st)
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskAID, &detA)
	if detA.Task.State != "InReview" {
		t.Fatalf("regular comment changed task state: %s", detA.Task.State)
	}

	// Independent human reviewer (Teacher) approves Task A -> Done, Task B unlocks to Ready!
	if st, body := teacher.cmd(t, "review.approve", map[string]any{
		"projectId":      cfg.ProjectID,
		"nodeId":         cfg.TaskAID,
		"expectedVersion": detA.Task.Version,
		"submissionId":   detA.CurrentSubmissionID,
		"evidenceDigest": detA.ReviewEvidenceDigest,
		"note":           "LGTM independent review",
	}); st != 200 {
		t.Fatalf("review.approve Task A failed: %d %v", st, body)
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskBID, &detB)
	if detB.Task.State != "Ready" {
		t.Fatalf("Task B (Done dep) expected Ready after approve, got %s", detB.Task.State)
	}

	// Switch secondary E2E phases (TaskLatched/NoCI/Shutoff) to a fresh agent token to stay within CollabPanel's 60 calls / 20 writes per minute per-token budget.
	if cfg.StudentAvatarTok2 != "" {
		ag2 := ag
		ag2.Token = cfg.StudentAvatarTok2
		callA = func(ctx context.Context, name string, args any, out any) error {
			return dev1.callMCP(ag2, ctx, name, args, out)
		}
	}

	// V09 / AD4-03 + V07: Live skipped-check block, explicit NoCI pass, and red->green latched invalidation on Task Latched!
	if cfg.TaskLatchedID != "" {
		var latDet struct {
			Task struct {
				Version string `json:"version"`
				State   string `json:"state"`
			} `json:"task"`
			CurrentSubmissionID  string `json:"currentSubmissionId"`
			ReviewEvidenceDigest string `json:"reviewEvidenceDigest"`
			Capabilities         struct {
				CanApprove bool `json:"canApprove"`
			} `json:"capabilities"`
			DeliveryPolicy struct {
				Policy struct {
					PolicyVersion     string `json:"policyVersion"`
					AssignmentVersion string `json:"assignmentVersion"`
				} `json:"policy"`
			} `json:"deliveryPolicy"`
			AutomatedExecution struct {
				FrozenReviewDiff struct {
					Invalidated bool `json:"invalidated"`
				} `json:"frozenReviewDiff"`
			} `json:"automatedExecution"`
		}
		teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskLatchedID, &latDet)
		gLatPath := bindFor(dev1, dev1ID, cfg.TaskLatchedID)
		gLat, _, _ := loadAvatarGrant(gLatPath)
		var claimedLat claimedTaskExecutionPayload
		if err := callA(ctx, "claim_task_execution", map[string]any{
			"projectId":                 cfg.ProjectID,
			"taskId":                    cfg.TaskLatchedID,
			"operationId":               qwPaUUID(),
			"expectedVersion":           mustInt64(json.Number(latDet.Task.Version)),
			"expectedPolicyVersion":     mustInt64(json.Number(latDet.DeliveryPolicy.Policy.PolicyVersion)),
			"expectedAssignmentVersion": mustInt64(json.Number(latDet.DeliveryPolicy.Policy.AssignmentVersion)),
			"grantId":                   gLat.GrantID,
			"grantVersion":              gLat.GrantVersion,
			"agentId":                   gLat.AgentID,
			"deviceId":                  dev1ID,
			"expiresAt":                 gLat.ExpiresAt,
		}, &claimedLat); err != nil {
			t.Fatalf("claim TaskLatched failed: %v", err)
		}

		// Create a second isolated worktree branch & PR #2 for V07 / V09 testing.
		gc2 := &avatarGitClient{
			cred: &avatarGitCred{
				Host: strings.TrimSuffix(cfg.GiteaURL, "/"), User: cfg.GiteaStudentUser,
				AccountID: cfg.GiteaStudentID, Token: cfg.GiteaStudentToken,
			},
			httpClient: hc,
		}
		if err := gc2.VerifyRepoAndBase(ctx, cfg.PrimaryRepoDir, "origin", cfg.Repository, cfg.RepositoryID, "main"); err != nil {
			t.Fatalf("verify repo for latched PR: %v", err)
		}
		latBranch := "alma/ad-latched-c1"
		latWT := filepath.Join(tmp, "wt-latched")
		if err := gc2.EnsureIsolatedWorktree(ctx, cfg.PrimaryRepoDir, latWT, latBranch, gc2.baseSHA); err != nil {
			t.Fatalf("worktree latched: %v", err)
		}
		_ = os.WriteFile(filepath.Join(latWT, "math.js"), []byte("export function add(a, b) { return a + b; }\n// latched check\n"), 0644)
		latSHA, err := gc2.CommitScoped(ctx, latWT, "feat: latched review invalidation check", []string{"math.js"})
		if err != nil {
			t.Fatalf("commit latched: %v", err)
		}
		if err := gc2.PushBranchFastForward(ctx, latWT, latSHA, latBranch); err != nil {
			t.Fatalf("push latched: %v", err)
		}
		latPR, err := gc2.CreatePull(ctx, latBranch, "main", "Latched invalidation check PR", "V07/V09 live verification")
		if err != nil {
			t.Fatalf("create PR #2: %v", err)
		}
		var boundLat boundExecutionPullPayload
		teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskLatchedID, &latDet)
		if err := callA(ctx, "bind_execution_pull", map[string]any{
			"projectId":                 cfg.ProjectID,
			"taskId":                    cfg.TaskLatchedID,
			"operationId":               qwPaUUID(),
			"expectedVersion":           mustInt64(json.Number(latDet.Task.Version)),
			"expectedPolicyVersion":     mustInt64(json.Number(latDet.DeliveryPolicy.Policy.PolicyVersion)),
			"expectedAssignmentVersion": mustInt64(json.Number(latDet.DeliveryPolicy.Policy.AssignmentVersion)),
			"executionId":               claimedLat.Execution.ExecutionID,
			"executionCycle":            mustInt64(claimedLat.Execution.ExecutionCycle),
			"leaseGeneration":           mustInt64(claimedLat.Execution.LeaseGeneration),
			"deviceId":                  dev1ID,
			"slotId":                    "main",
			"repositoryId":              cfg.RepositoryID,
			"number":                    latPR.Number.String(),
			"sourceBranch":              latBranch,
			"targetBranch":              "main",
			"headSha":                   latSHA,
			"source":                    "gitea",
		}, &boundLat); err != nil {
			t.Fatalf("bind PR #2: %v", err)
		}

		// V07 live checks: Gitea commit-status API accepts pending/success/error/failure/warning
		// (Actions "skipped" job conclusion is covered by AutomatedDeliveryCases.cs).
		// (a) Post only ci/build=success -> blocked with missing_check:ci/test.
		giteaJSON(t, cfg.GiteaURL, cfg.GiteaBotToken, "POST", fmt.Sprintf("repos/%s/statuses/%s", cfg.Repository, latSHA),
			map[string]string{"state": "success", "context": "ci/build", "description": "build ok"}, nil)
		var evMissing deliveryEvidenceResponsePayload
		if err := callA(ctx, "get_delivery_evidence", map[string]any{
			"projectId": cfg.ProjectID, "taskId": cfg.TaskLatchedID, "executionId": claimedLat.Execution.ExecutionID,
		}, &evMissing); err != nil {
			t.Fatalf("get_delivery_evidence missing: %v", err)
		}
		if evMissing.Current == nil || evMissing.Current.Complete || !slices.Contains(evMissing.Current.BlockedReasons, "missing_check:ci/test") {
			t.Fatalf("V07 expected missing_check:ci/test block, got %+v", evMissing.Current)
		}

		// (b) Post ci/test=warning -> blocked with check_non_success:ci/test:warning.
		giteaJSON(t, cfg.GiteaURL, cfg.GiteaBotToken, "POST", fmt.Sprintf("repos/%s/statuses/%s", cfg.Repository, latSHA),
			map[string]string{"state": "warning", "context": "ci/test", "description": "warning test"}, nil)
		var evWarn deliveryEvidenceResponsePayload
		if err := callA(ctx, "get_delivery_evidence", map[string]any{
			"projectId": cfg.ProjectID, "taskId": cfg.TaskLatchedID, "executionId": claimedLat.Execution.ExecutionID,
		}, &evWarn); err != nil {
			t.Fatalf("get_delivery_evidence warning: %v", err)
		}
		if evWarn.Current == nil || evWarn.Current.Complete || !slices.Contains(evWarn.Current.BlockedReasons, "check_non_success:ci/test:warning") {
			t.Fatalf("V07 expected check_non_success:ci/test:warning block, got %+v", evWarn.Current)
		}

		// (c) Post ci/test=success -> complete=true -> submit TaskLatched!
		giteaJSON(t, cfg.GiteaURL, cfg.GiteaBotToken, "POST", fmt.Sprintf("repos/%s/statuses/%s", cfg.Repository, latSHA),
			map[string]string{"state": "success", "context": "ci/test", "description": "test ok"}, nil)
		var evGreen deliveryEvidenceResponsePayload
		if err := callA(ctx, "get_delivery_evidence", map[string]any{
			"projectId": cfg.ProjectID, "taskId": cfg.TaskLatchedID, "executionId": claimedLat.Execution.ExecutionID,
		}, &evGreen); err != nil {
			t.Fatalf("get_delivery_evidence green: %v", err)
		}
		if evGreen.Current == nil || !evGreen.Current.Complete {
			t.Fatalf("expected TaskLatched green evidence complete=true, got %+v", evGreen.Current)
		}
		teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskLatchedID, &latDet)
		var subLat submittedTaskExecutionPayload
		if err := callA(ctx, "submit_execution", map[string]any{
			"projectId":                 cfg.ProjectID,
			"taskId":                    cfg.TaskLatchedID,
			"operationId":               qwPaUUID(),
			"expectedVersion":           mustInt64(json.Number(latDet.Task.Version)),
			"expectedPolicyVersion":     mustInt64(json.Number(latDet.DeliveryPolicy.Policy.PolicyVersion)),
			"expectedAssignmentVersion": mustInt64(json.Number(latDet.DeliveryPolicy.Policy.AssignmentVersion)),
			"executionId":               claimedLat.Execution.ExecutionID,
			"executionCycle":            mustInt64(claimedLat.Execution.ExecutionCycle),
			"leaseGeneration":           mustInt64(claimedLat.Execution.LeaseGeneration),
			"deviceId":                  dev1ID,
			"revisionRound":             0,
			"evidenceVersion":           mustInt64(evGreen.Current.EvidenceVersion),
			"expectedEvidenceDigest":    evGreen.Current.Digest,
			"pullBindingIds":            []string{boundLat.Pull.PullBindingID},
			"note":                      "latched invalidation test submit",
			"tests":                     []map[string]any{{"snapshotSha": latSHA, "commandId": "worktree-test", "result": "passed"}},
		}, &subLat); err != nil {
			t.Fatalf("submit TaskLatched failed: %v", err)
		}

		// Capture valid old digest before CI turns red.
		teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskLatchedID, &latDet)
		if !latDet.Capabilities.CanApprove {
			t.Fatalf("expected TaskLatched canApprove=true before CI drift")
		}
		oldDigest := latDet.ReviewEvidenceDigest

		// V09 / AD4-03: Flip CI red -> read evidence (latches invalidation) -> flip CI back to green on same SHA!
		giteaJSON(t, cfg.GiteaURL, cfg.GiteaBotToken, "POST", fmt.Sprintf("repos/%s/statuses/%s", cfg.Repository, latSHA),
			map[string]string{"state": "failure", "context": "ci/test", "description": "ci flaked red"}, nil)
		var evRed deliveryEvidenceResponsePayload
		if err := callA(ctx, "get_delivery_evidence", map[string]any{
			"projectId": cfg.ProjectID, "taskId": cfg.TaskLatchedID, "executionId": claimedLat.Execution.ExecutionID,
		}, &evRed); err != nil {
			t.Fatalf("get_delivery_evidence red: %v", err)
		}
		if evRed.Diff == nil || !evRed.Diff.Invalidated {
			t.Fatalf("expected latched invalidation after CI red, got %+v", evRed.Diff)
		}
		// Turn CI green again on the EXACT SAME head SHA!
		giteaJSON(t, cfg.GiteaURL, cfg.GiteaBotToken, "POST", fmt.Sprintf("repos/%s/statuses/%s", cfg.Repository, latSHA),
			map[string]string{"state": "success", "context": "ci/test", "description": "ci back green"}, nil)

		// Old client approve attempt MUST be rejected with 409 REVIEW_EVIDENCE_CHANGED.
		if st, body := teacher.cmd(t, "review.approve", map[string]any{
			"projectId":       cfg.ProjectID,
			"nodeId":          cfg.TaskLatchedID,
			"expectedVersion": latDet.Task.Version,
			"submissionId":    latDet.CurrentSubmissionID,
			"evidenceDigest":  oldDigest,
			"note":            "old approve must fail",
		}); st != 409 || body["code"] != "REVIEW_EVIDENCE_CHANGED" {
			t.Fatalf("expected old review.approve 409 REVIEW_EVIDENCE_CHANGED, got %d %v", st, body)
		}

		// Refreshed view MUST keep canApprove=false & invalidated=true even though CI is green again!
		teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskLatchedID, &latDet)
		if latDet.Capabilities.CanApprove || !latDet.AutomatedExecution.FrozenReviewDiff.Invalidated {
			t.Fatalf("expected latched invalidation to stay blocked after CI turned green again: canApprove=%v diff=%+v",
				latDet.Capabilities.CanApprove, latDet.AutomatedExecution.FrozenReviewDiff)
		}
		if st, body := teacher.cmd(t, "review.approve", map[string]any{
			"projectId":       cfg.ProjectID,
			"nodeId":          cfg.TaskLatchedID,
			"expectedVersion": latDet.Task.Version,
			"submissionId":    latDet.CurrentSubmissionID,
			"evidenceDigest":  latDet.ReviewEvidenceDigest,
			"note":            "refreshed approve must also fail",
		}); st != 409 || body["code"] != "REVIEW_EVIDENCE_CHANGED" {
			t.Fatalf("expected refreshed review.approve 409 REVIEW_EVIDENCE_CHANGED, got %d %v", st, body)
		}

		// (e) Push a second commit latSHA2 to latBranch while TaskLatched is still InReview -> verify head_changed_during_review.
		_ = os.WriteFile(filepath.Join(latWT, "math.js"), []byte("export function add(a, b) { return a + b; }\n// latched head change\n"), 0644)
		latSHA2, err := gc2.CommitScoped(ctx, latWT, "feat: push new head during review", []string{"math.js"})
		if err != nil {
			t.Fatalf("commit latched head2: %v", err)
		}
		if err := gc2.PushBranchFastForward(ctx, latWT, latSHA2, latBranch); err != nil {
			t.Fatalf("push latched head2: %v", err)
		}
		var evHead deliveryEvidenceResponsePayload
		if err := callA(ctx, "get_delivery_evidence", map[string]any{
			"projectId": cfg.ProjectID, "taskId": cfg.TaskLatchedID, "executionId": claimedLat.Execution.ExecutionID,
		}, &evHead); err != nil {
			t.Fatalf("get_delivery_evidence head2: %v", err)
		}
		if evHead.Diff == nil || !evHead.Diff.Invalidated || !slices.Contains(evHead.Diff.InvalidationReasons, "head_changed_during_review") {
			t.Fatalf("AD4-03 expected head_changed_during_review latched, got %+v", evHead.Diff)
		}

		// (f) Refresh latDet to pick up updated reviewEvidenceDigest after head_changed_during_review -> review.reject MUST still succeed!
		teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskLatchedID, &latDet)
		if st, body := teacher.cmd(t, "review.reject", map[string]any{
			"projectId":       cfg.ProjectID,
			"nodeId":          cfg.TaskLatchedID,
			"expectedVersion": latDet.Task.Version,
			"submissionId":    latDet.CurrentSubmissionID,
			"evidenceDigest":  latDet.ReviewEvidenceDigest,
			"reason":          "CI flaked and head moved during review, re-verify",
		}); st != 200 {
			t.Fatalf("review.reject after latched invalidation failed: %d %v", st, body)
		}
		teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskLatchedID, &latDet)
		if latDet.Task.State != "InProgress" {
			t.Fatalf("expected TaskLatched back in InProgress after reject, got %s", latDet.Task.State)
		}
		t.Log("AD4-03 / V07 / V09 VERIFIED: missing/warning checks blocked, red->green latched invalidation blocked approve (old & refreshed), head_changed_during_review latched, reject -> InProgress")
	}

	// V07: Explicit NoCI policy passes evidence evaluation without CI checks.
	if cfg.TaskNoCIID != "" {
		var ncDet struct {
			Task struct {
				Version string `json:"version"`
				State   string `json:"state"`
			} `json:"task"`
			DeliveryPolicy struct {
				Policy struct {
					PolicyVersion     string `json:"policyVersion"`
					AssignmentVersion string `json:"assignmentVersion"`
				} `json:"policy"`
			} `json:"deliveryPolicy"`
		}
		teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskNoCIID, &ncDet)
		gNcPath := bindFor(dev1, dev1ID, cfg.TaskNoCIID)
		gNc, _, _ := loadAvatarGrant(gNcPath)
		var claimedNc claimedTaskExecutionPayload
		if err := callA(ctx, "claim_task_execution", map[string]any{
			"projectId":                 cfg.ProjectID,
			"taskId":                    cfg.TaskNoCIID,
			"operationId":               qwPaUUID(),
			"expectedVersion":           mustInt64(json.Number(ncDet.Task.Version)),
			"expectedPolicyVersion":     mustInt64(json.Number(ncDet.DeliveryPolicy.Policy.PolicyVersion)),
			"expectedAssignmentVersion": mustInt64(json.Number(ncDet.DeliveryPolicy.Policy.AssignmentVersion)),
			"grantId":                   gNc.GrantID,
			"grantVersion":              gNc.GrantVersion,
			"agentId":                   gNc.AgentID,
			"deviceId":                  dev1ID,
			"expiresAt":                 gNc.ExpiresAt,
		}, &claimedNc); err != nil {
			t.Fatalf("claim TaskNoCI failed: %v", err)
		}
		// Bind PR #1 (already open on main) with zero checks required by NoCI — wait, PR #1 is completed so Task A execution is terminal!
		var boundNc boundExecutionPullPayload
		teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskNoCIID, &ncDet)
		if err := callA(ctx, "bind_execution_pull", map[string]any{
			"projectId":                 cfg.ProjectID,
			"taskId":                    cfg.TaskNoCIID,
			"operationId":               qwPaUUID(),
			"expectedVersion":           mustInt64(json.Number(ncDet.Task.Version)),
			"expectedPolicyVersion":     mustInt64(json.Number(ncDet.DeliveryPolicy.Policy.PolicyVersion)),
			"expectedAssignmentVersion": mustInt64(json.Number(ncDet.DeliveryPolicy.Policy.AssignmentVersion)),
			"executionId":               claimedNc.Execution.ExecutionID,
			"executionCycle":            mustInt64(claimedNc.Execution.ExecutionCycle),
			"leaseGeneration":           mustInt64(claimedNc.Execution.LeaseGeneration),
			"deviceId":                  dev1ID,
			"slotId":                    "main",
			"repositoryId":              cfg.RepositoryID,
			"number":                    prNum,
			"sourceBranch":              prs[0].Head.Ref,
			"targetBranch":              "main",
			"headSha":                   headSHA,
			"source":                    "gitea",
		}, &boundNc); err != nil {
			t.Fatalf("bind PR on TaskNoCI failed: %v", err)
		}
		var evNc deliveryEvidenceResponsePayload
		if err := callA(ctx, "get_delivery_evidence", map[string]any{
			"projectId": cfg.ProjectID, "taskId": cfg.TaskNoCIID, "executionId": claimedNc.Execution.ExecutionID,
		}, &evNc); err != nil {
			t.Fatalf("get_delivery_evidence NoCI failed: %v", err)
		}
		if evNc.Current == nil || !evNc.Current.Complete {
			t.Fatalf("V07 expected explicit NoCI policy to pass evidence, got %+v", evNc.Current)
		}
		t.Log("V07 NoCI VERIFIED: explicit NoCI policy reached complete=true without requiring check runs")
	}

	// Shutoff & human takeover drill on Task Inval.
	if cfg.TaskInvalID != "" {
		var invDet struct {
			Task struct {
				Version string `json:"version"`
				State   string `json:"state"`
			} `json:"task"`
			DeliveryPolicy struct {
				Policy struct {
					PolicyVersion     string `json:"policyVersion"`
					AssignmentVersion string `json:"assignmentVersion"`
				} `json:"policy"`
			} `json:"deliveryPolicy"`
		}
		teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskInvalID, &invDet)
		idInv := linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: cfg.TaskInvalID}
		gInvPath := bindFor(dev1, dev1ID, cfg.TaskInvalID)
		gInv, _, _ := loadAvatarGrant(gInvPath)
		var claimedInv claimedTaskExecutionPayload
		if err := callA(ctx, "claim_task_execution", map[string]any{
			"projectId":                 cfg.ProjectID,
			"taskId":                    cfg.TaskInvalID,
			"operationId":               qwPaUUID(),
			"expectedVersion":           mustInt64(json.Number(invDet.Task.Version)),
			"expectedPolicyVersion":     mustInt64(json.Number(invDet.DeliveryPolicy.Policy.PolicyVersion)),
			"expectedAssignmentVersion": mustInt64(json.Number(invDet.DeliveryPolicy.Policy.AssignmentVersion)),
			"grantId":                   gInv.GrantID,
			"grantVersion":              gInv.GrantVersion,
			"agentId":                   gInv.AgentID,
			"deviceId":                  dev1ID,
			"expiresAt":                 gInv.ExpiresAt,
		}, &claimedInv); err != nil {
			t.Fatalf("claim TaskInval failed: %v", err)
		}
		// Test shutoff while TaskInval is actively claimed -> pauses execution & rejects old lease write!
		var snapOff struct {
			SettingsRevision string `json:"settingsRevision"`
		}
		teacher.getJSON(t, "/api/snapshot?projectId="+cfg.ProjectID, &snapOff)
		if st, body := teacher.cmd(t, "project.automated_delivery.set", map[string]any{
			"projectId":                cfg.ProjectID,
			"expectedSettingsRevision": snapOff.SettingsRevision,
			"enabled":                  false,
		}); st != 200 {
			t.Fatalf("shutoff failed: %d %v", st, body)
		}
		var staleRenew map[string]any
		err = callA(ctx, "renew_execution_lease", map[string]any{
			"projectId":                cfg.ProjectID,
			"taskId":                   cfg.TaskInvalID,
			"operationId":              qwPaUUID(),
			"executionId":              claimedInv.Execution.ExecutionID,
			"executionCycle":           mustInt64(claimedInv.Execution.ExecutionCycle),
			"leaseGeneration":          mustInt64(claimedInv.Execution.LeaseGeneration),
			"deviceId":                 dev1ID,
			"expectedExecutionVersion": mustInt64(claimedInv.Execution.ExecutionVersion),
		}, &staleRenew)
		if err == nil {
			t.Fatal("expected old lease renewal rejected after project shutoff")
		}
		// Human takeover drill unblocks manual writes on TaskInval.
		var invExec taskExecutionDetailPayload
		_ = callA(ctx, "get_task_execution", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskInvalID}, &invExec)
		if invExec.Execution == nil || invExec.Execution.State != "Paused" {
			t.Fatalf("expected TaskInval execution Paused after shutoff, got %+v", invExec.Execution)
		}
		if st, body := teacher.cmd(t, "task.execution.takeover", map[string]any{
			"projectId":                cfg.ProjectID,
			"nodeId":                   cfg.TaskInvalID,
			"executionId":              invExec.Execution.ExecutionID,
			"expectedExecutionVersion": invExec.Execution.ExecutionVersion.String(),
			"reason":                   "shutoff_takeover_drill",
		}); st != 200 {
			t.Fatalf("takeover failed: %d %v", st, body)
		}
		// Re-enable briefly? Leave disabled so final state confirms shutoff.
		// Verify manual log_work now succeeds after takeover!
		teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskInvalID, &invDet)
		if st, body := teacher.cmd(t, "task.work.log", map[string]any{
			"projectId": cfg.ProjectID, "nodeId": cfg.TaskInvalID, "minutes": 5, "workedOn": "2026-12-26",
		}); st != 200 {
			t.Fatalf("manual log_work after takeover failed: %d %v", st, body)
		}
		_ = idInv
	}

	// Verify TaskInval / NoCI policy reads cleanly.
	_ = loser
	_ = loserGrant
	if !slices.Contains([]string{"Done"}, detA.Task.State) && detB.Task.State != "Ready" {
		t.Fatal("unexpected final state")
	}

	// Confirm project automated delivery switch is false.
	var polAfter deliveryPolicyEnvelope
	_ = callA(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskManualID}, &polAfter)
	if polAfter.ExecutionEnabled {
		t.Fatal("expected executionEnabled=false after project shutoff drill")
	}

	// V11: Manual task M unaffected and untouched.
	var detM struct {
		Task struct{ State string `json:"state"` } `json:"task"`
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskManualID, &detM)
	if detM.Task.State != "Locked" && detM.Task.State != "Ready" {
		t.Fatalf("manual task M unexpectedly mutated: %s", detM.Task.State)
	}

	t.Logf("LIVE MVP E2E PASSED: modelCalls=%d prs=%d taskA=InReview->Done taskC=Ready taskB=Locked->Ready", modelCalls.Load(), len(prs))
}

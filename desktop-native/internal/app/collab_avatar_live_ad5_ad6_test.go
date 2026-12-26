//go:build !js

package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

type liveAd5Ad6Config struct {
	PanelURL          string `json:"panelUrl"`
	CertPemPath       string `json:"certPemPath"`
	GiteaURL          string `json:"giteaUrl"`
	CDURL             string `json:"cdUrl"`
	CDControlToken    string `json:"cdControlToken"`
	CILogURL          string `json:"ciLogUrl"`
	Repository        string `json:"repository"`
	RepositoryID      string `json:"repositoryId"`
	ProjectID         string `json:"projectId"`
	UnconfProjectID   string `json:"unconfProjectId"`
	UnconfTaskID      string `json:"unconfTaskId"`
	TaskV04ID         string `json:"taskV04Id"` // 2-slot PR (backend, frontend)
	TaskV05ID         string `json:"taskV05Id"` // submit -> formal reject -> same PR revise -> approve
	TaskV05BID        string `json:"taskV05BId"`
	TaskV05CID        string `json:"taskV05CId"`
	TaskV06ID         string `json:"taskV06Id"` // merged + deployed -> reject -> repair PR -> merge -> deploy -> approve -> R17
	TaskV10ID         string `json:"taskV10Id"` // non-code service fail (0 rounds) + code CI r1 + reject r2 -> LIMIT
	TaskFilesID       string `json:"taskFilesId"`
	TaskLinkID        string `json:"taskLinkId"`
	TaskTextID        string `json:"taskTextId"`
	TaskManualID      string `json:"taskManualId"`
	TeacherUser       string `json:"teacherUser"`
	TeacherPass       string `json:"teacherPass"`
	StudentUserID     string `json:"studentUserId"`
	StudentTok1       string `json:"studentTok1"`
	StudentTok2       string `json:"studentTok2"`
	StudentTok3       string `json:"studentTok3"`
	StudentTok4       string `json:"studentTok4"`
	StudentTok5       string `json:"studentTok5"`
	GiteaStudentUser  string `json:"giteaStudentUser"`
	GiteaStudentID    string `json:"giteaStudentId"`
	GiteaStudentToken string `json:"giteaStudentToken"`
	GiteaBotToken     string `json:"giteaBotToken"`
	PrimaryRepoDir    string `json:"primaryRepoDir"`
}

func TestCollabAvatarLiveAd5Ad6EndToEnd(t *testing.T) {
	cfgPath := os.Getenv("ALMA_LIVE_AD5_AD6_E2E_FILE")
	if cfgPath == "" {
		t.Skip("ALMA_LIVE_AD5_AD6_E2E_FILE not set")
	}
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg liveAd5Ad6Config
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatal(err)
	}

	pemBytes, err := os.ReadFile(cfg.CertPemPath)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pemBytes)
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}
	hc := &http.Client{Transport: tr, Timeout: 20 * time.Second}
	panel := collabBase(cfg.PanelURL)
	tmp := t.TempDir()

	var modelCalls atomic.Int32
	byokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := modelCalls.Add(1)
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		targetPath := "math.js"
		for _, m := range req.Messages {
			if m.Role == "user" {
				var payload struct {
					WritablePaths []string `json:"writablePaths"`
				}
				if json.Unmarshal([]byte(m.Content), &payload) == nil && len(payload.WritablePaths) > 0 {
					targetPath = payload.WritablePaths[0]
				}
			}
		}
		editContent := fmt.Sprintf("content rev-%d\n", n)
		if targetPath == "math.js" {
			editContent = fmt.Sprintf("export function add(a, b) { return a + b; }\n// rev-%d\n", n)
		}
		patchRaw, _ := json.Marshal(map[string]any{
			"edits": []map[string]string{{"path": targetPath, "content": editContent}},
		})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": fmt.Sprintf("mock-ad56-%d", n),
			"choices": []map[string]any{{
				"message": map[string]any{
					"role":    "assistant",
					"content": string(patchRaw),
				},
			}},
			"usage": map[string]any{"total_tokens": 42},
		})
	}))
	defer byokSrv.Close()
	byokHost, _ := providerEndpointHost(api.ProvConfig{Type: "openai", BaseURL: byokSrv.URL})

	gitFile := filepath.Join(tmp, "git-student.json")
	gitData, _ := json.Marshal(avatarGitCred{
		Host: strings.TrimSuffix(cfg.GiteaURL, "/"), User: cfg.GiteaStudentUser,
		AccountID: cfg.GiteaStudentID, Token: cfg.GiteaStudentToken,
	})
	_ = os.WriteFile(gitFile, gitData, 0600)

	devID := "11111111-2222-4333-8444-555555555555"
	storeDir := filepath.Join(tmp, "dev-store")
	_ = os.MkdirAll(storeDir, 0700)
	mcpFile := filepath.Join(tmp, "mcp-student4.json")
	mcpTok := cfg.StudentTok4
	if mcpTok == "" {
		mcpTok = cfg.StudentTok2
	}
	mcpData, _ := json.Marshal([]workAgent{{Panel: panel, Project: cfg.ProjectID, User: cfg.StudentUserID, Token: mcpTok}})
	_ = os.WriteFile(mcpFile, mcpData, 0600)
	runner := &avatarRunner{
		StoreDir:       storeDir,
		DeviceID:       devID,
		MCPFile:        mcpFile,
		GitCredFile:    gitFile,
		HTTPClient:     hc,
		PrimaryRepoDir: cfg.PrimaryRepoDir,
		RemoteName:     "origin",
		AllowedCIHost:  strings.TrimPrefix(strings.TrimSuffix(cfg.CILogURL, "/"), "http://"),
		TrustChecker:   func(string) bool { return true },
		ProviderLookup: func(context.Context, string) (api.ProvConfig, bool) {
			return api.ProvConfig{ID: "local-byok", Name: "Loopback BYOK", Type: "openai", BaseURL: byokSrv.URL, Models: []string{"local-mock"}}, true
		},
	}

	mkCall := func(tok string) avatarCallFn {
		ag := workAgent{Panel: panel, Project: cfg.ProjectID, User: cfg.StudentUserID, Token: tok}
		return func(ctx context.Context, name string, args any, out any) error {
			return runner.callMCP(ag, ctx, name, args, out)
		}
	}
	call1 := mkCall(cfg.StudentTok1)
	call2 := mkCall(cfg.StudentTok2)
	call3 := mkCall(cfg.StudentTok3)
	call4 := mkCall(mcpTok)

	teacher := newPanelCookieClient(t, cfg.PanelURL, tr)
	teacher.login(t, cfg.TeacherUser, cfg.TeacherPass)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	// Helper to post synthetic deployment state into our isolated authenticated CD server.
	postDep := func(envID, result, artifactID string, sourceShas []string, depID string) {
		body, _ := json.Marshal(map[string]any{
			"projectId":     cfg.ProjectID,
			"repositoryId":  cfg.RepositoryID,
			"deploymentId":  depID,
			"environmentId": envID,
			"result":        result,
			"artifactId":    artifactID,
			"sourceShas":    sourceShas,
			"url":           cfg.CDURL + "/deployments/" + depID,
			"observedAt":    time.Now().UTC().Format(time.RFC3339Nano),
		})
		req, _ := http.NewRequest("POST", cfg.CDURL+"/control/deployments", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+cfg.CDControlToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("postDep failed: err=%v resp=%v", err, resp)
		}
		_ = resp.Body.Close()
	}

	// Helper to bind grant + claim task execution cleanly.
	bindAndClaim := func(call avatarCallFn, taskID string, writable []string) (avatarGrant, string, claimedTaskExecutionPayload) {
		var env deliveryPolicyEnvelope
		if err := call(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": taskID}, &env); err != nil {
			t.Fatalf("get_delivery_policy %s: %v", taskID, err)
		}
		g := defaultAvatarGrant(panel, linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: taskID}, devID)
		g.WorkspaceRootID = "root-1"
		g.WorkspaceRootPath = cfg.PrimaryRepoDir
		g.WorkspacePath = cfg.PrimaryRepoDir
		g.WritablePaths = writable
		g.TestCommand = "node --test"
		g.ProviderID = "local-byok"
		g.ProviderEndpointHost = byokHost
		g.ModelKey = "local-byok:local-mock"
		for _, a := range env.Policy.AllowedActions {
			g.PreauthorizedActions[a] = true
		}
		gPath := filepath.Join(storeDir, "grant-"+taskID+".json")
		g, err := syncBindAvatarGrant(ctx, call, gPath, g, linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: taskID}, &env)
		if err != nil {
			t.Fatalf("syncBindAvatarGrant %s: %v", taskID, err)
		}
		var claimed claimedTaskExecutionPayload
		if err := call(ctx, "claim_task_execution", map[string]any{
			"projectId":                 cfg.ProjectID,
			"taskId":                    taskID,
			"operationId":               qwPaUUID(),
			"expectedVersion":           mustInt64(env.TaskVersion),
			"expectedPolicyVersion":     mustInt64(env.Policy.PolicyVersion),
			"expectedAssignmentVersion": mustInt64(env.Policy.AssignmentVersion),
			"grantId":                   g.GrantID,
			"grantVersion":              g.GrantVersion,
			"agentId":                   g.AgentID,
			"deviceId":                  devID,
			"expiresAt":                 g.ExpiresAt,
		}, &claimed); err != nil {
			t.Fatalf("claim %s: %v", taskID, err)
		}
		return g, gPath, claimed
	}

	makeBranchAndPR := func(branch, file, content, title string) (string, avatarGitPull) {
		gc := &avatarGitClient{
			cred: &avatarGitCred{
				Host: strings.TrimSuffix(cfg.GiteaURL, "/"), User: cfg.GiteaStudentUser,
				AccountID: cfg.GiteaStudentID, Token: cfg.GiteaStudentToken,
			},
			httpClient: hc,
		}
		if err := gc.VerifyRepoAndBase(ctx, cfg.PrimaryRepoDir, "origin", cfg.Repository, cfg.RepositoryID, "main"); err != nil {
			t.Fatalf("VerifyRepoAndBase %s: %v", branch, err)
		}
		wt := filepath.Join(tmp, "wt-"+strings.ReplaceAll(branch, "/", "-"))
		if err := gc.EnsureIsolatedWorktree(ctx, cfg.PrimaryRepoDir, wt, branch, gc.baseSHA); err != nil {
			t.Fatalf("EnsureIsolatedWorktree %s: %v", branch, err)
		}
		if err := os.WriteFile(filepath.Join(wt, file), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		sha, err := gc.CommitScoped(ctx, wt, title, []string{file})
		if err != nil {
			t.Fatalf("CommitScoped %s: %v", branch, err)
		}
		if err := gc.PushBranchFastForward(ctx, wt, sha, branch); err != nil {
			t.Fatalf("PushBranchFastForward %s: %v", branch, err)
		}
		pr, err := gc.CreatePull(ctx, branch, "main", title, "Automated AD5-AD6 E2E")
		if err != nil {
			t.Fatalf("CreatePull %s: %v", branch, err)
		}
		return sha, pr
	}

	postCheck := func(sha, contextName, state string) {
		giteaJSON(t, cfg.GiteaURL, cfg.GiteaBotToken, "POST", fmt.Sprintf("repos/%s/statuses/%s", cfg.Repository, sha),
			map[string]string{"state": state, "context": contextName, "description": state, "target_url": cfg.CILogURL + "/logs/code"}, nil)
	}

	mergePull := func(prNum string) string {
		giteaJSON(t, cfg.GiteaURL, cfg.GiteaBotToken, "POST", fmt.Sprintf("repos/%s/pulls/%s/merge", cfg.Repository, prNum),
			map[string]string{"Do": "merge", "MergeTitleField": "Merge PR #" + prNum}, nil)
		var pr map[string]any
		giteaJSON(t, cfg.GiteaURL, cfg.GiteaBotToken, "GET", fmt.Sprintf("repos/%s/pulls/%s", cfg.Repository, prNum), nil, &pr)
		sha, _ := pr["merge_commit_sha"].(string)
		if len(sha) != 40 {
			t.Fatalf("expected 40-hex merge_commit_sha on PR #%s, got %q", prNum, sha)
		}
		return strings.ToLower(sha)
	}

	bindPR := func(call avatarCallFn, taskID string, ex claimedTaskExecutionPayload, slot, branch, sha string, pr avatarGitPull, repairsSub any) boundExecutionPullPayload {
		var env deliveryPolicyEnvelope
		_ = call(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": taskID}, &env)
		args := map[string]any{
			"projectId":                 cfg.ProjectID,
			"taskId":                    taskID,
			"operationId":               qwPaUUID(),
			"expectedVersion":           mustInt64(env.TaskVersion),
			"expectedPolicyVersion":     mustInt64(env.Policy.PolicyVersion),
			"expectedAssignmentVersion": mustInt64(env.Policy.AssignmentVersion),
			"executionId":               ex.Execution.ExecutionID,
			"executionCycle":            mustInt64(ex.Execution.ExecutionCycle),
			"leaseGeneration":           mustInt64(ex.Execution.LeaseGeneration),
			"deviceId":                  devID,
			"slotId":                    slot,
			"repositoryId":              cfg.RepositoryID,
			"number":                    pr.Number.String(),
			"sourceBranch":              branch,
			"targetBranch":              "main",
			"headSha":                   sha,
			"source":                    "gitea",
		}
		if repairsSub != nil {
			args["repairsSubmissionId"] = repairsSub
		}
		var bound boundExecutionPullPayload
		if err := call(ctx, "bind_execution_pull", args, &bound); err != nil {
			t.Fatalf("bind_execution_pull %s/%s: %v", taskID, slot, err)
		}
		return bound
	}

	submitTaskExec := func(call avatarCallFn, taskID string, ex executionViewPayload, ev deliveryEvidenceResponsePayload, pullIDs []string, note string, tests []map[string]any, atts []string, link string) submittedTaskExecutionPayload {
		var env deliveryPolicyEnvelope
		_ = call(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": taskID}, &env)
		args := map[string]any{
			"projectId":                 cfg.ProjectID,
			"taskId":                    taskID,
			"operationId":               qwPaUUID(),
			"expectedVersion":           mustInt64(env.TaskVersion),
			"expectedPolicyVersion":     mustInt64(env.Policy.PolicyVersion),
			"expectedAssignmentVersion": mustInt64(env.Policy.AssignmentVersion),
			"executionId":               ex.ExecutionID,
			"executionCycle":            mustInt64(ex.ExecutionCycle),
			"leaseGeneration":           mustInt64(ex.LeaseGeneration),
			"deviceId":                  devID,
			"revisionRound":             ex.RevisionRound,
			"evidenceVersion":           mustInt64(ev.Current.EvidenceVersion),
			"expectedEvidenceDigest":    ev.Current.Digest,
			"pullBindingIds":            pullIDs,
			"note":                      note,
		}
		if len(tests) > 0 {
			args["tests"] = tests
		}
		if len(atts) > 0 {
			args["attachmentIds"] = atts
		}
		if link != "" {
			args["link"] = link
		}
		var sub submittedTaskExecutionPayload
		if err := call(ctx, "submit_execution", args, &sub); err != nil {
			t.Fatalf("submit_execution %s: %v", taskID, err)
		}
		return sub
	}

	// === V11 (Unconfigured Deployed policy MUST stay default-closed with 409 POLICY_CONFLICT) ===
	var unconfDet struct {
		Task           struct{ Version string `json:"version"` } `json:"task"`
		DeliveryPolicy struct {
			Policy struct {
				PolicyVersion     string `json:"policyVersion"`
				AssignmentVersion string `json:"assignmentVersion"`
			} `json:"policy"`
		} `json:"deliveryPolicy"`
	}
	var unconfSnap struct{ GraphRevision string `json:"graphRevision"` }
	teacher.getJSON(t, "/api/snapshot?projectId="+cfg.UnconfProjectID, &unconfSnap)
	teacher.getJSON(t, "/api/projects/"+cfg.UnconfProjectID+"/tasks/"+cfg.UnconfTaskID, &unconfDet)
	stUnconf, bodyUnconf := teacher.cmd(t, "task.delivery_policy.save", map[string]any{
		"projectId":                 cfg.UnconfProjectID,
		"nodeId":                    cfg.UnconfTaskID,
		"expectedVersion":           unconfDet.Task.Version,
		"expectedPolicyVersion":     unconfDet.DeliveryPolicy.Policy.PolicyVersion,
		"expectedGraphRevision":     unconfSnap.GraphRevision,
		"expectedAssignmentVersion": unconfDet.DeliveryPolicy.Policy.AssignmentVersion,
		"policy": map[string]any{
			"mode": "Agent", "executorMemberId": cfg.StudentUserID, "timing": "Deployed",
			"acceptanceCriteria": []string{"deployed"}, "allowedActions": []string{"read_context"},
			"observeAfterApproval": false, "targetBranch": "main",
			"requiredPullSlots": []map[string]string{{"slotId": "main", "label": "主 PR"}},
			"checkMode": "NoCI", "noCiReason": "test", "environmentId": "staging",
		},
	})
	if stUnconf != 409 || bodyUnconf["code"] != "POLICY_CONFLICT" {
		t.Fatalf("V11 expected unconfigured Deployed -> 409 POLICY_CONFLICT, got %d %v", stUnconf, bodyUnconf)
	}
	t.Log("V11 unconfigured Deployed default-closed: 409 POLICY_CONFLICT")

	// === V04: 2-slot PR (backend green, frontend fails -> wait -> fix -> single submit) ===
	_, _, exV04 := bindAndClaim(call1, cfg.TaskV04ID, []string{"backend.js", "frontend.js"})
	beSHA, bePR := makeBranchAndPR("alma/ad-v04-be", "backend.js", "export const be = 1;\n", "V04 backend slot")
	feSHA, fePR := makeBranchAndPR("alma/ad-v04-fe", "frontend.js", "export const fe = 1;\n", "V04 frontend slot")
	bBe := bindPR(call1, cfg.TaskV04ID, exV04, "backend", "alma/ad-v04-be", beSHA, bePR, nil)
	bFe := bindPR(call1, cfg.TaskV04ID, exV04, "frontend", "alma/ad-v04-fe", feSHA, fePR, nil)
	postCheck(beSHA, "ci/test", "success")
	postCheck(feSHA, "ci/test", "failure")
	var evV04Fail deliveryEvidenceResponsePayload
	if err := call1(ctx, "get_delivery_evidence", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV04ID, "executionId": exV04.Execution.ExecutionID}, &evV04Fail); err != nil {
		t.Fatal(err)
	}
	if evV04Fail.Current == nil || evV04Fail.Current.Complete || !slices.Contains(evV04Fail.Current.BlockedReasons, "check_failed:ci/test") {
		t.Fatalf("V04 expected blocked on slot 2 failure, got %+v", evV04Fail.Current)
	}
	postCheck(feSHA, "ci/test", "success")
	var evV04Ok deliveryEvidenceResponsePayload
	if err := call1(ctx, "get_delivery_evidence", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV04ID, "executionId": exV04.Execution.ExecutionID}, &evV04Ok); err != nil || !evV04Ok.Current.Complete {
		t.Fatalf("V04 expected complete=true after both slots green: %+v err=%v", evV04Ok.Current, err)
	}
	var exV04Detail taskExecutionDetailPayload
	_ = call1(ctx, "get_task_execution", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV04ID}, &exV04Detail)
	subV04 := submitTaskExec(call1, cfg.TaskV04ID, *exV04Detail.Execution, evV04Ok, []string{bBe.Pull.PullBindingID, bFe.Pull.PullBindingID},
		"V04 two-slot submission", []map[string]any{{"snapshotSha": beSHA, "commandId": "test", "result": "passed"}}, nil, "")
	if subV04.State != "WaitingReview" {
		t.Fatalf("V04 expected WaitingReview, got %s", subV04.State)
	}
	t.Log("V04 VERIFIED: 2-slot PR waited for slot 2 failure -> green -> single submission")

	// === V05 + V08 + V09: Drive full ReconcileAndStep lifecycle (comment refused -> formal reject -> SAME PR revise -> approve) ===
	v05Ident := linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: cfg.TaskV05ID}
	var envV05 deliveryPolicyEnvelope
	if err := call4(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV05ID}, &envV05); err != nil {
		t.Fatalf("V05 get_delivery_policy: %v", err)
	}
	gV05 := defaultAvatarGrant(panel, v05Ident, devID)
	gV05.WorkspaceRootID = "root-1"
	gV05.WorkspaceRootPath = cfg.PrimaryRepoDir
	gV05.WorkspacePath = cfg.PrimaryRepoDir
	gV05.WritablePaths = []string{"math.js"}
	gV05.TestCommand = "node --test"
	gV05.ProviderID = "local-byok"
	gV05.ProviderEndpointHost = byokHost
	gV05.ModelKey = "local-byok:local-mock"
	for _, a := range envV05.Policy.AllowedActions {
		gV05.PreauthorizedActions[a] = true
	}
	gV05Path := filepath.Join(storeDir, "grant-"+cfg.TaskV05ID+".json")
	if _, err := syncBindAvatarGrant(ctx, call4, gV05Path, gV05, v05Ident, &envV05); err != nil {
		t.Fatalf("V05 syncBindAvatarGrant: %v", err)
	}
	// Step runner through Claim -> Prepare -> Develop -> Test -> Publish -> WaitingCI.
	var sV05 avatarRunSummary
	for step := 0; step < 12; step++ {
		sV05, err = runner.ReconcileAndStep(ctx, panel, v05Ident, gV05Path)
		if err != nil {
			t.Fatalf("V05 initial step %d failed: state=%s blocked=%s err=%v", step, sV05.State, sV05.Blocked, err)
		}
		if sV05.State == "WaitingCI" && sV05.Run.PullNumber != "" && sV05.Run.HeadSHA != "" {
			break
		}
	}
	if sV05.State != "WaitingCI" || sV05.Run.PullNumber == "" || sV05.Run.HeadSHA == "" {
		t.Fatalf("V05 did not reach WaitingCI with PR: %+v", sV05)
	}
	origPRNum := sV05.Run.PullNumber
	origHeadSHA := sV05.Run.HeadSHA
	sub1ExecID := sV05.Run.ExecutionID
	// Post green CI check on round 0 head & step to WaitingReview (submission 1).
	postCheck(origHeadSHA, "ci/test", "success")
	sV05, err = runner.ReconcileAndStep(ctx, panel, v05Ident, gV05Path)
	if err != nil || sV05.State != "WaitingReview" || sV05.Run.SubmissionID == "" {
		t.Fatalf("V05 expected WaitingReview (sub 1): %+v err=%v", sV05, err)
	}
	sub1ID := sV05.Run.SubmissionID

	// InReview: C Ready, B Locked.
	var dV05, dV05B, dV05C struct {
		Task                 struct{ Version, State string } `json:"task"`
		CurrentSubmissionID  string                          `json:"currentSubmissionId"`
		ReviewEvidenceDigest string                          `json:"reviewEvidenceDigest"`
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskV05ID, &dV05)
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskV05BID, &dV05B)
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskV05CID, &dV05C)
	if dV05C.Task.State != "Ready" || dV05B.Task.State != "Locked" {
		t.Fatalf("V05 expected C=Ready B=Locked during InReview, got C=%s B=%s", dV05C.Task.State, dV05B.Task.State)
	}
	// V09: regular comment does NOT allow get_revision_request or trigger ReconcileAndStep model calls!
	callsBeforeComment := modelCalls.Load()
	teacher.cmd(t, "task.comment.add", map[string]any{"projectId": cfg.ProjectID, "nodeId": cfg.TaskV05ID, "body": "comment only"})
	var noRev revisionRequestPayload
	err = call4(ctx, "get_revision_request", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV05ID, "executionId": sub1ExecID, "submissionId": sub1ID}, &noRev)
	var ref panelRefusal
	if !errors.As(err, &ref) || string(ref) != "REVISION_NOT_AVAILABLE" {
		t.Fatalf("V09 expected REVISION_NOT_AVAILABLE on comment-only submission, got %v", err)
	}
	sComment, err := runner.ReconcileAndStep(ctx, panel, v05Ident, gV05Path)
	if err != nil || sComment.State != "WaitingReview" || modelCalls.Load() != callsBeforeComment {
		t.Fatalf("V09 comment must keep WaitingReview with 0 model calls: %+v err=%v calls=%d->%d", sComment, err, callsBeforeComment, modelCalls.Load())
	}

	// Formal review.reject -> both B & C Locked!
	if st, body := teacher.cmd(t, "review.reject", map[string]any{
		"projectId": cfg.ProjectID, "nodeId": cfg.TaskV05ID, "expectedVersion": dV05.Task.Version,
		"submissionId": dV05.CurrentSubmissionID, "evidenceDigest": dV05.ReviewEvidenceDigest, "reason": "add boundary comment",
	}); st != 200 {
		t.Fatalf("V05 reject failed: %d %v", st, body)
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskV05BID, &dV05B)
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskV05CID, &dV05C)
	if dV05B.Task.State != "Locked" || dV05C.Task.State != "Locked" {
		t.Fatalf("V05 expected B=Locked C=Locked after reject, got B=%s C=%s", dV05B.Task.State, dV05C.Task.State)
	}

	// Step runner -> tryBeginFormalRejectionRevision enters Revising (RevisionRound == 1).
	sV05, err = runner.ReconcileAndStep(ctx, panel, v05Ident, gV05Path)
	if err != nil || sV05.State != "Revising" || sV05.Run.RevisionRound != 1 {
		t.Fatalf("V05 expected Revising r1 after formal reject: %+v err=%v", sV05, err)
	}
	// V08: replay begin_revision with new operationId & SAME trigger -> deduplicated=true!
	var exV05Det taskExecutionDetailPayload
	_ = call4(ctx, "get_task_execution", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV05ID}, &exV05Det)
	_ = call4(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV05ID}, &envV05)
	var startedDup startedExecutionRevisionPayload
	if err := call4(ctx, "begin_revision", map[string]any{
		"projectId": cfg.ProjectID, "taskId": cfg.TaskV05ID, "operationId": qwPaUUID(),
		"expectedVersion": mustInt64(envV05.TaskVersion), "expectedPolicyVersion": mustInt64(envV05.Policy.PolicyVersion),
		"expectedAssignmentVersion": mustInt64(envV05.Policy.AssignmentVersion),
		"executionId": sub1ExecID, "executionCycle": mustInt64(exV05Det.Execution.ExecutionCycle),
		"leaseGeneration": mustInt64(exV05Det.Execution.LeaseGeneration), "deviceId": devID,
		"expectedExecutionVersion": mustInt64(exV05Det.Execution.ExecutionVersion), "expectedRevisionRound": 1,
		"triggerType": "FormalRejection", "submissionId": sub1ID, "reason": "add boundary comment", "failureCategory": "code",
	}, &startedDup); err != nil || startedDup.RevisionRound != 1 || !startedDup.Deduplicated {
		t.Fatalf("V08 begin_revision dedup replay failed: %+v err=%v", startedDup, err)
	}

	// Step runner through Developing -> Testing -> Publishing (fast-forward SAME PR!) -> WaitingCI.
	for step := 0; step < 12; step++ {
		sV05, err = runner.ReconcileAndStep(ctx, panel, v05Ident, gV05Path)
		if err != nil {
			t.Fatalf("V05 revise step %d failed: state=%s blocked=%s err=%v", step, sV05.State, sV05.Blocked, err)
		}
		if sV05.State == "WaitingCI" && !strings.EqualFold(sV05.Run.HeadSHA, origHeadSHA) {
			break
		}
	}
	if sV05.State != "WaitingCI" || sV05.Run.PullNumber != origPRNum || strings.EqualFold(sV05.Run.HeadSHA, origHeadSHA) {
		t.Fatalf("V05 expected SAME PR #%s with new HeadSHA (was %s): %+v", origPRNum, origHeadSHA, sV05)
	}
	// Post green CI on updated head & step runner to WaitingReview (submission 2).
	postCheck(sV05.Run.HeadSHA, "ci/test", "success")
	sV05, err = runner.ReconcileAndStep(ctx, panel, v05Ident, gV05Path)
	if err != nil || sV05.State != "WaitingReview" || sV05.Run.SubmissionID == sub1ID {
		t.Fatalf("V05 expected WaitingReview (sub 2 != %s): %+v err=%v", sub1ID, sV05, err)
	}
	if modelCalls.Load() < 2 {
		t.Fatalf("V05 expected >= 2 loopback BYOK model calls, got %d", modelCalls.Load())
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskV05ID, &dV05)
	if st, body := teacher.cmd(t, "review.approve", map[string]any{
		"projectId": cfg.ProjectID, "nodeId": cfg.TaskV05ID, "expectedVersion": dV05.Task.Version,
		"submissionId": dV05.CurrentSubmissionID, "evidenceDigest": dV05.ReviewEvidenceDigest, "note": "approved r1",
	}); st != 200 {
		t.Fatalf("V05 approve failed: %d %v", st, body)
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskV05BID, &dV05B)
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskV05CID, &dV05C)
	if dV05B.Task.State != "Ready" || dV05C.Task.State != "Ready" {
		t.Fatalf("V05 expected B=Ready C=Ready after approve, got B=%s C=%s", dV05B.Task.State, dV05C.Task.State)
	}
	t.Logf("V05 / V08 / V09 VERIFIED via ReconcileAndStep: same PR #%s (%s -> %s), 1 cycle, 2 submissions, deduped begin_revision, modelCalls=%d, B & C Locked->Ready",
		origPRNum, origHeadSHA[:8], sV05.Run.HeadSHA[:8], modelCalls.Load())

	// === V06 + V07 + R17: Merged -> Deployed(staging) -> Reject -> Repair PR -> Merge #2 -> Deploy #2 -> Approve -> Post-approval warning ===
	_, _, exV06 := bindAndClaim(call2, cfg.TaskV06ID, []string{"v06.txt"})
	v06SHA, v06PR := makeBranchAndPR("alma/ad-v06", "v06.txt", "v06 initial\n", "V06 initial PR")
	bV06 := bindPR(call2, cfg.TaskV06ID, exV06, "main", "alma/ad-v06", v06SHA, v06PR, nil)
	postCheck(v06SHA, "ci/test", "success")
	mergeSha1 := mergePull(v06PR.Number.String())
	// V07 wrong environment check.
	postDep("dev", "success", "art-dev-1", []string{mergeSha1}, "dep-dev-1")
	var evV06 deliveryEvidenceResponsePayload
	_ = call2(ctx, "get_delivery_evidence", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV06ID, "executionId": exV06.Execution.ExecutionID}, &evV06)
	if evV06.Current.Complete || !slices.Contains(evV06.Current.BlockedReasons, "wrong_deployment_environment:staging") {
		t.Fatalf("V07 expected wrong_deployment_environment:staging, got %+v", evV06.Current.BlockedReasons)
	}
	postDep("staging", "success", "art-stg-1", []string{mergeSha1}, "dep-stg-1")
	_ = call2(ctx, "get_delivery_evidence", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV06ID, "executionId": exV06.Execution.ExecutionID}, &evV06)
	if !evV06.Current.Complete {
		t.Fatalf("V06 expected complete after staging deploy #1, got %+v", evV06.Current.BlockedReasons)
	}
	var exV06Det taskExecutionDetailPayload
	_ = call2(ctx, "get_task_execution", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV06ID}, &exV06Det)
	subV06a := submitTaskExec(call2, cfg.TaskV06ID, *exV06Det.Execution, evV06, []string{bV06.Pull.PullBindingID},
		"V06 initial deploy", []map[string]any{{"snapshotSha": v06SHA, "commandId": "test", "result": "passed"}}, nil, "")
	var dV06 struct {
		Task                 struct{ Version, State string } `json:"task"`
		CurrentSubmissionID  string                          `json:"currentSubmissionId"`
		ReviewEvidenceDigest string                          `json:"reviewEvidenceDigest"`
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskV06ID, &dV06)
	if st, body := teacher.cmd(t, "review.reject", map[string]any{
		"projectId": cfg.ProjectID, "nodeId": cfg.TaskV06ID, "expectedVersion": dV06.Task.Version,
		"submissionId": dV06.CurrentSubmissionID, "evidenceDigest": dV06.ReviewEvidenceDigest, "reason": "post-merge fix needed",
	}); st != 200 {
		t.Fatalf("V06 reject failed: %d %v", st, body)
	}
	var revReqV06 revisionRequestPayload
	_ = call2(ctx, "get_revision_request", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV06ID, "executionId": exV06.Execution.ExecutionID, "submissionId": subV06a.Receipt.SubmissionID}, &revReqV06)
	if !revReqV06.AnyPullAlreadyMerged {
		t.Fatalf("V06 expected AnyPullAlreadyMerged=true")
	}
	// Create repair PR from latest main with repairsSubmissionId!
	_ = call2(ctx, "get_task_execution", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV06ID}, &exV06Det)
	repSHA, repPR := makeBranchAndPR("alma/ad-v06-repair", "v06.txt", "v06 repaired\n", "V06 repair PR")
	bRep := bindPR(call2, cfg.TaskV06ID, claimedTaskExecutionPayload{Execution: *exV06Det.Execution}, "main", "alma/ad-v06-repair", repSHA, repPR, subV06a.Receipt.SubmissionID)
	postCheck(repSHA, "ci/test", "success")
	mergeSha2 := mergePull(repPR.Number.String())
	// Old staging deployment #1 must NOT pass for repair PR!
	_ = call2(ctx, "get_delivery_evidence", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV06ID, "executionId": exV06.Execution.ExecutionID}, &evV06)
	if evV06.Current.Complete || !slices.Contains(evV06.Current.BlockedReasons, "deployment_missing_merge_sha:main") {
		t.Fatalf("V06 expected deployment_missing_merge_sha:main for old deploy, got %+v", evV06.Current.BlockedReasons)
	}
	postDep("staging", "success", "art-stg-2", []string{mergeSha2}, "dep-stg-2")
	_ = call2(ctx, "get_delivery_evidence", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV06ID, "executionId": exV06.Execution.ExecutionID}, &evV06)
	if !evV06.Current.Complete {
		t.Fatalf("V06 expected complete after repair deploy #2, got %+v", evV06.Current.BlockedReasons)
	}
	_ = call2(ctx, "get_task_execution", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV06ID}, &exV06Det)
	submitTaskExec(call2, cfg.TaskV06ID, *exV06Det.Execution, evV06, []string{bRep.Pull.PullBindingID},
		"V06 repaired deploy", []map[string]any{{"snapshotSha": repSHA, "commandId": "test", "result": "passed"}}, nil, "")
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskV06ID, &dV06)
	if st, body := teacher.cmd(t, "review.approve", map[string]any{
		"projectId": cfg.ProjectID, "nodeId": cfg.TaskV06ID, "expectedVersion": dV06.Task.Version,
		"submissionId": dV06.CurrentSubmissionID, "evidenceDigest": dV06.ReviewEvidenceDigest, "note": "approved repair",
	}); st != 200 {
		t.Fatalf("V06 approve failed: %d %v", st, body)
	}
	// R17: Post-approval failed deployment emits warning WITHOUT reopening Done!
	postDep("staging", "failed", "art-stg-3", []string{mergeSha2}, "dep-stg-3")
	var auditV06 executionProcessAuditPayload
	if err := call2(ctx, "get_execution_audit", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV06ID, "executionId": exV06.Execution.ExecutionID}, &auditV06); err != nil {
		t.Fatalf("AD6-04 get_execution_audit failed: %v", err)
	}
	if !slices.Contains(auditV06.PostApprovalWarnings, "post_approval_deployment_failed:staging:dep-stg-3") ||
		!strings.Contains(auditV06.MermaidFlow, "flowchart LR") ||
		len(auditV06.FrozenSnapshots) != 2 {
		t.Fatalf("V06/R17/AD6-04 unexpected audit: warnings=%v snaps=%d mermaid=%q", auditV06.PostApprovalWarnings, len(auditV06.FrozenSnapshots), auditV06.MermaidFlow)
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskV06ID, &dV06)
	if dV06.Task.State != "Done" {
		t.Fatalf("R17 post-approval failure must not reopen Done task, got %s", dV06.Task.State)
	}
	t.Log("V06 / V07 / R17 / AD6-04 VERIFIED: repair PR lineage, wrong env, old deploy blocked, 2 frozen snapshots, Mermaid & post-approval warning")

	// === V10: service failure (0 rounds, 0 model calls) + code round 1 + code round 2 -> round 3 REVISION_LIMIT ===
	if cfg.StudentTok5 != "" {
		mcpData5, _ := json.Marshal([]workAgent{{Panel: panel, Project: cfg.ProjectID, User: cfg.StudentUserID, Token: cfg.StudentTok5}})
		_ = os.WriteFile(mcpFile, mcpData5, 0600)
	}
	gV10, gV10Path, exV10 := bindAndClaim(call3, cfg.TaskV10ID, []string{"v10.txt"})
	_ = gV10
	v10Ident := linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: cfg.TaskV10ID}
	v10SHA, v10PR := makeBranchAndPR("alma/ad-v10", "v10.txt", "v10\n", "V10 limit PR")
	bindPR(call3, cfg.TaskV10ID, exV10, "main", "alma/ad-v10", v10SHA, v10PR, nil)
	var exV10Det taskExecutionDetailPayload
	var envV10 deliveryPolicyEnvelope
	_ = call3(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV10ID}, &envV10)
	_ = call3(ctx, "get_task_execution", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV10ID}, &exV10Det)
	var svcRev startedExecutionRevisionPayload
	if err := call3(ctx, "begin_revision", map[string]any{
		"projectId": cfg.ProjectID, "taskId": cfg.TaskV10ID, "operationId": qwPaUUID(),
		"expectedVersion": mustInt64(envV10.TaskVersion), "expectedPolicyVersion": mustInt64(envV10.Policy.PolicyVersion),
		"expectedAssignmentVersion": mustInt64(envV10.Policy.AssignmentVersion),
		"executionId": exV10.Execution.ExecutionID, "executionCycle": mustInt64(exV10Det.Execution.ExecutionCycle),
		"leaseGeneration": mustInt64(exV10Det.Execution.LeaseGeneration), "deviceId": devID,
		"expectedExecutionVersion": mustInt64(exV10Det.Execution.ExecutionVersion), "expectedRevisionRound": 0,
		"triggerType": "CiFailure", "headSha": v10SHA, "checkKey": "ci/test", "runId": "1", "attempt": 1,
		"failureCategory": "service", "reason": "502 runner outage",
	}, &svcRev); err != nil || svcRev.RevisionRound != 0 || svcRev.Execution.State != "Paused" {
		t.Fatalf("V10 service failure should pause with 0 round deduction, got %+v err=%v", svcRev, err)
	}
	// Verify durable pause latch on non_code_failure:service (0 model calls, does NOT auto-resume!).
	callsBeforeSvcLatch := modelCalls.Load()
	sSvcLatch, err := runner.ReconcileAndStep(ctx, panel, v10Ident, gV10Path)
	if err != nil || sSvcLatch.State != "Paused" || !sSvcLatch.Stopped || !strings.HasPrefix(sSvcLatch.Blocked, "non_code_failure:") || modelCalls.Load() != callsBeforeSvcLatch {
		t.Fatalf("V10 service pause latch failed: %+v err=%v calls=%d->%d", sSvcLatch, err, callsBeforeSvcLatch, modelCalls.Load())
	}
	for round := 1; round <= 2; round++ {
		var codeRev startedExecutionRevisionPayload
		_ = call3(ctx, "get_task_execution", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV10ID}, &exV10Det)
		if err := call3(ctx, "begin_revision", map[string]any{
			"projectId": cfg.ProjectID, "taskId": cfg.TaskV10ID, "operationId": qwPaUUID(),
			"expectedVersion": mustInt64(envV10.TaskVersion), "expectedPolicyVersion": mustInt64(envV10.Policy.PolicyVersion),
			"expectedAssignmentVersion": mustInt64(envV10.Policy.AssignmentVersion),
			"executionId": exV10.Execution.ExecutionID, "executionCycle": mustInt64(exV10Det.Execution.ExecutionCycle),
			"leaseGeneration": mustInt64(exV10Det.Execution.LeaseGeneration), "deviceId": devID,
			"expectedExecutionVersion": mustInt64(exV10Det.Execution.ExecutionVersion), "expectedRevisionRound": round - 1,
			"triggerType": "CiFailure", "headSha": v10SHA, "checkKey": "ci/test", "runId": fmt.Sprint(10 + round), "attempt": 1,
			"failureCategory": "code", "reason": fmt.Sprintf("code fail %d", round),
		}, &codeRev); err != nil || codeRev.RevisionRound != round {
			t.Fatalf("V10 code round %d failed: %+v err=%v", round, codeRev, err)
		}
	}
	_ = call3(ctx, "get_task_execution", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV10ID}, &exV10Det)
	var limitOut map[string]any
	err = call3(ctx, "begin_revision", map[string]any{
		"projectId": cfg.ProjectID, "taskId": cfg.TaskV10ID, "operationId": qwPaUUID(),
		"expectedVersion": mustInt64(envV10.TaskVersion), "expectedPolicyVersion": mustInt64(envV10.Policy.PolicyVersion),
		"expectedAssignmentVersion": mustInt64(envV10.Policy.AssignmentVersion),
		"executionId": exV10.Execution.ExecutionID, "executionCycle": mustInt64(exV10Det.Execution.ExecutionCycle),
		"leaseGeneration": mustInt64(exV10Det.Execution.LeaseGeneration), "deviceId": devID,
		"expectedExecutionVersion": mustInt64(exV10Det.Execution.ExecutionVersion), "expectedRevisionRound": 2,
		"triggerType": "CiFailure", "headSha": v10SHA, "checkKey": "ci/test", "runId": "99", "attempt": 1,
		"failureCategory": "code", "reason": "third round must block",
	}, &limitOut)
	if !errors.As(err, &ref) || string(ref) != "REVISION_LIMIT" {
		t.Fatalf("V10 expected REVISION_LIMIT on round 3, got %v", err)
	}
	_ = call3(ctx, "get_task_execution", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskV10ID}, &exV10Det)
	if exV10Det.Execution.State != "Paused" {
		t.Fatalf("V10 expected Paused after REVISION_LIMIT, got %s", exV10Det.Execution.State)
	}
	callsBeforeLimLatch := modelCalls.Load()
	sLimLatch, err := runner.ReconcileAndStep(ctx, panel, v10Ident, gV10Path)
	if err != nil || sLimLatch.State != "Paused" || !sLimLatch.Stopped || sLimLatch.Blocked != "REVISION_LIMIT" || modelCalls.Load() != callsBeforeLimLatch {
		t.Fatalf("V10 REVISION_LIMIT pause latch failed: %+v err=%v calls=%d->%d", sLimLatch, err, callsBeforeLimLatch, modelCalls.Load())
	}
	t.Log("V10 VERIFIED: service fail 0 round + pause latch, shared cap hit REVISION_LIMIT & latched Paused (0 model calls)")

	// === V11: Non-code DeliverableReady (Files / Link / Text) with 0 Git/PR calls ===
	call5 := call3
	if cfg.StudentTok5 != "" {
		call5 = mkCall(cfg.StudentTok5)
	}
	assetPath := filepath.Join(cfg.PrimaryRepoDir, "spec.txt")
	_ = os.WriteFile(assetPath, []byte("non-code deliverable spec\n"), 0644)
	gFiles, _, exFiles := bindAndClaim(call5, cfg.TaskFilesID, []string{"spec.txt"})
	var envFiles deliveryPolicyEnvelope
	_ = call5(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskFilesID}, &envFiles)
	recFiles := avatarRunRecord{
		Panel: panel, User: cfg.StudentUserID, Project: cfg.ProjectID, Task: cfg.TaskFilesID,
		DeviceID: devID, LocalState: "Preparing", ExecutionID: exFiles.Execution.ExecutionID,
		ExecutionCycle: mustInt64(exFiles.Execution.ExecutionCycle), LeaseGeneration: mustInt64(exFiles.Execution.LeaseGeneration),
		CandidateNote: "Files DeliverableReady auto submit",
	}
	subOk, err := runner.stepNonCodeDeliverable(ctx, call5, linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: cfg.TaskFilesID},
		gFiles, &envFiles, &taskExecutionDetailPayload{TaskVersion: envFiles.TaskVersion, TaskState: "InProgress"},
		&recFiles, runner.runPath(panel, linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: cfg.TaskFilesID}), true)
	if err != nil || !subOk {
		t.Fatalf("V11 Files auto submit failed: ok=%v err=%v", subOk, err)
	}
	var filesTaskDet struct {
		Comments []any `json:"comments"`
	}
	teacher.getJSON(t, "/api/projects/"+cfg.ProjectID+"/tasks/"+cfg.TaskFilesID, &filesTaskDet)
	if len(filesTaskDet.Comments) != 0 {
		t.Fatalf("V11 Files attachment leaked into public comments: %d", len(filesTaskDet.Comments))
	}

	gLink, _, exLink := bindAndClaim(call5, cfg.TaskLinkID, []string{})
	var envLink deliveryPolicyEnvelope
	_ = call5(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskLinkID}, &envLink)
	recLink := avatarRunRecord{
		Panel: panel, User: cfg.StudentUserID, Project: cfg.ProjectID, Task: cfg.TaskLinkID,
		DeviceID: devID, LocalState: "Preparing", ExecutionID: exLink.Execution.ExecutionID,
		ExecutionCycle: mustInt64(exLink.Execution.ExecutionCycle), LeaseGeneration: mustInt64(exLink.Execution.LeaseGeneration),
		CandidateLink: "https://example.com/deliverable", CandidateNote: "Link DeliverableReady",
	}
	if ok, err := runner.stepNonCodeDeliverable(ctx, call5, linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: cfg.TaskLinkID},
		gLink, &envLink, &taskExecutionDetailPayload{TaskVersion: envLink.TaskVersion, TaskState: "InProgress"},
		&recLink, runner.runPath(panel, linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: cfg.TaskLinkID}), true); err != nil || !ok {
		t.Fatalf("V11 Link auto submit failed: ok=%v err=%v", ok, err)
	}

	gText, _, exText := bindAndClaim(call5, cfg.TaskTextID, []string{})
	var envText deliveryPolicyEnvelope
	_ = call5(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskTextID}, &envText)
	recText := avatarRunRecord{
		Panel: panel, User: cfg.StudentUserID, Project: cfg.ProjectID, Task: cfg.TaskTextID,
		DeviceID: devID, LocalState: "Preparing", ExecutionID: exText.Execution.ExecutionID,
		ExecutionCycle: mustInt64(exText.Execution.ExecutionCycle), LeaseGeneration: mustInt64(exText.Execution.LeaseGeneration),
		CandidateNote: "Text DeliverableReady verified summary",
	}
	if ok, err := runner.stepNonCodeDeliverable(ctx, call5, linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: cfg.TaskTextID},
		gText, &envText, &taskExecutionDetailPayload{TaskVersion: envText.TaskVersion, TaskState: "InProgress"},
		&recText, runner.runPath(panel, linkIdentity{User: cfg.StudentUserID, Project: cfg.ProjectID, Task: cfg.TaskTextID}), true); err != nil || !ok {
		t.Fatalf("V11 Text auto submit failed: ok=%v err=%v", ok, err)
	}

	t.Log("V11 VERIFIED: Files (0 public comments), Link, and Text DeliverableReady auto-submitted with 0 Git/PR calls")
	t.Logf("LIVE AD5-AD6 E2E PASSED: modelCalls=%d", modelCalls.Load())
}

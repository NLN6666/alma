//go:build !js

package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCollabAvatarClassifyAndRedactCiLog(t *testing.T) {
	raw := "\x1b[31mERROR\x1b[0m Bearer supersecret123456 token ghp_secret999999 cpat_abcdefghijklmnop https://alice:pw@gitea.local/repo.git\n502 Bad Gateway from runner"
	redacted := redactCiLogSecrets(raw, "explicit-tok-xyz")
	if strings.Contains(redacted, "supersecret123456") || strings.Contains(redacted, "ghp_secret999999") ||
		strings.Contains(redacted, "cpat_abcdefghijklmnop") || strings.Contains(redacted, "alice:pw@") ||
		strings.Contains(redacted, "\x1b[") {
		t.Fatalf("secret or ANSI leaked in redacted log: %q", redacted)
	}

	cases := []struct {
		name   string
		status int
		result string
		log    string
		want   string
	}{
		{"http 401 credential", 401, "failure", "", "credential"},
		{"log bad creds", 200, "failure", "fatal: Authentication failed for repo", "credential"},
		{"http 503 service", 503, "failure", "", "service"},
		{"log runner lost", 200, "failure", "error: runner lost during step", "service"},
		{"log enospc env", 200, "failure", "ENOSPC: no space left on device", "environment"},
		{"test assertion code", 200, "failure", "AssertionError [ERR_ASSERTION]: -1 !== 5", "code"},
		{"warning env", 200, "warning", "deprecated warning", "environment"},
	}
	for _, tc := range cases {
		got, _ := classifyCiFailure(tc.status, checkRunPayload{CheckKey: "ci/test", Result: tc.result}, tc.log)
		if got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestCollabAvatarAd5Ad6ContractFixtureDecode(t *testing.T) {
	path := filepath.Join("..", "..", "..", "shared", "lib", "__fixtures__", "collabAutomatedDelivery.v1.cases.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read shared fixture: %v", err)
	}
	var doc struct {
		SchemaVersion int    `json:"schemaVersion"`
		FixtureVer    string `json:"fixtureVersion"`
		Cases         []struct {
			ID string `json:"id"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if doc.SchemaVersion != 1 || doc.FixtureVer != "ad6-v1" || len(doc.Cases) != 16 {
		t.Fatalf("unexpected fixture header: schema=%d ver=%s cases=%d", doc.SchemaVersion, doc.FixtureVer, len(doc.Cases))
	}
}

func TestCollabAvatarNonCodeFilesStagesSubmissionOnly(t *testing.T) {
	tmp := t.TempDir()
	asset := filepath.Join(tmp, "design.png")
	if err := os.WriteFile(asset, []byte("fake-png-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	var destinations []string
	var submittedArgs map[string]any
	r := &avatarRunner{
		StoreDir:       filepath.Join(tmp, "store"),
		DeviceID:       "dev-1",
		PrimaryRepoDir: tmp,
		NowFn:          func() time.Time { return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC) },
		TrustChecker:   func(string) bool { return true },
	}
	i := linkIdentity{User: "u1", Project: "p1", Task: "t1"}
	execID := "u1"
	g := defaultAvatarGrant("https://panel.local/", i, "dev-1")
	g.Status = "Active"
	g.ExpiresAt = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	g.WritablePaths = []string{"design.png"}
	g.PreauthorizedActions = map[string]bool{"upload_files": true, "submit_review": true}
	policy := &deliveryPolicyEnvelope{
		SchemaVersion:    1,
		ExecutionEnabled: true,
		Deliverable:      "Files",
		Policy: &deliveryPolicyPayload{
			Mode: "Agent", PolicyVersion: "1", AssignmentVersion: "1", Deliverable: "Files",
			ExecutorMemberID: &execID,
			Timing:           "DeliverableReady", AllowedActions: []string{"upload_files", "submit_review"},
		},
	}
	execDetail := &taskExecutionDetailPayload{TaskVersion: "2", TaskState: "InProgress"}
	rec := avatarRunRecord{
		Panel: "https://panel.local/", User: "u1", Project: "p1", Task: "t1",
		DeviceID: "dev-1", LocalState: "Preparing", ExecutionID: "e1", ExecutionCycle: 1, LeaseGeneration: 1,
	}
	call := func(_ context.Context, tool string, args any, out any) error {
		m := args.(map[string]any)
		switch tool {
		case "post_file":
			destinations = append(destinations, m["destination"].(string))
			return json.Unmarshal([]byte(`{"fileId":"f-1","name":"design.png","size":14,"destination":"submission","attached":false}`), out)
		case "get_delivery_evidence":
			return json.Unmarshal([]byte(`{"schemaVersion":1,"current":{"evidenceId":"ev-1","evidenceVersion":"1","digest":"abcd","complete":true,"blockedReasons":[]}}`), out)
		case "submit_execution":
			submittedArgs = m
			return json.Unmarshal([]byte(`{"operationId":"op-1","receipt":{"submissionId":"sub-1"},"executionVersion":"3","state":"WaitingReview"}`), out)
		}
		return nil
	}
	// An upload with an existing staging record still needs a durable intent.
	failed := rec
	failed.StagedFiles = []avatarStagedFile{{RelPath: "design.png", Name: "design.png", UploadID: qwPaUUID()}}
	if _, err := r.stepNonCodeDeliverable(t.Context(), call, i, g, policy, execDetail, &failed, filepath.Join(asset, "run.json"), true); err == nil || len(destinations) != 0 || submittedArgs != nil {
		t.Fatal("a failed intent write must stop before upload or submission")
	}
	submitted, err := r.stepNonCodeDeliverable(context.Background(), call, i, g, policy, execDetail, &rec, r.runPath("https://panel.local/", i), true)
	if err != nil || !submitted {
		t.Fatalf("stepNonCodeDeliverable failed: submitted=%v err=%v", submitted, err)
	}
	if len(destinations) != 1 || destinations[0] != "submission" {
		t.Fatalf("expected post_file destination='submission' only, got %v", destinations)
	}
	if submittedArgs["link"] != nil {
		t.Fatalf("Files delivery should not carry a link: %+v", submittedArgs)
	}
	if ids, ok := submittedArgs["attachmentIds"].([]string); !ok || len(ids) != 1 || ids[0] != "f-1" {
		t.Fatalf("expected attachmentIds=[f-1], got %+v", submittedArgs["attachmentIds"])
	}
}

func TestCollabAvatarFetchBoundedCiLogHostGuard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("should not forward Gitea token to non-Gitea CI host")
		}
		_, _ = w.Write([]byte("AssertionError: expected 5 got -1"))
	}))
	defer srv.Close()
	gc := &avatarGitClient{
		cred:       &avatarGitCred{Host: "http://gitea.local", User: "u", Token: "secret-tok"},
		httpClient: srv.Client(),
	}
	// Untrusted host must be skipped cleanly.
	txt, _, err := fetchBoundedCiLog(context.Background(), gc, checkRunPayload{
		Provider: "gitea.status", CheckKey: "ci/test", URL: srv.URL + "/logs/1",
	}, "other-host.invalid")
	if err != nil || txt != "" {
		t.Fatalf("expected untrusted host to return empty log, got txt=%q err=%v", txt, err)
	}
	// Allowed CI host fetches without leaking Gitea token.
	allowedHost := strings.TrimPrefix(srv.URL, "http://")
	txt, st, err := fetchBoundedCiLog(context.Background(), gc, checkRunPayload{
		Provider: "gitea.status", CheckKey: "ci/test", URL: srv.URL + "/logs/1",
	}, allowedHost)
	if err != nil || st != 200 || !strings.Contains(txt, "AssertionError") {
		t.Fatalf("expected CI log fetch on allowed host, got st=%d txt=%q err=%v", st, txt, err)
	}
}

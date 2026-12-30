package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/deliveryhost"
)

// TestP12RealServerSSEUnlockTriggersSingleClaimBeforePoll proves Question B end-to-end:
//   - Real compiled Windows alma-delivery.exe --stdio-v1 supervised by real server.New/Router
//   - Isolated counting loopback CollabPanel MCP + SSE servers
//   - Scope registered & backgrounded via real HTTP /api/delivery/scopes & /foreground
//   - SSE subscribed via real HTTP /api/delivery/events/subscribe (ZERO manual event_hint!)
//   - Task starts Locked (0 claims), unlocks ONLY via upstream SSE push, and asserts
//     claim_task_execution == 1 well before the periodic poll interval (and stays 1).
func TestP12RealServerSSEUnlockTriggersSingleClaimBeforePoll(t *testing.T) {
	workerSrc := strings.TrimSpace(os.Getenv("ALMA_TEST_DELIVERY_BIN"))
	if workerSrc == "" {
		t.Skip("ALMA_TEST_DELIVERY_BIN not set")
	}

	var mu sync.Mutex
	taskState := "Locked"
	var claimCalls atomic.Int32
	unlockCh := make(chan struct{})
	sseDone := make(chan struct{})

	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/events" {
			flusher, _ := w.(http.Flusher)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher.Flush()
			select {
			case <-unlockCh:
				fmt.Fprint(w, "event: task.unlocked\nid: sse-u-1\ndata: {\"type\":\"task.unlocked\",\"taskId\":\"task-sse-1\",\"cursor\":\"sse-u-1\",\"snapshotVersion\":2,\"reason\":\"dep_done\"}\n\n")
				flusher.Flush()
			case <-r.Context().Done():
				return
			case <-sseDone:
				return
			}
			select {
			case <-r.Context().Done():
			case <-sseDone:
			}
			return
		}

		var req struct {
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		mu.Lock()
		st := taskState
		mu.Unlock()

		var v map[string]any
		switch req.Params.Name {
		case "whoami":
			v = map[string]any{
				"userId": "u-sse",
				"token":  map[string]any{"scopes": []string{"panel:read", "panel:write"}, "projectIds": []string{"proj-sse"}},
			}
		case "list_ready_assignments":
			items := []map[string]any{}
			if st == "Ready" {
				items = append(items, map[string]any{"projectId": "proj-sse", "taskId": "task-sse-1"})
			}
			v = map[string]any{"schemaVersion": 1, "items": items}
		case "get_delivery_policy":
			v = map[string]any{
				"schemaVersion": 1, "projectId": "proj-sse", "taskId": "task-sse-1",
				"taskVersion": "1", "assignmentVersion": "1",
				"deliverable": "PullRequest", "executionEnabled": true,
				"policy": map[string]any{
					"mode": "Agent", "policyVersion": "1", "assignmentVersion": "1",
					"deliverable": "PullRequest", "executorMemberId": "u-sse",
					"allowedActions": []string{"read_context", "claim", "generate_code", "run_tests"},
				},
			}
		case "get_task_execution":
			var execObj any
			if st == "InProgress" {
				execObj = map[string]any{
					"executionId": "exec-sse-1", "executionCycle": "1", "executionVersion": "1",
					"memberId": "u-sse", "deviceId": "dev-sse", "leaseGeneration": "1",
					"leaseExpiresAt": time.Now().UTC().Add(2 * time.Minute).Format(time.RFC3339), "state": "Preparing",
				}
			}
			v = map[string]any{
				"schemaVersion": 1, "projectId": "proj-sse", "taskId": "task-sse-1", "taskVersion": "1",
				"taskState": st, "currentExecutionCycle": "1", "execution": execObj,
				"serverTime": time.Now().UTC().Format(time.RFC3339),
			}
		case "claim_task_execution":
			claimCalls.Add(1)
			mu.Lock()
			taskState = "InProgress"
			mu.Unlock()
			v = map[string]any{"execution": map[string]any{
				"executionId": "exec-sse-1", "executionCycle": "1", "executionVersion": "1",
				"memberId": "u-sse", "deviceId": "dev-sse", "leaseGeneration": "1",
				"leaseExpiresAt": time.Now().UTC().Add(2 * time.Minute).Format(time.RFC3339), "state": "Preparing",
			}}
		default:
			v = map[string]any{"ok": true}
		}
		payload, _ := json.Marshal(v)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": 1,
			"result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(payload)}}},
		})
	}))
	defer func() {
		close(sseDone)
		panelSrv.CloseClientConnections()
		panelSrv.Close()
	}()

	dataDir := t.TempDir()
	storeDir := filepath.Join(dataDir, "collab-avatars")
	_ = os.MkdirAll(storeDir, 0o700)
	panelURL := panelSrv.URL + "/"

	// Write a legal standalone grant JSON matching Charlie's desktop-native/internal/delivery format.
	worktreeDir := filepath.Join(dataDir, "wt")
	_ = os.MkdirAll(worktreeDir, 0o700)
	grantPath := filepath.Join(storeDir, "grant-proj-sse.json")
	grantDoc := map[string]any{
		"grantId":             "g-sse-1",
		"grantVersion":        1,
		"agentId":             "alma-avatar",
		"deviceId":            "dev-sse",
		"panel":               panelURL,
		"user":                "u-sse",
		"project":             "proj-sse",
		"task":                "task-sse-1",
		"expiresAt":           time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339),
		"pilotMode":           "Assisted",
		"leavePolicy":         "AcceptNewTasks",
		"revisionLimit":       2,
		"status":              "Active",
		"allowOnLockScreen":   false,
		"preparingCheckpoint": false,
		"preauthorizedActions": map[string]bool{
			"read_context": true, "call_model": true, "edit_local": true, "run_tests": true,
			"git_commit": true, "git_push": true, "create_or_reuse_pr": true,
			"submit_review": true, "upload_files": true, "revise_on_ci": true, "revise_on_rejection": true,
		},
	}
	grantRaw, _ := json.Marshal(grantDoc)
	if err := os.WriteFile(grantPath, grantRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	mcpPath := filepath.Join(dataDir, "mcp-sse.json")
	mcpRaw, _ := json.Marshal([]map[string]any{
		{"panel": panelURL, "user": "u-sse", "project": "proj-sse", "token": "cpat_sse"},
	})
	if err := os.WriteFile(mcpPath, mcpRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ALMA_AVATAR_MCP_FILE", mcpPath)

	db := openTestSQLite(t, filepath.Join(dataDir, "alma.db"))
	s := New(Config{
		PublicPort:           0,
		Routes:               "delivery,native-power",
		DataDir:              dataDir,
		DeliveryControlToken: testControlToken,
	})
	s.db = db
	s.Delivery.host = deliveryhost.NewWithBinaryForTest(deliveryhost.Config{
		Enabled:          true,
		UserRef:          "u-sse",
		ProfileRef:       "prof-sse",
		DataDir:          dataDir,
		LockDir:          filepath.Join(dataDir, "delivery-locks"),
		InitialGen:       1,
		HandshakeTimeout: 5 * time.Second,
		StopTimeout:      3 * time.Second,
	}, workerSrc)
	t.Cleanup(s.Delivery.Stop)
	s.Delivery.Start(context.Background(), db)

	if !s.Delivery.host.Ready() || !s.Delivery.reconciled {
		t.Fatalf("worker not ready/reconciled: ready=%v reconciled=%v", s.Delivery.host.Ready(), s.Delivery.reconciled)
	}

	key := map[string]any{
		"instanceId": panelURL, "userId": "u-sse", "projectId": "proj-sse", "deviceId": "dev-sse", "memberEpoch": 1,
	}
	// 1. Register scope via real HTTP /api/delivery/scopes.
	regRec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": key, "taskId": "task-sse-1", "panelGrantVersion": 1, "grantRef": grantPath,
		"mode": "assist", "leavePolicy": "accept_new", "userConfirmed": true, "confirmSummary": "confirm:assist",
	})
	if regRec.Code != http.StatusOK {
		t.Fatalf("register scope failed: %d %s", regRec.Code, regRec.Body.String())
	}

	// 2. Bind renewable_project session via real HTTP /api/delivery/scopes/session BEFORE subscribing.
	bindRec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes/session", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": key,
		"session": map[string]any{
			"sessionRef": "sess_sse_1",
			"kind":       "renewable_project",
			"allowSse":   true,
			"allowRead":  true,
			"allowWrite": false,
			"renewable":  true,
			"expiresAt":  time.Now().UTC().Add(1 * time.Hour).Format(time.RFC3339),
		},
	})
	if bindRec.Code != http.StatusOK {
		t.Fatalf("bind renewable_project session failed: %d %s", bindRec.Code, bindRec.Body.String())
	}

	// 3. Simulate entering then leaving the project page via real HTTP /api/delivery/scopes/foreground.
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes/foreground", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": key, "windowRef": "win-1", "active": true, "leaseSeconds": 45,
	}); rec.Code != http.StatusOK {
		t.Fatalf("foreground on failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/scopes/foreground", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": key, "windowRef": "win-1", "active": false, "reason": "switch_chat",
	}); rec.Code != http.StatusOK {
		t.Fatalf("foreground off failed: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Subscribe real SSE proxy (ZERO manual event_hint!).
	if rec := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/events/subscribe", testControlToken, "127.0.0.1:50000", nil, map[string]any{
		"key": key, "panelUrl": panelSrv.URL, "credentialKind": "project_session", "sessionToken": "sess_sse_1", "leaseSeconds": 300,
	}); rec.Code != http.StatusOK {
		t.Fatalf("events subscribe failed: %d %s", rec.Code, rec.Body.String())
	}

	// Wait for SSE connected.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/events/status?instanceId="+panelURL+"&userId=u-sse&deviceId=dev-sse", testControlToken, "127.0.0.1:50000", nil, nil)
		if strings.Contains(st.Body.String(), `"connected"`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Verify 0 claims while Locked.
	time.Sleep(250 * time.Millisecond)
	if got := claimCalls.Load(); got != 0 {
		t.Fatalf("expected 0 claims while Locked, got %d", got)
	}

	// 4. Flip panel state to Ready and push SSE unlock event!
	start := time.Now()
	mu.Lock()
	taskState = "Ready"
	mu.Unlock()
	close(unlockCh)

	claimDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(claimDeadline) {
		if claimCalls.Load() >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	elapsed := time.Since(start)
	got := claimCalls.Load()
	if got != 1 {
		evSt := doDeliveryReq(t, s, http.MethodGet, "/api/delivery/events/status?instanceId="+panelURL+"&userId=u-sse&deviceId=dev-sse", testControlToken, "127.0.0.1:50000", nil, nil)
		wSt := doDeliveryReq(t, s, http.MethodPost, "/api/delivery/command", testControlToken, "127.0.0.1:50000", nil, map[string]any{
			"key": key,
			"command": map[string]any{
				"v": 1, "kind": "command", "commandId": "diag-status", "scopeRef": "global",
				"expectedGeneration": s.Delivery.host.Generation(), "expectedGrantVersion": 0, "action": "status",
				"payload": map[string]any{"panel": panelURL, "user": "u-sse", "allowedProjects": []string{"proj-sse"}},
			},
		})
		t.Fatalf("SSE unlock claim failed: got claimCalls=%d after %v\nevStatus=%s\nworkerStatus=%s", got, elapsed, evSt.Body.String(), wSt.Body.String())
	}
	time.Sleep(350 * time.Millisecond)
	if final := claimCalls.Load(); final != 1 {
		t.Fatalf("expected exactly 1 claim after SSE unlock, got %d", final)
	}
	t.Logf("PASS: SSE unlock claimed task-sse-1 exactly once in %v (well before periodic poll)", elapsed)
}

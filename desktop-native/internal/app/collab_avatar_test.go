package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabAvatarSharedFixtureContract(t *testing.T) {
	path := filepath.Join("..", "..", "..", "shared", "lib", "__fixtures__", "collabAutomatedDelivery.v1.cases.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read shared fixture: %v", err)
	}
	var doc struct {
		SchemaVersion int `json:"schemaVersion"`
		Cases         []struct {
			ID                    string                 `json:"id"`
			Response              deliveryPolicyEnvelope `json:"response"`
			Error                 deliveryErrorEnvelope  `json:"error"`
			UnknownSchemaEnvelope deliveryPolicyEnvelope `json:"unknownSchemaEnvelope"`
			UnknownEnumEnvelope   deliveryPolicyEnvelope `json:"unknownEnumEnvelope"`
			BindRequest           struct {
				BoundRepositoryID json.Number `json:"boundRepositoryId"`
			} `json:"bindRequest"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal shared fixture: %v", err)
	}
	if doc.SchemaVersion != 1 || len(doc.Cases) != 16 {
		t.Fatalf("unexpected fixture header: v=%d len=%d", doc.SchemaVersion, len(doc.Cases))
	}
	for _, tc := range doc.Cases {
		switch tc.ID {
		case "c01_manual_default_and_hidden_downstream":
			adapted := adaptDeliveryEnvelope(tc.Response)
			if adapted.AutomationDisabled || tc.Response.ExecutionEnabled {
				t.Fatalf("manual case failed: %+v %+v", adapted, tc.Response)
			}
			for _, n := range tc.Response.DownstreamImpact {
				if n.NodeID == "55555555-5555-4555-8555-555555555555" {
					t.Fatal("hidden downstream leaked")
				}
			}
		case "ad1_grant_bind_revoke_and_operation_mismatch":
			if tc.BindRequest.BoundRepositoryID.String() != "9007199254740993" {
				t.Fatalf("64-bit repositoryId truncated: %s", tc.BindRequest.BoundRepositoryID)
			}
		case "ad1_execution_entry_closed":
			if tc.Error.Code != "EXECUTION_DISABLED" || tc.Error.Retryable {
				t.Fatalf("unexpected AD1 closed error: %+v", tc.Error)
			}
		case "ad0_evidence_invalidation_and_unknown_enum_downgrade":
			a1 := adaptDeliveryEnvelope(tc.UnknownSchemaEnvelope)
			a2 := adaptDeliveryEnvelope(tc.UnknownEnumEnvelope)
			if !a1.AutomationDisabled || !a1.FallbackManual || a1.Reason != "unsupported_schema_version" {
				t.Fatalf("unknown schema did not downgrade: %+v", a1)
			}
			if !a2.AutomationDisabled || !a2.FallbackManual || a2.Reason != "unknown_delivery_timing" {
				t.Fatalf("unknown enum did not downgrade: %+v", a2)
			}
		}
	}
}

func TestCollabAvatarAuthorityAndTokenGuards(t *testing.T) {
	ctx := context.Background()
	id := linkIdentity{User: "u-1", Project: "p-1", Task: "t-1"}
	mkCall := func(scopes []string, projects []string) avatarCallFn {
		return func(_ context.Context, name string, _ any, out any) error {
			if name != "whoami" {
				t.Fatalf("unexpected call %s", name)
			}
			b, _ := json.Marshal(map[string]any{
				"userId": "u-1",
				"token":  map[string]any{"scopes": scopes, "projectIds": projects},
			})
			return json.Unmarshal(b, out)
		}
	}
	if err := verifyAvatarToken(ctx, mkCall([]string{"panel:read"}, []string{"p-1"}), id); err != errAvatarReadOnly {
		t.Fatalf("expected read-only rejection, got %v", err)
	}
	if err := verifyAvatarToken(ctx, mkCall([]string{"panel:read", "panel:write", "panel:manage"}, []string{"p-1"}), id); err != errAvatarManageDeny {
		t.Fatalf("expected manage rejection, got %v", err)
	}
	if err := verifyAvatarToken(ctx, mkCall([]string{"panel:read", "panel:write"}, []string{"p-other"}), id); err != errAvatarAuth {
		t.Fatalf("expected cross-project rejection, got %v", err)
	}
	if err := verifyAvatarToken(ctx, mkCall([]string{"panel:read", "panel:write"}, []string{"p-1"}), id); err != nil {
		t.Fatalf("valid single-project non-manage token rejected: %v", err)
	}

	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	execID := "u-1"
	dispID := "d-1"
	branch := "main"
	bindingID := "b-1"
	repoID := json.Number("42")
	g := defaultAvatarGrant("https://panel.invalid/", id, "dev-1")
	g.Status = "Active"
	g.ExpiresAt = now.Add(24 * time.Hour).Format(time.RFC3339)
	g.BoundPolicyVersion = "1"
	g.BoundAssignmentVersion = "1"
	g.BoundExecutionCycle = "1"
	g.BoundDeliverable = "PullRequest"
	g.BoundBindingID = bindingID
	g.BoundRepositoryID = "42"
	g.BoundTargetBranch = "main"
	g.ProviderEndpointHost = "api.openai.com"
	g.AllowedDispatchers = []string{dispID}
	g.PreauthorizedActions["read_context"] = true

	otherBranch := "release"
	policy := &deliveryPolicyEnvelope{
		SchemaVersion:    1,
		ExecutionEnabled: false,
		Policy: &deliveryPolicyPayload{
			Mode:              "Agent",
			PolicyVersion:     "2",
			AssignmentVersion: "1",
			DispatcherID:      &dispID,
			ExecutorMemberID:  &execID,
			Deliverable:       "PullRequest",
			Timing:            "ChecksPassed",
			AllowedActions:    []string{"read_context", "call_model"},
			BindingID:         &bindingID,
			RepositoryID:      &repoID,
			TargetBranch:      &otherBranch,
		},
	}

	verdict := evaluateAvatarAuthority(avatarAuthorityInput{
		Grant:          g,
		Policy:         policy,
		Now:            now,
		Action:         "call_model",
		DeviceID:       "dev-1",
		WorkspaceTrust: false,
		CurrentHost:    "api.other.invalid",
		TokenValid:     true,
		ExecutionCycle: "2",
	})
	if verdict.Allowed || verdict.ModelCallsPermitted || !verdict.FallbackToManualConfirm {
		t.Fatalf("unexpected verdict: %+v", verdict)
	}
	for _, want := range []string{
		"EXECUTION_DISABLED", "workspace_untrusted", "model_recipient_changed",
		"action_not_preauthorized", "policy_version_changed", "target_branch_changed", "execution_cycle_changed",
	} {
		if !slices.Contains(verdict.BlockedReasons, want) {
			t.Fatalf("missing reason %s in %+v", want, verdict.BlockedReasons)
		}
	}

	// Budget exhausted or unknown must block without permitting model calls.
	g.BudgetUnknown = true
	v2 := evaluateAvatarAuthority(avatarAuthorityInput{Grant: g, Now: now, DeviceID: "dev-1", WorkspaceTrust: true, TokenValid: true})
	if !slices.Contains(v2.BlockedReasons, "BUDGET_UNKNOWN") || v2.ModelCallsPermitted {
		t.Fatalf("budget unknown failed: %+v", v2)
	}
	g.BudgetUnknown = false
	g.UsedModelRequests = g.MaxModelRequests
	v3 := evaluateAvatarAuthority(avatarAuthorityInput{Grant: g, Now: now, DeviceID: "dev-1", WorkspaceTrust: true, TokenValid: true})
	if !slices.Contains(v3.BlockedReasons, "BUDGET_EXHAUSTED") || v3.ModelCallsPermitted {
		t.Fatalf("budget exhausted failed: %+v", v3)
	}
	_ = branch
}

func TestCollabAvatarOfflineRevokeAndIdempotentSync(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "grant.json")
	id := linkIdentity{User: "u-1", Project: "p-1", Task: "t-1"}
	g := defaultAvatarGrant("https://panel.invalid/", id, "11111111-1111-4111-8111-111111111111")
	g.Status = "Active"
	g.GrantVersion = 1

	revoked, err := revokeAvatarGrantLocal(path, g, "offline_stop")
	if err != nil {
		t.Fatal(err)
	}
	if revoked.Status != "Revoked" || revoked.PendingSyncOp != "revoke" || !validLinkID.MatchString(revoked.PendingOperationID) {
		t.Fatalf("offline revoke did not persist intent: %+v", revoked)
	}
	var seenOpIDs []string
	// First sync fails offline: keep PendingSyncOp & exact same operationId.
	failCall := func(_ context.Context, name string, args any, _ any) error {
		if name == "revoke_execution_grant" {
			seenOpIDs = append(seenOpIDs, args.(map[string]any)["operationId"].(string))
		}
		return errAvatarAuth
	}
	afterFail, synced, err := syncRevokeAvatarGrant(t.Context(), failCall, path, revoked, id)
	if synced || err == nil || afterFail.PendingSyncOp != "revoke" || afterFail.PendingOperationID != revoked.PendingOperationID {
		t.Fatalf("failed sync lost pending revoke: %+v synced=%v err=%v", afterFail, synced, err)
	}
	// Reconnect sync checks get_operation_result and sees Succeeded -> clears pending cleanly.
	okCall := func(_ context.Context, name string, args any, out any) error {
		if name == "get_operation_result" {
			seenOpIDs = append(seenOpIDs, args.(map[string]any)["operationId"].(string))
			return json.Unmarshal([]byte(`{"schemaVersion":1,"status":"Succeeded"}`), out)
		}
		t.Fatalf("should not blindly replay succeeded op: %s", name)
		return nil
	}
	afterOk, synced, err := syncRevokeAvatarGrant(t.Context(), okCall, path, afterFail, id)
	if !synced || err != nil || afterOk.PendingSyncOp != "" || len(seenOpIDs) != 2 || seenOpIDs[0] != seenOpIDs[1] {
		t.Fatalf("reconnect sync mismatch: %+v synced=%v err=%v ops=%v", afterOk, synced, err, seenOpIDs)
	}
}

func TestCollabAvatarWritablePathValidation(t *testing.T) {
	if paths, err := validateAvatarWritablePaths("src/app\ncmd/main.go\n"); err != nil || len(paths) != 2 {
		t.Fatalf("valid paths rejected: %v %v", paths, err)
	}
	for _, bad := range []string{"../escape", ".git/config", "/abs/path", "C:/win", "-flag"} {
		if _, err := validateAvatarWritablePaths(bad); err == nil {
			t.Fatalf("expected rejection for %q", bad)
		}
	}
}

func TestCollabAvatarViewAndCancelMakesZeroCalls(t *testing.T) {
	t.Setenv("ALMA_DISABLE_COLLAB_AVATAR", "")
	a, _ := liveApp()
	a.collab.panel = "https://panel.invalid/"
	a.client = api.NewClient("http://127.0.0.1:23001")
	id := linkIdentity{User: "11111111-1111-4111-8111-111111111111", Project: "22222222-2222-4222-8222-222222222222", Task: "33333333-3333-4333-8333-333333333333"}
	d := &avatarDesk{
		loaded: true,
		grant:  defaultAvatarGrant(a.collab.panel, id, "44444444-4444-4444-8444-444444444444"),
	}
	d.grant.ProviderName = "OpenAI"
	d.grant.ProviderType = "openai"
	d.grant.ProviderEndpointHost = "api.openai.com"
	f := &linkFlow{target: id, avatar: d, tree: linkTree{Root: "root-1", RootPath: "D:/repo"}}

	tt := ui.NewTester(func(c *ui.Context) { a.avatarView(c, theme.Light(), f) }, 1050, 2200)
	tt.Frame()
	tt.Frame()
	joined := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(joined, "可写文件的内容") || !strings.Contains(joined, "api.openai.com") {
		t.Fatalf("missing file / recipient disclosures:\n%s", joined)
	}
	for _, label := range []string{"运行测试命令", "任务标题", "1 轮", "7 天", "预览授权"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		tt.Frame()
	}
	if !d.grant.PreauthorizedActions["run_tests"] || d.grant.ReadableRefs["title"] || d.grant.RevisionLimit != 1 || d.grant.LifetimeDays != 7 {
		t.Fatal("selection did not reach preview")
	}
	if _, ok := tt.Find("运行测试命令"); !ok || strings.Contains(strings.Join(tt.Texts(), "\n"), "任务标题") {
		t.Fatal("preview disagrees with selected permissions", tt.Texts())
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if d.confirmOp != "" || f.busy || !strings.Contains(d.notice, "未发送请求") {
		t.Fatalf("cancel did not cleanly abort: op=%q busy=%v notice=%q", d.confirmOp, f.busy, d.notice)
	}
}

func TestCollabAvatarResponsiveForm(t *testing.T) {
	t.Setenv("ALMA_SWARM_FILE", filepath.Join(t.TempDir(), "profile.json"))
	t.Setenv("ALMA_DISABLE_SWARM", "")
	for _, tc := range []struct {
		name string
		w, h int
		p    *theme.Palette
	}{
		{"dark", 1568, 940, theme.Dark()}, {"light", 430, 2050, theme.Light()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := liveApp()
			a.collab.panel = "https://panel.invalid/"
			id := linkIdentity{User: qwPaUUID(), Project: qwPaUUID(), Task: qwPaUUID(), URL: "https://git.invalid/team/repo"}
			d := &avatarDesk{loaded: true, grant: defaultAvatarGrant(a.collab.panel, id, qwPaUUID())}
			d.grant.WorkspaceRootPath = "D:/Projects/Example"
			f := &linkFlow{target: id, avatar: d}
			tt := ui.NewTester(func(c *ui.Context) { a.avatarView(c, tc.p, f) }, tc.w, tc.h)
			tt.Frame()
			tt.Frame()
			left, ok := tt.Find("执行设置")
			right, found := tt.Find("模型可见资料")
			if !ok || !found || tc.w > 1000 && right.X <= left.X+250 || tc.w < 500 && right.Y <= left.Y+250 {
				t.Fatal(left, right, tt.Texts())
			}
			for _, label := range []string{"选择项目 Bot 或负责人", "附件名称与大小", "驳回后自动修订", "90 天", "预览授权"} {
				r, ok := tt.Find(label)
				if !ok || r.X < 0 || r.X+r.W > float32(tc.w) || r.W > 320 {
					t.Fatalf("%s: %v", label, r)
				}
			}
			if dir := os.Getenv("ALMA_BOT_SHOTS"); dir != "" {
				file, err := os.Create(filepath.Join(dir, "avatar-"+tc.name+".png"))
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				if err := png.Encode(file, tt.Image()); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestCollabAvatarLivePanelIntegration(t *testing.T) {
	cfgPath := os.Getenv("ALMA_LIVE_PANEL_E2E_FILE")
	if cfgPath == "" {
		t.Skip("ALMA_LIVE_PANEL_E2E_FILE not set")
	}
	phase := os.Getenv("ALMA_LIVE_PANEL_PHASE")
	stateDir := os.Getenv("ALMA_LIVE_PANEL_STATE_DIR")
	if stateDir == "" {
		stateDir = t.TempDir()
	}
	var cfg struct {
		PanelURL         string `json:"panelUrl"`
		CertPemPath      string `json:"certPemPath"`
		UserID           string `json:"userId"`
		ProjectID        string `json:"projectId"`
		TaskID           string `json:"taskId"`
		TaskVersion      string `json:"taskVersion"`
		HiddenTaskID     string `json:"hiddenTaskId"`
		ReadOnlyToken    string `json:"readOnlyToken"`
		ManageToken      string `json:"manageToken"`
		AvatarWriteToken string `json:"avatarWriteToken"`
		RepositoryID     string `json:"repositoryId"`
		BindingID        string `json:"bindingId"`
	}
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read live cfg: %v", err)
	}
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatalf("unmarshal live cfg: %v", err)
	}
	pemBytes, err := os.ReadFile(cfg.CertPemPath)
	if err != nil {
		t.Fatalf("read cert pem: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		t.Fatal("failed to parse test cert pem")
	}
	origTransport := http.DefaultTransport
	cloned := origTransport.(*http.Transport).Clone()
	cloned.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	cloned.Proxy = nil
	http.DefaultTransport = cloned
	t.Cleanup(func() { http.DefaultTransport = origTransport })

	panel := collabBase(cfg.PanelURL)
	id := linkIdentity{User: cfg.UserID, Project: cfg.ProjectID, Task: cfg.TaskID, Version: cfg.TaskVersion}
	tmp := t.TempDir()
	writeCreds := func(name, tok string) string {
		p := filepath.Join(tmp, name)
		b, _ := json.Marshal([]workAgent{{Panel: panel, Project: cfg.ProjectID, User: cfg.UserID, Token: tok}})
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p4File := writeCreds("p4.json", cfg.ReadOnlyToken)
	t.Setenv("ALMA_COLLAB_MCP_FILE", p4File)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 1. P4 read-only credential stays valid and untouched.
	p4Agent, err := workAgentFor(panel, id)
	if err != nil {
		t.Fatalf("workAgentFor failed: %v", err)
	}
	if err := p4Agent.check(ctx, id); err != nil {
		t.Fatalf("P4 read-only check failed: %v", err)
	}

	// 2. Avatar token guards reject read-only and manage tokens.
	roFile := writeCreds("avatar-ro.json", cfg.ReadOnlyToken)
	t.Setenv("ALMA_AVATAR_MCP_FILE", roFile)
	roAgent, err := avatarAgent(panel, id)
	if err != nil {
		t.Fatal(err)
	}
	roCall := func(c context.Context, name string, args any, out any) error {
		return avatarCallMCP(roAgent, c, name, args, out)
	}
	if err := verifyAvatarToken(ctx, roCall, id); err != errAvatarReadOnly {
		t.Fatalf("expected errAvatarReadOnly, got %v", err)
	}

	mgFile := writeCreds("avatar-mg.json", cfg.ManageToken)
	t.Setenv("ALMA_AVATAR_MCP_FILE", mgFile)
	mgAgent, err := avatarAgent(panel, id)
	if err != nil {
		t.Fatal(err)
	}
	mgCall := func(c context.Context, name string, args any, out any) error {
		return avatarCallMCP(mgAgent, c, name, args, out)
	}
	if err := verifyAvatarToken(ctx, mgCall, id); err != errAvatarManageDeny {
		t.Fatalf("expected errAvatarManageDeny, got %v", err)
	}

	// 3. Single-project non-manage write token passes.
	avFile := writeCreds("avatar-ok.json", cfg.AvatarWriteToken)
	t.Setenv("ALMA_AVATAR_MCP_FILE", avFile)
	avAgent, err := avatarAgent(panel, id)
	if err != nil {
		t.Fatal(err)
	}
	avCall := func(c context.Context, name string, args any, out any) error {
		return avatarCallMCP(avAgent, c, name, args, out)
	}
	if err := verifyAvatarToken(ctx, avCall, id); err != nil {
		t.Fatalf("verifyAvatarToken failed: %v", err)
	}

	grantFile := filepath.Join(stateDir, "grant.json")
	switch phase {
	case "bind":
		var env deliveryPolicyEnvelope
		if err := avCall(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskID}, &env); err != nil {
			t.Fatalf("get_delivery_policy failed: %v", err)
		}
		if env.SchemaVersion != 1 || env.ExecutionEnabled || env.Policy == nil || env.Policy.Mode != "Agent" {
			t.Fatalf("unexpected delivery policy envelope: %+v", env)
		}
		if ptrStr(env.Policy.TargetBranch) != "main" || ptrNumStr(env.Policy.RepositoryID) != cfg.RepositoryID {
			t.Fatalf("unexpected policy target/repo: branch=%q repo=%q", ptrStr(env.Policy.TargetBranch), ptrNumStr(env.Policy.RepositoryID))
		}
		for _, n := range env.DownstreamImpact {
			if n.NodeID == cfg.HiddenTaskID {
				t.Fatalf("hidden downstream task leaked: %s", n.NodeID)
			}
		}
		devID, err := loadOrCreateDeviceID(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		g := defaultAvatarGrant(panel, id, devID)
		for _, a := range env.Policy.AllowedActions {
			g.PreauthorizedActions[a] = true
		}
		g, err = syncBindAvatarGrant(ctx, avCall, grantFile, g, id, &env)
		if err != nil {
			t.Fatalf("syncBindAvatarGrant failed: %v", err)
		}
		if g.GrantVersion != 1 || g.Status != "Active" || g.PendingSyncOp != "" || g.BoundTargetBranch != "main" || g.BoundRepositoryID != cfg.RepositoryID {
			t.Fatalf("unexpected bound grant: %+v", g)
		}
		rawGrant, err := os.ReadFile(grantFile)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(rawGrant), "cpat_") {
			t.Fatal("secret token leaked into local grant file")
		}
		var env2 deliveryPolicyEnvelope
		if err := avCall(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskID}, &env2); err != nil {
			t.Fatalf("re-read get_delivery_policy failed: %v", err)
		}
		if env2.ActiveGrant == nil || env2.ActiveGrant.Status != "Active" || env2.ActiveGrant.GrantID != g.GrantID {
			t.Fatalf("expected active grant on server, got %+v", env2.ActiveGrant)
		}
		var claimOut map[string]any
		err = avCall(ctx, "claim_task_execution", map[string]any{
			"projectId": cfg.ProjectID, "taskId": cfg.TaskID, "operationId": qwPaUUID(),
		}, &claimOut)
		var ref panelRefusal
		if !errors.As(err, &ref) || string(ref) != "EXECUTION_DISABLED" {
			t.Fatalf("expected EXECUTION_DISABLED refusal, got %v", err)
		}
	case "drift_and_revoke":
		g, ok, err := loadAvatarGrant(grantFile)
		if err != nil || !ok {
			t.Fatalf("loadAvatarGrant failed: ok=%v err=%v", ok, err)
		}
		var env deliveryPolicyEnvelope
		if err := avCall(ctx, "get_delivery_policy", map[string]any{"projectId": cfg.ProjectID, "taskId": cfg.TaskID}, &env); err != nil {
			t.Fatalf("get_delivery_policy after drift failed: %v", err)
		}
		if env.ActiveGrant == nil || env.ActiveGrant.Status != "Invalidated" {
			t.Fatalf("expected Invalidated grant after targetBranch drift, got %+v", env.ActiveGrant)
		}
		if !slices.Contains(env.ActiveGrant.InvalidReasons, "target_branch_changed") || !slices.Contains(env.ActiveGrant.InvalidReasons, "policy_version_changed") {
			t.Fatalf("missing invalidation reasons: %+v", env.ActiveGrant.InvalidReasons)
		}
		verdict := evaluateAvatarAuthority(avatarAuthorityInput{
			Grant: g, Policy: &env, Now: time.Now().UTC(), Action: "read_context",
			DeviceID: g.DeviceID, WorkspaceTrust: true, TokenValid: true,
		})
		if verdict.Allowed || verdict.ModelCallsPermitted || !verdict.FallbackToManualConfirm {
			t.Fatalf("unexpected authority verdict after drift: %+v", verdict)
		}
		for _, want := range []string{"EXECUTION_DISABLED", "target_branch_changed", "policy_version_changed"} {
			if !slices.Contains(verdict.BlockedReasons, want) {
				t.Fatalf("missing blocked reason %s in %+v", want, verdict.BlockedReasons)
			}
		}
		revokedLocal, err := revokeAvatarGrantLocal(grantFile, g, "live_e2e_revoke")
		if err != nil {
			t.Fatalf("revokeAvatarGrantLocal failed: %v", err)
		}
		if revokedLocal.Status != "Revoked" || revokedLocal.PendingSyncOp != "revoke" {
			t.Fatalf("local revoke not persisted: %+v", revokedLocal)
		}
		revokeOpID := revokedLocal.PendingOperationID
		afterSync, synced, err := syncRevokeAvatarGrant(ctx, avCall, grantFile, revokedLocal, id)
		if !synced || err != nil || afterSync.GrantVersion != 2 || afterSync.PendingSyncOp != "" {
			t.Fatalf("syncRevokeAvatarGrant failed: synced=%v err=%v grant=%+v", synced, err, afterSync)
		}
		var opRes operationResultPayload
		if err := avCall(ctx, "get_operation_result", map[string]any{
			"projectId": cfg.ProjectID, "operationId": revokeOpID, "operationType": "task.execution.grant.revoke",
		}, &opRes); err != nil {
			t.Fatalf("get_operation_result failed: %v", err)
		}
		if opRes.Status != "Succeeded" {
			t.Fatalf("expected Succeeded revoke receipt, got %+v", opRes)
		}
	default:
		t.Fatalf("unknown ALMA_LIVE_PANEL_PHASE: %q", phase)
	}
}

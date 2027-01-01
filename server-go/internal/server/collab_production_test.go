package server

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/yetone/alma/server-go/internal/collabcaller"
	"github.com/yetone/alma/server-go/internal/iabhost"
	"github.com/yetone/alma/server-go/internal/lead"
	"github.com/yetone/alma/server-go/internal/nodebridge"
	"github.com/yetone/alma/server-go/internal/paneltools"
	"github.com/yetone/alma/server-go/internal/router"
	"github.com/yetone/alma/server-go/internal/routetest"
	"github.com/yetone/alma/server-go/internal/toolpolicy"
	"github.com/yetone/alma/server-go/internal/turnprep"
	"github.com/yetone/alma/server-go/internal/workspaces"
)

func productionCollabEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"ALMA_COLLAB_NATIVE", "ALMA_G3_ROOT", "ALMA_G1_GATE_EVIDENCE"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"ALMA_MCP_SEARCH", "ALMA_MCP_POLICY", "ALMA_ADVISOR_DELEGATE"} {
		t.Setenv(key, "")
	}
}

func TestProductionCollabTurnPolicy(t *testing.T) {
	productionCollabEnv(t)
	t.Setenv("ALMA_USER_DATA_DIR", t.TempDir())
	const pluginModel = codexPluginProvider + ":main"
	const advisorModel = "byok:review:v2"
	const evidence = `{"diff":"private synthetic evidence"}`
	const project = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const elsewhere = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	db := routetest.DB(t, `
		CREATE TABLE app_settings(id,settings_data);
		INSERT INTO app_settings VALUES ('default','{}');
		CREATE TABLE chat_threads(id,workspace_id,model,tools);
		INSERT INTO chat_threads VALUES ('thread','workspace','`+pluginModel+`',NULL);
		CREATE TABLE providers(id,enabled,copilot_account_id,base_url,api_key,key_routes);
		INSERT INTO providers VALUES ('byok',1,NULL,'local','key',NULL);
		CREATE TABLE workspaces(id,path,name,icon,remote_host_id,is_temporary,show_in_list,is_session,is_worktree,parent_workspace_id,
		  worktree_branch,auto_worktree,auto_worktree_base_branch,pr_number,pr_url,pr_state,pr_base_branch,pinned_references,
		  project_card,project_config,archived_at,additional_paths,created_at,updated_at);
		INSERT INTO workspaces (id,path,name,is_temporary,show_in_list,is_session,is_worktree,auto_worktree,created_at,updated_at)
		  VALUES ('workspace','local','project',0,1,0,0,0,'start','start');
		CREATE TABLE mcp_oauth_tokens(server_id,client_id,resource_url,scope,access_token,expires_at);
	`)
	s := &Server{db: db}
	s.Workspaces = &workspaces.Service{DB: s.DB}
	var catalogCalls, modelCalls, projectCalls atomic.Int32
	var scope atomic.Value
	scope.Store("node")
	var nodeInitial atomic.Value
	nodeInitial.Store("CollabReview")
	var allowAfter atomic.Bool
	allowAfter.Store(true)
	var allowBefore atomic.Bool
	allowBefore.Store(true)
	var staleOnCatalog atomic.Bool
	var preferred atomic.Value
	preferred.Store(advisorModel)
	var wireEvidence atomic.Value
	wireEvidence.Store(evidence)
	setPrefs := func(native, advisor bool, model string) {
		raw, _ := json.Marshal(map[string]any{"collabAgent": map[string]any{"nativeEnabled": native, "advisorEnabled": advisor, "advisorModel": model}})
		mustExec(t, db, `UPDATE app_settings SET settings_data=? WHERE id='default'`, string(raw))
	}
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		var in map[string]string
		if r.Method != http.MethodPost || r.URL.Path != "/__alma_go/collab/review" || r.Header.Get(nodebridge.SecretHeader) != "bridge-secret" ||
			json.NewDecoder(r.Body).Decode(&in) != nil || len(in) != 2 || in["model"] != preferred.Load().(string) || in["evidence"] != evidence {
			t.Error("Advisor used the wrong transport or model inputs")
			http.Error(w, "failed", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"report":"A bounded review","evidence":"must not return","ticket":"must not return"}`))
	}))
	t.Cleanup(node.Close)
	s.Bridge = nodebridge.New(func() string { return strings.TrimPrefix(node.URL, "http://") }, "bridge-secret")
	s.Iab = iabhost.New(iabhost.Config{Idle: func() bool { return true }, CollabNativeOnly: func(ctx context.Context) bool { return s.readCollabAgent(ctx).nativeOnly() }})
	host := httptest.NewServer(http.HandlerFunc(s.Iab.ServeHost))
	t.Cleanup(host.Close)
	life, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	conn, _, err := websocket.Dial(life, "ws"+strings.TrimPrefix(host.URL, "http")+iabhost.HostPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	if _, _, err := conn.Read(life); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			_, frame, err := conn.Read(life)
			if err != nil {
				return
			}
			var req struct {
				ID, Op string
				Body   struct {
					Tool, Model, WorkspaceID, Ref, Thread, Action string
					Args                                          map[string]any
				}
			}
			if json.Unmarshal(frame, &req) != nil || req.Op != "collab" || req.Body.Thread != "thread" || req.Body.WorkspaceID != "workspace" ||
				req.Body.Action != "native" || req.Body.Model != pluginModel && req.Body.Model != "byok:main" {
				t.Error("Wrong desktop grant envelope")
				return
			}
			var reply any
			switch req.Body.Tool {
			case "catalog":
				catalogCalls.Add(1)
				if staleOnCatalog.Swap(false) {
					if _, err := db.ExecContext(life, `UPDATE app_settings SET settings_data='{}'`); err != nil {
						t.Error(err)
						return
					}
				}
				response := map[string]any{"production": true, "advisorModel": preferred.Load(), "ref": "private-ref", "account": "signed-in", "endpoint": "endpoint", "scope": scope.Load()}
				if scope.Load() == "workspace" {
					response["initial"], response["tools"] = "CollabSearch", []string{"CollabContext", "CollabSearch", "CollabReadWorkspace"}
				} else {
					response["project"], response["task"] = project, "task"
					response["initial"], response["tools"] = nodeInitial.Load(), []string{"CollabContext", "CollabRead", "CollabReview", "CollabComment", "CollabSearch", "CollabReadWorkspace"}
				}
				reply = response
			case "CollabRead", "CollabReadWorkspace":
				want := map[string]any{"field": "description"}
				if req.Body.Tool == "CollabReadWorkspace" {
					if scope.Load() == "node" {
						projectCalls.Add(1)
						want = map[string]any{"project": project, "task": "sibling"}
					} else {
						want = map[string]any{"project": "project", "task": "task"}
					}
				}
				if req.Body.Ref != "private-ref" || !maps.Equal(req.Body.Args, want) {
					t.Error("Task read lost the grant or sent the wrong target")
				}
				reply = map[string]string{"untrusted_data": "Authorized node"}
			case "CollabSearch":
				projectCalls.Add(1)
				if req.Body.Ref != "private-ref" || !maps.Equal(req.Body.Args, map[string]any{"query": "QA", "assignedToMe": true}) {
					t.Error("Project search lost its query, assignment filter or live reference")
				}
				reply = map[string]string{"untrusted_data": "Authorized node"}
			case "CollabReview":
				if req.Body.Ref != "private-ref" || req.Body.Args == nil || len(req.Body.Args) != 0 {
					t.Error("Review request used model-supplied arguments")
				}
				reply = map[string]string{"ticket": "private-ticket", "evidence": wireEvidence.Load().(string), "advisorModel": preferred.Load().(string)}
			case "review-check":
				if req.Body.Ref != "private-ref" || req.Body.Args["ticket"] != "private-ticket" {
					t.Error("Review check did not bind the host ticket")
				}
				phase := req.Body.Args["phase"]
				reply = map[string]bool{"valid": phase == "before" && allowBefore.Load() || phase == "after" && allowAfter.Load()}
			default:
				t.Errorf("Unexpected desktop tool %s", req.Body.Tool)
				return
			}
			msg, _ := json.Marshal(map[string]any{"type": "response", "id": req.ID, "status": 200, "body": reply})
			if conn.Write(life, websocket.MessageText, msg) != nil {
				return
			}
		}
	}()
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	newPrepare := func(provider string, active ...string) *nodebridge.TurnPrepareResponse {
		return &nodebridge.TurnPrepareResponse{ThreadID: "thread", TurnID: "turn", ProviderID: provider, ModelID: "main", InitialActiveTools: &active,
			Tools: []nodebridge.TurnTool{{Name: "ToolSearch"}, {Name: "Read"}, {Name: "CollabReview"}, {Name: "plugin--CollabFake"}}}
	}
	prepare := func(provider string, active ...string) (*nodebridge.TurnPrepareResponse, *toolpolicy.Session) {
		p := newPrepare(provider, active...)
		p.PanelForeground = true
		return p, s.preparePolicy(ctx, p, nil)
	}
	get := func(p *nodebridge.TurnPrepareResponse, name string) *paneltools.Binding {
		for _, tool := range p.Tools {
			if tool.Name == name {
				return tool.Panel
			}
		}
		return nil
	}

	p, _ := prepare(codexPluginProvider, "ToolSearch")
	if p.PanelNativeOnly || catalogCalls.Load() != 0 || !slices.ContainsFunc(p.Tools, func(tool nodebridge.TurnTool) bool { return tool.Name == "Read" }) {
		t.Fatal("Default off must not discover native tools or disable the Codex turn")
	}
	setPrefs(true, true, advisorModel)
	reg := router.New("")
	iabhost.Register(reg, s.Iab)
	body := []byte(`{"action":"read"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/iab/collab", strings.NewReader(string(body)))
	req.Header.Set("X-Alma-Thread-Id", "thread")
	req.Header.Set("X-Alma-Collab-Proof", collabcaller.Proof("thread"))
	checkCLIDenied := func() {
		t.Helper()
		w := httptest.NewRecorder()
		if err := reg.Lookup(req).Handler(w, req, body, false); err != nil || w.Code != 403 {
			t.Fatalf("Old CLI proof bypassed production native mode: %d %v", w.Code, err)
		}
	}
	checkCLIDenied()
	for _, data := range []string{
		`{"source":"thread-send","userMessage":{"role":"user"}}`,
		`{"source":"app","userMessage":{"role":"user"},"userMessageMetadata":{"automated":true}}`,
		`{"source":"app","regenerate":true}`,
		"", // Node bridge omitted the foreground flag.
	} {
		p = newPrepare(codexPluginProvider, "ToolSearch")
		if data != "" {
			var ingress enteredSends
			ingress.note("thread", []byte(`{"data":`+data+`}`), true)
			send, ok := ingress.take("thread")
			if !ok {
				t.Fatal("missing Go ingress facts")
			}
			p.PanelForeground = true // A borrowed Node flag cannot override Go's own ingress.
			p.GoEntered = &send.Facts
		}
		s.preparePolicy(ctx, p, nil)
		if catalogCalls.Load() != 0 || p.PanelInstructions != "" || get(p, "CollabReview") != nil {
			t.Fatalf("nonforeground turn reused the desktop's stale PR review: %q", data)
		}
	}
	var appIngress enteredSends
	appIngress.note("thread", []byte(`{"data":{"userMessage":{"role":"user","parts":[{"type":"text","text":"Review this PR"}]}}}`), true)
	appSend, ok := appIngress.take("thread")
	if !ok {
		t.Fatal("missing ordinary app ingress")
	}
	p = newPrepare(codexPluginProvider, "ToolSearch")
	p.GoEntered = &appSend.Facts
	session := s.preparePolicy(ctx, p, nil)
	review := get(p, "CollabReview")
	if review == nil || !p.PanelNativeOnly || !slices.Contains(*p.InitialActiveTools, "CollabReview") || get(p, "CollabComment") == nil ||
		slices.Contains(*p.InitialActiveTools, "CollabRead") || !strings.Contains(p.PanelInstructions, "Call CollabReview") {
		t.Fatal("Production catalog did not provide the authorized native tools")
	}
	review.ReviewCurrent = func() bool { return session.Revalidate() == toolpolicy.ReasonOK }
	invoke := func() any { return review.Invoke(ctx, s.Iab, "CollabReview", map[string]string{}) }
	wireEvidence.Store(`{"diff":"` + strings.Repeat("审", 22_000) + `"}`)
	if result := invoke(); result != "SCOPE_DENIED" || modelCalls.Load() != 0 {
		t.Fatal("Over-limit evidence reached the Advisor model")
	}
	wireEvidence.Store(evidence)
	preferred.Store("byok:other")
	if result := invoke(); result != "SCOPE_DENIED" || modelCalls.Load() != 0 {
		t.Fatal("Desktop replaced the user-selected Advisor model")
	}
	preferred.Store(advisorModel)
	allowBefore.Store(false)
	if result := invoke(); result != "STALE_CONTEXT" || modelCalls.Load() != 0 {
		t.Fatal("Refused pre-check allowed Advisor inference")
	}
	allowBefore.Store(true)
	allowAfter.Store(false)
	if result := invoke(); result != "STALE_CONTEXT" || modelCalls.Load() != 1 {
		t.Fatal("Refused post-check published an Advisor result")
	}
	allowAfter.Store(true)
	raw, _ := json.Marshal(invoke())
	if string(raw) != `{"report":"A bounded review","source":"Advisor"}` || modelCalls.Load() != 2 {
		t.Fatal("Only the report and its source may reach the parent")
	}
	setPrefs(false, true, advisorModel)
	if result := invoke(); result != "SCOPE_DENIED" || session.Revalidate() == toolpolicy.ReasonOK || modelCalls.Load() != 2 {
		t.Fatal("Durable settings failed to revoke an in-flight grant")
	}
	setPrefs(true, true, advisorModel)
	byok, _ := prepare("byok", "ToolSearch")
	if get(byok, "CollabReview") == nil {
		t.Fatal("Enabled BYOK parent did not get its native grant")
	}
	// A denied model does not disable ordinary project collaboration.
	mustExec(t, db, `UPDATE workspaces SET project_config=?`, `{"restricted":{"models":["`+pluginModel+`"]}}`)
	p, _ = prepare(codexPluginProvider, "ToolSearch")
	if get(p, "CollabReview") != nil || !slices.Contains(*p.InitialActiveTools, "CollabContext") {
		t.Fatal("Advisor bypassed the project model boundary")
	}
	mustExec(t, db, `UPDATE workspaces SET project_config=NULL`)
	t.Setenv("ALMA_ADVISOR_DELEGATE", "0")
	p, _ = prepare(codexPluginProvider, "ToolSearch")
	if get(p, "CollabContext") == nil || get(p, "CollabReview") != nil {
		t.Fatal("Advisor kill switch affected the wrong tools")
	}
	scope.Store("workspace")
	p, session = prepare(codexPluginProvider, "ToolSearch")
	if get(p, "CollabReview") != nil || !slices.Contains(*p.InitialActiveTools, "CollabSearch") {
		t.Fatal("Workspace catalog did not preserve project-scoped search")
	}
	checkInitialRead := func(name string, args map[string]any) {
		t.Helper()
		binding := get(p, name)
		if binding == nil || !slices.Contains(*p.InitialActiveTools, name) || !strings.Contains(p.PanelInstructions, "Use "+name+" ") {
			t.Fatalf("%s not active with native instructions on the first step", name)
		}
		if _, ok := session.Resolve(name); !ok {
			t.Fatalf("%s missing from the live policy", name)
		}
		raw, _ := json.Marshal(binding.Invoke(ctx, s.Iab, name, args))
		if string(raw) != `{"untrusted_data":"Authorized node"}` {
			t.Fatalf("%s did not return the authorized task: %s", name, raw)
		}
	}
	checkInitialRead("CollabReadWorkspace", map[string]any{"project": "project", "task": "task"})
	if get(p, "CollabRead") != nil {
		t.Fatal("Workspace grant advertised linked-task authority")
	}
	// The desktop's complete picker is a list, not __auto__. Node removes
	// ToolSearch before the Codex plugin turn reaches the Go policy.
	all, _ := json.Marshal(append([]string{"files__read"}, turnprep.AllBuiltInToolKeys...))
	t.Run("lead cannot regain tools after picker gating", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "leads.json")
		if err := os.WriteFile(file, []byte(`{"version":2,"leads":{"alma:thread":{"ref":"alma:thread","active":true,"children":[]}}}`), 0600); err != nil {
			t.Fatal(err)
		}
		s.leads = lead.New(lead.Options{File: file})
		defer func() { s.leads = nil }()
		before := catalogCalls.Load()
		var ingress enteredSends
		ingress.note("thread", []byte(`{"data":{"userMessage":{"role":"user"},"tools":`+string(all)+`}}`), true)
		send, ok := ingress.take("thread")
		if !ok || !send.Facts.PanelAllTools || !send.Facts.PanelForeground {
			t.Fatal("missing all-tools foreground ingress")
		}
		leadTurn := newPrepare(codexPluginProvider, "Bash")
		leadTurn.GoEntered = &send.Facts
		leadTurn.Tools = []nodebridge.TurnTool{{Name: "Bash"}}
		s.preparePolicy(ctx, leadTurn, nil)
		if catalogCalls.Load() != before || len(leadTurn.Tools) != 1 || leadTurn.Tools[0].Name != "Bash" || leadTurn.PanelInstructions != "" {
			t.Fatal("Lead picker restriction bypassed by native discovery")
		}
	})
	for _, saved := range []any{nil, string(all)} {
		mustExec(t, db, `UPDATE chat_threads SET tools=?`, saved)
		p = newPrepare(codexPluginProvider, "Read", "Bash")
		p.Tools = []nodebridge.TurnTool{{Name: "Read"}, {Name: "Bash"}}
		if saved == nil {
			if err := json.Unmarshal([]byte(`{"panelForeground":true,"panelAllTools":true}`), p); err != nil {
				t.Fatal(err)
			}
		} else {
			var ingress enteredSends
			ingress.note("thread", []byte(`{"data":{"userMessage":{"role":"user"},"tools":`+string(all)+`}}`), true)
			send, _ := ingress.take("thread")
			p.GoEntered = &send.Facts
		}
		session = s.preparePolicy(ctx, p, nil)
		checkInitialRead("CollabReadWorkspace", map[string]any{"project": "project", "task": "task"})
		if slices.Contains(*p.InitialActiveTools, "ToolSearch") || !slices.Contains(*p.InitialActiveTools, "CollabSearch") {
			t.Fatal("complete picker lost project search or enabled general tool discovery")
		}
	}
	mustExec(t, db, `UPDATE chat_threads SET tools=NULL`)
	scope.Store("node")
	nodeInitial.Store("summary")
	p, session = prepare(codexPluginProvider, "ToolSearch")
	checkInitialRead("CollabRead", map[string]any{"field": "description"})
	checkInitialRead("CollabSearch", map[string]any{"query": "QA", "assignedToMe": true})
	checkInitialRead("CollabReadWorkspace", map[string]any{"project": project, "task": "sibling"})
	if get(p, "CollabUpload") != nil || get(p, "CollabWorkspaceComment") != nil || get(p, "CollabReview") != nil {
		t.Fatal("Linked-task grant widened to workspace writes or Advisor")
	}
	for _, name := range []string{"CollabSearch", "CollabReadWorkspace"} {
		args := map[string]any{"project": elsewhere}
		if name == "CollabReadWorkspace" {
			args["task"] = "sibling"
		}
		if binding := get(p, name); binding.Valid(name, args) || binding.Invoke(ctx, s.Iab, name, args) != "SCOPE_DENIED" {
			t.Fatalf("%s accepted another project", name)
		}
	}
	if projectCalls.Load() != 2 {
		t.Fatal("cross-project request reached the desktop")
	}
	for _, review := range []string{"CollabReview", "review-unavailable"} {
		nodeInitial.Store(review)
		p, _ = prepare(codexPluginProvider, "ToolSearch")
		if get(p, "CollabSearch") != nil || get(p, "CollabReadWorkspace") != nil {
			t.Fatal("review turn retained the project tools")
		}
	}
	scope.Store("workspace")
	before := catalogCalls.Load()
	for _, choice := range []any{`["Read"]`, `[]`, nil} {
		mustExec(t, db, `UPDATE chat_threads SET tools=?`, choice)
		if choice == nil {
			mustExec(t, db, `UPDATE workspaces SET project_config='{"restricted":{"tools":["ToolSearch"]}}'`)
		}
		p, _ = prepare(codexPluginProvider, "ToolSearch")
		if get(p, "CollabContext") != nil || catalogCalls.Load() != before {
			t.Fatal("Prepared tools widened persisted manual, disabled, or restricted controls")
		}
	}
	mustExec(t, db, `UPDATE workspaces SET project_config=NULL`)
	p, _ = prepare(codexPluginProvider, "Read")
	if get(p, "CollabContext") != nil || catalogCalls.Load() != before {
		t.Fatal("Prepared manual selection triggered native discovery")
	}
	staleOnCatalog.Store(true)
	p, _ = prepare(codexPluginProvider, "ToolSearch")
	if !p.PanelNativeOnly || get(p, "CollabContext") != nil || p.PanelInstructions != "" {
		t.Fatal("Revocation during discovery widened access or reopened CLI fallback")
	}
	mustExec(t, db, `UPDATE app_settings SET settings_data=?`, `{"collabAgent":{"nativeEnabled":true,"advisorEnabled":true,"advisorModel":42}}`)
	p, _ = prepare(codexPluginProvider, "ToolSearch")
	if !p.PanelNativeOnly || get(p, "CollabContext") == nil || get(p, "CollabReview") != nil {
		t.Fatal("Invalid Advisor settings overrode native collaboration")
	}
	checkCLIDenied()
	mustExec(t, db, `UPDATE app_settings SET settings_data=?`, `{`)
	before = catalogCalls.Load()
	p, _ = prepare(codexPluginProvider, "ToolSearch")
	if !p.PanelNativeOnly || catalogCalls.Load() != before {
		t.Fatal("Unreadable settings were considered an explicit opt-out")
	}
	checkCLIDenied()
}

func TestProductionCollabPilotEnvironment(t *testing.T) {
	productionCollabEnv(t)
	s := &Server{}
	for _, input := range []string{"ALMA_COLLAB_NATIVE=1", "ALMA_COLLAB_NATIVE=0", "ALMA_COLLAB_NATIVE="} {
		got := s.collabChildEnvironment([]string{input, "ALMA_ADVISOR_DELEGATE=0"})
		if !slices.Contains(got, "ALMA_COLLAB_NATIVE=0") || !slices.Contains(got, "ALMA_ADVISOR_DELEGATE=0") {
			t.Fatal("Filtering pilot flags enabled the child production route")
		}
	}
	for _, key := range []string{"ALMA_COLLAB_NATIVE", "ALMA_G3_ROOT", "ALMA_G1_GATE_EVIDENCE"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "")
			if paneltools.ProductionMode() {
				t.Fatal("Explicit pilot state fell through to production")
			}
		})
	}
}

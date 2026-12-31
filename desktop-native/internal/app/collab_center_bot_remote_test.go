//go:build !js

package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/api"
)

// Use a numeric IPv4-mapped host to exercise the non-local policy and
// transport without using DNS or sending any request outside loopback.
func centerBotSyntheticRemote(t *testing.T, endpoint string) string {
	t.Helper()
	if !strings.Contains(endpoint, "://127.0.0.1:") {
		t.Fatalf("expected an IPv4 loopback fixture, got %s", endpoint)
	}
	return strings.Replace(endpoint, "://127.0.0.1:", "://[::ffff:127.0.0.1]:", 1)
}

func TestCollabCenterBotRemoteApprovalAndPolicy(t *testing.T) {
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "")
	f := newCenterBotTest(t, false)
	ctx := t.Context()
	var remoteCalls, redirects, plaintextCalls, providerReads atomic.Int32
	var redirect, revokeOnRun, serverLocalOnly, savedProvider atomic.Bool
	remote := panelTestServer(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/redirected" {
			redirects.Add(1)
			http.Error(w, "must not follow redirect", http.StatusForbidden)
			return
		}
		remoteCalls.Add(1)
		var in struct {
			Model    string
			Messages []struct{ Role, Content string }
			Tools    json.RawMessage
		}
		var body centerBotPayload
		key := "fixture-key"
		if savedProvider.Load() {
			key = "saved-provider-key"
		}
		if req.URL.Path != "/chat/completions" || req.Method != http.MethodPost || req.Header.Get("Authorization") != "Bearer "+key ||
			json.NewDecoder(req.Body).Decode(&in) != nil || in.Model != "test-model" || len(in.Messages) != 2 ||
			in.Messages[1].Role != "user" || len(in.Tools) != 0 || json.Unmarshal([]byte(in.Messages[1].Content), &body) != nil ||
			body.Message != f.job.source.Text || len(body.Evidence) != 4 ||
			!strings.Contains(body.Evidence[1].Text, "Valve 2 was left open.") ||
			!strings.Contains(body.Evidence[3].Text, "Disagreement between samples A and B.") {
			t.Error("remote request omitted the approved context or escaped the approved envelope")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		if redirect.Load() {
			http.Redirect(w, req, "/redirected", http.StatusTemporaryRedirect)
			return
		}
		if revokeOnRun.Load() {
			f.localOnly.Store(true)
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"The two gauges disagree by 1 kPa."}}],"usage":{"completion_tokens":12}}`)
	})
	base := centerBotSyntheticRemote(t, remote.URL)
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") == "Bearer saved-provider-key" {
			t.Error("model credentials reached the sidecar request")
		}
		switch req.URL.Path {
		case "/api/bots":
			fmt.Fprint(w, `{"bots":[{"id":"project-bot","slug":"fixture-reviewer","enabled":true}]}`)
		case "/api/collab/model-policy":
			fmt.Fprintf(w, `{"localOnly":%t}`, serverLocalOnly.Load())
		case "/api/providers":
			providerReads.Add(1)
			_ = json.NewEncoder(w).Encode([]api.ProvConfig{{
				ID: "fixture-provider", Type: "custom", BaseURL: base, Enabled: true,
				Models: []string{"test-model"}, APIKey: "saved-provider-key",
			}})
		default:
			t.Errorf("unexpected sidecar route %s", req.URL.Path)
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(local.Close)
	f.job.reader.local = api.NewClient(local.URL)
	plaintext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		plaintextCalls.Add(1)
		http.NotFound(w, req)
	}))
	t.Cleanup(plaintext.Close)

	p := &f.job.policy.policy
	endpoint := base + "/chat/completions"
	p.Endpoint, p.Key = endpoint, "fixture-key"
	f.taskFiles.Store(true)
	deny := func(name string, expected int32) {
		t.Helper()
		if text, _, err := f.job.generate(ctx); err == nil || text != "" || remoteCalls.Load() != expected || plaintextCalls.Load() != 0 {
			t.Fatalf("%s: unexpected model disclosure or draft (calls=%d plaintext=%d draft=%q error=%v)",
				name, remoteCalls.Load(), plaintextCalls.Load(), text, err)
		}
	}
	if !f.job.policyOK(ctx) || f.job.localModel() {
		t.Fatal("an eligible remote HTTPS model must be offered for approval, not classified as local")
	}
	deny("no per-call approval", 0)
	f.job.remoteApproved = true
	p.Endpoint = centerBotSyntheticRemote(t, plaintext.URL) + "/infer"
	deny("approved but not HTTPS", 0)
	p.Endpoint = endpoint
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "1")
	deny("desktop local-only", 0)
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "")
	serverLocalOnly.Store(true)
	deny("sidecar local-only", 0)
	serverLocalOnly.Store(false)
	f.localOnly.Store(true)
	deny("workspace local-only", 0)
	f.localOnly.Store(false)
	f.taskFiles.Store(false)
	deny("restricted submission attachment", 0)
	f.taskFiles.Store(true)
	f.limitedTask.Store(true)
	deny("restricted task", 0)
	f.limitedTask.Store(false)
	f.limitedParent.Store(true)
	deny("restricted task dependency", 0)
	f.limitedParent.Store(false)
	f.privateTaskMaterial.Store(1)
	deny("restricted current submission on an unrestricted task", 0)
	f.privateTaskMaterial.Store(2)
	deny("restricted review on an unrestricted task", 0)
	f.privateTaskMaterial.Store(0)

	redirect.Store(true)
	deny("remote redirect", 1)
	if redirects.Load() != 0 {
		t.Fatal("redirect received a second request")
	}
	redirect.Store(false)
	revokeOnRun.Store(true)
	deny("workspace revoked remote access during inference", 2)
	revokeOnRun.Store(false)
	f.localOnly.Store(false)

	savedProvider.Store(true)
	p.ProviderID, p.Key, p.Endpoint = "fixture-provider", "", base+"/other"
	deny("saved provider does not match the approved endpoint", 2)
	p.Endpoint = endpoint
	draft, snapshot, err := f.job.generate(ctx)
	if err != nil || draft != "The two gauges disagree by 1 kPa." || remoteCalls.Load() != 3 || providerReads.Load() < 2 {
		t.Fatalf("approved HTTPS request did not return a private draft: %q %v", draft, err)
	}
	check := func(job centerBotRun, target centerRef) error {
		return job.publishGuard(ctx, snapshot, target)(ctx)
	}
	target := f.job.source.Refs[3]
	if err := check(f.job, centerRef{}); err != nil {
		t.Fatalf("eligible draft could not be posted to the reviewed team: %v", err)
	}
	if err := check(f.job, target); err != nil {
		t.Fatalf("eligible draft could not be posted to the reviewed task: %v", err)
	}
	withoutConsent := f.job
	withoutConsent.remoteApproved = false
	if check(withoutConsent, centerRef{}) == nil || check(withoutConsent, target) == nil {
		t.Fatal("remote draft could be published without remote consent")
	}
	p.Model = "different-model"
	if check(f.job, centerRef{}) == nil {
		t.Fatal("draft was approved against a different model target")
	}
	p.Model = "test-model"
	f.taskFiles.Store(false)
	if check(f.job, centerRef{}) == nil || check(f.job, target) == nil {
		t.Fatal("restricted attachment survived publication revalidation")
	}
	f.taskFiles.Store(true)
	f.localOnly.Store(true)
	if check(f.job, centerRef{}) == nil || check(f.job, target) == nil || remoteCalls.Load() != 3 || f.writes.Load() != 0 {
		t.Fatal("revoked publication passed the guard or made an external write")
	}
}

func TestCollabCenterBotPrivateTaskDraftCannotPublish(t *testing.T) {
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "")
	f := newCenterBotTest(t, true)
	f.privateTaskMaterial.Store(2)
	ctx := t.Context()
	draft, snapshot, err := f.job.generate(ctx)
	if err != nil || draft == "" || len(f.requests) != 1 {
		t.Fatalf("authorized local-only task draft was rejected: %v", err)
	}
	input := <-f.requests
	if !strings.Contains(input.Evidence[1].Text, "Sensitive review reason") {
		t.Fatal("fixture did not disclose restricted material to the local model")
	}
	if f.job.teamPublishable(snapshot) || f.job.reviewable(snapshot, f.job.source.Refs[1]) {
		t.Fatal("private draft offered a publication action")
	}
	for _, target := range []centerRef{{}, f.job.source.Refs[1]} {
		if f.job.publishGuard(ctx, snapshot, target)(ctx) == nil {
			t.Fatalf("local draft built from restricted review was publishable to %q", target.Kind)
		}
	}
}

package nodebridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yetone/alma/server-go/internal/httpx"
)

func TestProductionCollabReviewBridge(t *testing.T) {
	var crossed atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		crossed.Add(1)
	}))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		if r.URL.Path != collabReviewPath || r.Method != http.MethodPost || r.Header.Get(SecretHeader) != "private" ||
			json.NewDecoder(r.Body).Decode(&in) != nil || len(in) != 2 || in["evidence"] != `{"private":"fixture"}` {
			t.Error("Bridge leaked or omitted request-bound data")
			http.Error(w, "private upstream error", 400)
			return
		}
		switch in["model"] {
		case "plugin:openai-codex-auth:openai-codex:review":
			_, _ = w.Write([]byte(`{"report":"one review"}`))
		case "byok:error":
			http.Error(w, "private upstream error", 502)
		case "byok:redirect":
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		case "byok:oversize":
			_ = json.NewEncoder(w).Encode(map[string]string{"report": strings.Repeat("审", 2731)})
		}
	}))
	t.Cleanup(srv.Close)
	c := New(func() string { t.Error("Ignored the context-aware wake hook"); return "" }, "private")
	c.AddrFor = func(ctx context.Context) string {
		if _, bounded := ctx.Deadline(); !bounded || httpx.DeferWhyOf(ctx) != "collab Advisor review" {
			t.Error("Missing wake attribution or deadline")
		}
		return strings.TrimPrefix(srv.URL, "http://")
	}
	call := func(ctx context.Context, model string) (string, error) {
		return c.CollabReview(ctx, model, `{"private":"fixture"}`)
	}
	report, err := call(t.Context(), "plugin:openai-codex-auth:openai-codex:review")
	if err != nil || report != "one review" {
		t.Fatalf("Missing Advisor report: %q %v", report, err)
	}
	for _, model := range []string{"byok:error", "byok:redirect", "byok:oversize"} {
		if report, err := call(t.Context(), model); report != "" || err != errCollabReview {
			t.Fatalf("Returned unsafe %s response: %q %v", model, report, err)
		}
	}
	if crossed.Load() != 0 {
		t.Fatal("Advisor followed a redirect off the internal route")
	}
	dead, cancel := context.WithCancel(t.Context())
	cancel()
	if report, err := call(dead, "byok:redirect"); report != "" || err != errCollabReview {
		t.Fatal("Canceled review escaped the wake deadline")
	}
}

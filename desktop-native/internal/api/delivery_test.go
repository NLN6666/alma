//go:build !js

package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeliveryControlTokenStrictOriginAndNoRedirect(t *testing.T) {
	// Ensure ambient env vars are NEVER read as fallbacks by api.Client.
	t.Setenv("ALMA_DELIVERY_CONTROL_TOKEN", "ambient-must-not-be-used")
	t.Setenv("ALMA_GO_BRIDGE_SECRET", "legacy-secret-must-not-be-used")

	var gotToken, gotLegacy string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get(DeliveryControlHeader)
		gotLegacy = r.Header.Get("X-Alma-Go-Secret")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"host":{"enabled":true,"ready":true,"generation":1},"scopes":[],"cluster":{"localOnly":true}}`))
	}))
	defer target.Close()

	// 1. Missing explicit per-launch token -> must fail even with ambient env set!
	c := NewClient(target.URL)
	if _, err := c.DeliveryStatus(context.Background()); !errors.Is(err, ErrDeliveryControlTokenMissing) {
		t.Fatalf("expected ErrDeliveryControlTokenMissing when client token unset, got %v", err)
	}
	if gotToken != "" || gotLegacy != "" {
		t.Fatalf("request should not have been sent without explicit token, got=%q legacy=%q", gotToken, gotLegacy)
	}

	// 2. Base mismatch (token bound to a different loopback server) -> refused!
	c.DeliveryControlToken = "ephemeral-launch-token"
	c.DeliveryControlBase = "http://127.0.0.1:65432"
	if _, err := c.DeliveryStatus(context.Background()); !errors.Is(err, ErrDeliveryControlBaseMismatch) {
		t.Fatalf("expected ErrDeliveryControlBaseMismatch, got %v", err)
	}

	// 3. Remote / non-loopback client -> refused!
	remoteClient := NewClient("https://example.invalid")
	remoteClient.Remote = true
	remoteClient.DeliveryControlBase = "https://example.invalid"
	remoteClient.DeliveryControlToken = "ephemeral-launch-token"
	if _, err := remoteClient.DeliveryStatus(context.Background()); !errors.Is(err, ErrDeliveryControlLoopbackOnly) {
		t.Fatalf("expected ErrDeliveryControlLoopbackOnly on remote client, got %v", err)
	}

	// 4. Exact matching loopback base -> sends ONLY X-Alma-Delivery-Token (never X-Alma-Go-Secret).
	c.DeliveryControlBase = target.URL
	st, err := c.DeliveryStatus(context.Background())
	if err != nil {
		t.Fatalf("expected success on exact matching loopback base, got %v", err)
	}
	if gotToken != "ephemeral-launch-token" || gotLegacy != "" || !st.Host.Ready {
		t.Fatalf("unexpected auth headers or status: token=%q legacy=%q host=%+v", gotToken, gotLegacy, st.Host)
	}

	// 5. Redirect response (302) MUST NOT be followed and must reject cleanly!
	var leakedToRedirectTarget string
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakedToRedirectTarget = r.Header.Get(DeliveryControlHeader)
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sink.URL+"/steal", http.StatusFound)
	}))
	defer redirector.Close()

	rc := NewClient(redirector.URL)
	rc.DeliveryControlBase = redirector.URL
	rc.DeliveryControlToken = "ephemeral-launch-token"
	if _, err := rc.DeliveryStatus(context.Background()); err == nil {
		t.Fatal("expected error when delivery control endpoint responds with 302 redirect")
	}
	if leakedToRedirectTarget != "" {
		t.Fatalf("X-Alma-Delivery-Token leaked across HTTP redirect: %q", leakedToRedirectTarget)
	}
}

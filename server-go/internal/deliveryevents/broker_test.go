package deliveryevents

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBrokerValidationRejectsUntrustedSourcesAndCredentials(t *testing.T) {
	b := NewBroker(Config{})
	k := ScopeKey{InstanceID: "inst-1", UserID: "u-1", ProjectID: "p-1", DeviceID: "dev-1", MemberEpoch: 1}

	bad := []struct {
		name string
		req  SubscribeRequest
	}{
		{"plain_http_remote", SubscribeRequest{Key: k, PanelURL: "http://panel.example.com", SessionToken: "tok"}},
		{"userinfo_url", SubscribeRequest{Key: k, PanelURL: "https://user:pass@panel.example.com", SessionToken: "tok"}},
		{"query_url", SubscribeRequest{Key: k, PanelURL: "https://panel.example.com?token=abc", SessionToken: "tok"}},
		{"mcp_token_kind", SubscribeRequest{Key: k, PanelURL: "http://127.0.0.1:8080", CredentialKind: "mcp_token", SessionToken: "tok"}},
		{"browser_cookie_kind", SubscribeRequest{Key: k, PanelURL: "http://127.0.0.1:8080", CredentialKind: "cookie", SessionToken: "tok"}},
		{"parent_secret_kind", SubscribeRequest{Key: k, PanelURL: "http://127.0.0.1:8080", CredentialKind: "parent_secret", SessionToken: "tok"}},
		{"missing_token", SubscribeRequest{Key: k, PanelURL: "http://127.0.0.1:8080", SessionToken: ""}},
		{"missing_device", SubscribeRequest{Key: ScopeKey{InstanceID: "i", UserID: "u", ProjectID: "p"}, PanelURL: "http://127.0.0.1:8080", SessionToken: "tok"}},
		{"excessive_lease", SubscribeRequest{Key: k, PanelURL: "http://127.0.0.1:8080", SessionToken: "tok", LeaseDuration: 48 * time.Hour}},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := b.Subscribe(tc.req); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestBrokerMultiProjectIndependenceCursorReconnectAndRevoke(t *testing.T) {
	var aHits atomic.Int32
	var aLastEventID atomic.Value
	var mu sync.Mutex
	var gotEvents []Event

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			http.Error(w, "cookie forbidden", http.StatusBadRequest)
			return
		}
		if r.URL.Path != "/api/events" {
			http.NotFound(w, r)
			return
		}
		auth := r.Header.Get("Authorization")
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		if auth == "Bearer tok-a" {
			hit := aHits.Add(1)
			if hit == 1 {
				fmt.Fprint(w, "event: task.updated\nid: cur-1\ndata: {\"type\":\"task.updated\",\"taskId\":\"tA1\",\"cursor\":\"cur-1\",\"snapshotVersion\":10}\n\n")
				fmt.Fprint(w, "event: task.updated\nid: cur-1\ndata: {\"type\":\"task.updated\",\"taskId\":\"tA1\",\"cursor\":\"cur-1\",\"snapshotVersion\":10}\n\n")
				fmt.Fprint(w, "event: task.updated\nid: cur-0\ndata: {\"type\":\"task.updated\",\"taskId\":\"tA0\",\"cursor\":\"cur-0\",\"snapshotVersion\":9}\n\n")
				flusher.Flush()
				return // drop connection to trigger reconnect
			}
			aLastEventID.Store(r.Header.Get("Last-Event-ID"))
			fmt.Fprint(w, "event: task.updated\nid: cur-2\ndata: {\"type\":\"task.updated\",\"taskId\":\"tA2\",\"cursor\":\"cur-2\",\"snapshotVersion\":11}\n\n")
			flusher.Flush()
			<-r.Context().Done()
			return
		}
		// Project B stays connected continuously.
		fmt.Fprint(w, "event: task.ready\nid: b-1\ndata: {\"type\":\"task.ready\",\"taskId\":\"tB1\",\"cursor\":\"b-1\",\"snapshotVersion\":2}\n\n")
		flusher.Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()

	b := NewBroker(Config{
		MinBackoff: 20 * time.Millisecond,
		MaxBackoff: 100 * time.Millisecond,
		OnEvent: func(ev Event) {
			mu.Lock()
			gotEvents = append(gotEvents, ev)
			mu.Unlock()
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Start(ctx)
	defer b.Stop()

	kA := ScopeKey{InstanceID: "inst-1", UserID: "u-1", ProjectID: "proj-a", DeviceID: "dev-1", MemberEpoch: 1}
	kB := ScopeKey{InstanceID: "inst-1", UserID: "u-1", ProjectID: "proj-b", DeviceID: "dev-1", MemberEpoch: 1}

	if _, err := b.Subscribe(SubscribeRequest{Key: kA, PanelURL: srv.URL, CredentialKind: "project_session", SessionToken: "tok-a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Subscribe(SubscribeRequest{Key: kB, PanelURL: srv.URL, CredentialKind: "project_session", SessionToken: "tok-b"}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		var sawA1, sawA2, sawB1 bool
		var a1Count int
		for _, ev := range gotEvents {
			switch ev.TaskID {
			case "tA1":
				sawA1 = true
				a1Count++
			case "tA2":
				sawA2 = true
			case "tB1":
				sawB1 = true
			case "tA0":
				mu.Unlock()
				t.Fatalf("stale snapshotVersion event tA0 must be dropped")
			}
		}
		mu.Unlock()
		if sawA1 && sawA2 && sawB1 {
			if a1Count != 1 {
				t.Fatalf("duplicate cursor event tA1 emitted %d times, want 1", a1Count)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if got, _ := aLastEventID.Load().(string); got != "cur-1" {
		t.Fatalf("expected reconnect Last-Event-ID=cur-1, got %q", got)
	}

	// Revoke project A; project B MUST remain connected and visible.
	if !b.Revoke(kA) {
		t.Fatal("expected Revoke(kA)=true")
	}
	snaps := b.StatusForIdentity("inst-1", "u-1", "dev-1")
	if len(snaps) != 1 || snaps[0].Key.ProjectID != "proj-b" || snaps[0].State != StateConnected {
		t.Fatalf("expected only connected proj-b after revoking proj-a, got %+v", snaps)
	}
	// Wrong identity sees nothing.
	if other := b.StatusForIdentity("inst-1", "u-other", "dev-1"); len(other) != 0 {
		t.Fatalf("expected empty status for other user, got %+v", other)
	}
}

func TestBrokerAuthFailureAndLeaseExpiryStopStream(t *testing.T) {
	var hits401 atomic.Int32
	srvDone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer expired-tok" {
			hits401.Add(1)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-srvDone:
		}
	}))
	defer func() {
		close(srvDone)
		srv.CloseClientConnections()
		srv.Close()
	}()

	b := NewBroker(Config{MinBackoff: 15 * time.Millisecond, MaxBackoff: 50 * time.Millisecond})
	b.Start(context.Background())
	defer b.Stop()

	k401 := ScopeKey{InstanceID: "inst-1", UserID: "u-1", ProjectID: "proj-401", DeviceID: "dev-1", MemberEpoch: 1}
	if _, err := b.Subscribe(SubscribeRequest{Key: k401, PanelURL: srv.URL, SessionToken: "expired-tok"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	if hits401.Load() != 1 {
		t.Fatalf("expected broker to stop hammering after 401, got %d hits", hits401.Load())
	}
	snaps := b.StatusForIdentity("inst-1", "u-1", "dev-1")
	if len(snaps) != 1 || snaps[0].State != StateAuthFailed {
		t.Fatalf("expected auth_failed state, got %+v", snaps)
	}

	kExp := ScopeKey{InstanceID: "inst-1", UserID: "u-1", ProjectID: "proj-exp", DeviceID: "dev-1", MemberEpoch: 1}
	if _, err := b.Subscribe(SubscribeRequest{Key: kExp, PanelURL: srv.URL, SessionToken: "short-tok", LeaseDuration: 80 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	var expState State
	for _, s := range b.StatusForIdentity("inst-1", "u-1", "dev-1") {
		if s.Key.ProjectID == "proj-exp" {
			expState = s.State
		}
	}
	if expState != StateExpired {
		t.Fatalf("expected expired state after lease elapses, got %q", expState)
	}
}

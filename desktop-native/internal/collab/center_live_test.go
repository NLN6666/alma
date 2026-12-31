//go:build !js

package collab

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestCenterLiveReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var opens atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/team/api/projects/p/center/live" || r.URL.RawQuery != "" || r.Header.Get("Origin") != "https://"+r.Host || r.Header.Get("Cookie") != sessionCookieName+"=test" {
			t.Error("wrong endpoint or login scope")
			return
		}
		n := opens.Add(1)
		if n == 1 {
			http.Redirect(w, r, "/different", http.StatusFound)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		var proof map[string]string
		if wsjson.Read(ctx, conn, &proof) != nil || proof["kind"] != "cluster" || proof["user"] != "u" || proof["device"] != "d" || proof["presence"] != "lease" {
			t.Error("missing device proof")
			return
		}
		_ = wsjson.Write(ctx, conn, LiveHint{Type: "ready"})
		if n == 2 {
			return
		}
		_ = wsjson.Write(ctx, conn, LiveHint{Type: "ping"})
		_ = wsjson.Write(ctx, conn, LiveHint{Type: "task", ID: "invite", Revision: 2})
		_, _, _ = conn.Read(ctx)
	}))
	defer server.Close()
	c, err := NewClient(server.URL+"/team/", ClientOptions{Transport: server.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := &http.Response{Header: make(http.Header)}
	r.Header.Add("Set-Cookie", sessionCookieName+"=test; Path=/; Secure; HttpOnly")
	c.captureCookies(r)
	want := []string{"offline", "ready", "offline", "ready", "task"}
	c.WatchCenter(ctx, "p", "cluster", "u", "d", "lease", func(h LiveHint) {
		if len(want) == 0 || h.Type != want[0] {
			t.Fatalf("unexpected live event: %s", h.Type)
		}
		want = want[1:]
		if h.Type == "task" {
			if h.ID != "invite" || h.Revision != 2 {
				t.Error("replayed wrong task revision")
			}
			cancel()
		}
	})
	if len(want) != 0 || opens.Load() != 3 {
		t.Fatal("did not reconnect and catch up")
	}
}

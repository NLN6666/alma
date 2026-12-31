package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/internal/proxy"
	"github.com/yetone/alma/server-go/internal/router"
)

func TestCollabCodexDraftIngress(t *testing.T) {
	draft := "/api/collab/codex/draft"
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != draft || r.Header.Get("X-Alma-Team-Model") != "codex" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer downstream.Close()
	s := &Server{
		Registry: router.New(""),
		Proxy:    proxy.New(func() string { return strings.TrimPrefix(downstream.URL, "http://") }, nil),
	}
	for _, tt := range []struct {
		name, addr, host, path, header, value string
		status                                int
	}{
		{"desktop", "127.0.0.1:23456", "127.0.0.1", draft, "X-Alma-Team-Model", "codex", http.StatusNoContent},
		{"LAN pretending loopback", "192.168.1.2:12345", "127.0.0.1", draft, "X-Alma-Team-Model", "codex", http.StatusForbidden},
		{"host from forwarded service", "127.0.0.1:23456", "my-host", draft, "X-Alma-Team-Model", "codex", http.StatusForbidden},
		{"browser with explicit opt-in", "[::1]:23456", "localhost", draft, "Sec-Fetch-Site", "same-origin", http.StatusForbidden},
		{"paired-phone tunnel with opt-in stripped", "127.0.0.1:23456", "127.0.0.1", draft, "", "", http.StatusForbidden},
		{"Express case and slash alias", "192.168.1.2:12345", "127.0.0.1", "/API/Collab/Codex/Draft/", "X-Alma-Team-Model", "codex", http.StatusForbidden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://"+tt.host+tt.path, strings.NewReader("{}"))
			r.RemoteAddr = tt.addr
			if tt.header != "" {
				r.Header.Set(tt.header, tt.value)
			}
			if tt.header == "Sec-Fetch-Site" {
				r.Header.Set("X-Alma-Team-Model", "codex")
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != tt.status {
				t.Fatalf("status = %d, want %d, body = %q", w.Code, tt.status, w.Body)
			}
		})
	}
}

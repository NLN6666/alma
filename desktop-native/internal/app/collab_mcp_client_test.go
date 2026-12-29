package app

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func panelTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	panelClients.reset()
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	// Exercise the real x3 bundle loader. Restore the previous cached settings.
	x3CA.Lock()
	setting, path, pool := x3CA.setting, x3CA.path, x3CA.pool
	x3CA.setting, x3CA.path, x3CA.pool = "", "", nil
	x3CA.Unlock()
	t.Cleanup(func() {
		panelClients.reset()
		panelClients.tlsConfig = nil
		x3CA.Lock()
		x3CA.setting, x3CA.path, x3CA.pool = setting, path, pool
		x3CA.Unlock()
	})
	panelTestCA(t, srv, "roots")
	return srv
}

func panelTestCA(t *testing.T, srv *httptest.Server, name string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), name+".pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	// Exercise the platform override separately in a fresh test process.
	// SSL_CERT_FILE may populate Go's process-wide system root cache.
	if os.Getenv("ALMA_TEST_MCP_SSL_FILE") == "1" {
		t.Setenv("SSL_CERT_FILE", file)
		return file
	}
	x3CA.Lock()
	x3CA.setting = file
	x3CA.Unlock()
	return file
}

func panelTestRequest(t *testing.T, r *http.Request) (uint64, string) {
	t.Helper()
	var req struct {
		ID     uint64
		Method string
		Params struct{ Name string }
	}
	if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/mcp") || json.NewDecoder(r.Body).Decode(&req) != nil || req.Method != "tools/call" || req.ID == 0 || r.Header.Get("Cookie") != "" || r.Header.Get("Mcp-Session-Id") != "" {
		t.Error("invalid request or leaked session")
	}
	return req.ID, req.Params.Name
}

func panelJSON(id uint64, text string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":%q}]}}`, id, text)
}

func TestPanelMCPC28Reuse(t *testing.T) {
	var requests atomic.Int32
	file := filepath.Join(t.TempDir(), "agents.json")
	srv := panelTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		id, name := panelTestRequest(t, r)
		index := requests.Add(1)
		user := "A"
		if index%2 == 0 {
			user = "B"
		}
		if index > 100 {
			user = "C"
		}
		if r.Header.Get("Authorization") != "Bearer cpat_"+user {
			t.Error("wrong authorization")
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Set-Cookie", "session=forbidden")
		w.Header().Set("Mcp-Session-Id", "forbidden")
		text := fmt.Sprintf(`{"user":%q}`, user)
		switch name {
		case "revoke":
			if err := os.WriteFile(file, []byte("[]"), 0600); err != nil {
				t.Error(err)
			}
		case "whoami":
			text = `{"userId":"A","token":{"scopes":["panel:read"],"projectIds":["p"]}}`
		case "get_project":
			text = `{"projectId":"p","tasks":[{"taskId":"t"}]}`
		case "get_task":
			text = `{"projectId":"p","taskId":"t","version":2}`
		}
		io.WriteString(w, panelJSON(id, text))
	})
	panel := srv.URL + "/"
	t.Setenv("ALMA_COLLAB_MCP_FILE", file)
	set := func(token string) {
		rows, err := json.Marshal([]workAgent{{Panel: panel, User: "A", Project: "p", Token: "cpat_" + token}, {Panel: panel, User: "B", Project: "p", Token: "cpat_B"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, rows, 0600); err != nil {
			t.Fatal(err)
		}
	}
	set("A")
	identity := linkIdentity{Project: "p", Task: "t", Version: "2", User: "A"}
	a, err := workAgentFor(panel, identity)
	if err != nil {
		t.Fatal(err)
	}
	b, err := workAgentFor(panel, linkIdentity{Project: "p", User: "B"})
	if err != nil {
		t.Fatal(err)
	}
	var reused, connections atomic.Int32
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		connections.Add(1)
		if info.Reused {
			reused.Add(1)
		}
	}})
	var timings []int64
	for i := 0; i < 100; i++ {
		agent := a
		if i%2 == 1 {
			agent = b
		}
		var out struct{ User string }
		start := time.Now()
		if err := agent.call(ctx, "read", struct{}{}, &out); err != nil || out.User != agent.User {
			t.Fatalf("call %d: %v", i, err)
		}
		timings = append(timings, time.Since(start).Microseconds())
	}
	if requests.Load() != 100 || connections.Load() != 100 || reused.Load() < 95 {
		t.Fatalf("requests=%d connections=%d reused=%d", requests.Load(), connections.Load(), reused.Load())
	}
	sort.Slice(timings, func(i, j int) bool { return timings[i] < timings[j] })
	t.Logf("serial success=%d reused=%d new=%d p50=%dus p95=%dus", requests.Load(), reused.Load(), connections.Load()-reused.Load(), timings[49], timings[94])
	set("C")
	if a.call(ctx, "submit_task", nil, new(any)) == nil || requests.Load() != 100 {
		t.Fatal("stale credential dispatched")
	}
	fresh, err := workAgentFor(panel, identity)
	t.Setenv("ALMA_COLLAB_POOL", "0")
	beforeRollback := reused.Load()
	if err != nil || fresh.check(ctx, identity) != nil || requests.Load() != 103 {
		t.Fatal("fresh scope verification failed")
	}
	if reused.Load() != beforeRollback {
		t.Fatal("pooled connection survived rollback")
	}
	var stale struct{ User string }
	if fresh.call(ctx, "revoke", nil, &stale) == nil || stale.User != "" || requests.Load() != 104 {
		t.Fatal("in-flight response survived revocation")
	}
	set("C")
	t.Setenv("ALMA_COLLAB_MCP_FILE", "")
	if fresh.call(ctx, "submit_task", nil, new(any)) == nil || requests.Load() != 104 {
		t.Fatal("revoked credential dispatched")
	}
}

func panelTestProxy(t *testing.T, dest string, closed chan<- struct{}) (string, *atomic.Int32) {
	t.Helper()
	var count atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Header.Get("Authorization") != "" {
			t.Error("invalid proxy request")
			return
		}
		dst, err := net.DialTimeout("tcp", dest, time.Second)
		if err != nil {
			t.Error(err)
			return
		}
		defer dst.Close()
		src, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer src.Close()
		count.Add(1)
		defer func() { closed <- struct{}{} }()
		io.WriteString(src, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { io.Copy(dst, buf); dst.Close() }()
		io.Copy(src, dst)
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL, &count
}

func TestPanelMCPC28Rotation(t *testing.T) {
	var requests atomic.Int32
	srv := panelTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		id, _ := panelTestRequest(t, r)
		if (requests.Add(1) == 4) != (len(r.TLS.PeerCertificates) > 0) {
			t.Error("wrong TLS client identity")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, panelJSON(id, "true"))
	})
	closed := make(chan struct{}, 10)
	first, n1 := panelTestProxy(t, srv.Listener.Addr().String(), closed)
	second, n2 := panelTestProxy(t, srv.Listener.Addr().String(), closed)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	t.Setenv("HTTPS_PROXY", first)
	// The fixture TLS certificate has example.com as a SAN. CONNECT always
	// terminates at the loopback listener above, without name resolution.
	ag := workAgent{Panel: "https://example.com/a/", Token: "cpat_fixture", hostGrant: func(workAgent, string, any) bool { return true }}
	call := func() {
		t.Helper()
		var ok bool
		if err := ag.call(t.Context(), "read", nil, &ok); err != nil || !ok {
			t.Fatal(err)
		}
	}
	call()
	t.Setenv("HTTPS_PROXY", second)
	call()
	bundle := panelTestCA(t, srv, "replacement")
	call()
	panelClients.tlsConfig = func() *tls.Config {
		cfg := panelClients.customTLS()
		cfg.Certificates = srv.TLS.Certificates
		return cfg
	}
	call()
	panelClients.tlsConfig = nil
	call()
	ag.Panel = "https://example.com/b/"
	call()
	// Revoke trust: no previous authenticated tunnel can be used.
	if err := os.WriteFile(bundle, []byte(x3TestPEM), 0600); err != nil {
		t.Fatal(err)
	}
	if ag.call(t.Context(), "read", nil, new(bool)) == nil || requests.Load() != 6 || n1.Load() != 1 || n2.Load() != 6 {
		t.Fatalf("requests=%d tunnels=%d/%d", requests.Load(), n1.Load(), n2.Load())
	}
	deadline := time.After(2 * time.Second)
	for i := 0; i < 7; i++ {
		select {
		case <-closed:
		case <-deadline:
			t.Fatalf("only %d tunnels retired", i)
		}
	}
	t.Logf("requests=%d proxy tunnels=%d/%d including rejected handshake, all closed", requests.Load(), n1.Load(), n2.Load())
}

func TestPanelMCPC29(t *testing.T) {
	var requests atomic.Int32
	started := make(chan struct{}, 1)
	stopped := make(chan struct{}, 1)
	srv := panelTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		id, name := panelTestRequest(t, r)
		raw := panelJSON(id, "true")
		w.Header().Set("Content-Type", "application/json")
		wait := func() {
			select {
			case <-r.Context().Done():
				stopped <- struct{}{}
			case <-time.After(3 * time.Second):
				t.Error("request not closed")
			}
		}
		switch name {
		case "stream", "truncated-stream", "open-stream", "large-stream":
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			if name == "large-stream" {
				io.WriteString(w, ":"+strings.Repeat("x", panelResponseLimit)+"\n\ndata:"+raw+"\n\n")
				return
			}
			for _, chunk := range []string{":ping\r", "\ndata: {\"method\":\"notifications/progress\"}\r\n\r", "\nevent: message\nda", "ta: {\ndata: " + raw[1:] + "\r", "\n"} {
				io.WriteString(w, chunk)
				w.(http.Flusher).Flush()
			}
			if name == "truncated-stream" {
				return
			}
			if name == "stream" {
				io.WriteString(w, "\n")
				w.(http.Flusher).Flush()
			}
			wait()
		case "limit", "over":
			size := panelResponseLimit
			if name == "over" {
				size++
			}
			io.WriteString(w, raw+strings.Repeat(" ", size-len(raw)))
		case "truncated":
			w.Header().Set("Content-Length", fmt.Sprint(len(raw)+1))
			io.WriteString(w, raw)
		case "short-sse":
			body := "data:" + raw + "\n\n"
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Content-Length", fmt.Sprint(len(body)+1))
			io.WriteString(w, body)
		case "bad-id":
			io.WriteString(w, panelJSON(id+1, "true"))
		case "bad-json":
			io.WriteString(w, "{")
		case "refused":
			io.WriteString(w, strings.Replace(panelJSON(id, "DENIED: private"), "\"content\"", "\"isError\":true,\"content\"", 1))
		case "redirect":
			http.Redirect(w, r, "/mcp", 307)
		case "submit_task":
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
		case "cancel":
			started <- struct{}{}
			wait()
		case "silent":
			wait()
		default:
			io.WriteString(w, raw)
		}
	})
	ag := workAgent{Panel: srv.URL + "/", Token: "cpat_fixture", hostGrant: func(workAgent, string, any) bool { return true }}
	for _, name := range []string{"stream", "limit", "over", "large-stream", "truncated-stream", "truncated", "short-sse", "bad-id", "bad-json", "refused", "redirect", "submit_task", "silent", "open-stream", "cancel"} {
		t.Run(name, func(t *testing.T) {
			before := requests.Load()
			timeout := 2 * time.Second
			if name == "silent" || name == "open-stream" {
				timeout = 300 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			if name == "cancel" {
				go func() {
					select {
					case <-started:
						cancel()
					case <-ctx.Done():
					}
				}()
			}
			var ok bool
			err := ag.call(ctx, name, struct{}{}, &ok)
			switch name {
			case "stream", "limit":
				if err != nil || !ok {
					t.Fatal(err)
				}
			case "refused":
				if err != panelRefusal("DENIED") {
					t.Fatal(err)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case "silent", "open-stream":
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal(err)
				}
			default:
				if err != errWorkAgent || ok {
					t.Fatal("unexpected outcome", err)
				}
			}
			if requests.Load() != before+1 {
				t.Fatal("missing or replayed call")
			}
			switch name {
			case "stream", "cancel", "silent", "open-stream":
				select {
				case <-stopped:
				case <-time.After(time.Second):
					t.Fatal("handler not released")
				}
			}
			if err := ag.call(t.Context(), "recover", nil, &ok); err != nil || !ok || requests.Load() != before+2 {
				t.Fatal("recovery failed", err)
			}
		})
	}
	t.Logf("server requests including recovery=%d", requests.Load())
}

func TestPanelMCPHostGrant(t *testing.T) {
	var requests atomic.Int32
	srv := panelTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		id, name := panelTestRequest(t, r)
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if name == "whoami" {
			io.WriteString(w, panelJSON(id, `{"userId":"A","token":{"scopes":["panel:read","panel:write"],"projectIds":["p"]}}`))
			return
		}
		io.WriteString(w, panelJSON(id, "true"))
	})
	g := &panelGrant{panel: srv.URL + "/", client: &api.Client{}, panelAccess: panelAccess{submit: true, token: "cpat_test"}}
	g.key = linkStoreKey(g.client.Base, g.panel, "A")
	g.binding.Project = "p"
	g.edge.Task = "t"
	live := true
	ag := g.writeAgent(linkIdentity{Project: "p", Task: "t", User: "A"}, "submit_task", func(validate func()) bool {
		if live {
			validate()
		}
		return live
	})
	ctx := t.Context()
	args := map[string]any{"projectId": "p", "taskId": "t"}
	if verifyAvatarToken(ctx, ag.call, linkIdentity{User: "A", Project: "p"}) != nil || ag.call(ctx, "submit_task", args, new(bool)) != nil {
		t.Fatal("positive grant denied")
	}
	deny := func(a workAgent) {
		if a.call(ctx, "submit_task", args, new(bool)) == nil || requests.Load() != 2 {
			t.Fatal("stale grant dispatched")
		}
	}
	unbound := ag
	unbound.hostGrant = nil
	deny(unbound)
	g.submit = false
	deny(g.writeAgent(linkIdentity{Project: "p", Task: "t", User: "A"}, "submit_task", func(validate func()) bool { validate(); return true }))
	g.submit = true
	args["taskId"] = "foreign"
	deny(ag)
	args["taskId"] = "t"
	g.token = "cpat_rotated"
	deny(ag)
	g.token = ag.Token
	live = false
	deny(ag)
	live = true
	g.revision++
	deny(ag)
	t.Logf("host requests=%d denied=6", requests.Load())
}

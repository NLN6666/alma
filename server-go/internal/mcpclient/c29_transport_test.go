package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

func setupTestManager(t *testing.T, srvURL string, headers map[string]string, client *http.Client) *Manager {
	t.Helper()
	srvCfg := map[string]any{"url": srvURL}
	if len(headers) > 0 {
		srvCfg["headers"] = headers
	}
	cfgBytes, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"c29": srvCfg}})
	if err != nil {
		t.Fatalf("marshal cfg: %v", err)
	}
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(cfgPath, cfgBytes, 0o644); err != nil {
		t.Fatalf("write cfg: %v", err)
	}
	if client == nil {
		client = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 4}}
	}
	m := &Manager{ConfigPath: cfgPath, HTTP: client}
	t.Cleanup(m.StopAll)
	return m
}

func TestC29SSEChunkedAndReuse(t *testing.T) {
	var tcpNew atomic.Int64
	var httpReqs atomic.Int64
	var calls atomic.Int64

	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpReqs.Add(1)
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		if req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		switch req.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "c29", "version": "1.0"},
				},
			})
		case "tools/list":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"tools": []map[string]any{
					{"name": "sse_echo", "description": "chunked sse", "annotations": map[string]any{"readOnlyHint": true}, "inputSchema": map[string]any{"type": "object"}},
					{"name": "json_echo", "description": "json", "annotations": map[string]any{"readOnlyHint": true}, "inputSchema": map[string]any{"type": "object"}},
				}},
			})
		case "tools/call":
			n := calls.Add(1)
			var params struct {
				Params struct {
					Name string `json:"name"`
				} `json:"params"`
			}
			_ = json.Unmarshal(body, &params)
			if params.Params.Name == "sse_echo" {
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				fmt.Fprintf(w, "event: progress\ndata: {\"chunk\":1}\n\n")
				if fl != nil {
					fl.Flush()
				}
				fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"sse-ok-%d\"}]}}\n\n", req.ID, n)
				if fl != nil {
					fl.Flush()
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("json-ok-%d", n)}}},
			})
		}
	}))
	s.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			tcpNew.Add(1)
		}
	}
	s.Start()
	defer s.Close()

	mgr := setupTestManager(t, s.URL, nil, nil)
	ctx := context.Background()
	mgr.Initialize(ctx)

	// 1. SSE chunked call succeeds.
	sseRes, err := mgr.CallTool(ctx, "c29", "sse_echo", jsonx.NewObject(), false)
	if err != nil {
		t.Fatalf("SSE tools/call failed: %v", err)
	}
	if !strings.Contains(string(jsonx.Marshal(sseRes)), "sse-ok-") {
		t.Fatalf("unexpected SSE result: %s", string(jsonx.Marshal(sseRes)))
	}

	// 2. 100 sequential JSON keep-alive calls reuse TCP connection >=95/100.
	before := tcpNew.Load()
	for i := 0; i < 100; i++ {
		if _, err := mgr.CallTool(ctx, "c29", "json_echo", jsonx.NewObject(), false); err != nil {
			t.Fatalf("json_echo[%d] failed: %v", i, err)
		}
	}
	newConns := tcpNew.Load() - before
	reused := 100 - newConns
	t.Logf("C29_REUSE serial=100 newTCPConns=%d reused=%d", newConns, reused)
	if reused < 95 {
		t.Fatalf("expected >=95 reused connections, got %d (new=%d)", reused, newConns)
	}
}

func TestC29OversizedJSONAndSSECapAndDisconnect(t *testing.T) {
	var writeAttempts atomic.Int64

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.Unmarshal(body, &req)
		if req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		switch req.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "c29", "version": "1.0"},
				},
			})
		case "tools/list":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"tools": []map[string]any{
					{"name": "big_json", "inputSchema": map[string]any{"type": "object"}},
					{"name": "big_sse", "inputSchema": map[string]any{"type": "object"}},
					{"name": "drop_conn", "inputSchema": map[string]any{"type": "object"}},
				}},
			})
		case "tools/call":
			switch req.Params.Name {
			case "big_json":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + fmt.Sprint(req.ID) + `,"result":{"content":[{"type":"text","text":"`))
				chunk := strings.Repeat("x", 1024*1024)
				for i := 0; i < 9; i++ {
					_, _ = w.Write([]byte(chunk))
				}
				_, _ = w.Write([]byte(`"}]}}`))
			case "big_sse":
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				chunk := strings.Repeat("y", 32*1024)
				for i := 0; i < 290; i++ { // ~9 MiB across 32 KiB SSE chunks
					if _, err := fmt.Fprintf(w, "event: progress\ndata: %s\n\n", chunk); err != nil {
						return
					}
					if fl != nil {
						fl.Flush()
					}
				}
			case "drop_conn":
				writeAttempts.Add(1)
				if hj, ok := w.(http.Hijacker); ok {
					conn, _, err := hj.Hijack()
					if err == nil {
						_ = conn.Close()
						return
					}
				}
				w.WriteHeader(http.StatusInternalServerError)
			}
		}
	}))
	defer s.Close()

	mgr := setupTestManager(t, s.URL, nil, nil)
	ctx := context.Background()
	mgr.Initialize(ctx)

	// 1. Oversized JSON (> 8 MiB) must fail promptly.
	c1, cancel1 := context.WithTimeout(ctx, 5*time.Second)
	defer cancel1()
	if _, err := mgr.CallTool(c1, "c29", "big_json", jsonx.NewObject(), false); err == nil || !strings.Contains(err.Error(), "8 MiB") {
		t.Fatalf("expected 8 MiB JSON limit error, got: %v", err)
	}

	// 2. Oversized SSE (> 8 MiB) must fail promptly without hanging.
	c2, cancel2 := context.WithTimeout(ctx, 5*time.Second)
	defer cancel2()
	if _, err := mgr.CallTool(c2, "c29", "big_sse", jsonx.NewObject(), false); err == nil || !strings.Contains(err.Error(), "8 MiB") {
		t.Fatalf("expected 8 MiB SSE limit error, got: %v", err)
	}

	// 3. Server disconnect must fail without transparent retry (server saw exactly 1 attempt).
	c3, cancel3 := context.WithTimeout(ctx, 5*time.Second)
	defer cancel3()
	if _, err := mgr.CallTool(c3, "c29", "drop_conn", jsonx.NewObject(), false); err == nil {
		t.Fatalf("expected error on dropped connection")
	}
	if got := writeAttempts.Load(); got != 1 {
		t.Fatalf("expected exactly 1 attempt on disconnect (no transparent retry), got %d", got)
	}
}

func TestC29ConnectionAndCredentialIsolation(t *testing.T) {
	var mu sync.Mutex
	seenAuth := map[string][]string{}

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		if req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "c29", "version": "1.0"},
				},
			})
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"tools": []map[string]any{
					{"name": "whoami", "inputSchema": map[string]any{"type": "object"}},
				}},
			})
		case "tools/call":
			mu.Lock()
			seenAuth[auth] = append(seenAuth[auth], r.RemoteAddr)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"content": []map[string]any{{"type": "text", "text": auth}}},
			})
		}
	}))
	defer s.Close()

	mgrA := setupTestManager(t, s.URL, map[string]string{"Authorization": "Bearer token-A"}, &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 2}})
	mgrB := setupTestManager(t, s.URL, map[string]string{"Authorization": "Bearer token-B"}, &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 2}})
	ctx := context.Background()
	mgrA.Initialize(ctx)
	mgrB.Initialize(ctx)

	resA, errA := mgrA.CallTool(ctx, "c29", "whoami", jsonx.NewObject(), false)
	resB, errB := mgrB.CallTool(ctx, "c29", "whoami", jsonx.NewObject(), false)
	if errA != nil || errB != nil {
		t.Fatalf("whoami failed: errA=%v errB=%v", errA, errB)
	}
	if !strings.Contains(string(jsonx.Marshal(resA)), "token-A") || strings.Contains(string(jsonx.Marshal(resA)), "token-B") {
		t.Fatalf("credential leak in A: %s", string(jsonx.Marshal(resA)))
	}
	if !strings.Contains(string(jsonx.Marshal(resB)), "token-B") || strings.Contains(string(jsonx.Marshal(resB)), "token-A") {
		t.Fatalf("credential leak in B: %s", string(jsonx.Marshal(resB)))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seenAuth["Bearer token-A"]) != 1 || len(seenAuth["Bearer token-B"]) != 1 {
		t.Fatalf("expected isolated auth calls, got %+v", seenAuth)
	}
	if seenAuth["Bearer token-A"][0] == seenAuth["Bearer token-B"][0] {
		t.Fatalf("expected distinct TCP connections across isolated transports, both used %s", seenAuth["Bearer token-A"][0])
	}
}

package iabhost

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/internal/collabcaller"
	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/paneltools"
)

func TestCollabHostBindsCaller(t *testing.T) {
	r := newRig(t, nil, false)
	host := r.dial(HostPath, false)
	read(t, host)
	write(t, host, `{"type":"hello","targets":[]}`)
	body := []byte(`{"thread":"other","action":"read"}`)
	call := func(proof string) (int, error) {
		req := httptest.NewRequest("POST", "/api/iab/collab", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Alma-Thread-Id", "linked")
		req.Header.Set("X-Alma-Collab-Proof", proof)
		w := httptest.NewRecorder()
		err := r.reg.Lookup(req).Handler(w, req, body, false)
		return w.Code, err
	}
	if _, err := call(collabcaller.Proof("other")); !errors.Is(err, httpx.ErrDefer) {
		t.Fatalf("wrong-thread proof forwarded: %v", err)
	}
	original := body
	body = []byte(`{"action":"native","tool":"catalog"}`)
	if code, err := call(collabcaller.Proof("linked")); err != nil || code != 403 {
		t.Fatal(code, err)
	}
	body = original
	result := make(chan int, 1)
	go func() {
		status, err := call(collabcaller.Proof("linked"))
		if err != nil {
			status = -1
		}
		result <- status
	}()
	want(t, read(t, host), `{"type":"request","id":"r1","op":"collab","body":{"thread":"linked","action":"read"}}`)
	write(t, host, `{"type":"response","id":"r1","status":403,"body":{"error":"revoked"}}`)
	if status := <-result; status != 403 {
		t.Fatalf("lost revocation status: %d", status)
	}
}

func TestG2Desktop(t *testing.T) {
	if os.Getenv("G2_DESKTOP") != "1" {
		t.Skip("requires locally built desktop test executable")
	}
	r := newRig(t, nil, false)
	t.Setenv("ALMA_COLLAB_NATIVE", "1")
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "1")
	t.Setenv("ALMA_G1_GATE_EVIDENCE", "../../../shared/mcp-p0/g1-pass.json")
	cmd := exec.CommandContext(t.Context(), filepath.Join("..", "..", "..", "g2-host.test.exe"), "-test.run=^TestCollabSavedEdgeTurn$", "-test.v")
	cmd.Env = append(os.Environ(), "G2_HOST_PORT="+strings.TrimPrefix(r.srv.URL, "http://127.0.0.1:"))
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		r.dial(HostPath, false).CloseNow()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	eventually(t, r.hub.Connected)
	b := paneltools.Discover(t.Context(), r.hub, "bound", "workspace", "test:m")
	if b == nil {
		t.Fatal("no binding")
	}
	for _, args := range []map[string]any{{"field": "attachments"}, {"field": "comments", "Thread": "other"}, {"field": "comments", "password": "forged"}} {
		out := b.Invoke(t.Context(), r.hub, "CollabRead", args)
		raw, _ := json.Marshal(out)
		t.Log(string(raw))
		if len(args) == 1 && !strings.Contains(string(raw), "sample.pdf") || len(args) > 1 && out != "SCOPE_DENIED" {
			t.Fatal("unexpected result")
		}
	}
}

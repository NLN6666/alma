package iabhost

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/internal/collabcaller"
	"github.com/yetone/alma/server-go/internal/httpx"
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

package nupdate

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// A download whose connection goes quiet ends in ErrStalled instead of
// hanging (T3Code #26244); one that keeps sending is not cut off.
func TestDownloadStallGivesUp(t *testing.T) {
	old := StallTimeout
	StallTimeout = time.Second
	defer func() { StallTimeout = old }()
	release := make(chan struct{})
	defer close(release)
	// Exercise the same encrypted stream as an update feed. Local HTTP
	// filters can buffer a whole cleartext response despite Flush.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1600")
		w.Write(make([]byte, 100))
		w.(http.Flusher).Flush()
		if r.URL.Path == "/slow" {
			// Trickles in under the timeout, then completes.
			for range 15 {
				time.Sleep(100 * time.Millisecond)
				w.Write(make([]byte, 100))
				w.(http.Flusher).Flush()
			}
			return
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	u := &Updater{Client: srv.Client()}
	dst := filepath.Join(t.TempDir(), "a.zip")
	start := time.Now()
	sum := sha512.Sum512(make([]byte, 1600))
	file := File{Size: 1600, SHA512: base64.StdEncoding.EncodeToString(sum[:])}
	err := u.download(context.Background(), &Update{URL: srv.URL + "/dead", File: file}, dst, nil)
	if !errors.Is(err, ErrStalled) {
		t.Fatalf("err = %v, want ErrStalled", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("gave up after %v", d)
	}
	err = u.download(context.Background(), &Update{URL: srv.URL + "/slow", File: file}, dst, nil)
	if err != nil {
		t.Fatalf("a trickling download did not complete: %v", err)
	}
}

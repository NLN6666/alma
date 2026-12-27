package app

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func TestCollabSaveReplacement(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "report.txt")
	if err := os.WriteFile(dest, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	broken := io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(io.ErrUnexpectedEOF))
	if err := k1DlCopy(broken, dest); err != io.ErrUnexpectedEOF {
		t.Fatalf("copy error: %v", err)
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "original" {
		t.Fatalf("lost original: %q %v", data, err)
	}
	if err := k1DlCopy(strings.NewReader("replacement"), dest); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "replacement" {
		t.Fatalf("replacement: %q %v", data, err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatalf("leftover downloads: %v %v", files, err)
	}
}

func TestCollabSites(t *testing.T) {
	for _, raw := range []string{"http://panel.test", "https://a@panel.test", "https://panel.test/?code=x", "https://panel.test:65536", "https://panel.test/a/../", "https://panel.test/%2e%2e", "https://panel.test/a\\b"} {
		if collabBase(raw) != "" {
			t.Errorf("accepted %q", raw)
		}
	}
	if got := collabBase("https://PANEL.test:443/cp"); got != "https://panel.test/cp/" {
		t.Fatalf("unexpected deployment path: %q", got)
	}
}

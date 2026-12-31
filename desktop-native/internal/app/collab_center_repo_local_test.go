//go:build !js

package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCollabCenterRepoLocalTargetNeverFollowsLinks(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "kept.go")
	if err := os.WriteFile(path, []byte("package code"), 0600); err != nil {
		t.Fatal(err)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := centerRepoLocalTarget(realRoot, "kept.go", false); !ok || filepath.Base(got) != "kept.go" {
		t.Fatalf("failed to resolve a real file: %q", got)
	}
	for _, candidate := range []string{"../kept.go", ".git/config", "kept.go/..", "kept.go:other", "missing"} {
		if got, ok := centerRepoLocalTarget(realRoot, candidate, false); ok {
			t.Fatalf("invalid repository path opened %q", got)
		}
	}
	if err := os.Symlink(path, filepath.Join(realRoot, "alias.go")); err == nil {
		if got, ok := centerRepoLocalTarget(realRoot, "alias.go", false); ok {
			t.Fatalf("symbolic link opened %q", got)
		}
	}
}

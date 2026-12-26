package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCollabWorkReferenceSelection(t *testing.T) {
	w := workState{proof: workProof{linkIdentity: linkIdentity{Project: "project", Task: "task", Version: "42"}, Reference: workReference{Title: "omit me", Description: "chosen", Checklist: "omit too"}}, picked: [5]bool{false, true}}
	q := workQuote{Head: "abc", Number: "7", Text: "private"}
	if msg := w.message(q); !strings.Contains(msg, "chosen") || strings.Contains(msg, "omit") || strings.Contains(msg, "private") {
		t.Fatal(msg)
	}
	w.picked[1] = false
	if w.message(q) != "" {
		t.Fatal("empty selection must not send")
	}
	w.picked[4] = true
	if msg := w.message(q); !strings.Contains(msg, "private") || !strings.Contains(msg, "abc") || strings.Contains(msg, "chosen") {
		t.Fatal(msg)
	}
}
func TestCollabWorkDirtyGuard(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	git := func(args ...string) {
		c := exec.Command("git", args...)
		c.Dir = dir
		if out, e := c.CombinedOutput(); e != nil {
			t.Fatalf("git: %s", out)
		}
	}
	git("init", "-q")
	git("-c", "user.email=fixture@example.invalid", "-c", "user.name=fixture", "commit", "--allow-empty", "-qm", "initial")
	p := filepath.Join(dir, "dirty")
	if err := os.WriteFile(p, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	a, e := workSnapshot(ctx, dir)
	if e != nil {
		t.Fatal(e)
	}
	if err := os.WriteFile(p, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	b, e := workSnapshot(ctx, dir)
	if e != nil || a.Digest == b.Digest {
		t.Fatal("untracked change escaped pending intent")
	}
	for _, name := range []string{"dirty", "../outside", ".git/config", "-a"} {
		if _, e := workFile(ctx, dir, name); e == nil {
			t.Fatal(name)
		}
	}
}
func TestCollabWorkPreflightDoesNotLockRetry(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // No gt: the initial PR lookup cannot run.
	r := workRemote{Host: "https://fixture.invalid", ID: "1", Branch: "dev", Base: "main", Head: "abc", RemoteSHA: "abc"}
	ctx := context.Background()
	t.Cleanup(func() { cvLocalDel(r.writeKey("create")) })
	if _, err := r.publish(ctx, t.TempDir(), "origin", "create", "title", ""); err != errWorkRemote {
		t.Fatalf("preflight: %v", err)
	}
	if err := r.beginWrite(ctx, "create"); err != nil {
		t.Fatalf("preflight blocked a fresh confirmation: %v", err)
	}
	r.reconcile("")
	if err := r.beginWrite(ctx, "create"); err != errWorkUnknown {
		t.Fatal("branch alone cannot prove a PR was created")
	}
	r.reconcile("42")
	if _, pending := cvLocalGet(r.writeKey("create")); pending {
		t.Fatal("verified PR remained locked")
	}
}

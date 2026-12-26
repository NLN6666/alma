package app

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func TestCollabLinkIdentity(t *testing.T) {
	const base = "https://panel.test/one/"
	key := linkStoreKey("http://localhost:1", base, "u")
	for _, other := range []string{linkStoreKey("http://localhost:2", base, "u"), linkStoreKey("http://localhost:1", base, "v"), linkStoreKey("http://localhost:1", "https://panel.test/two/", "u")} {
		if other == key {
			t.Fatal("cross-account association")
		}
	}
	b := linkBook{}
	one := localBinding{Project: "p", Directory: "digest"}
	b.bind("a", one)
	b.bind("b", one)
	b.attach("a", "tree", "first", "task", "d")
	b.attach("b", "b", "second", "task", "d")
	raw, _ := json.Marshal(b)
	var restored linkBook
	if json.Unmarshal(raw, &restored) != nil || restored.Chats["first"].Workspace != "tree" || restored.Chats["second"].Task != "task" {
		t.Fatal("restart lost worktree or second chat")
	}
	restored.attach("a", "tree", "first", "other", "d")
	if restored.Chats["second"].Task != "task" {
		t.Fatal("retarget touched another chat")
	}
	restored.bind("a", localBinding{Project: "q"})
	if len(restored.Chats) != 1 || restored.Roots["b"].Project != "p" {
		t.Fatal("rebind leaked chat edges")
	}
	restored.bind("b", localBinding{})
	if len(restored.Chats) != 0 || len(restored.Roots) != 1 {
		t.Fatal("unlink affected other roots")
	}
}

func TestCollabTree(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "root")
	tree := filepath.Join(dir, "child")
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = dir
		if err := c.Run(); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", repo)
	git("-C", repo, "-c", "user.name=Test", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "base", "--allow-empty")
	git("-C", repo, "worktree", "add", "-q", "-b", "child", tree)
	git("-C", repo, "remote", "add", "origin", "https://git.test:3443/base/team/repo.git")
	git("-C", repo, "remote", "add", "fork", "https://token@git.test/team/repo.git")
	root := "r"
	ws := []api.Workspace{{ID: root, Path: repo}, {ID: "w", Path: tree, IsWorktree: true, ParentWorkspaceID: &root}}
	got, err := inspectLinkTree(t.Context(), ws, "w")
	if err != nil || got.Root != "r" || got.Path != tree || got.Branch != "child" || len(got.Remotes) != 2 {
		t.Fatalf("tree %+v %v", got, err)
	}
	if got.Remotes["origin"] != "https://git.test:3443/base/team/repo/" || got.Remotes["fork"] != "" {
		t.Fatal("unsafe or ambiguous remote")
	}
	raw, _ := json.Marshal(got.binding(linkIdentity{Project: "p"}, ""))
	if strings.Contains(string(raw), "child") || strings.Contains(string(raw), "token") {
		t.Fatal("persisted sensitive metadata")
	}
	ws[1].RemoteHostID = &root
	if _, err := inspectLinkTree(t.Context(), ws, "w"); err == nil {
		t.Fatal("remote path used as local")
	}
	ws[1].RemoteHostID = nil
	ws[0].Path = dir
	if _, err := inspectLinkTree(t.Context(), ws, "w"); err == nil {
		t.Fatal("unrelated tree accepted")
	}
	if _, err := os.Stat(filepath.Join(tree, ".git")); err != nil {
		t.Fatal(err)
	}
}

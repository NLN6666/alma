package app

import (
	"encoding/json"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabLinkFirstBinding(t *testing.T) {
	const base = "https://git.test:3443/"
	i := linkIdentity{User: qwPaUUID(), Project: qwPaUUID(), Task: qwPaUUID(), Version: "2", Repository: "1", Binding: qwPaUUID(), URL: base + "team/repo/"}
	dir := t.TempDir()
	ws := []api.Workspace{{ID: "root", Path: dir}}
	a, _ := liveApp()
	a.client = api.NewClient("http://127.0.0.1:23001")
	a.collab.shown, a.collab.native.connected = true, true
	a.collab.panel, a.collab.gitea = "https://panel.test/", base
	a.collab.native.session = &collab.SessionState{Session: collab.SessionView{UserID: i.User}}
	f := &linkFlow{key: a.linkKey(), current: a.current, workspace: "root", target: i, action: "inspect", chats: []api.Thread{{ID: "chat", Title: "已有对话", WorkspaceID: &ws[0].ID}}}
	a.collab.links.flow = f
	tt := ui.NewTester(func(c *ui.Context) { a.linkView(c, theme.Light(), f) }, 1050, 780)
	check := func(hint string, ready bool) {
		t.Helper()
		tree, err := inspectLinkTree(t.Context(), ws, "root")
		if err != nil {
			t.Fatal(err)
		}
		f.tree = tree
		a.applyLinkResolved(f, i, true)
		tt.Frame()
		tt.Frame()
		text := strings.Join(tt.Texts(), "\n")
		_, bind := tt.Find("关联此工作区")
		if !strings.Contains(text, hint) || bind != ready || strings.Contains(text, "新建并关联对话") || strings.Contains(text, "关联此对话") {
			t.Fatalf("expected %s, ready=%v: %s", hint, ready, text)
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
	}
	check("此目录没有 .git", false)
	if out := os.Getenv("ALMA_BOT_SHOTS"); out != "" {
		file, err := os.Create(filepath.Join(out, "link-check.png"))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err := png.Encode(file, tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	check("没有远端", false)
	git("remote", "add", "origin", base+"team/other.git")
	check("没有与项目仓库匹配", false)
	git("remote", "set-url", "origin", base+"team/repo.git")
	a.collab.gitea = ""
	check("填写 Gitea", false)
	a.collab.gitea = "https://other.test/"
	check("实例与项目仓库不一致", false)
	a.collab.gitea = base
	check("确认保存", true)
	git("remote", "add", "backup", base+"team/repo.git")
	check("请选择与项目仓库匹配", false)
	if err := tt.Click("选择远端 · backup"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	tt.Frame()
	if f.remote != "backup" || f.confirm != "" {
		t.Fatal("selecting a remote must not commit the binding")
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := inspectLinkTree(t.Context(), ws, "root"); err != errLinkGit {
		t.Fatal("missing Git not distinguished", err)
	}
}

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

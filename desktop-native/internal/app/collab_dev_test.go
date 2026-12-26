package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabDevSaveConflict(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const name = "existing.c"
	write := func(s string) {
		t.Helper()
		if err := root.WriteFile(name, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const initial = "// 用户\r\nint n=1;\r\n"
	write(initial)
	file := newDevFile(name, initial)
	file.state.Buffer.Set("// 用户\nint n=2;\n")
	const draft = "// 用户\r\nint n=2;\r\n"
	if !file.dirty() || file.contents() != draft {
		t.Fatal("lost edit or line endings")
	}
	const external = "// 用户\r\nint n=3;\r\n"
	write(external)
	disk, err := devSave(t.Context(), root, name, file.base, file.contents())
	if err != errDevConflict || disk != external {
		t.Fatal(disk, err)
	}
	file.compare(disk)
	if a, b := file.diff.Stats(); a != 1 || b != 1 {
		t.Fatalf("diff +%d -%d", a, b)
	}
	file.keepDraft()
	if got, _ := devRead(root, name); got != external || file.contents() != draft || !file.dirty() {
		t.Fatal("comparison destroyed a version")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = devSave(ctx, root, name, file.base, draft); err != context.Canceled {
		t.Fatal(err)
	}
	if _, err = devSave(t.Context(), root, name, file.base, draft); err != nil {
		t.Fatal(err)
	}
	if got, _ := devRead(root, name); got != draft {
		t.Fatal(got)
	}
	if files, err := devList(root, "."); err != nil || len(files) != 1 || files[0].Name() != name {
		t.Fatal(files, err)
	}
	if _, err = devSave(t.Context(), root, name, external, "stale"); err != errDevConflict {
		t.Fatal("stale confirmation", err)
	}
}

func TestCollabDevBoundaries(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err = root.Mkdir(".git", 0700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{".git/config": "secret", "image": "a\x00b", "mixed": "a\r\nb\n", "big": strings.Repeat("x", devLimit+1), "nonutf8": "\xff"} {
		if err = root.WriteFile(filepath.FromSlash(name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = devRead(root, filepath.FromSlash(name)); err == nil {
			t.Fatal(name)
		}
	}
	if _, err = devRead(root, filepath.Join("..", "other")); err != errDevPath {
		t.Fatal(err)
	}
	if err = os.Symlink(filepath.Join(dir, ".git"), filepath.Join(dir, "link")); err == nil {
		if _, err = devRead(root, filepath.Join("link", "config")); err != errDevPath {
			t.Fatal(err)
		}
	}
}

func TestCollabDevDraftScope(t *testing.T) {
	file := newDevFile("main.c", "old")
	file.state.Buffer.Set("draft")
	f := &linkFlow{key: "account", target: linkIdentity{Task: "t1", Project: "p1"}, tree: linkTree{Workspace: "child", Path: "feature"}, dev: &devDesk{files: map[string]*devFile{"main.c": file, "clean": newDevFile("clean", "ok")}}}
	var s collabState
	s.links.flow = f
	s.dropFlow()
	k := f.devKey()
	if saved := s.devDrafts[k]; len(saved) != 1 || saved["main.c"].contents() != "draft" {
		t.Fatal(saved)
	}
	for _, change := range []func(*devScope){func(k *devScope) { k.task = "t2" }, func(k *devScope) { k.path = "other" }, func(k *devScope) { k.account = "other" }, func(k *devScope) { k.branch = "other" }} {
		other := k
		change(&other)
		if s.devDrafts[other] != nil {
			t.Fatal("draft crossed scopes")
		}
	}
}

func TestCollabDevConflictView(t *testing.T) {
	a, _ := liveApp()
	file := newDevFile("demo.c", "int value = 1;\n")
	file.state.Buffer.Set("int value = 2;\n")
	file.compare("int value = 3;\n")
	f := &linkFlow{tree: linkTree{Path: "fixture", Branch: "feature"}, target: linkIdentity{Task: "task-1"}, dev: &devDesk{active: "demo.c", dir: ".", files: map[string]*devFile{"demo.c": file}}}
	tt := ui.NewTester(func(c *ui.Context) { a.devView(c, theme.Light(), f) }, 960, 560)
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("保存"); ok {
		t.Fatal("conflict must block save")
	}
	if err := tt.Click("保留草稿，按新版本继续编辑"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	tt.Frame()
	if _, ok := tt.Find("保存"); !ok || file.contents() != "int value = 2;\n" || file.base != "int value = 3;\n" {
		t.Fatal(tt.Texts())
	}
	if err := tt.Click("关闭文件"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("取消"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if f.dev.files["demo.c"] != file || !file.dirty() {
		t.Fatal("close cancellation lost edit")
	}
}

func TestCollabDevClangd(t *testing.T) {
	if os.Getenv("ALMA_TEST_CLANGD") != "1" {
		t.Skip("set ALMA_TEST_CLANGD=1 to run local clangd")
	}
	if _, err := exec.LookPath("clangd"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"sample file.c", "示例.cpp"} {
		for _, bad := range []bool{true, false} {
			text := "/* 中文 */ int f(){return 0;}\n"
			if bad {
				text = strings.Replace(text, "0", "missing", 1)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			ds, err := devDiagnostics(ctx, dir, name, editor.NewBuffer(text).Snapshot())
			cancel()
			if err != nil {
				t.Fatal(name, err)
			}
			if bad && (len(ds) == 0 || ds[0].Start != strings.Index(text, "missing") || ds[0].Severity != editor.SeverityError) || !bad && len(ds) != 0 {
				t.Fatalf("%s %v: %+v", name, bad, ds)
			}
		}
	}
}

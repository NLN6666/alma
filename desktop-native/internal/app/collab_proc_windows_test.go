//go:build windows

package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/api"
)

const collabConsoleFixture = "ALMA_TEST_COLLAB_CONSOLE_DIR"

func init() {
	if os.Getenv(collabConsoleFixture) == "" {
		return
	}
	exe, err := os.Executable()
	if err != nil || !strings.EqualFold(filepath.Base(exe), "git.exe") {
		return
	}
	// This copy of the test executable plays Git and observes the console
	// assigned to it, even if the launcher hid the window after allocation.
	if h, _, _ := edGetConsoleWindow.Call(); h != 0 {
		os.Exit(1)
	}
	args := os.Args[1:]
	if len(args) > 3 && args[0] == "--no-optional-locks" && args[1] == "-C" {
		switch args[3] {
		case "rev-parse":
			fmt.Printf("%s\n%s\n", args[2], filepath.Join(args[2], ".git"))
		case "symbolic-ref":
			fmt.Println("fixture-branch")
		case "remote":
		default:
			os.Exit(2)
		}
		os.Exit(0)
	}
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println("git version console-probe")
		os.Exit(0)
	}
	os.Exit(2)
}

func TestCollabBackgroundCommandsNoConsole(t *testing.T) {
	if root := os.Getenv(collabConsoleFixture); root != "" {
		// Reproduce the desktop GUI parent rather than borrowing the test
		// runner's console. This detached process runs only this test.
		edFreeConsole.Call()
		if h, _, _ := edGetConsoleWindow.Call(); h != 0 {
			t.Fatalf("fixture parent still has a console window %#x", h)
		}
		t.Run("manage-worktrees", func(t *testing.T) {
			tree, err := inspectLinkTree(t.Context(), []api.Workspace{{ID: "root", Path: root}}, "root")
			if err != nil || !tree.HasGit || tree.Branch != "fixture-branch" {
				t.Fatalf("background Git worktree inspection: tree=%+v, err=%v", tree, err)
			}
		})
		t.Run("handoff", func(t *testing.T) {
			got, err := workRun(t.Context(), root, nil, "git", "--version")
			if err != nil || got != "git version console-probe" {
				t.Fatalf("background Git command: output=%q, err=%v", got, err)
			}
		})
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "worktree")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	edCopyFile(t, exe, filepath.Join(dir, "git.exe"))
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestCollabBackgroundCommandsNoConsole$")
	cmd.Env = append(os.Environ(), collabConsoleFixture+"="+root, "PATH="+dir+";"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

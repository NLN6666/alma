package app

import (
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func cmpCollabFixture(t *testing.T) (*App, linkBook) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ALMA_DATA_DIR", dir)
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(dir, "prefs.json"))
	t.Setenv("ALMA_MCP_SEARCH", "local")
	t.Setenv("ALMA_MCP_POLICY", "on")
	for _, key := range []string{"ALMA_COLLAB_NATIVE", "ALMA_G3_ROOT", "ALMA_G1_GATE_EVIDENCE"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	oldLanguage := i18n.Language()
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(oldLanguage) })
	oldPath := cvLocalPath
	cvLocalPath = func() string { return filepath.Join(dir, "local.json") }
	t.Cleanup(func() { cvLocalPath = oldPath })
	a, ts := liveApp()
	a.client = api.NewClient("http://127.0.0.1:1")
	a.cmp.listsLoading = true // don't fetch MCP/skills in this local UI test
	a.cmp.capsTab = "tools"
	a.draftModel = "test:model"
	a.settingsTree = map[string]any{"collabAgent": map[string]any{"nativeEnabled": true}}
	workspace, root := "worktree", "root"
	a.sb.workspaces = []api.Workspace{{ID: root}, {ID: workspace, ParentWorkspaceID: &root}}
	a.threads[0].WorkspaceID = &workspace
	ts.data.Thread = a.threads[0]
	a.collab.panel = "https://panel.invalid/"
	backend, err := collab.NewClient(a.collab.panel, collab.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	a.collab.native.session = &collab.SessionState{Client: backend, Session: collab.SessionView{UserID: "picker-test-user"}}
	a.collab.native.connected = true
	book := linkBook{}
	book.bind(root, localBinding{Project: "example-project"})
	book.attach(root, workspace, a.current, "example-task", "directory")
	if !book.save(a.linkKey()) {
		t.Fatal("save fixture link")
	}
	return a, book
}

func TestCmpCollabPickerStatus(t *testing.T) {
	a, book := cmpCollabFixture(t)
	key := a.current
	auto := cmpSel{auto: true}
	all := cmpSel{ids: append([]string{"example__read"}, cmpAllToolKeys...)}
	check := func(sel cmpSel, scope cmpCollabScope, hint string) {
		t.Helper()
		a.cmpRefreshCapsLinks(key)
		status := a.cmpCollabPickerStatus(key, sel)
		if status.scope != scope || status.hint != hint {
			t.Fatalf("scope %v, hint %q; want %v, %q", status.scope, status.hint, scope, hint)
		}
		if status.sentKnown || len(status.catalog) != 0 || a.collab.grant != nil {
			t.Fatal("reading picker status created a grant or claimed a provider catalog")
		}
	}
	const automatic = "Alma checks access and chooses tools when you send."
	check(auto, cmpCollabTask, automatic)
	check(all, cmpCollabTask, automatic)
	check(cmpSel{ids: []string{"Bash"}}, cmpCollabTask, "Use Auto or Select all to include collaboration on your next send.")

	book.setPanelRead(key, false)
	if !book.save(a.linkKey()) {
		t.Fatal("disable task access")
	}
	a.cmp.capsLinks = cmpCapsLinkCache{}
	check(auto, cmpCollabTask, "This chat is linked without agent access.")
	if !a.cmpCollabPickerStatus(key, auto).taskAccess {
		t.Fatal("disabled task cannot be re-enabled from its picker")
	}
	book.setPanelRead(key, true)
	if !book.save(a.linkKey()) {
		t.Fatal("restore task access")
	}
	a.cmp.capsLinks = cmpCapsLinkCache{}
	check(auto, cmpCollabTask, automatic)
	delete(book.Chats, key)
	if !book.save(a.linkKey()) {
		t.Fatal("detach fixture task")
	}
	check(auto, cmpCollabTask, automatic) // one snapshot for the open picker
	a.cmp.capsLinks = cmpCapsLinkCache{}
	check(auto, cmpCollabWorkspace, automatic)
	book.setPanelRead(key, false)
	if !book.save(a.linkKey()) {
		t.Fatal("block fixture access")
	}
	a.cmp.capsLinks = cmpCapsLinkCache{}
	check(auto, cmpCollabWorkspace, "This chat is linked without agent access.")
	a.collab.native.session.Session.UserID = "other-user"
	check(auto, cmpCollabUnlinked, "Link this chat to a task or its workspace to a project.")
	a.collab.native.connected = false
	check(auto, cmpCollabUnlinked, "Sign in to the collaboration panel to use these tools.")
	a.settingsTree["collabAgent"].(map[string]any)["nativeEnabled"] = false
	check(auto, cmpCollabUnlinked, "Native collaboration is off. Turn it on in Settings → General → Models.")
}

func TestCmpCollabPickerRendered(t *testing.T) {
	theme.RegisterFonts()
	for _, dark := range []bool{false, true} {
		name, p := "light", theme.Light()
		if dark {
			name, p = "dark", theme.Dark()
		}
		t.Run(name, func(t *testing.T) {
			a, book := cmpCollabFixture(t)
			key := a.current
			a.cmp.capsP.open, a.cmp.capsP.owner, a.cmp.capsPinned = true, key, true
			a.cmp.compactView = map[string]*bool{key: &dark}
			if !book.setPanelTaskAccess(key, panelAccess{comment: true}) || !book.save(a.linkKey()) {
				t.Fatal("save task permissions")
			}
			a.cmpRefreshCapsLinks(key)
			g := a.panelGrantFor(key)
			if g == nil || !g.comment {
				t.Fatal("saved comment permission missing")
			}
			g.startBoundTurn(t.Context(), nil, "CollabRead")
			t.Cleanup(g.clearTurn)

			tt := ui.NewTester(func(c *ui.Context) {
				c.DisableAnimations()
				ui.Column(c).Fill().Padding(20).Background(p.Background).TextColor(p.Foreground).Children(func() {
					anchor := ui.ButtonBase(c.Key("anchor")).AlignSelf(ui.Start).Height(26).Width(32).Label("More")
					a.cmpCaps(c, p, key, false, anchor)
				})
			}, 360, 660)
			tt.SetDark(dark)
			tt.SetScale(2)
			draw := func() {
				tt.Frame()
				tt.Advance(32 * time.Millisecond)
				tt.Frame()
			}
			click := func(label string) {
				t.Helper()
				if err := tt.Click(label); err != nil {
					t.Fatal(err)
				}
				draw()
			}
			wantText := func(text string, want bool) {
				t.Helper()
				if got := tt.HasText(text); got != want {
					t.Fatalf("%q present=%v, want %v, visible texts: %q", text, got, want, tt.Texts())
				}
			}
			draw()
			wantText("Native collaboration", true)
			wantText("Turn catalog, not confirmed sent:", true)
			wantText("CollabRead", true)
			wantText("CollabSearch", true)
			wantText("CollabReadWorkspace", true)
			wantText("CollabComment", true)
			wantText("CollabSubmit", false)
			wantText("Tool status in the latest Codex request:", false)
			group, ok := tt.Find("Native collaboration")
			workspace, below := tt.Find("Project & files")
			if !ok || !below || group.Y >= workspace.Y {
				t.Fatalf("native group is not above built-ins: %v, %v", group, workspace)
			}

			g.turn.Load().wire.Store(&[]string{"CollabRead"})
			draw()
			wantText("Tool status in the latest Codex request:", true)
			wantText("Turn catalog, not confirmed sent:", false)
			comment, _ := tt.Find("CollabComment")
			notSentBelow := slices.ContainsFunc(tt.FindAll("Not sent"), func(r ui.Rect) bool { return r.Y == comment.Y && r.X > comment.X })
			if len(tt.FindAll("Sent")) != 1 || !notSentBelow {
				t.Fatalf("latest request painted the wrong rows: %q", tt.Texts())
			}
			shot := func(state string) {
				t.Helper()
				dir := os.Getenv("ALMA_SHOT_DIR")
				if dir == "" {
					return
				}
				f, err := os.Create(filepath.Join(dir, "composer-collab-"+name+state+".png"))
				if err != nil {
					t.Fatal(err)
				}
				err = png.Encode(f, tt.Image())
				if closeErr := f.Close(); closeErr != nil {
					t.Fatal(closeErr)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			shot("")

			a.cmp.capsQ = "collabcomment"
			draw()
			wantText("CollabComment", true)
			wantText("CollabRead", false)
			wantText("Project & files", false)
			comment, _ = tt.Find("CollabComment")
			tt.ClickAt(comment.X+2, comment.Y+2)
			if !a.cmpTools(key).auto {
				t.Fatal("clicking an informational native row changed the tool selection")
			}
			a.cmp.capsQ = "bash"
			draw()
			wantText("Native collaboration", false)
			a.cmp.capsQ = ""
			g.startBoundTurn(t.Context(), nil, "CollabReview")
			draw()
			wantText("CollabReview", true)
			wantText("CollabComment", false)
			wantText("CollabSearch", false)
			wantText("CollabReadWorkspace", false)
			click("Task permissions")
			for _, label := range []string{"Start task", "Post comment", "Update checklist", "Submit work", "Confirm permissions", "Read only"} {
				wantText(label, true)
			}
			wantText("token", false)
			click("Start task")
			shot("-permissions")
			click("Confirm permissions")
			wantText("CollabStartTask", true)
			wantText("CollabComment", true)
			writable := a.panelGrantFor(key)
			if writable == nil || writable == g || g.turn.Load() != nil ||
				!writable.start || !writable.comment || writable.check || writable.submit {
				t.Fatal("confirm did not replace the read grant and clear its turn with only the selected write permissions")
			}
			wantText("Tool status in the latest Codex request:", false)
			click("Task permissions")
			click("Read only")
			if readOnly := a.panelGrantFor(key); readOnly == nil || readOnly == writable || readOnly.writes() {
				t.Fatal("Read only did not replace the grant and remove write permissions")
			}
			wantText("CollabStartTask", false)
			wantText("CollabComment", false)
			a.collab.native.connected = false
			draw()
			wantText("Sign in to the collaboration panel", true)
			wantText("Tool status in the latest Codex request:", false)
			if runtime.GOOS == "windows" {
				click("Open collaboration panel")
				if !a.collab.shown || a.cmp.capsP.open {
					t.Fatal("sign-in action did not open the collaboration panel and close the tool picker")
				}
			}
		})
	}
}

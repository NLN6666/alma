package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/yetone/alma/desktop-native/internal/api"
)

// The file belongs to the local Alma data directory, not synced settings.
// Only link identifiers, change detectors and explicit local choices survive.
// Never store sessions, task content or live grants here.
type linkBook struct {
	Revision   uint64
	Roots      map[string]localBinding
	Chats      map[string]localChat
	NoAgent    map[string]bool              `json:",omitempty"` // workspace and legacy chat opt-outs
	TaskAccess map[string]storedPanelAccess `json:",omitempty"`
}
type localBinding struct{ Project, Directory, Remote, Repository, Binding, Origin string }
type localChat struct{ Root, Workspace, Task, Directory string }

func linkDigest(parts ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}
func linkStoreKey(server, panel, user string) string {
	return "alma.collab.v1." + linkDigest(server, panel, user)
}
func readLinks(key string) (linkBook, error) {
	var b linkBook
	if raw, ok := cvLocalGet(key); ok {
		if err := json.Unmarshal([]byte(raw), &b); err != nil {
			return linkBook{}, err
		}
	}
	return b, nil
}
func (b *linkBook) bind(root string, next localBinding) {
	if b.Roots == nil {
		b.Roots = map[string]localBinding{}
	}
	if prev := b.Roots[root]; prev != next {
		for id, edge := range b.Chats {
			if edge.Root == root {
				delete(b.TaskAccess, id)
				if prev.Project != next.Project {
					delete(b.Chats, id)
				}
			}
		}
	}
	if next.Project == "" {
		delete(b.Roots, root)
	} else {
		b.Roots[root] = next
	}
}
func (b *linkBook) attach(root, workspace, id, task, digest string) {
	if b.Chats == nil {
		b.Chats = map[string]localChat{}
	}
	next := localChat{root, workspace, task, digest}
	if b.Chats[id] != next {
		delete(b.TaskAccess, id)
	}
	b.Chats[id] = next
}
func (b *linkBook) detach(id string) {
	delete(b.Chats, id)
	delete(b.TaskAccess, id)
}

var linkSaveMu sync.Mutex

func (b *linkBook) save(key string) bool {
	linkSaveMu.Lock()
	defer linkSaveMu.Unlock()
	current, err := readLinks(key)
	if err != nil || current.Revision != b.Revision {
		return false
	}
	b.Revision++
	data, err := json.Marshal(b)
	if err != nil {
		return false
	}
	cvLocalSet(key, string(data))
	return true
}

type linkTree struct {
	Root, Workspace, RootPath, Path, Branch string
	Remotes                                 map[string]string
	HasGit                                  bool
}

func (t linkTree) binding(i linkIdentity, remote string) localBinding {
	return localBinding{i.Project, linkDigest(t.RootPath), remote, i.Repository, i.Binding, linkDigest(i.URL)}
}
func (t linkTree) matches(b localBinding, i linkIdentity, gitea string) bool {
	if t.binding(i, b.Remote) != b {
		return false
	}
	if i.URL == "" {
		return b.Remote == ""
	}
	return b.Remote != "" && i.onGitea(gitea) && t.Remotes[b.Remote] == i.URL
}

func (i linkIdentity) onGitea(base string) bool {
	return base != "" && strings.HasPrefix(i.URL, base) && strings.Count(strings.TrimSuffix(strings.TrimPrefix(i.URL, base), "/"), "/") == 1
}

// Preselect only an unambiguous match. Saving still requires confirmation.
func (t linkTree) candidate(b localBinding, i linkIdentity, gitea string) string {
	if t.matches(b, i, gitea) {
		return b.Remote
	}
	if i.URL == "" || !i.onGitea(gitea) {
		return ""
	}
	match := ""
	for name, url := range t.Remotes {
		if url == i.URL {
			if match != "" {
				return ""
			}
			match = name
		}
	}
	return match
}

func (t linkTree) bindingHint(b localBinding, i linkIdentity, gitea, remote string) string {
	if i.URL != "" {
		switch {
		case !t.HasGit:
			return "此目录没有 .git。请更换工作区，选择已克隆仓库的根目录，而不是源码副本或上级文件夹。"
		case len(t.Remotes) == 0:
			return "此 Git 仓库没有远端。请在本机配置指向项目仓库的 HTTPS 远端，再重新核验。"
		case gitea == "":
			return "请在协作连接中填写 Gitea 实例的 HTTPS 地址。"
		case !i.onGitea(gitea):
			return "协作连接中的 Gitea 实例与项目仓库不一致，请核对主机、端口和路径。"
		case remote == "" || t.Remotes[remote] != i.URL:
			for _, url := range t.Remotes {
				if url == i.URL {
					return "请选择与项目仓库匹配的 Git 远端，再关联此工作区。"
				}
			}
			return "没有与项目仓库匹配的远端。请核对仓库路径，并使用不含凭据的单一 HTTPS 地址。"
		}
	}
	switch {
	case b.Project == "":
		return "请点击「关联此工作区」并确认保存，再关联任务对话。"
	case b.Project != i.Project:
		return "此工作区已关联其他项目：" + cpShortID(b.Project) + "。改绑将移除原任务关联，保留对话。"
	case b.Directory != linkDigest(t.RootPath):
		return "根工作区路径已变化，请核对目录后重新关联此工作区。"
	default:
		return "仓库绑定或所选远端已变化，请核对后重新关联此工作区。"
	}
}

var errLinkTree = errors.New("目录不可用或工作树与根项目不匹配，请重新选择本机工作区。")
var errLinkGit = errors.New("本机 Alma 找不到 Git。请确认桌面系统能运行 git，安装或更新 PATH 后重启 Alma。")

func inspectLinkTree(ctx context.Context, rows []api.Workspace, id string) (linkTree, error) {
	var t linkTree
	find := func(id string) *api.Workspace {
		for j := range rows {
			w := &rows[j]
			if w.ID == id && w.RemoteHostID == nil && !w.IsTemporary && !sbWsArchived(w) && filepath.IsAbs(w.Path) && !strings.HasPrefix(filepath.ToSlash(w.Path), "//") {
				return w
			}
		}
		return nil
	}
	w := find(id)
	if w == nil {
		return t, errLinkTree
	}
	root := w
	for n := 0; root.ParentWorkspaceID != nil; n++ {
		if n >= 16 {
			return t, errLinkTree
		}
		root = find(*root.ParentWorkspaceID)
		if root == nil {
			return t, errLinkTree
		}
	}
	if root.IsWorktree {
		return t, errLinkTree
	}
	path, err := filepath.EvalSymlinks(w.Path)
	if err != nil {
		return t, errLinkTree
	}
	base, err := filepath.EvalSymlinks(root.Path)
	if err != nil || strings.HasPrefix(filepath.ToSlash(base), "//") || strings.HasPrefix(filepath.ToSlash(path), "//") {
		return t, errLinkTree
	}
	t = linkTree{Root: root.ID, Workspace: w.ID, RootPath: base, Path: path, Remotes: map[string]string{}}
	git := func(dir string, args ...string) (string, error) {
		c := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "-C", dir}, args...)...)
		gd1HideConsole(c)
		data, err := c.Output()
		return strings.TrimSuffix(string(data), "\n"), err
	}
	common := func(dir string) string {
		out, err := git(dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir")
		if err != nil {
			return ""
		}
		top, db, ok := strings.Cut(out, "\n")
		if !ok || !strings.EqualFold(filepath.Clean(top), dir) {
			return ""
		}
		real, _ := filepath.EvalSymlinks(db)
		return real
	}
	if _, err = os.Stat(filepath.Join(path, ".git")); os.IsNotExist(err) && w == root {
		if st, e := os.Stat(path); e == nil && st.IsDir() {
			return t, nil
		}
	}
	if _, err := exec.LookPath("git"); err != nil {
		return t, errLinkGit
	}
	db := common(path)
	if db == "" || w != root && !strings.EqualFold(common(base), db) {
		return t, errLinkTree
	}
	t.HasGit = true
	t.Branch, _ = git(path, "symbolic-ref", "--short", "-q", "HEAD")
	if t.Branch == "" {
		t.Branch, _ = git(path, "rev-parse", "--short", "HEAD")
	}
	names, err := git(path, "remote")
	if err != nil {
		return t, errLinkTree
	}
	for _, name := range strings.Split(names, "\n") {
		if name == "" || strings.HasPrefix(name, "-") {
			continue
		}
		t.Remotes[name] = ""
		raw, err := git(path, "remote", "get-url", "--all", name)
		if err == nil {
			t.Remotes[name] = collabBase(strings.TrimSuffix(strings.TrimSuffix(raw, "/"), ".git"))
		}
	}
	return t, ctx.Err()
}

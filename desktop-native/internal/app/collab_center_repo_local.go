//go:build !js

package app

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// A checked-out match is a local navigation target only, not a content
// source. Authorization, version and path identity are proved by the forge.
func (r centerReader) repoLocalPath(ctx context.Context, ref centerRef, workspaceID string) (string, error) {
	if ref.Anchor == "" || ref.Version == "" || ref.Kind != "code" && ref.Kind != "lines" && ref.Kind != "folder" {
		return "", errCenterResource
	}
	s, err := r.repoAuthority(ctx, ref.Project, ref.Provider)
	if err != nil {
		return "", err
	}
	ref, ok := s.pin(ref)
	if !ok {
		return "", errCenterResource
	}
	s, err = s.withAccount(ctx)
	if err != nil {
		return "", err
	}
	ref, blob, err := s.locate(ctx, ref, "")
	if err != nil {
		return "", err
	}
	rows, err := r.local.Workspaces(ctx, true, false)
	if err != nil {
		return "", errCenterResource
	}
	match := func(id string) string {
		tree, err := inspectLinkTree(ctx, rows, id)
		if err != nil || !tree.HasGit || !s.localRemote(ctx, tree) {
			return ""
		}
		head, err := runWorktreeGit(ctx, tree.Path, "rev-parse", "--verify", "HEAD")
		if err != nil || strings.TrimSpace(head) != ref.Version {
			return ""
		}
		target, ok := centerRepoLocalTarget(tree.Path, ref.Path, ref.Kind == "folder")
		if !ok {
			return ""
		}
		if ref.Kind != "folder" {
			hash, err := runWorktreeGit(ctx, tree.Path, "hash-object", "--no-filters", "--", ref.Path)
			if err != nil || strings.TrimSpace(hash) != blob {
				return ""
			}
		}
		return target
	}
	if workspaceID != "" {
		if target := match(workspaceID); target != "" && r.repoScopeCurrent(ctx, ref.Project, s) {
			return target, nil
		}
		return "", errCenterResource
	}
	var target string
	for _, w := range rows {
		if w.RemoteHostID != nil || w.IsTemporary || sbWsArchived(&w) || ctx.Err() != nil {
			continue
		}
		if path := match(w.ID); path != "" && path != target {
			if target != "" {
				return "", errCenterResource
			}
			target = path
		}
	}
	if target == "" || !r.repoScopeCurrent(ctx, ref.Project, s) {
		return "", errCenterResource
	}
	return target, nil
}

func (s centerRepo) localRemote(ctx context.Context, tree linkTree) bool {
	for name, remote := range tree.Remotes {
		if remote == s.url()+"/" {
			return true
		}
		if s.provider == "github" && remote == "" {
			value, err := runWorktreeGit(ctx, tree.Path, "remote", "get-url", "--all", name)
			if err != nil {
				continue
			}
			host := strings.TrimPrefix(s.host, "https://")
			value = strings.TrimSuffix(strings.TrimSpace(value), ".git")
			if value == "git@"+host+":"+s.name || value == "ssh://git@"+host+"/"+s.name {
				return true
			}
		}
	}
	return false
}

func centerRepoLocalTarget(root, rel string, folder bool) (string, bool) {
	if !centerRepoPath(rel, folder) {
		return "", false
	}
	if rel == "" {
		return root, true
	}
	target := root
	for part := range strings.SplitSeq(rel, "/") {
		if runtime.GOOS == "windows" && strings.TrimRight(part, " .") != part {
			return "", false
		}
		if !filepath.IsLocal(part) {
			return "", false
		}
		target = filepath.Join(target, part)
		info, err := os.Lstat(target)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return "", false
		}
	}
	real, err := filepath.EvalSymlinks(target)
	if err != nil || real != target && (runtime.GOOS != "windows" || !strings.EqualFold(real, target)) {
		return "", false
	}
	info, err := os.Stat(real)
	if err != nil || folder && !info.IsDir() || !folder && !info.Mode().IsRegular() {
		return "", false
	}
	return real, true
}

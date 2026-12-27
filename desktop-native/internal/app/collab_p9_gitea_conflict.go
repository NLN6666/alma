//go:build !js

package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func safeWorktreeFilePath(root, rel string) (string, error) {
	if root == "" || rel == "" || filepath.IsAbs(rel) || strings.Contains(rel, "..") || strings.ContainsRune(rel, 0) {
		return "", errors.New("非法文件路径")
	}
	cleanRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	target := filepath.Join(cleanRoot, filepath.FromSlash(rel))
	if dir := filepath.Dir(target); dir != cleanRoot {
		if realDir, derr := filepath.EvalSymlinks(dir); derr == nil {
			relCheck, rerr := filepath.Rel(cleanRoot, realDir)
			if rerr != nil || strings.HasPrefix(relCheck, "..") {
				return "", errors.New("文件路径越界")
			}
		}
	}
	relTarget, err := filepath.Rel(cleanRoot, target)
	if err != nil || strings.HasPrefix(relTarget, "..") {
		return "", errors.New("文件路径越界")
	}
	return target, nil
}

func runWorktreeGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return stdout.String(), nil
}

func listWorktreeConflictFiles(ctx context.Context, dir string) ([]string, error) {
	out, err := runWorktreeGit(ctx, dir, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			files = append(files, line)
		}
	}
	return files, nil
}

func readWorktreeConflictFile(dir, rel string) (string, error) {
	p, err := safeWorktreeFilePath(dir, rel)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	if len(b) > 512*1024 {
		return "", errors.New("冲突文件超过 512 KiB，请在编辑器处理")
	}
	return string(b), nil
}

func hasConflictMarkers(content string) bool {
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "<<<<<<<") || strings.HasPrefix(line, ">>>>>>>") || line == "=======" {
			return true
		}
	}
	return false
}

func saveAndStageWorktreeConflictFile(ctx context.Context, dir, rel, content string) error {
	if hasConflictMarkers(content) {
		return errors.New("仍存在未清理的冲突标记（<<<<<<< / ======= / >>>>>>>）")
	}
	p, err := safeWorktreeFilePath(dir, rel)
	if err != nil {
		return err
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		return err
	}
	_, err = runWorktreeGit(ctx, dir, "add", "--", rel)
	return err
}

func applyWorktreeConflictSide(ctx context.Context, dir, rel, side string) (string, error) {
	if side != "ours" && side != "theirs" {
		return "", errors.New("无效的冲突版本选择")
	}
	if _, err := runWorktreeGit(ctx, dir, "checkout", "--"+side, "--", rel); err != nil {
		return "", err
	}
	return readWorktreeConflictFile(dir, rel)
}

func commitWorktreeConflictResolution(ctx context.Context, dir, message string) (string, error) {
	msg := strings.TrimSpace(message)
	if msg == "" {
		msg = "Resolve merge conflicts"
	}
	if _, err := runWorktreeGit(ctx, dir, "commit", "--no-edit", "-m", msg); err != nil {
		return "", err
	}
	sha, err := runWorktreeGit(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(sha), nil
}

func pushWorktreeConflictResolution(ctx context.Context, dir, remote, branch string) error {
	if remote == "" {
		remote = "origin"
	}
	args := []string{"push", remote}
	if branch != "" {
		args = append(args, "HEAD:"+branch)
	}
	_, err := runWorktreeGit(ctx, dir, args...)
	return err
}

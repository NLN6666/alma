package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/yetone/alma/desktop-native/internal/sidecar"
)

type workTree struct{ Head, Branch, Changes, Diff, Digest string }

var errWorkChanged = errors.New("工作树、提交或文件已变化，请重新检查。")

// Bounded output, but keep draining the child so a verbose test can finish.
type workOutput struct {
	buf      bytes.Buffer
	overflow bool
}

func (o *workOutput) Write(p []byte) (int, error) {
	n := len(p)
	left := (512 << 10) - o.buf.Len()
	if n > left {
		o.overflow = true
		p = p[:left]
	}
	_, _ = o.buf.Write(p)
	return n, nil
}

func bundledGT() string {
	if runtime.GOOS == "windows" {
		if exe, err := os.Executable(); err == nil {
			gt := filepath.Join(sidecar.BundleDir(exe), "runtime", "gt.exe")
			if info, err := os.Stat(gt); err == nil && info.Mode().IsRegular() {
				return gt
			}
		}
	}
	return ""
}

func workRun(ctx context.Context, dir string, stdin []byte, exe string, args ...string) (string, error) {
	bin := exe
	if exe == "gt" {
		if gt := bundledGT(); gt != "" {
			bin = gt
		}
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	gd1HideConsole(cmd)
	cmd.Dir = dir
	cmd.WaitDelay = time.Second
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		k = strings.ToUpper(k)
		if strings.HasPrefix(k, "GIT_") || strings.HasPrefix(k, "ALMA_COLLAB_") || strings.HasPrefix(k, "GITEA_") && k != "GITEA_CLI_CONFIG_DIR" {
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GCM_INTERACTIVE=never")
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out workOutput
	cmd.Stdout = &out
	if exe != "gt" && exe != "git" {
		cmd.Stderr = &out
	}
	err := cmd.Run()
	if out.overflow {
		return "", errors.New("输出超出 512 KiB，请在终端核对。")
	}
	return strings.TrimSuffix(strings.TrimSuffix(out.buf.String(), "\n"), "\r"), err
}
func workSnapshot(ctx context.Context, dir string) (workTree, error) {
	var w workTree
	git := func(dst *string, args ...string) bool {
		v, e := workRun(ctx, dir, nil, "git", args...)
		*dst = v
		return e == nil
	}
	if !git(&w.Head, "rev-parse", "--verify", "HEAD") || !git(&w.Branch, "symbolic-ref", "--short", "HEAD") || !git(&w.Changes, "status", "--porcelain=v1", "--untracked-files=normal") || !git(&w.Diff, "diff", "--no-ext-diff", "--no-textconv", "HEAD", "--") {
		return w, errWorkChanged
	}
	var index, files string
	if !git(&index, "diff", "--cached", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--") || !git(&files, "ls-files", "-z", "--modified", "--others", "--exclude-standard") {
		return w, errWorkChanged
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s", w.Head, w.Branch, w.Changes, w.Diff, index)
	for _, name := range strings.Split(files, "\x00") {
		if name == "" {
			continue
		}
		if ctx.Err() != nil {
			return w, ctx.Err()
		}
		path := filepath.Join(dir, name)
		fmt.Fprintf(h, "\x00%s\x00", name)
		st, e := os.Lstat(path)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil || !st.Mode().IsRegular() {
			return w, errWorkChanged
		}
		f, e := os.Open(path)
		if e != nil {
			return w, errWorkChanged
		}
		_, e = io.Copy(h, f)
		f.Close()
		if e != nil {
			return w, errWorkChanged
		}
	}
	w.Digest = fmt.Sprintf("%x", h.Sum(nil))
	return w, nil
}

// Explicit whole-file replacement of a clean tracked file only. Never stage an
// existing edit, follow a symlink, or write outside the confirmed tree.
func workFile(ctx context.Context, dir, name string) (string, error) {
	if !filepath.IsLocal(name) || strings.ContainsAny(name, "\x00\r\n:") || strings.HasPrefix(name, "-") {
		return "", errWorkChanged
	}
	path := filepath.Join(dir, name)
	actual, err := filepath.EvalSymlinks(path)
	if err != nil || actual != path {
		return "", errWorkChanged
	}
	if _, err = workRun(ctx, dir, nil, "git", "--literal-pathspecs", "ls-files", "--error-unmatch", "--", name); err != nil {
		return "", errWorkChanged
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 128<<10 {
		return "", errWorkChanged
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.IndexByte(data, 0) >= 0 {
		return "", errWorkChanged
	}
	return string(data), nil
}
func workTest(ctx context.Context, dir, command string) (string, error) {
	args := strings.Fields(command)
	if len(args) == 0 {
		return "", errors.New("请输入测试命令。")
	}
	out, err := workRun(ctx, dir, nil, args[0], args[1:]...)
	if err != nil {
		return out, fmt.Errorf("测试未通过：%w", err)
	}
	return out, nil
}

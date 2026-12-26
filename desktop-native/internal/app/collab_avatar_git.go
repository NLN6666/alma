//go:build !js

package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// avatarGitCred holds member-configured Gitea HTTP credentials loaded from an external 0600 file.
// Tokens are never written into .git/config, remote URLs, workspace files, or logs/errors.
type avatarGitCred struct {
	Host      string `json:"host"`
	User      string `json:"user"`
	AccountID string `json:"accountId"`
	Token     string `json:"token"`
}

type avatarGitClient struct {
	cred       *avatarGitCred
	httpClient *http.Client
	repo       string // owner/name
	repoID     string // decimal string
	baseBranch string
	baseSHA    string
}

type avatarGitPull struct {
	Number  json.Number `json:"number"`
	Title   string      `json:"title"`
	State   string      `json:"state"`
	Draft   bool        `json:"draft"`
	Merged  bool        `json:"merged"`
	HTMLURL string      `json:"html_url"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			ID json.Number `json:"id"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			ID json.Number `json:"id"`
		} `json:"repo"`
	} `json:"base"`
}

func loadAvatarGitCred(path string) (*avatarGitCred, error) {
	if path == "" {
		path = os.Getenv("ALMA_AVATAR_GIT_FILE")
	}
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("无法读取成员 Git 凭据文件：%w", err)
	}
	var c avatarGitCred
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, errors.New("成员 Git 凭据文件 JSON 格式无效。")
	}
	c.Host = strings.TrimSuffix(strings.TrimSpace(c.Host), "/")
	c.User = strings.TrimSpace(c.User)
	c.AccountID = strings.TrimSpace(c.AccountID)
	c.Token = strings.TrimSpace(c.Token)
	if c.Host == "" || c.User == "" || c.Token == "" {
		return nil, errors.New("成员 Git 凭据文件缺少 host、user 或 token。")
	}
	return &c, nil
}

func (c *avatarGitClient) redact(s string) string {
	if c.cred != nil && c.cred.Token != "" {
		s = strings.ReplaceAll(s, c.cred.Token, "***")
		basic := base64.StdEncoding.EncodeToString([]byte(c.cred.User + ":" + c.cred.Token))
		s = strings.ReplaceAll(s, basic, "***")
	}
	return s
}

func (c *avatarGitClient) runGitAuth(ctx context.Context, dir string, args ...string) (string, error) {
	if c.cred == nil {
		return "", errors.New("未配置成员 Git HTTP 凭据文件。")
	}
	basic := base64.StdEncoding.EncodeToString([]byte(c.cred.User + ":" + c.cred.Token))
	gitArgs := []string{
		"-c", "credential.helper=",
		"-c", "http.followRedirects=false",
		"-c", "http.extraHeader=Authorization: Basic " + basic,
	}
	// Preserve TLS test overrides if custom Transport trusts local self-signed cert.
	if os.Getenv("GIT_SSL_NO_VERIFY") == "true" {
		gitArgs = append(gitArgs, "-c", "http.sslVerify=false")
	}
	gitArgs = append(gitArgs, args...)
	cmd := exec.CommandContext(ctx, "git", gitArgs...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.WaitDelay = 2 * time.Second
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		ku := strings.ToUpper(k)
		if strings.HasPrefix(ku, "GIT_CONFIG_") || strings.HasPrefix(ku, "ALMA_COLLAB_") {
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GCM_INTERACTIVE=never")
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if err != nil {
		msg := c.redact(strings.TrimSpace(errBuf.String()))
		if msg != "" {
			return "", fmt.Errorf("git %s failed: %s", args[0], msg)
		}
		return "", fmt.Errorf("git %s failed: %w", args[0], err)
	}
	return strings.TrimSuffix(strings.TrimSuffix(out.String(), "\n"), "\r"), nil
}

func (c *avatarGitClient) apiRequest(ctx context.Context, method, path string, body any, out any) error {
	if c.cred == nil {
		return errors.New("未配置成员 Git HTTP 凭据文件。")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	u := c.cred.Host + "/api/v1/" + strings.TrimPrefix(path, "/")
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "token "+c.cred.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.httpClient
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	cloned := *hc
	cloned.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cloned.Do(req)
	if err != nil {
		return errors.New(c.redact(err.Error()))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("gitea API %s %s returned HTTP %d: %s", method, path, resp.StatusCode, c.redact(strings.TrimSpace(string(data))))
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return err
		}
	}
	return nil
}

func (c *avatarGitClient) repoURL() string {
	return c.cred.Host + "/" + c.repo + ".git"
}

func (c *avatarGitClient) VerifyRepoAndBase(ctx context.Context, primaryDir, remoteName, expectedRepo, expectedRepoID, targetBranch string) error {
	if c.cred == nil {
		return errors.New("未配置成员 Git 凭据（ALMA_AVATAR_GIT_FILE）。")
	}
	if !workBranchName.MatchString(targetBranch) || strings.Contains(targetBranch, "..") {
		return errors.New("目标分支名不合法。")
	}
	if remoteName == "" {
		remoteName = "origin"
	}
	remoteRaw, err := workRun(ctx, primaryDir, nil, "git", "remote", "get-url", "--push", remoteName)
	if err != nil {
		return fmt.Errorf("无法读取本地仓库远端 %s：%w", remoteName, err)
	}
	gotBase := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(remoteRaw), "/"), ".git")
	wantBase := strings.TrimSuffix(c.cred.Host, "/") + "/" + expectedRepo
	if !strings.EqualFold(gotBase, wantBase) {
		return fmt.Errorf("本地远端地址与授权仓库不一致：%s != %s", gotBase, wantBase)
	}

	var me struct {
		ID    json.Number `json:"id"`
		Login string      `json:"login"`
	}
	if err := c.apiRequest(ctx, "GET", "user", nil, &me); err != nil {
		return err
	}
	if me.Login != c.cred.User || (c.cred.AccountID != "" && me.ID.String() != c.cred.AccountID) {
		return errors.New("Gitea 令牌所属账号与本机配置不一致。")
	}

	var repo struct {
		ID       json.Number `json:"id"`
		FullName string      `json:"full_name"`
	}
	if err := c.apiRequest(ctx, "GET", "repos/"+expectedRepo, nil, &repo); err != nil {
		return err
	}
	if repo.ID.String() != expectedRepoID || !strings.EqualFold(repo.FullName, expectedRepo) {
		return errors.New("远端仓库 ID 或名称与策略绑定不一致。")
	}

	var br struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := c.apiRequest(ctx, "GET", "repos/"+expectedRepo+"/branches/"+url.PathEscape(targetBranch), nil, &br); err != nil {
		return err
	}
	if len(br.Commit.ID) != 40 {
		return errors.New("无法解析目标分支基准提交 SHA。")
	}
	c.repo = repo.FullName
	c.repoID = repo.ID.String()
	c.baseBranch = targetBranch
	c.baseSHA = strings.ToLower(br.Commit.ID)

	// Fetch target branch commits into object store without touching primary working tree or HEAD.
	if _, err := c.runGitAuth(ctx, primaryDir, "fetch", "--no-tags", c.repoURL(), "refs/heads/"+targetBranch); err != nil {
		return err
	}
	return nil
}

func (c *avatarGitClient) EnsureIsolatedWorktree(ctx context.Context, primaryDir, worktreeDir, branchName, baseSHA string) error {
	if !workBranchName.MatchString(branchName) || strings.Contains(branchName, "..") || strings.HasPrefix(branchName, "-") {
		return errors.New("开发分支名不合法。")
	}
	if st, err := os.Stat(worktreeDir); err == nil && st.IsDir() {
		// Recovery path: verify existing worktree points to the right branch without discarding local edits.
		br, err := workRun(ctx, worktreeDir, nil, "git", "symbolic-ref", "--short", "HEAD")
		if err != nil || br != branchName {
			return fmt.Errorf("已有工作树分支不匹配（got=%s want=%s）", br, branchName)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(worktreeDir), 0700); err != nil {
		return err
	}
	_, err := workRun(ctx, primaryDir, nil, "git", "worktree", "add", "-B", branchName, worktreeDir, baseSHA)
	if err != nil {
		return fmt.Errorf("创建隔离工作树失败：%w", err)
	}
	return nil
}

func (c *avatarGitClient) LsRemoteBranch(ctx context.Context, dir, branchName string) (string, error) {
	if !workBranchName.MatchString(branchName) || strings.Contains(branchName, "..") {
		return "", errors.New("分支名不合法。")
	}
	out, err := c.runGitAuth(ctx, dir, "ls-remote", "--heads", c.repoURL(), "refs/heads/"+branchName)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out) == "" {
		return "", nil
	}
	sha, ref, ok := strings.Cut(strings.TrimSpace(out), "\t")
	if !ok || ref != "refs/heads/"+branchName {
		return "", errors.New("ls-remote 返回了意外的引用。")
	}
	return strings.ToLower(strings.TrimSpace(sha)), nil
}

func (c *avatarGitClient) CommitScoped(ctx context.Context, worktreeDir, message string, allowedPaths []string) (string, error) {
	if len(allowedPaths) == 0 {
		return "", errors.New("没有授权的可写路径，拒绝提交。")
	}
	args := []string{"add", "--"}
	args = append(args, allowedPaths...)
	if _, err := workRun(ctx, worktreeDir, nil, "git", args...); err != nil {
		return "", fmt.Errorf("暂存文件失败：%w", err)
	}
	staged, err := workRun(ctx, worktreeDir, nil, "git", "diff", "--cached", "--name-only")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(staged) == "" {
		// Nothing newly staged; return current HEAD.
		return workRun(ctx, worktreeDir, nil, "git", "rev-parse", "--verify", "HEAD")
	}
	email := c.cred.User + "@collabpanel.invalid"
	if _, err := workRun(ctx, worktreeDir, nil, "git",
		"-c", "user.name="+c.cred.User,
		"-c", "user.email="+email,
		"commit", "-m", message); err != nil {
		return "", fmt.Errorf("本地提交失败：%w", err)
	}
	sha, err := workRun(ctx, worktreeDir, nil, "git", "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSpace(sha)), nil
}

// PushBranchFastForward pushes without --force or + prefix.
func (c *avatarGitClient) PushBranchFastForward(ctx context.Context, worktreeDir, commitSHA, branchName string) error {
	if len(commitSHA) != 40 || !workBranchName.MatchString(branchName) || strings.Contains(branchName, "..") || strings.HasPrefix(branchName, "+") {
		return errors.New("推送参数不合法。")
	}
	if branchName == c.baseBranch {
		return errors.New("禁止直接推送目标分支。")
	}
	_, err := c.runGitAuth(ctx, worktreeDir, "push", "--no-follow-tags", "--recurse-submodules=no",
		c.repoURL(), commitSHA+":refs/heads/"+branchName)
	return err
}

func (c *avatarGitClient) FindMatchingPulls(ctx context.Context, branchName, targetBranch string) ([]avatarGitPull, error) {
	var matches []avatarGitPull
	for page := 1; page <= 10; page++ {
		var rows []avatarGitPull
		if err := c.apiRequest(ctx, "GET", fmt.Sprintf("repos/%s/pulls?state=all&limit=30&page=%d", c.repo, page), nil, &rows); err != nil {
			return nil, err
		}
		for _, p := range rows {
			if p.Head.Ref == branchName && p.Base.Ref == targetBranch &&
				p.Head.Repo.ID.String() == c.repoID && p.Base.Repo.ID.String() == c.repoID {
				matches = append(matches, p)
			}
		}
		if len(rows) < 30 {
			break
		}
	}
	return matches, nil
}

func (c *avatarGitClient) CreatePull(ctx context.Context, branchName, targetBranch, title, body string) (avatarGitPull, error) {
	var created avatarGitPull
	err := c.apiRequest(ctx, "POST", "repos/"+c.repo+"/pulls", map[string]string{
		"head":  branchName,
		"base":  targetBranch,
		"title": title,
		"body":  body,
	}, &created)
	return created, err
}

//go:build !js

package delivery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var (
	validBranchNameRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,120}$`)
	ansiEscRe         = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	bearerSecRe       = regexp.MustCompile(`(?i)\b(Bearer|Basic|token)\s+[A-Za-z0-9._~+/=-]{8,}`)
	cpatSecRe         = regexp.MustCompile(`cpat_[A-Za-z0-9_-]{8,}`)
	urlUserSecRe      = regexp.MustCompile(`(https?://)[^/@\s]+:[^/@\s]+@`)
)

const maxCILogBytes = 16 << 10

// GitCredential holds member-configured Gitea HTTP credentials loaded from a 0600 file.
// Tokens are never persisted into .git/config, remote URLs, workspace files, or logs.
type GitCredential struct {
	Host      string `json:"host"`
	User      string `json:"user"`
	AccountID string `json:"accountId"`
	Token     string `json:"token"`
}

// GitPull mirrors Gitea's PR JSON response fields needed for idempotent create/reuse.
type GitPull struct {
	Number  json.Number `json:"number"`
	Title   string      `json:"title"`
	State   string      `json:"state"`
	Merged  bool        `json:"merged"`
	HTMLURL string      `json:"html_url"`
	Head    struct {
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

// StandaloneGitClient performs isolated Git worktree, commit, non-force push, and Gitea PR operations
// with zero UI dependencies.
type StandaloneGitClient struct {
	cred       *GitCredential
	httpClient *http.Client
	repo       string
	repoID     string
	baseBranch string
	baseSHA    string
}

// LoadGitCredential loads credentials from path or ALMA_AVATAR_GIT_FILE.
func LoadGitCredential(path string) (*GitCredential, error) {
	if strings.TrimSpace(path) == "" {
		path = strings.TrimSpace(os.Getenv("ALMA_AVATAR_GIT_FILE"))
	}
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("delivery: read git credential file: %w", err)
	}
	var c GitCredential
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, errors.New("delivery: invalid git credential JSON")
	}
	c.Host = strings.TrimSuffix(strings.TrimSpace(c.Host), "/")
	c.User = strings.TrimSpace(c.User)
	c.AccountID = strings.TrimSpace(c.AccountID)
	c.Token = strings.TrimSpace(c.Token)
	if c.Host == "" || c.User == "" || c.Token == "" {
		return nil, errors.New("delivery: git credential missing host, user, or token")
	}
	return &c, nil
}

func (c *StandaloneGitClient) redact(s string) string {
	if c.cred != nil && c.cred.Token != "" {
		s = strings.ReplaceAll(s, c.cred.Token, "***")
		basic := base64.StdEncoding.EncodeToString([]byte(c.cred.User + ":" + c.cred.Token))
		s = strings.ReplaceAll(s, basic, "***")
	}
	return s
}

// sanitizedChildEnv strips control secrets, completion tokens, and internal Alma
// environment variables so derived git or user test processes can NEVER inherit
// or leak parent/worker credentials.
func sanitizedChildEnv(stripGitConfig bool) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		ku := strings.ToUpper(strings.TrimSpace(k))
		if strings.HasPrefix(ku, "ALMA_DELIVERY_") ||
			strings.HasPrefix(ku, "ALMA_COLLAB_") ||
			strings.HasPrefix(ku, "ALMA_AVATAR_") ||
			strings.HasPrefix(ku, "ALMA_INTERNAL_") ||
			ku == "ALMA_GO_SECRET" ||
			ku == "ALMA_SERVER_URL" {
			continue
		}
		if stripGitConfig && strings.HasPrefix(ku, "GIT_CONFIG_") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

func runLocalCmd(ctx context.Context, dir string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = append(sanitizedChildEnv(true), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GCM_INTERACTIVE=never")
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg != "" {
			return "", fmt.Errorf("%s %s failed: %s", name, strings.Join(args, " "), msg)
		}
		return "", err
	}
	return strings.TrimSuffix(strings.TrimSuffix(out.String(), "\n"), "\r"), nil
}

func runShellTestCmd(ctx context.Context, dir, commandLine string) (string, error) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", commandLine)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", commandLine)
	}
	cmd.Dir = dir
	cmd.Env = sanitizedChildEnv(false)
	cmd.WaitDelay = 2 * time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	text := out.String()
	if len(text) > maxCILogBytes {
		text = text[len(text)-maxCILogBytes:]
	}
	return strings.TrimSpace(text), err
}

// WorktreeSnapshot computes a deterministic head + working-tree digest so any post-test
// modification invalidates prior test results before publishing (AD3).
type WorktreeSnapshot struct {
	Head    string
	Changes string
	Digest  string
}

func ComputeWorktreeSnapshot(ctx context.Context, dir string) (WorktreeSnapshot, error) {
	head, err := runLocalCmd(ctx, dir, "git", "rev-parse", "--verify", "HEAD")
	if err != nil {
		return WorktreeSnapshot{}, err
	}
	status, err := runLocalCmd(ctx, dir, "git", "status", "--porcelain=v1", "-uall")
	if err != nil {
		return WorktreeSnapshot{}, err
	}
	diff, _ := runLocalCmd(ctx, dir, "git", "diff", "HEAD")
	h := sha256.New()
	_, _ = h.Write([]byte(head + "\x00" + status + "\x00" + diff))
	// Hash untracked files so untracked modifications also invalidate snapshot.
	for _, line := range strings.Split(status, "\n") {
		if strings.HasPrefix(line, "?? ") {
			rel := strings.TrimSpace(line[3:])
			if data, rerr := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel))); rerr == nil {
				_, _ = h.Write([]byte("\x00" + rel + "\x00"))
				_, _ = h.Write(data)
			}
		}
	}
	return WorktreeSnapshot{
		Head:    strings.ToLower(strings.TrimSpace(head)),
		Changes: strings.TrimSpace(status),
		Digest:  hex.EncodeToString(h.Sum(nil)),
	}, nil
}

func (c *StandaloneGitClient) runGitAuth(ctx context.Context, dir string, args ...string) (string, error) {
	if c.cred == nil {
		return "", errors.New("delivery: git credential unavailable")
	}
	basic := base64.StdEncoding.EncodeToString([]byte(c.cred.User + ":" + c.cred.Token))
	gitArgs := []string{
		"-c", "credential.helper=",
		"-c", "http.followRedirects=false",
		"-c", "http.extraHeader=Authorization: Basic " + basic,
	}
	if os.Getenv("GIT_SSL_NO_VERIFY") == "true" {
		gitArgs = append(gitArgs, "-c", "http.sslVerify=false")
	}
	gitArgs = append(gitArgs, args...)
	out, err := runLocalCmd(ctx, dir, "git", gitArgs...)
	if err != nil {
		return "", errors.New(c.redact(err.Error()))
	}
	return out, nil
}

func (c *StandaloneGitClient) apiRequest(ctx context.Context, method, path string, body any, out any) error {
	if c.cred == nil {
		return errors.New("delivery: git credential unavailable")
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
		return fmt.Errorf("gitea API %s %s HTTP %d: %s", method, path, resp.StatusCode, c.redact(strings.TrimSpace(string(data))))
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (c *StandaloneGitClient) repoURL(primaryDir, remoteName string) string {
	// Support local bare repo remotes (file:// or path) in isolated offline tests as well as HTTP(S).
	if primaryDir != "" {
		if remoteName == "" {
			remoteName = "origin"
		}
		if raw, err := runLocalCmd(context.Background(), primaryDir, "git", "remote", "get-url", "--push", remoteName); err == nil {
			trimmed := strings.TrimSpace(raw)
			if strings.HasPrefix(trimmed, "file://") || filepath.IsAbs(trimmed) {
				return trimmed
			}
		}
	}
	return c.cred.Host + "/" + c.repo + ".git"
}

// VerifyRepoAndBase checks local remote, Gitea account identity, bound repo ID, and target branch base SHA.
func (c *StandaloneGitClient) VerifyRepoAndBase(ctx context.Context, primaryDir, remoteName, expectedRepo, expectedRepoID, targetBranch string) error {
	if c.cred == nil {
		return errors.New("delivery: missing git credentials (ALMA_AVATAR_GIT_FILE)")
	}
	if !validBranchNameRe.MatchString(targetBranch) || strings.Contains(targetBranch, "..") {
		return errors.New("delivery: invalid target branch name")
	}
	if remoteName == "" {
		remoteName = "origin"
	}
	remoteRaw, err := runLocalCmd(ctx, primaryDir, "git", "remote", "get-url", "--push", remoteName)
	if err != nil {
		return fmt.Errorf("delivery: read local remote %s: %w", remoteName, err)
	}
	trimmedRemote := strings.TrimSpace(remoteRaw)
	isLocalBare := strings.HasPrefix(trimmedRemote, "file://") || filepath.IsAbs(trimmedRemote)
	if !isLocalBare {
		gotBase := strings.TrimSuffix(strings.TrimSuffix(trimmedRemote, "/"), ".git")
		wantBase := strings.TrimSuffix(c.cred.Host, "/") + "/" + expectedRepo
		if !strings.EqualFold(gotBase, wantBase) {
			return fmt.Errorf("delivery: remote mismatch %s != %s", gotBase, wantBase)
		}
	}

	var me struct {
		ID    json.Number `json:"id"`
		Login string      `json:"login"`
	}
	if err := c.apiRequest(ctx, http.MethodGet, "user", nil, &me); err != nil {
		return err
	}
	if me.Login != c.cred.User || (c.cred.AccountID != "" && me.ID.String() != c.cred.AccountID) {
		return errors.New("delivery: gitea token account mismatch")
	}

	var repo struct {
		ID       json.Number `json:"id"`
		FullName string      `json:"full_name"`
	}
	if err := c.apiRequest(ctx, http.MethodGet, "repos/"+expectedRepo, nil, &repo); err != nil {
		return err
	}
	if repo.ID.String() != expectedRepoID || !strings.EqualFold(repo.FullName, expectedRepo) {
		return errors.New("delivery: remote repository id/name mismatch")
	}

	var br struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := c.apiRequest(ctx, http.MethodGet, "repos/"+expectedRepo+"/branches/"+url.PathEscape(targetBranch), nil, &br); err != nil {
		return err
	}
	if len(br.Commit.ID) != 40 {
		return errors.New("delivery: invalid target branch base SHA")
	}
	c.repo = repo.FullName
	c.repoID = repo.ID.String()
	c.baseBranch = targetBranch
	c.baseSHA = strings.ToLower(br.Commit.ID)

	remoteTarget := c.repoURL(primaryDir, remoteName)
	if isLocalBare {
		_, err = runLocalCmd(ctx, primaryDir, "git", "fetch", "--no-tags", remoteTarget, "refs/heads/"+targetBranch)
	} else {
		_, err = c.runGitAuth(ctx, primaryDir, "fetch", "--no-tags", remoteTarget, "refs/heads/"+targetBranch)
	}
	return err
}

// EnsureIsolatedWorktree creates or verifies an isolated task worktree without touching the primary worktree.
func (c *StandaloneGitClient) EnsureIsolatedWorktree(ctx context.Context, primaryDir, worktreeDir, branchName, baseSHA string) error {
	if !validBranchNameRe.MatchString(branchName) || strings.Contains(branchName, "..") || strings.HasPrefix(branchName, "-") {
		return errors.New("delivery: invalid worktree branch name")
	}
	if st, err := os.Stat(worktreeDir); err == nil && st.IsDir() {
		br, err := runLocalCmd(ctx, worktreeDir, "git", "symbolic-ref", "--short", "HEAD")
		if err != nil || br != branchName {
			return fmt.Errorf("delivery: existing worktree branch mismatch (got=%s want=%s)", br, branchName)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(worktreeDir), 0o700); err != nil {
		return err
	}
	_, err := runLocalCmd(ctx, primaryDir, "git", "worktree", "add", "-B", branchName, worktreeDir, baseSHA)
	return err
}

func (c *StandaloneGitClient) LsRemoteBranch(ctx context.Context, primaryDir, remoteName, dir, branchName string) (string, error) {
	if !validBranchNameRe.MatchString(branchName) || strings.Contains(branchName, "..") {
		return "", errors.New("delivery: invalid branch name")
	}
	remoteTarget := c.repoURL(primaryDir, remoteName)
	var out string
	var err error
	if strings.HasPrefix(remoteTarget, "file://") || filepath.IsAbs(remoteTarget) {
		out, err = runLocalCmd(ctx, dir, "git", "ls-remote", "--heads", remoteTarget, "refs/heads/"+branchName)
	} else {
		out, err = c.runGitAuth(ctx, dir, "ls-remote", "--heads", remoteTarget, "refs/heads/"+branchName)
	}
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out) == "" {
		return "", nil
	}
	sha, ref, ok := strings.Cut(strings.TrimSpace(out), "\t")
	if !ok || ref != "refs/heads/"+branchName {
		return "", errors.New("delivery: unexpected ls-remote output")
	}
	return strings.ToLower(strings.TrimSpace(sha)), nil
}

func (c *StandaloneGitClient) CommitScoped(ctx context.Context, worktreeDir, message string, allowedPaths []string) (string, error) {
	if len(allowedPaths) == 0 {
		return "", errors.New("delivery: no writablePaths authorized for commit")
	}
	allowedSet := make(map[string]bool, len(allowedPaths))
	cleanAllowed := make([]string, 0, len(allowedPaths))
	for _, p := range allowedPaths {
		norm := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")))
		if norm == "" || norm == "." || norm == ".." || strings.HasPrefix(norm, "../") || strings.HasPrefix(norm, "/") || norm == ".git" || strings.Contains("/"+norm+"/", "/.git/") {
			return "", fmt.Errorf("delivery: invalid authorized writablePath: %s", p)
		}
		allowedSet[norm] = true
		cleanAllowed = append(cleanAllowed, norm)
	}
	// P1-3: Exclude any pre-existing out-of-scope staged files before staging allowedPaths!
	if preStaged, err := runLocalCmd(ctx, worktreeDir, "git", "diff", "--cached", "--name-only"); err == nil && strings.TrimSpace(preStaged) != "" {
		var outOfScope []string
		for _, line := range strings.Split(strings.TrimSpace(preStaged), "\n") {
			norm := filepath.ToSlash(filepath.Clean(strings.TrimSpace(line)))
			if norm != "" && !allowedSet[norm] {
				outOfScope = append(outOfScope, norm)
			}
		}
		if len(outOfScope) > 0 {
			resetArgs := append([]string{"reset", "HEAD", "--"}, outOfScope...)
			if _, err := runLocalCmd(ctx, worktreeDir, "git", resetArgs...); err != nil {
				return "", fmt.Errorf("delivery: failed to unstage out-of-scope files %v: %w", outOfScope, err)
			}
		}
	}
	args := append([]string{"add", "--"}, cleanAllowed...)
	if _, err := runLocalCmd(ctx, worktreeDir, "git", args...); err != nil {
		return "", err
	}
	staged, err := runLocalCmd(ctx, worktreeDir, "git", "diff", "--cached", "--name-only")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(staged) == "" {
		return runLocalCmd(ctx, worktreeDir, "git", "rev-parse", "--verify", "HEAD")
	}
	// Double-check every staged path is strictly within allowedPaths before committing.
	for _, line := range strings.Split(strings.TrimSpace(staged), "\n") {
		norm := filepath.ToSlash(filepath.Clean(strings.TrimSpace(line)))
		if norm != "" && !allowedSet[norm] {
			return "", fmt.Errorf("delivery: refused commit containing out-of-scope staged file: %s", norm)
		}
	}
	email := c.cred.User + "@collabpanel.invalid"
	if _, err := runLocalCmd(ctx, worktreeDir, "git",
		"-c", "user.name="+c.cred.User,
		"-c", "user.email="+email,
		"commit", "-m", message); err != nil {
		return "", err
	}
	sha, err := runLocalCmd(ctx, worktreeDir, "git", "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSpace(sha)), nil
}

// PushBranchFastForward pushes strictly without --force or '+' prefix.
func (c *StandaloneGitClient) PushBranchFastForward(ctx context.Context, primaryDir, remoteName, worktreeDir, commitSHA, branchName string) error {
	if len(commitSHA) != 40 || !validBranchNameRe.MatchString(branchName) || strings.Contains(branchName, "..") || strings.HasPrefix(branchName, "+") {
		return errors.New("delivery: invalid push arguments")
	}
	if branchName == c.baseBranch {
		return errors.New("delivery: refusing to push directly to target branch")
	}
	remoteTarget := c.repoURL(primaryDir, remoteName)
	if strings.HasPrefix(remoteTarget, "file://") || filepath.IsAbs(remoteTarget) {
		_, err := runLocalCmd(ctx, worktreeDir, "git", "push", "--no-follow-tags", "--recurse-submodules=no", remoteTarget, commitSHA+":refs/heads/"+branchName)
		return err
	}
	_, err := c.runGitAuth(ctx, worktreeDir, "push", "--no-follow-tags", "--recurse-submodules=no", remoteTarget, commitSHA+":refs/heads/"+branchName)
	return err
}

// FindMatchingPulls returns matching PRs and truncated=true whenever the 10-page
// safety cap (300 items) was filled without reaching a short final page (Round-2 #4).
// Truncated zero-match results MUST NOT clear a pending gitea.pr.create operation.
func (c *StandaloneGitClient) FindMatchingPulls(ctx context.Context, branchName, targetBranch string) ([]GitPull, bool, error) {
	var matches []GitPull
	truncated := false
	const maxPages = 10
	const pageSize = 30
	for page := 1; page <= maxPages; page++ {
		var rows []GitPull
		if err := c.apiRequest(ctx, http.MethodGet, fmt.Sprintf("repos/%s/pulls?state=all&limit=%d&page=%d", c.repo, pageSize, page), nil, &rows); err != nil {
			return nil, false, err
		}
		for _, p := range rows {
			if p.Head.Ref == branchName && p.Base.Ref == targetBranch &&
				p.Head.Repo.ID.String() == c.repoID && p.Base.Repo.ID.String() == c.repoID {
				matches = append(matches, p)
			}
		}
		if len(rows) < pageSize {
			return matches, false, nil
		}
		if page == maxPages {
			truncated = true
		}
	}
	return matches, truncated, nil
}

func (c *StandaloneGitClient) CreatePull(ctx context.Context, branchName, targetBranch, title, body string) (GitPull, error) {
	var created GitPull
	err := c.apiRequest(ctx, http.MethodPost, "repos/"+c.repo+"/pulls", map[string]string{
		"head":  branchName,
		"base":  targetBranch,
		"title": title,
		"body":  body,
	}, &created)
	return created, err
}

func redactCILog(s string, extraSecrets ...string) string {
	s = ansiEscRe.ReplaceAllString(s, "")
	s = bearerSecRe.ReplaceAllString(s, "$1 [REDACTED]")
	s = cpatSecRe.ReplaceAllString(s, "cpat_[REDACTED]")
	s = urlUserSecRe.ReplaceAllString(s, "$1[REDACTED]@")
	for _, sec := range extraSecrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	if len(s) > maxCILogBytes {
		s = s[len(s)-maxCILogBytes:]
	}
	return strings.TrimSpace(s)
}

func classifyCIFailure(httpStatus int, checkKey, result, logText string) (category, summary string) {
	lower := strings.ToLower(logText)
	if httpStatus == 401 || httpStatus == 403 ||
		strings.Contains(lower, "authentication failed") || strings.Contains(lower, "invalid token") ||
		strings.Contains(lower, "unauthorized") || strings.Contains(lower, "permission denied") {
		return "credential", checkKey + ": credential/authorization failure"
	}
	if httpStatus == 429 || httpStatus >= 500 ||
		strings.Contains(lower, "502 bad gateway") || strings.Contains(lower, "503 service unavailable") ||
		strings.Contains(lower, "rate limit") || strings.Contains(lower, "runner lost") ||
		strings.Contains(lower, "econnrefused") || strings.Contains(lower, "service outage") {
		return "service", checkKey + ": CI/service outage"
	}
	if strings.Contains(lower, "enospc") || strings.Contains(lower, "no space left on device") ||
		strings.Contains(lower, "oomkilled") || strings.Contains(lower, "command not found") ||
		strings.Contains(lower, "missing toolchain") {
		return "environment", checkKey + ": CI environment failure"
	}
	if result == "failure" || result == "error" {
		return "code", checkKey + ": check failed"
	}
	return "environment", checkKey + ": non-success check " + result
}

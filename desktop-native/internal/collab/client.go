package collab

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookieName = "__Host-CollabPanel.Session"
	csrfCookieName    = "__Host-CollabPanel.Csrf"
	csrfHeaderName    = "X-CSRF-Token"
	maxResponseBytes  = 4 << 20
)

type AuthProviders struct {
	Gitea bool `json:"gitea"`
}

type AuditCapabilities struct {
	CanView         bool `json:"canView"`
	CanViewSecurity bool `json:"canViewSecurity"`
	CanExport       bool `json:"canExport"`
}

type WorkspaceCapabilities struct {
	CanCreateProject           bool              `json:"canCreateProject"`
	CanManageAccounts          bool              `json:"canManageAccounts"`
	CanManagePlatformRoles     bool              `json:"canManagePlatformRoles"`
	CanManageWorkflowTemplates bool              `json:"canManageWorkflowTemplates"`
	CanPublishAnnouncements    bool              `json:"canPublishAnnouncements"`
	Audit                      AuditCapabilities `json:"audit"`
}

type SessionView struct {
	UserID             string                `json:"userId"`
	MustChangePassword bool                  `json:"mustChangePassword"`
	Capabilities       WorkspaceCapabilities `json:"capabilities"`
}

type GiteaAccountView struct {
	Linked   bool    `json:"linked"`
	UserName *string `json:"userName"`
}

type ProjectSummary struct {
	ProjectID  string  `json:"projectId"`
	Name       string  `json:"name"`
	ArchivedAt *string `json:"archivedAt"`
}

type ProjectAssociation struct {
	UserID        string  `json:"userId"`
	ProjectID     string  `json:"projectId"`
	TaskID        *string `json:"taskId"`
	TaskVersion   *string `json:"taskVersion"`
	Archived      bool    `json:"archived"`
	BindingID     *string `json:"bindingId"`
	RepositoryID  *string `json:"repositoryId"`
	RepositoryURL *string `json:"repositoryUrl"`
}

type SessionState struct {
	Client     *Client
	Base       string
	GiteaBase  string
	UserName   string
	Session    SessionView
	Providers  AuthProviders
	Gitea      GiteaAccountView
	VerifiedAt time.Time
}

type APIError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return fmt.Sprintf("协作服务拒绝了请求（%s）", e.Code)
	}
	return fmt.Sprintf("协作服务返回 HTTP %d", e.Status)
}

func IsUnauthorized(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status == http.StatusUnauthorized || apiErr.Code == "AUTH_REQUIRED"
	}
	return false
}

type ClientOptions struct {
	Transport http.RoundTripper
	TLSConfig *tls.Config
	Timeout   time.Duration
	OnRequest func(method, rawURL, accept string)
}

// Client talks directly to a single normalized CollabPanel HTTPS base URL
// using an isolated, sealed in-memory cookie slot without any WebView.
type Client struct {
	base       string
	baseURL    *url.URL
	origin     string
	opts       ClientOptions
	http       *http.Client
	streamHTTP *http.Client

	mu      sync.Mutex
	session SealedSecret
	csrf    SealedSecret
	closed  bool
}

func NewClient(base string, opts ClientOptions) (*Client, error) {
	norm := NormalizeBase(base)
	if norm == "" {
		return nil, errors.New("协作服务地址无效，必须使用 HTTPS。")
	}
	u := ParseURL(norm)
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 12 * time.Second
	}
	tr := opts.Transport
	if tr == nil {
		tr = &http.Transport{
			Proxy:             http.ProxyFromEnvironment,
			TLSClientConfig:   opts.TLSConfig,
			ForceAttemptHTTP2: true,
			MaxIdleConns:      8,
			IdleConnTimeout:   60 * time.Second,
		}
	}
	noRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	c := &Client{
		base:    norm,
		baseURL: u,
		origin:  u.Scheme + "://" + u.Host,
		opts:    opts,
		http: &http.Client{
			Transport:     tr,
			Timeout:       timeout,
			CheckRedirect: noRedirect,
		},
		streamHTTP: &http.Client{
			Transport:     tr,
			Timeout:       0,
			CheckRedirect: noRedirect,
		},
	}
	return c, nil
}

func (c *Client) Base() string { return c.base }

func (c *Client) HasSession() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.closed && c.session.Has()
}

// CloneForLink creates a sibling client holding a copy of the current sealed
// session cookie so an in-flight OAuth link operation can be cancelled safely.
func (c *Client) CloneForLink() (*Client, error) {
	if c == nil {
		return nil, errors.New("当前没有有效会话。")
	}
	next, err := NewClient(c.base, c.opts)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || !c.session.Has() {
		return nil, errors.New("当前没有有效会话。")
	}
	if err := next.session.CopyFrom(&c.session); err != nil {
		return nil, err
	}
	return next, nil
}

// Close wipes all sealed session and CSRF material from memory.
func (c *Client) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.session.Wipe()
	c.csrf.Wipe()
	c.closed = true
}

func (c *Client) ProbeProviders(ctx context.Context) (AuthProviders, error) {
	var p AuthProviders
	err := c.doJSON(ctx, http.MethodGet, "auth/providers", nil, "", &p, false)
	return p, err
}

func (c *Client) fetchCSRF(ctx context.Context) (string, error) {
	var reply struct {
		Token string `json:"token"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "auth/csrf", nil, "", &reply, false); err != nil {
		return "", err
	}
	if reply.Token == "" {
		return "", errors.New("协作服务未返回有效的 CSRF 令牌。")
	}
	return reply.Token, nil
}

// LoginPassword opens a brand-new isolated client, signs in, verifies the
// session and capabilities, and returns the ready SessionState. Any failure
// wipes the staging client and leaves callers' active sessions untouched.
func LoginPassword(ctx context.Context, base, giteaBase, userName, password string, opts ClientOptions) (*SessionState, error) {
	userName = strings.TrimSpace(userName)
	if userName == "" || password == "" {
		return nil, errors.New("请输入用户名和密码。")
	}
	client, err := NewClient(base, opts)
	if err != nil {
		return nil, err
	}
	csrfToken, err := client.fetchCSRF(ctx)
	if err != nil {
		client.Close()
		return nil, err
	}
	err = client.doJSON(ctx, http.MethodPost, "auth/login", map[string]string{
		"userName": userName,
		"password": password,
	}, csrfToken, nil, false)
	if err != nil {
		client.Close()
		return nil, err
	}
	state, err := client.loadSessionState(ctx, giteaBase, userName)
	if err != nil {
		client.Close()
		return nil, err
	}
	return state, nil
}

func (c *Client) loadSessionState(ctx context.Context, giteaBase, userName string) (*SessionState, error) {
	providers, err := c.ProbeProviders(ctx)
	if err != nil {
		return nil, err
	}
	session, gitea, err := c.refreshWithProviders(ctx, providers)
	if err != nil {
		return nil, err
	}
	return &SessionState{
		Client:     c,
		Base:       c.base,
		GiteaBase:  giteaBase,
		UserName:   userName,
		Session:    session,
		Providers:  providers,
		Gitea:      gitea,
		VerifiedAt: time.Now(),
	}, nil
}

func (c *Client) RefreshSession(ctx context.Context, providers AuthProviders) (SessionView, GiteaAccountView, error) {
	return c.refreshWithProviders(ctx, providers)
}

func (c *Client) refreshWithProviders(ctx context.Context, providers AuthProviders) (SessionView, GiteaAccountView, error) {
	var session SessionView
	var gitea GiteaAccountView
	if err := c.doJSON(ctx, http.MethodGet, "api/session", nil, "", &session, false); err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return session, gitea, err
	}
	if session.UserID == "" {
		c.Close()
		return session, gitea, &APIError{Status: http.StatusUnauthorized, Code: "AUTH_REQUIRED", Message: "协作会话无效，请重新登录。"}
	}
	if providers.Gitea && !session.MustChangePassword {
		if err := c.doJSON(ctx, http.MethodGet, "api/account/gitea", nil, "", &gitea, false); err != nil {
			if IsUnauthorized(err) {
				c.Close()
				return session, gitea, err
			}
			// Keep session valid if provider status read momentarily fails.
			gitea = GiteaAccountView{}
		}
	}
	return session, gitea, nil
}

func (c *Client) ChangePassword(ctx context.Context, currentPassword, newPassword string) error {
	if len(newPassword) < 12 || len(newPassword) > 256 {
		return errors.New("新密码长度须为 12–256 个字符。")
	}
	csrfToken, err := c.fetchCSRF(ctx)
	if err != nil {
		return err
	}
	if err := c.doJSON(ctx, http.MethodPost, "auth/password/change", map[string]string{
		"currentPassword": currentPassword,
		"newPassword":     newPassword,
	}, csrfToken, nil, false); err != nil {
		return err
	}
	c.Close()
	return nil
}

func (c *Client) GiteaAccount(ctx context.Context) (GiteaAccountView, error) {
	var gitea GiteaAccountView
	if err := c.doJSON(ctx, http.MethodGet, "api/account/gitea", nil, "", &gitea, false); err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return GiteaAccountView{}, err
	}
	return gitea, nil
}

func (c *Client) UnlinkGitea(ctx context.Context) error {
	csrfToken, err := c.fetchCSRF(ctx)
	if err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodPost, "auth/gitea/unlink", struct{}{}, csrfToken, nil, false)
}

func (c *Client) LogoutAll(ctx context.Context) error {
	csrf, err := c.fetchCSRF(ctx)
	if err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodPost, "auth/logout-all", struct{}{}, csrf, nil, false)
}

func (c *Client) Logout(ctx context.Context) error {
	if c == nil {
		return nil
	}
	defer c.Close()
	if !c.HasSession() {
		return nil
	}
	logoutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	csrfToken, err := c.fetchCSRF(logoutCtx)
	if err != nil {
		return err
	}
	return c.doJSON(logoutCtx, http.MethodPost, "auth/logout", struct{}{}, csrfToken, nil, false)
}

func (c *Client) ListProjects(ctx context.Context) ([]ProjectSummary, error) {
	var projects []ProjectSummary
	err := c.doJSON(ctx, http.MethodGet, "api/projects", nil, "", &projects, false)
	if err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return nil, err
	}
	if projects == nil {
		projects = []ProjectSummary{}
	}
	return projects, nil
}

func (c *Client) Association(ctx context.Context, projectID, taskID string) (ProjectAssociation, error) {
	var raw struct {
		UserID        string          `json:"userId"`
		ProjectID     string          `json:"projectId"`
		TaskID        *string         `json:"taskId"`
		TaskVersion   json.RawMessage `json:"taskVersion"`
		Archived      bool            `json:"archived"`
		BindingID     *string         `json:"bindingId"`
		RepositoryID  json.RawMessage `json:"repositoryId"`
		RepositoryURL *string         `json:"repositoryUrl"`
	}
	route := "api/projects/" + url.PathEscape(projectID) + "/association"
	if taskID != "" {
		route += "?task=" + url.QueryEscape(taskID)
	}
	if err := c.doJSON(ctx, http.MethodGet, route, nil, "", &raw, false); err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return ProjectAssociation{}, err
	}
	return ProjectAssociation{
		UserID:        raw.UserID,
		ProjectID:     raw.ProjectID,
		TaskID:        raw.TaskID,
		TaskVersion:   decodeIntStringPtr(raw.TaskVersion),
		Archived:      raw.Archived,
		BindingID:     raw.BindingID,
		RepositoryID:  decodeIntStringPtr(raw.RepositoryID),
		RepositoryURL: raw.RepositoryURL,
	}, nil
}

func decodeIntStringPtr(raw json.RawMessage) *string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return nil
	}
	if strings.HasPrefix(s, "\"") {
		var unquoted string
		if json.Unmarshal(raw, &unquoted) != nil {
			return nil
		}
		s = unquoted
	}
	if _, err := strconv.ParseInt(s, 10, 64); err != nil {
		return nil
	}
	return &s
}

// PostProjectJSON executes a CSRF-protected JSON POST against
// /api/projects/{projectID}/{route} using this client's sealed native session.
// It passes the raw response body stream to decode so multi-page streaming
// decoders (such as decodeLearningPages, which enforces 4 MiB per page, and
// swarmPanel, which enforces 4 MiB total) own their own read bounds.
func (c *Client) PostProjectJSON(ctx context.Context, projectID, route string, reqBody any, decode func(io.Reader) error) error {
	if c == nil || !c.HasSession() {
		return &APIError{Status: http.StatusUnauthorized, Code: "AUTH_REQUIRED", Message: "当前没有有效的原生协作会话。"}
	}
	csrfToken, err := c.fetchCSRF(ctx)
	if err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return err
	}
	target := "api/projects/" + url.PathEscape(projectID) + "/" + strings.TrimPrefix(route, "/")
	resp, err := c.doRaw(ctx, http.MethodPost, target, reqBody, csrfToken)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		c.Close()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseAPIError(resp)
	}
	if decode == nil {
		return nil
	}
	return decode(resp.Body)
}

// WorkspaceAgent rechecks the window grant after the CSRF round trip, before
// sending anything on behalf of the signed-in account.
func (c *Client) WorkspaceAgent(ctx context.Context, request any, current func() bool) (json.RawMessage, error) {
	if c == nil || !c.HasSession() {
		return nil, &APIError{Status: http.StatusUnauthorized, Code: "AUTH_REQUIRED"}
	}
	csrf, err := c.fetchCSRF(ctx)
	var result json.RawMessage
	if err == nil && !current() {
		return nil, &APIError{Status: http.StatusForbidden, Code: "SCOPE_DENIED"}
	}
	if err == nil {
		err = c.doJSON(ctx, http.MethodPost, "api/workspace-agent", request, csrf, &result, false)
	}
	if IsUnauthorized(err) {
		c.Close()
	}
	return result, err
}

func (c *Client) ExecuteCommand(ctx context.Context, cmdType, idempotencyKey string, payload any, currentPassword string, out any) error {
	if c == nil || !c.HasSession() {
		return &APIError{Status: http.StatusUnauthorized, Code: "AUTH_REQUIRED", Message: "当前没有有效的原生协作会话。"}
	}
	csrfToken, err := c.fetchCSRF(ctx)
	if err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return err
	}
	envelope := map[string]any{
		"type":           cmdType,
		"idempotencyKey": idempotencyKey,
		"payload":        payload,
	}
	if currentPassword != "" {
		envelope["currentPassword"] = currentPassword
	}
	if err := c.doJSON(ctx, http.MethodPost, "api/cmd", envelope, csrfToken, out, false); err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return err
	}
	return nil
}

func (c *Client) doJSON(ctx context.Context, method, rel string, body any, csrfToken string, out any, _ bool) error {
	resp, err := c.doRaw(ctx, method, rel, body, csrfToken)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseAPIError(resp)
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxResponseBytes {
		return errors.New("协作服务响应过大。")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("协作服务返回的数据格式无效。")
	}
	return nil
}

func (c *Client) doRaw(ctx context.Context, method, rel string, body any, csrfToken string) (*http.Response, error) {
	target := c.base + strings.TrimPrefix(rel, "/")
	u := ParseURL(target)
	if u == nil || !strings.HasPrefix(u.String(), c.base) {
		return nil, errors.New("拒绝向未配置的地址发送协作请求。")
	}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method == http.MethodPost {
		req.Header.Set("Origin", c.origin)
		if csrfToken != "" {
			req.Header.Set(csrfHeaderName, csrfToken)
		}
	}

	c.mu.Lock()
	closed := c.closed
	sessVal, hasSess := c.session.Get()
	csrfVal, hasCsrf := c.csrf.Get()
	c.mu.Unlock()
	if closed && !strings.HasPrefix(rel, "auth/providers") {
		return nil, &APIError{Status: http.StatusUnauthorized, Code: "AUTH_REQUIRED", Message: "协作会话已关闭。"}
	}
	if hasSess {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessVal})
	}
	if hasCsrf {
		req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrfVal})
	}
	if c.opts.OnRequest != nil {
		c.opts.OnRequest(method, target, req.Header.Get("Accept"))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	c.captureCookies(resp)
	return resp, nil
}

func (c *Client) captureCookies(resp *http.Response) {
	cookies := resp.Cookies()
	if len(cookies) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	for _, ck := range cookies {
		if ck.Path != "" && ck.Path != "/" {
			continue
		}
		if ck.Domain != "" && !strings.EqualFold(strings.TrimPrefix(ck.Domain, "."), c.baseURL.Hostname()) {
			continue
		}
		switch ck.Name {
		case sessionCookieName:
			if ck.MaxAge < 0 || ck.Value == "" || (!ck.Expires.IsZero() && !ck.Expires.After(time.Now())) {
				c.session.Wipe()
			} else if ck.Secure && ck.HttpOnly {
				_ = c.session.Set(ck.Value)
			}
		case csrfCookieName:
			if ck.MaxAge < 0 || ck.Value == "" || (!ck.Expires.IsZero() && !ck.Expires.After(time.Now())) {
				c.csrf.Wipe()
			} else if ck.Secure && ck.HttpOnly {
				_ = c.csrf.Set(ck.Value)
			}
		}
	}
}

func parseAPIError(resp *http.Response) error {
	apiErr := &APIError{Status: resp.StatusCode}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, apiErr)
	}
	return apiErr
}

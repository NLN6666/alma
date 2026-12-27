//go:build !js

package collab

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

var ErrOAuthCancelled = errors.New("已取消 Gitea 授权。")

func nativeOAuthError(err error, route string) error {
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound && apiErr.Code == "" && apiErr.Message == "" {
		return fmt.Errorf("CollabPanel 未提供原生授权接口 /%s（HTTP 404）。请检查后端版本和反向代理，或改用密码登录。", route)
	}
	return err
}

type OAuthError struct {
	Reason string
}

func (e *OAuthError) Error() string {
	switch e.Reason {
	case "denied":
		return "已在浏览器中取消 Gitea 授权。"
	case "busy":
		return "授权请求过于频繁，请稍后重试。"
	case "failed":
		return "Gitea 授权交换失败，请重试。"
	default:
		return fmt.Sprintf("Gitea 授权未完成（%s）。", e.Reason)
	}
}

type OAuthCompletion struct {
	Purpose   string
	Session   *SessionState
	GiteaUser string
}

type oauthCallbackResult struct {
	ticket  string
	errCode string
}

// OAuthAttempt owns a single ephemeral loopback callback listener and a
// staging Client so cancelling or failing never mutates the active session.
type OAuthAttempt struct {
	purpose   string
	giteaBase string
	state     string
	verifier  string
	staging   *Client
	listener  net.Listener
	server    *http.Server
	resultCh  chan oauthCallbackResult
	once      sync.Once
	done      chan struct{}
}

func StartNativeGiteaOAuth(
	ctx context.Context,
	base, giteaBase, purpose, currentPassword string,
	linkBase *Client,
	opts ClientOptions,
	openBrowser func(string),
) (*OAuthAttempt, error) {
	if purpose != "login" && purpose != "link" {
		return nil, errors.New("不支持的授权用途。")
	}
	var staging *Client
	var err error
	if purpose == "link" {
		staging, err = linkBase.CloneForLink()
	} else {
		staging, err = NewClient(base, opts)
	}
	if err != nil {
		return nil, err
	}

	verifierBytes := make([]byte, 32)
	if _, err := rand.Read(verifierBytes); err != nil {
		staging.Close()
		return nil, err
	}
	verifier := base64.RawURLEncoding.EncodeToString(verifierBytes)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		staging.Close()
		return nil, errors.New("无法监听本机授权回调端口。")
	}
	port := listener.Addr().(*net.TCPAddr).Port

	csrfToken, err := staging.fetchCSRF(ctx)
	if err != nil {
		_ = listener.Close()
		staging.Close()
		return nil, err
	}

	reqBody := map[string]any{
		"purpose":       purpose,
		"codeChallenge": challenge,
		"loopbackPort":  port,
	}
	if purpose == "link" {
		reqBody["currentPassword"] = currentPassword
	}
	var started struct {
		State        string `json:"state"`
		AuthorizeURL string `json:"authorizeUrl"`
	}
	const startRoute = "auth/gitea/native/start"
	if err := staging.doJSON(ctx, http.MethodPost, startRoute, reqBody, csrfToken, &started, false); err != nil {
		_ = listener.Close()
		staging.Close()
		return nil, nativeOAuthError(err, startRoute)
	}
	authURL := ParseURL(started.AuthorizeURL)
	if authURL == nil || started.State == "" {
		_ = listener.Close()
		staging.Close()
		return nil, errors.New("协作服务返回的授权地址无效。")
	}
	if giteaBase != "" && !strings.HasPrefix(authURL.String(), giteaBase+"login/oauth/authorize") {
		_ = listener.Close()
		staging.Close()
		return nil, errors.New("授权地址与已配置的 Gitea 实例不匹配。")
	}

	attempt := &OAuthAttempt{
		purpose:   purpose,
		giteaBase: giteaBase,
		state:     started.State,
		verifier:  verifier,
		staging:   staging,
		listener:  listener,
		resultCh:  make(chan oauthCallbackResult, 1),
		done:      make(chan struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", attempt.handleCallback)
	attempt.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = attempt.server.Serve(listener)
	}()

	if openBrowser != nil {
		go openBrowser(started.AuthorizeURL)
	}
	return attempt, nil
}

func (o *OAuthAttempt) handleCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	gotState := q.Get("state")
	if len(gotState) == 0 || subtle.ConstantTimeCompare([]byte(gotState), []byte(o.state)) != 1 {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("<!doctype html><meta charset=\"utf-8\"><title>Alma</title><p>授权状态不匹配，可关闭此页面并返回 Alma。</p>"))
		return
	}
	res := oauthCallbackResult{
		ticket:  q.Get("ticket"),
		errCode: q.Get("error"),
	}
	select {
	case o.resultCh <- res:
	default:
	}
	_, _ = w.Write([]byte("<!doctype html><meta charset=\"utf-8\"><title>Alma</title><p>Alma 已收到授权结果，可关闭此标签页并返回 Alma。</p>"))
	go o.stopListener()
}

func (o *OAuthAttempt) stopListener() {
	o.once.Do(func() {
		close(o.done)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = o.server.Shutdown(ctx)
		_ = o.listener.Close()
	})
}

func (o *OAuthAttempt) Cancel() {
	if o == nil {
		return
	}
	o.stopListener()
	o.staging.Close()
}

func (o *OAuthAttempt) Wait(ctx context.Context) (*OAuthCompletion, error) {
	if o == nil {
		return nil, ErrOAuthCancelled
	}
	var res oauthCallbackResult
	select {
	case <-ctx.Done():
		o.Cancel()
		return nil, ErrOAuthCancelled
	case res = <-o.resultCh:
		o.stopListener()
	}
	if res.errCode != "" {
		o.staging.Close()
		return nil, &OAuthError{Reason: res.errCode}
	}
	if res.ticket == "" {
		o.staging.Close()
		return nil, &OAuthError{Reason: "missing_ticket"}
	}
	csrfToken, err := o.staging.fetchCSRF(ctx)
	if err != nil {
		o.staging.Close()
		return nil, err
	}
	var completed struct {
		Outcome  string  `json:"outcome"`
		UserName *string `json:"userName"`
	}
	const completeRoute = "auth/gitea/native/complete"
	err = o.staging.doJSON(ctx, http.MethodPost, completeRoute, map[string]string{
		"state":        o.state,
		"ticket":       res.ticket,
		"codeVerifier": o.verifier,
	}, csrfToken, &completed, false)
	if err != nil {
		o.staging.Close()
		return nil, nativeOAuthError(err, completeRoute)
	}
	userName := ""
	if completed.UserName != nil {
		userName = *completed.UserName
	}
	if o.purpose == "link" {
		o.staging.Close()
		return &OAuthCompletion{Purpose: "link", GiteaUser: userName}, nil
	}
	state, err := o.staging.loadSessionState(ctx, o.giteaBase, userName)
	if err != nil {
		o.staging.Close()
		return nil, err
	}
	return &OAuthCompletion{Purpose: "login", Session: state, GiteaUser: userName}, nil
}

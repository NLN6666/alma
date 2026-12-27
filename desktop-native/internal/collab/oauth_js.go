//go:build js

package collab

import (
	"context"
	"errors"
)

var ErrOAuthCancelled = errors.New("已取消 Gitea 授权。")

type OAuthError struct{ Reason string }

func (e *OAuthError) Error() string { return "Web 模式不支持本机回环 OAuth，请使用账号密码登录。" }

type OAuthCompletion struct {
	Purpose   string
	Session   *SessionState
	GiteaUser string
}

type OAuthAttempt struct{}

func StartNativeGiteaOAuth(context.Context, string, string, string, string, *Client, ClientOptions, func(string)) (*OAuthAttempt, error) {
	return nil, errors.New("Web 模式不支持本机回环 OAuth，请使用账号密码登录。")
}

func (o *OAuthAttempt) Cancel()                                      {}
func (o *OAuthAttempt) Wait(context.Context) (*OAuthCompletion, error) { return nil, ErrOAuthCancelled }

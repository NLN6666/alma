//go:build !js

package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const avatarMaxLogBytes = 16 << 10

var (
	ansiEscapeRe   = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	bearerSecretRe = regexp.MustCompile(`(?i)\b(Bearer|Basic|token)\s+[A-Za-z0-9._~+/=-]{8,}`)
	cpatSecretRe   = regexp.MustCompile(`cpat_[A-Za-z0-9_-]{8,}`)
	urlUserInfoRe  = regexp.MustCompile(`(https?://)[^/@\s]+:[^/@\s]+@`)
)

func stripAnsiAndCtrl(s string) string {
	s = ansiEscapeRe.ReplaceAllString(s, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' || r == '\r' || r >= 0x20 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func redactCiLogSecrets(s string, extraSecrets ...string) string {
	s = stripAnsiAndCtrl(s)
	s = bearerSecretRe.ReplaceAllString(s, "$1 [REDACTED]")
	s = cpatSecretRe.ReplaceAllString(s, "cpat_[REDACTED]")
	s = urlUserInfoRe.ReplaceAllString(s, "$1[REDACTED]@")
	for _, sec := range extraSecrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	if len(s) > avatarMaxLogBytes {
		s = s[len(s)-avatarMaxLogBytes:]
	}
	return strings.TrimSpace(s)
}

func fetchBoundedCiLog(ctx context.Context, gc *avatarGitClient, check checkRunPayload, allowedCIHost string) (string, int, error) {
	if gc == nil || gc.cred == nil {
		return "", 0, nil
	}
	var targetURL string
	sendToken := false
	if check.Provider == "gitea.actions" && check.RunID.String() != "" && check.RunID.String() != "0" && gc.repo != "" {
		targetURL = fmt.Sprintf("%s/api/v1/repos/%s/actions/jobs/%s/logs", gc.cred.Host, gc.repo, check.RunID.String())
		sendToken = true
	} else if check.URL != "" {
		u, err := url.Parse(check.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return "", 0, nil
		}
		giteaU, _ := url.Parse(gc.cred.Host)
		sameGitea := giteaU != nil && strings.EqualFold(u.Host, giteaU.Host)
		sameCI := allowedCIHost != "" && strings.EqualFold(u.Host, allowedCIHost)
		if !sameGitea && !sameCI {
			return "", 0, nil
		}
		targetURL = u.String()
		sendToken = sameGitea
	} else {
		return "", 0, nil
	}

	req, err := http.NewRequestWithContext(ctx, "GET", targetURL, nil)
	if err != nil {
		return "", 0, err
	}
	if sendToken {
		req.Header.Set("Authorization", "token "+gc.cred.Token)
	}
	req.Header.Set("Accept", "text/plain, */*")

	hc := gc.httpClient
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	cloned := *hc
	cloned.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cloned.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, avatarMaxLogBytes+1))
	if err != nil {
		return "", resp.StatusCode, err
	}
	clean := redactCiLogSecrets(string(data), gc.cred.Token)
	return clean, resp.StatusCode, nil
}

// classifyCiFailure separates deterministic code failures from credential, service,
// and environment failures. Only "code" may consume a revision round or call a model.
func classifyCiFailure(httpStatus int, check checkRunPayload, logText string) (category string, summary string) {
	lower := strings.ToLower(logText)
	if httpStatus == 401 || httpStatus == 403 ||
		containsAny(lower, "authentication failed", "invalid token", "bad credentials", "unauthorized", "permission denied", "403 forbidden") {
		return "credential", firstLineSummary(check.CheckKey, "credential/authorization failure")
	}
	if httpStatus == 429 || httpStatus >= 500 ||
		containsAny(lower, "502 bad gateway", "503 service unavailable", "504 gateway timeout", "rate limit",
			"econnrefused", "runner lost", "internal server error", "registry unavailable", "connection reset by peer",
			"service outage", "upstream unavailable") {
		return "service", firstLineSummary(check.CheckKey, "CI/service outage")
	}
	if containsAny(lower, "enospc", "no space left on device", "oomkilled", "out of memory",
		"command not found", "missing toolchain", "sdk not found", "etimedout", "network unreachable") {
		return "environment", firstLineSummary(check.CheckKey, "CI environment failure")
	}
	if check.Result == "failure" || check.Result == "error" {
		detail := firstLineSummary(check.CheckKey, "check failed")
		if logText != "" {
			lines := strings.Split(logText, "\n")
			pick := lines[0]
			if len(pick) > 180 {
				pick = pick[:180]
			}
			detail = fmt.Sprintf("%s: %s", check.CheckKey, pick)
		}
		return "code", detail
	}
	return "environment", firstLineSummary(check.CheckKey, "non-success check: "+check.Result)
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func firstLineSummary(key, fallback string) string {
	if key == "" {
		return fallback
	}
	return key + ": " + fallback
}

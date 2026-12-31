//go:build !js

package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const standaloneMaxLogBytes = 16 << 10

var (
	ciAnsiEscapeRe   = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	ciBearerSecretRe = regexp.MustCompile(`(?i)\b(Bearer|Basic|token)\s+[A-Za-z0-9._~+/=-]{8,}`)
	ciCpatSecretRe   = regexp.MustCompile(`cpat_[A-Za-z0-9_-]{8,}`)
	ciURLUserInfoRe  = regexp.MustCompile(`(https?://)[^/@\s]+:[^/@\s]+@`)
)

// ADCheckRun represents one required CI check returned in get_delivery_evidence.
type ADCheckRun struct {
	PullBindingID string      `json:"pullBindingId,omitempty"`
	CheckKey      string      `json:"checkKey"`
	Provider      string      `json:"provider"`
	RunID         json.Number `json:"runId"`
	Attempt       int         `json:"attempt"`
	HeadSHA       string      `json:"headSha"`
	Result        string      `json:"result"`
	URL           string      `json:"url"`
}

func stripCiAnsiAndCtrl(s string) string {
	s = ciAnsiEscapeRe.ReplaceAllString(s, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' || r == '\r' || r >= 0x20 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// RedactCiLogSecrets strips ANSI/control characters and redacts tokens/credentials.
func RedactCiLogSecrets(s string, extraSecrets ...string) string {
	s = stripCiAnsiAndCtrl(s)
	s = ciBearerSecretRe.ReplaceAllString(s, "$1 [REDACTED]")
	s = ciCpatSecretRe.ReplaceAllString(s, "cpat_[REDACTED]")
	s = ciURLUserInfoRe.ReplaceAllString(s, "$1[REDACTED]@")
	for _, sec := range extraSecrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	if len(s) > standaloneMaxLogBytes {
		s = s[len(s)-standaloneMaxLogBytes:]
	}
	return strings.TrimSpace(s)
}

// FetchBoundedCiLog fetches at most 16 KiB of CI log strictly from the authorized
// Gitea host or explicit AllowedCIHost (never following redirects, never leaking tokens).
func FetchBoundedCiLog(ctx context.Context, gc *StandaloneGitClient, check ADCheckRun, allowedCIHost string) (string, int, error) {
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

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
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
	data, err := io.ReadAll(io.LimitReader(resp.Body, standaloneMaxLogBytes+1))
	if err != nil {
		return "", resp.StatusCode, err
	}
	return RedactCiLogSecrets(string(data), gc.cred.Token), resp.StatusCode, nil
}

// ClassifyCiFailure separates deterministic code failures from credential, service,
// and environment failures. ONLY "code" may consume a revision round or invoke a model (AD5 / BG02).
func ClassifyCiFailure(httpStatus int, check ADCheckRun, logText string) (category string, summary string) {
	lower := strings.ToLower(logText)
	if httpStatus == 401 || httpStatus == 403 ||
		ciContainsAny(lower, "authentication failed", "invalid token", "bad credentials", "unauthorized", "permission denied", "403 forbidden") {
		return "credential", ciFirstLineSummary(check.CheckKey, "credential/authorization failure")
	}
	if httpStatus == 429 || httpStatus >= 500 ||
		ciContainsAny(lower, "502 bad gateway", "503 service unavailable", "504 gateway timeout", "rate limit",
			"econnrefused", "runner lost", "internal server error", "registry unavailable", "connection reset by peer",
			"service outage", "upstream unavailable") {
		return "service", ciFirstLineSummary(check.CheckKey, "CI/service outage")
	}
	if ciContainsAny(lower, "enospc", "no space left on device", "oomkilled", "out of memory",
		"command not found", "missing toolchain", "sdk not found", "etimedout", "network unreachable") {
		return "environment", ciFirstLineSummary(check.CheckKey, "CI environment failure")
	}
	if check.Result == "failure" || check.Result == "error" {
		detail := ciFirstLineSummary(check.CheckKey, "check failed")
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
	return "environment", ciFirstLineSummary(check.CheckKey, "non-success check: "+check.Result)
}

func ciContainsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func ciFirstLineSummary(key, fallback string) string {
	if key == "" {
		return fallback
	}
	return key + ": " + fallback
}

func hasPrefixAnyCI(items []string, prefixes ...string) bool {
	for _, it := range items {
		for _, p := range prefixes {
			if strings.HasPrefix(it, p) {
				return true
			}
		}
	}
	return false
}

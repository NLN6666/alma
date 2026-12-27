package collab

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	refRepoURLPattern = regexp.MustCompile(`^(https://.+/)(?:(?:pulls|issues)/[0-9]+|commit/[0-9a-fA-F]+)$`)
	ghPullURLPattern  = regexp.MustCompile(`^/([\w-]{1,100})/([\w.-]{1,100})/pull/([1-9][0-9]{0,18})/?$`)
	ghHostNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*[a-z0-9]$`)
)

// ReferenceRepositoryURL extracts the normalized https://.../ repository prefix
// from a canonical Gitea reference URL ({repo}pulls/N, {repo}issues/N, or {repo}commit/SHA).
func ReferenceRepositoryURL(rawURL string) string {
	m := refRepoURLPattern.FindStringSubmatch(rawURL)
	if m == nil {
		return ""
	}
	return m[1]
}

// MatchGiteaReferences mirrors CollabPanel's findGiteaReferences + GiteaReferenceCards:
// matches {repoURL}(pulls|issues)/N, {repoURL}commit/SHA, and standalone #N in text,
// returning only authorized items from refs in first-seen order without duplicates.
func MatchGiteaReferences(text string, refs []GiteaReferenceView, taskTitles map[string]bool, skipNumber func(string) bool) []GiteaReferenceView {
	if text == "" || len(refs) == 0 {
		return nil
	}
	repoURL := ReferenceRepositoryURL(refs[0].URL)
	if repoURL == "" {
		return nil
	}
	byKey := make(map[string]GiteaReferenceView, len(refs))
	for _, ref := range refs {
		byKey[ref.Kind+":"+strings.ToLower(ref.Target)] = ref
	}
	quoted := regexp.QuoteMeta(repoURL)
	// Match canonical bound-repo URLs (case-insensitive) or standalone #number tokens.
	// RE2 has no lookahead, so trailing boundaries are checked explicitly below.
	pattern := regexp.MustCompile(`(?i)` + quoted + `(?:(?:pulls|issues)/([0-9]{1,10})|commit/([0-9a-f]{7,40}))|#([1-9][0-9]{0,9})`)
	indices := pattern.FindAllStringSubmatchIndex(text, -1)
	seen := make(map[string]bool)
	var out []GiteaReferenceView
	for _, idx := range indices {
		var key string
		switch {
		case idx[2] >= 0:
			if idx[1] < len(text) {
				if next := firstRune(text[idx[1]:]); next >= '0' && next <= '9' {
					continue
				}
			}
			n, err := strconv.ParseInt(text[idx[2]:idx[3]], 10, 64)
			if err != nil || n < 1 || n > 2147483647 {
				continue
			}
			target := strconv.FormatInt(n, 10)
			if skipNumber != nil && skipNumber(target) {
				continue
			}
			key = "number:" + target
		case idx[4] >= 0:
			if idx[1] < len(text) {
				next := firstRune(text[idx[1]:])
				if (next >= '0' && next <= '9') || (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') {
					continue
				}
			}
			key = "commit:" + strings.ToLower(text[idx[4]:idx[5]])
		case idx[6] >= 0:
			// Enforce boundary checks matching (?<![\p{L}\p{Mn}\p{Nd}\p{Pc}/&#]) and (?![\p{L}\p{Mn}\p{Nd}\p{Pc}]).
			if idx[0] > 0 {
				prev := lastRune(text[:idx[0]])
				if isRefWordRune(prev) || prev == '/' || prev == '&' || prev == '#' {
					continue
				}
			}
			if idx[1] < len(text) {
				next := firstRune(text[idx[1]:])
				if isRefWordRune(next) {
					continue
				}
			}
			n, err := strconv.ParseInt(text[idx[6]:idx[7]], 10, 64)
			if err != nil || n < 1 || n > 2147483647 {
				continue
			}
			target := strconv.FormatInt(n, 10)
			if taskTitles[target] || (skipNumber != nil && skipNumber(target)) {
				continue
			}
			key = "number:" + target
		default:
			continue
		}
		if seen[key] {
			continue
		}
		ref, ok := byKey[key]
		if !ok {
			continue
		}
		seen[key] = true
		out = append(out, ref)
	}
	return out
}

func isRefWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || unicode.Is(unicode.Pc, r)
}

func lastRune(s string) rune {
	var r rune
	for _, x := range s {
		r = x
	}
	return r
}

func firstRune(s string) rune {
	for _, x := range s {
		return x
	}
	return 0
}

// GiteaRefAction returns the native code-browser target URL (empty when a commit
// lacks a full 40/64-hex SHA), button label, and collaboration summary string.
func GiteaRefAction(ref GiteaReferenceView) (targetURL, buttonLabel, summary string) {
	itemType := ""
	if ref.Type != nil && *ref.Type != "" {
		itemType = *ref.Type
	} else if ref.Kind == "commit" {
		itemType = "commit"
	}
	repoURL := ReferenceRepositoryURL(ref.URL)

	stateText := "未知"
	if ref.State != nil && *ref.State != "" {
		stateText = giteaRefStateText(itemType, *ref.State)
	}
	headText := "未取得提交"
	if ref.HeadSha != nil && *ref.HeadSha != "" {
		h := *ref.HeadSha
		if len(h) > 7 {
			h = h[:7]
		}
		headText = h
	}
	ciText := "无"
	if ref.CI != nil && *ref.CI != "" {
		ciText = giteaRefCIText(*ref.CI)
	}
	syncText := "尚未同步"
	if ref.Error != nil && *ref.Error != "" {
		syncText = giteaRefErrorText(*ref.Error)
	} else if ref.LastSyncedAt != nil && *ref.LastSyncedAt != "" {
		syncText = *ref.LastSyncedAt
	}
	summary = "协作摘要 · " + repoURL + " · " + stateText + " · " + headText + " · CI " + ciText + " · " + syncText

	switch itemType {
	case "pull":
		return ref.URL, "在 Alma 查看 PR #" + ref.Target, summary
	case "issue":
		return ref.URL, "在 Alma 查看 Issue #" + ref.Target, summary
	case "commit":
		if ref.HeadSha != nil && isFullHexSHA(*ref.HeadSha) && repoURL != "" {
			full := strings.ToLower(*ref.HeadSha)
			return repoURL + "commit/" + full, "在 Alma 查看提交 " + full[:7], summary
		}
		return "", "", summary
	default:
		return "", "", summary
	}
}

func isFullHexSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func giteaRefStateText(itemType, state string) string {
	if itemType == "issue" {
		switch state {
		case "open":
			return "未关闭"
		case "closed":
			return "已关闭"
		}
	}
	switch state {
	case "open":
		return "待合并"
	case "draft":
		return "草稿"
	case "closed":
		return "已关闭"
	case "merged":
		return "已合并"
	default:
		return state
	}
}

func giteaRefCIText(ci string) string {
	switch ci {
	case "passed", "success":
		return "通过"
	case "failed", "failure":
		return "失败"
	case "pending":
		return "等待或运行中"
	case "none":
		return "尚无检查"
	case "neutral":
		return "警告或跳过"
	case "unknown":
		return "未知"
	default:
		return ci
	}
}

func giteaRefErrorText(code string) string {
	switch code {
	case "accessDenied":
		return "机器人无权读取或令牌失效"
	case "repositoryChanged":
		return "仓库标识或名称已变化"
	case "ownerChanged":
		return "仓库归属已变化"
	case "pullUnavailable", "referenceUnavailable":
		return "Gitea 上找不到该对象或无权读取"
	case "issuesDenied":
		return "机器人缺少 Issue 读取权限"
	case "rateLimited":
		return "Gitea 请求已限流"
	default:
		return "Gitea 同步暂不可用"
	}
}

// ParseGitHubPullURL strictly parses https://<hostname>/<owner>/<repo>/pull/<N>[/]
// with no custom port, userinfo, query, fragment, or path traversal segments.
func ParseGitHubPullURL(rawURL string) (host, repo, number string, ok bool) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" || strings.ContainsAny(rawURL, "\\\r\n\t ") {
		return "", "", "", false
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return "", "", "", false
	}
	hostname := strings.ToLower(u.Hostname())
	if !ghHostNamePattern.MatchString(hostname) || strings.Contains(hostname, "..") {
		return "", "", "", false
	}
	m := ghPullURLPattern.FindStringSubmatch(u.Path)
	if m == nil || strings.Trim(m[2], ".") == "" || strings.Contains(m[2], "..") {
		return "", "", "", false
	}
	return "https://" + hostname, m[1] + "/" + m[2], m[3], true
}

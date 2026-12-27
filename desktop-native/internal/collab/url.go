package collab

import (
	"errors"
	"net/url"
	"path"
	"strconv"
	"strings"
)

// ParseURL parses and normalizes an HTTPS-only instance or resource URL,
// rejecting credentials, control characters, percent-encoded paths, and
// non-canonical path segments.
func ParseURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" ||
		strings.ContainsAny(raw, "\\\r\n\t") || strings.HasSuffix(u.Host, ":") ||
		u.RawPath != "" || strings.Contains(u.Path, "%") {
		return nil
	}
	if u.Path != "" && u.Path != "/" && path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/") {
		return nil
	}
	u.Host = strings.ToLower(strings.TrimSuffix(u.Host, ":443"))
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 || strconv.Itoa(int(n)) != port {
			return nil
		}
	}
	return u
}

// NormalizeBase returns a canonical HTTPS base URL ending with "/" and free of
// query strings or fragments, or "" if invalid.
func NormalizeBase(raw string) string {
	u := ParseURL(strings.TrimSpace(raw))
	if u == nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ""
	}
	return strings.TrimSuffix(u.String(), "/") + "/"
}

// ValidateEndpoints validates the required CollabPanel HTTPS base URL and the
// optional Gitea HTTPS base URL, ensuring they use distinct hostnames.
func ValidateEndpoints(panelRaw, giteaRaw string) (panelBase, giteaBase string, err error) {
	panelBase = NormalizeBase(panelRaw)
	if panelBase == "" {
		return "", "", errors.New("请填写不含账号、查询参数的 CollabPanel HTTPS 地址。")
	}
	if strings.TrimSpace(giteaRaw) != "" {
		giteaBase = NormalizeBase(giteaRaw)
		if giteaBase == "" {
			return "", "", errors.New("请填写不含账号、查询参数的 Gitea HTTPS 地址。")
		}
		if ParseURL(panelBase).Hostname() == ParseURL(giteaBase).Hostname() {
			return "", "", errors.New("两个站点须使用不同主机名。")
		}
	}
	return panelBase, giteaBase, nil
}

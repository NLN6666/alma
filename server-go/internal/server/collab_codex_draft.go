package server

import (
	"net"
	"net/http"
	"strings"
)

func isCollabCodexDraft(r *http.Request) bool {
	// Match Express's case-insensitive route and optional trailing slash.
	return r.Method == http.MethodPost && strings.EqualFold(strings.TrimSuffix(r.URL.Path, "/"), "/api/collab/codex/draft")
}

func allowCollabCodexDraft(r *http.Request) bool {
	// Check the actual client before the reverse proxy makes every peer local.
	// Paired-device tunnels strip the desktop-only opt-in header.
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(remote).IsLoopback() {
		return false
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1", "[::1]":
	default:
		return false
	}
	optIn := r.Header.Values("X-Alma-Team-Model")
	return len(optIn) == 1 && optIn[0] == "codex" &&
		len(r.Header.Values("Origin")) == 0 && len(r.Header.Values("Sec-Fetch-Site")) == 0 && len(r.Header.Values("Sec-Fetch-Mode")) == 0
}

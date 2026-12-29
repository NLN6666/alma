package mcpclient

import (
	"crypto/sha256"
	"encoding/json"
	"strings"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

// Authority is host configuration only. Never take it from tool annotations
// or a plugin. Require the config that actually created this connection.
type Authority struct {
	PullRequest       *PullRequestScope
	AccountID         string
	WorkspaceID       string
	ProjectIDs        []string
	TaskClaimReadback bool
	Endpoint          [32]byte
}

// An opt-in local adapter contract. ConditionalMerge means the server
// atomically checks the supplied head. Never infer this from tools/list.
type PullRequestScope struct {
	Project          string
	Repository       string
	Number           int
	ConditionalMerge bool
}

func (m *Manager) BoundAuthority(name string) (*Authority, bool) {
	sv := m.get(name)
	if sv == nil {
		return nil, false
	}
	cfg, err := ReadConfig(m.configPath())
	if err != nil {
		return nil, false
	}
	servers, ok := jsonx.AsObject(cfg.Val("mcpServers"))
	if !ok {
		return nil, false
	}
	c, ok := jsonx.AsObject(servers.Val(name))
	if !ok || sha256.Sum256(jsonx.Marshal(c)) != sv.configDigest {
		return nil, false
	}
	if !c.Has("authority") {
		return nil, true
	}
	url, _ := c.Val("url").(string)
	var a Authority
	if url == "" || c.Has("command") || json.Unmarshal(jsonx.Marshal(c.Val("authority")), &a) != nil ||
		strings.TrimSpace(a.AccountID) == "" || a.WorkspaceID == "" || len(a.ProjectIDs) == 0 {
		return nil, false
	}
	seen := map[string]bool{}
	for _, id := range a.ProjectIDs {
		if id == "" || seen[id] {
			return nil, false
		}
		seen[id] = true
	}
	if pr := a.PullRequest; pr != nil && (!seen[pr.Project] || strings.TrimSpace(pr.Repository) == "" || pr.Number <= 0) {
		return nil, false
	}
	a.Endpoint = sha256.Sum256([]byte(url))
	return &a, true
}

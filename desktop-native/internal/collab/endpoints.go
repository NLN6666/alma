package collab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const maxAttachmentBytes = 50 << 20

func (c *Client) getJSONCloseOn401(ctx context.Context, rel string, out any) error {
	if err := c.doJSON(ctx, http.MethodGet, rel, nil, "", out, false); err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return err
	}
	return nil
}

func (c *Client) WorkspaceSummary(ctx context.Context) (WorkspaceSummary, error) {
	var out WorkspaceSummary
	err := c.getJSONCloseOn401(ctx, "api/workspace/summary", &out)
	return out, err
}

func (c *Client) WorkspaceTasks(ctx context.Context, page int) (WorkspacePage, error) {
	if page < 1 {
		page = 1
	}
	var out WorkspacePage
	err := c.getJSONCloseOn401(ctx, fmt.Sprintf("api/workspace/tasks?page=%d", page), &out)
	if out.Items == nil {
		out.Items = []WorkspaceItem{}
	}
	return out, err
}

func (c *Client) WorkspaceReviews(ctx context.Context, page int) (WorkspacePage, error) {
	if page < 1 {
		page = 1
	}
	var out WorkspacePage
	err := c.getJSONCloseOn401(ctx, fmt.Sprintf("api/workspace/reviews?page=%d", page), &out)
	if out.Items == nil {
		out.Items = []WorkspaceItem{}
	}
	return out, err
}

func (c *Client) Notifications(ctx context.Context, page int) (NotificationPage, error) {
	if page < 1 {
		page = 1
	}
	var out NotificationPage
	err := c.getJSONCloseOn401(ctx, fmt.Sprintf("api/notifications?page=%d", page), &out)
	if out.Items == nil {
		out.Items = []NotificationItem{}
	}
	return out, err
}

func (c *Client) SiteAnnouncements(ctx context.Context) (SiteAnnouncementList, error) {
	var out SiteAnnouncementList
	err := c.getJSONCloseOn401(ctx, "api/announcements", &out)
	if out.Items == nil {
		out.Items = []SiteAnnouncementView{}
	}
	return out, err
}

func (c *Client) Snapshot(ctx context.Context, projectID string) (ProjectSnapshot, error) {
	var out ProjectSnapshot
	err := c.getJSONCloseOn401(ctx, "api/snapshot?projectId="+url.QueryEscape(projectID), &out)
	return out, err
}

func (c *Client) ProjectDescription(ctx context.Context, projectID string) (ProjectDescriptionView, error) {
	var out ProjectDescriptionView
	err := c.getJSONCloseOn401(ctx, "api/projects/"+url.PathEscape(projectID)+"/description", &out)
	return out, err
}

func (c *Client) ProjectAnnouncements(ctx context.Context, projectID string) (ProjectAnnouncementList, error) {
	var out ProjectAnnouncementList
	err := c.getJSONCloseOn401(ctx, "api/projects/"+url.PathEscape(projectID)+"/announcements", &out)
	if out.Items == nil {
		out.Items = []ProjectAnnouncementView{}
	}
	return out, err
}

func (c *Client) ProjectKnowledge(ctx context.Context, projectID, before string) (ProjectKnowledge, error) {
	rel := "api/projects/" + url.PathEscape(projectID) + "/knowledge"
	if before != "" {
		rel += "?before=" + url.QueryEscape(before)
	}
	var out ProjectKnowledge
	err := c.getJSONCloseOn401(ctx, rel, &out)
	if out.Items == nil {
		out.Items = []KnowledgeFile{}
	}
	return out, err
}

type GiteaSuggestions struct {
	Bound bool                 `json:"bound"`
	Items []GiteaReferenceView `json:"items"`
	Error *string              `json:"error"`
}

func (c *Client) ProjectGiteaSuggestions(ctx context.Context, projectID, query string) (GiteaSuggestions, error) {
	var out GiteaSuggestions
	err := c.getJSONCloseOn401(ctx, "api/projects/"+url.PathEscape(projectID)+"/gitea/suggestions?q="+url.QueryEscape(query), &out)
	return out, err
}

func (c *Client) ProjectGiteaPaths(ctx context.Context, projectID, query string) (GiteaPaths, error) {
	rel := "api/projects/" + url.PathEscape(projectID) + "/gitea/paths"
	if query != "" {
		rel += "?q=" + url.QueryEscape(query)
	}
	var out GiteaPaths
	err := c.getJSONCloseOn401(ctx, rel, &out)
	if out.Items == nil {
		out.Items = []GiteaPathEntry{}
	}
	return out, err
}

// DownloadFile fetches an authorized attachment belonging to projectID (capped at 50 MiB).
func (c *Client) DownloadFile(ctx context.Context, projectID, fileID string) ([]byte, error) {
	rel := "api/files/" + url.PathEscape(fileID) + "/content?projectId=" + url.QueryEscape(projectID)
	resp, err := c.doRaw(ctx, http.MethodGet, rel, nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		c.Close()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseAPIError(resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAttachmentBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxAttachmentBytes {
		return nil, errors.New("附件超过 50 MiB 限制。")
	}
	return data, nil
}

func (c *Client) doStream(ctx context.Context, method, rel string, body any, csrfToken string) (*http.Response, error) {
	target := c.base + strings.TrimPrefix(rel, "/")
	u := ParseURL(target)
	if u == nil || !strings.HasPrefix(u.String(), c.base) {
		return nil, errors.New("拒绝向未配置的地址建立事件流。")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-store")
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
	if closed {
		return nil, &APIError{Status: http.StatusUnauthorized, Code: "AUTH_REQUIRED", Message: "协作会话已关闭。"}
	}
	if hasSess {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessVal})
	}
	if hasCsrf {
		req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrfVal})
	}
	if c.opts.OnRequest != nil {
		c.opts.OnRequest(method, target, "text/event-stream")
	}
	resp, err := c.streamHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	c.captureCookies(resp)
	return resp, nil
}

// ErrProjectSessionGrantUnsupported indicates the CollabPanel server does not
// implement project-scoped renewable session issuance (/api/projects/{id}/delivery-session).
// Callers MUST mark the capability blocked and NEVER fall back to browser cookies or MCP tokens.
var ErrProjectSessionGrantUnsupported = errors.New("collab: panel does not support project-scoped renewable session issuance")

// ProjectSessionGrant holds a short-lived project-scoped renewable token issued
// directly from an authenticated native CollabPanel session.
type ProjectSessionGrant struct {
	Token     string `json:"token"`
	Kind      string `json:"kind"`
	ProjectID string `json:"projectId"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	TTLSec    int    `json:"ttlSec,omitempty"`
}

// IssueProjectSessionToken requests a short-lived, project-scoped renewable session token
// from POST /api/projects/{projectID}/delivery-session using ONLY this native client's
// sealed in-memory session and CSRF token (never browser cookies).
func (c *Client) IssueProjectSessionToken(ctx context.Context, projectID, deviceID string) (ProjectSessionGrant, error) {
	pid := strings.TrimSpace(projectID)
	dev := strings.TrimSpace(deviceID)
	if pid == "" {
		return ProjectSessionGrant{}, errors.New("collab: projectId is required to request project session token")
	}
	var out ProjectSessionGrant
	err := c.PostProjectJSON(ctx, pid, "delivery-session", map[string]any{
		"deviceId": dev,
		"kind":     "renewable_project",
	}, func(body io.Reader) error {
		return json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&out)
	})
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && (apiErr.Status == http.StatusNotFound || apiErr.Status == http.StatusMethodNotAllowed || apiErr.Status == http.StatusNotImplemented) {
			return ProjectSessionGrant{}, fmt.Errorf("%w (HTTP %d)", ErrProjectSessionGrantUnsupported, apiErr.Status)
		}
		return ProjectSessionGrant{}, err
	}
	out.Token = strings.TrimSpace(out.Token)
	if out.Token == "" {
		return ProjectSessionGrant{}, fmt.Errorf("%w: empty token returned", ErrProjectSessionGrantUnsupported)
	}
	if strings.HasPrefix(strings.ToLower(out.Token), "cpat_") {
		return ProjectSessionGrant{}, errors.New("collab: refusing MCP token returned as project session token")
	}
	if out.ProjectID != "" && out.ProjectID != pid {
		return ProjectSessionGrant{}, errors.New("collab: project session token projectId mismatch")
	}
	if out.Kind != "" && out.Kind != "renewable_project" {
		return ProjectSessionGrant{}, fmt.Errorf("collab: unexpected project session kind %q", out.Kind)
	}
	if out.TTLSec <= 0 {
		out.TTLSec = 3600
	}
	return out, nil
}

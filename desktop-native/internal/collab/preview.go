package collab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const previewContextHeader = "X-Preview-Context"

// Preview DTOs matching CollabPanel.Contracts/ProjectPreview.cs.

type ProjectPreviewRole struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

type StartProjectPreviewPayload struct {
	ProjectID string   `json:"projectId"`
	RoleKeys  []string `json:"roleKeys"`
}

type ProjectPreviewTarget struct {
	ProjectID string `json:"projectId"`
	ContextID string `json:"contextId"`
}

// ProjectPreviewEvents keeps Baseline without omitempty so nil serializes as explicit JSON null.
type ProjectPreviewEvents struct {
	ProjectID string             `json:"projectId"`
	ContextID string             `json:"contextId"`
	Baseline  *ProjectSyncCursor `json:"baseline"`
}

type ProjectPreviewTicket struct {
	ContextID string `json:"contextId"`
	ExpiresAt string `json:"expiresAt"`
	Token     string `json:"token"`
}

type ProjectPreviewCapability struct {
	Permission string `json:"permission"`
	Decision   string `json:"decision"` // Allowed | Denied | Indeterminate
}

type ProjectPreviewSummary struct {
	Roles        []ProjectPreviewRole       `json:"roles"`
	Capabilities []ProjectPreviewCapability `json:"capabilities"`
}

// PreviewOptions returns the roles the signed-in user currently holds and may preview for projectID.
func (c *Client) PreviewOptions(ctx context.Context, projectID string) ([]ProjectPreviewRole, error) {
	var out []ProjectPreviewRole
	err := c.getJSONCloseOn401(ctx, "api/preview/options?projectId="+url.QueryEscape(projectID), &out)
	if out == nil {
		out = []ProjectPreviewRole{}
	}
	return out, err
}

// StartPreview creates an isolated server-side read-only role preview context.
// The returned PreviewClient seals the X-Preview-Context token and exposes NO write,
// upload, file-download, association, MCP, Swarm, or Learning operations.
func (c *Client) StartPreview(ctx context.Context, projectID string, roleKeys []string) (*PreviewClient, error) {
	if projectID == "" || len(roleKeys) == 0 {
		return nil, errors.New("请选择至少一个要预览的角色。")
	}
	csrfToken, err := c.fetchCSRF(ctx)
	if err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return nil, err
	}
	payload := StartProjectPreviewPayload{
		ProjectID: projectID,
		RoleKeys:  roleKeys,
	}
	var ticket ProjectPreviewTicket
	if err := c.doJSON(ctx, http.MethodPost, "api/preview/start", payload, csrfToken, &ticket, false); err != nil {
		if IsUnauthorized(err) {
			c.Close()
		}
		return nil, err
	}
	exp, err := time.Parse(time.RFC3339Nano, ticket.ExpiresAt)
	if err != nil {
		exp, err = time.Parse(time.RFC3339, ticket.ExpiresAt)
		if err != nil {
			return nil, errors.New("预览票据过期时间无效。")
		}
	}
	pc := &PreviewClient{
		parent:    c,
		projectID: projectID,
		contextID: ticket.ContextID,
		expiresAt: exp,
	}
	if err := pc.token.Set(ticket.Token); err != nil {
		return nil, err
	}
	return pc, nil
}

// PreviewClient is a strictly read-only, token-isolated handle bound to one preview context.
type PreviewClient struct {
	parent    *Client
	projectID string
	contextID string
	expiresAt time.Time

	mu    sync.Mutex
	token SealedSecret
}

func (p *PreviewClient) ProjectID() string    { return p.projectID }
func (p *PreviewClient) ContextID() string    { return p.contextID }
func (p *PreviewClient) ExpiresAt() time.Time { return p.expiresAt }

func (p *PreviewClient) Forget() {
	p.mu.Lock()
	p.token.Wipe()
	p.mu.Unlock()
}

func (p *PreviewClient) previewQuery() url.Values {
	q := url.Values{}
	q.Set("projectId", p.projectID)
	q.Set("contextId", p.contextID)
	return q
}

func (p *PreviewClient) doPreview(ctx context.Context, method, rel string, body any, csrfToken, accept string, stream bool) (*http.Response, error) {
	p.mu.Lock()
	tok, ok := p.token.Get()
	p.mu.Unlock()
	if !ok {
		return nil, &APIError{Status: http.StatusNotFound, Code: "PREVIEW_UNAVAILABLE", Message: "预览上下文已结束或不可访问。"}
	}
	target := p.parent.base + strings.TrimPrefix(rel, "/")
	u := ParseURL(target)
	if u == nil || !strings.HasPrefix(u.String(), p.parent.base) {
		return nil, errors.New("拒绝向未配置的地址发送预览请求。")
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
	req.Header.Set("Accept", accept)
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set(previewContextHeader, tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method == http.MethodPost {
		req.Header.Set("Origin", p.parent.origin)
		if csrfToken != "" {
			req.Header.Set(csrfHeaderName, csrfToken)
		}
	}
	p.parent.mu.Lock()
	closed := p.parent.closed
	sessVal, hasSess := p.parent.session.Get()
	csrfVal, hasCsrf := p.parent.csrf.Get()
	p.parent.mu.Unlock()
	if closed {
		return nil, &APIError{Status: http.StatusUnauthorized, Code: "AUTH_REQUIRED", Message: "协作会话已关闭。"}
	}
	if hasSess {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessVal})
	}
	if hasCsrf {
		req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrfVal})
	}
	if p.parent.opts.OnRequest != nil {
		p.parent.opts.OnRequest(method, target, accept)
	}
	hc := p.parent.http
	if stream {
		hc = p.parent.streamHTTP
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	p.parent.captureCookies(resp)
	return resp, nil
}

func (p *PreviewClient) getPreviewJSON(ctx context.Context, rel string, out any) error {
	resp, err := p.doPreview(ctx, http.MethodGet, rel, nil, "", "application/json", false)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		p.parent.Close()
		p.Forget()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseAPIError(resp)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(out)
}

func (p *PreviewClient) Summary(ctx context.Context) (ProjectPreviewSummary, error) {
	var out ProjectPreviewSummary
	err := p.getPreviewJSON(ctx, "api/preview/read/permissions?"+p.previewQuery().Encode(), &out)
	if out.Roles == nil {
		out.Roles = []ProjectPreviewRole{}
	}
	if out.Capabilities == nil {
		out.Capabilities = []ProjectPreviewCapability{}
	}
	return out, err
}

func (p *PreviewClient) TaskDetail(ctx context.Context, nodeID string, before *Int64) (ProjectTaskDetail, error) {
	q := p.previewQuery()
	if before != nil {
		q.Set("before", strconv.FormatInt(int64(*before), 10))
	}
	rel := "api/preview/read/tasks/" + url.PathEscape(nodeID) + "?" + q.Encode()
	var out ProjectTaskDetail
	if err := p.getPreviewJSON(ctx, rel, &out); err != nil {
		return out, err
	}
	if out.ProjectID != p.projectID || out.Task.ID != nodeID {
		return ProjectTaskDetail{}, errors.New("预览任务详情与当前请求不一致。")
	}
	if out.History == nil {
		out.History = []TaskSubmissionView{}
	}
	if out.Validations == nil {
		out.Validations = []TaskValidationView{}
	}
	if out.CurrentAttachments == nil {
		out.CurrentAttachments = []AttachmentView{}
	}
	if out.CurrentPullRequests == nil {
		out.CurrentPullRequests = []SubmittedPullRequestView{}
	}
	return out, nil
}

// Snapshot returns (snap, true, nil) on 200, (zero, false, nil) on 204 (hidden/no baseline yet).
func (p *PreviewClient) Snapshot(ctx context.Context) (ProjectSnapshot, bool, error) {
	resp, err := p.doPreview(ctx, http.MethodGet, "api/preview/snapshot?"+p.previewQuery().Encode(), nil, "", "application/json", false)
	if err != nil {
		return ProjectSnapshot{}, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return ProjectSnapshot{}, false, nil
	}
	if resp.StatusCode == http.StatusUnauthorized {
		p.parent.Close()
		p.Forget()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ProjectSnapshot{}, false, parseAPIError(resp)
	}
	var out ProjectSnapshot
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&out); err != nil {
		return ProjectSnapshot{}, false, err
	}
	return out, true, nil
}

func (p *PreviewClient) End(ctx context.Context) error {
	p.mu.Lock()
	_, ok := p.token.Get()
	p.mu.Unlock()
	if !ok {
		return nil
	}
	csrfToken, err := p.parent.fetchCSRF(ctx)
	if err != nil {
		p.Forget()
		if IsUnauthorized(err) {
			p.parent.Close()
			return nil
		}
		return err
	}
	target := ProjectPreviewTarget{ProjectID: p.projectID, ContextID: p.contextID}
	resp, err := p.doPreview(ctx, http.MethodPost, "api/preview/end", target, csrfToken, "application/json", false)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		p.parent.Close()
		p.Forget()
		return nil
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		p.Forget()
		return nil
	}
	apiErr := parseAPIError(resp)
	if apiErr != nil {
		var ae *APIError
		if errors.As(apiErr, &ae) && ae.Code == "PREVIEW_UNAVAILABLE" {
			p.Forget()
			return nil
		}
	}
	return apiErr
}

// PreviewSync drives an isolated read-only POST /api/preview/events stream for a PreviewClient.
type PreviewSync struct {
	client *PreviewClient
	opts   ProjectSyncOptions

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	applied *AppliedProject
	state   ProjectSyncState
}

func NewPreviewSync(pc *PreviewClient, opts ProjectSyncOptions) *PreviewSync {
	return &PreviewSync{
		client: pc,
		opts:   opts,
		state:  ProjectSyncState{Phase: SyncIdle},
	}
}

func (s *PreviewSync) Start() {
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.cancel = cancel
	s.done = done
	s.mu.Unlock()
	s.setPhase(SyncLoading, false)
	go func() {
		defer close(done)
		s.run(ctx)
	}()
}

func (s *PreviewSync) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.setPhase(SyncIdle, true)
}

func (s *PreviewSync) run(ctx context.Context) {
	attempts := 0
	for ctx.Err() == nil {
		if time.Now().After(s.client.expiresAt) {
			s.client.Forget()
			s.setPhase(SyncRevoked, true)
			return
		}
		fault := s.step(ctx)
		if ctx.Err() != nil {
			return
		}
		switch fault.phase {
		case SyncRevoked:
			s.client.Forget()
			s.setPhase(SyncRevoked, true)
			return
		case SyncSessionExpired:
			s.client.Forget()
			s.client.parent.Close()
			s.setPhase(SyncSessionExpired, true)
			return
		case SyncHidden:
			continue
		case SyncResync:
			s.setPhase(SyncResync, true)
		case SyncIdle:
			// preview.available returned with no baseline yet -> re-fetch snapshot immediately.
			continue
		default:
			s.setPhase(SyncReconnecting, false)
		}
		delay := backoffDelay(attempts)
		attempts++
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *PreviewSync) step(ctx context.Context) syncFault {
	s.mu.Lock()
	applied := s.applied
	s.mu.Unlock()
	if applied == nil {
		snapCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		snap, hasSnap, err := s.client.Snapshot(snapCtx)
		cancel()
		if err != nil {
			return mapSyncError(err)
		}
		if hasSnap {
			if snap.ProjectID != s.client.projectID || snap.ContextID != s.client.contextID {
				return syncFault{phase: SyncResync}
			}
			next, err := FromSnapshot(snap)
			if err != nil {
				return syncFault{phase: SyncResync, err: err}
			}
			s.mu.Lock()
			s.applied = next
			applied = next
			s.mu.Unlock()
		}
	}

	var baseline *ProjectSyncCursor
	if applied != nil {
		cp := applied.Cursor
		baseline = &cp
	}

	connCtx, connCancel := context.WithCancel(ctx)
	defer connCancel()
	var watchMu sync.Mutex
	watchTimer := time.AfterFunc(35*time.Second, connCancel)
	defer func() {
		watchMu.Lock()
		watchTimer.Stop()
		watchMu.Unlock()
	}()
	renew := func() {
		watchMu.Lock()
		watchTimer.Reset(35 * time.Second)
		watchMu.Unlock()
	}

	csrfCtx, csrfCancel := context.WithTimeout(connCtx, 10*time.Second)
	csrfToken, err := s.client.parent.fetchCSRF(csrfCtx)
	csrfCancel()
	if err != nil {
		return mapSyncError(err)
	}
	reqBody := ProjectPreviewEvents{
		ProjectID: s.client.projectID,
		ContextID: s.client.contextID,
		Baseline:  baseline,
	}
	resp, err := s.client.doPreview(connCtx, http.MethodPost, "api/preview/events", reqBody, csrfToken, "text/event-stream", true)
	if err != nil {
		if ctx.Err() != nil {
			return syncFault{phase: SyncIdle}
		}
		return syncFault{phase: SyncReconnecting, err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return syncFault{phase: SyncSessionExpired}
	}
	if resp.StatusCode == http.StatusNotFound {
		return syncFault{phase: SyncRevoked}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return mapSyncError(parseAPIError(resp))
	}
	ct := strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0]
	if strings.TrimSpace(ct) != "text/event-stream" {
		return syncFault{phase: SyncResync}
	}

	showCurrent := func() error {
		s.mu.Lock()
		cur := s.applied
		s.mu.Unlock()
		if cur == nil {
			return syncFault{phase: SyncHidden}
		}
		exp, ok := parseTimeRFC3339(cur.Cursor.ValidUntil)
		if !ok {
			return syncFault{phase: SyncResync}
		}
		if time.Until(exp) <= 0 {
			s.setPhase(SyncReconnecting, false)
			return nil
		}
		s.setPhase(SyncLive, false)
		return nil
	}

	err = ReadSSE(connCtx, resp.Body, MaxFrameBytes, renew, func(frame SSEFrame) error {
		if connCtx.Err() != nil {
			return connCtx.Err()
		}
		switch frame.Event {
		case "sync.batch":
			var batch ProjectSyncBatch
			if err := json.Unmarshal([]byte(frame.Data), &batch); err != nil {
				return syncFault{phase: SyncResync, err: err}
			}
			s.mu.Lock()
			cur := s.applied
			s.mu.Unlock()
			next, changed, err := ApplyProjectBatch(cur, batch)
			if err != nil {
				return syncFault{phase: SyncResync, err: err}
			}
			if changed && s.opts.OnClearAuthorized != nil {
				proj := next.Projection
				s.opts.OnClearAuthorized(&proj, SyncLive)
			}
			s.mu.Lock()
			s.applied = next
			s.mu.Unlock()
			return showCurrent()
		case "sync.ready":
			if frame.Data != "{}" {
				return syncFault{phase: SyncResync}
			}
			s.mu.Lock()
			has := s.applied != nil
			s.mu.Unlock()
			if !has {
				s.setPhase(SyncHidden, true)
				return nil
			}
			return showCurrent()
		case "preview.hidden":
			if frame.Data != "{}" {
				return syncFault{phase: SyncResync}
			}
			s.setPhase(SyncHidden, true)
			return nil
		case "preview.available":
			if frame.Data != "{}" {
				return syncFault{phase: SyncResync}
			}
			s.mu.Lock()
			has := s.applied != nil
			s.mu.Unlock()
			if has {
				return syncFault{phase: SyncResync}
			}
			// Signal run() loop to fetch the newly available baseline snapshot immediately.
			return syncFault{phase: SyncIdle}
		case "view.revoked":
			return syncFault{phase: SyncRevoked}
		case "session.expired":
			return syncFault{phase: SyncSessionExpired}
		default:
			return syncFault{phase: SyncResync}
		}
	})
	if err == nil || errors.Is(err, context.Canceled) {
		return syncFault{phase: SyncReconnecting, err: err}
	}
	if errors.Is(err, ErrSSEProtocol) {
		return syncFault{phase: SyncResync, err: err}
	}
	var fault syncFault
	if errors.As(err, &fault) {
		return fault
	}
	return syncFault{phase: SyncReconnecting, err: err}
}

func (s *PreviewSync) setPhase(phase SyncPhase, clear bool) {
	s.mu.Lock()
	if clear {
		s.applied = nil
	}
	state := ProjectSyncState{Phase: phase}
	if phase == SyncLive && s.applied != nil {
		proj := s.applied.Projection
		state.Projection = &proj
	}
	s.state = state
	s.mu.Unlock()
	if clear && s.opts.OnClearAuthorized != nil {
		s.opts.OnClearAuthorized(nil, phase)
	}
	if s.opts.OnChange != nil {
		s.opts.OnChange(state)
	}
}

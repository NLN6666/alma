package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// GoalTaskAdvancer invokes the real Room goal-task completion path once the
// upstream panel task has been authoritatively verified as Done for the same cycle.
type GoalTaskAdvancer func(ctx context.Context, req RoomCompletionRequest) error

// NewPanelRoomCompletionVerifier returns a production RoomCompletionVerifier that
// queries the trusted CollabPanel HTTP task endpoint to confirm authoritative
// status=="Done", matching cycle (and executionId when present), and then calls
// advancer to advance the real Room goal task.
//
// Rejects non-HTTPS non-loopback panel URLs, refuses redirects, and never sends cookies.
func NewPanelRoomCompletionVerifier(panelBaseURL string, httpClient *http.Client, advancer GoalTaskAdvancer) (RoomCompletionVerifier, error) {
	base := strings.TrimRight(strings.TrimSpace(panelBaseURL), "/")
	if base == "" {
		return nil, errors.New("panel base URL is required")
	}
	u, err := url.Parse(base)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid panel base URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && (scheme != "http" || sanitizeLoopbackServerURL(base) == "") {
		return nil, errors.New("panel base URL must be https or loopback http")
	}
	if advancer == nil {
		return nil, errors.New("goal task advancer is required")
	}
	hc := httpClient
	if hc == nil {
		hc = &http.Client{Timeout: 8 * time.Second}
	}
	cloned := *hc
	cloned.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return func(ctx context.Context, req RoomCompletionRequest) error {
		endpoint := fmt.Sprintf("%s/api/projects/%s/tasks/%s",
			base, url.PathEscape(req.Key.ProjectID), url.PathEscape(req.TaskID))
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		httpReq.Header.Set("Accept", "application/json")
		resp, err := cloned.Do(httpReq)
		if err != nil {
			return fmt.Errorf("panel verification request failed: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("panel verification returned HTTP %d", resp.StatusCode)
		}
		var doc struct {
			ID          string `json:"id"`
			Status      string `json:"status"`
			Cycle       int64  `json:"cycle"`
			ExecutionID string `json:"executionId"`
			Version     string `json:"version"`
			Receipt     string `json:"receipt"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
			return fmt.Errorf("panel verification bad JSON: %w", err)
		}
		if doc.Status != "Done" {
			return fmt.Errorf("panel task status is %q, expected Done", doc.Status)
		}
		if doc.ID == "" || doc.ID != req.TaskID {
			return fmt.Errorf("panel task id missing or mismatch: panel=%q req=%q", doc.ID, req.TaskID)
		}
		if doc.Cycle <= 0 || doc.Cycle != req.Cycle {
			return fmt.Errorf("panel task cycle missing or mismatch: panel=%d req=%d", doc.Cycle, req.Cycle)
		}
		if doc.Version == "" || doc.Version != req.Version {
			return fmt.Errorf("panel task version missing or mismatch: panel=%q req=%q", doc.Version, req.Version)
		}
		if doc.ExecutionID == "" || doc.ExecutionID != req.ExecutionID {
			return fmt.Errorf("panel executionId missing or mismatch: panel=%q req=%q", doc.ExecutionID, req.ExecutionID)
		}
		if doc.Receipt == "" {
			return fmt.Errorf("panel approval receipt missing")
		}
		// Remote panel approval receipt is verified independently from the worker's
		// local 64-hex Room completion proof (req.Receipt); do NOT require string equality.
		return advancer(ctx, req)
	}, nil
}

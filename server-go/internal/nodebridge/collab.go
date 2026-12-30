package nodebridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/paneltools"
)

const collabReviewPath = "/__alma_go/collab/review"

var (
	errCollabReview  = errors.New("nodebridge: Advisor review failed")
	collabReviewHTTP = &http.Client{
		Transport:     turnHTTP.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

// CollabReview sends only the host-authorized evidence and selected model to
// the private Node bridge. Never return upstream bodies or transport errors.
func (c *Client) CollabReview(ctx context.Context, model, evidence string) (string, error) {
	if ctx.Err() != nil || c.Secret == "" || model == "" || !paneltools.ValidReviewEvidence(evidence) {
		return "", errCollabReview
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	addr := c.addrFor(httpx.WithDeferWhy(ctx, "collab Advisor review"))
	if addr == "" || ctx.Err() != nil {
		return "", errCollabReview
	}
	payload, err := json.Marshal(map[string]string{"model": model, "evidence": evidence})
	if err != nil {
		return "", errCollabReview
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+collabReviewPath, bytes.NewReader(payload))
	if err != nil {
		return "", errCollabReview
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(SecretHeader, c.Secret)
	resp, err := collabReviewHTTP.Do(req)
	if err != nil {
		return "", errCollabReview
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errCollabReview
	}
	// Each byte of the decoded report can take at most six in JSON.
	const maxResponse = 6*paneltools.ReviewReportLimit + 128
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	var answer struct{ Report string }
	if err != nil || len(raw) > maxResponse || !utf8.Valid(raw) || json.Unmarshal(raw, &answer) != nil || !paneltools.ValidReviewReport(answer.Report) || ctx.Err() != nil {
		return "", errCollabReview
	}
	return answer.Report, nil
}

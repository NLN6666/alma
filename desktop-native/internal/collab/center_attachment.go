package collab

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
)

// DownloadCenterAttachment uses the authenticated task-file endpoint. Its
// response supplies the name; a reference's display title is never authority.
func (c *Client) DownloadCenterAttachment(ctx context.Context, projectID, fileID string) (string, []byte, error) {
	rel := "api/files/" + url.PathEscape(fileID) + "/content?projectId=" + url.QueryEscape(projectID)
	resp, err := c.doRaw(ctx, http.MethodGet, rel, nil, "")
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		c.Close()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil, parseAPIError(resp)
	}
	_, disposition, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if err != nil || disposition["filename"] == "" || resp.ContentLength > maxAttachmentBytes {
		return "", nil, errors.New("invalid attachment metadata")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAttachmentBytes+1))
	if err != nil {
		return "", nil, err
	}
	if len(data) > maxAttachmentBytes || resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength {
		return "", nil, errors.New("invalid attachment length")
	}
	return disposition["filename"], data, nil
}

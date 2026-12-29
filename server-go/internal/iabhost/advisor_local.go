package iabhost

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/yetone/alma/server-go/ai/openai"
)

const reviewInstance = "alma-g3-2c4a93798"
const localURL = "http://127.0.0.1:1234/v1/chat/completions"

//go:embed review-format.json
var reviewFormat json.RawMessage

func localModelAllowed(id string) bool {
	return id == reviewInstance && os.Getenv("ALMA_G3_ROOT") != ""
}

func localFetch(req *http.Request) (*http.Response, error) {
	denied := errors.New("SCOPE_DENIED")
	var payload map[string]any
	if req.URL.String() != localURL || json.NewDecoder(req.Body).Decode(&payload) != nil || payload["stream"] == true || !localModelAllowed(fmt.Sprint(payload["model"])) {
		return nil, denied
	}
	payload["reasoning_effort"] = "none"
	payload["temperature"] = 0
	payload["parallel_tool_calls"] = false
	if tools, _ := payload["tools"].([]any); len(tools) == 0 {
		payload["response_format"] = reviewFormat
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, denied
	}
	if os.Getenv("ALMA_G3_TRACE") == "synthetic" {
		fmt.Println("G3_INPUT", string(raw))
	}
	r, err := http.NewRequestWithContext(req.Context(), "POST", localURL, bytes.NewReader(raw))
	if err != nil {
		return nil, denied
	}
	r.Header.Set("Content-Type", "application/json")
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	var answer struct{ Model string }
	if err != nil || resp.StatusCode != 200 || json.Unmarshal(b, &answer) != nil || answer.Model != reviewInstance {
		return nil, denied
	}
	resp.Body = io.NopCloser(bytes.NewReader(b))
	return resp, nil
}

func (h *Hub) RunLocalReview(ctx context.Context, body any, valid func() bool) any {
	var handoff struct{ Ticket string }
	raw, err := json.Marshal(body)
	if err != nil || json.Unmarshal(raw, &handoff) != nil || handoff.Ticket == "" || !localModelAllowed(reviewInstance) {
		return "SCOPE_DENIED"
	}
	model := openai.NewChatModel(reviewInstance, openai.Config{Provider: "alma.local", URL: func(string, string) string { return localURL }, Fetch: localFetch})
	report, err := h.reviewEvidence(ctx, handoff.Ticket, model, valid)
	if err != nil {
		if err.Error() == "STALE_CONTEXT" {
			return "STALE_CONTEXT"
		}
		return "SCOPE_DENIED"
	}
	return report
}

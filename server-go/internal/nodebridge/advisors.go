package nodebridge

import (
	"context"
	"encoding/json"
)

// TurnAdvisorInput contains only the current human input, not prompt context.
type TurnAdvisorInput struct {
	Question string `json:"question"`
	Source   string `json:"source,omitempty"`
}

const AdvisorQuestionBytes = 16_384

type AdvisorReviewRequest struct {
	ThreadID string `json:"threadId"`
	BotID    string `json:"botId,omitempty"`
	TurnAdvisorInput
	Answer      string        `json:"answer"`
	ACP         bool          `json:"acp,omitempty"`
	ToolSession string        `json:"toolSession,omitempty"`
	Tools       []AdvisorTool `json:"tools,omitempty"`
}

type AdvisorTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func (c *Client) AdvisorReview(ctx context.Context, req AdvisorReviewRequest) (string, error) {
	var out struct {
		Advice string `json:"advice"`
	}
	err := c.callJSON(ctx, "/__alma_go/advisors/review", req, &out)
	return out.Advice, err
}

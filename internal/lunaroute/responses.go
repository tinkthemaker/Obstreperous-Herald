package lunaroute

import (
	"context"
	"encoding/json"
	"strings"
)

type responsesRequest struct {
	Model        string `json:"model"`
	Instructions string `json:"instructions"`
	Input        string `json:"input"`
}

type responseContentPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type responseOutputItem struct {
	Type    string                `json:"type"`
	Content []responseContentPart `json:"content"`
}

type responsesResponse struct {
	Output []responseOutputItem `json:"output"`
}

// GenerateJSON asks a full LLM for JSON and decodes the text content of its
// message output into out. A single surrounding Markdown code fence is
// stripped before decoding. When out is nil, GenerateJSON only checks that the
// payload is valid JSON.
func (c *Client) GenerateJSON(ctx context.Context, model, instructions, input string, out any) error {
	body, err := c.do(ctx, "/responses", responsesRequest{
		Model:        model,
		Instructions: instructions,
		Input:        input,
	})
	if err != nil {
		return err
	}

	var resp responsesResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return c.errorf("decode /responses response: %w", err)
	}

	var text strings.Builder
	for _, item := range resp.Output {
		if item.Type != "message" {
			continue
		}
		for _, part := range item.Content {
			if part.Text != "" {
				text.WriteString(part.Text)
			}
		}
	}

	return c.decodeModelJSON(text.String(), out)
}

// decodeModelJSON decodes the JSON in a model's reply into out, ignoring one
// surrounding Markdown code fence. A nil out only checks validity.
func (c *Client) decodeModelJSON(text string, out any) error {
	payload := []byte(stripJSONFence(strings.TrimSpace(text)))
	if out == nil {
		if !json.Valid(payload) {
			return c.errorf("model response is not valid JSON")
		}
		return nil
	}
	if err := json.Unmarshal(payload, out); err != nil {
		return c.errorf("decode model JSON: %w", err)
	}
	return nil
}

// stripJSONFence removes one surrounding ```json or ``` fence when the whole
// value is fenced.
func stripJSONFence(value string) string {
	if !strings.HasPrefix(value, "```") || !strings.HasSuffix(value, "```") || len(value) <= 6 {
		return value
	}
	inner := value[3 : len(value)-3]
	if newline := strings.IndexByte(inner, '\n'); newline >= 0 {
		language := strings.TrimSpace(inner[:newline])
		if language == "" || language == "json" {
			inner = inner[newline+1:]
		}
	}
	return strings.TrimSpace(inner)
}

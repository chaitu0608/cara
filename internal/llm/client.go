package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	DefaultBaseURL = "https://gateway.respan.ai/v1"
	Model          = "deepseek/deepseek-flash"

	apiKeyEnv = "RESPAN_API_KEY"

	// Replies are not streamed, so this must cover a whole generation.
	requestTimeout = 10 * time.Minute

	maxErrorBody = 1000 // bytes of an error reply to keep
)

// Client sends chat completion requests to one gateway.
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

// NewClient returns a client for baseURL, using the key in RESPAN_API_KEY.
func NewClient(baseURL string) (*Client, error) {
	key := strings.TrimSpace(os.Getenv(apiKeyEnv))
	if key == "" {
		return nil, errors.New(apiKeyEnv + " is not set")
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  key,
		http: &http.Client{
			Timeout: requestTimeout,
			// The key and conversation must only ever go to baseURL, so a
			// redirect is returned as an error instead of being followed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Chat sends one request and returns the reply. It never retries: a failed
// request may still have been billed, so that decision belongs to the caller.
// Any status other than 200 is returned as an *APIError.
func (c *Client) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	req.Model = Model
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)

	httpResp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	defer httpResp.Body.Close()
	logID := httpResp.Header.Get("X-Respan-Log-Id")
	data, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response (log id %q): %w", logID, err)
	}
	if httpResp.StatusCode != http.StatusOK {
		return nil, &APIError{StatusCode: httpResp.StatusCode, Message: c.errorText(data), LogID: logID}
	}
	resp, err := parseResponse(data)
	if err != nil {
		return nil, fmt.Errorf("parse response (log id %q): %w", logID, err)
	}
	resp.LogID = logID
	return resp, nil
}

// errorText prepares an error body for display. The key is removed before
// shortening, because shortening first could leave part of it behind.
func (c *Client) errorText(body []byte) string {
	text := strings.ReplaceAll(string(body), c.apiKey, "[REDACTED]")
	if len(text) > maxErrorBody {
		text = text[:maxErrorBody] + "..."
	}
	return text
}

func parseResponse(data []byte) (*ChatResponse, error) {
	var wire struct {
		Choices []struct {
			Message      Message `json:"message"`
			FinishReason string  `json:"finish_reason"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, err
	}
	if len(wire.Choices) == 0 {
		return nil, errors.New("reply has no choices")
	}
	var usage *Usage
	if len(wire.Usage) > 0 {
		if err := json.Unmarshal(wire.Usage, &usage); err != nil {
			return nil, fmt.Errorf("usage: %w", err)
		}
	}
	return &ChatResponse{
		Message:      wire.Choices[0].Message,
		FinishReason: wire.Choices[0].FinishReason,
		Usage:        usage,
		RawUsage:     wire.Usage,
	}, nil
}

// APIError is a reply with a status other than 200.
type APIError struct {
	StatusCode int
	Message    string // start of the response body, with the API key removed
	LogID      string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("gateway returned HTTP %d (log id %q): %s", e.StatusCode, e.LogID, e.Message)
}

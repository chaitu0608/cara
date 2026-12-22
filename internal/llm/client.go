package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	apiKeyEnv = "RESPAN_API_KEY"

	// Replies are not streamed, so this must cover a whole generation.
	requestTimeout = 10 * time.Minute

	maxErrorBody = 1000 // bytes of an error reply to keep
)

// Endpoint is an address the API key may be sent to, and the name DeepSeek
// Flash has there.
type Endpoint struct {
	BaseURL string
	Model   string
}

// Endpoints are the only two addresses approved for the Respan key.
var Endpoints = map[string]Endpoint{
	"gateway":     {BaseURL: "https://gateway.respan.ai/v1", Model: "deepseek/deepseek-flash"},
	"passthrough": {BaseURL: "https://api.respan.ai/api/deepseek/v1", Model: "deepseek-flash"},
}

// Client sends chat completion requests to one endpoint.
type Client struct {
	endpoint Endpoint
	apiKey   string
	http     *http.Client
}

// NewClient returns a client for endpoint, using the key in RESPAN_API_KEY.
func NewClient(endpoint Endpoint) (*Client, error) {
	key := strings.TrimSpace(os.Getenv(apiKeyEnv))
	if key == "" {
		return nil, errors.New(apiKeyEnv + " is not set")
	}
	return &Client{
		endpoint: endpoint,
		apiKey:   key,
		http: &http.Client{
			Timeout: requestTimeout,
			// The key and conversation must only ever go to the endpoint, so a
			// redirect is returned as an error instead of being followed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Encode returns the body to pass to Send. It is a separate step so that the
// caller can price the exact bytes before paying to send them.
func (c *Client) Encode(req ChatRequest) ([]byte, error) {
	if req.MaxTokens <= 0 {
		return nil, errors.New("request has no output token limit")
	}
	req.Model = c.endpoint.Model
	return json.Marshal(req)
}

// Send makes one request and returns the reply. It never retries, because a
// failed request may still have been billed; see MayBeBilled. A reply with
// usage but no usable message is returned together with an error.
func (c *Client) Send(ctx context.Context, body []byte) (*ChatResponse, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint.BaseURL+"/chat/completions", bytes.NewReader(body))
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
		seconds, _ := strconv.Atoi(httpResp.Header.Get("Retry-After"))
		return nil, &APIError{StatusCode: httpResp.StatusCode, Message: c.errorText(data), LogID: logID,
			RetryAfter: time.Duration(seconds) * time.Second}
	}
	resp, err := parseResponse(data)
	resp.LogID = logID
	if err != nil {
		return resp, fmt.Errorf("parse response (log id %q): %w", logID, err)
	}
	return resp, nil
}

// errorText prepares an error body for display. The key is removed before
// shortening, because shortening first could leave part of it behind.
func (c *Client) errorText(body []byte) string {
	text := c.Redact(string(body))
	if len(text) > maxErrorBody {
		text = text[:maxErrorBody] + "..."
	}
	return text
}

// Redact removes the API key from text that will be shown, logged or sent.
func (c *Client) Redact(s string) string { return strings.ReplaceAll(s, c.apiKey, "[REDACTED]") }

// parseResponse reads usage before the message, so that a reply with a broken
// message still reports what it cost.
func parseResponse(data []byte) (*ChatResponse, error) {
	resp := &ChatResponse{}
	var wire struct {
		Choices json.RawMessage `json:"choices"`
		Usage   json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return resp, err
	}
	resp.RawUsage = wire.Usage
	// A count that is missing must not be read as zero.
	var counts struct {
		Prompt     *int `json:"prompt_tokens"`
		Completion *int `json:"completion_tokens"`
	}
	if json.Unmarshal(wire.Usage, &counts) != nil || counts.Prompt == nil || counts.Completion == nil ||
		json.Unmarshal(wire.Usage, &resp.Usage) != nil {
		resp.Usage = nil // RawUsage has the evidence
	}

	var choices []struct {
		Message      Message `json:"message"`
		FinishReason string  `json:"finish_reason"`
	}
	if err := json.Unmarshal(wire.Choices, &choices); err != nil {
		return resp, fmt.Errorf("choices: %w", err)
	}
	if len(choices) == 0 {
		return resp, errors.New("reply has no choices")
	}
	resp.Message, resp.FinishReason = choices[0].Message, choices[0].FinishReason
	if resp.FinishReason == "insufficient_system_resource" {
		return resp, errors.New("DeepSeek ran out of capacity in the middle of the reply")
	}
	return resp, nil
}

// MayBeBilled reports whether a failed Send could still have cost money. It is
// false only when the request never left this machine or was refused with a 3xx
// or 4xx status. A 5xx can arrive after the model has already done the work.
func MayBeBilled(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode >= 500 || apiErr.StatusCode < 300 || apiErr.StatusCode == http.StatusRequestTimeout
	}
	var opErr *net.OpError
	return !(errors.As(err, &opErr) && opErr.Op == "dial")
}

// APIError is a reply with a status other than 200.
type APIError struct {
	StatusCode int
	Message    string // start of the response body, with the API key removed
	LogID      string
	RetryAfter time.Duration // how long the gateway asked to wait, or 0
}

func (e *APIError) Error() string {
	return fmt.Sprintf("gateway returned HTTP %d (log id %q): %s", e.StatusCode, e.LogID, e.Message)
}

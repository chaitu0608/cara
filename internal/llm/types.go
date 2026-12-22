// Package llm is a small client for DeepSeek Flash through the Respan gateway.
package llm

import "encoding/json"

// Message is one entry in the conversation. Replies are decoded into it and
// sent back in later requests, so optional text fields are pointers: nil means
// the model gave no text, which is not the same as an empty string.
type Message struct {
	Role    string  `json:"role"`
	Content *string `json:"content"` // null when an assistant turn only calls tools
	// DeepSeek requires earlier reasoning to be sent back when tools are in use.
	ReasoningContent *string    `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"` // set on "tool" messages only
}

// ToolCall is the model asking for one tool to be run.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

type FunctionCall struct {
	Name string `json:"name"`
	// Arguments is JSON inside a string. The model writes it, so it may be invalid.
	Arguments string `json:"arguments"`
}

// Tool describes one tool the model may call.
type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

type ToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"` // JSON Schema
}

// ChatRequest is the request body. Encode sets Model.
type ChatRequest struct {
	Model     string    `json:"model"`
	MaxTokens int       `json:"max_tokens"` // required: it bounds what a request can cost
	Tools     []Tool    `json:"tools,omitempty"`
	Messages  []Message `json:"messages"`
}

// ChatResponse is the useful part of one reply.
type ChatResponse struct {
	Message      Message
	FinishReason string
	Usage        *Usage          // nil when the reply had no readable usage
	RawUsage     json.RawMessage // the usage object exactly as received
	LogID        string          // X-Respan-Log-Id, or "" when the gateway did not send it
}

// Usage is the token count for one request. The cache fields are pointers so
// that nil (not reported) can never be mistaken for a reported zero.
type Usage struct {
	PromptTokens     int  `json:"prompt_tokens"`
	CompletionTokens int  `json:"completion_tokens"`
	CacheHitTokens   *int `json:"prompt_cache_hit_tokens"`
	CacheMissTokens  *int `json:"prompt_cache_miss_tokens"`
}

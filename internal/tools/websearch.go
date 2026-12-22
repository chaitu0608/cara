package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Respan documents no web search for DeepSeek models, and DeepSeek's own search
// API needs a DeepSeek key. Exa's public MCP endpoint is free and takes no key,
// so web_search costs nothing and sends no credentials, only the query.
const exaURL = "https://mcp.exa.ai/mcp"

const searchTimeout = 25 * time.Second

var webSearchSpec = spec{
	name:        "web_search",
	description: "Search the web. Returns up to 3 pages with title, URL and relevant excerpts. Use it for library docs or CLI flags you are unsure of.",
	params:      `{"type":"object","properties":{"query":{"type":"string","description":"Search query"}},"required":["query"]}`,
	run:         runWebSearch,
}

func runWebSearch(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a struct {
		Query string `json:"query"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Query) == "" {
		return "", errors.New("query is empty")
	}
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()

	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{
			"name":      "web_search_exa",
			"arguments": map[string]any{"query": a.Query, "numResults": 3},
		},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, env.SearchURL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("web search: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("web search: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("web search: HTTP %d", resp.StatusCode)
	}
	return parseSearchReply(data)
}

// parseSearchReply reads an MCP tool result, sent either as plain JSON or as
// one server-sent event whose "data:" line holds the JSON.
func parseSearchReply(data []byte) (string, error) {
	for _, line := range bytes.Split(data, []byte("\n")) {
		if event, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = event
			break
		}
	}
	var reply struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return "", fmt.Errorf("web search reply: %w", err)
	}
	if reply.Error != nil {
		return "", fmt.Errorf("web search: %s", reply.Error.Message)
	}
	var text strings.Builder
	for _, c := range reply.Result.Content {
		text.WriteString(c.Text)
	}
	if reply.Result.IsError {
		return "", fmt.Errorf("web search: %s", text.String())
	}
	if text.Len() == 0 {
		return "no results", nil
	}
	return text.String(), nil
}

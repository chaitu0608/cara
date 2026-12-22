package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chaitu0608/cara/internal/llm"
)

const testKey = "test-key-not-real"

// newTestClient returns a client that talks to a local server run by handler.
func newTestClient(t *testing.T, handler http.HandlerFunc) *llm.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	t.Setenv("RESPAN_API_KEY", testKey)
	c, err := llm.NewClient(llm.Endpoint{BaseURL: srv.URL + "/v1", Model: "deepseek/deepseek-flash"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// reply returns a handler that always answers 200 with body.
func reply(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }
}

func userRequest(text string) llm.ChatRequest {
	return llm.ChatRequest{MaxTokens: 100, Messages: []llm.Message{{Role: "user", Content: &text}}}
}

func chat(ctx context.Context, c *llm.Client, req llm.ChatRequest) (*llm.ChatResponse, error) {
	body, err := c.Encode(req)
	if err != nil {
		return nil, err
	}
	return c.Send(ctx, body)
}

func TestChatSendsRequestAndParsesReply(t *testing.T) {
	var path, auth string
	var body map[string]any
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.Method+" "+r.URL.Path, r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.Header().Set("X-Respan-Log-Id", "log-123")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":12,"completion_tokens":9}}`)
	})

	resp, err := chat(context.Background(), c, userRequest("hi"))
	if err != nil {
		t.Fatal(err)
	}

	if path != "POST /v1/chat/completions" {
		t.Errorf("request = %q", path)
	}
	if auth != "Bearer "+testKey {
		t.Errorf("Authorization = %q", auth)
	}
	if body["model"] != "deepseek/deepseek-flash" || body["max_tokens"] != 100.0 {
		t.Errorf("model = %v, max_tokens = %v", body["model"], body["max_tokens"])
	}
	if resp.Message.Content == nil || *resp.Message.Content != "hello" || resp.FinishReason != "stop" {
		t.Errorf("reply = %+v", resp)
	}
	if resp.LogID != "log-123" {
		t.Errorf("LogID = %q", resp.LogID)
	}
}

func TestNewClientRequiresAPIKey(t *testing.T) {
	t.Setenv("RESPAN_API_KEY", "")
	if _, err := llm.NewClient(llm.Endpoints["gateway"]); err == nil {
		t.Fatal("want an error when RESPAN_API_KEY is empty")
	}
}

// The assistant message must survive being received and sent back unchanged:
// DeepSeek needs its reasoning and call IDs, and a changed message would also
// break the cached prefix.
func TestToolCallMessageRoundTrips(t *testing.T) {
	const assistant = `{"role":"assistant","content":null,"reasoning_content":"I should look first.",` +
		`"tool_calls":[{"id":"call_1","type":"function","function":{"name":"read","arguments":"{\"path\": \"a.txt\"}"}},` +
		`{"id":"call_2","type":"function","function":{"name":"ls","arguments":"{}"}}]}`

	var sent struct {
		Messages []json.RawMessage `json:"messages"`
		Tools    []json.RawMessage `json:"tools"`
	}
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Error(err)
		}
		io.WriteString(w, `{"choices":[{"message":`+assistant+`,"finish_reason":"tool_calls"}]}`)
	})
	req := userRequest("read a.txt")
	req.Tools = []llm.Tool{{Type: "function", Function: llm.ToolFunction{
		Name: "read", Description: "Read a file.", Parameters: json.RawMessage(`{"type":"object"}`),
	}}}

	resp, err := chat(context.Background(), c, req)
	if err != nil {
		t.Fatal(err)
	}
	calls := resp.Message.ToolCalls
	if resp.FinishReason != "tool_calls" || len(calls) != 2 {
		t.Fatalf("reply = %+v", resp)
	}
	if calls[0].ID != "call_1" || calls[0].Function.Name != "read" || calls[0].Function.Arguments != `{"path": "a.txt"}` {
		t.Errorf("first call = %+v", calls[0])
	}

	contents, listing := "file contents", "a.txt"
	req.Messages = append(req.Messages, resp.Message,
		llm.Message{Role: "tool", Content: &contents, ToolCallID: "call_1"},
		llm.Message{Role: "tool", Content: &listing, ToolCallID: "call_2"})
	if _, err := chat(context.Background(), c, req); err != nil {
		t.Fatal(err)
	}
	if got := string(sent.Messages[1]); got != assistant {
		t.Errorf("assistant message changed:\n got %s\nwant %s", got, assistant)
	}
	for i, want := range []string{
		`{"role":"tool","content":"file contents","tool_call_id":"call_1"}`,
		`{"role":"tool","content":"a.txt","tool_call_id":"call_2"}`,
	} {
		if got := string(sent.Messages[2+i]); got != want {
			t.Errorf("tool message = %s, want %s", got, want)
		}
	}
	if got, want := string(sent.Tools[0]), `{"type":"function","function":{"name":"read","description":"Read a file.","parameters":{"type":"object"}}}`; got != want {
		t.Errorf("tool definition = %s, want %s", got, want)
	}
}

func TestUsageDistinguishesZeroFromMissing(t *testing.T) {
	zero, hit, miss := 0, 900, 100
	tests := []struct {
		name  string
		usage string // the "usage" member of the reply, or "" to leave it out
		want  *llm.Usage
	}{
		{
			name:  "hits and misses",
			usage: `{"prompt_tokens":1000,"completion_tokens":20,"prompt_cache_hit_tokens":900,"prompt_cache_miss_tokens":100}`,
			want:  &llm.Usage{PromptTokens: 1000, CompletionTokens: 20, CacheHitTokens: &hit, CacheMissTokens: &miss},
		},
		{
			name:  "explicit zero hits",
			usage: `{"prompt_tokens":100,"completion_tokens":20,"prompt_cache_hit_tokens":0,"prompt_cache_miss_tokens":100}`,
			want:  &llm.Usage{PromptTokens: 100, CompletionTokens: 20, CacheHitTokens: &zero, CacheMissTokens: &miss},
		},
		{
			name:  "cache fields missing",
			usage: `{"prompt_tokens":100,  "completion_tokens":20, "extra":{"kept":true}}`,
			want:  &llm.Usage{PromptTokens: 100, CompletionTokens: 20},
		},
		{name: "usage missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"choices":[{"message":{"role":"assistant","content":"ok"}}]`
			if tt.usage != "" {
				body += `,"usage":` + tt.usage
			}
			resp, err := chat(context.Background(), newTestClient(t, reply(body+"}")), userRequest("hi"))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(resp.Usage, tt.want) {
				t.Errorf("Usage = %+v, want %+v", resp.Usage, tt.want)
			}
			if string(resp.RawUsage) != tt.usage {
				t.Errorf("RawUsage = %s, want %s", resp.RawUsage, tt.usage)
			}
		})
	}
}

func TestHTTPErrors(t *testing.T) {
	for _, status := range []int{401, 429, 500} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			requests := 0
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				requests++
				w.Header().Set("X-Respan-Log-Id", "log-err")
				w.WriteHeader(status)
				io.WriteString(w, "gateway says no to "+testKey)
			})
			_, err := chat(context.Background(), c, userRequest("hi"))

			var apiErr *llm.APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("err = %v, want an *APIError", err)
			}
			if apiErr.StatusCode != status || apiErr.LogID != "log-err" || !strings.Contains(apiErr.Message, "gateway says no") {
				t.Errorf("APIError = %+v", apiErr)
			}
			if strings.Contains(err.Error(), testKey) {
				t.Errorf("error leaks the API key: %v", err)
			}
			if requests != 1 {
				t.Errorf("sent %d requests, want 1: a retry could be billed twice", requests)
			}
		})
	}
}

// Shortening the body before removing the key could cut the key in half and
// leave the first part visible.
func TestLongErrorBodyDoesNotLeakPartOfKey(t *testing.T) {
	for padding := 900; padding <= 1100; padding++ {
		body := strings.Repeat("x", padding) + testKey + strings.Repeat("x", 5000)
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, body)
		})
		_, err := chat(context.Background(), c, userRequest("hi"))
		if err == nil || strings.Contains(err.Error(), testKey[:4]) {
			t.Fatalf("padding %d: error leaks part of the API key: %v", padding, err)
		}
		if len(err.Error()) > 1200 {
			t.Fatalf("error is %d bytes long, want it shortened", len(err.Error()))
		}
	}
}

func TestUnusableReplies(t *testing.T) {
	for name, body := range map[string]string{
		"malformed JSON": `{"choices":[` + testKey,
		"empty body":     ``,
		"no choices":     `{"choices":[],"usage":{"prompt_tokens":5}}`,
	} {
		t.Run(name, func(t *testing.T) {
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Respan-Log-Id", "log-bad")
				io.WriteString(w, body)
			})
			_, err := chat(context.Background(), c, userRequest("hi"))
			if err == nil {
				t.Fatal("want an error")
			}
			// The call was probably billed, so the log ID must not be lost.
			if !strings.Contains(err.Error(), "log-bad") {
				t.Errorf("error has no log ID: %v", err)
			}
			if strings.Contains(err.Error(), testKey) {
				t.Errorf("error leaks the API key: %v", err)
			}
		})
	}
}

func TestUnusableReplyKeepsUsage(t *testing.T) {
	for _, choices := range []string{`[]`, `"broken"`, `null`} {
		c := newTestClient(t, reply(`{"choices":`+choices+`,"usage":{"prompt_tokens":5,"completion_tokens":7}}`))
		resp, err := chat(context.Background(), c, userRequest("hi"))
		if err == nil || resp == nil || resp.Usage == nil || resp.Usage.CompletionTokens != 7 {
			t.Errorf("choices %s: resp = %+v, err = %v", choices, resp, err)
		}
	}
}

func TestEncodeRequiresOutputLimit(t *testing.T) {
	if _, err := newTestClient(t, reply("")).Encode(llm.ChatRequest{}); err == nil {
		t.Fatal("a request without max_tokens has no cost bound and must be refused")
	}
}

func TestMayBeBilled(t *testing.T) {
	for status, want := range map[int]bool{307: false, 400: false, 401: false, 408: true, 429: false, 500: true, 502: true, 504: true} {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) })
		_, err := chat(context.Background(), c, userRequest("hi"))
		if got := llm.MayBeBilled(err); got != want {
			t.Errorf("HTTP %d: %v, want %v", status, got, want)
		}
	}

	lost := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		panic(http.ErrAbortHandler) // the request arrived; the reply never does
	})
	if _, err := chat(context.Background(), lost, userRequest("hi")); !llm.MayBeBilled(err) {
		t.Errorf("connection lost after sending: %v", err)
	}

	srv := httptest.NewServer(nil)
	srv.Close() // nothing listens here any more
	refused, err := llm.NewClient(llm.Endpoint{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chat(context.Background(), refused, userRequest("hi")); err == nil || llm.MayBeBilled(err) {
		t.Errorf("connection refused: %v", err)
	}
}

func TestInterruptedReplyKeepsLogID(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Respan-Log-Id", "log-cut")
		w.Header().Set("Content-Length", "100") // promise more than is sent
		io.WriteString(w, `{"choices":[`)
	})
	_, err := chat(context.Background(), c, userRequest("hi"))
	if !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "log-cut") {
		t.Fatalf("err = %v, want an unexpected EOF with the log ID", err)
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
	defer other.Close()
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	})

	_, err := chat(context.Background(), c, userRequest("hi"))
	var apiErr *llm.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTemporaryRedirect {
		t.Errorf("err = %v, want a 307 APIError", err)
	}
	if reached {
		t.Error("the request was forwarded to another server")
	}
}

func TestContextCancellation(t *testing.T) {
	started := make(chan struct{})
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(started)
		select {
		case <-r.Context().Done(): // the client hung up, as it should
		case <-time.After(2 * time.Second): // fail instead of hanging
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()

	_, err := chat(ctx, c, userRequest("hi"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// A token count that is missing is unknown, not zero: the reply cost something.
func TestIncompleteUsageIsNotUsage(t *testing.T) {
	for _, usage := range []string{`{"prompt_tokens":1000}`, `{"completion_tokens":5}`, `{"prompt_tokens":1000,"completion_tokens":null}`} {
		client := newTestClient(t, reply(`{"choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":`+usage+`}`))
		resp, err := chat(context.Background(), client, userRequest("hello"))
		if err != nil {
			t.Fatal(err)
		}
		if resp.Usage != nil || string(resp.RawUsage) != usage {
			t.Errorf("%s: usage = %+v, raw %s", usage, resp.Usage, resp.RawUsage)
		}
	}
}

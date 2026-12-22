package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chaitu0608/cara/internal/budget"
	"github.com/chaitu0608/cara/internal/llm"
	"github.com/chaitu0608/cara/internal/runlog"
	"github.com/chaitu0608/cara/internal/tools"
)

// request is what the mock model received, with every message left as raw bytes.
type request struct {
	Tools    json.RawMessage   `json:"tools"`
	Messages []json.RawMessage `json:"messages"`
}

// mockModel answers each request with the next scripted reply and records what
// it was sent. A script entry is a status code or a reply body.
type mockModel struct {
	t        *testing.T
	script   []any
	requests []request

	// measure makes replies report usage worked out from the request, with the
	// part shared with the previous request as cache hits, like a real cache.
	measure  bool
	lastBody []byte
}

func (m *mockModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req request
	if err := json.Unmarshal(body, &req); err != nil {
		m.t.Error(err)
	}
	usage := usageJSON
	if m.measure {
		shared := 0
		for shared < min(len(body), len(m.lastBody)) && body[shared] == m.lastBody[shared] {
			shared++
		}
		usage = fmt.Sprintf(`{"prompt_tokens":%d,"completion_tokens":50,"prompt_cache_hit_tokens":%d,"prompt_cache_miss_tokens":%d}`,
			len(body)/4, shared/4, len(body)/4-shared/4)
	}
	m.lastBody = body
	m.requests = append(m.requests, req)
	if len(m.requests) > len(m.script) {
		m.t.Errorf("unexpected request %d", len(m.requests))
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("X-Respan-Log-Id", fmt.Sprintf("log-%d", len(m.requests)))
	switch next := m.script[len(m.requests)-1].(type) {
	case int:
		w.WriteHeader(next)
	case string:
		io.WriteString(w, strings.Replace(next, usageJSON, usage, 1))
	}
}

const usageJSON = `{"prompt_tokens":1000,"completion_tokens":50,"prompt_cache_hit_tokens":900,"prompt_cache_miss_tokens":100}`

func say(text string) string {
	content, _ := json.Marshal(text)
	return `{"choices":[{"message":{"role":"assistant","content":` + string(content) + `},"finish_reason":"stop"}],"usage":` + usageJSON + `}`
}

// callTools is a reply with one call for each name and arguments pair.
func callTools(id string, pairs ...string) string {
	var calls []string
	for i := 0; i < len(pairs); i += 2 {
		args, _ := json.Marshal(pairs[i+1])
		calls = append(calls, fmt.Sprintf(`{"id":"%s_%d","type":"function","function":{"name":%q,"arguments":%s}}`, id, i/2, pairs[i], args))
	}
	return `{"choices":[{"message":{"role":"assistant","content":null,"reasoning_content":"thinking about ` + id + `","tool_calls":[` +
		strings.Join(calls, ",") + `]},"finish_reason":"tool_calls"}],"usage":` + usageJSON + `}`
}

func newAgent(t *testing.T, script ...any) (*Agent, *mockModel) {
	t.Helper()
	model := &mockModel{t: t, script: script}
	srv := httptest.NewServer(model)
	t.Cleanup(srv.Close)
	t.Setenv("RESPAN_API_KEY", "test-key-not-real")
	client, err := llm.NewClient(llm.Endpoint{BaseURL: srv.URL, Model: "test"})
	if err != nil {
		t.Fatal(err)
	}
	env, err := tools.NewEnv(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env.Redact = client.Redact
	t.Cleanup(env.Cleanup)
	ledger, err := budget.Open(filepath.Join(t.TempDir(), "ledger"), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ledger.Close() })
	log, err := runlog.Create(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &Agent{Client: client, Tools: env, Ledger: ledger, Log: log, Progress: io.Discard,
		MaxTurns: 20, MaxOutputTokens: 1000, CompactAt: 1_000_000, RetryDelay: time.Millisecond}, model
}

// checkPairs fails if a tool call has no result right after it, or a result has
// no call. The API rejects both.
func checkPairs(t *testing.T, messages []json.RawMessage) {
	t.Helper()
	var waiting []string
	for i, raw := range messages {
		var m llm.Message
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if m.Role == "tool" {
			if len(waiting) == 0 || waiting[0] != m.ToolCallID {
				t.Fatalf("message %d: result for %q, but waiting for %v", i, m.ToolCallID, waiting)
			}
			waiting = waiting[1:]
			continue
		}
		if len(waiting) > 0 {
			t.Fatalf("message %d: no result for calls %v", i, waiting)
		}
		for _, c := range m.ToolCalls {
			waiting = append(waiting, c.ID)
		}
	}
	if len(waiting) > 0 {
		t.Fatalf("no result for calls %v", waiting)
	}
}

func TestMultiTurnRun(t *testing.T) {
	a, model := newAgent(t,
		callTools("one", "write", `{"path":"hello.txt","content":"hello <world>\n"}`),
		callTools("two", "bash", `{"command":"cat hello.txt"}`, "ls", `{}`),
		callTools("three", "edit", `{"path":"hello.txt","old_text":"absent","new_text":"x"}`, "no_such_tool", `{}`, "bash", `{"command": broken`),
		say("TASK COMPLETE\nMade hello.txt."),
	)
	s := a.Run(context.Background(), "make hello.txt")

	if s.Result != Completed || s.Turns != 4 || s.ToolCalls != 6 {
		t.Fatalf("summary = %+v", s)
	}
	if data, err := os.ReadFile(filepath.Join(a.Tools.Root, "hello.txt")); err != nil || string(data) != "hello <world>\n" {
		t.Errorf("hello.txt = %q, %v", data, err)
	}
	if s.InputTokens != 4000 || s.OutputTokens != 200 || s.CacheHitTokens != 3600 || s.CacheMissTokens != 400 || *s.CacheHitRate != 0.9 {
		t.Errorf("totals = %+v", s)
	}

	for i, req := range model.requests {
		checkPairs(t, req.Messages)
		if i == 0 {
			continue
		}
		prev := model.requests[i-1]
		if !bytes.Equal(req.Tools, prev.Tools) {
			t.Errorf("request %d: tool definitions changed", i)
		}
		for j, m := range prev.Messages {
			if !bytes.Equal(m, req.Messages[j]) {
				t.Errorf("request %d: message %d changed:\n%s\n%s", i, j, m, req.Messages[j])
			}
		}
	}
	last := fmt.Sprintf("%s", model.requests[3].Messages)
	for _, want := range []string{"thinking about one", "exit 0", "old_text not found", "unknown tool", "invalid arguments JSON"} {
		if !strings.Contains(last, want) {
			t.Errorf("history has no %q", want)
		}
	}
}

func TestSystemPromptHasNothingVolatile(t *testing.T) {
	a, first := newAgent(t, say("TASK COMPLETE"))
	a.Run(context.Background(), "task")
	b, second := newAgent(t, say("TASK COMPLETE"))
	b.Run(context.Background(), "task")
	if !bytes.Equal(first.requests[0].Messages[0], second.requests[0].Messages[0]) || !bytes.Equal(first.requests[0].Tools, second.requests[0].Tools) {
		t.Fatal("two runs sent different prefixes")
	}
	if strings.Contains(string(first.requests[0].Messages[0]), a.Tools.Root) {
		t.Fatal("the system prompt contains the workspace path")
	}
}

func TestHowRunsEnd(t *testing.T) {
	cut := strings.Replace(say(""), `"stop"`, `"length"`, 1)
	tests := []struct {
		name           string
		script         []any
		result, reason string
	}{
		{"bold verdict", []any{say("**TASK COMPLETE**")}, Completed, "complete"},
		{"gives up", []any{say("TASK FAILED: no network")}, Failed, "could not finish"},
		{"nudged on", []any{say("What next?"), cut, say("TASK COMPLETE")}, Completed, "complete"},
		{"talks between steps", []any{say("a"), callTools("x", "ls", `{}`), say("b"), callTools("y", "ls", `{}`), say("c"), callTools("z", "ls", `{}`), say("d"), say("TASK COMPLETE")}, Completed, "complete"},
		{"cut short by the provider", []any{strings.Replace(say("TASK COMPLETE"), `"stop"`, `"insufficient_system_resource"`, 1), say("TASK COMPLETE")}, Completed, "complete"},
		{"never answers", []any{say("a"), say("b"), say("c"), say("d")}, Stopped, "without a final answer"},
		{"refused", []any{401}, Stopped, "HTTP 401"},
		{"keeps failing", []any{500, 502, 503, 500}, Stopped, "HTTP 500"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, model := newAgent(t, tt.script...)
			s := a.Run(context.Background(), "task")
			if s.Result != tt.result || !strings.Contains(s.Reason, tt.reason) {
				t.Errorf("got %s (%s), want %s (%s)", s.Result, s.Reason, tt.result, tt.reason)
			}
			if len(model.requests) != len(tt.script) {
				t.Errorf("%d requests, want %d", len(model.requests), len(tt.script))
			}
		})
	}

	a, _ := newAgent(t, callTools("x", "ls", `{}`), callTools("y", "ls", `{}`))
	a.MaxTurns = 2
	if s := a.Run(context.Background(), "task"); s.Result != Stopped || !strings.Contains(s.Reason, "2 turns") {
		t.Errorf("turn limit: %s (%s)", s.Result, s.Reason)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b, _ := newAgent(t)
	if s := b.Run(ctx, "task"); s.Result != Stopped || s.Requests != 0 {
		t.Errorf("interrupted before starting: %+v", s)
	}
}

func TestBudgetStopsTheRunBeforeSending(t *testing.T) {
	a, model := newAgent(t)
	// Exercise the budget independently of the context size limit.
	hold, err := a.Ledger.Reserve(.99999)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Ledger.Settle(hold, 0, "test")
	s := a.Run(context.Background(), "task")
	if s.Result != Stopped || !strings.Contains(s.Reason, "budget exceeded") || len(model.requests) != 0 {
		t.Fatalf("%s (%s), %d requests", s.Result, s.Reason, len(model.requests))
	}
}

func TestEveryAttemptIsAccountedFor(t *testing.T) {
	noCache := `{"choices":[{"message":{"role":"assistant","content":"TASK COMPLETE"}}],"usage":{"prompt_tokens":1000,"completion_tokens":50}}`
	noChoices := `{"choices":[],"usage":` + usageJSON + `}`
	a, _ := newAgent(t, 500, 429, noChoices, noCache)
	s := a.Run(context.Background(), "task")
	if s.Result != Completed || s.Turns != 1 || s.Requests != 4 {
		t.Fatalf("summary = %+v", s)
	}
	if s.InputTokens != 2000 || s.CacheHitTokens != 900 || s.CacheMissTokens != 100 || s.RepliesWithoutCacheData != 1 {
		t.Errorf("totals = %+v", s)
	}

	data, err := os.ReadFile(filepath.Join(a.Log.Dir, "usage.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{runlog.BasisWorstCase, runlog.BasisNotBilled, runlog.BasisUsage, runlog.BasisUsage}
	sum := 0.0
	for i, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r runlog.Request
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r.CostBasis != want[i] || r.RespanLogID != fmt.Sprintf("log-%d", i+1) {
			t.Errorf("request %d: basis %q, log ID %q", i+1, r.CostBasis, r.RespanLogID)
		}
		sum += r.EstimatedCostUSD
	}
	if diff := sum - s.EstimatedCostUSD; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("requests add up to $%v, summary says $%v", sum, s.EstimatedCostUSD)
	}
}

func TestStrictUsageStops(t *testing.T) {
	for _, bad := range []string{`{}`, `{"prompt_tokens":11,"completion_tokens":2,"prompt_cache_hit_tokens":10,"prompt_cache_miss_tokens":2}`, `{"prompt_tokens":10,"prompt_cache_hit_tokens":0,"prompt_cache_miss_tokens":10}`} {
		a, m := newAgent(t, strings.Replace(say("TASK COMPLETE"), usageJSON, bad, 1))
		a.StrictUsage = true
		s := a.Run(context.Background(), "check")
		if s.Result != Stopped || len(m.requests) != 1 || s.EstimatedCostUSD <= 0 {
			t.Fatalf("bad usage failed open: %+v", s)
		}
	}
}

func TestRepeatedFailuresAreNoted(t *testing.T) {
	bash := func(id, command string) string { return callTools(id, "bash", `{"command":"`+command+`"}`) }
	edit := func(id string) string { return callTools(id, "write", `{"path":"f","content":"`+id+`"}`) }
	same := "echo same error after $RANDOM ms; exit 1"
	tests := []struct {
		name   string
		script []any
		notes  int
	}{
		{"edits that do not help", []any{bash("a", same), edit("b"), bash("c", same), edit("d"), bash("e", same), edit("f"), bash("g", same)}, 1},
		{"a different error each time", []any{edit("a"), bash("b", "cat f; exit 1"), edit("c"), bash("d", "cat f; exit 1"), edit("e"), bash("f", "cat f; exit 1")}, 0},
		{"worked in between", []any{bash("a", "test -e f"), bash("b", "test -e f"), edit("c"), bash("d", "test -e f"), bash("e", "rm f"), bash("f", "test -e f")}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, m := newAgent(t, append(tt.script, say("TASK COMPLETE"))...)
			a.Run(context.Background(), "task")
			if n := strings.Count(fmt.Sprintf("%s", m.requests[len(m.requests)-1].Messages), "in the same way"); n != tt.notes {
				t.Errorf("%d notes, want %d", n, tt.notes)
			}
		})
	}
}

// Every call needs an ID of its own: results are matched to calls by it, and
// the API rejects a history where that is impossible.
func TestToolCallsGetUniqueIDs(t *testing.T) {
	call := func(id, command string) string {
		return `{` + id + `"function":{"name":"bash","arguments":"{\"command\":\"` + command + `\"}"}}`
	}
	reply := func(calls ...string) string {
		return `{"choices":[{"message":{"role":"assistant","tool_calls":[` + strings.Join(calls, ",") + `]},"finish_reason":"tool_calls"}],"usage":` + usageJSON + `}`
	}
	a, m := newAgent(t, reply(call(`"id":"x",`, "exit 1"), call(`"id":"x",`, "true")), reply(call("", "true")), reply(call(`"id":"x",`, "true")), say("TASK COMPLETE"))
	a.Run(context.Background(), "task")
	history := m.requests[len(m.requests)-1].Messages
	checkPairs(t, history)
	seen := map[string]bool{}
	for _, raw := range history {
		var msg llm.Message
		json.Unmarshal(raw, &msg)
		for _, c := range msg.ToolCalls {
			if c.ID == "" || seen[c.ID] || c.Type != "function" {
				t.Errorf("sent back a call with ID %q, type %q", c.ID, c.Type)
			}
			seen[c.ID] = true
		}
	}
	steps := record{}.with(a.messages[headMessages:], a.failed).steps
	if len(steps) != 5 || !strings.Contains(steps[0], "FAILED") || strings.Contains(strings.Join(steps[1:], ""), "FAILED") {
		t.Errorf("only the first call failed, but the record says:\n%s", strings.Join(steps, "\n"))
	}
}

func TestContextRefusedBeforeSending(t *testing.T) {
	a, m := newAgent(t)
	a.MaxOutputTokens = 1_000_000
	s := a.Run(context.Background(), "task")
	if s.Result != Stopped || !strings.Contains(s.Reason, "context") || len(m.requests) != 0 || a.Ledger.Run() != 0 {
		t.Fatal(s)
	}
}

// "TASK COMPLETE" is only a claim. When the harness's own check disagrees, the
// model gets the output and another chance, but not endless ones.
func TestFailedCheckGoesBackToTheModel(t *testing.T) {
	a, model := newAgent(t,
		say("TASK COMPLETE too early"),
		callTools("fix", "write", `{"path":"app.txt","content":"ready"}`),
		say("TASK COMPLETE for real"),
	)
	a.Verify = "cat app.txt"
	s := a.Run(context.Background(), "task")
	if s.Result != Completed || s.Verified == nil || !*s.Verified || s.FinalMessage != "TASK COMPLETE for real" {
		t.Fatalf("summary = %+v", s)
	}
	second := model.requests[1].Messages
	if feedback := string(second[len(second)-1]); !strings.Contains(feedback, `"role":"user"`) || !strings.Contains(feedback, "cat app.txt") || !strings.Contains(feedback, "No such file") {
		t.Errorf("the model was not told what failed: %s", feedback)
	}
	for i, m := range model.requests[0].Messages {
		if !bytes.Equal(m, second[i]) {
			t.Errorf("message %d changed", i)
		}
	}

	b, model := newAgent(t, say("TASK COMPLETE"), say("TASK COMPLETE"), say("TASK COMPLETE"))
	b.Verify = "exit 3"
	if s := b.Run(context.Background(), "task"); s.Result != Failed || s.Verified == nil || *s.Verified || len(model.requests) != 3 {
		t.Errorf("%s (%s) after %d requests", s.Result, s.Reason, len(model.requests))
	}

	c, _ := newAgent(t, say("TASK COMPLETE"))
	if s := c.Run(context.Background(), "task"); s.Result != Completed || s.Verified != nil {
		t.Errorf("without a check: %+v", s)
	}
}

// A report without the closing words asks only for those words. The harness's own
// check still decides, and a failed one still sends the model back to work.
func TestReportWithoutTheClosingWords(t *testing.T) {
	a, model := newAgent(t,
		callTools("work", "bash", `{"command":"echo 37 passed"}`),
		say("Everything is built and tested."),
		say("TASK COMPLETE"),
		callTools("fix", "write", `{"path":"app.txt","content":"ready"}`),
		say("TASK COMPLETE: fixed"),
	)
	a.Verify = "cat app.txt"
	s := a.Run(context.Background(), "task")
	if s.Result != Completed || s.Verified == nil || !*s.Verified || s.Turns != 5 || s.ToolCalls != 2 {
		t.Fatalf("summary = %+v", s)
	}
	last := func(i int) string { m := model.requests[i].Messages; return string(m[len(m)-1]) }
	for _, want := range []string{"already done and verified", "reply with TASK COMPLETE", "missing or failed", "TASK FAILED"} {
		if !strings.Contains(last(2), want) {
			t.Errorf("reminder does not say %q: %s", want, last(2))
		}
	}
	if !strings.Contains(last(3), "its own check and it failed") {
		t.Errorf("a failed check was not reported: %s", last(3))
	}
	for i := 1; i < len(model.requests); i++ {
		for j, m := range model.requests[i-1].Messages {
			if !bytes.Equal(m, model.requests[i].Messages[j]) {
				t.Errorf("request %d changed message %d", i, j)
			}
		}
	}
}

// An interruption stops the whole reply, not only the call it arrives in.
func TestNothingRunsAfterAnInterruption(t *testing.T) {
	a, _ := newAgent(t, callTools("x", "bash", `{"command":"echo > started; sleep 5"}`, "write", `{"path":"late.txt","content":"x"}`))
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for {
			if _, err := os.Stat(filepath.Join(a.Tools.Root, "started")); err == nil {
				cancel()
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	s := a.Run(ctx, "task")
	if _, err := os.Stat(filepath.Join(a.Tools.Root, "late.txt")); err == nil || s.Result != Stopped {
		t.Errorf("%s, and a call after the interruption ran: %v", s.Result, err == nil)
	}

	// An interrupted check has no outcome.
	b, _ := newAgent(t, say("TASK COMPLETE"))
	b.Verify = "sleep 5"
	ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if s := b.Run(ctx, "task"); s.Result != Stopped || s.Verified != nil {
		t.Errorf("interrupted check: %s, verified %v", s.Result, s.Verified)
	}
}

// Without this the model sees only a JSON error and sends the same thing again.
func TestCallCutOffAtTheTokenLimit(t *testing.T) {
	cut := strings.Replace(callTools("w", "ls", `{}`, "write", `{"path":"big.rs","content":"fn ma`), `"tool_calls"}`, `"length"}`, 1)
	a, m := newAgent(t, cut, say("TASK COMPLETE"))
	a.Run(context.Background(), "task")
	msgs := m.requests[1].Messages
	checkPairs(t, msgs)
	if last := string(msgs[len(msgs)-1]); !strings.Contains(last, "output token limit") {
		t.Errorf("told only: %s", last)
	}
	if first := string(msgs[len(msgs)-2]); !strings.Contains(first, "(empty)") {
		t.Errorf("the complete call did not run: %s", first)
	}
}

// Commands can find the key, for example in a shell profile. It must reach
// neither the model nor the log.
func TestKeyIsRemovedFromToolOutput(t *testing.T) {
	a, m := newAgent(t, callTools("x", "bash", `{"command":"echo key=test-key-not-''real"}`), say("TASK COMPLETE"))
	a.Verify = "echo test-key-not-''real; exit 1"
	a.MaxTurns = 3
	m.script = append(m.script, say("TASK COMPLETE"))
	a.Run(context.Background(), "task")
	log, _ := os.ReadFile(filepath.Join(a.Log.Dir, "transcript.jsonl"))
	if strings.Contains(string(log), "test-key-not-real") || strings.Contains(fmt.Sprintf("%s", m.requests), "test-key-not-real") {
		t.Error("the API key got through")
	}
	if !strings.Contains(string(log), "key=[REDACTED]") {
		t.Error("the rest of the output is gone")
	}
}

// The log alone must answer what ran, how long it took and what failed.
func TestTranscriptDescribesTheRun(t *testing.T) {
	a, _ := newAgent(t, callTools("x", "bash", `{"command":"sleep 0.1; exit 3"}`, "ls", `{}`), say("TASK COMPLETE"))
	s := a.Run(context.Background(), "task")
	if s.FailedToolCalls != 1 {
		t.Errorf("%d failed calls in the summary, want 1", s.FailedToolCalls)
	}
	data, _ := os.ReadFile(filepath.Join(a.Log.Dir, "transcript.jsonl"))
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var e struct {
			Event string
			Data  struct {
				Turn       int
				ID, Name   string
				Failed     bool
				DurationMS int64 `json:"duration_ms"`
				MaxTurns   int   `json:"max_turns"`
				Tools      []llm.Tool
			}
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		switch d := e.Data; e.Event {
		case "start":
			got = append(got, fmt.Sprintf("start %d %v", d.MaxTurns, len(d.Tools) > 0))
		case "tool":
			got = append(got, fmt.Sprintf("tool %d %s %s %v %v", d.Turn, d.ID, d.Name, d.Failed, d.DurationMS >= 100))
		}
	}
	if want := "start 20 true|tool 1 x_0 bash true true|tool 1 x_1 ls false false"; strings.Join(got, "|") != want {
		t.Errorf("got  %s\nwant %s", strings.Join(got, "|"), want)
	}
}

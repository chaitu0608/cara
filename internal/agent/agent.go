// Package agent runs the loop: ask the model, run the tools it calls, append the
// results, and repeat until the task is done or a limit is reached.
//
// The loop is built around DeepSeek's prompt cache, which discounts the part of
// a request that starts exactly like an earlier one. The system prompt and tools
// are constants, history is only ever appended to (except when compact shortens
// it), assistant messages go back as they came, and nothing that changes (time,
// cost, turn number) is put in a message. Each request then pays full price only for what is new.
package agent

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/chaitu0608/cara/internal/budget"
	"github.com/chaitu0608/cara/internal/llm"
	"github.com/chaitu0608/cara/internal/runlog"
	"github.com/chaitu0608/cara/internal/tools"
)

//go:embed system_prompt.md
var systemPrompt string

// Sent when the model stops calling tools without saying whether it is done.
const (
	nudge       = "No human is available to answer. Continue working on the task. When it is fully done and verified, reply starting with TASK COMPLETE; if it is impossible, reply starting with TASK FAILED."
	cutOff      = "Your previous reply was cut off at the output token limit. Think briefly, then make the next tool call or give the final answer."
	checkFailed = "The task is not complete. The harness ran its own check and it failed. Fix the cause in the project, verify it, then reply starting with TASK COMPLETE again.\n\nCheck: %s\n\n%s"
	maxNudges   = 3
	maxChecks   = 3
	maxRetries  = 3       // per turn
	maxContext  = 990_000 // prompt bytes plus reply tokens; a larger request is refused before it costs anything
	maxWait     = 2 * time.Minute
)

// The possible values of Summary.Result.
const (
	Completed = "completed" // the model reported TASK COMPLETE
	Failed    = "failed"    // the model reported TASK FAILED
	Stopped   = "stopped"   // a limit, an error or an interruption ended the run
)

// Agent works on one task. All fields must be set before Run.
type Agent struct {
	Client          *llm.Client
	Tools           *tools.Env
	Ledger          *budget.Ledger
	Log             *runlog.Log
	Progress        io.Writer
	MaxTurns        int
	MaxOutputTokens int           // per reply, reasoning included
	CompactAt       int           // compact the conversation at this many tokens
	RetryDelay      time.Duration // doubles with every retry
	StrictUsage     bool          // stop when a reply's usage is missing or inconsistent
	Verify          string        // optional shell command that must succeed before the task counts as complete

	messages []llm.Message
	summary  runlog.Summary

	promptTokens int // size of the last prompt
	newBytes     int // appended since then

	lastFailure string // last failed tool call and its result
	repeats     int    // how many times in a row it happened

	record          record
	compacted       bool // messages holds a progress record
	afterCompaction bool // the next request is the first since a compaction
}

// Run works on task until it is done or a limit is reached.
func (a *Agent) Run(ctx context.Context, task string) runlog.Summary {
	start := time.Now()
	a.append(llm.Message{Role: "system", Content: &systemPrompt})
	a.append(llm.Message{Role: "user", Content: &task})

	a.summary.Result, a.summary.Reason = a.loop(ctx)
	// Spending that was not recorded must not end as a success.
	if err := a.Log.Err(); err != nil {
		a.summary.Result, a.summary.Reason = Stopped, err.Error()
	}

	a.summary.StartedAt = start.UTC().Format(time.RFC3339)
	a.summary.WallClockSeconds = time.Since(start).Seconds()
	a.summary.EstimatedCostUSD = a.Ledger.Run()
	a.summary.EstimatedAllRunsUSD = a.Ledger.Total()
	return a.summary
}

func (a *Agent) loop(ctx context.Context) (result, reason string) {
	nudges, checks := 0, 0
	for a.summary.Turns < a.MaxTurns {
		if ctx.Err() != nil {
			return Stopped, "interrupted"
		}
		if err := a.Log.Err(); err != nil {
			return Stopped, err.Error()
		}
		a.compact()
		reply, err := a.ask(ctx)
		if err != nil {
			return Stopped, err.Error()
		}
		a.append(reply.Message)

		if len(reply.Message.ToolCalls) > 0 {
			a.runTools(ctx, reply.Message.ToolCalls)
			continue
		}

		text := strings.TrimLeft(*reply.Message.Content, "#* \n")
		switch {
		case strings.HasPrefix(text, "TASK COMPLETE"):
			a.summary.FinalMessage = text
			if a.Verify == "" {
				return Completed, "the model reported the task complete"
			}
			checks++
			out, ok := a.check(ctx)
			switch {
			case ok:
				return Completed, "the model reported the task complete and the check passed"
			case ctx.Err() != nil:
				return Stopped, "interrupted"
			case checks == maxChecks:
				return Failed, fmt.Sprintf("the model reported the task complete, but the check failed %d times", checks)
			}
			feedback := fmt.Sprintf(checkFailed, a.Verify, out)
			a.append(llm.Message{Role: "user", Content: &feedback})
			continue
		case strings.HasPrefix(text, "TASK FAILED"):
			a.summary.FinalMessage = text
			return Failed, "the model reported that it could not finish"
		case nudges == maxNudges:
			return Stopped, "the model stopped working without a final answer"
		}
		nudges++
		next := nudge
		if reply.FinishReason == "length" {
			next = cutOff
		}
		a.append(llm.Message{Role: "user", Content: &next})
	}
	return Stopped, fmt.Sprintf("reached the limit of %d turns", a.MaxTurns)
}

// check runs the Verify command with the same limits as the model's own commands.
func (a *Agent) check(ctx context.Context) (output string, ok bool) {
	args, _ := json.Marshal(map[string]any{"command": a.Verify, "timeout_seconds": 900}) // always encodes
	output = a.Tools.Call(ctx, "bash", string(args))
	ok = !failed("bash", output)
	a.summary.Verified = &ok
	a.Log.Event("check", map[string]any{"command": a.Verify, "output": output, "passed": ok})
	fmt.Fprintf(a.Progress, "  check -> %s\n", clip(lastLine(output), 80))
	return output, ok
}

// ask sends the conversation and returns the model's reply. Failed attempts are
// retried a few times. Every attempt, retries included, needs its own
// reservation, so a retry can never spend money the budget does not have.
func (a *Agent) ask(ctx context.Context) (*llm.ChatResponse, error) {
	body, err := a.Client.Encode(llm.ChatRequest{
		MaxTokens: a.MaxOutputTokens, Tools: tools.Definitions(), Messages: a.messages,
	})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	// A token covers at least one byte, so this overestimates the request.
	if len(body)+a.MaxOutputTokens > maxContext {
		return nil, fmt.Errorf("request of %d bytes could exceed the model's context", len(body))
	}
	for attempt := 1; ; attempt++ {
		reply, err := a.attempt(ctx, body, attempt)
		if err == nil {
			a.summary.Turns++
			a.afterCompaction = false
			if reply.Usage != nil {
				a.promptTokens, a.newBytes = reply.Usage.PromptTokens, 0
			}
			return withDefaults(reply), nil
		}
		if errors.Is(err, errUncertain) || attempt > maxRetries || ctx.Err() != nil || !worthRetrying(err) {
			return nil, err
		}
		wait := retryWait(err, a.RetryDelay<<(attempt-1))
		fmt.Fprintf(a.Progress, "request failed, retrying in %s: %v\n", wait, err)
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// attempt makes one paid request: reserve the worst case, send, settle, log.
func (a *Agent) attempt(ctx context.Context, body []byte, number int) (*llm.ChatResponse, error) {
	reserved, err := a.Ledger.Reserve(budget.WorstCase(len(body), a.MaxOutputTokens))
	if err != nil {
		return nil, err
	}
	start := time.Now()
	reply, sendErr := a.Client.Send(ctx, body)

	record := runlog.Request{
		Turn: a.summary.Turns + 1, Attempt: number, RequestBytes: len(body),
		DurationMS:       time.Since(start).Milliseconds(),
		EstimatedCostUSD: reserved.USD, CostBasis: runlog.BasisWorstCase,
		AfterCompaction: a.afterCompaction,
	}
	a.summary.Requests++
	if reply != nil {
		a.summary.AddUsage(reply.Usage)
		record.Usage, record.RawUsage = reply.Usage, reply.RawUsage
		record.RespanLogID, record.FinishReason = reply.LogID, reply.FinishReason
	}
	var apiErr *llm.APIError
	if errors.As(sendErr, &apiErr) {
		record.RespanLogID = apiErr.LogID
	}
	// If accounting is incomplete, retain the full reservation and
	// stop rather than guessing the price or retrying a billable call.
	uncertain := a.StrictUsage && (sendErr == nil || llm.MayBeBilled(sendErr)) && !validUsage(record.RawUsage, len(body), a.MaxOutputTokens)
	if uncertain {
		sendErr = errUncertain
	}
	if sendErr != nil {
		record.Error = sendErr.Error()
	}
	if cost, ok := budget.Cost(record.Usage); ok && !uncertain {
		record.EstimatedCostUSD, record.CostBasis = cost, runlog.BasisUsage
	} else if !uncertain && sendErr != nil && !llm.MayBeBilled(sendErr) {
		record.EstimatedCostUSD, record.CostBasis = 0, runlog.BasisNotBilled
	}
	a.Log.Request(record)
	if err := a.Ledger.Settle(reserved, record.EstimatedCostUSD, record.CostBasis); err != nil {
		return nil, err
	}
	a.printRequest(record)
	return reply, sendErr
}

var errUncertain = errors.New("unverified usage: kept the full reservation and stopped")

func validUsage(raw []byte, maxIn, maxOut int) bool {
	var u struct {
		Input  *int `json:"prompt_tokens"`
		Output *int `json:"completion_tokens"`
		Hits   *int `json:"prompt_cache_hit_tokens"`
		Misses *int `json:"prompt_cache_miss_tokens"`
	}
	return json.Unmarshal(raw, &u) == nil && u.Input != nil && u.Output != nil && u.Hits != nil && u.Misses != nil &&
		*u.Input > 0 && *u.Input <= maxIn && *u.Output >= 0 && *u.Output <= maxOut &&
		*u.Hits >= 0 && *u.Hits <= *u.Input && *u.Misses == *u.Input-*u.Hits
}

// worthRetrying is false for errors that would only repeat: a refused request
// (other than for rate limits) or money that cannot be reserved or recorded.
func worthRetrying(err error) bool {
	var apiErr *llm.APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode >= 500
	}
	return !errors.Is(err, budget.ErrExceeded) && !errors.Is(err, budget.ErrLedger)
}

func retryWait(err error, delay time.Duration) time.Duration {
	var apiErr *llm.APIError
	if errors.As(err, &apiErr) {
		delay = max(delay, apiErr.RetryAfter)
	}
	return min(delay, maxWait)
}

// withDefaults fills in what a reply may leave out but a later request needs.
func withDefaults(reply *llm.ChatResponse) *llm.ChatResponse {
	m := &reply.Message
	m.Role = "assistant"
	if m.Content == nil && len(m.ToolCalls) == 0 {
		empty := "" // null is only valid next to tool calls
		m.Content = &empty
	}
	return reply
}

// runTools runs every requested call and appends one result for each, in order.
// The API rejects a history in which a tool call has no matching result.
func (a *Agent) runTools(ctx context.Context, calls []llm.ToolCall) {
	for _, call := range calls {
		start := time.Now()
		out := a.Tools.Call(ctx, call.Function.Name, call.Function.Arguments)
		out = a.noteRepeats(call.Function, out)
		a.append(llm.Message{Role: "tool", Content: &out, ToolCallID: call.ID})
		a.summary.ToolCalls++
		fmt.Fprintf(a.Progress, "  %s %s -> %s (%.1fs)\n", call.Function.Name, clip(call.Function.Arguments, 120),
			clip(lastLine(out), 80), time.Since(start).Seconds())
	}
}

// failed reports whether result is that of an unsuccessful call. Errors start
// with "ERROR:", and bash output ends with the exit status.
func failed(tool, result string) bool {
	return strings.HasPrefix(result, "ERROR:") || tool == "bash" && !strings.HasSuffix(result, "[exit 0]")
}

// noteRepeats adds a warning to result when the same call has just failed in the
// same way for the third time, so the model does not spend the budget in a circle.
func (a *Agent) noteRepeats(f llm.FunctionCall, result string) string {
	failure := f.Name + "\x00" + f.Arguments + "\x00" + result
	switch {
	case !failed(f.Name, result):
		a.lastFailure, a.repeats = "", 0
		return result
	case failure != a.lastFailure:
		a.lastFailure, a.repeats = failure, 0
	}
	a.repeats++
	if a.repeats != 3 {
		return result
	}
	// The first line stays first and the exit status last: failed needs them.
	first, rest, _ := strings.Cut(result, "\n")
	return strings.TrimSuffix(first+"\n[Repeated failure: this exact call failed 3 times. Find the cause or change approach.]\n"+rest, "\n")
}

// append adds a message to the end of the history. Only compact changes what is
// already there.
func (a *Agent) append(m llm.Message) {
	a.messages = append(a.messages, m)
	a.newBytes += messageSize(m)
	a.Log.Event("message", m)
}

func (a *Agent) printRequest(r runlog.Request) {
	if r.Usage == nil {
		fmt.Fprintf(a.Progress, "[turn %d] no usage reported, $%.4f (%s)\n", r.Turn, r.EstimatedCostUSD, r.CostBasis)
		return
	}
	cache := "cache data not reported"
	if r.Usage.CacheHitTokens != nil && r.Usage.CacheMissTokens != nil {
		cache = fmt.Sprintf("hit %d, miss %d", *r.Usage.CacheHitTokens, *r.Usage.CacheMissTokens)
	}
	fmt.Fprintf(a.Progress, "[turn %d] in %d (%s), out %d, $%.4f, run total $%.4f\n", r.Turn, r.Usage.PromptTokens, cache,
		r.Usage.CompletionTokens, r.EstimatedCostUSD, a.Ledger.Run())
}

// clip shortens s to one line of at most n bytes.
func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "") + "..."
	}
	return s
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	return s[strings.LastIndexByte(s, '\n')+1:]
}

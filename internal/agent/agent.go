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
	"regexp"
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
	nudge       = "No human is available to answer. If the task is already done and verified, do not check it again: reply with TASK COMPLETE and a one-line summary. If anything is unfinished, or its verification is missing or failed, continue working. If the task is impossible, reply starting with TASK FAILED."
	cutOff      = "Your previous reply was cut off at the output token limit. Think briefly, then make the next tool call or give the final answer."
	cutOffCall  = "ERROR: your reply reached the output token limit in the middle of this call, so it did not run. Do it in smaller parts, for example write a large file as a short version and extend it with edit."
	checkFailed = "The task is not complete. The harness ran its own check and it failed. Fix the cause in the project, verify it, then reply starting with TASK COMPLETE again.\n\nCheck: %s\n\n%s"
	maxNudges   = 3
	maxChecks   = 3
	maxRetries  = 3       // per turn
	maxContext  = 990_000 // prompt bytes plus reply tokens; a larger request is refused before it costs anything
	maxWait     = 2 * time.Minute

	// MaxCompactAt keeps compaction ahead of maxContext.
	MaxCompactAt = 300_000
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

	failed map[string]bool    // whether each tool call so far failed, by ID
	stuck  map[string]failure // calls that have failed since they last worked

	record          record
	compacted       bool // messages holds a progress record
	afterCompaction bool // the next request is the first since a compaction
}

// Run works on task until it is done or a limit is reached.
func (a *Agent) Run(ctx context.Context, task string) runlog.Summary {
	start := time.Now()
	a.failed, a.stuck = map[string]bool{}, map[string]failure{}
	a.Log.Event("start", map[string]any{
		"max_turns": a.MaxTurns, "max_output_tokens": a.MaxOutputTokens, "compact_at": a.CompactAt,
		"strict_usage": a.StrictUsage, "verify": a.Verify, "tools": tools.Definitions(),
	})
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
			a.runTools(ctx, reply)
			nudges = 0
			continue
		}

		text := strings.TrimLeft(*reply.Message.Content, "#* \n")
		switch {
		case strings.HasPrefix(text, "TASK COMPLETE"):
			a.summary.FinalMessage = text
			if a.Verify == "" {
				return Completed, "the model reported the task complete; nothing checked it"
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
// A check that was interrupted has no outcome.
func (a *Agent) check(ctx context.Context) (output string, ok bool) {
	args, _ := json.Marshal(map[string]any{"command": a.Verify, "timeout_seconds": int(a.Tools.MaxTimeout.Seconds())}) // always encodes
	result := a.Tools.Call(ctx, "bash", string(args))
	output, ok = result.Text, !result.Failed
	if ctx.Err() == nil {
		a.summary.Verified = &ok
	}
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
			a.fillIn(&reply.Message)
			return reply, nil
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

// fillIn adds what a reply may leave out but a later request needs. That
// includes an ID for every tool call that no other call has.
func (a *Agent) fillIn(m *llm.Message) {
	m.Role = "assistant"
	if m.Content == nil && len(m.ToolCalls) == 0 {
		empty := "" // null is only valid next to tool calls
		m.Content = &empty
	}
	for i := range m.ToolCalls {
		call := &m.ToolCalls[i]
		if call.Type == "" {
			call.Type = "function"
		}
		_, used := a.failed[call.ID]
		for n := len(a.failed); used || call.ID == ""; n++ {
			call.ID = fmt.Sprintf("call_%d", n)
			_, used = a.failed[call.ID]
		}
		a.failed[call.ID] = false // until it has run
	}
}

// runTools runs every requested call and appends one result for each, in order.
// The API rejects a history in which a tool call has no matching result.
func (a *Agent) runTools(ctx context.Context, reply *llm.ChatResponse) {
	for _, call := range reply.Message.ToolCalls {
		start := time.Now()
		var result tools.Result
		switch {
		case ctx.Err() != nil:
			result = tools.Result{Text: "ERROR: interrupted before this call ran", Failed: true}
		case reply.FinishReason == "length" && !json.Valid([]byte(call.Function.Arguments)):
			result = tools.Result{Text: cutOffCall, Failed: true}
		default:
			result = a.Tools.Call(ctx, call.Function.Name, call.Function.Arguments)
		}
		a.failed[call.ID] = result.Failed
		if result.Failed {
			a.summary.FailedToolCalls++
		}
		a.Log.Event("tool", map[string]any{
			"turn": a.summary.Turns, "id": call.ID, "name": call.Function.Name, "failed": result.Failed,
			"duration_ms": time.Since(start).Milliseconds(), "result_bytes": len(result.Text),
		})
		out := a.noteRepeats(call.Function, result)
		a.append(llm.Message{Role: "tool", Content: &out, ToolCallID: call.ID})
		a.summary.ToolCalls++
		fmt.Fprintf(a.Progress, "  %s %s -> %s (%.1fs)\n", call.Function.Name, clip(call.Function.Arguments, 120),
			clip(lastLine(out), 80), time.Since(start).Seconds())
	}
}

// failure is how a tool call last failed, and how often in a row it did so.
type failure struct {
	text  string
	times int
}

var number = regexp.MustCompile(`\d+`)

// noteRepeats adds a warning to every third failure of a call that keeps failing
// the same way, even with other work in between, such as edits that do not fix a
// test. Numbers may differ: times, ports and line numbers do. A different error
// starts the count again, because that is progress.
func (a *Agent) noteRepeats(f llm.FunctionCall, result tools.Result) string {
	call := f.Name + "\x00" + f.Arguments
	if !result.Failed {
		delete(a.stuck, call)
		return result.Text
	}
	last := a.stuck[call]
	if text := number.ReplaceAllString(result.Text, "0"); text != last.text {
		last = failure{text: text}
	}
	last.times++
	a.stuck[call] = last
	if last.times%3 != 0 {
		return result.Text
	}
	return fmt.Sprintf("[This call has now failed %d times in the same way. Find the cause or change approach.]\n", last.times) + result.Text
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

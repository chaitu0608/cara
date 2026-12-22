package agent

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/chaitu0608/cara/internal/llm"
)

// Compaction keeps the conversation from growing without limit. When it passes
// CompactAt tokens, the older steps are replaced by one message, the progress
// record, built from them by the fixed rules below. No model call is involved,
// so it costs nothing and the same history always gives the same record.
//
//	before: system, task, [record], old steps..., recent steps...
//	after:  system, task, new record, recent steps...
//
// Changing old messages costs cache hits: the next request can only reuse the
// tools, system prompt and task. That is why it happens rarely and removes a lot
// at once, instead of trimming a little on every turn.

const (
	maxRecordBytes = 12000 // of steps; the oldest are dropped first
	minShrink      = 0.75  // compact only if the result is at most this share of the original

	headMessages = 2 // system prompt and task, never touched
)

// record is what is remembered about steps removed from the history. It grows
// with every compaction, so facts from earlier ones are kept.
type record struct {
	files   []string // written or edited, in order of first change
	steps   []string
	dropped int // steps left out to stay under maxRecordBytes
}

// compact replaces older steps with the progress record once the conversation
// is over the threshold and enough can be saved.
func (a *Agent) compact() {
	tokens := a.contextTokens()
	if tokens < a.CompactAt {
		return
	}
	first := headMessages
	if a.compacted {
		first++ // skip the previous record; a.record still holds its facts
	}
	cut := recentStart(a.messages, first, a.CompactAt/4*bytesPerToken)

	next := a.record.with(a.messages[first:cut], a.failed)
	text := next.String()
	history := slices.Clone(a.messages[:headMessages])
	history = append(history, llm.Message{Role: "user", Content: &text})
	history = append(history, a.messages[cut:]...)

	before, after := size(a.messages), size(history)
	if float64(after) > minShrink*float64(before) {
		return
	}
	tokensAfter := int(float64(tokens) * float64(after) / float64(before))
	a.Log.Event("compaction", map[string]any{
		"messages_before": len(a.messages), "messages_after": len(history),
		"bytes_before": before, "bytes_after": after,
		"estimated_tokens_before": tokens, "estimated_tokens_after": tokensAfter,
		"record": text,
	})
	fmt.Fprintf(a.Progress, "compacted the conversation: about %d -> %d tokens\n", tokens, tokensAfter)
	a.messages, a.record, a.compacted = history, next, true
	a.promptTokens, a.newBytes = tokensAfter, 0
	a.afterCompaction = true
	a.summary.Compactions++
}

// bytesPerToken is a typical value. It only decides when to compact; the budget
// uses a true upper bound instead.
const bytesPerToken = 3

// contextTokens estimates the size of the next prompt: the size reported for
// the last one plus what was appended since.
func (a *Agent) contextTokens() int { return a.promptTokens + a.newBytes/bytesPerToken }

// recentStart returns where the recent steps begin: the newest ones that fit in
// maxBytes, and at least one. A step starts at a message that is not a tool
// result, so a tool call is never separated from its results.
func recentStart(messages []llm.Message, first, maxBytes int) int {
	start := len(messages)
	for i := len(messages) - 1; i >= first; i-- {
		if messages[i].Role == "tool" {
			continue
		}
		if start < len(messages) && size(messages[i:]) > maxBytes {
			break
		}
		start = i
	}
	return start
}

func size(messages []llm.Message) int {
	total := 0
	for _, m := range messages {
		total += messageSize(m)
	}
	return total
}

func messageSize(m llm.Message) int {
	data, _ := json.Marshal(m) // a Message always encodes
	return len(data)
}

// with returns the record extended by the steps in messages. failed says which
// tool calls failed, by ID.
func (r record) with(messages []llm.Message, failed map[string]bool) record {
	r.files, r.steps = slices.Clone(r.files), slices.Clone(r.steps)
	results := map[string]string{}
	for _, m := range messages {
		if m.Role == "tool" {
			results[m.ToolCallID] = *m.Content
		}
	}
	for _, m := range messages {
		if m.Role == "user" {
			r.steps = append(r.steps, "Harness: "+clipMiddle(*m.Content, 150, 600))
		}
		if m.Role != "assistant" {
			continue
		}
		if m.Content != nil && strings.TrimSpace(*m.Content) != "" {
			r.steps = append(r.steps, "You said: "+clip(*m.Content, 400))
		}
		for _, call := range m.ToolCalls {
			r.addCall(call.Function, results[call.ID], failed[call.ID])
		}
	}
	total := 0
	for i := len(r.steps) - 1; i >= 0; i-- {
		if total += len(r.steps[i]); total > maxRecordBytes {
			r.dropped += i + 1
			r.steps = r.steps[i+1:]
			break
		}
	}
	return r
}

// addCall notes one tool call. Failures keep more of their output than
// successes, and file contents are left out because the files can be read again.
func (r *record) addCall(f llm.FunctionCall, result string, failed bool) {
	var args struct{ Path, Command, Query, Pattern string }
	json.Unmarshal([]byte(f.Arguments), &args) // on bad JSON the result explains the error

	outcome := "ok"
	switch {
	case failed:
		outcome = "FAILED: " + clipStart(result, 600)
	case f.Name == "bash":
		outcome = clipStart(result, 200)
	case f.Name == "write" || f.Name == "edit":
		if !slices.Contains(r.files, args.Path) {
			r.files = append(r.files, args.Path)
		}
	}
	what := clip(args.Command+args.Query+args.Pattern+" "+args.Path, 300)
	r.steps = append(r.steps, fmt.Sprintf("%s %s -> %s", f.Name, what, outcome))
}

func (r record) String() string {
	var b strings.Builder
	b.WriteString("PROGRESS RECORD. Your earlier steps on this task were removed to save space. Do not repeat what worked. Read a file again if you need its exact contents.\n")
	if len(r.files) > 0 {
		b.WriteString("\nFiles you wrote or edited:\n- " + strings.Join(r.files, "\n- ") + "\n")
	}
	b.WriteString("\nSteps, oldest first:\n")
	if r.dropped > 0 {
		fmt.Fprintf(&b, "- (%d older steps left out)\n", r.dropped)
	}
	for _, s := range r.steps {
		b.WriteString("- " + s + "\n")
	}
	return b.String()
}

// clipMiddle keeps the first head and the last tail bytes of s, on one line.
func clipMiddle(s string, head, tail int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= head+tail {
		return s
	}
	return strings.ToValidUTF8(s[:head]+"..."+s[len(s)-tail:], "")
}

// clipStart is clip for output, where the end matters most.
func clipStart(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return "..." + strings.ToValidUTF8(s[len(s)-n:], "")
	}
	return s
}

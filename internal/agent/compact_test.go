package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chaitu0608/cara/internal/llm"
	"github.com/chaitu0608/cara/internal/runlog"
)

func TestCompactionInALongRun(t *testing.T) {
	big := strings.Repeat("some file content ", 150)
	script := []any{
		callTools("first", "write", `{"path":"src/early.rs","content":"`+big+`"}`),
		callTools("broken", "bash", `{"command":"echo 'error[E0308]: mismatched types'; exit 101"}`),
	}
	for i := 0; i < 16; i++ {
		id := fmt.Sprintf("step%d", i)
		script = append(script, callTools(id, "write", `{"path":"src/`+id+`.rs","content":"`+big+`"}`, "bash", `{"command":"echo done `+id+`"}`))
	}
	script = append(script, say("TASK COMPLETE"))
	a, model := newAgent(t, script...)
	model.measure = true
	a.CompactAt = 8000

	s := a.Run(context.Background(), "the original task")
	if s.Result != Completed || s.Compactions < 2 {
		t.Fatalf("%s (%s), %d compactions, want at least 2", s.Result, s.Reason, s.Compactions)
	}

	compactions := 0
	for i, req := range model.requests {
		checkPairs(t, req.Messages)
		if i == 0 {
			continue
		}
		prev := model.requests[i-1]
		if !bytes.Equal(req.Tools, prev.Tools) || !bytes.Equal(req.Messages[0], prev.Messages[0]) || !bytes.Equal(req.Messages[1], prev.Messages[1]) {
			t.Fatalf("request %d: tools, system prompt or task changed", i)
		}
		if len(prev.Messages) == headMessages || bytes.Equal(req.Messages[2], prev.Messages[2]) {
			for j, m := range prev.Messages {
				if !bytes.Equal(m, req.Messages[j]) {
					t.Errorf("request %d: message %d changed without a compaction", i, j)
				}
			}
			continue
		}
		compactions++
		// The most recent step must still be there word for word.
		if last := req.Messages[len(req.Messages)-3]; !strings.Contains(string(last), fmt.Sprintf(`"step%d_0"`, i-3)) {
			t.Errorf("request %d: latest step missing after compaction: %.200s", i, last)
		}
	}
	if compactions != s.Compactions {
		t.Errorf("saw %d compactions in the requests, summary says %d", compactions, s.Compactions)
	}

	// Facts from before the first compaction must survive all later ones.
	var rec llm.Message
	if err := json.Unmarshal(model.requests[len(model.requests)-1].Messages[2], &rec); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"- src/early.rs\n", "FAILED: error[E0308]: mismatched types [exit 101]", "- src/step0.rs\n"} {
		if !strings.Contains(*rec.Content, want) {
			t.Errorf("record has no %q:\n%s", want, *rec.Content)
		}
	}
	if strings.Contains(*rec.Content, "some file content") {
		t.Error("record repeats file contents")
	}

	// The cost of compacting is visible in the log: a smaller prompt whose
	// tools, system prompt and task still come from the cache.
	data, err := os.ReadFile(filepath.Join(a.Log.Dir, "usage.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var before runlog.Request
	marked := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r runlog.Request
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r.AfterCompaction {
			marked++
			if r.Usage.PromptTokens >= before.Usage.PromptTokens || *r.Usage.CacheHitTokens == 0 || *r.Usage.CacheHitTokens >= *before.Usage.CacheHitTokens {
				t.Errorf("turn %d after compaction: %+v, before: %+v", r.Turn, r.Usage, before.Usage)
			}
		}
		before = r
	}
	if marked != s.Compactions {
		t.Errorf("%d requests marked after_compaction, want %d", marked, s.Compactions)
	}
	transcript, _ := os.ReadFile(filepath.Join(a.Log.Dir, "transcript.jsonl"))
	if n := strings.Count(string(transcript), `"event":"compaction"`); n != s.Compactions {
		t.Errorf("%d compaction events, want %d", n, s.Compactions)
	}
}

func TestNoCompactionWhenItWouldSaveLittle(t *testing.T) {
	a, model := newAgent(t, callTools("a", "ls", `{}`), callTools("b", "ls", `{}`), say("TASK COMPLETE"))
	a.CompactAt = 1 // always over the threshold
	if s := a.Run(context.Background(), "task"); s.Compactions != 0 || len(model.requests[2].Messages) != 6 {
		t.Fatalf("%d compactions, %d messages", s.Compactions, len(model.requests[2].Messages))
	}
}

func TestRecordStaysBounded(t *testing.T) {
	var r record
	for i := 0; i < 500; i++ {
		args := fmt.Sprintf(`{"command":"echo %d"}`, i)
		out := strings.Repeat("x", 1000) + "\n[exit 1]"
		r = r.with([]llm.Message{
			{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c", Function: llm.FunctionCall{Name: "bash", Arguments: args}}}},
			{Role: "tool", ToolCallID: "c", Content: &out},
		}, map[string]bool{"c": true})
	}
	text := r.String()
	if len(text) > maxRecordBytes+1000 || !strings.Contains(text, "echo 499") || r.dropped+len(r.steps) != 500 {
		t.Fatalf("%d bytes, %d dropped, %d kept", len(text), r.dropped, len(r.steps))
	}
}

// The warning about a repeated failure must not make the failure look like a
// success to the progress record.
func TestRecordKeepsRepeatedFailuresAsFailures(t *testing.T) {
	edit := `{"path":"missing.rs","old_text":"a","new_text":"b"}`
	script := []any{callTools("a", "edit", edit), callTools("b", "edit", edit), callTools("c", "edit", edit)}
	for i := 0; i < 4; i++ {
		script = append(script, callTools(fmt.Sprintf("w%d", i), "write", `{"path":"big.txt","content":"`+strings.Repeat("words ", 1500)+`"}`))
	}
	a, model := newAgent(t, append(script, say("TASK COMPLETE"))...)
	model.measure = true
	a.CompactAt = 8000
	if s := a.Run(context.Background(), "task"); s.Compactions == 0 {
		t.Fatal("the conversation was not compacted")
	}
	var rec llm.Message
	if err := json.Unmarshal(model.requests[len(model.requests)-1].Messages[2], &rec); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(*rec.Content, "missing.rs -> FAILED"); n != 3 || strings.Contains(*rec.Content, "- missing.rs\n") {
		t.Errorf("%d of 3 failed edits recorded as failures:\n%s", n, *rec.Content)
	}
}

// What the harness told the model, such as a failed check, is not in any tool
// result, so the record has to carry it.
func TestRecordKeepsMessagesFromTheHarness(t *testing.T) {
	said, told := "TASK COMPLETE", "The task is not complete. The harness ran its own check and it failed."
	text := record{}.with([]llm.Message{{Role: "assistant", Content: &said}, {Role: "user", Content: &told}}, nil).String()
	if !strings.Contains(text, "- You said: TASK COMPLETE\n- Harness: "+told+"\n") {
		t.Errorf("record:\n%s", text)
	}
}

// A long check command must not push its error out of the record.
func TestRecordKeepsTheEndOfALongHarnessMessage(t *testing.T) {
	told := fmt.Sprintf(checkFailed, strings.Repeat("long check command ", 60), "error[E0308]: mismatched types\n[exit 101]")
	text := record{}.with([]llm.Message{{Role: "user", Content: &told}}, nil).String()
	if !strings.Contains(text, "The task is not complete") || !strings.Contains(text, "E0308") {
		t.Errorf("record:\n%s", text)
	}
}

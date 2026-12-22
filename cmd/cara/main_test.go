package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/chaitu0608/cara/internal/llm"
)

func TestExitStatus(t *testing.T) {
	answer := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"`+answer+`"}}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`)
	}))
	defer srv.Close()
	real := llm.Endpoints["gateway"]
	llm.Endpoints["gateway"] = llm.Endpoint{BaseURL: srv.URL, Model: "test"}
	defer func() { llm.Endpoints["gateway"] = real }()

	dir := t.TempDir()
	task := filepath.Join(dir, "task.md")
	os.WriteFile(task, []byte("do it"), 0o600)
	os.MkdirAll(filepath.Join(dir, "used", "old"), 0o755)

	tests := []struct {
		name, key, answer, workspace string
		extra                        []string
		want                         int
		output                       string
	}{
		{"completed", "k", "TASK COMPLETE", "a", nil, exitCompleted, "Cache hit rate:  unavailable"},
		{"check passes", "k", "TASK COMPLETE", "g", []string{"-verify", "test -d ."}, exitCompleted, "the check passed"},
		{"check fails", "k", "TASK COMPLETE", "h", []string{"-verify", "exit 3"}, exitUnfinished, "the check failed 3 times"},
		{"failed", "k", "TASK FAILED", "b", nil, exitUnfinished, "failed"},
		{"budget too small", "k", "", "c", []string{"-budget", "0.0001"}, exitUnfinished, "budget exceeded"},
		{"budget above the credit", "k", "", "d", []string{"-budget", "6"}, exitSetup, "at most $5.00"},
		{"no key", "", "", "e", nil, exitSetup, "RESPAN_API_KEY"},
		{"used workspace", "k", "", "used", nil, exitSetup, "not empty"},
		{"existing files", "k", "TASK COMPLETE", "used", []string{"-existing"}, exitCompleted, "completed"},
		{"threshold above the context", "k", "", "i", []string{"-context-threshold", "900000"}, exitSetup, "context-threshold"},
		{"unknown endpoint", "k", "", "f", []string{"-endpoint", "https://example.com"}, exitSetup, "unknown endpoint"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("RESPAN_API_KEY", tt.key)
			answer = tt.answer
			var out bytes.Buffer
			args := append([]string{"-task", task, "-workspace", filepath.Join(dir, tt.workspace),
				"-runs", filepath.Join(t.TempDir(), "runs"), "-ledger", filepath.Join(dir, "ledger")}, tt.extra...)
			if got := run(args, &out, &out); got != tt.want {
				t.Errorf("exit status %d, want %d", got, tt.want)
			}
			if !strings.Contains(out.String(), tt.output) {
				t.Errorf("output has no %q:\n%s", tt.output, out.String())
			}
		})
	}
}

// Closing the terminal sends SIGHUP. Servers the model left running must not
// outlive the run.
func TestHangupCleansUp(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "ws", "pid")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"bash","arguments":"{\"command\":\"sleep 60 > /dev/null 2>&1 & echo $! > pid; sleep 20\"}"}}]}}]}`)
	}))
	defer srv.Close()
	real := llm.Endpoints["gateway"]
	llm.Endpoints["gateway"] = llm.Endpoint{BaseURL: srv.URL, Model: "test"}
	defer func() { llm.Endpoints["gateway"] = real }()
	t.Setenv("RESPAN_API_KEY", "k")
	task := filepath.Join(dir, "task.md")
	os.WriteFile(task, []byte("do it"), 0o600)

	guard := make(chan os.Signal, 1) // keeps the test alive if run ignores the signal
	signal.Notify(guard, syscall.SIGHUP)
	defer signal.Stop(guard)
	go func() {
		for {
			if data, _ := os.ReadFile(pidFile); len(data) > 0 {
				syscall.Kill(os.Getpid(), syscall.SIGHUP)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	var out bytes.Buffer
	start := time.Now()
	code := run([]string{"-task", task, "-workspace", filepath.Join(dir, "ws"), "-runs", filepath.Join(dir, "runs"), "-ledger", filepath.Join(dir, "ledger"), "-max-turns", "1"}, &out, &out)
	if code != exitUnfinished || time.Since(start) > 10*time.Second {
		t.Errorf("exit status %d after %s:\n%s", code, time.Since(start), out.String())
	}
	data, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	for i := 0; i < 40 && syscall.Kill(pid, 0) == nil; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if pid == 0 || syscall.Kill(pid, 0) == nil {
		t.Errorf("background process %d still runs", pid)
	}
}

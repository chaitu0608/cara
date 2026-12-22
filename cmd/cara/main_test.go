package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
		{"failed", "k", "TASK FAILED", "b", nil, exitUnfinished, "failed"},
		{"budget too small", "k", "", "c", []string{"-budget", "0.0001"}, exitUnfinished, "budget exceeded"},
		{"budget above the credit", "k", "", "d", []string{"-budget", "6"}, exitSetup, "at most $5.00"},
		{"no key", "", "", "e", nil, exitSetup, "RESPAN_API_KEY"},
		{"used workspace", "k", "", "used", nil, exitSetup, "not empty"},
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

func TestVerificationResults(t *testing.T) {
	for _, tt := range []struct {
		command string
		ok      bool
	}{{"exit 3", false}, {"test -f evidence", true}} {
		env, err := openWorkspace(options{workspace: t.TempDir(), commandTimeout: time.Minute}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		defer env.Cleanup()
		if err := os.WriteFile(filepath.Join(env.Root, "evidence"), []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
		_, ok := verify(context.Background(), env, tt.command)
		if ok != tt.ok {
			t.Errorf("%s: %v", tt.command, ok)
		}
	}
}

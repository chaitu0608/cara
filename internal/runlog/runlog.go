// Package runlog records a run: every message and event in transcript.jsonl,
// every model request in usage.jsonl, and the final numbers in summary.json.
package runlog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/chaitu0608/cara/internal/llm"
)

// Request is the record of one HTTP request to the model, successful or not.
type Request struct {
	Time            string `json:"time"`
	Turn            int    `json:"turn"`
	Attempt         int    `json:"attempt"`
	DurationMS      int64  `json:"duration_ms"`
	RespanLogID     string `json:"respan_log_id,omitempty"`
	FinishReason    string `json:"finish_reason,omitempty"`
	Error           string `json:"error,omitempty"`
	AfterCompaction bool   `json:"after_compaction,omitempty"` // first request with a compacted history

	RequestBytes int             `json:"request_bytes"`
	Usage        *llm.Usage      `json:"usage"`     // null when not reported
	RawUsage     json.RawMessage `json:"raw_usage"` // exactly what the API sent

	EstimatedCostUSD float64 `json:"estimated_cost_usd"`
	CostBasis        string  `json:"cost_basis"` // one of the Basis constants
}

const (
	BasisUsage     = "usage"      // worked out from reported tokens
	BasisWorstCase = "worst case" // may have been billed, so the whole reservation counts
	BasisNotBilled = "not billed" // refused, or never sent
)

// Log writes the files of one run.
type Log struct {
	Dir        string
	transcript *os.File
	usage      *os.File
	err        error
}

// Create makes a new directory for a run under parent.
func Create(parent string) (*Log, error) {
	dir := filepath.Join(parent, time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	l := &Log{Dir: dir}
	var err error
	if l.transcript, err = create(filepath.Join(dir, "transcript.jsonl")); err != nil {
		return nil, err
	}
	if l.usage, err = create(filepath.Join(dir, "usage.jsonl")); err != nil {
		return nil, err
	}
	return l, nil
}

// create makes a file only this user can read: the logs hold whatever the model
// read and wrote.
func create(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

// Event appends one line to the transcript.
func (l *Log) Event(kind string, data any) {
	l.write(l.transcript, map[string]any{"time": now(), "event": kind, "data": data})
}

// Request appends one line to the usage log.
func (l *Log) Request(r Request) {
	r.Time = now()
	l.write(l.usage, r)
}

func (l *Log) write(f *os.File, v any) {
	line, err := json.Marshal(v)
	if err == nil {
		_, err = f.Write(append(line, '\n'))
	}
	if err != nil && l.err == nil {
		l.err = fmt.Errorf("run log: %w", err)
	}
}

// Err returns the first write error. Spending that cannot be recorded must stop.
func (l *Log) Err() error { return l.err }

// Finish writes summary.json and closes the log.
func (l *Log) Finish(s Summary) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	l.transcript.Close()
	l.usage.Close()
	return os.WriteFile(filepath.Join(l.Dir, "summary.json"), append(data, '\n'), 0o600)
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

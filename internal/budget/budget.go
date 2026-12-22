// Package budget stops the harness from spending more than it is allowed to.
//
// Every paid request goes through two steps. Reserve books the most the request
// could cost before it is sent, and refuses if that could break a limit. Settle
// replaces the reservation with the cost worked out from the reported usage. A
// request that may have been billed without reporting usage keeps its full
// reservation, and so does one interrupted by a crash.
//
// Entries go to a file shared by all runs, so the total limit holds across them.
// These are estimates from list prices: only a spend limit on the Respan API key
// itself can be a hard guarantee.
package budget

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/chaitu0608/cara/internal/llm"
)

// TotalLimitUSD is the credit provided for the assignment, across all runs.
const TotalLimitUSD = 5.00

// Prices in US dollars per million tokens: DeepSeek's peak list prices for
// deepseek-flash (https://api-docs.deepseek.com/quick_start/pricing, read
// 2026-12-22). Off-peak is half, and Respan may charge less, so an estimate made
// with these leans high.
const (
	hitPrice    = 0.006
	missPrice   = 0.30
	outputPrice = 1.20
)

var (
	// ErrExceeded means a request was refused because it could break a limit.
	ErrExceeded = errors.New("budget exceeded")
	// ErrLedger means spending can no longer be recorded.
	ErrLedger = errors.New("ledger write failed")
)

// WorstCase is the most one request can cost. A token covers at least one byte,
// so the size of the request body bounds the prompt tokens, all assumed uncached.
func WorstCase(requestBytes, maxOutputTokens int) float64 {
	return (float64(requestBytes)*missPrice + float64(maxOutputTokens)*outputPrice) / 1e6
}

// Cost estimates the price of a finished request. Prompt tokens not reported as
// cache hits are charged as misses. ok is false when usage has no usable counts.
func Cost(u *llm.Usage) (usd float64, ok bool) {
	if u == nil || u.PromptTokens <= 0 || u.CompletionTokens < 0 {
		return 0, false
	}
	hits := 0
	if u.CacheHitTokens != nil {
		hits = min(max(*u.CacheHitTokens, 0), u.PromptTokens)
	}
	misses := u.PromptTokens - hits
	return (float64(hits)*hitPrice + float64(misses)*missPrice + float64(u.CompletionTokens)*outputPrice) / 1e6, true
}

// Ledger records spending. It is not safe for concurrent use.
type Ledger struct {
	file     *os.File
	runLimit float64
	total    float64 // settled costs plus open reservations, all runs
	run      float64 // the same, this run only
	next     int
	failed   error // first write error; nothing may be spent after it
}

// entry is one line of the file. Its USD amounts add up to the total.
type entry struct {
	Time string  `json:"time"`
	Type string  `json:"type"` // "reserve" or "settle"
	ID   int     `json:"id"`
	USD  float64 `json:"usd"` // for "settle", the change from the reserved amount
	Note string  `json:"note,omitempty"`
}

// Open reads the ledger at path, creating it if needed, and locks it until
// Close, so two runs cannot spend the same money. An unreadable ledger is an
// error: guessing what was spent is not safe.
func Open(path string, runLimit float64) (*Ledger, error) {
	if !(runLimit > 0 && runLimit <= TotalLimitUSD) {
		return nil, fmt.Errorf("budget must be above 0 and at most $%.2f", TotalLimitUSD)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("ledger: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("ledger: %w", err)
	}
	l := &Ledger{file: f, runLimit: runLimit}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("ledger %s is in use by another run: %w", path, err)
	}
	if err := l.load(); err != nil {
		f.Close()
		return nil, fmt.Errorf("ledger %s: %w", path, err)
	}
	return l, nil
}

func (l *Ledger) load() error {
	data, err := io.ReadAll(l.file)
	if err != nil {
		return err
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		return errors.New("last line is incomplete")
	}
	for i, line := range bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
		if len(data) == 0 {
			break
		}
		var e entry
		if err := json.Unmarshal(line, &e); err != nil {
			return fmt.Errorf("line %d: %w", i+1, err)
		}
		l.total += e.USD
		l.next = max(l.next, e.ID)
	}
	return nil
}

// Reservation is money set aside for one request.
type Reservation struct {
	id  int
	USD float64
}

// Reserve sets usd aside, or returns ErrExceeded if a limit could be broken.
func (l *Ledger) Reserve(usd float64) (Reservation, error) {
	if l.failed != nil {
		return Reservation{}, l.failed
	}
	if l.run+usd > l.runLimit {
		return Reservation{}, fmt.Errorf("%w: this run used $%.4f of $%.2f and the next request could cost $%.4f", ErrExceeded, l.run, l.runLimit, usd)
	}
	if l.total+usd > TotalLimitUSD {
		return Reservation{}, fmt.Errorf("%w: all runs used $%.4f of $%.2f and the next request could cost $%.4f", ErrExceeded, l.total, TotalLimitUSD, usd)
	}
	l.next++
	r := Reservation{id: l.next, USD: usd}
	return r, l.append(entry{Type: "reserve", ID: r.id, USD: usd})
}

// Settle replaces a reservation with the request's cost.
func (l *Ledger) Settle(r Reservation, usd float64, note string) error {
	if l.failed != nil {
		return l.failed
	}
	return l.append(entry{Type: "settle", ID: r.id, USD: usd - r.USD, Note: note})
}

// append writes e to disk before counting it, so nothing is ever sent on the
// strength of a reservation that a crash could lose.
func (l *Ledger) append(e entry) error {
	e.Time = time.Now().UTC().Format(time.RFC3339)
	line, err := json.Marshal(e)
	if err == nil {
		_, err = l.file.Write(append(line, '\n'))
	}
	if err == nil {
		err = l.file.Sync()
	}
	if err != nil {
		l.failed = fmt.Errorf("%w: %w", ErrLedger, err)
		return l.failed
	}
	l.total += e.USD
	l.run += e.USD
	return nil
}

// Total is the estimated spend of all runs, open reservations included.
func (l *Ledger) Total() float64 { return l.total }

// Run is the estimated spend of this run, open reservations included.
func (l *Ledger) Run() float64 { return l.run }

func (l *Ledger) Close() error { return l.file.Close() }

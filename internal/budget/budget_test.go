package budget

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/chaitu0608/cara/internal/llm"
)

func open(t *testing.T, path string, limit float64) *Ledger {
	t.Helper()
	l, err := Open(path, limit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestReserveRefusesWhatCouldExceedTheRunLimit(t *testing.T) {
	l := open(t, filepath.Join(t.TempDir(), "ledger"), 1)
	r, err := l.Reserve(0.9)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Reserve(0.2); !errors.Is(err, ErrExceeded) {
		t.Fatalf("err = %v, want ErrExceeded", err)
	}
	if err := l.Settle(r, 0.1, "usage"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Reserve(0.2); err != nil {
		t.Fatalf("settling should have freed the money: %v", err)
	}
}

func TestTotalLimitHoldsAcrossRunsAndCrashes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger")
	first := open(t, path, 5)
	r, _ := first.Reserve(2)
	first.Settle(r, 1, "usage")
	first.Reserve(3) // never settled, as if the process had died here
	if _, err := Open(path, 5); err == nil {
		t.Fatal("a second run could open the ledger while the first was using it")
	}
	first.Close()

	second := open(t, path, 5)
	if !near(second.Total(), 4) || second.Run() != 0 {
		t.Fatalf("total %v run %v, want 4 and 0", second.Total(), second.Run())
	}
	if _, err := second.Reserve(1.5); !errors.Is(err, ErrExceeded) {
		t.Fatalf("err = %v, want ErrExceeded", err)
	}
}

func TestLedgerFailsClosed(t *testing.T) {
	for name, content := range map[string]string{
		"corrupt line":    "not json\n",
		"incomplete line": `{"type":"reserve","id":1,"usd":1}` + "\n" + `{"type":"res`,
	} {
		path := filepath.Join(t.TempDir(), "ledger")
		os.WriteFile(path, []byte(content), 0o600)
		if _, err := Open(path, 1); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	l := open(t, filepath.Join(t.TempDir(), "ledger"), 1)
	l.file.Close() // every write fails from here on
	if _, err := l.Reserve(0.1); err == nil {
		t.Error("reserved money that could not be recorded")
	}
	for _, limit := range []float64{0, -1, 5.01, math.NaN()} {
		if _, err := Open(filepath.Join(t.TempDir(), "ledger"), limit); err == nil {
			t.Errorf("limit %v accepted", limit)
		}
	}
}

func TestCost(t *testing.T) {
	hits, all := 900_000, 5_000_000
	tests := []struct {
		name  string
		usage *llm.Usage
		want  float64
		ok    bool
	}{
		{"with hits", &llm.Usage{PromptTokens: 1_000_000, CompletionTokens: 100_000, CacheHitTokens: &hits}, 0.0054 + 0.03 + 0.12, true},
		{"hits unknown are charged as misses", &llm.Usage{PromptTokens: 1_000_000}, 0.30, true},
		{"impossible hits are capped", &llm.Usage{PromptTokens: 1_000_000, CacheHitTokens: &all}, 0.006, true},
		{"no usage", nil, 0, false},
		{"empty usage", &llm.Usage{}, 0, false},
	}
	for _, tt := range tests {
		if got, ok := Cost(tt.usage); !near(got, tt.want) || ok != tt.ok {
			t.Errorf("%s: got %v %v, want %v %v", tt.name, got, ok, tt.want, tt.ok)
		}
	}
	if got := WorstCase(1_000_000, 100_000); !near(got, 0.42) {
		t.Errorf("WorstCase = %v, want 0.42", got)
	}
}

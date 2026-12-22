package runlog

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chaitu0608/cara/internal/llm"
)

func usage(prompt, hit, miss int) *llm.Usage {
	return &llm.Usage{PromptTokens: prompt, CompletionTokens: 10, CacheHitTokens: &hit, CacheMissTokens: &miss}
}

func TestHitRateIsWeightedByTokens(t *testing.T) {
	var s Summary
	s.AddUsage(usage(100, 0, 100))   // 0%
	s.AddUsage(usage(9900, 9900, 0)) // 100%; the average of the two would be 50%
	if s.CacheHitRate == nil || math.Abs(*s.CacheHitRate-0.99) > 1e-9 {
		t.Fatalf("rate = %v, want 0.99", s.CacheHitRate)
	}
	if s.InputTokens != 10000 || s.OutputTokens != 20 {
		t.Fatalf("tokens = %d in, %d out", s.InputTokens, s.OutputTokens)
	}
}

func TestMissingCacheDataIsNotCountedAsMisses(t *testing.T) {
	var s Summary
	hitOnly := 50
	s.AddUsage(&llm.Usage{PromptTokens: 100, CacheHitTokens: &hitOnly})
	s.AddUsage(nil)
	if s.CacheHitRate != nil || s.CacheMissTokens != 0 || s.RepliesWithoutCacheData != 2 || s.RepliesWithoutUsage != 1 {
		t.Fatalf("summary = %+v", s)
	}
	var out strings.Builder
	s.Print(&out)
	if !strings.Contains(out.String(), "unavailable") {
		t.Errorf("printed %s", out.String())
	}

	s.AddUsage(usage(100, 80, 20))
	if s.CacheHitRate == nil || *s.CacheHitRate != 0.8 {
		t.Fatalf("rate = %v, want 0.8 from the one reply that reported it", s.CacheHitRate)
	}

	var zero Summary
	zero.AddUsage(usage(100, 0, 100))
	if zero.CacheHitRate == nil || *zero.CacheHitRate != 0 {
		t.Fatalf("rate = %v, want a measured 0", zero.CacheHitRate)
	}
}

func TestLogFiles(t *testing.T) {
	l, err := Create(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"prompt_tokens":5,"extra":[1,2]}`
	l.Event("message", map[string]string{"role": "user"})
	l.Request(Request{Turn: 1, RespanLogID: "log-1", RawUsage: json.RawMessage(raw), CostBasis: BasisUsage})
	if err := l.Finish(Summary{Result: "completed"}); err != nil || l.Err() != nil {
		t.Fatal(err, l.Err())
	}
	for file, want := range map[string]string{
		"transcript.jsonl": `"event":"message"`,
		"usage.jsonl":      `"raw_usage":` + raw,
		"summary.json":     `"cache_hit_rate": null`,
	} {
		data, err := os.ReadFile(filepath.Join(l.Dir, file))
		if err != nil || !strings.Contains(string(data), want) {
			t.Errorf("%s: %v\n%s", file, err, data)
		}
	}
	l.Event("late", nil) // the files are closed, so this must be noticed
	if l.Err() == nil {
		t.Error("a failed write was not reported")
	}
}

// A transcript holds everything the model read, so other users must not see it.
func TestLogsArePrivate(t *testing.T) {
	l, err := Create(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Finish(Summary{}); err != nil {
		t.Fatal(err)
	}
	filepath.WalkDir(l.Dir, func(p string, d os.DirEntry, err error) error {
		if st, _ := d.Info(); err != nil || st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: mode %v, %v", p, st.Mode(), err)
		}
		return nil
	})
}

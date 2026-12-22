package runlog

import (
	"fmt"
	"io"

	"github.com/chaitu0608/cara/internal/llm"
)

// Summary holds the final numbers of a run.
type Summary struct {
	Result       string `json:"result"` // "completed", "failed" or "stopped"
	Reason       string `json:"reason"`
	Verified     *bool  `json:"verified,omitempty"` // outcome of the last check; absent when none ran
	FinalMessage string `json:"final_message,omitempty"`

	Endpoint         string  `json:"endpoint"`
	Model            string  `json:"model"`
	Revision         string  `json:"revision,omitempty"` // commit CARA was built from
	StartedAt        string  `json:"started_at"`
	WallClockSeconds float64 `json:"wall_clock_seconds"`

	Turns           int `json:"turns"`
	Requests        int `json:"requests"` // turns plus failed attempts
	ToolCalls       int `json:"tool_calls"`
	FailedToolCalls int `json:"failed_tool_calls"`
	Compactions     int `json:"compactions"`

	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`

	// Cache totals cover only the replies that reported both cache fields.
	// The others are counted below, never as hits or misses.
	CacheHitTokens          int      `json:"cache_hit_tokens"`
	CacheMissTokens         int      `json:"cache_miss_tokens"`
	CacheHitRate            *float64 `json:"cache_hit_rate"` // null when nothing was reported
	RepliesWithoutCacheData int      `json:"replies_without_cache_data"`
	RepliesWithoutUsage     int      `json:"replies_without_usage"`

	// An estimate from peak list prices, not what the gateway billed.
	EstimatedCostUSD    float64 `json:"estimated_cost_usd"`
	EstimatedAllRunsUSD float64 `json:"estimated_all_runs_usd"`
}

// AddUsage adds the usage of one reply to the totals.
func (s *Summary) AddUsage(u *llm.Usage) {
	if u == nil {
		s.RepliesWithoutUsage++
		s.RepliesWithoutCacheData++
		return
	}
	s.InputTokens += u.PromptTokens
	s.OutputTokens += u.CompletionTokens
	if u.CacheHitTokens == nil || u.CacheMissTokens == nil {
		s.RepliesWithoutCacheData++
		return
	}
	s.CacheHitTokens += *u.CacheHitTokens
	s.CacheMissTokens += *u.CacheMissTokens
	// The rate comes from the summed tokens. Averaging each request's rate
	// would let a tiny request count as much as a huge one.
	if total := s.CacheHitTokens + s.CacheMissTokens; total > 0 {
		rate := float64(s.CacheHitTokens) / float64(total)
		s.CacheHitRate = &rate
	}
}

// Print writes the summary for a person to read.
func (s *Summary) Print(w io.Writer) {
	rate := "unavailable (the API reported no cache data)"
	if s.CacheHitRate != nil {
		rate = fmt.Sprintf("%.2f%% (%d hit / %d miss)", 100**s.CacheHitRate, s.CacheHitTokens, s.CacheMissTokens)
		if s.RepliesWithoutCacheData > 0 {
			rate += fmt.Sprintf(", excluding %d replies without cache data", s.RepliesWithoutCacheData)
		}
	}
	fmt.Fprintf(w, `
Result:          %s (%s)
Cache hit rate:  %s
Input tokens:    %d
Output tokens:   %d
Turns:           %d (%d requests, %d tool calls of which %d failed, %d compactions)
Wall clock:      %.0fs
Estimated cost:  $%.4f this run, $%.4f all runs (peak list prices, not the gateway's bill)
Endpoint:        %s, model %s
`, s.Result, s.Reason, rate, s.InputTokens, s.OutputTokens, s.Turns, s.Requests, s.ToolCalls, s.FailedToolCalls, s.Compactions,
		s.WallClockSeconds, s.EstimatedCostUSD, s.EstimatedAllRunsUSD, s.Endpoint, s.Model)
}

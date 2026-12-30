package tokenuse

// Codex and the CLIs that write its rollouts (traex): each model request ends with an event_msg token_count whose
// info has the request's usage (last_token_usage) and the session's running total (total_token_usage); the model is
// the latest turn_context's. Codex repeats a token_count with a rate-limit update (same totals): only a grown total
// is a new request. The wire parsing lives in tokenuse/usageparse.

// CodexCounts are a token_count's usage as Codex writes it. Its input includes what was read from and written to the
// cache (Codex takes both out for its own count of fresh input); its output includes the reasoning.
type CodexCounts struct {
	Input      int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"`
	Reasoning  int64 `json:"reasoning_output_tokens"`
	Total      int64 `json:"total_tokens"`
}

// Tokens are the counts in the four kinds: input without the cached and cache-written parts, cached input as cache
// reads, cache writes, output (reasoning included).
func (c CodexCounts) Tokens() Tokens {
	in := max(c.Input, 0)
	cr := max(c.Cached, 0)
	cw := max(c.CacheWrite, 0)
	if cr >= in {
		in = 0
	} else {
		in -= cr
	}
	if cw >= in {
		in = 0
	} else {
		in -= cw
	}
	return Tokens{
		Input:      in,
		CacheRead:  cr,
		CacheWrite: cw,
		Output:     max(c.Output, 0),
		Reasoning:  max(c.Reasoning, 0),
	}
}

// CodexInfo is a token_count's info.
type CodexInfo struct {
	Total              CodexCounts `json:"total_token_usage"`
	Last               CodexCounts `json:"last_token_usage"`
	ModelContextWindow int         `json:"model_context_window"`
}

// NewCodexInfo returns an empty info shape for an adapter to scan into.
func NewCodexInfo() CodexInfo { return CodexInfo{} }

// CodexTotal keeps a rollout's running total: Grew says whether a token_count's total is a new request's.
type CodexTotal struct{ last int64 }

// Grew takes a token_count's running total: true when it grew, a new request (and it is the latest now).
func (c *CodexTotal) Grew(total int64) bool {
	if total <= c.last {
		return false
	}
	c.last = total
	return true
}

// CodexTotalFrom is a rollout's running total known to be last so far (read back from the lines before a window).
func CodexTotalFrom(last int64) CodexTotal { return CodexTotal{last: last} }

// Last is the latest running total.
func (c CodexTotal) Last() int64 { return c.last }

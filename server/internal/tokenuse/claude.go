package tokenuse

import "math"

// Claude Code: each reply line (type "assistant") carries its request's usage in message.usage, and a reply is a
// line per content block, each repeating the usage (up to 2.1.306 with the output generated so far, more on each later
// line). A request counts once, at the most its lines said; message.id names it. The wire parsing lives in
// tokenuse/usageparse.

// ClaudeUsage is a reply line's message.usage as Claude Code writes it.
type ClaudeUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreation            *struct {
		Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	Speed string `json:"speed"` // "fast": Claude Code's fast mode
}

// NewClaudeUsage returns an empty usage shape for an adapter to scan into.
func NewClaudeUsage() ClaudeUsage { return ClaudeUsage{} }

// ClaudeTokens is a reply line's request usage: ok is false for one that counts none: no usage, all zeros (a
// gateway's on a turn's other replies), or a reply Claude Code wrote itself for a failed request (model "<synthetic>",
// isApiErrorMessage).
func ClaudeTokens(model string, u *ClaudeUsage, apiError bool) (t Tokens, fast, ok bool) {
	if u == nil || apiError || model == "<synthetic>" {
		return Tokens{}, false, false
	}
	t = Tokens{
		Input:      max(u.InputTokens, 0),
		Output:     max(u.OutputTokens, 0),
		CacheRead:  max(u.CacheReadInputTokens, 0),
		CacheWrite: max(u.CacheCreationInputTokens, 0),
	}
	if u.CacheCreation != nil {
		t.CacheWrite1h = max(u.CacheCreation.Ephemeral1h, 0)
	}
	return t, u.Speed == "fast", t.Input > 0 || t.Output > 0 || t.CacheRead > 0 || t.CacheWrite > 0
}

// Request follows the request a run of Claude Code reply lines belongs to, so that each request counts once: a later
// line adds what grew, and the request's lines add up to its last (largest) usage.
type Request struct {
	id  string
	got Tokens // the most of each count its lines gave so far
}

// Add returns what a line of request id with usage u adds to what the request's earlier lines gave; ok is false when
// it adds nothing (a repeat). A line without an id is a request of its own.
func (r *Request) Add(id string, u Tokens) (Tokens, bool) {
	if id == "" || id != r.id {
		r.id, r.got = id, Tokens{}
	}
	u = clampNonNegTokens(u)
	g := &r.got
	var add Tokens
	if u.Input > g.Input {
		add.Input = u.Input - g.Input
		g.Input = u.Input
	}
	if u.Output > g.Output {
		add.Output = u.Output - g.Output
		g.Output = u.Output
	}
	if u.CacheRead > g.CacheRead {
		add.CacheRead = u.CacheRead - g.CacheRead
		g.CacheRead = u.CacheRead
	}
	if u.CacheWrite > g.CacheWrite {
		add.CacheWrite = u.CacheWrite - g.CacheWrite
		g.CacheWrite = u.CacheWrite
	}
	if u.CacheWrite1h > g.CacheWrite1h {
		add.CacheWrite1h = u.CacheWrite1h - g.CacheWrite1h
		g.CacheWrite1h = u.CacheWrite1h
	}
	return add, !add.Zero()
}

// ID is the request the lines so far belong to ("" for none, or one without an id).
func (r Request) ID() string { return r.id }

// Got is the most of each count the request's lines gave so far.
func (r Request) Got() Tokens { return r.got }

// Merge raises what r's lines gave to the most of o's: o is what earlier lines of the same request gave.
func (r *Request) Merge(o Request) { r.got.raise(o.got) }

// Saturated is request id after a line no later line of it adds to: the request's usage is already counted.
func Saturated(id string) Request {
	return Request{id: id, got: Tokens{Input: math.MaxInt64, Output: math.MaxInt64, CacheRead: math.MaxInt64,
		CacheWrite: math.MaxInt64, CacheWrite1h: math.MaxInt64}}
}

func clampNonNegTokens(u Tokens) Tokens {
	return Tokens{
		Input:        max(u.Input, 0),
		Output:       max(u.Output, 0),
		CacheRead:    max(u.CacheRead, 0),
		CacheWrite:   max(u.CacheWrite, 0),
		CacheWrite1h: max(u.CacheWrite1h, 0),
		Reasoning:    max(u.Reasoning, 0),
	}
}

// raise raises each count of g to u's where u's is larger.
func (g *Tokens) raise(u Tokens) {
	u = clampNonNegTokens(u)
	g.Input, g.Output, g.CacheRead = max(g.Input, u.Input), max(g.Output, u.Output), max(g.CacheRead, u.CacheRead)
	g.CacheWrite, g.CacheWrite1h = max(g.CacheWrite, u.CacheWrite), max(g.CacheWrite1h, u.CacheWrite1h)
}

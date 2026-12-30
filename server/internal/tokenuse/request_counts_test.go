package tokenuse_test

import (
	"math"
	"testing"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

func makeTokens(in, out, cr, cw, cw1h, reas int64) tokenuse.Tokens {
	t := tokenuse.NewTokens()
	t.Input = in
	t.Output = out
	t.CacheRead = cr
	t.CacheWrite = cw
	t.CacheWrite1h = cw1h
	t.Reasoning = reas
	return t
}

func makeCodexCounts(in, cached, cw, out, reas int64) tokenuse.CodexCounts {
	var c tokenuse.CodexCounts
	c.Input = in
	c.Cached = cached
	c.CacheWrite = cw
	c.Output = out
	c.Reasoning = reas
	return c
}

func TestClaudeTokensClampsNegativeFields(t *testing.T) {
	u := tokenuse.NewClaudeUsage()
	u.InputTokens = -2
	u.OutputTokens = 10
	u.CacheReadInputTokens = -50
	u.CacheCreationInputTokens = -30
	u.CacheCreation = &struct {
		Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
	}{Ephemeral1h: -7}
	u.Speed = "fast"

	got, fast, ok := tokenuse.ClaudeTokens("claude-opus-5-5", &u, false)
	if !ok || !fast {
		t.Fatalf("ClaudeTokens = (%+v, fast=%v, ok=%v), want ok=true, fast=true", got, fast, ok)
	}
	want := makeTokens(0, 10, 0, 0, 0, 0)
	if got != want {
		t.Fatalf("ClaudeTokens = %+v, want %+v", got, want)
	}

	// All negative or zero fields must clamp to zero and report ok=false.
	allNeg := tokenuse.NewClaudeUsage()
	allNeg.InputTokens = -1
	allNeg.OutputTokens = -2
	allNeg.CacheReadInputTokens = math.MinInt64
	allNeg.CacheCreationInputTokens = -4
	allNeg.CacheCreation = &struct {
		Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
	}{Ephemeral1h: -9}

	got, fast, ok = tokenuse.ClaudeTokens("claude-opus-5-5", &allNeg, false)
	if ok || fast || !got.Zero() {
		t.Fatalf("all negative ClaudeTokens = (%+v, fast=%v, ok=%v), want zero and ok=false", got, fast, ok)
	}
}

func TestRequestAddNoWraparoundAndSaturated(t *testing.T) {
	// Saturated request must never emit tokens on negative, min, or MaxInt64 inputs.
	sat := tokenuse.Saturated("m1")
	for _, u := range []tokenuse.Tokens{
		makeTokens(-2, 10, 0, 0, 0, 0),
		makeTokens(math.MinInt64, math.MinInt64, -1, -1, -1, 0),
		makeTokens(math.MaxInt64, math.MaxInt64, math.MaxInt64, math.MaxInt64, math.MaxInt64, 0),
	} {
		add, ok := sat.Add("m1", u)
		if ok || !add.Zero() {
			t.Fatalf("Saturated.Add(%+v) = (%+v, %v), want zero and ok=false", u, add, ok)
		}
		if sat.Got() != tokenuse.Saturated("m1").Got() {
			t.Fatalf("Saturated.Got() mutated to %+v", sat.Got())
		}
	}

	// Negative fields on fresh/active requests must clamp to 0 and not corrupt r.Got().
	var r tokenuse.Request
	if add, ok := r.Add("m2", makeTokens(-5, 3, -10, -20, -1, 0)); !ok || add != makeTokens(0, 3, 0, 0, 0, 0) {
		t.Fatalf("first Add = (%+v, %v), want Output=3", add, ok)
	}
	if r.Got() != makeTokens(0, 3, 0, 0, 0, 0) {
		t.Fatalf("Got() = %+v, want Output=3", r.Got())
	}
	if add, ok := r.Add("m2", makeTokens(4, -1, 0, 7, 7, 0)); !ok || add != makeTokens(4, 0, 0, 7, 7, 0) {
		t.Fatalf("second Add = (%+v, %v)", add, ok)
	}
	if r.Got() != makeTokens(4, 3, 0, 7, 7, 0) {
		t.Fatalf("Got() after second Add = %+v", r.Got())
	}

	// Merging a request fed negative values keeps Got non-negative and subsequent Add exact.
	var prev tokenuse.Request
	prev.Add("m2", makeTokens(-100, 5, -50, 0, 0, 0))
	var merged tokenuse.Request
	merged.Add("m2", tokenuse.NewTokens())
	merged.Merge(prev)
	if add, ok := merged.Add("m2", makeTokens(2, 8, 0, 0, 0, 0)); !ok || add != makeTokens(2, 3, 0, 0, 0, 0) {
		t.Fatalf("merged Add = (%+v, %v), want Input=2, Output=3", add, ok)
	}
}

func TestCodexCountsClampsAndSaturatesWithoutOverflow(t *testing.T) {
	cases := []struct {
		name string
		c    tokenuse.CodexCounts
		want tokenuse.Tokens
	}{
		{
			name: "negative cached does not inflate input",
			c:    makeCodexCounts(10, -50, 0, 5, 0),
			want: makeTokens(10, 5, 0, 0, 0, 0),
		},
		{
			name: "negative cache write does not inflate input",
			c:    makeCodexCounts(10, 0, -20, 5, 0),
			want: makeTokens(10, 5, 0, 0, 0, 0),
		},
		{
			name: "all negative fields clamp to zero",
			c:    makeCodexCounts(-10, -50, -20, -1, -3),
			want: tokenuse.NewTokens(),
		},
		{
			name: "MaxInt64 cached and cache write do not wrap input",
			c:    makeCodexCounts(0, math.MaxInt64, math.MaxInt64, 1, 0),
			want: makeTokens(0, 1, math.MaxInt64, math.MaxInt64, 0, 0),
		},
		{
			name: "positive input minus MaxInt64 cached and cache write saturates at zero",
			c:    makeCodexCounts(100, math.MaxInt64, 10, 2, 0),
			want: makeTokens(0, 2, math.MaxInt64, 10, 0, 0),
		},
		{
			name: "MinInt64 input with MaxInt64 cached clamps safely",
			c:    makeCodexCounts(math.MinInt64, math.MaxInt64, math.MinInt64, math.MinInt64, math.MinInt64),
			want: makeTokens(0, 0, math.MaxInt64, 0, 0, 0),
		},
		{
			name: "normal subtraction",
			c:    makeCodexCounts(800, 500, 200, 100, 60),
			want: makeTokens(100, 100, 500, 200, 0, 60),
		},
	}

	for _, tc := range cases {
		if got := tc.c.Tokens(); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

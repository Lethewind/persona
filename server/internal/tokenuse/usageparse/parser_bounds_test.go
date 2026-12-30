package usageparse

import (
	"math"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

func TestClaudeParserFastSlowNegativeParity(t *testing.T) {
	// Fast path (plain strings) vs slow path (escaped id triggers json.Unmarshal fallback).
	cases := []struct {
		name     string
		fastLine string
		slowLine string
		wantOK   bool
		wantTok  wantTok
		wantFast bool
	}{
		{
			name:     "negative input with positive output",
			fastLine: `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":-100,"cache_read_input_tokens":-5,"cache_creation_input_tokens":-2,"output_tokens":5,"cache_creation":{"ephemeral_1h_input_tokens":-3}}}}`,
			slowLine: `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","message":{"id":"m\u0031","model":"claude-opus-5-5","usage":{"input_tokens":-100,"cache_read_input_tokens":-5,"cache_creation_input_tokens":-2,"output_tokens":5,"cache_creation":{"ephemeral_1h_input_tokens":-3}}}}`,
			wantOK:   true,
			wantTok:  wantTok{out: 5},
		},
		{
			name:     "all negative usage fields rejected on both paths",
			fastLine: `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","message":{"id":"m2","model":"claude-opus-5-5","usage":{"input_tokens":-100,"cache_read_input_tokens":-5,"cache_creation_input_tokens":-2,"output_tokens":-1,"speed":"fast"}}}`,
			slowLine: `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","message":{"id":"m\u0032","model":"claude-opus-5-5","usage":{"input_tokens":-100,"cache_read_input_tokens":-5,"cache_creation_input_tokens":-2,"output_tokens":-1,"speed":"fast"}}}`,
			wantOK:   false,
		},
		{
			name:     "fast mode with clamped negative input",
			fastLine: `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","message":{"id":"m3","model":"claude-opus-5-5","usage":{"input_tokens":-10,"output_tokens":7,"speed":"fast"}}}`,
			slowLine: `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","message":{"id":"m\u0033","model":"claude-opus-5-5","usage":{"input_tokens":-10,"output_tokens":7,"speed":"fast"}}}`,
			wantOK:   true,
			wantTok:  wantTok{out: 7},
			wantFast: true,
		},
	}

	for _, tc := range cases {
		// Verify claudeReply fast and slow paths match identically.
		fts, fid, fmodel, ftok, ffast, fok, fhandled := claudeReplyFast([]byte(tc.fastLine))
		if !fhandled {
			t.Fatalf("%s: expected fast path to handle %s", tc.name, tc.fastLine)
		}
		sts, sid, smodel, stok, sfast, sok := claudeReplySlow([]byte(tc.slowLine))
		if fok != tc.wantOK || sok != tc.wantOK {
			t.Fatalf("%s: ok=(fast=%v, slow=%v), want %v", tc.name, fok, sok, tc.wantOK)
		}
		if ftok != stok || ffast != sfast || !fts.Equal(sts) || fid != sid || fmodel != smodel {
			t.Fatalf("%s: fast/slow mismatch: fast=(%v,%q,%q,%+v,%v) slow=(%v,%q,%q,%+v,%v)",
				tc.name, fts, fid, fmodel, ftok, ffast, sts, sid, smodel, stok, sfast)
		}
		if tc.wantOK && (!sameTok(ftok, tc.wantTok) || ffast != tc.wantFast) {
			t.Fatalf("%s: got (%+v, fast=%v), want (%+v, fast=%v)", tc.name, ftok, ffast, tc.wantTok, tc.wantFast)
		}

		// Verify ClaudeParser().Line produces identical records on fast and slow lines.
		fp := ClaudeParser()
		sp := ClaudeParser()
		fr, fpOK := fp.Line([]byte(tc.fastLine))
		sr, spOK := sp.Line([]byte(tc.slowLine))
		if fpOK != tc.wantOK || spOK != tc.wantOK || fr != sr {
			t.Fatalf("%s: parser mismatch fast=(%+v,%v) slow=(%+v,%v) wantOK=%v", tc.name, fr, fpOK, sr, spOK, tc.wantOK)
		}
	}
}

func TestTimeNanosBounds(t *testing.T) {
	if got := timeNanos(time.Time{}); got != 0 {
		t.Fatalf("zero time = %d, want 0", got)
	}
	minT := time.Unix(0, math.MinInt64).UTC()
	maxT := time.Unix(0, math.MaxInt64).UTC()
	if got := timeNanos(minT); got != math.MinInt64 {
		t.Fatalf("minUnixNanoTime = %d, want %d", got, int64(math.MinInt64))
	}
	if got := timeNanos(maxT); got != math.MaxInt64 {
		t.Fatalf("maxUnixNanoTime = %d, want %d", got, int64(math.MaxInt64))
	}
	if got := timeNanos(minT.Add(-time.Nanosecond)); got != 0 {
		t.Fatalf("minUnixNanoTime - 1ns = %d, want 0", got)
	}
	if got := timeNanos(maxT.Add(time.Nanosecond)); got != 0 {
		t.Fatalf("maxUnixNanoTime + 1ns = %d, want 0", got)
	}
	if got := timeNanos(time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)); got != 0 {
		t.Fatalf("year 9999 = %d, want 0", got)
	}
	if got := timeNanos(time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC)); got != 0 {
		t.Fatalf("year 1600 = %d, want 0", got)
	}
}

func TestParsersOutOfRangeTimestampsReturnZeroTimeNanos(t *testing.T) {
	// ClaudeParser (year 9999 and year 1600)
	for _, ts := range []string{"9999-01-01T00:00:00Z", "1600-01-01T00:00:00Z"} {
		cp := ClaudeParser()
		r, ok := cp.Line([]byte(`{"type":"assistant","timestamp":"` + ts + `","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":5,"output_tokens":5}}}`))
		if !ok || r.TimeNanos != 0 {
			t.Fatalf("ClaudeParser(%s) = (%+v, %v), want ok=true TimeNanos=0", ts, r, ok)
		}
	}

	// CodexParser (year 9999 and year 1600)
	for _, ts := range []string{"9999-01-01T00:00:00Z", "1600-01-01T00:00:00Z"} {
		xp := CodexParser(tokenuse.Codex)
		r, ok := xp.Line([]byte(`{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":10},"last_token_usage":{"input_tokens":10,"cached_input_tokens":-50,"output_tokens":5}}}}`))
		if !ok || r.TimeNanos != 0 || r.Input != 10 {
			t.Fatalf("CodexParser(%s) = (%+v, %v), want ok=true TimeNanos=0 Input=10", ts, r, ok)
		}
	}

	// PiParser (overflowing int64 millisecond timestamps and out-of-range RFC3339)
	for _, line := range []string{
		`{"type":"usage","id":"u1","timestamp":9999999999999999,"usage":{"input":10}}`,
		`{"type":"usage","id":"u2","timestamp":-9999999999999999,"usage":{"input":10}}`,
		`{"type":"usage","id":"u3","timestamp":"9999-01-01T00:00:00Z","usage":{"input":10}}`,
		`{"type":"usage","id":"u4","timestamp":"1600-01-01T00:00:00Z","usage":{"input":10}}`,
	} {
		pp := PiParser(tokenuse.Omp)
		r, ok := pp.Line([]byte(line))
		if !ok || r.TimeNanos != 0 {
			t.Fatalf("PiParser(%s) = (%+v, %v), want ok=true TimeNanos=0", line, r, ok)
		}
	}

	// NewAgyParser (year 9999 and year 1600)
	for _, ts := range []string{"9999-01-01T00:00:00Z", "1600-01-01T00:00:00Z"} {
		ap := NewAgyParser()
		r, ok := ap.Line([]byte(`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts + `","model":"gemini-4-neon-medium","input_tokens":10,"output_tokens":5}`))
		if !ok || r.TimeNanos != 0 {
			t.Fatalf("NewAgyParser(%s) = (%+v, %v), want ok=true TimeNanos=0", ts, r, ok)
		}
	}
}

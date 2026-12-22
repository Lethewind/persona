package model

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func invalidOutputAnswer(problem, text string) func() (wire.ModelCompleteResult, error) {
	return func() (wire.ModelCompleteResult, error) {
		data, _ := json.Marshal(wire.ModelInvalidOutput{Problem: problem, Text: text})
		return wire.ModelCompleteResult{}, &ext.Error{
			Code:    wire.ModelErrorCodeInvalidOutput,
			Message: "model.complete: " + problem,
			Data:    data,
		}
	}
}

func passthroughRefusalAnswer(modelName string) func() (wire.ModelCompleteResult, error) {
	return func() (wire.ModelCompleteResult, error) {
		return wire.ModelCompleteResult{Model: modelName, StopReason: "refusal"}, nil
	}
}

// TestRouteRefusalChainFourOrders verifies that whenever no candidate answers and at least one
// candidate refused, the route returns ErrRefused (never ErrUnavailable) regardless of candidate
// order or the other candidates' failure reasons, and preserves per-candidate failure reasons in
// RefusalReason and Stats. Expected values are handwritten literals.
func TestRouteRefusalChainFourOrders(t *testing.T) {
	now := time.Date(2026, 12, 8, 13, 45, 0, 0, time.UTC)
	cases := []struct {
		name        string
		short       string
		fallback    []string
		ans         answers
		wantModels  []string
		wantReason  string
		wantReasons []string
	}{
		{
			name:     "refused_then_format",
			short:    "synth-primary",
			fallback: []string{"synth-fallback"},
			ans: answers{
				"synth-primary":  fails(wire.ModelErrorCodeModelRefused, "model.complete: ai: the model declined to answer"),
				"synth-fallback": invalidOutputAnswer("the reply has no JSON value (the reply was cut off at max_tokens)", ""),
			},
			wantModels:  []string{"synth-primary", "synth-fallback"},
			wantReason:  "synth-primary: refused; synth-fallback: format",
			wantReasons: []string{"refused", "format"},
		},
		{
			name:     "refused_then_error",
			short:    "synth-primary",
			fallback: []string{"synth-fallback"},
			ans: answers{
				"synth-primary":  fails(wire.ModelErrorCodeModelRefused, "model.complete: declined"),
				"synth-fallback": fails(wire.ModelErrorCodeModelFailed, "model.complete: 502 upstream gateway"),
			},
			wantModels:  []string{"synth-primary", "synth-fallback"},
			wantReason:  "synth-primary: refused; synth-fallback: error",
			wantReasons: []string{"refused", "error"},
		},
		{
			name:     "refused_then_timeout",
			short:    "synth-primary",
			fallback: []string{"synth-fallback"},
			ans: answers{
				"synth-primary":  fails(wire.ModelErrorCodeModelRefused, "model.complete: declined"),
				"synth-fallback": fails(wire.ModelErrorCodeTimeout, "model.complete: timed out"),
			},
			wantModels:  []string{"synth-primary", "synth-fallback"},
			wantReason:  "synth-primary: refused; synth-fallback: timeout",
			wantReasons: []string{"refused", "timeout"},
		},
		{
			name:     "format_then_refused",
			short:    "synth-primary",
			fallback: []string{"synth-fallback"},
			ans: answers{
				"synth-primary":  invalidOutputAnswer("the reply has no JSON value (the reply was cut off at max_tokens)", ""),
				"synth-fallback": fails(wire.ModelErrorCodeModelRefused, "model.complete: declined"),
			},
			wantModels:  []string{"synth-primary", "synth-fallback"},
			wantReason:  "synth-primary: format; synth-fallback: refused",
			wantReasons: []string{"format", "refused"},
		},
		{
			name:     "refused_then_empty",
			short:    "synth-primary",
			fallback: []string{"synth-fallback"},
			ans: answers{
				"synth-primary":  fails(wire.ModelErrorCodeModelRefused, "model.complete: declined"),
				"synth-fallback": fails(wire.ModelErrorCodeModelFailed, "model.complete: the reply was empty"),
			},
			wantModels:  []string{"synth-primary", "synth-fallback"},
			wantReason:  "synth-primary: refused; synth-fallback: empty",
			wantReasons: []string{"refused", "empty"},
		},
		{
			name:     "three_candidates_format_refused_not_offered",
			short:    "synth-a",
			fallback: []string{"synth-b", "synth-c"},
			ans: answers{
				"synth-a": invalidOutputAnswer("schema mismatch", ""),
				"synth-b": fails(wire.ModelErrorCodeModelRefused, "model.complete: declined"),
			},
			wantModels:  []string{"synth-a", "synth-b", "synth-c"},
			wantReason:  "synth-a: format; synth-b: refused; synth-c: not_offered",
			wantReasons: []string{"format", "refused", "not_offered"},
		},
		{
			name:     "refused_then_unknown_code",
			short:    "synth-primary",
			fallback: []string{"synth-fallback"},
			ans: answers{
				"synth-primary":  fails(wire.ModelErrorCodeModelRefused, "model.complete: declined"),
				"synth-fallback": fails("upstream_custom_error", "model.complete: custom upstream failure"),
			},
			wantModels:  []string{"synth-primary", "synth-fallback"},
			wantReason:  "synth-primary: refused; synth-fallback: upstream_custom_error",
			wantReasons: []string{"refused", "upstream_custom_error"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := &Route{
				Short:    tc.short,
				Fallback: tc.fallback,
				Stats:    OpenStats(t.TempDir(), now),
				Now:      func() time.Time { return now },
			}
			f := &fakeHub{answers: tc.ans}
			_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), Request{
				Step:   "daily",
				User:   "synthetic bakery log",
				Schema: json.RawMessage(`{"type":"object"}`),
			})
			if err == nil {
				t.Fatal("Complete returned nil error, want ErrRefused")
			}
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("errors.Is(err, ErrRefused) = false, got %v", err)
			}
			if errors.Is(err, ErrUnavailable) {
				t.Fatalf("errors.Is(err, ErrUnavailable) = true, want false: %v", err)
			}
			if got := RefusedModels(err); !slices.Equal(got, tc.wantModels) {
				t.Fatalf("RefusedModels(err) = %v, want %v", got, tc.wantModels)
			}
			if got := RefusalReason(err); got != tc.wantReason {
				t.Fatalf("RefusalReason(err) = %q, want %q", got, tc.wantReason)
			}
			snap := rt.Stats.Snapshot()
			if snap.Calls != 1 || snap.Failed != 1 {
				t.Fatalf("stats calls=%d failed=%d, want 1/1", snap.Calls, snap.Failed)
			}
			dc := snap.Days["2026-12-08"]
			if dc == nil || dc.Refusals["daily"] != 1 {
				t.Fatalf("day refusals = %+v, want daily=1", dc)
			}
			if len(snap.Recent) != 1 || len(snap.Recent[0].Attempts) != len(tc.wantReasons) {
				t.Fatalf("recent attempts = %+v, want %d attempts", snap.Recent, len(tc.wantReasons))
			}
			for i, wantR := range tc.wantReasons {
				gotA := snap.Recent[0].Attempts[i]
				if gotA.Model != tc.wantModels[i] || gotA.Reason != wantR {
					t.Fatalf("attempt[%d] = (%q, %q), want (%q, %q)", i, gotA.Model, gotA.Reason, tc.wantModels[i], wantR)
				}
			}
		})
	}
}

// TestRoutePassthroughRefusalWithInvalidOutputFallback verifies that when the first candidate returns
// a passthrough stop_reason="refusal", the route stops immediately in one call without retrying the
// fallback candidate and classifies the call as ErrRefused.
func TestRoutePassthroughRefusalWithInvalidOutputFallback(t *testing.T) {
	now := time.Date(2026, 12, 8, 13, 46, 0, 0, time.UTC)
	cases := []struct {
		name    string
		problem string
		text    string
	}{
		{
			name:    "passthrough_refusal_never_retries_fallback_truncated",
			problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
			text:    "Preheat the stone kiln and check the humidity gauge before stacking clay bowls...",
		},
		{
			name:    "passthrough_refusal_never_retries_fallback_empty",
			problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
			text:    "",
		},
		{
			name:    "passthrough_refusal_never_retries_fallback_nonconforming",
			problem: "$.summary: required",
			text:    `{"kiln":"oak","temp_c":920}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := &Route{
				Short:    "synth-primary",
				Fallback: []string{"synth-fallback"},
				Stats:    OpenStats(t.TempDir(), now),
				Now:      func() time.Time { return now },
			}
			f := &fakeHub{answers: answers{
				"synth-primary":  passthroughRefusalAnswer("synth-primary"),
				"synth-fallback": invalidOutputAnswer(tc.problem, tc.text),
			}}
			resp, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), Request{
				Step:   "daily",
				User:   "synthetic pottery studio log",
				Schema: json.RawMessage(`{"type":"object"}`),
			})
			if err == nil {
				t.Fatalf("Complete returned nil error with resp=%+v, want ErrRefused", resp)
			}
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("errors.Is(err, ErrRefused) = false, got %v", err)
			}
			if errors.Is(err, ErrUnavailable) {
				t.Fatalf("errors.Is(err, ErrUnavailable) = true, want false: %v", err)
			}
			if got := RefusedModels(err); !slices.Equal(got, []string{"synth-primary"}) {
				t.Fatalf("RefusedModels(err) = %v, want [synth-primary]", got)
			}
			if got := RefusalReason(err); got != "stop_reason refusal" {
				t.Fatalf("RefusalReason(err) = %q, want %q", got, "stop_reason refusal")
			}
			if joined(f.calls) != "[synth-primary synth-fallback]" {
				t.Fatalf("calls = %s, want single call [synth-primary synth-fallback]", joined(f.calls))
			}
			snap := rt.Stats.Snapshot()
			if snap.Calls != 1 || snap.Failed != 1 {
				t.Fatalf("stats calls=%d failed=%d, want 1/1", snap.Calls, snap.Failed)
			}
			if len(snap.Recent) != 1 || snap.Recent[0].Answered != "" {
				t.Fatalf("recent = %+v, want unanswered call", snap.Recent)
			}
			if dc := snap.Days["2026-12-08"]; dc == nil || dc.Refusals["daily"] != 1 {
				t.Fatalf("day refusals = %+v, want daily=1", dc)
			}
		})
	}
}

// TestRouteRefusalExceptionsPausedUnavailableCanceled pins that any refusal in a chain (wire or
// passthrough stop_reason="refusal", in any order with model_paused) terminates immediately as
// ErrRefused with 1 call and 0 waitHeld sleeps, while context cancellation still returns canceled.
func TestRouteRefusalExceptionsPausedUnavailableCanceled(t *testing.T) {
	t.Run("refused_then_paused_stops_immediately_without_wait_or_retry", func(t *testing.T) {
		c := &fakeClock{t: t0}
		rt := &Route{
			Short:    "synth-primary",
			Fallback: []string{"synth-fallback"},
			Stats:    OpenStats(t.TempDir(), t0),
			Now:      c.now,
		}
		f := &fakeHub{answers: answers{
			"synth-primary":  fails(wire.ModelErrorCodeModelRefused, "model.complete: declined"),
			"synth-fallback": heldTimes(c, 1, 10*time.Second, ok("synth-fallback")),
		}}
		_, err := Hub{Route: rt, call: f.call, now: c.now, sleep: c.sleep}.Complete(context.Background(), shortReq)
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("err = %v, want ErrRefused (must not sleep/retry via waitHeld)", err)
		}
		if errors.Is(err, ErrPaused) || errors.Is(err, ErrUnavailable) {
			t.Fatalf("refused+paused must not classify as ErrPaused/ErrUnavailable: %v", err)
		}
		if len(c.waits) != 0 {
			t.Fatalf("waits = %v, want 0 waits", c.waits)
		}
		if joined(f.calls) != "[synth-primary synth-fallback]" {
			t.Fatalf("calls = %s, want single call [synth-primary synth-fallback]", joined(f.calls))
		}
		if snap := rt.Stats.Snapshot(); snap.Paused != 0 || snap.Failed != 1 {
			t.Fatalf("stats = %+v, want paused=0 failed=1", snap)
		}
	})

	t.Run("refused_then_paused_past_budget_returns_refused", func(t *testing.T) {
		c := &fakeClock{t: t0}
		rt := &Route{
			Short:    "synth-primary",
			Fallback: []string{"synth-fallback"},
			Stats:    OpenStats(t.TempDir(), t0),
			Now:      c.now,
		}
		f := &fakeHub{answers: answers{
			"synth-primary":  fails(wire.ModelErrorCodeModelRefused, "model.complete: declined"),
			"synth-fallback": held(c, "busy", 30*time.Second),
		}}
		_, err := Hub{Route: rt, call: f.call, now: c.now, sleep: c.sleep, PauseBudget: time.Nanosecond}.Complete(context.Background(), shortReq)
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("err = %v, want ErrRefused", err)
		}
		if errors.Is(err, ErrPaused) || errors.Is(err, ErrUnavailable) {
			t.Fatalf("refused+paused must not classify as ErrPaused/ErrUnavailable: %v", err)
		}
		if len(c.waits) != 0 || len(f.calls) != 1 {
			t.Fatalf("waits=%v calls=%d, want 0 waits and 1 call", c.waits, len(f.calls))
		}
	})

	t.Run("passthrough_refusal_stops_immediately_without_hitting_paused_fallback", func(t *testing.T) {
		c := &fakeClock{t: t0}
		rt := &Route{
			Short:    "synth-primary",
			Fallback: []string{"synth-fallback"},
			Stats:    OpenStats(t.TempDir(), t0),
			Now:      c.now,
		}
		f := &fakeHub{answers: answers{
			"synth-primary":  passthroughRefusalAnswer("synth-primary"),
			"synth-fallback": held(c, "busy", 30*time.Second),
		}}
		_, err := Hub{Route: rt, call: f.call, now: c.now, sleep: c.sleep, PauseBudget: time.Nanosecond}.Complete(context.Background(), shortReq)
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("err = %v, want ErrRefused (must stop immediately on passthrough refusal)", err)
		}
		if len(c.waits) != 0 || len(f.calls) != 1 {
			t.Fatalf("waits=%v calls=%d, want 0 waits and 1 call", c.waits, len(f.calls))
		}
	})

	t.Run("paused_then_model_refused_stops_immediately_without_wait_or_retry", func(t *testing.T) {
		c := &fakeClock{t: t0}
		rt := &Route{
			Short:    "synth-primary",
			Fallback: []string{"synth-fallback"},
			Stats:    OpenStats(t.TempDir(), t0),
			Now:      c.now,
		}
		f := &fakeHub{answers: answers{
			"synth-primary":  heldTimes(c, 1, 10*time.Second, ok("synth-primary")),
			"synth-fallback": fails(wire.ModelErrorCodeModelRefused, "model.complete: declined"),
		}}
		_, err := Hub{Route: rt, call: f.call, now: c.now, sleep: c.sleep}.Complete(context.Background(), shortReq)
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("err = %v, want ErrRefused (must not sleep/retry via waitHeld)", err)
		}
		if errors.Is(err, ErrPaused) || errors.Is(err, ErrUnavailable) {
			t.Fatalf("paused+refused must not classify as ErrPaused/ErrUnavailable: %v", err)
		}
		if len(c.waits) != 0 {
			t.Fatalf("waits = %v, want 0 waits", c.waits)
		}
		if joined(f.calls) != "[synth-primary synth-fallback]" {
			t.Fatalf("calls = %s, want single call [synth-primary synth-fallback]", joined(f.calls))
		}
		if snap := rt.Stats.Snapshot(); snap.Paused != 0 || snap.Failed != 1 {
			t.Fatalf("stats = %+v, want paused=0 failed=1", snap)
		}
	})

	t.Run("paused_then_passthrough_refusal_stops_immediately_without_wait_or_retry", func(t *testing.T) {
		c := &fakeClock{t: t0}
		rt := &Route{
			Short:    "synth-primary",
			Fallback: []string{"synth-fallback"},
			Stats:    OpenStats(t.TempDir(), t0),
			Now:      c.now,
		}
		f := &fakeHub{answers: answers{
			"synth-primary":  heldTimes(c, 1, 10*time.Second, ok("synth-primary")),
			"synth-fallback": passthroughRefusalAnswer("synth-fallback"),
		}}
		_, err := Hub{Route: rt, call: f.call, now: c.now, sleep: c.sleep}.Complete(context.Background(), shortReq)
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("err = %v, want ErrRefused (must not sleep/retry via waitHeld)", err)
		}
		if errors.Is(err, ErrPaused) || errors.Is(err, ErrUnavailable) {
			t.Fatalf("paused+passthrough refusal must not classify as ErrPaused/ErrUnavailable: %v", err)
		}
		if len(c.waits) != 0 {
			t.Fatalf("waits = %v, want 0 waits", c.waits)
		}
		if joined(f.calls) != "[synth-primary synth-fallback]" {
			t.Fatalf("calls = %s, want single call [synth-primary synth-fallback]", joined(f.calls))
		}
		if snap := rt.Stats.Snapshot(); snap.Paused != 0 || snap.Failed != 1 {
			t.Fatalf("stats = %+v, want paused=0 failed=1", snap)
		}
	})

	t.Run("paused_then_passthrough_refusal_past_budget_returns_refused", func(t *testing.T) {
		c := &fakeClock{t: t0}
		rt := &Route{
			Short:    "synth-primary",
			Fallback: []string{"synth-fallback"},
			Stats:    OpenStats(t.TempDir(), t0),
			Now:      c.now,
		}
		f := &fakeHub{answers: answers{
			"synth-primary":  held(c, "busy", 30*time.Second),
			"synth-fallback": passthroughRefusalAnswer("synth-fallback"),
		}}
		_, err := Hub{Route: rt, call: f.call, now: c.now, sleep: c.sleep, PauseBudget: time.Nanosecond}.Complete(context.Background(), shortReq)
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("err = %v, want ErrRefused", err)
		}
		if errors.Is(err, ErrPaused) || errors.Is(err, ErrUnavailable) {
			t.Fatalf("paused + passthrough refusal must not classify as ErrPaused/ErrUnavailable: %v", err)
		}
		if len(c.waits) != 0 || len(f.calls) != 1 {
			t.Fatalf("waits=%v calls=%d, want 0 waits and 1 call", c.waits, len(f.calls))
		}
		if snap := rt.Stats.Snapshot(); snap.Paused != 0 || snap.Failed != 1 {
			t.Fatalf("stats = %+v, want paused=0 failed=1", snap)
		}
	})

	t.Run("passthrough_refusal_never_issues_second_call", func(t *testing.T) {
		rt := &Route{
			Short:    "synth-primary",
			Fallback: []string{"synth-fallback"},
			Stats:    OpenStats(t.TempDir(), t0),
		}
		callNum := 0
		f := &fakeHub{answers: answers{"synth-primary": passthroughRefusalAnswer("synth-primary")}}
		callFn := func(ctx context.Context, params, out any) error {
			callNum++
			if callNum >= 2 {
				t.Fatalf("unexpected second call after passthrough refusal")
			}
			return f.call(ctx, params, out)
		}
		_, err := Hub{Route: rt, call: callFn}.Complete(context.Background(), shortReq)
		if !errors.Is(err, ErrRefused) || callNum != 1 {
			t.Fatalf("err=%v callNum=%d, want ErrRefused in 1 call", err, callNum)
		}
	})
}

// TestRouteEmptyFallbackSingleCandidateByteUnchanged pins that with Fallback empty (default route),
// wire candidate lists, single-candidate refusal error messages, and non-refusal single-candidate
// invalid_output handoff stay byte-for-byte unchanged.
func TestRouteEmptyFallbackSingleCandidateByteUnchanged(t *testing.T) {
	t.Run("long_single_candidate_model_refused", func(t *testing.T) {
		rt := &Route{Long: "claude-sonnet-5-5", Short: "claude-haiku-5-5", LongAbove: 5000, Timeout: 180}
		f := &fakeHub{answers: answers{
			"claude-sonnet-5-5": fails(wire.ModelErrorCodeModelRefused, "model.complete: ai: the model declined to answer"),
		}}
		var gotWire string
		callFn := func(ctx context.Context, params, out any) error {
			b, _ := json.Marshal(params)
			var obj map[string]json.RawMessage
			_ = json.Unmarshal(b, &obj)
			gotWire = string(obj["models"])
			return f.call(ctx, params, out)
		}
		_, err := Hub{Route: rt, call: callFn}.Complete(context.Background(), longReq)
		if err == nil {
			t.Fatal("expected ErrRefused, got nil")
		}
		if gotWire != `["claude-sonnet-5-5"]` {
			t.Fatalf("wire models = %s, want %s", gotWire, `["claude-sonnet-5-5"]`)
		}
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("err = %v, want ErrRefused", err)
		}
		if err.Error() != "model declined to answer: model.complete: ai: the model declined to answer" {
			t.Fatalf("err.Error() = %q", err.Error())
		}
		if got := RefusalReason(err); got != "ai: the model declined to answer" {
			t.Fatalf("RefusalReason(err) = %q, want %q", got, "ai: the model declined to answer")
		}
		if got := RefusedModels(err); !slices.Equal(got, []string{"claude-sonnet-5-5"}) {
			t.Fatalf("RefusedModels(err) = %v, want [claude-sonnet-5-5]", got)
		}
	})

	t.Run("long_single_candidate_model_refused_empty_message", func(t *testing.T) {
		rt := &Route{Long: "claude-sonnet-5-5", Short: "claude-haiku-5-5", LongAbove: 5000, Timeout: 180}
		f := &fakeHub{answers: answers{
			"claude-sonnet-5-5": fails(wire.ModelErrorCodeModelRefused, ""),
		}}
		_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), longReq)
		if err == nil {
			t.Fatal("expected ErrRefused, got nil")
		}
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("err = %v, want ErrRefused", err)
		}
		if err.Error() != "model declined to answer" {
			t.Fatalf("err.Error() = %q, want %q", err.Error(), "model declined to answer")
		}
		if got := RefusalReason(err); got != "模型拒答" {
			t.Fatalf("RefusalReason(err) = %q, want %q", got, "模型拒答")
		}
		if got := RefusedModels(err); !slices.Equal(got, []string{"claude-sonnet-5-5"}) {
			t.Fatalf("RefusedModels(err) = %v, want [claude-sonnet-5-5]", got)
		}
	})

	t.Run("long_single_candidate_model_refused_padded_whitespace", func(t *testing.T) {
		rt := &Route{Long: "claude-sonnet-5-5", Short: "claude-haiku-5-5", LongAbove: 5000, Timeout: 180}
		f := &fakeHub{answers: answers{
			"claude-sonnet-5-5": fails(wire.ModelErrorCodeModelRefused, " model.complete: declined "),
		}}
		_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), longReq)
		if err == nil {
			t.Fatal("expected ErrRefused, got nil")
		}
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("err = %v, want ErrRefused", err)
		}
		if err.Error() != "model declined to answer:  model.complete: declined " {
			t.Fatalf("err.Error() = %q, want %q", err.Error(), "model declined to answer:  model.complete: declined ")
		}
		if got := RefusedModels(err); !slices.Equal(got, []string{"claude-sonnet-5-5"}) {
			t.Fatalf("RefusedModels(err) = %v, want [claude-sonnet-5-5]", got)
		}
	})

	t.Run("short_single_candidate_passthrough_refusal", func(t *testing.T) {
		rt := &Route{Long: "claude-sonnet-5-5", Short: "claude-haiku-5-5", LongAbove: 16000, Timeout: 180}
		f := &fakeHub{answers: answers{
			"claude-haiku-5-5": passthroughRefusalAnswer("claude-haiku-5-5"),
		}}
		var gotWire string
		callFn := func(ctx context.Context, params, out any) error {
			b, _ := json.Marshal(params)
			var obj map[string]json.RawMessage
			_ = json.Unmarshal(b, &obj)
			gotWire = string(obj["models"])
			return f.call(ctx, params, out)
		}
		_, err := Hub{Route: rt, call: callFn}.Complete(context.Background(), shortReq)
		if err == nil {
			t.Fatal("expected ErrRefused, got nil")
		}
		if gotWire != `["claude-haiku-5-5"]` {
			t.Fatalf("wire models = %s, want %s", gotWire, `["claude-haiku-5-5"]`)
		}
		if err.Error() != "model declined to answer: stop_reason refusal" {
			t.Fatalf("err.Error() = %q", err.Error())
		}
		if got := RefusalReason(err); got != "stop_reason refusal" {
			t.Fatalf("RefusalReason(err) = %q, want %q", got, "stop_reason refusal")
		}
		if got := RefusedModels(err); !slices.Equal(got, []string{"claude-haiku-5-5"}) {
			t.Fatalf("RefusedModels(err) = %v, want [claude-haiku-5-5]", got)
		}
	})

	t.Run("single_candidate_invalid_output_without_refusal_still_handed_to_caller", func(t *testing.T) {
		rt := &Route{Long: "claude-sonnet-5-5", Short: "claude-haiku-5-5", LongAbove: 5000, Timeout: 180}
		f := &fakeHub{answers: answers{
			"claude-sonnet-5-5": invalidOutputAnswer("$.summary: required", `{"oven":"brick"}`),
		}}
		resp, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), longReq)
		if err != nil {
			t.Fatalf("single-candidate non-refusal invalid_output returned error: %v", err)
		}
		if resp.Text != `{"oven":"brick"}` || resp.Nonconforming != "$.summary: required" || resp.Model != "claude-sonnet-5-5" {
			t.Fatalf("resp = %+v", resp)
		}
	})
}

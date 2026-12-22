package model

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestFromInvalidOutputRejectsNonJSONAndKeepsValidJSONObject(t *testing.T) {
	cases := []struct {
		name     string
		problem  string
		text     string
		wantOK   bool
		wantText string
	}{
		{
			name:    "empty_text",
			problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
			text:    "",
			wantOK:  false,
		},
		{
			name:    "whitespace_only",
			problem: "the reply has no JSON value",
			text:    "  \n\t ",
			wantOK:  false,
		},
		{
			name:    "truncated_json_fragment",
			problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
			text:    `{"summary":[{"text":"Preheat the stone kiln before glazing`,
			wantOK:  false,
		},
		{
			name:    "plain_prose_fragment",
			problem: "the reply has no JSON value",
			text:    "Preheat the stone kiln and check humidity before loading clay bowls.",
			wantOK:  false,
		},
		{
			name:    "json_array",
			problem: "root must be object",
			text:    `[1, 2, 3]`,
			wantOK:  false,
		},
		{
			name:    "json_null",
			problem: "root must be object",
			text:    `null`,
			wantOK:  false,
		},
		{
			name:     "valid_json_missing_schema_field",
			problem:  `$.observations[0]: missing "facet"`,
			text:     `{"observations":[{}]}`,
			wantOK:   true,
			wantText: `{"observations":[{}]}`,
		},
		{
			name:     "valid_json_object_type_mismatch",
			problem:  `$.observations: expected array`,
			text:     `{"observations":"not-an-array"}`,
			wantOK:   true,
			wantText: `{"observations":"not-an-array"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, _ := json.Marshal(wire.ModelInvalidOutput{
				Problem: tc.problem,
				Text:    tc.text,
				Usage:   wire.ModelUsage{InputTokens: 12, OutputTokens: 6},
			})
			resp, ok := fromInvalidOutput(data)
			if ok != tc.wantOK {
				t.Fatalf("fromInvalidOutput(%q) ok = %v, want %v (resp=%+v)", tc.text, ok, tc.wantOK, resp)
			}
			if tc.wantOK && resp.Text != tc.wantText {
				t.Fatalf("resp.Text = %q, want %q", resp.Text, tc.wantText)
			}
		})
	}
}

func TestRouteUnreadableOutputClassificationAndNoLegacyFallback(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	readDayStats := func(t *testing.T, dir, day string) map[string]any {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, StatsFile))
		if err != nil {
			t.Fatalf("read %s: %v", StatsFile, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatalf("unmarshal %s: %v", StatsFile, err)
		}
		days, _ := doc["days"].(map[string]any)
		dc, _ := days[day].(map[string]any)
		return dc
	}

	t.Run("single_candidate_truncated_empty_skips_legacy", func(t *testing.T) {
		dir := t.TempDir()
		rt := &Route{
			Short: "synth-a",
			Stats: OpenStats(dir, now),
			Now:   func() time.Time { return now },
		}
		f := &fakeHub{answers: answers{
			"synth-a": invalidOutputAnswer("the reply has no JSON value (the reply was cut off at max_tokens)", ""),
			"":        ok("purpose-should-not-be-called"),
		}}
		_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), Request{
			Step:   "daily",
			User:   "synthetic orchard pruning log",
			Schema: json.RawMessage(`{"type":"object"}`),
		})
		if err == nil {
			t.Fatal("Complete returned nil error, want unreadable output error")
		}
		if errors.Is(err, ErrRefused) || errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, must not be ErrRefused or ErrUnavailable", err)
		}
		if !strings.Contains(err.Error(), "model reply was unreadable") {
			t.Fatalf("err = %q, want prefix containing %q", err.Error(), "model reply was unreadable")
		}
		if joined(f.calls) != "[synth-a]" {
			t.Fatalf("calls = %s, want [synth-a] (must not fall back to legacy)", joined(f.calls))
		}
		dc := readDayStats(t, dir, "2026-06-01")
		unr, _ := dc["unreadable"].(map[string]any)
		if unr["daily"] != float64(1) {
			t.Fatalf("days[2026-06-01].unreadable = %+v, want daily=1", dc["unreadable"])
		}
		if _, hasRef := dc["refusals"]; hasRef {
			t.Fatalf("days[2026-06-01].refusals must be absent, got %+v", dc["refusals"])
		}
	})

	t.Run("single_candidate_truncated_fragment_skips_legacy", func(t *testing.T) {
		dir := t.TempDir()
		rt := &Route{
			Short: "synth-a",
			Stats: OpenStats(dir, now),
			Now:   func() time.Time { return now },
		}
		f := &fakeHub{answers: answers{
			"synth-a": invalidOutputAnswer("the reply has no JSON value (the reply was cut off at max_tokens)", `{"summary":[{"text":"Bake sourdough`),
			"":        ok("purpose-should-not-be-called"),
		}}
		resp, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), Request{
			Step:   "daily",
			User:   "synthetic sourdough log",
			Schema: json.RawMessage(`{"type":"object"}`),
		})
		if err == nil {
			t.Fatalf("Complete returned nil error with resp=%+v, want unreadable output error", resp)
		}
		if errors.Is(err, ErrRefused) || errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, must not be ErrRefused or ErrUnavailable", err)
		}
		if !strings.Contains(err.Error(), "model reply was unreadable") {
			t.Fatalf("err = %q, want unreadable error", err.Error())
		}
		if joined(f.calls) != "[synth-a]" {
			t.Fatalf("calls = %s, want [synth-a]", joined(f.calls))
		}
	})

	t.Run("multi_candidate_both_truncated_skips_legacy", func(t *testing.T) {
		dir := t.TempDir()
		rt := &Route{
			Short:    "synth-a",
			Fallback: []string{"synth-b"},
			Stats:    OpenStats(dir, now),
			Now:      func() time.Time { return now },
		}
		f := &fakeHub{answers: answers{
			"synth-a": invalidOutputAnswer("the reply has no JSON value (the reply was cut off at max_tokens)", ""),
			"synth-b": invalidOutputAnswer("the reply has no JSON value (the reply was cut off at max_tokens)", ""),
			"":        ok("purpose-should-not-be-called"),
		}}
		_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), Request{
			Step:   "daily",
			User:   "synthetic kiln firing log",
			Schema: json.RawMessage(`{"type":"object"}`),
		})
		if err == nil {
			t.Fatal("Complete returned nil error, want unreadable output error")
		}
		if errors.Is(err, ErrRefused) || errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, must not be ErrRefused or ErrUnavailable", err)
		}
		if err.Error() != "model reply was unreadable: synth-a: format; synth-b: format" {
			t.Fatalf("err = %q, want %q", err.Error(), "model reply was unreadable: synth-a: format; synth-b: format")
		}
		if joined(f.calls) != "[synth-a synth-b]" {
			t.Fatalf("calls = %s, want [synth-a synth-b] (must not call legacy)", joined(f.calls))
		}
		dc := readDayStats(t, dir, "2026-06-01")
		unr, _ := dc["unreadable"].(map[string]any)
		if unr["daily"] != float64(1) {
			t.Fatalf("days[2026-06-01].unreadable = %+v, want daily=1", dc["unreadable"])
		}
		if _, hasRef := dc["refusals"]; hasRef {
			t.Fatalf("days[2026-06-01].refusals must be absent, got %+v", dc["refusals"])
		}
	})

	t.Run("multi_candidate_not_offered_then_truncated_skips_legacy", func(t *testing.T) {
		dir := t.TempDir()
		rt := &Route{
			Short:    "synth-a",
			Fallback: []string{"synth-b"},
			Stats:    OpenStats(dir, now),
			Now:      func() time.Time { return now },
		}
		f := &fakeHub{answers: answers{
			"synth-b": invalidOutputAnswer("the reply has no JSON value (the reply was cut off at max_tokens)", ""),
			"":        ok("purpose-should-not-be-called"),
		}}
		_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), Request{
			Step:   "daily",
			User:   "synthetic greenhouse irrigation log",
			Schema: json.RawMessage(`{"type":"object"}`),
		})
		if err == nil {
			t.Fatal("Complete returned nil error, want unreadable output error")
		}
		if err.Error() != "model reply was unreadable: synth-a: not_offered; synth-b: format" {
			t.Fatalf("err = %q, want %q", err.Error(), "model reply was unreadable: synth-a: not_offered; synth-b: format")
		}
		if joined(f.calls) != "[synth-a synth-b]" {
			t.Fatalf("calls = %s, want [synth-a synth-b]", joined(f.calls))
		}
	})

	t.Run("legacy_no_route_truncated_fragment_returns_unreadable", func(t *testing.T) {
		f := &fakeHub{answers: answers{
			"": invalidOutputAnswer("the reply has no JSON value (the reply was cut off at max_tokens)", `{"summary":[{"text":"Half`),
		}}
		resp, err := Hub{call: f.call}.Complete(context.Background(), Request{
			Step:   "daily",
			User:   "synthetic bakery log",
			Schema: json.RawMessage(`{"type":"object"}`),
		})
		if err == nil {
			t.Fatalf("legacy Complete returned nil error with resp=%+v, want unreadable error", resp)
		}
		if errors.Is(err, ErrRefused) || errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, must not be ErrRefused or ErrUnavailable", err)
		}
		if !strings.Contains(err.Error(), "model reply was unreadable") {
			t.Fatalf("err = %q, want unreadable error", err.Error())
		}
	})

	t.Run("mixed_format_then_timeout_stays_transient_error", func(t *testing.T) {
		dir := t.TempDir()
		rt := &Route{
			Short:    "synth-a",
			Fallback: []string{"synth-b"},
			Stats:    OpenStats(dir, now),
			Now:      func() time.Time { return now },
		}
		f := &fakeHub{answers: answers{
			"synth-a": invalidOutputAnswer("the reply has no JSON value (the reply was cut off at max_tokens)", ""),
			"synth-b": fails(wire.ModelErrorCodeTimeout, "model.complete: timed out"),
		}}
		_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), Request{
			Step:   "daily",
			User:   "synthetic apple cellar log",
			Schema: json.RawMessage(`{"type":"object"}`),
		})
		if err == nil {
			t.Fatal("Complete returned nil error, want raw transient error")
		}
		if errors.Is(err, ErrRefused) || errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "model reply was unreadable") {
			t.Fatalf("format+timeout must stay transient raw error, got %v", err)
		}
		var ee *ext.Error
		if !errors.As(err, &ee) || ee.Code != codeCandidatesFailed {
			t.Fatalf("err = %v, want raw model_candidates_failed ext.Error", err)
		}
		dc := readDayStats(t, dir, "2026-06-01")
		if _, hasUnr := dc["unreadable"]; hasUnr {
			t.Fatalf("format+timeout must not increment unreadable stats: %+v", dc["unreadable"])
		}
	})

	t.Run("refused_then_truncated_stays_refusal", func(t *testing.T) {
		dir := t.TempDir()
		rt := &Route{
			Short:    "synth-a",
			Fallback: []string{"synth-b"},
			Stats:    OpenStats(dir, now),
			Now:      func() time.Time { return now },
		}
		f := &fakeHub{answers: answers{
			"synth-a": fails(wire.ModelErrorCodeModelRefused, "model.complete: declined"),
			"synth-b": invalidOutputAnswer("the reply has no JSON value (the reply was cut off at max_tokens)", ""),
		}}
		_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), Request{
			Step:   "daily",
			User:   "synthetic vineyard log",
			Schema: json.RawMessage(`{"type":"object"}`),
		})
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("refused+truncated err = %v, want ErrRefused", err)
		}
		if got := RefusedModels(err); !slices.Equal(got, []string{"synth-a", "synth-b"}) {
			t.Fatalf("RefusedModels = %v, want [synth-a synth-b]", got)
		}
		dc := readDayStats(t, dir, "2026-06-01")
		refs, _ := dc["refusals"].(map[string]any)
		if refs["daily"] != float64(1) {
			t.Fatalf("days[2026-06-01].refusals = %+v, want daily=1", dc["refusals"])
		}
		if _, hasUnr := dc["unreadable"]; hasUnr {
			t.Fatalf("refused+truncated must not increment unreadable stats: %+v", dc["unreadable"])
		}
	})

	t.Run("multi_candidate_verbatim_hub_no_json_or_max_tokens_skips_legacy", func(t *testing.T) {
		cases := []struct {
			name    string
			problem string
		}{
			{
				name:    "no_json_value_only",
				problem: "the reply has no JSON value",
			},
			{
				name:    "cut_off_at_max_tokens_only",
				problem: "invalid json_schema (the reply was cut off at max_tokens)",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				rt := &Route{
					Short:    "synth-a",
					Fallback: []string{"synth-b"},
					Stats:    OpenStats(dir, now),
					Now:      func() time.Time { return now },
				}
				f := &fakeHub{answers: answers{
					"synth-a": invalidOutputAnswer(tc.problem, ""),
					"synth-b": invalidOutputAnswer(tc.problem, ""),
					"":        ok(`{"summary":[]}`),
				}}
				_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), Request{
					Step:   "daily",
					User:   "synthetic apple press log",
					Schema: json.RawMessage(`{"type":"object"}`),
				})
				if !errors.Is(err, ErrUnreadableOutput) {
					t.Fatalf("err = %v, want ErrUnreadableOutput", err)
				}
				if joined(f.calls) != "[synth-a synth-b]" {
					t.Fatalf("calls = %s, want [synth-a synth-b] (must skip legacy)", joined(f.calls))
				}
			})
		}
	})

	t.Run("multi_candidate_schema_mismatch_returns_unreadable_without_legacy_fallback", func(t *testing.T) {
		dir := t.TempDir()
		rt := &Route{
			Short:    "synth-a",
			Fallback: []string{"synth-b"},
			Stats:    OpenStats(dir, now),
			Now:      func() time.Time { return now },
		}
		f := &fakeHub{answers: answers{
			"synth-a": invalidOutputAnswer("$.observations: array must not be empty", `{"observations":[],"summary":[]}`),
			"synth-b": invalidOutputAnswer("$.summary[0]: invalid character in field", `{"observations":[],"summary":[{}]}`),
			"":        ok("legacy-purpose"),
		}}
		_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), Request{
			Step:   "daily",
			User:   "synthetic cider rack log",
			Schema: json.RawMessage(`{"type":"object"}`),
		})
		if !errors.Is(err, ErrUnreadableOutput) {
			t.Fatalf("err = %v, want ErrUnreadableOutput without legacy fallback", err)
		}
		if joined(f.calls) != "[synth-a synth-b]" {
			t.Fatalf("calls = %s, want [synth-a synth-b] (must not fall back to legacy)", joined(f.calls))
		}
		if s := rt.Stats.Snapshot(); s.Legacy != 0 || s.Failed != 1 {
			t.Fatalf("stats = %+v, want legacy=0 failed=1", s)
		}
	})

	t.Run("single_candidate_valid_json_with_empty_keyword_handed_to_step", func(t *testing.T) {
		dir := t.TempDir()
		rt := &Route{
			Short: "synth-a",
			Stats: OpenStats(dir, now),
			Now:   func() time.Time { return now },
		}
		f := &fakeHub{answers: answers{
			"synth-a": invalidOutputAnswer("$.observations: array must not be empty", `{"observations":[],"summary":[]}`),
			"":        ok("purpose-should-not-be-called"),
		}}
		resp, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), Request{
			Step:   "daily",
			User:   "synthetic orchard pruning log",
			Schema: json.RawMessage(`{"type":"object"}`),
		})
		if err != nil {
			t.Fatalf("single-candidate valid JSON object should hand over to step, got err: %v", err)
		}
		if resp.Text != `{"observations":[],"summary":[]}` || resp.Nonconforming != "$.observations: array must not be empty" {
			t.Fatalf("resp = %+v, want valid JSON text and Nonconforming problem", resp)
		}
		if joined(f.calls) != "[synth-a]" {
			t.Fatalf("calls = %s, want [synth-a]", joined(f.calls))
		}
	})
}

func TestSplitCauseOfAndSplitOnMixedCauses(t *testing.T) {
	if cause, ok := SplitCauseOf(&RefusalError{Message: "declined", Models: []string{"synth-a"}}); !ok || cause != SplitCauseRefused {
		t.Fatalf("SplitCauseOf(RefusalError) = (%q, %v), want (%q, true)", cause, ok, SplitCauseRefused)
	}
	ue := &UnreadableOutputError{Message: "cut off", Models: []string{"synth-a", "synth-b"}}
	if cause, ok := SplitCauseOf(ue); !ok || cause != SplitCauseUnreadable {
		t.Fatalf("SplitCauseOf(UnreadableOutputError) = (%q, %v), want (%q, true)", cause, ok, SplitCauseUnreadable)
	}
	if !errors.Is(ue, ErrUnreadableOutput) || errors.Is(ue, ErrRefused) || errors.Is(ue, ErrUnavailable) {
		t.Fatalf("UnreadableOutputError sentinel mismatch: %v", ue)
	}
	if got := SplitModels(ue); !slices.Equal(got, []string{"synth-a", "synth-b"}) {
		t.Fatalf("SplitModels = %v, want [synth-a synth-b]", got)
	}
	if got := SplitReason(SplitCauseUnreadable, &UnreadableOutputError{}); got != "回复截断或不可解析" {
		t.Fatalf("empty SplitReason(unreadable) = %q, want %q", got, "回复截断或不可解析")
	}
	if cause, ok := SplitCauseOf(ErrUnavailable); ok || cause != "" {
		t.Fatalf("SplitCauseOf(ErrUnavailable) = (%q, %v), want (\"\", false)", cause, ok)
	}

	items := []int{1, 2, 3, 4}
	var kept []int
	var events []string
	calls, err := SplitOn(items, SplitPolicy{MinBatch: 1}, func(batch []int) error {
		if len(batch) == 4 {
			return &UnreadableOutputError{Message: "cut off"}
		}
		if slices.Contains(batch, 3) {
			return &RefusalError{Message: "declined"}
		}
		kept = append(kept, batch...)
		return nil
	}, func(batch []int, cause string, outcome SplitOutcome, _ error) {
		events = append(events, cause+":"+string(outcome))
	})
	if err != nil {
		t.Fatalf("SplitOn mixed: %v", err)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3 (unreadable splits [1..4] into [1 2]+[3 4], refusal skips [3 4] without splitting)", calls)
	}
	if !slices.Equal(kept, []int{1, 2}) {
		t.Fatalf("kept = %v, want [1 2]", kept)
	}
	wantEvents := []string{"unreadable:split", "refused:skipped"}
	if !slices.Equal(events, wantEvents) {
		t.Fatalf("events = %v, want %v", events, wantEvents)
	}
}

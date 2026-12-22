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

func TestRoutePassthroughRefusalNeverContinuesChain(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	rt := &Route{
		Primary:   []string{"synth-primary"},
		Long:      "synth-long",
		Short:     "synth-short",
		Fallback:  []string{"synth-fb-1", "synth-fb-2"},
		LongAbove: 5000,
		Stats:     OpenStats(t.TempDir(), now),
		Now:       func() time.Time { return now },
	}
	f := &fakeHub{answers: answers{
		"synth-primary": func() (wire.ModelCompleteResult, error) {
			return wire.ModelCompleteResult{Model: "synth-primary", StopReason: "refusal"}, nil
		},
		"synth-short": ok("synth-short"),
		"synth-fb-1":  ok("synth-fb-1"),
		"synth-fb-2":  ok("synth-fb-2"),
	}}
	_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), shortReq)
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v, want ErrRefused", err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("calls = %d (%s), want 1 (passthrough refusal must never continue chain)", len(f.calls), joined(f.calls))
	}
	if got := RefusedModels(err); !slices.Equal(got, []string{"synth-primary"}) {
		t.Fatalf("RefusedModels = %v, want [synth-primary]", got)
	}
}

func TestRouteExplicitChainNotOfferedDoesNotFallbackToPurpose(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	t.Run("not_offered_returns_unavailable_without_purpose_call", func(t *testing.T) {
		rt := &Route{
			Long:      "synth-long-missing",
			Short:     "synth-short-missing",
			LongAbove: 5000,
			Stats:     OpenStats(t.TempDir(), now),
			Now:       func() time.Time { return now },
		}
		f := &fakeHub{answers: answers{"": ok("unexpected-purpose-model")}}
		_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), shortReq)
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
		if len(f.calls) != 1 || joined(f.calls) != "[synth-short-missing]" {
			t.Fatalf("calls = %s, want single call without purpose fallback", joined(f.calls))
		}
		if s := rt.Stats.Snapshot(); s.Legacy != 0 || s.Failed != 1 {
			t.Fatalf("stats = %+v, want legacy=0 failed=1", s)
		}
	})

	t.Run("explicit_request_models_not_offered_does_not_fallback_to_purpose", func(t *testing.T) {
		f := &fakeHub{answers: answers{"": ok("unexpected-purpose-model")}}
		req := shortReq
		req.Models = []string{"synth-dedicated-missing"}
		_, err := Hub{call: f.call}.Complete(context.Background(), req)
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
		if len(f.calls) != 1 || joined(f.calls) != "[synth-dedicated-missing]" {
			t.Fatalf("calls = %s, want single call without purpose fallback", joined(f.calls))
		}
	})

	t.Run("format_failure_on_explicit_chain_does_not_fallback_to_purpose", func(t *testing.T) {
		rt := &Route{
			Primary: []string{"synth-a"},
			Short:   "synth-b",
			Stats:   OpenStats(t.TempDir(), now),
			Now:     func() time.Time { return now },
		}
		bad := func() (wire.ModelCompleteResult, error) {
			data, _ := json.Marshal(wire.ModelInvalidOutput{Problem: "$.summary: required", Text: `{"a":1}`})
			return wire.ModelCompleteResult{}, &ext.Error{Code: wire.ModelErrorCodeInvalidOutput, Message: "schema mismatch", Data: data}
		}
		f := &fakeHub{answers: answers{
			"synth-a": bad,
			"synth-b": bad,
			"":        ok("unexpected-purpose-model"),
		}}
		_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), shortReq)
		if !errors.Is(err, ErrUnreadableOutput) {
			t.Fatalf("err = %v, want ErrUnreadableOutput", err)
		}
		if len(f.calls) != 1 || joined(f.calls) != "[synth-a synth-b]" {
			t.Fatalf("calls = %s, want single call without purpose fallback", joined(f.calls))
		}
		if s := rt.Stats.Snapshot(); s.Legacy != 0 || s.Failed != 1 {
			t.Fatalf("stats = %+v, want legacy=0 failed=1", s)
		}
	})
}

func TestRoutePurposeOrEmptyModelsStillUsesLegacyPurpose(t *testing.T) {
	t.Run("nil_route_uses_purpose", func(t *testing.T) {
		f := &fakeHub{answers: answers{"": ok("purpose-model")}}
		resp, err := Hub{Route: nil, call: f.call}.Complete(context.Background(), shortReq)
		if err != nil || resp.Model != "purpose-model" || joined(f.calls) != "[]" {
			t.Fatalf("resp=%+v err=%v calls=%s", resp, err, joined(f.calls))
		}
	})

	t.Run("empty_route_uses_purpose", func(t *testing.T) {
		f := &fakeHub{answers: answers{"": ok("purpose-model")}}
		resp, err := Hub{Route: &Route{}, call: f.call}.Complete(context.Background(), shortReq)
		if err != nil || resp.Model != "purpose-model" || joined(f.calls) != "[]" {
			t.Fatalf("resp=%+v err=%v calls=%s", resp, err, joined(f.calls))
		}
	})

	t.Run("long_only_route_uses_long_for_long_calls_and_legacy_for_short_calls", func(t *testing.T) {
		rt := &Route{Long: "synth-long-only", LongAbove: 5000}
		if !rt.Enabled() {
			t.Fatal("long-only route should report Enabled() == true")
		}
		f := &fakeHub{answers: answers{
			"synth-long-only": ok("synth-long-only"),
			"":                ok("purpose-model"),
		}}
		respLong, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), longReq)
		if err != nil || respLong.Model != "synth-long-only" {
			t.Fatalf("long call: resp=%+v err=%v", respLong, err)
		}
		respShort, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), shortReq)
		if err != nil || respShort.Model != "purpose-model" {
			t.Fatalf("short call: resp=%+v err=%v", respShort, err)
		}
		if joined(f.calls) != "[synth-long-only],[]" {
			t.Fatalf("calls = %s, want [synth-long-only],[]", joined(f.calls))
		}
	})
}

package model

// check regression: a Hub with no configured Route but a Request carrying its own
// candidate chain (the History Lane dedicated model) must send "models" through
// model.complete instead of falling into the legacy purpose-model path and
// silently dropping the override. The fakeHub call seam captures the wire params.

import (
	"context"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHubNilRouteWithRequestModelsSendsChain(t *testing.T) {
	f := &fakeHub{
		answers: answers{
			"vendor/synth-lane-model": ok("vendor/synth-lane-model"),
			"":                        ok("purpose-model"),
		},
	}
	h := Hub{Route: nil, call: f.call}
	req := Request{
		Step:      "daily",
		Tier:      Small,
		System:    "sys",
		User:      "{}",
		MaxTokens: 16384,
		Models:    []string{"vendor/synth-lane-model"},
	}
	resp, err := h.Complete(context.Background(), req)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if resp.Text == "" {
		t.Fatal("empty response")
	}
	if len(f.calls) != 1 {
		t.Fatalf("model.complete calls = %d, want 1", len(f.calls))
	}
	gotModels := f.calls[0]
	if len(gotModels) != 1 || gotModels[0] != "vendor/synth-lane-model" {
		t.Fatalf("wire models = %v, want [vendor/synth-lane-model] (override must not be dropped by the legacy path)", gotModels)
	}
}

// TestHubRouteWithDedicatedPrimaryUsesIndependentChain pins that a Route built
// with only the lane model as Primary answers through that candidate and does
// not consult a shared main chain.
func TestHubDedicatedLaneRouteChain(t *testing.T) {
	f := &fakeHub{
		answers: answers{
			"vendor/synth-lane-model": ok("vendor/synth-lane-model"),
		},
	}
	rt := &Route{Primary: []string{"vendor/synth-lane-model"}}
	h := Hub{Route: rt, call: f.call}
	resp, err := h.Complete(context.Background(), Request{Step: "daily", Tier: Small, User: "{}", MaxTokens: 1024})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if resp.Model == "" {
		t.Fatal("response should report the answering model")
	}
	if len(f.calls) != 1 || len(f.calls[0]) != 1 || f.calls[0][0] != "vendor/synth-lane-model" {
		t.Fatalf("route chain calls = %v, want [[vendor/synth-lane-model]]", f.calls)
	}
	// The wire params type still carries the models field (compile-time guard
	// that the chain path serializes ModelCompleteParams.Models).
	var _ wire.ModelCompleteParams = wire.ModelCompleteParams{Models: []string{"x"}}
}

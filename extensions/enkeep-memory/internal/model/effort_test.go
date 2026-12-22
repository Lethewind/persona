package model

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestChainParamsLegacyJSONOmitsEffortFields(t *testing.T) {
	p := chainParams{
		ModelCompleteParams: wire.ModelCompleteParams{
			Messages: []wire.ModelMessage{{Role: wire.ModelRoleUser, Content: "synth input"}},
		},
		Models: []string{"synth-fast", "synth-deep"},
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"messages":[{"role":"user","content":"synth input"}],"models":["synth-fast","synth-deep"]}`
	if string(b) != want {
		t.Fatalf("legacy params changed:\n got %s\nwant %s", b, want)
	}
	if strings.Contains(string(b), `"candidates"`) || strings.Contains(string(b), `"effort"`) {
		t.Fatalf("legacy request must not gain candidate/effort fields: %s", b)
	}
}

func TestCandidatesForMixedEffortList(t *testing.T) {
	r := Request{
		Effort: "high",
		Efforts: map[string]string{
			"synth-fast":    "off",
			"synth-default": "", // explicit override: no effort, despite the global high
		},
	}
	got := candidatesFor([]string{"synth-fast", "synth-balanced", "synth-default"}, r)
	want := []candidate{
		{Model: "synth-fast", Effort: "off"},
		{Model: "synth-balanced", Effort: "high"},
		{Model: "synth-default"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("candidates = %#v, want %#v", got, want)
	}

	b, err := json.Marshal(chainParams{Candidates: got})
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Models     []string `json:"models"`
		Candidates []struct {
			Model  string `json:"model"`
			Effort string `json:"effort"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Models != nil {
		t.Fatalf("models must be absent with candidates, got %v", decoded.Models)
	}
	if len(decoded.Candidates) != 3 {
		t.Fatalf("candidates = %d, want 3", len(decoded.Candidates))
	}
	if decoded.Candidates[0].Effort != "off" || decoded.Candidates[1].Effort != "high" || decoded.Candidates[2].Effort != "" {
		t.Fatalf("efforts = %#v", decoded.Candidates)
	}
	// The third entry has no effort key at all (omitempty), not "effort":"".
	if strings.Contains(string(b), `"model":"synth-default","effort"`) {
		t.Fatalf("empty effort must be omitted: %s", b)
	}
}

func TestCandidatesForNoEffortStaysLegacy(t *testing.T) {
	models := []string{"synth-a", "synth-b"}
	for _, r := range []Request{
		{},
		{Effort: "ultra"},
		{Effort: "   "},
		{Efforts: map[string]string{"synth-a": "unknown"}},
	} {
		if got := candidatesFor(models, r); got != nil {
			t.Errorf("candidatesFor(%+v) = %#v, want nil", r, got)
		}
	}
}

func TestNormalizeEffortProtocolValuesAndBoundaries(t *testing.T) {
	for _, want := range []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"} {
		if got := normalizeEffort(want); got != want {
			t.Errorf("normalizeEffort(%q) = %q, want %q", want, got, want)
		}
		if got := normalizeEffort("  " + strings.ToUpper(want) + "  "); got != want {
			t.Errorf("normalizeEffort(case/space %q) = %q, want %q", want, got, want)
		}
	}
	for _, bad := range []string{"", "none", "on", "ultra", "low-high", "maximal"} {
		if got := normalizeEffort(bad); got != "" {
			t.Errorf("normalizeEffort(%q) = %q, want empty", bad, got)
		}
	}
}

func TestCandidatesForDeduplicatesAndCapsAtEight(t *testing.T) {
	models := []string{"synth-a", "synth-a", "", "synth-b", "synth-c", "synth-d", "synth-e", "synth-f", "synth-g", "synth-h", "synth-i"}
	got := candidatesFor(models, Request{Effort: "low"})
	if len(got) != 8 {
		t.Fatalf("candidates = %d, want 8: %#v", len(got), got)
	}
	seen := map[string]bool{}
	for i, c := range got {
		if c.Model == "" || seen[c.Model] {
			t.Fatalf("empty or duplicate candidate at %d: %#v", i, got)
		}
		seen[c.Model] = true
		if c.Effort != "low" {
			t.Errorf("%s effort = %q, want low", c.Model, c.Effort)
		}
	}
	if got[0].Model != "synth-a" || got[7].Model != "synth-h" {
		t.Fatalf("order/preserved entries = %#v", got)
	}
}

func TestSupportsCandidateEffort(t *testing.T) {
	if SupportsCandidateEffort(nil) || SupportsCandidateEffort([]string{"other", "model_complete"}) {
		t.Fatal("unrelated capabilities must not enable candidates")
	}
	if !SupportsCandidateEffort([]string{"other", capabilityModelCandidateEffort}) {
		t.Fatal("advertised capability not recognized")
	}
}

func TestHubChainedSelectsWireForm(t *testing.T) {
	models := []string{"synth-fast", "synth-deep"}
	tests := []struct {
		name           string
		supported      bool
		r              Request
		wantModels     bool
		wantCandidates int
	}{
		{name: "older hub ignores effort", supported: false, r: Request{Effort: "low"}, wantModels: true},
		{name: "capable hub without effort keeps models", supported: true, r: Request{}, wantModels: true},
		{name: "invalid effort keeps models", supported: true, r: Request{Effort: "ultra"}, wantModels: true},
		{name: "valid effort uses candidates", supported: true, r: Request{Effort: "off"}, wantCandidates: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got chainParams
			h := Hub{SupportsCandidateEffort: tc.supported, call: func(_ context.Context, params, _ any) error {
				got = params.(chainParams)
				return nil
			}}
			if _, err := h.chained(context.Background(), tc.r, models); err != nil {
				t.Fatal(err)
			}
			if tc.wantModels {
				if !reflect.DeepEqual(got.Models, models) || got.Candidates != nil {
					t.Fatalf("models form = models %v candidates %#v", got.Models, got.Candidates)
				}
			} else {
				if got.Models != nil || len(got.Candidates) != tc.wantCandidates {
					t.Fatalf("candidates form = models %v candidates %#v", got.Models, got.Candidates)
				}
				for _, c := range got.Candidates {
					if c.Effort != "off" {
						t.Errorf("%s effort = %q, want off", c.Model, c.Effort)
					}
				}
			}
		})
	}
}

func TestRouteCompletePassesEffortThrough(t *testing.T) {
	rt := &Route{Primary: []string{"synth-fast", "synth-fallback"}}
	var calls []chainParams
	h := Hub{Route: rt, SupportsCandidateEffort: true, call: func(_ context.Context, params, out any) error {
		p := params.(chainParams)
		calls = append(calls, p)
		return put(chainResult{
			ModelCompleteResult: wire.ModelCompleteResult{
				Text: `{"ok":true}`, JSON: json.RawMessage(`{"ok":true}`), Model: "synth-upstream", StopReason: "end_turn",
			},
			Candidate: "synth-fast",
		}, out)
	}}
	resp, err := h.Complete(context.Background(), Request{
		Step: "daily", User: "synth input", MaxTokens: 100, Effort: "low",
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Model != "synth-upstream" {
		t.Fatalf("response model = %q", resp.Model)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	if calls[0].Models != nil || len(calls[0].Candidates) != 2 {
		t.Fatalf("route request = models %v candidates %#v", calls[0].Models, calls[0].Candidates)
	}
	for _, c := range calls[0].Candidates {
		if c.Effort != "low" {
			t.Errorf("%s effort = %q, want low", c.Model, c.Effort)
		}
	}
}

func TestRouteDefaultEffortAndOverride(t *testing.T) {
	tests := []struct {
		name           string
		supported      bool
		routeEffort    string
		req            Request
		wantModels     []string
		wantCandidates []candidate
	}{
		{
			name:        "empty route effort keeps legacy models",
			supported:   true,
			routeEffort: "",
			req:         Request{Step: "daily", User: "synth input", MaxTokens: 100},
			wantModels:  []string{"synth-fast", "synth-fallback"},
		},
		{
			name:        "route effort low applies to every candidate",
			supported:   true,
			routeEffort: "low",
			req:         Request{Step: "daily", User: "synth input", MaxTokens: 100},
			wantCandidates: []candidate{
				{Model: "synth-fast", Effort: "low"},
				{Model: "synth-fallback", Effort: "low"},
			},
		},
		{
			name:        "older hub ignores route effort",
			supported:   false,
			routeEffort: "low",
			req:         Request{Step: "daily", User: "synth input", MaxTokens: 100},
			wantModels:  []string{"synth-fast", "synth-fallback"},
		},
		{
			name:        "explicit request effort overrides route effort",
			supported:   true,
			routeEffort: "low",
			req:         Request{Step: "daily", User: "synth input", MaxTokens: 100, Effort: "high"},
			wantCandidates: []candidate{
				{Model: "synth-fast", Effort: "high"},
				{Model: "synth-fallback", Effort: "high"},
			},
		},
		{
			name:        "per-model empty override clears route effort for that candidate",
			supported:   true,
			routeEffort: "low",
			req:         Request{Step: "daily", User: "synth input", MaxTokens: 100, Efforts: map[string]string{"synth-fallback": ""}},
			wantCandidates: []candidate{
				{Model: "synth-fast", Effort: "low"},
				{Model: "synth-fallback", Effort: ""},
			},
		},
		{
			name:        "invalid explicit request effort does not fall back to route effort",
			supported:   true,
			routeEffort: "low",
			req:         Request{Step: "daily", User: "synth input", MaxTokens: 100, Effort: "ultra"},
			wantModels:  []string{"synth-fast", "synth-fallback"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rt := &Route{Primary: []string{"synth-fast", "synth-fallback"}, Effort: tc.routeEffort}
			var got chainParams
			h := Hub{Route: rt, SupportsCandidateEffort: tc.supported, call: func(_ context.Context, params, out any) error {
				got = params.(chainParams)
				return put(chainResult{
					ModelCompleteResult: wire.ModelCompleteResult{
						Text: `{"ok":true}`, JSON: json.RawMessage(`{"ok":true}`), Model: "synth-upstream", StopReason: "end_turn",
					},
					Candidate: "synth-fast",
				}, out)
			}}
			if _, err := h.Complete(context.Background(), tc.req); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Models, tc.wantModels) {
				t.Errorf("Models = %#v, want %#v", got.Models, tc.wantModels)
			}
			if !reflect.DeepEqual(got.Candidates, tc.wantCandidates) {
				t.Errorf("Candidates = %#v, want %#v", got.Candidates, tc.wantCandidates)
			}
		})
	}
}

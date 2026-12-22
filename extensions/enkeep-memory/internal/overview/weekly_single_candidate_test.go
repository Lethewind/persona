package overview

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona/sdk/go/wire"
)

type captureModel struct {
	reqs []model.Request
}

func (m *captureModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.reqs = append(m.reqs, r)
	return model.Response{Text: `{"ok":true}`}, nil
}

func TestRunnerCallSingleCandidateAndNonClaudePassthrough(t *testing.T) {
	m := &captureModel{}
	r := &Runner{
		M:     m,
		Long:  "gemini-2.5-pro",
		Short: "gemini-2.5-flash",
		Lang:  "en",
	}
	run := &Run{}
	var out struct {
		OK bool `json:"ok"`
	}

	if err := r.call(context.Background(), run, "synth", model.Medium, "sys", nil, map[string]string{"k": "v"}, 1024, &out); err != nil {
		t.Fatalf("medium call: %v", err)
	}
	if err := r.call(context.Background(), run, "counter", model.Small, "sys", nil, map[string]string{"k": "v"}, 1024, &out); err != nil {
		t.Fatalf("small call: %v", err)
	}

	if len(m.reqs) != 2 {
		t.Fatalf("calls = %d, want 2", len(m.reqs))
	}
	if !slices.Equal(m.reqs[0].Models, []string{"gemini-2.5-pro"}) {
		t.Fatalf("medium call models = %v, want single [gemini-2.5-pro]", m.reqs[0].Models)
	}
	if !slices.Equal(m.reqs[1].Models, []string{"gemini-2.5-flash"}) {
		t.Fatalf("small call models = %v, want single [gemini-2.5-flash]", m.reqs[1].Models)
	}
}

func TestRunnerCallEmptyModelsStayEmptyWhenNoActiveRoute(t *testing.T) {
	m := &captureModel{}
	r := &Runner{
		M:    m,
		Lang: "en",
	}
	run := &Run{}
	var out struct {
		OK bool `json:"ok"`
	}

	if err := r.call(context.Background(), run, "synth", model.Medium, "sys", nil, map[string]string{"k": "v"}, 1024, &out); err != nil {
		t.Fatalf("medium call with empty models: %v", err)
	}
	if err := r.call(context.Background(), run, "counter", model.Small, "sys", nil, map[string]string{"k": "v"}, 1024, &out); err != nil {
		t.Fatalf("small call with empty models: %v", err)
	}

	if len(m.reqs) != 2 {
		t.Fatalf("calls = %d, want 2", len(m.reqs))
	}
	if len(m.reqs[0].Models) != 0 || len(m.reqs[1].Models) != 0 {
		t.Fatalf("empty tier models must stay empty, got medium=%v small=%v", m.reqs[0].Models, m.reqs[1].Models)
	}
}

// TestRunnerCallFailClosedThroughRealHub verifies through a real model.Hub{Route: ...} that:
// 1) forbidden tier models fail closed with 0 upstream calls (never falling back to Route);
// 2) empty tier models while an explicit Primary/Fallback route is active fail closed with 0 upstream calls;
// 3) a configured single tier model sends only that model and never pulls in Route.Primary/Fallback;
// 4) an explicit purpose / blank default route with no forbidden models still uses the hub purpose path.
func TestRunnerCallFailClosedThroughRealHub(t *testing.T) {
	makeHub := func(rt *model.Route) (model.Hub, *int, *[][]string) {
		var calls int
		var seen [][]string
		hub := model.Hub{
			Route: rt,
			TestCall: func(_ context.Context, params, out any) error {
				calls++
				b, _ := json.Marshal(params)
				var p struct {
					Models []string `json:"models"`
				}
				_ = json.Unmarshal(b, &p)
				seen = append(seen, slices.Clone(p.Models))
				cand := "purpose-model"
				if len(p.Models) > 0 {
					cand = p.Models[0]
				}
				res := struct {
					wire.ModelCompleteResult
					Candidate string `json:"candidate,omitempty"`
				}{
					ModelCompleteResult: wire.ModelCompleteResult{
						Text:       `{"ok":true}`,
						JSON:       json.RawMessage(`{"ok":true}`),
						Model:      cand,
						StopReason: "end_turn",
					},
					Candidate: cand,
				}
				rb, _ := json.Marshal(res)
				return json.Unmarshal(rb, out)
			},
		}
		return hub, &calls, &seen
	}

	t.Run("forbidden_model_fails_closed_with_zero_hub_calls", func(t *testing.T) {
		rt := &model.Route{
			Primary:  []string{"synth-primary"},
			Long:     "gpt-5.4",
			Short:    "o3-mini",
			Fallback: []string{"synth-fallback"},
		}
		hub, calls, _ := makeHub(rt)
		// Both filtered-flag path (overviewRunner) and direct forbidden-string path must fail closed.
		rFiltered := &Runner{M: hub, Long: "", Short: "", LongForbidden: true, ShortForbidden: true, RequireTierModels: true, Lang: "en"}
		rDirect := &Runner{M: hub, Long: "gpt-5.4", Short: "o3-mini", Lang: "en"}
		var out struct {
			OK bool `json:"ok"`
		}
		for _, tc := range []struct {
			name string
			r    *Runner
			tier model.Tier
		}{
			{"filtered_medium", rFiltered, model.Medium},
			{"filtered_small", rFiltered, model.Small},
			{"direct_medium", rDirect, model.Medium},
			{"direct_small", rDirect, model.Small},
		} {
			run := &Run{}
			err := tc.r.call(context.Background(), run, "synth", tc.tier, "sys", nil, map[string]string{"k": "v"}, 1024, &out)
			if !errors.Is(err, model.ErrUnavailable) {
				t.Fatalf("%s: err = %v, want ErrUnavailable", tc.name, err)
			}
			if run.Calls != 0 {
				t.Fatalf("%s: run.Calls = %d, want 0", tc.name, run.Calls)
			}
		}
		if *calls != 0 {
			t.Fatalf("upstream hub calls = %d, want 0 (forbidden model must never penetrate Route)", *calls)
		}
	})

	t.Run("forbidden_model_fails_closed_even_in_purpose_mode", func(t *testing.T) {
		hub, calls, _ := makeHub(nil)
		r := &Runner{M: hub, Long: "", LongForbidden: true, Lang: "en"}
		var out struct {
			OK bool `json:"ok"`
		}
		err := r.call(context.Background(), &Run{}, "synth", model.Medium, "sys", nil, map[string]string{"k": "v"}, 1024, &out)
		if !errors.Is(err, model.ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
		if *calls != 0 {
			t.Fatalf("upstream hub calls = %d, want 0", *calls)
		}
	})

	t.Run("active_primary_fallback_route_with_empty_tier_fails_closed_with_zero_hub_calls", func(t *testing.T) {
		rt := &model.Route{
			Primary:  []string{"synth-primary"},
			Fallback: []string{"synth-fallback"},
		}
		hub, calls, _ := makeHub(rt)
		r := &Runner{M: hub, Long: "", Short: "", Lang: "en"}
		var out struct {
			OK bool `json:"ok"`
		}
		for _, tier := range []model.Tier{model.Medium, model.Small} {
			run := &Run{}
			err := r.call(context.Background(), run, "synth", tier, "sys", nil, map[string]string{"k": "v"}, 1024, &out)
			if !errors.Is(err, model.ErrUnavailable) {
				t.Fatalf("tier=%v err = %v, want ErrUnavailable", tier, err)
			}
			if run.Calls != 0 {
				t.Fatalf("tier=%v run.Calls = %d, want 0", tier, run.Calls)
			}
		}
		if *calls != 0 {
			t.Fatalf("upstream hub calls = %d, want 0 (empty tier must not penetrate Primary/Fallback)", *calls)
		}
	})

	t.Run("active_route_with_only_short_set_isolates_short_and_fails_closed_on_medium", func(t *testing.T) {
		rt := &model.Route{
			Primary:  []string{"synth-primary"},
			Short:    "gemini-2.5-flash",
			Fallback: []string{"synth-fallback"},
		}
		hub, calls, seen := makeHub(rt)
		r := &Runner{M: hub, Long: "", Short: "gemini-2.5-flash", RequireTierModels: true, Lang: "en"}
		var out struct {
			OK bool `json:"ok"`
		}
		if err := r.call(context.Background(), &Run{}, "synth", model.Medium, "sys", nil, map[string]string{"k": "v"}, 1024, &out); !errors.Is(err, model.ErrUnavailable) {
			t.Fatalf("medium err = %v, want ErrUnavailable", err)
		}
		if err := r.call(context.Background(), &Run{}, "counter", model.Small, "sys", nil, map[string]string{"k": "v"}, 1024, &out); err != nil {
			t.Fatalf("small err = %v, want nil", err)
		}
		if *calls != 1 || len(*seen) != 1 || !slices.Equal((*seen)[0], []string{"gemini-2.5-flash"}) {
			t.Fatalf("calls=%d seen=%v, want single call with [gemini-2.5-flash]", *calls, *seen)
		}
	})

	t.Run("purpose_or_blank_default_route_allows_empty_tier_models", func(t *testing.T) {
		hub, calls, seen := makeHub(nil)
		r := &Runner{M: hub, Long: "", Short: "", Lang: "en"}
		var out struct {
			OK bool `json:"ok"`
		}
		if err := r.call(context.Background(), &Run{}, "synth", model.Medium, "sys", nil, map[string]string{"k": "v"}, 1024, &out); err != nil {
			t.Fatalf("purpose medium err = %v, want nil", err)
		}
		if *calls != 1 || len(*seen) != 1 || len((*seen)[0]) != 0 {
			t.Fatalf("calls=%d seen=%v, want 1 purpose call with empty models", *calls, *seen)
		}
	})
}

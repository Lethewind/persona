package model

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestStrictModels_FailsClosedOnAllFiveFallbackPaths(t *testing.T) {
	okResult := func(m string) func() (wire.ModelCompleteResult, error) {
		return func() (wire.ModelCompleteResult, error) {
			return wire.ModelCompleteResult{Text: `{"candidates":[]}`, Model: m}, nil
		}
	}

	baseReq := func() Request {
		return Request{
			Step:         "stance",
			Tier:         Small,
			System:       "sys",
			User:         "usr",
			Models:       []string{"gemini-2.5-flash", "claude-haiku-5-5"},
			StrictModels: true,
		}
	}

	t.Run("path1_cached_legacy_hub_fails_closed", func(t *testing.T) {
		f := &fakeHub{
			answers: map[string]func() (wire.ModelCompleteResult, error){
				"": okResult("gpt-5.4"),
			},
		}
		rt := &Route{Primary: []string{"gemini-2.5-flash"}, Short: "claude-haiku-5-5"}
		rt.setLegacy()
		h := &Hub{call: f.call, Route: rt}

		_, err := h.Complete(context.Background(), baseReq())
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
		if len(f.calls) != 0 {
			t.Fatalf("expected 0 hub calls when legacy flag is set under StrictModels, got %d", len(f.calls))
		}
	})

	t.Run("path2_old_hub_invalid_params_models_fails_closed", func(t *testing.T) {
		f := &fakeHub{
			old: true,
			answers: map[string]func() (wire.ModelCompleteResult, error){
				"": okResult("gpt-5.4"),
			},
		}
		rt := &Route{Primary: []string{"gemini-2.5-flash"}, Short: "claude-haiku-5-5"}
		h := &Hub{call: f.call, Route: rt}

		_, err := h.Complete(context.Background(), baseReq())
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
		// Must not retry without models.
		if len(f.calls) != 1 || len(f.calls[0]) == 0 {
			t.Fatalf("expected exactly 1 call with non-empty models, got %v", f.calls)
		}
	})

	t.Run("path3_hub_off_empty_candidate_fails_closed", func(t *testing.T) {
		f := &fakeHub{
			off: true,
			answers: map[string]func() (wire.ModelCompleteResult, error){
				"": okResult("gpt-5.4"),
			},
		}
		rt := &Route{Primary: []string{"gemini-2.5-flash"}, Short: "claude-haiku-5-5"}
		h := &Hub{call: f.call, Route: rt}

		_, err := h.Complete(context.Background(), baseReq())
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
	})

	t.Run("path4_hub_custom_override_outside_chain_fails_closed", func(t *testing.T) {
		f := &fakeHub{
			custom: []string{"gpt-5.4"},
			answers: map[string]func() (wire.ModelCompleteResult, error){
				"gpt-5.4": okResult("gpt-5.4"),
			},
		}
		rt := &Route{Primary: []string{"gemini-2.5-flash"}, Short: "claude-haiku-5-5"}
		h := &Hub{call: f.call, Route: rt}

		_, err := h.Complete(context.Background(), baseReq())
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
	})

	t.Run("path5a_all_not_offered_no_purpose_fallback", func(t *testing.T) {
		f := &fakeHub{
			answers: map[string]func() (wire.ModelCompleteResult, error){
				"": okResult("gpt-5.4"),
			},
		}
		rt := &Route{Primary: []string{"gemini-2.5-flash"}, Short: "claude-haiku-5-5"}
		h := &Hub{call: f.call, Route: rt}

		_, err := h.Complete(context.Background(), baseReq())
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
		for i, c := range f.calls {
			if len(c) == 0 {
				t.Fatalf("call %d fell back to empty models (purpose default)", i)
			}
		}
	})

	t.Run("path5b_only_format_or_not_offered_no_purpose_fallback", func(t *testing.T) {
		f := &fakeHub{
			answers: map[string]func() (wire.ModelCompleteResult, error){
				"": okResult("gpt-5.4"),
				"gemini-2.5-flash": func() (wire.ModelCompleteResult, error) {
					data, _ := json.Marshal(wire.ModelInvalidOutput{Text: "not json", Problem: "bad json"})
					return wire.ModelCompleteResult{}, &ext.Error{
						Code:    wire.ModelErrorCodeInvalidOutput,
						Message: "invalid output",
						Data:    data,
					}
				},
			},
		}
		rt := &Route{Primary: []string{"gemini-2.5-flash"}, Short: "claude-haiku-5-5"}
		h := &Hub{call: f.call, Route: rt}

		_, err := h.Complete(context.Background(), baseReq())
		if err == nil {
			t.Fatalf("expected error, got nil")
		}
		for i, c := range f.calls {
			if len(c) == 0 {
				t.Fatalf("call %d fell back to empty models (purpose default)", i)
			}
		}
	})

	t.Run("hub_once_empty_models_strict_fails_closed", func(t *testing.T) {
		f := &fakeHub{
			answers: map[string]func() (wire.ModelCompleteResult, error){
				"": okResult("gpt-5.4"),
			},
		}
		h := &Hub{call: f.call}
		req := Request{
			Step:         "stance",
			Tier:         Small,
			System:       "sys",
			User:         "usr",
			Models:       nil,
			StrictModels: true,
		}
		_, err := h.Complete(context.Background(), req)
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
		if len(f.calls) != 0 {
			t.Fatalf("expected 0 calls on StrictModels with empty Models, got %d", len(f.calls))
		}
	})

	t.Run("happy_path_allowed_candidate_succeeds", func(t *testing.T) {
		f := &fakeHub{
			answers: map[string]func() (wire.ModelCompleteResult, error){
				"gemini-2.5-flash": okResult("gemini-2.5-flash"),
			},
		}
		rt := &Route{Primary: []string{"gemini-2.5-flash"}, Short: "claude-haiku-5-5"}
		h := &Hub{call: f.call, Route: rt}

		resp, err := h.Complete(context.Background(), baseReq())
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if resp.Model != "gemini-2.5-flash" {
			t.Fatalf("resp.Model = %q, want gemini-2.5-flash", resp.Model)
		}
	})
}

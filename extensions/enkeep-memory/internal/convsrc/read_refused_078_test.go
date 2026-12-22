package convsrc

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHubMessagesErrorClassification078(t *testing.T) {
	refusalCases := []struct {
		name string
		code string
		msg  string
		also error
	}{
		{name: "bad_request_private_segment", code: "bad_request", msg: "Open this message through its conversation."},
		{name: "bad_request_temporarily_unavailable", code: "bad_request", msg: "This conversation is temporarily unavailable."},
		{name: "bad_request_missing_generation", code: "bad_request", msg: "Conversation history is not ready yet."},
		{name: "forbidden", code: "forbidden", msg: "access forbidden"},
		{name: "refused", code: "refused", msg: "read refused"},
		{name: "conversation_deleted", code: "conversation_deleted", msg: "conversation was deleted"},
		{name: "not_found", code: wire.AssistantErrorCodeNotFound, msg: "no conversation in assistant space"},
		{name: "permission_denied", code: wire.ErrorCodePermissionDenied, msg: "scope denied for conversation", also: ErrNoAccess},
	}

	since := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	until := since.Add(24 * time.Hour)

	for _, tc := range refusalCases {
		t.Run("refusal_"+tc.name, func(t *testing.T) {
			hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
				"assistant.messages": func(json.RawMessage) (any, error) {
					return nil, &ext.Error{Code: tc.code, Message: tc.msg}
				},
			})
			_, err := (Hub{H: hub}).Messages(context.Background(), "seg-synth-1", since, until)
			if err == nil {
				t.Fatalf("expected error for code %q", tc.code)
			}
			if !errors.Is(err, ErrReadRefused) || !errors.Is(err, kbsrc.ErrReadRefused) {
				t.Fatalf("code %q: err=%v, want ErrReadRefused", tc.code, err)
			}
			var xe *ext.Error
			if !errors.As(err, &xe) || xe.Code != tc.code {
				t.Fatalf("code %q: errors.As(*ext.Error) = (%v, %+v), want code preserved", tc.code, errors.As(err, &xe), xe)
			}
			if tc.also != nil && !errors.Is(err, tc.also) {
				t.Fatalf("code %q: err=%v, also want %v", tc.code, err, tc.also)
			}
			if errors.Is(err, ErrAway) {
				t.Fatalf("code %q must not match ErrAway: %v", tc.code, err)
			}
		})
	}

	transientCases := []struct {
		name     string
		err      *ext.Error
		wantAway bool
		wantNoAc bool
	}{
		{name: "assistant_offline", err: &ext.Error{Code: wire.AssistantErrorCodeAssistantOffline, Message: "assistant offline"}, wantAway: true},
		{name: "machine_offline", err: &ext.Error{Code: wire.AssistantErrorCodeMachineOffline, Message: "machine offline"}, wantAway: true},
		{name: "conversation_busy", err: &ext.Error{Code: "conversation_busy", Message: "conversation busy"}},
		{name: "rate_limited", err: &ext.Error{Code: wire.AssistantErrorCodeRateLimited, Message: "rate limited"}},
		{name: "queue_full", err: &ext.Error{Code: wire.AssistantErrorCodeQueueFull, Message: "queue full"}},
		{name: "invalid_params", err: &ext.Error{Code: wire.AssistantErrorCodeInvalidParams, Message: "invalid params"}},
		{name: "internal", err: &ext.Error{Code: "internal", Message: "internal error"}},
		{name: "empty_code", err: &ext.Error{Message: "unstructured transport error"}},
		{name: "unknown_method", err: &ext.Error{Code: wire.ErrorCodeUnknownMethod, Message: "unknown method"}, wantNoAc: true},
		{name: "unsupported", err: &ext.Error{Code: wire.ErrorCodeUnsupported, Message: "unsupported"}, wantNoAc: true},
	}

	for _, tc := range transientCases {
		t.Run("non_refusal_"+tc.name, func(t *testing.T) {
			hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
				"assistant.messages": func(json.RawMessage) (any, error) {
					return nil, tc.err
				},
			})
			_, err := (Hub{H: hub}).Messages(context.Background(), "conv-synth-2", since, until)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if errors.Is(err, ErrReadRefused) {
				t.Fatalf("%s must NOT map to ErrReadRefused: %v", tc.name, err)
			}
			var xe *ext.Error
			if !errors.As(err, &xe) || xe.Code != tc.err.Code {
				t.Fatalf("%s: errors.As(*ext.Error) = (%v, %+v), want code %q preserved", tc.name, errors.As(err, &xe), xe, tc.err.Code)
			}
			if tc.wantAway && !errors.Is(err, ErrAway) {
				t.Fatalf("%s: err=%v, want ErrAway", tc.name, err)
			}
			if tc.wantNoAc && !errors.Is(err, ErrNoAccess) {
				t.Fatalf("%s: err=%v, want ErrNoAccess", tc.name, err)
			}
		})
	}

	t.Run("context_deadline_exceeded_not_refused", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
			"assistant.messages": func(json.RawMessage) (any, error) {
				return wire.AssistantMessagesResult{}, nil
			},
		})
		_, err := (Hub{H: hub}).Messages(ctx, "conv-synth-timeout", since, until)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v, want context.DeadlineExceeded", err)
		}
		if errors.Is(err, ErrReadRefused) {
			t.Fatalf("timeout must NOT map to ErrReadRefused: %v", err)
		}
	})
}

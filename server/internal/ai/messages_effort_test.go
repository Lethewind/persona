package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMessagesApplyReasoningEffortOffByModel(t *testing.T) {
	disabled := map[string]any{"type": "disabled"}
	for _, tc := range []struct {
		name             string
		model            string
		effort           string
		wantThinking     any
		wantOutputConfig any
	}{
		// Non-Claude models receive thinking.disabled when "off" reaches ApplyReasoningEffort, whatever levels
		// their catalog declares (only ModelNoEffort stops it earlier, in messagesEffortForRequest).
		{name: "gpt-6-astra off", model: "gpt-6-astra", effort: "off", wantThinking: disabled},
		{name: "gpt-6-astra none", model: "gpt-6-astra", effort: "none", wantThinking: disabled},
		{name: "gpt-6-astra disabled", model: "gpt-6-astra", effort: "disabled", wantThinking: disabled},
		{name: "custom/fast-model off", model: "custom/fast-model", effort: "off", wantThinking: disabled},
		{name: "acme/chat-v1 off", model: "acme/chat-v1", effort: "off", wantThinking: disabled},
		{name: "unknown non-claude model off", model: "custom-model", effort: "off", wantThinking: disabled},
		// Confirmed Claude models retain their exact existing behavior.
		{name: "claude-haiku-5-5 off", model: "claude-haiku-5-5", effort: "off", wantThinking: disabled},
		{name: "claude-sonnet-4-6 off", model: "claude-sonnet-4-6", effort: "off", wantThinking: disabled},
		{name: "claude-opus-4-6 off", model: "claude-opus-4-6", effort: "off", wantThinking: disabled},
		{name: "claude-3-7-sonnet dated off", model: "claude-3-7-sonnet-20250219", effort: "off", wantThinking: disabled},
		{name: "prefixed claude off", model: "anthropic/claude-sonnet-4-6", effort: "off", wantThinking: disabled},
		{name: "bedrock claude off", model: "us.anthropic.claude-haiku-4-5-20251001-v1:0", effort: "off", wantThinking: disabled},
		{name: "claude-sonnet-5-5 off", model: "claude-sonnet-5-5", effort: "off", wantThinking: map[string]any{"type": "between_tools"}, wantOutputConfig: map[string]any{"effort": "low"}},
		{name: "claude-opus-5-5 off", model: "claude-opus-5-5", effort: "off", wantOutputConfig: map[string]any{"effort": "low"}},
		{name: "claude-fable-5-1 off", model: "claude-fable-5-1", effort: "off", wantOutputConfig: map[string]any{"effort": "low"}},
		{name: "claude-mythos-preview off", model: "claude-mythos-preview", effort: "off", wantOutputConfig: map[string]any{"effort": "low"}},
		// Explicit non-off efforts still encode output_config.effort (normalized lowercase & trimmed).
		{name: "gpt-6-astra explicit low", model: "gpt-6-astra", effort: "low", wantOutputConfig: map[string]any{"effort": "low"}},
		{name: "claude-haiku-5-5 explicit high", model: "claude-haiku-5-5", effort: "high", wantOutputConfig: map[string]any{"effort": "high"}},
		{name: "mixed-case whitespace explicit high normalized", model: "acme/chat-v1", effort: " HIGH ", wantOutputConfig: map[string]any{"effort": "high"}},
		{name: "mixed-case whitespace off normalized", model: "acme/chat-v1", effort: " Off ", wantThinking: disabled},
		{name: "whitespace-only effort omitted", model: "acme/chat-v1", effort: "   "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{}
			if ok := ApplyReasoningEffort(body, "messages", tc.model, tc.effort); !ok {
				t.Fatalf("ApplyReasoningEffort(%q, %q) = false, want true", tc.model, tc.effort)
			}
			if !reflect.DeepEqual(body["thinking"], tc.wantThinking) {
				t.Fatalf("thinking = %#v, want %#v (body=%v)", body["thinking"], tc.wantThinking, body)
			}
			if !reflect.DeepEqual(body["output_config"], tc.wantOutputConfig) {
				t.Fatalf("output_config = %#v, want %#v (body=%v)", body["output_config"], tc.wantOutputConfig, body)
			}
		})
	}
}

func TestMessagesEffortRejectionRetryAndCache(t *testing.T) {
	const unsupportedNone = `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'none' is not supported with the 'gpt-6-astra' model. Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."}}`

	t.Run("strips thinking on unsupported none 400, succeeds, and remembers for next call", func(t *testing.T) {
		var requests []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			requests = append(requests, body)
			if body["thinking"] != nil {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, unsupportedNone)
				return
			}
			_, _ = fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
		}))
		defer srv.Close()

		client := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "example-key", Model: "claude-haiku-5-5"})
		for i := range 2 {
			reply, err := client.Chat(context.Background(), Request{
				System:          "sys",
				Messages:        []Message{{Role: RoleUser, Content: "ping"}},
				MaxTokens:       64,
				DisableThinking: true,
			})
			if err != nil || reply.Text != "ok" {
				t.Fatalf("call %d: reply=%+v err=%v", i+1, reply, err)
			}
		}
		// Call 1: attempt 1 with thinking.disabled -> 400, attempt 2 without thinking -> 200.
		// Call 2: cached rejection -> 1 request without thinking -> 200.
		if len(requests) != 3 {
			t.Fatalf("requests = %d, want 3: %v", len(requests), requests)
		}
		if requests[0]["thinking"] == nil {
			t.Fatalf("first attempt should have sent thinking: %v", requests[0])
		}
		for _, idx := range []int{1, 2} {
			if _, ok := requests[idx]["thinking"]; ok {
				t.Fatalf("request %d unexpectedly sent thinking: %v", idx+1, requests[idx])
			}
			if _, ok := requests[idx]["output_config"]; ok {
				t.Fatalf("request %d unexpectedly sent output_config: %v", idx+1, requests[idx])
			}
		}

		// An off-only value rejection must not suppress an explicit non-off effort level.
		highClient := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "example-key", Model: "claude-haiku-5-5", ReasoningEffort: "high"})
		if _, err := highClient.Chat(context.Background(), Request{
			Messages:  []Message{{Role: RoleUser, Content: "ping"}},
			MaxTokens: 64,
		}); err != nil {
			t.Fatalf("explicit high call failed: %v", err)
		}
		if len(requests) != 4 {
			t.Fatalf("requests after high call = %d, want 4", len(requests))
		}
		if oc, _ := requests[3]["output_config"].(map[string]any); oc["effort"] != "high" {
			t.Fatalf("explicit high effort was suppressed by off-only rejection: %v", requests[3])
		}
	})

	t.Run("strips output_config on unsupported field 400 and caches for all efforts", func(t *testing.T) {
		var requests []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			requests = append(requests, body)
			if body["output_config"] != nil || body["thinking"] != nil {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported parameter: 'output_config'"}}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
		}))
		defer srv.Close()

		client := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "example-key", Model: "gpt-6-astra", ReasoningEffort: "low"})
		for i := range 2 {
			if reply, err := client.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "ping"}}, MaxTokens: 64}); err != nil || reply.Text != "ok" {
				t.Fatalf("call %d: reply=%+v err=%v", i+1, reply, err)
			}
		}
		if len(requests) != 3 {
			t.Fatalf("requests = %d, want 3: %v", len(requests), requests)
		}
		if requests[0]["output_config"] == nil {
			t.Fatalf("first attempt should have sent output_config: %v", requests[0])
		}
		for _, idx := range []int{1, 2} {
			if _, ok := requests[idx]["output_config"]; ok {
				t.Fatalf("request %d unexpectedly sent output_config: %v", idx+1, requests[idx])
			}
		}
	})

	t.Run("non-claude unknown catalog strips thinking on 400, caches off for 1h, preserves positive effort, and vice versa", func(t *testing.T) {
		var requests []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			requests = append(requests, body)
			if body["thinking"] != nil {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"thinking.type: 'disabled' is not supported for this model"}}`)
				return
			}
			if oc, _ := body["output_config"].(map[string]any); oc["effort"] == "xhigh" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"output_config.effort: invalid value 'xhigh'"}}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
		}))
		defer srv.Close()

		// 1. Unknown-catalog non-Claude model sends thinking.disabled on DisableThinking, retries on 400, and caches.
		client := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "example-key", Model: "acme/chat-v1"})
		for i := range 2 {
			reply, err := client.Chat(context.Background(), Request{
				System:          "sys",
				Messages:        []Message{{Role: RoleUser, Content: "ping"}},
				MaxTokens:       64,
				DisableThinking: true,
			})
			if err != nil || reply.Text != "ok" {
				t.Fatalf("off call %d: reply=%+v err=%v", i+1, reply, err)
			}
		}
		// 2. Positive effort ("high") is not suppressed by the off-only rejection.
		highClient := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "example-key", Model: "acme/chat-v1", ReasoningEffort: "high"})
		if _, err := highClient.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "ping"}}, MaxTokens: 64}); err != nil {
			t.Fatalf("high call failed: %v", err)
		}
		// 3. Vice versa on a separate model: rejecting "xhigh" caches only "xhigh" without suppressing "off" or "low".
		xhighClient := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "example-key", Model: "custom/fast-model", ReasoningEffort: "xhigh"})
		if _, err := xhighClient.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "ping"}}, MaxTokens: 64}); err != nil {
			t.Fatalf("xhigh call failed: %v", err)
		}
		// Second xhigh call hits cache (1 request, omitted).
		if _, err := xhighClient.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "ping"}}, MaxTokens: 64}); err != nil {
			t.Fatalf("second xhigh call failed: %v", err)
		}
		// Low call on same model is NOT suppressed by xhigh value rejection.
		lowClient := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "example-key", Model: "custom/fast-model", ReasoningEffort: "low"})
		if _, err := lowClient.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "ping"}}, MaxTokens: 64}); err != nil {
			t.Fatalf("low call failed: %v", err)
		}
		// Off call on same model is NOT suppressed by xhigh value rejection (still attempts thinking.disabled first).
		if _, err := lowClient.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "ping"}}, MaxTokens: 64, DisableThinking: true}); err != nil {
			t.Fatalf("off call after xhigh rejection failed: %v", err)
		}

		// Expected requests:
		// 0: acme/chat-v1 off attempt 1 (thinking.disabled -> 400)
		// 1: acme/chat-v1 off attempt 2 (stripped -> 200)
		// 2: acme/chat-v1 off call 2 (cached -> stripped -> 200)
		// 3: acme/chat-v1 high (output_config.effort=high -> 200)
		// 4: custom/fast-model xhigh attempt 1 (output_config.effort=xhigh -> 400)
		// 5: custom/fast-model xhigh attempt 2 (stripped -> 200)
		// 6: custom/fast-model xhigh call 2 (cached -> stripped -> 200)
		// 7: custom/fast-model low (output_config.effort=low -> 200)
		// 8: custom/fast-model off attempt 1 (thinking.disabled -> 400)
		// 9: custom/fast-model off attempt 2 (stripped -> 200)
		if len(requests) != 10 {
			t.Fatalf("requests = %d, want 10: %v", len(requests), requests)
		}
		if th, _ := requests[0]["thinking"].(map[string]any); th["type"] != "disabled" {
			t.Fatalf("request 0 thinking = %v, want disabled", requests[0]["thinking"])
		}
		if _, has := requests[1]["thinking"]; has {
			t.Fatalf("request 1 unexpectedly kept thinking: %v", requests[1])
		}
		if _, has := requests[2]["thinking"]; has {
			t.Fatalf("request 2 unexpectedly sent thinking despite 1h cache: %v", requests[2])
		}
		if oc, _ := requests[3]["output_config"].(map[string]any); oc["effort"] != "high" {
			t.Fatalf("request 3 output_config = %v, want high", requests[3]["output_config"])
		}
		if oc, _ := requests[4]["output_config"].(map[string]any); oc["effort"] != "xhigh" {
			t.Fatalf("request 4 output_config = %v, want xhigh", requests[4]["output_config"])
		}
		if _, has := requests[5]["output_config"]; has {
			t.Fatalf("request 5 unexpectedly kept output_config: %v", requests[5])
		}
		if _, has := requests[6]["output_config"]; has {
			t.Fatalf("request 6 unexpectedly sent output_config despite cache: %v", requests[6])
		}
		if oc, _ := requests[7]["output_config"].(map[string]any); oc["effort"] != "low" {
			t.Fatalf("request 7 output_config = %v, want low", requests[7]["output_config"])
		}
		if th, _ := requests[8]["thinking"].(map[string]any); th["type"] != "disabled" {
			t.Fatalf("request 8 thinking = %v, want disabled (xhigh rejection must not suppress off)", requests[8]["thinking"])
		}
		if _, has := requests[9]["thinking"]; has {
			t.Fatalf("request 9 unexpectedly kept thinking on retry: %v", requests[9])
		}
	})

	t.Run("streaming SSE with OnText retries on 400 and uses 1h cache on second call", func(t *testing.T) {
		var requests []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			requests = append(requests, body)
			if body["thinking"] != nil {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, unsupportedNone)
				return
			}
			w.Header().Set("content-type", "text/event-stream")
			for _, ev := range []string{
				`{"type":"message_start","message":{"model":"custom/fast-model","usage":{"input_tokens":12}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hel"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
				`{"type":"message_stop"}`,
			} {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
			}
		}))
		defer srv.Close()

		client := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "stream-key", Model: "custom/fast-model"})
		for call := range 2 {
			var streamed []string
			reply, err := client.Chat(context.Background(), Request{
				System:          "sys",
				Messages:        []Message{{Role: RoleUser, Content: "ping"}},
				MaxTokens:       64,
				DisableThinking: true,
				OnText:          func(chunk string) { streamed = append(streamed, chunk) },
			})
			if err != nil {
				t.Fatalf("stream call %d failed: %v", call+1, err)
			}
			if reply.Text != "hello" || strings.Join(streamed, "") != "hello" || len(streamed) != 2 {
				t.Fatalf("stream call %d: reply=%+v streamed=%q", call+1, reply, streamed)
			}
			if reply.Usage.InputTokens != 12 || reply.Usage.OutputTokens != 5 {
				t.Fatalf("stream call %d usage=%+v", call+1, reply.Usage)
			}
		}
		if len(requests) != 3 {
			t.Fatalf("stream requests = %d, want 3 (2 on first call + 1 cached on second): %v", len(requests), requests)
		}
		if requests[0]["stream"] != true || requests[0]["thinking"] == nil {
			t.Fatalf("stream request 0 = %v, want stream=true and thinking.disabled", requests[0])
		}
		for _, idx := range []int{1, 2} {
			if requests[idx]["stream"] != true {
				t.Fatalf("stream request %d missing stream=true: %v", idx, requests[idx])
			}
			if _, ok := requests[idx]["thinking"]; ok {
				t.Fatalf("stream request %d unexpectedly sent thinking: %v", idx, requests[idx])
			}
		}
	})

	t.Run("unrelated 400 and non-400 errors never retry or poison cache", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			body   string
		}{
			{"prompt too long", http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`},
			{"context length code", http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"context length exceeded"}}`},
			{"max_tokens invalid", http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: 100000 > 8192, which is the maximum allowed number of output tokens"}}`},
			{"invalid image", http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"Invalid image: image/bmp is not supported"}}`},
			{"model name with thinking word", http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"Invalid model 'acme/thinking-v1': model is not supported"}}`},
			{"tool_choice none", http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'invalid' for 'tool_choice'. Supported values are: 'auto', 'any', 'none'."}}`},
			{"policy ceiling", http.StatusBadRequest, `{"type":"error","error":{"code":"reasoning_effort_above_ceiling","message":"reasoning_effort high exceeds the ceiling"}}`},
			{"echoed thinking in details", http.StatusBadRequest, `{"error":{"message":"Unsupported parameter: temperature","param":"temperature","details":{"thinking":{"type":"disabled"}}}}`},
			{"http 401 unauthorized with effort text", http.StatusUnauthorized, `{"type":"error","error":{"type":"authentication_error","message":"thinking is not supported"}}`},
			{"http 403 forbidden with effort text", http.StatusForbidden, `{"type":"error","error":{"type":"permission_error","message":"thinking is not supported"}}`},
			{"http 429 rate limit with effort text", http.StatusTooManyRequests, `{"type":"error","error":{"type":"rate_limit_error","message":"Unsupported value: 'none'. Supported values are: 'low', 'high'."}}`},
			{"http 500 server error with effort text", http.StatusInternalServerError, `{"type":"error","error":{"type":"api_error","message":"thinking is not supported"}}`},
			{"http 503 unavailable with effort text", http.StatusServiceUnavailable, `{"type":"error","error":{"type":"overloaded_error","message":"thinking cannot be disabled"}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var requests []map[string]any
				failNext := true
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					requests = append(requests, body)
					if failNext {
						failNext = false
						w.WriteHeader(tc.status)
						_, _ = fmt.Fprint(w, tc.body)
						return
					}
					_, _ = fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
				}))
				defer srv.Close()

				client := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "example-key", Model: "custom/fast-model"})
				_, err := client.Chat(context.Background(), Request{
					Messages:        []Message{{Role: RoleUser, Content: "ping"}},
					MaxTokens:       64,
					DisableThinking: true,
				})
				if err == nil {
					t.Fatalf("expected HTTP %d error, got nil", tc.status)
				}
				if len(requests) != 1 {
					t.Fatalf("calls = %d, want 1 (must not retry HTTP %d)", len(requests), tc.status)
				}
				if OmitMessagesEffort(srv.URL, "example-key", "custom/fast-model", "", "off") {
					t.Fatalf("HTTP %d poisoned processMessagesEffortCache", tc.status)
				}
				// Verify a subsequent call still sends thinking.disabled when not rate-limited.
				if tc.status != http.StatusTooManyRequests && tc.status != http.StatusServiceUnavailable {
					if reply, err := client.Chat(context.Background(), Request{
						Messages:        []Message{{Role: RoleUser, Content: "ping"}},
						MaxTokens:       64,
						DisableThinking: true,
					}); err != nil || reply.Text != "ok" {
						t.Fatalf("follow-up call failed: reply=%+v err=%v", reply, err)
					}
					if len(requests) != 2 {
						t.Fatalf("follow-up requests = %d, want 2", len(requests))
					}
					if th, _ := requests[1]["thinking"].(map[string]any); th["type"] != "disabled" {
						t.Fatalf("follow-up thinking = %v, want disabled (cache must not be poisoned)", requests[1]["thinking"])
					}
				}
			})
		}
	})
}

func TestMessagesRejectsEffortClassification(t *testing.T) {
	for _, tc := range []struct {
		name           string
		body           string
		wantRejected   bool
		wantAllEfforts bool
	}{
		{"real gpt-6-astra unsupported none", `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'none' is not supported with the 'gpt-6-astra' model. Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."}}`, true, false},
		{"thinking parameter unsupported", `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported parameter: 'thinking'"}}`, true, true},
		{"output_config unknown field", `{"type":"error","error":{"type":"invalid_request_error","message":"Unknown field: output_config"}}`, true, true},
		{"thinking is not supported", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking is not supported for this model"}}`, true, true},
		{"model does not support output_config", `{"type":"error","error":{"type":"invalid_request_error","message":"this model does not support output_config"}}`, true, true},
		{"thinking.type disabled rejected", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking.type: 'disabled' is not supported for this model"}}`, true, false},
		{"thinking cannot be disabled", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking cannot be disabled for this model"}}`, true, false},
		{"thinking may not be disabled", `{"type":"error","error":{"type":"invalid_request_error","message":"Thinking may not be disabled for this model."}}`, true, false},
		{"disabling thinking is not supported", `{"type":"error","error":{"type":"invalid_request_error","message":"Disabling thinking is not supported for this model"}}`, true, false},
		{"turning off thinking is not supported", `{"type":"error","error":{"type":"invalid_request_error","message":"Turning off thinking is not supported for this model"}}`, true, false},
		{"model does not support turning off thinking", `{"type":"error","error":{"type":"invalid_request_error","message":"This model does not support turning off thinking"}}`, true, false},
		{"model does not support thinking with type disabled", `{"type":"error","error":{"type":"invalid_request_error","message":"This model does not support thinking with type='disabled'"}}`, true, false},
		{"thinking is not supported with type disabled", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking is not supported with type disabled"}}`, true, false},
		{"thinking is not allowed when disabled", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking is not allowed when disabled"}}`, true, false},
		{"thinking is not supported in disabled mode", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking is not supported in disabled mode"}}`, true, false},
		{"thinking is not supported: disabled", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking is not supported: disabled"}}`, true, false},
		{"thinking is not supported for this model when type is disabled", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking is not supported for this model when type is 'disabled'"}}`, true, false},
		{"thinking is not supported for model qwen-max", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking is not supported for model 'qwen-max'"}}`, true, true},
		{"for this model thinking.type disabled is invalid", `{"type":"error","error":{"type":"invalid_request_error","message":"For this model, thinking.type='disabled' is invalid"}}`, true, false},
		{"param thinking model colon thinking.type disabled is invalid", `{"error":{"param":"thinking","message":"model 'gpt-6-astra': thinking.type 'disabled' is invalid"}}`, true, false},
		{"for model thinking is not available", `{"type":"error","error":{"type":"invalid_request_error","message":"For model 'gpt-6-astra', thinking is not available"}}`, true, true},
		{"for model output_config.effort xhigh is invalid", `{"type":"error","error":{"type":"invalid_request_error","message":"For model 'acme/chat-v1', output_config.effort 'xhigh' is invalid"}}`, true, false},
		{"thinking.type disabled is invalid", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking.type: 'disabled' is invalid"}}`, true, false},
		{"output_config.effort max is invalid", `{"type":"error","error":{"type":"invalid_request_error","message":"output_config.effort 'max' is invalid"}}`, true, false},
		{"disabled is invalid for thinking.type", `{"type":"error","error":{"type":"invalid_request_error","message":"'disabled' is invalid for thinking.type"}}`, true, false},
		{"does not support thinking colon none", `{"type":"error","error":{"type":"invalid_request_error","message":"does not support thinking: none"}}`, true, false},
		{"setting thinking is not allowed", `{"type":"error","error":{"type":"invalid_request_error","message":"setting thinking is not allowed for this model"}}`, true, false},
		{"output_config not supported when effort is max", `{"type":"error","error":{"type":"invalid_request_error","message":"output_config is not supported when effort is max"}}`, true, false},
		{"model does not support thinking.type=disabled", `{"type":"error","error":{"type":"invalid_request_error","message":"this model does not support thinking.type=disabled"}}`, true, false},
		{"model does not support thinking disabled", `{"type":"error","error":{"type":"invalid_request_error","message":"this model does not support thinking disabled"}}`, true, false},
		{"thinking.type must be enabled", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking.type must be 'enabled'"}}`, true, false},
		{"extended thinking is required", `{"type":"error","error":{"type":"invalid_request_error","message":"Extended thinking is required for this model"}}`, true, false},
		{"short string error does not clobber message", `{"error":"invalid_request_error","message":"thinking.type: 'disabled' is not supported"}`, true, false},
		{"short string error does not clobber string detail", `{"error":"Bad Request","detail":"thinking cannot be disabled for this model"}`, true, false},
		{"nested short string error does not clobber nested message", `{"error":{"error":"invalid_request_error","message":"thinking.type: 'disabled' is not supported"}}`, true, false},
		{"fastapi object detail thinking disabled", `{"detail":{"type":"invalid_request_error","message":"thinking cannot be disabled for this model"}}`, true, false},
		{"fastapi object detail context_length_exceeded vetoed", `{"detail":{"type":"invalid_request_error","code":"context_length_exceeded","message":"thinking exceeded context"}}`, false, false},
		{"fastapi string detail ceiling vetoed", `{"error":"Bad Request","detail":"reasoning_effort_above_ceiling"}`, false, false},
		{"outer ceiling code not shadowed by inner code", `{"code":"reasoning_effort_above_ceiling","error":{"code":"invalid_request_error","message":"effort is not allowed"}}`, false, false},
		{"fastapi string detail thinking disabled", `{"detail":"thinking cannot be disabled for this model"}`, true, false},
		{"pydantic thinking type enum", `{"detail":[{"loc":["body","thinking","type"],"msg":"Input should be 'enabled'"}]}`, true, false},
		{"pydantic v2 extra_forbidden type", `{"detail":[{"loc":["body","thinking"],"msg":"extra fields not permitted","type":"extra_forbidden"}]}`, true, true},
		{"pydantic v1 value_error.extra type", `{"detail":[{"loc":["body","thinking"],"msg":"extra fields not permitted","type":"value_error.extra"}]}`, true, true},
		{"pydantic v1 value_error.const unexpected value", `{"detail":[{"loc":["body","thinking","type"],"msg":"unexpected value; permitted: 'enabled'","type":"value_error.const"}]}`, true, false},
		{"pydantic v1 unexpected value without type", `{"detail":[{"loc":["body","thinking","type"],"msg":"unexpected value; permitted: 'enabled'"}]}`, true, false},
		{"pydantic literal_error type", `{"detail":[{"loc":["body","output_config","effort"],"msg":"Input should be 'low' or 'high'","type":"literal_error"}]}`, true, false},
		{"pydantic enum type", `{"detail":[{"loc":["body","output_config","effort"],"msg":"value is not a valid enumeration member","type":"enum"}]}`, true, false},
		{"output_config.effort invalid value", `{"type":"error","error":{"type":"invalid_request_error","message":"output_config.effort: invalid value 'max'"}}`, true, false},
		{"invalid param with explicit thinking param", `{"error":{"message":"Invalid parameter","param":"thinking"}}`, true, false},
		{"model x unsupported value none still matched", `{"type":"error","error":{"type":"invalid_request_error","message":"model 'x' unsupported value 'none'. Supported values are: 'low', 'medium', 'high'."}}`, true, false},
		{"pydantic thinking extra field", `{"detail":[{"loc":["body","thinking"],"msg":"Extra inputs are not permitted"}]}`, true, true},
		{"pydantic output_config enum", `{"detail":[{"loc":["body","output_config","effort"],"msg":"Input should be 'low', 'medium' or 'high'"}]}`, true, false},
		{"openai unsupported_value with param", `{"error":{"code":"unsupported_value","message":"Unsupported value: 'none'","param":"reasoning_effort"}}`, true, false},
		{"prompt too long not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`, false, false},
		{"prompt too long for reasoning model not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long for reasoning model"}}`, false, false},
		{"max_tokens not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: 100000 > 8192"}}`, false, false},
		{"invalid max_tokens for thinking model not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"invalid max_tokens for thinking model"}}`, false, false},
		{"invalid image not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"Invalid image: image/bmp is not supported"}}`, false, false},
		{"invalid image for reasoning model not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"invalid image for reasoning model"}}`, false, false},
		{"bare invalid without param not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"Invalid request: reasoning model requires at least one user message"}}`, false, false},
		{"when thinking is enabled tool_choice not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"tool_choice cannot be 'any' when thinking is enabled"}}`, false, false},
		{"when extended thinking is enabled temperature not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"temperature must be 1 when extended thinking is enabled"}}`, false, false},
		{"thinking budget_tokens constraint not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens must be greater than thinking.budget_tokens"}}`, false, false},
		{"model name containing thinking hyphen not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"Invalid model 'acme/thinking-v1': model is not supported"}}`, false, false},
		{"model name with colon thinking not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"acme/qwen3:thinking is not supported"}}`, false, false},
		{"model name with slash thinking not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"acme/thinking is not supported"}}`, false, false},
		{"model name with dot thinking not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"vendor/model.thinking is not supported"}}`, false, false},
		{"model acme/thinking is invalid not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"model 'acme/thinking' is invalid"}}`, false, false},
		{"model acme/qwen3:thinking is not available not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"model acme/qwen3:thinking is not available"}}`, false, false},
		{"unknown model not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"unknown model: custom/fast-model"}}`, false, false},
		{"model not found not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"model 'acme/chat-v1' not found"}}`, false, false},
		{"model does not exist not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"The model 'acme/chat-v1' does not exist"}}`, false, false},
		{"tool_choice none not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'invalid' for 'tool_choice'. Supported values are: 'auto', 'any', 'none'."}}`, false, false},
		{"context_length_exceeded code not retried", `{"error":{"code":"context_length_exceeded","message":"thinking exceeded context"}}`, false, false},
		{"model_not_found code not retried", `{"error":{"code":"model_not_found","message":"thinking not supported"}}`, false, false},
		{"policy ceiling code not retried", `{"error":{"code":"reasoning_effort_above_ceiling","message":"reasoning_effort high exceeds the ceiling"}}`, false, false},
		{"other param not retried", `{"error":{"message":"Unsupported parameter","param":"temperature"}}`, false, false},
		{"echoed thinking in details not retried", `{"error":{"message":"Unsupported parameter: max_tokens","param":"max_tokens","details":{"thinking":{"type":"disabled"}}}}`, false, false},
		{"model unsupported not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"model 'gpt-6-astra' is not supported"}}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotRejected, gotAll := MessagesRejectsEffort([]byte(tc.body))
			if gotRejected != tc.wantRejected || gotAll != tc.wantAllEfforts {
				t.Fatalf("MessagesRejectsEffort() = (%v, %v), want (%v, %v)", gotRejected, gotAll, tc.wantRejected, tc.wantAllEfforts)
			}
		})
	}
}

func TestMessagesEffortCacheScopeAndExpiry(t *testing.T) {
	oldNow := now
	current := time.Now()
	now = func() time.Time { return current }
	t.Cleanup(func() { now = oldNow })

	base := messagesEffortCacheKey("https://gw.example.com", "k1", "gpt-6-astra", "node-a")
	for _, equivalent := range []string{
		"https://gw.example.com/",
		"https://gw.example.com/v1",
		"https://gw.example.com/v1/",
		"https://gw.example.com/v1/messages",
		"https://gw.example.com/v1/messages/",
	} {
		if got := messagesEffortCacheKey(equivalent, "k1", "gpt-6-astra", "node-a"); got != base {
			t.Fatalf("equivalent base URL %q split cache key: got %q, want %q", equivalent, got, base)
		}
	}
	proxyBase := messagesEffortCacheKey("https://gw.example.com/proxy", "k1", "gpt-6-astra", "node-a")
	if proxyBase != messagesEffortCacheKey("https://gw.example.com/proxy/v1", "k1", "gpt-6-astra", "node-a") ||
		proxyBase != messagesEffortCacheKey("https://gw.example.com/proxy/v1/messages", "k1", "gpt-6-astra", "node-a") {
		t.Fatal("prefixed /v1 or /v1/messages suffix split cache key")
	}
	// A bare /messages deployment prefix stays distinct from root, while its /v1 and /v1/messages variants match it.
	messagesPrefix := messagesEffortCacheKey("https://gw.example.com/messages", "k1", "gpt-6-astra", "node-a")
	if messagesPrefix == base {
		t.Fatal("deployment prefix /messages collided with root base URL")
	}
	if messagesPrefix != messagesEffortCacheKey("https://gw.example.com/messages/v1", "k1", "gpt-6-astra", "node-a") ||
		messagesPrefix != messagesEffortCacheKey("https://gw.example.com/messages/v1/messages", "k1", "gpt-6-astra", "node-a") {
		t.Fatal("deployment prefix /messages did not match its /v1 and /v1/messages forms")
	}
	for _, other := range []string{
		messagesEffortCacheKey("https://other.example.com", "k1", "gpt-6-astra", "node-a"),
		messagesEffortCacheKey("https://gw.example.com", "k2", "gpt-6-astra", "node-a"),
		messagesEffortCacheKey("https://gw.example.com", "k1", "claude-haiku-5-5", "node-a"),
		messagesEffortCacheKey("https://gw.example.com", "k1", "gpt-6-astra", "node-b"),
		proxyBase,
		messagesPrefix,
	} {
		if other == base {
			t.Fatal("different baseURL, key, model, or route shared a cache key")
		}
	}

	cache := &messagesEffortCache{}
	for i := 0; i < messagesEffortCompatLimit+10; i++ {
		current = current.Add(time.Second)
		cache.rememberMessagesEffortRejection(fmt.Sprintf("entry-%d", i), "off", true)
	}
	if len(cache.entries) != messagesEffortCompatLimit {
		t.Fatalf("cache size = %d, want %d", len(cache.entries), messagesEffortCompatLimit)
	}
	if cache.omitMessagesEffort("entry-0", "off") {
		t.Fatal("oldest entry was not evicted")
	}
	if !cache.omitMessagesEffort(fmt.Sprintf("entry-%d", messagesEffortCompatLimit+9), "high") {
		t.Fatal("newest all-efforts entry did not match high")
	}

	cache.rememberMessagesEffortRejection("off-only", "none", false)
	if !cache.omitMessagesEffort("off-only", "off") || !cache.omitMessagesEffort("off-only", "disabled") {
		t.Fatal("off-only rejection did not match off/disabled spellings")
	}
	if cache.omitMessagesEffort("off-only", "high") {
		t.Fatal("off-only rejection suppressed explicit high effort")
	}
	current = current.Add(2 * time.Hour)
	if cache.omitMessagesEffort("off-only", "off") {
		t.Fatal("expired off-only entry still applied")
	}
}

func TestMessagesEffortCacheConcurrentSafety(t *testing.T) {
	cache := &messagesEffortCache{}
	var wg sync.WaitGroup
	efforts := []string{"off", "none", "disabled", "low", "high", "xhigh"}
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 200 {
				key := fmt.Sprintf("k-%d", (worker*17+i)%(messagesEffortCompatLimit+16))
				effort := efforts[(worker+i)%len(efforts)]
				if i%3 == 0 {
					cache.rememberMessagesEffortRejection(key, effort, i%6 == 0)
				} else {
					_ = cache.omitMessagesEffort(key, effort)
				}
			}
		}(g)
	}
	wg.Wait()
	cache.mu.Lock()
	size := len(cache.entries)
	cache.mu.Unlock()
	if size > messagesEffortCompatLimit {
		t.Fatalf("cache size after concurrent updates = %d, want <= %d", size, messagesEffortCompatLimit)
	}
}

func TestMessagesEffortForRequestWithModelCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  Config
		req  Request
		want string
	}{
		{
			name: "non-claude with declared low..max catalog keeps DisableThinking off",
			cfg:  Config{Model: "gpt-6-astra", ReasoningEffort: "high", ModelEfforts: []string{"low", "medium", "high", "xhigh", "max"}},
			req:  Request{DisableThinking: true},
			want: "off",
		},
		{
			name: "non-claude with declared low..high catalog keeps ReasoningEffort off",
			cfg:  Config{Model: "acme/chat-v1", ReasoningEffort: "off", ModelEfforts: []string{"low", "medium", "high"}},
			req:  Request{},
			want: "off",
		},
		{
			name: "non-claude without catalog efforts sends off for DisableThinking",
			cfg:  Config{Model: "custom/fast-model", ReasoningEffort: "high"},
			req:  Request{DisableThinking: true},
			want: "off",
		},
		{
			name: "non-claude without catalog efforts sends off for ReasoningEffort off",
			cfg:  Config{Model: "acme/chat-v1", ReasoningEffort: "off"},
			req:  Request{},
			want: "off",
		},
		{
			name: "non-claude without catalog efforts sends off for ReasoningEffort none",
			cfg:  Config{Model: "acme/chat-v1", ReasoningEffort: "none"},
			req:  Request{},
			want: "off",
		},
		{
			name: "non-claude without catalog efforts leaves empty effort omitted",
			cfg:  Config{Model: "custom/fast-model"},
			req:  Request{},
			want: "",
		},
		{
			name: "non-claude with catalog explicitly listing off sends off",
			cfg:  Config{Model: "acme/chat-v1", ModelEfforts: []string{"off", "low", "high"}},
			req:  Request{DisableThinking: true},
			want: "off",
		},
		{
			name: "non-claude with catalog explicitly listing none sends off",
			cfg:  Config{Model: "acme/chat-v1", ReasoningEffort: "off", ModelEfforts: []string{"none", "low", "high"}},
			req:  Request{},
			want: "off",
		},
		{
			name: "non-claude with catalog explicitly listing disabled sends off",
			cfg:  Config{Model: "acme/chat-v1", ModelEfforts: []string{"disabled", "medium"}},
			req:  Request{DisableThinking: true},
			want: "off",
		},
		{
			name: "non-claude with mixed-case whitespace Off and Low catalog sends off",
			cfg:  Config{Model: "acme/chat-v1", ModelEfforts: []string{" Off ", " Low "}},
			req:  Request{DisableThinking: true},
			want: "off",
		},
		{
			name: "non-claude with mixed-case whitespace NONE and HIGH catalog sends off",
			cfg:  Config{Model: "acme/chat-v1", ReasoningEffort: " OFF ", ModelEfforts: []string{" NONE ", " HIGH "}},
			req:  Request{},
			want: "off",
		},
		{
			name: "non-claude with mixed-case whitespace LOW and HIGH catalog normalizes explicit high",
			cfg:  Config{Model: "acme/chat-v1", ReasoningEffort: " HIGH ", ModelEfforts: []string{" LOW ", " HIGH "}},
			req:  Request{},
			want: "high",
		},
		{
			name: "whitespace-only ReasoningEffort is treated as empty",
			cfg:  Config{Model: "acme/chat-v1", ReasoningEffort: "   "},
			req:  Request{},
			want: "",
		},
		{
			name: "ModelNoEffort suppresses DisableThinking and explicit effort for claude",
			cfg:  Config{Model: "claude-haiku-5-5", ReasoningEffort: "high", ModelNoEffort: true},
			req:  Request{DisableThinking: true},
			want: "",
		},
		{
			name: "ModelNoEffort suppresses DisableThinking and explicit effort for non-claude",
			cfg:  Config{Model: "custom/fast-model", ReasoningEffort: "off", ModelNoEffort: true},
			req:  Request{DisableThinking: true},
			want: "",
		},
		{
			name: "claude-haiku-5-5 with catalog efforts keeps off for DisableThinking",
			cfg:  Config{Model: "claude-haiku-5-5", ModelEfforts: []string{"low", "medium", "high"}},
			req:  Request{DisableThinking: true},
			want: "off",
		},
		{
			name: "non-claude with medium+high catalog keeps off",
			cfg:  Config{Model: "gpt-6-astra", ModelEfforts: []string{"medium", "high"}},
			req:  Request{DisableThinking: true},
			want: "off",
		},
		{
			name: "non-claude with non-messages catalog lacking off keeps off",
			cfg:  Config{Model: "acme/chat-v1", ModelEfforts: []string{"minimal"}},
			req:  Request{DisableThinking: true},
			want: "off",
		},
		{
			name: "unsupported configured effort dropped when catalog excludes it",
			cfg:  Config{Model: "gpt-6-astra", ReasoningEffort: "max", ModelEfforts: []string{"low", "medium"}},
			req:  Request{},
			want: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := messagesEffortForRequest(tc.cfg, tc.req); got != tc.want {
				t.Fatalf("messagesEffortForRequest() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMessagesGatewayErrorSummaryExcludesPlainBodyAndRedactsSecrets(t *testing.T) {
	answer := func(status int, body string, secrets ...string) error {
		return newHTTPError(&http.Response{StatusCode: status, Header: http.Header{}}, []byte(body), secrets...)
	}

	// Plain non-JSON body never yields a GatewayErrorMessage (#18514).
	if got := GatewayErrorMessage(answer(502, "private-provider-token private-instruction")); got != "" {
		t.Fatalf("plain body GatewayErrorMessage = %q, want empty", got)
	}
	if strings.Contains(LogReason(answer(502, "private-provider-token")), "private-") {
		t.Fatal("LogReason leaked plain body")
	}

	// Structured JSON error.message is extracted, redacted, single-lined, and clipped to 120 runes.
	msg := "Unsupported value:\n\t'none' for Bearer tok-secret-123 and sk-ant-abcdef123456 and api_key=mykey99 and https://u:pass@gw.example.com with extra trailing context that pushes the message past one hundred twenty characters"
	body, _ := json.Marshal(map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    "invalid_request_error",
			"message": msg,
		},
	})
	got := GatewayErrorMessage(answer(400, string(body), "tok-secret-123"))
	if got == "" {
		t.Fatal("expected sanitized summary for structured JSON error.message")
	}
	if len([]rune(got)) > gatewayErrorMessageMaxRunes {
		t.Fatalf("summary rune len = %d, want <= %d: %q", len([]rune(got)), gatewayErrorMessageMaxRunes, got)
	}
	for _, secret := range []string{"tok-secret-123", "sk-ant-abcdef123456", "mykey99", "u:pass"} {
		if strings.Contains(got, secret) {
			t.Fatalf("GatewayErrorMessage leaked %q in %q", secret, got)
		}
	}
	if strings.ContainsAny(got, "\n\r\t") {
		t.Fatalf("GatewayErrorMessage kept control whitespace: %q", got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("long summary was not clipped with ellipsis: %q", got)
	}
	// Multi-byte UTF-8 clipping must count runes, not bytes.
	cjkBody, _ := json.Marshal(map[string]any{"error": map[string]any{"message": strings.Repeat("错", 150)}})
	cjkGot := GatewayErrorMessage(answer(400, string(cjkBody)))
	if len([]rune(cjkGot)) != gatewayErrorMessageMaxRunes {
		t.Fatalf("CJK summary rune len = %d, want %d", len([]rune(cjkGot)), gatewayErrorMessageMaxRunes)
	}
	// LogReason remains unchanged (never appends error.message).
	if lr := LogReason(answer(400, string(body))); lr != "ai: HTTP 400 invalid_request_error" {
		t.Fatalf("LogReason changed: %q", lr)
	}
}

func TestTruncatedWithoutTextUsesVisibleAnswer(t *testing.T) {
	for _, tc := range []struct {
		text, stop string
		want       bool
	}{
		{"", "max_tokens", true},
		{" \t\n", "max_tokens", true},
		{"{", "max_tokens", false},
		{"", "end_turn", false},
	} {
		raw := fmt.Sprintf(`{"stop_reason":%q,"content":[{"type":"thinking","thinking":"partial"},{"type":"text","text":%q}],"usage":{"output_tokens":100,"thinking_tokens":99}}`, tc.stop, tc.text)
		reply, _, err := readMessage(strings.NewReader(raw))
		if err != nil || reply.TruncatedWithoutText() != tc.want {
			t.Errorf("stop %q text %q: %+v, %v", tc.stop, tc.text, reply, err)
		}
	}
}

func TestLowEffortRetryMessagesPayload(t *testing.T) {
	cfg := Config{API: "messages", Model: "test", ReasoningEffort: "high"}
	var retry Request
	if !retry.TryLowEffort(cfg) {
		t.Fatal("expected low effort retry")
	}
	for _, tc := range []struct {
		req  Request
		want string
	}{{Request{}, "high"}, {retry, "low"}, {Request{}, "high"}} {
		body := map[string]any{}
		ApplyReasoningEffort(body, cfg.API, cfg.Model, messagesEffortForRequest(cfg, tc.req))
		if !reflect.DeepEqual(body, map[string]any{"output_config": map[string]any{"effort": tc.want}}) {
			t.Errorf("wanted only effort %s, got %v", tc.want, body)
		}
	}
}

func TestLowEffortRetryRechecksLeaf(t *testing.T) {
	var retry Request
	if !retry.TryLowEffort(Config{Model: "first", ReasoningEffort: "ultra"}) {
		t.Fatal("ultra should allow a low effort retry")
	}
	for _, api := range []string{"messages", "chat", "responses"} {
		for _, cfg := range []Config{
			{}, {Model: "  ", ReasoningEffort: "high"},
			{Model: "leaf", ReasoningEffort: "off"}, {Model: "leaf", ReasoningEffort: "none"},
			{Model: "leaf", ReasoningEffort: "disabled"}, {Model: "leaf", ReasoningEffort: "minimal"},
			{Model: "leaf", ReasoningEffort: "low"}, {Model: "leaf", ModelNoEffort: true},
			{Model: "leaf", ReasoningEffort: "high", ModelEfforts: []string{"high"}},
			{Model: "leaf", RunLauncher: "cli"},
		} {
			cfg.API = api
			var req Request
			if req.TryLowEffort(cfg) || effortForRequest(cfg, retry) != cfg.ReasoningEffort {
				t.Errorf("unexpected low effort override for %+v", cfg)
			}
		}
		cfg := Config{API: api, Model: "leaf", ReasoningEffort: "ultra", ModelEfforts: []string{"low", "ultra"}}
		if effortForRequest(cfg, retry) != "low" {
			t.Errorf("%s: eligible leaf did not lower ultra", api)
		}
	}
	for _, cfg := range []Config{
		{Model: "leaf", API: "gemini"},
		{Model: "chat-latest", API: "chat", BaseURL: "https://api.openai.com", ReasoningEffort: "medium"},
		{Model: "chat-latest", API: "responses", BaseURL: "https://api.openai.com", ReasoningEffort: "medium"},
	} {
		var req Request
		if req.TryLowEffort(cfg) || effortForRequest(cfg, retry) != cfg.ReasoningEffort {
			t.Errorf("unsupported connection override for %+v", cfg)
		}
	}
}

func TestResolvedDelegateObservesOnlyLeafConfig(t *testing.T) {
	leaf := NewRun(Config{Model: "leaf", ReasoningEffort: "ultra"}, func(context.Context, Request) (Reply, error) {
		return Reply{Truncated: true}, nil
	})
	client := NewResolved(func(context.Context) (*Client, error) {
		return NewDelegate(Config{Model: "wrapper", ReasoningEffort: "off"}, leaf.Chat), nil
	})
	var calls []string
	var req Request
	req.OnConfig = func(cfg Config) { calls = append(calls, cfg.Model+":"+cfg.ReasoningEffort) }
	if _, err := client.Chat(t.Context(), req); err != nil || !reflect.DeepEqual(calls, []string{"leaf:ultra"}) {
		t.Fatalf("observed %v, err %v", calls, err)
	}
}

func TestFilteredOffPreservesOmissionOnRetry(t *testing.T) {
	for _, api := range []string{"chat", "responses"} {
		cfg := Config{API: api, Model: "leaf", ModelEfforts: []string{"low", "high"}}
		for _, requested := range []string{"off", "none", "disabled"} {
			req := Request{}.WithRequestedEffort(requested, "")
			if effortForRequest(cfg, req) != "" || req.TryLowEffort(cfg) || effortForRequest(cfg, req) != "" {
				t.Errorf("%s: filtered %q must not request reasoning", api, requested)
			}
		}
		var unset Request
		if !unset.TryLowEffort(cfg) || effortForRequest(cfg, unset) != "low" {
			t.Errorf("%s: an unset default should allow a low effort retry", api)
		}
	}
}

package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPurposeCircuitLastFailureIncludesSanitizedGatewayMessage(t *testing.T) {
	t.Run("structured JSON error.message is appended and clipped to 120 chars with secrets redacted", func(t *testing.T) {
		longMsg := "Unsupported value: 'none' is not supported with Bearer secret-tok-123 and sk-proj-abc999999999 and the 'gpt-6-astra' model. Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": "error",
				"error": map[string]any{
					"type":    "invalid_request_error",
					"message": longMsg,
				},
			})
		}))
		defer srv.Close()

		_, callErr := ai.New(ai.Config{API: "messages", BaseURL: srv.URL, APIKey: "top-secret-key", Model: "gpt-6-astra"}).Chat(context.Background(), ai.Request{
			Messages:  []ai.Message{{Role: ai.RoleUser, Content: "ping"}},
			MaxTokens: 32,
		})
		if callErr == nil {
			t.Fatal("expected HTTP 400 error")
		}

		var book PurposeHealthBook
		key := PurposeHealthKey{Purpose: "kb", Provider: "launcher.gw", Model: "gpt-6-astra"}
		book.Record(key, callErr, false, 0, false, nil)
		snap := book.PurposeSnapshot(key.Purpose, key.Provider, key.Model)
		if snap == nil {
			t.Fatal("missing purpose snapshot")
		}
		if !strings.HasPrefix(snap.LastFailure, "ai: HTTP 400 invalid_request_error: ") {
			t.Fatalf("LastFailure = %q, want LogReason prefix followed by gateway error.message summary", snap.LastFailure)
		}
		summary := strings.TrimPrefix(snap.LastFailure, "ai: HTTP 400 invalid_request_error: ")
		if len([]rune(summary)) > 120 {
			t.Fatalf("gateway summary length = %d runes, want <= 120: %q", len([]rune(summary)), summary)
		}
		if strings.Contains(summary, "secret-tok-123") || strings.Contains(summary, "sk-proj-abc") || strings.Contains(summary, "top-secret-key") {
			t.Fatalf("LastFailure leaked credential: %q", snap.LastFailure)
		}
		if !strings.Contains(summary, "Unsupported value: 'none'") {
			t.Fatalf("LastFailure missing actionable gateway message: %q", snap.LastFailure)
		}
	})

	t.Run("plain non-JSON response body is never stored in LastFailure (#18514)", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprint(w, "private-provider-token private-instruction")
		}))
		defer srv.Close()

		_, callErr := ai.New(ai.Config{API: "messages", BaseURL: srv.URL, APIKey: "k", Model: "gpt-6-astra"}).Chat(context.Background(), ai.Request{
			Messages:  []ai.Message{{Role: ai.RoleUser, Content: "ping"}},
			MaxTokens: 32,
		})
		var book PurposeHealthBook
		key := PurposeHealthKey{Purpose: "kb", Provider: "launcher.gw", Model: "gpt-6-astra"}
		book.Record(key, callErr, false, 0, false, nil)
		snap := book.PurposeSnapshot(key.Purpose, key.Provider, key.Model)
		if snap == nil || snap.LastFailure != "ai: HTTP 502" {
			t.Fatalf("plain-body LastFailure = %+v, want exactly 'ai: HTTP 502'", snap)
		}
	})
}

func TestMessagesEffortUsesDeclaredModelCapabilities(t *testing.T) {
	s, mux := launcherTestService(t)
	var body map[string]any
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body = nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"type":"message","content":[{"type":"text","text":"pong"}]}`))
	}))
	defer gateway.Close()

	saved, _ := json.Marshal(map[string]any{
		"name": "msg-caps", "kind": "api", "api": "messages", "base_url": gateway.URL, "model": "gpt-6-astra", "api_key": fakeKey,
		"models": []proto.ProviderModel{
			{ID: "gpt-6-astra", Efforts: []string{"low", "medium", "high", "xhigh", "max"}},
			{ID: "gpt-no-effort", NoEffort: true},
			{ID: "gpt-mid-only", Efforts: []string{"medium", "high"}},
			{ID: "acme/chat-off", Efforts: []string{"low", "high"}, AllEfforts: []string{"none", "low", "high"}},
			{ID: "claude-haiku-5-5", Efforts: []string{"low", "medium", "high", "xhigh", "max"}},
		},
	})
	if code, raw := launcherCall(t, mux, http.MethodPost, "/api/v1/launchers", string(saved)); code != http.StatusOK {
		t.Fatal(raw)
	}

	for _, tc := range []struct {
		name             string
		model            string
		effort           string
		wantResolved     string
		wantThinking     string
		wantOutputEffort string
	}{
		{name: "gpt-6-astra off keeps thinking.disabled despite declared levels", model: "gpt-6-astra", effort: "off", wantResolved: "off", wantThinking: "disabled"},
		{name: "gpt-mid-only off keeps thinking.disabled", model: "gpt-mid-only", effort: "off", wantResolved: "off", wantThinking: "disabled"},
		{name: "gpt-mid-only excludes unsupported low", model: "gpt-mid-only", effort: "low", wantResolved: ""},
		{name: "gpt-no-effort suppresses high", model: "gpt-no-effort", effort: "high", wantResolved: ""},
		{name: "gpt-no-effort suppresses off", model: "gpt-no-effort", effort: "off", wantResolved: ""},
		{name: "non-claude with declared none sends thinking.disabled", model: "acme/chat-off", effort: "off", wantResolved: "off", wantThinking: "disabled"},
		{name: "claude-haiku-5-5 keeps off thinking.disabled", model: "claude-haiku-5-5", effort: "off", wantResolved: "off", wantThinking: "disabled"},
		{name: "unlisted non-claude sends thinking.disabled on off", model: "gpt-unlisted", effort: "off", wantResolved: "off", wantThinking: "disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := s.ApiConfig(context.Background(), assistantwire.ModelBinding{Provider: "launcher.msg-caps", Model: tc.model, Effort: tc.effort})
			if err != nil || cfg.ReasoningEffort != tc.wantResolved {
				t.Fatalf("apiConfig ReasoningEffort = %q, err=%v; want %q", cfg.ReasoningEffort, err, tc.wantResolved)
			}
			effort := tc.effort
			out := s.ProviderTest(context.Background(), ProbeInput{Name: "msg-caps", Model: tc.model, Effort: &effort})
			if out["ok"] != true {
				t.Fatalf("providerTest failed: %v", out)
			}
			if tc.wantThinking == "" {
				if _, ok := body["thinking"]; ok {
					t.Fatalf("unexpected thinking field: %v", body)
				}
			} else if th, _ := body["thinking"].(map[string]any); th["type"] != tc.wantThinking {
				t.Fatalf("thinking = %v, want type=%q", body["thinking"], tc.wantThinking)
			}
			if tc.wantOutputEffort == "" {
				if _, ok := body["output_config"]; ok {
					t.Fatalf("unexpected output_config field: %v", body)
				}
			} else if oc, _ := body["output_config"].(map[string]any); oc["effort"] != tc.wantOutputEffort {
				t.Fatalf("output_config = %v, want effort=%q", body["output_config"], tc.wantOutputEffort)
			}
		})
	}
}

func TestMessagesProbeEffortRejectionRetryAndCache(t *testing.T) {
	const unsupportedNone = `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'none' is not supported with the 'gpt-6-astra' model. Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."}}`
	for _, model := range []string{"claude-haiku-5-5", "acme/chat-v1"} {
		t.Run(model, func(t *testing.T) {
			var requests []map[string]any
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				_, _ = w.Write([]byte(`{"type":"message","content":[{"type":"text","text":"pong"}]}`))
			}))
			defer gateway.Close()

			s, _ := launcherTestService(t)
			for range 2 {
				effort := "off"
				out := s.ProviderTest(context.Background(), ProbeInput{BaseURL: gateway.URL, APIKey: fakeKey, Model: model, API: "messages", Effort: &effort})
				if out["ok"] != true || out["effort"] != "" {
					t.Fatalf("degraded messages probe = %v, want ok=true effort=\"\"", out)
				}
			}
			effort := "high"
			out := s.ProviderTest(context.Background(), ProbeInput{BaseURL: gateway.URL, APIKey: fakeKey, Model: model, API: "messages", Effort: &effort})
			if out["ok"] != true || out["effort"] != "high" {
				t.Fatalf("explicit high probe = %v, want ok=true effort=high", out)
			}
			if len(requests) != 4 || requests[0]["thinking"] == nil {
				t.Fatalf("probe requests = %v, want 4 with thinking only on attempt 1", requests)
			}
			for _, i := range []int{1, 2} {
				if _, ok := requests[i]["thinking"]; ok {
					t.Fatalf("probe request %d unexpectedly sent thinking: %v", i+1, requests[i])
				}
			}
			if oc, _ := requests[3]["output_config"].(map[string]any); oc["effort"] != "high" {
				t.Fatalf("explicit high probe lost output_config: %v", requests[3])
			}
		})
	}
}

func TestMessagesProbeAndRuntimeShareV1EffortCache(t *testing.T) {
	const unsupportedDisabled = `{"type":"error","error":{"type":"invalid_request_error","message":"thinking is not supported with type='disabled'"}}`
	var requests []map[string]any
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests = append(requests, body)
		if body["thinking"] != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, unsupportedDisabled)
			return
		}
		_, _ = w.Write([]byte(`{"type":"message","content":[{"type":"text","text":"pong"}],"stop_reason":"end_turn"}`))
	}))
	defer gateway.Close()

	s, mux := launcherTestService(t)
	saved, _ := json.Marshal(map[string]any{
		"name": "v1-gw", "kind": "api", "api": "messages",
		"base_url": gateway.URL + "/v1", "model": "acme/chat-v1", "api_key": fakeKey,
	})
	if code, raw := launcherCall(t, mux, http.MethodPost, "/api/v1/launchers", string(saved)); code != http.StatusOK {
		t.Fatalf("create provider: %d %s", code, raw)
	}

	// Probe sends BaseURL with /v1 -> attempt 1 gets 400, attempt 2 succeeds and populates 1h cache.
	off := "off"
	if out := s.ProviderTest(context.Background(), ProbeInput{Name: "v1-gw", Model: "acme/chat-v1", Effort: &off}); out["ok"] != true {
		t.Fatalf("providerTest failed: %v", out)
	}

	// Runtime apiConfig normalizes base URL (stripping /v1) and must hit the exact same 1h cache (0 wasted 400s).
	cfg, err := s.ApiConfig(context.Background(), assistantwire.ModelBinding{Provider: "launcher.v1-gw", Model: "acme/chat-v1"})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := ai.New(cfg).Chat(context.Background(), ai.Request{
		Messages:        []ai.Message{{Role: ai.RoleUser, Content: "ping"}},
		MaxTokens:       32,
		DisableThinking: true,
	})
	if err != nil || reply.Text != "pong" {
		t.Fatalf("runtime Chat = %+v, err=%v", reply, err)
	}

	// Subsequent positive effort must NOT be poisoned by the off-only rejection.
	cfg.ReasoningEffort = "high"
	if reply, err := ai.New(cfg).Chat(context.Background(), ai.Request{
		Messages:  []ai.Message{{Role: ai.RoleUser, Content: "ping"}},
		MaxTokens: 32,
	}); err != nil || reply.Text != "pong" {
		t.Fatalf("runtime high Chat = %+v, err=%v", reply, err)
	}

	// Expected requests:
	// 0: probe off attempt 1 (thinking.disabled -> 400)
	// 1: probe off attempt 2 (stripped -> 200)
	// 2: runtime DisableThinking (cache hit -> stripped -> 200, zero 400!)
	// 3: runtime high (output_config.effort=high -> 200)
	if len(requests) != 4 {
		t.Fatalf("requests = %d, want 4: %v", len(requests), requests)
	}
	if th, _ := requests[0]["thinking"].(map[string]any); th["type"] != "disabled" {
		t.Fatalf("request 0 thinking = %v, want disabled", requests[0]["thinking"])
	}
	for _, i := range []int{1, 2} {
		if _, has := requests[i]["thinking"]; has {
			t.Fatalf("request %d unexpectedly sent thinking: %v", i, requests[i])
		}
	}
	if oc, _ := requests[3]["output_config"].(map[string]any); oc["effort"] != "high" {
		t.Fatalf("request 3 output_config = %v, want effort=high", requests[3]["output_config"])
	}
}

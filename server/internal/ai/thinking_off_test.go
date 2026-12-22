package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// thinkingUpstream is a Messages gateway in front of a model that thinks before it answers and ignores
// output_config.effort: unless a request carries thinking.type=disabled (and honorOff is set), the whole max_tokens
// goes on one thinking block and the reply stops at max_tokens with no text, as production gateways report it
// (output_tokens one past max_tokens). With thinking disabled it answers {"ok":true} at once.
type thinkingUpstream struct {
	mu       sync.Mutex
	requests []map[string]any
	honorOff bool
	partial  bool // answer half an object instead of thinking: a reply truncated with some text
}

func (u *thinkingUpstream) serve(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		u.mu.Lock()
		u.requests = append(u.requests, body)
		u.mu.Unlock()
		maxTokens, _ := body["max_tokens"].(float64)
		thinking, _ := body["thinking"].(map[string]any)
		switch {
		case u.honorOff && thinking["type"] == "disabled":
			_, _ = fmt.Fprint(w, `{"type":"message","content":[{"type":"text","text":"{\"ok\":true}"}],"stop_reason":"end_turn","usage":{"input_tokens":20,"output_tokens":5}}`)
		case u.partial:
			_, _ = fmt.Fprintf(w, `{"type":"message","content":[{"type":"text","text":"{\"ok\":"}],"stop_reason":"max_tokens","usage":{"input_tokens":20,"output_tokens":%d}}`, int(maxTokens)+1)
		default:
			_, _ = fmt.Fprintf(w, `{"type":"message","content":[{"type":"thinking","thinking":"Let me consider every case carefully first"}],"stop_reason":"max_tokens","usage":{"input_tokens":20,"output_tokens":%d}}`, int(maxTokens)+1)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (u *thinkingUpstream) sent() []map[string]any {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]map[string]any(nil), u.requests...)
}

func thinkingType(body map[string]any) any {
	thinking, _ := body["thinking"].(map[string]any)
	return thinking["type"]
}

// The hub's background model is a non-Claude model whose catalog lists Claude Code's levels (low..max) and never off.
// A thinking-off call must still send thinking.disabled: answering it with output_config.effort=low left the model
// thinking through max_tokens on every attempt, so structured writers ended with ErrTruncated and no answer.
func TestThinkingOffWithDeclaredLevelsAnswers(t *testing.T) {
	for _, efforts := range [][]string{
		{"low", "medium", "high", "xhigh", "max"},
		{"medium", "high"},
		{"minimal"},
	} {
		t.Run(fmt.Sprint(efforts), func(t *testing.T) {
			up := &thinkingUpstream{honorOff: true}
			client := New(Config{API: "messages", BaseURL: up.serve(t), APIKey: "test-key", Model: "acme/fast-v2", ModelEfforts: efforts})
			var out struct{ OK bool }
			if err := client.JSONMaxNoThinking(context.Background(), "sys", "classify", 300, &out); err != nil || !out.OK {
				t.Fatalf("JSONMaxNoThinking = %v (out %+v), want the answer", err, out)
			}
			sent := up.sent()
			if len(sent) != 1 {
				t.Fatalf("requests = %d, want 1: %v", len(sent), sent)
			}
			if thinkingType(sent[0]) != "disabled" {
				t.Fatalf("thinking = %v, want type disabled", sent[0]["thinking"])
			}
			if _, ok := sent[0]["output_config"]; ok {
				t.Fatalf("output_config sent with thinking off: %v", sent[0])
			}
		})
	}
}

// A purpose whose saved effort is off (inbox.triage) reaches the request as Config.ReasoningEffort rather than
// DisableThinking; with declared levels it must still turn thinking off.
func TestSavedOffEffortWithDeclaredLevelsTurnsThinkingOff(t *testing.T) {
	up := &thinkingUpstream{honorOff: true}
	client := New(Config{API: "messages", BaseURL: up.serve(t), APIKey: "test-key", Model: "acme/fast-v2",
		ReasoningEffort: "off", ModelEfforts: []string{"low", "medium", "high", "xhigh", "max"}})
	var out struct{ OK bool }
	if err := client.JSON(context.Background(), "sys", "judge", &out); err != nil || !out.OK {
		t.Fatalf("JSON = %v (out %+v), want the answer", err, out)
	}
	if sent := up.sent(); len(sent) != 1 || thinkingType(sent[0]) != "disabled" {
		t.Fatalf("requests = %v, want one with thinking disabled", sent)
	}
}

// A call that did not ask for thinking off and got back nothing but thinking is asked again once with thinking off
// (and the doubled room the retry always had), instead of thinking through twice the room as well.
func TestAllThinkingReplyRetriesOnceWithThinkingOff(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cfg       Config
		firstSent func(body map[string]any) bool
	}{
		{
			name: "no effort configured",
			cfg:  Config{Model: "acme/fast-v2"},
			firstSent: func(body map[string]any) bool {
				_, th := body["thinking"]
				_, oc := body["output_config"]
				return !th && !oc
			},
		},
		{
			name: "configured effort on declared levels",
			cfg:  Config{Model: "acme/fast-v2", ReasoningEffort: "high", ModelEfforts: []string{"low", "medium", "high", "xhigh", "max"}},
			firstSent: func(body map[string]any) bool {
				oc, _ := body["output_config"].(map[string]any)
				return oc["effort"] == "high"
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := &thinkingUpstream{honorOff: true}
			cfg := tc.cfg
			cfg.API, cfg.BaseURL, cfg.APIKey = "messages", up.serve(t), "test-key"
			var logs []string
			old := logf
			logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
			t.Cleanup(func() { logf = old })
			var out struct{ OK bool }
			if err := New(cfg).JSON(context.Background(), "sys", "judge", &out); err != nil || !out.OK {
				t.Fatalf("JSON = %v (out %+v), want the answer from the retry", err, out)
			}
			sent := up.sent()
			if len(sent) != 2 {
				t.Fatalf("requests = %d, want 2: %v", len(sent), sent)
			}
			if !tc.firstSent(sent[0]) {
				t.Fatalf("first request changed: %v", sent[0])
			}
			if thinkingType(sent[1]) != "disabled" || sent[1]["max_tokens"] != float64(2048) {
				t.Fatalf("retry = thinking %v max_tokens %v, want thinking disabled and 2048", sent[1]["thinking"], sent[1]["max_tokens"])
			}
			if _, ok := sent[1]["output_config"]; ok {
				t.Fatalf("retry kept output_config: %v", sent[1])
			}
			found := false
			for _, line := range logs {
				found = found || line == "ai: reply spent max_tokens 1024 on thinking with no answer; retrying once with thinking off"
			}
			if !found {
				t.Fatalf("logs = %q, want the all-thinking retry line", logs)
			}
		})
	}
}

// A model that keeps thinking even with thinking off costs one retry, as before: never more calls.
func TestAllThinkingRetryStaysBounded(t *testing.T) {
	for _, disable := range []bool{false, true} {
		t.Run(fmt.Sprintf("DisableThinking=%t", disable), func(t *testing.T) {
			up := &thinkingUpstream{} // ignores thinking.disabled too
			client := New(Config{API: "messages", BaseURL: up.serve(t), APIKey: "test-key", Model: "acme/fast-v2"})
			var out struct{ OK bool }
			err := client.JSONRequest(context.Background(), Request{System: "sys", Messages: []Message{{Role: RoleUser, Content: "x"}},
				MaxTokens: 300, DisableThinking: disable}, &out)
			if !errors.Is(err, ErrTruncated) {
				t.Fatalf("err = %v, want ErrTruncated", err)
			}
			sent := up.sent()
			if len(sent) != 2 {
				t.Fatalf("requests = %d, want 2", len(sent))
			}
			if thinkingType(sent[1]) != "disabled" {
				t.Fatalf("retry thinking = %v, want disabled", sent[1]["thinking"])
			}
		})
	}
}

// A reply cut off part way through its answer is not a thinking problem: the retry keeps the caller's thinking setting.
func TestPartialAnswerRetryKeepsThinkingSetting(t *testing.T) {
	up := &thinkingUpstream{partial: true}
	client := New(Config{API: "messages", BaseURL: up.serve(t), APIKey: "test-key", Model: "acme/fast-v2"})
	var out struct{ OK bool }
	if err := client.JSON(context.Background(), "sys", "x", &out); !errors.Is(err, ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated", err)
	}
	sent := up.sent()
	if len(sent) != 2 || sent[1]["max_tokens"] != float64(2048) {
		t.Fatalf("requests = %v, want 2 with the doubled budget", sent)
	}
	if _, ok := sent[1]["thinking"]; ok {
		t.Fatalf("partial-answer retry turned thinking off: %v", sent[1])
	}
}

// A gateway that refuses the off value for a model with declared levels gets the weakest declared level once, and
// later calls go straight to it; a gateway that refuses the whole field still gets the request without it.
func TestThinkingOffRejectionFallsBackToLowestDeclaredLevel(t *testing.T) {
	const unsupportedNone = `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'none' is not supported with the 'acme-model' model. Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."}}`
	const fieldRejected = `{"type":"error","error":{"type":"invalid_request_error","message":"thinking: Extra inputs are not permitted"}}`
	for _, tc := range []struct {
		name       string
		rejection  string
		efforts    []string
		wantSecond func(body map[string]any) bool
		wantLater  int // requests for the second call
	}{
		{
			name:      "value rejected, declared levels",
			rejection: unsupportedNone,
			efforts:   []string{"medium", "high", "xhigh"},
			wantSecond: func(body map[string]any) bool {
				oc, _ := body["output_config"].(map[string]any)
				_, th := body["thinking"]
				return oc["effort"] == "medium" && !th
			},
			wantLater: 1,
		},
		{
			name:      "value rejected, unknown catalog",
			rejection: unsupportedNone,
			wantSecond: func(body map[string]any) bool {
				_, th := body["thinking"]
				_, oc := body["output_config"]
				return !th && !oc
			},
			wantLater: 1,
		},
		{
			name:      "whole field rejected, declared levels",
			rejection: fieldRejected,
			efforts:   []string{"low", "high"},
			wantSecond: func(body map[string]any) bool {
				_, th := body["thinking"]
				_, oc := body["output_config"]
				return !th && !oc
			},
			wantLater: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				requests = append(requests, body)
				mu.Unlock()
				if body["thinking"] != nil {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = fmt.Fprint(w, tc.rejection)
					return
				}
				_, _ = fmt.Fprint(w, `{"type":"message","content":[{"type":"text","text":"{\"ok\":true}"}],"stop_reason":"end_turn"}`)
			}))
			defer srv.Close()
			client := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "test-key", Model: "acme/fast-v2", ModelEfforts: tc.efforts})
			var out struct{ OK bool }
			if err := client.JSONMaxNoThinking(context.Background(), "sys", "x", 300, &out); err != nil || !out.OK {
				t.Fatalf("first call = %v", err)
			}
			mu.Lock()
			first := append([]map[string]any(nil), requests...)
			mu.Unlock()
			if len(first) != 2 || thinkingType(first[0]) != "disabled" || !tc.wantSecond(first[1]) {
				t.Fatalf("first call requests = %v, want thinking.disabled then the fallback", first)
			}
			if err := client.JSONMaxNoThinking(context.Background(), "sys", "x", 300, &out); err != nil {
				t.Fatalf("second call = %v", err)
			}
			mu.Lock()
			later := append([]map[string]any(nil), requests[2:]...)
			mu.Unlock()
			if len(later) != tc.wantLater || !tc.wantSecond(later[0]) {
				t.Fatalf("second call requests = %v, want %d straight to the fallback", later, tc.wantLater)
			}
		})
	}
}

func TestMessagesOffFallback(t *testing.T) {
	for _, tc := range []struct {
		cfg  Config
		want string
	}{
		{Config{ModelEfforts: []string{"low", "medium", "high", "xhigh", "max"}}, "low"},
		{Config{ModelEfforts: []string{" High ", "Medium"}}, "medium"},
		{Config{ModelEfforts: []string{"minimal"}}, ""},
		{Config{}, ""},
		{Config{ModelEfforts: []string{"low"}, ModelNoEffort: true}, ""},
	} {
		if got := messagesOffFallback(tc.cfg); got != tc.want {
			t.Errorf("messagesOffFallback(%+v) = %q, want %q", tc.cfg, got, tc.want)
		}
	}
}

// A catalog that says the model takes no thinking level is overruled once a reply has spent the whole budget on
// thinking: the one retry sends thinking-off, which such a model may well honor.
func TestAllThinkingRetryOverrulesNoEffortCatalog(t *testing.T) {
	up := &thinkingUpstream{honorOff: true}
	client := New(Config{API: "messages", BaseURL: up.serve(t), APIKey: "test-key", Model: "acme/fast-v2", ModelNoEffort: true})
	var out struct{ OK bool }
	if err := client.JSONMaxNoThinking(context.Background(), "sys", "x", 300, &out); err != nil || !out.OK {
		t.Fatalf("JSONMaxNoThinking = %v (out %+v), want the answer from the retry", err, out)
	}
	sent := up.sent()
	if len(sent) != 2 {
		t.Fatalf("requests = %d, want 2: %v", len(sent), sent)
	}
	if _, ok := sent[0]["thinking"]; ok {
		t.Fatalf("first request sent thinking despite ModelNoEffort: %v", sent[0])
	}
	if thinkingType(sent[1]) != "disabled" {
		t.Fatalf("retry thinking = %v, want disabled", sent[1]["thinking"])
	}
}

// The rule is the protocol's own off switch, so Chat Completions gets reasoning_effort=none on the retry.
func TestAllThinkingRetryOnChatCompletions(t *testing.T) {
	var mu sync.Mutex
	var requests []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		requests = append(requests, body)
		mu.Unlock()
		if body["reasoning_effort"] == "none" {
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"{\\\"ok\\\":true}\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"Let me think\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	client := New(Config{API: "chat", BaseURL: srv.URL, APIKey: "test-key", Model: "acme/fast-v2"})
	var out struct{ OK bool }
	if err := client.JSON(context.Background(), "sys", "x", &out); err != nil || !out.OK {
		t.Fatalf("JSON = %v (out %+v), want the answer from the retry", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2: %v", len(requests), requests)
	}
	if _, ok := requests[0]["reasoning_effort"]; ok {
		t.Fatalf("first request changed: %v", requests[0])
	}
	if requests[1]["reasoning_effort"] != "none" {
		t.Fatalf("retry reasoning_effort = %v, want none", requests[1]["reasoning_effort"])
	}
}

// scripted serves each request with answer's status and body and records what was sent.
func scripted(t *testing.T, answer func(body map[string]any) (int, string)) (url string, sent func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var requests []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		requests = append(requests, body)
		mu.Unlock()
		status, payload := answer(body)
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, payload)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), requests...)
	}
}

const (
	refusedNone   = `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'none' is not supported with the 'acme-model' model. Supported values are: 'low', 'medium', 'high'."}}`
	refusedLow    = `{"type":"error","error":{"type":"invalid_request_error","message":"output_config.effort 'low' is invalid"}}`
	answeredOK    = `{"type":"message","content":[{"type":"text","text":"{\"ok\":true}"}],"stop_reason":"end_turn"}`
	chatThinks    = "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"thinking\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n"
	chatAnswersOK = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"{\\\"ok\\\":true}\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
)

func thoughtThrough(body map[string]any) string {
	return fmt.Sprintf(`{"type":"message","content":[{"type":"thinking","thinking":"thinking"}],"stop_reason":"max_tokens","usage":{"output_tokens":%d}}`, int(body["max_tokens"].(float64))+1)
}

// The retry's thinking-off is a guess. An upstream that answers the caller's own request (once it has room) but
// refuses the guess, in words no classifier knows or with a status it does not read, must still get that request:
// such a call worked before the guess existed and must not end in an HTTP error now.
func TestRefusedThinkingOffGuessFallsBackToCallerSettings(t *testing.T) {
	for _, tc := range []struct {
		name, api string
		refuse    func(body map[string]any) (int, string, bool)
		want      int // requests
	}{
		{"messages 422 validation error", "messages", func(b map[string]any) (int, string, bool) {
			return 422, `{"detail":[{"loc":["body","thinking","type"],"msg":"Input should be 'enabled'","type":"literal_error"}]}`, b["thinking"] != nil
		}, 3},
		{"messages 400 in unknown words", "messages", func(b map[string]any) (int, string, bool) {
			return 400, `{"type":"error","error":{"type":"invalid_request_error","message":"bad request: invalid parameter"}}`, b["thinking"] != nil
		}, 3},
		{"chat relay 400 without param", "chat", func(b map[string]any) (int, string, bool) {
			return 400, refusedNone, b["reasoning_effort"] == "none"
		}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, sent := scripted(t, func(b map[string]any) (int, string) {
				if status, payload, refused := tc.refuse(b); refused {
					return status, payload
				}
				if tc.api == "chat" {
					if b["max_tokens"].(float64) <= 300 {
						return 200, chatThinks
					}
					return 200, chatAnswersOK
				}
				if b["max_tokens"].(float64) <= 300 {
					return 200, thoughtThrough(b)
				}
				return 200, answeredOK
			})
			var out struct{ OK bool }
			if err := New(Config{API: tc.api, BaseURL: url, APIKey: "k", Model: "acme/guess"}).JSONMax(context.Background(), "sys", "x", 300, &out); err != nil || !out.OK {
				t.Fatalf("JSONMax = %v (out %+v), want the answer the caller's own request gets", err, out)
			}
			if got := sent(); len(got) != tc.want {
				t.Fatalf("requests = %d, want %d: %v", len(got), tc.want, got)
			}
		})
	}
}

// A refusal about the conversation itself (here a prompt too long) is not about the guess: no further call.
func TestRefusedThinkingOffGuessKeepsConversationErrors(t *testing.T) {
	url, sent := scripted(t, func(b map[string]any) (int, string) {
		if b["thinking"] != nil {
			return 400, `{"type":"error","error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"prompt is too long"}}`
		}
		return 200, thoughtThrough(b)
	})
	var out struct{ OK bool }
	err := New(Config{API: "messages", BaseURL: url, APIKey: "k", Model: "acme/guess"}).JSONMax(context.Background(), "sys", "x", 300, &out)
	if !IsContextTooLong(err) || len(sent()) != 2 {
		t.Fatalf("err = %v after %d requests, want the context error after 2", err, len(sent()))
	}
}

// Every bound holds when the guess is refused and the caller's request still runs out of room: three Chat calls.
func TestRefusedThinkingOffGuessStaysBounded(t *testing.T) {
	url, sent := scripted(t, func(b map[string]any) (int, string) {
		if b["thinking"] != nil {
			return 400, `{"type":"error","error":{"type":"invalid_request_error","message":"bad request: invalid parameter"}}`
		}
		return 200, thoughtThrough(b)
	})
	var out struct{ OK bool }
	err := New(Config{API: "messages", BaseURL: url, APIKey: "k", Model: "acme/guess"}).JSONMax(context.Background(), "sys", "x", 300, &out)
	got := sent()
	if !errors.Is(err, ErrTruncated) || len(got) != 3 || got[2]["thinking"] != nil || got[2]["max_tokens"] != float64(600) {
		t.Fatalf("err = %v, requests %v; want ErrTruncated after 3 with the caller's settings and 600 last", err, got)
	}
}

func TestChatRelayRefusalOfNoneWithoutParam(t *testing.T) {
	if !ChatRejectsNoEffortValue([]byte(refusedNone)) {
		t.Fatal("relay refusal naming none and supported levels was not recognized")
	}
	for _, body := range []string{
		`{"error":{"message":"Unsupported value: 'none' is not supported with this model."}}`,
		`{"error":{"message":"Unsupported value: 'low' is not supported. Supported values are: 'medium', 'high'."}}`,
		`{"error":{"param":"temperature","message":"Unsupported value: 'none'. Supported values are: 'low'."}}`,
	} {
		if ChatRejectsNoEffortValue([]byte(body)) {
			t.Errorf("recognized %s", body)
		}
	}
}

// Responses keeps a catalog that says the model takes no level even after a reply thought through its budget.
func TestResponsesKeepsNoEffortCatalog(t *testing.T) {
	url, sent := scripted(t, func(b map[string]any) (int, string) {
		return 200, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{}}\n\n"
	})
	c := New(Config{API: "responses", BaseURL: url, APIKey: "k", Model: "acme/no-level", ModelNoEffort: true})
	if _, _, err := c.respond(context.Background(), c.http, "k", Request{Messages: []Message{{Role: RoleUser, Content: "x"}},
		DisableThinking: true, thoughtThrough: true}); err != nil {
		t.Fatal(err)
	}
	if got := sent(); len(got) != 1 || got[0]["reasoning"] != nil {
		t.Fatalf("requests = %v, want one without reasoning", got)
	}
}

// The attempt bound of one Messages request, with no attempt repeating a refused one: without a system cache mark at
// most three; with one, two when the gateway takes the mark, and four only when the mark, off and the lowest level are
// all refused on a cold cache, after which the cached refusals bring the next call down to one.
func TestMessagesAttemptBounds(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		cacheSystem, refuse  bool // a cache mark is sent; the gateway refuses it
		cacheFirst, lowFails bool
		want, wantNext       int
	}{
		{name: "no cache mark, off and low refused", lowFails: true, want: 3, wantNext: 1},
		{name: "cache mark taken, off refused", cacheSystem: true, want: 2, wantNext: 1},
		{name: "all refused, cache mark first", cacheSystem: true, refuse: true, cacheFirst: true, lowFails: true, want: 4, wantNext: 1},
		{name: "all refused, off first", cacheSystem: true, refuse: true, lowFails: true, want: 4, wantNext: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, sent := scripted(t, func(b map[string]any) (int, string) {
				oc, _ := b["output_config"].(map[string]any)
				marked := b["system"] != nil && fmt.Sprint(b["system"]) != "sys"
				switch {
				case tc.refuse && marked && (tc.cacheFirst || b["thinking"] == nil):
					return 400, `{"error":{"message":"Unknown field: cache_control"}}`
				case b["thinking"] != nil:
					return 400, refusedNone
				case tc.lowFails && oc["effort"] == "low":
					return 400, refusedLow
				}
				return 200, answeredOK
			})
			c := New(Config{API: "messages", BaseURL: url, APIKey: "k", Model: "acme/bounds", ModelEfforts: []string{"low", "high"}})
			req := Request{System: "sys", CacheSystem: tc.cacheSystem, Messages: []Message{{Role: RoleUser, Content: "x"}}, MaxTokens: 64, DisableThinking: true}
			reply, err := c.Chat(context.Background(), req)
			got := sent()
			if err != nil || reply.Text == "" || len(got) != tc.want {
				t.Fatalf("reply %+v, err %v after %d requests, want an answer after %d: %v", reply, err, len(got), tc.want, got)
			}
			for i := 1; i < len(got); i++ {
				if fmt.Sprint(got[i]) == fmt.Sprint(got[i-1]) {
					t.Fatalf("request %d repeated the refused one: %v", i+1, got[i])
				}
			}
			if _, err := c.Chat(context.Background(), req); err != nil || len(sent())-len(got) != tc.wantNext {
				t.Fatalf("next call: err %v, %d requests, want %d", err, len(sent())-len(got), tc.wantNext)
			}
		})
	}
}

// A system cache mark is no reason to skip the lowest level after a refused off: a model that thinks by default would
// otherwise spend the whole budget on the very first call (the model.complete shape: cache_system and effort off).
func TestCacheMarkedOffRefusalUsesLowestLevel(t *testing.T) {
	url, sent := scripted(t, func(b map[string]any) (int, string) {
		if b["thinking"] != nil {
			return 400, refusedNone
		}
		if oc, _ := b["output_config"].(map[string]any); oc["effort"] == "low" {
			return 200, answeredOK
		}
		return 200, thoughtThrough(b)
	})
	c := New(Config{API: "messages", BaseURL: url, APIKey: "k", Model: "acme/cache-mark", ModelEfforts: []string{"low", "medium", "high", "xhigh", "max"}})
	reply, err := c.Chat(context.Background(), Request{System: "shared system prompt", CacheSystem: true,
		Messages: []Message{{Role: RoleUser, Content: "extract"}}, MaxTokens: 300, DisableThinking: true})
	got := sent()
	if err != nil || reply.Text != `{"ok":true}` || len(got) != 2 || fmt.Sprint(got[1]["output_config"]) != "map[effort:low]" {
		t.Fatalf("reply %+v, err %v, requests %v; want the answer at low on the second request", reply, err, got)
	}
	if _, marked := got[1]["system"].([]any); !marked {
		t.Fatalf("second request dropped the cache mark the gateway took: %v", got[1])
	}
}

// A refused off, a refused fallback level and the all-thinking retry together stay bounded: four requests.
func TestOffFallbackAndAllThinkingRetryBounded(t *testing.T) {
	url, sent := scripted(t, func(b map[string]any) (int, string) {
		oc, _ := b["output_config"].(map[string]any)
		switch {
		case b["thinking"] != nil:
			return 400, refusedNone
		case oc["effort"] == "low":
			return 400, refusedLow
		}
		return 200, thoughtThrough(b)
	})
	var out struct{ OK bool }
	err := New(Config{API: "messages", BaseURL: url, APIKey: "k", Model: "acme/bounded", ReasoningEffort: "high", ModelEfforts: []string{"low", "high"}}).
		JSONMax(context.Background(), "sys", "x", 300, &out)
	if !errors.Is(err, ErrTruncated) || len(sent()) != 4 {
		t.Fatalf("err = %v after %d requests, want ErrTruncated after 4", err, len(sent()))
	}
}

// A level the gateway already refused is never the fallback for a refused off, and off sent as that level alone (a
// model that cannot turn thinking off) is remembered as that level too, so the next call does not send it again.
func TestRefusedLevelsAreNotResent(t *testing.T) {
	t.Run("fallback already refused", func(t *testing.T) {
		url, sent := scripted(t, func(b map[string]any) (int, string) {
			if b["thinking"] != nil {
				return 400, refusedNone
			}
			return 200, answeredOK
		})
		RememberMessagesEffortRejection(url, "k", "acme/refused-low", "", "low", false)
		c := New(Config{API: "messages", BaseURL: url, APIKey: "k", Model: "acme/refused-low", ModelEfforts: []string{"low", "high"}})
		if _, err := c.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "x"}}, MaxTokens: 64, DisableThinking: true}); err != nil {
			t.Fatal(err)
		}
		if got := sent(); len(got) != 2 || got[1]["output_config"] != nil || got[1]["thinking"] != nil {
			t.Fatalf("requests = %v, want thinking.disabled then none", got)
		}
	})
	t.Run("off sent as a level", func(t *testing.T) {
		url, sent := scripted(t, func(b map[string]any) (int, string) {
			if oc, _ := b["output_config"].(map[string]any); oc["effort"] == "low" {
				return 400, refusedLow
			}
			return 200, answeredOK
		})
		c := New(Config{API: "messages", BaseURL: url, APIKey: "k", Model: "claude-opus-5-5", ModelEfforts: []string{"low", "high"}})
		for range 2 {
			if _, err := c.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "x"}}, MaxTokens: 64, DisableThinking: true}); err != nil {
				t.Fatal(err)
			}
		}
		if got := sent(); len(got) != 3 {
			t.Fatalf("requests = %d, want 3 (low refused, none, then none from the cache): %v", len(got), got)
		}
	})
}

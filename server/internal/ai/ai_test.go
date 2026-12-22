package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirstObject(t *testing.T) {
	cases := map[string]string{
		"```json\n{\"a\":1}\n```":          `{"a":1}`,
		"sure! {\"a\":{\"b\":\"}\"}} done": `{"a":{"b":"}"}}`,
		`{"s":"quote \" brace {"}`:         `{"s":"quote \" brace {"}`,
	}
	for in, want := range cases {
		got, err := FirstObject(in)
		if err != nil || got != want {
			t.Errorf("FirstObject(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := FirstObject("no json"); err == nil {
		t.Error("expected error")
	}
}

func TestJSONCallsMessagesAPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" { // a node's port probe (node/ports.go), not this test's client
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "k" {
			t.Errorf("bad request %s %s", r.URL.Path, r.Header.Get("x-api-key"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": "```json\n{\"email\":\"a@b.c\"}\n```"}}})
	}))
	defer srv.Close()
	keyFile := filepath.Join(t.TempDir(), "key")
	_ = os.WriteFile(keyFile, []byte("k\n"), 0o600)
	c := New(Config{BaseURL: srv.URL, APIKeyFile: keyFile, Model: "m"})
	var out struct{ Email string }
	if err := c.JSON(context.Background(), "sys", "user", &out); err != nil || out.Email != "a@b.c" {
		t.Fatalf("out = %+v, %v", out, err)
	}
}

func TestJSONRequestPreservesDisableThinkingAndBoundOutputAcrossRetry(t *testing.T) {
	for _, model := range []string{"claude-haiku-5-5", "custom/fast-model"} {
		t.Run("messages retries truncated output once with thinking disabled/"+model, func(t *testing.T) {
			var bodies []map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				bodies = append(bodies, body)
				if len(bodies) == 1 {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"stop_reason": "max_tokens",
						"content":     []any{map[string]any{"type": "text", "text": `{"goal":"cut`}},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"stop_reason": "end_turn",
					"content":     []any{map[string]any{"type": "text", "text": `{"goal":"complete"}`}},
				})
			}))
			defer srv.Close()
			c := New(Config{BaseURL: srv.URL, APIKey: "k", Model: model, ReasoningEffort: "high"})
			var out struct{ Goal string }
			err := c.JSONRequest(context.Background(), Request{
				System:          "sys",
				Messages:        []Message{{Role: RoleUser, Content: "user"}},
				MaxTokens:       4000,
				DisableThinking: true,
				BoundOutput:     true,
			}, &out)
			if err != nil || out.Goal != "complete" {
				t.Fatalf("JSONRequest = %+v, %v", out, err)
			}
			if len(bodies) != 2 {
				t.Fatalf("attempts = %d, want 2", len(bodies))
			}
			for i, wantMax := range []float64{4000, 8000} {
				if got, _ := bodies[i]["max_tokens"].(float64); got != wantMax {
					t.Fatalf("attempt %d max_tokens = %v, want %v", i+1, bodies[i]["max_tokens"], wantMax)
				}
				thinking, _ := bodies[i]["thinking"].(map[string]any)
				if thinking == nil || thinking["type"] != "disabled" {
					t.Fatalf("attempt %d thinking = %+v, want disabled", i+1, bodies[i]["thinking"])
				}
			}
		})
	}

	t.Run("messages returns ErrTruncated after doubled retry still truncates", func(t *testing.T) {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stop_reason": "max_tokens",
				"content":     []any{map[string]any{"type": "text", "text": `{"goal":"still cut`}},
			})
		}))
		defer srv.Close()
		c := New(Config{BaseURL: srv.URL, APIKey: "k", Model: "m"})
		var out struct{ Goal string }
		err := c.JSONRequest(context.Background(), Request{
			System:          "sys",
			Messages:        []Message{{Role: RoleUser, Content: "user"}},
			MaxTokens:       4000,
			DisableThinking: true,
			BoundOutput:     true,
		}, &out)
		if !errors.Is(err, ErrTruncated) || calls != 2 || !strings.Contains(err.Error(), "8000") {
			t.Fatalf("err = %v, calls = %d", err, calls)
		}
	})

	t.Run("responses encodes BoundOutput and DisableThinking", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Header().Set("content-type", "text/event-stream")
			for _, ev := range []string{
				`{"type":"response.created"}`,
				`{"type":"response.output_text.delta","delta":"{\"goal\":\"ok\"}"}`,
				`{"type":"response.completed"}`,
			} {
				_, _ = w.Write([]byte("event: x\ndata: " + ev + "\n\n"))
			}
		}))
		defer srv.Close()
		c := New(Config{API: "responses", BaseURL: srv.URL, APIKey: "k", Model: "m", ReasoningEffort: "high"})
		var out struct{ Goal string }
		err := c.JSONRequest(context.Background(), Request{
			System:          "sys",
			Messages:        []Message{{Role: RoleUser, Content: "user"}},
			MaxTokens:       4000,
			DisableThinking: true,
			BoundOutput:     true,
		}, &out)
		if err != nil || out.Goal != "ok" {
			t.Fatalf("JSONRequest = %+v, %v", out, err)
		}
		if got, _ := body["max_output_tokens"].(float64); got != 4000 {
			t.Fatalf("max_output_tokens = %v, want 4000", body["max_output_tokens"])
		}
		reasoning, _ := body["reasoning"].(map[string]any)
		if reasoning == nil || reasoning["effort"] != "none" {
			t.Fatalf("reasoning = %+v, want effort=none", body["reasoning"])
		}
	})
}

func TestMessagesAPIWithBearer(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" { // a node's port probe (node/ports.go), not this test's client
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("authorization") != "Bearer k" || r.Header.Get("x-api-key") != "" {
			t.Errorf("a bearer gateway gets only Authorization: %q, x-api-key %q", r.Header.Get("authorization"), r.Header.Get("x-api-key"))
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}})
	}))
	defer srv.Close()
	text, err := New(Config{BaseURL: srv.URL, APIKey: "k", Model: "m", Bearer: true}).Complete(context.Background(), "sys", "user", 16)
	if err != nil || text != "ok" {
		t.Fatalf("text = %q, %v", text, err)
	}
	if _, present := gotBody["thinking"]; present {
		t.Fatalf("no effort must leave thinking unset, got %+v", gotBody["thinking"])
	}
	if _, present := gotBody["output_config"]; present {
		t.Fatalf("no effort must leave output_config unset, got %+v", gotBody["output_config"])
	}
}

func TestMessagesAPIWithThinkingDisabled(t *testing.T) {
	for _, model := range []string{"claude-haiku-5-5", "custom/fast-model"} {
		t.Run(model, func(t *testing.T) {
			var gotBody map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/" {
					http.NotFound(w, r)
					return
				}
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}})
			}))
			defer srv.Close()
			keyFile := filepath.Join(t.TempDir(), "key")
			_ = os.WriteFile(keyFile, []byte("k\n"), 0o600)
			c := New(Config{BaseURL: srv.URL, APIKeyFile: keyFile, Model: model, ReasoningEffort: "off"})
			text, err := c.Complete(context.Background(), "sys", "user", 16)
			if err != nil || text != "ok" {
				t.Fatalf("Complete = %q, %v", text, err)
			}
			thinking, _ := gotBody["thinking"].(map[string]any)
			if thinking == nil || thinking["type"] != "disabled" {
				t.Fatalf("expected thinking disabled for %s, got %+v", model, gotBody["thinking"])
			}
		})
	}
}

func TestMessagesAPIWithThinkingDisabledUsesSupportedFallback(t *testing.T) {
	for _, tc := range []struct{ model, thinking string }{
		{model: "claude-opus-5-5"},
		{model: "claude-sonnet-5-5", thinking: "between_tools"},
		{model: "claude-fable-5-1"},
		{model: "claude-mythos-preview"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			var gotBody map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}})
			}))
			defer srv.Close()
			c := New(Config{BaseURL: srv.URL, APIKey: "k", Model: tc.model, ReasoningEffort: "off"})
			if text, err := c.Complete(context.Background(), "sys", "user", 16); err != nil || text != "ok" {
				t.Fatalf("Complete = %q, %v", text, err)
			}
			thinking, present := gotBody["thinking"].(map[string]any)
			if tc.thinking == "" && present {
				t.Fatalf("%s rejects disabled thinking, got %+v", tc.model, gotBody["thinking"])
			}
			if tc.thinking != "" && (!present || thinking["type"] != tc.thinking) {
				t.Fatalf("expected %s for %s, got %+v", tc.thinking, tc.model, gotBody["thinking"])
			}
			outputConfig, _ := gotBody["output_config"].(map[string]any)
			if outputConfig == nil || outputConfig["effort"] != "low" {
				t.Fatalf("expected low effort fallback for %s, got %+v", tc.model, gotBody["output_config"])
			}
		})
	}
}

func TestMessagesAPIWithThinkingEffort(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}})
	}))
	defer srv.Close()
	keyFile := filepath.Join(t.TempDir(), "key")
	_ = os.WriteFile(keyFile, []byte("k\n"), 0o600)
	c := New(Config{BaseURL: srv.URL, APIKeyFile: keyFile, Model: "m", ReasoningEffort: "low"})
	text, err := c.Complete(context.Background(), "sys", "user", 16)
	if err != nil || text != "ok" {
		t.Fatalf("Complete = %q, %v", text, err)
	}
	outputConfig, _ := gotBody["output_config"].(map[string]any)
	if outputConfig == nil || outputConfig["effort"] != "low" {
		t.Fatalf("expected output_config effort low, got %+v", gotBody["output_config"])
	}
}

func TestJSONCallsResponsesAPI(t *testing.T) {
	for _, tc := range []struct{ name, effort, want string }{
		{name: "explicit effort", effort: "low", want: "low"},
		{name: "thinking disabled", effort: "off", want: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/" { // a node's port probe (node/ports.go), not this test's client
					http.NotFound(w, r)
					return
				}
				var req struct {
					Stream bool `json:"stream"`
					Input  []struct {
						Role    string `json:"role"`
						Content string `json:"content"`
					} `json:"input"`
					Reasoning struct {
						Effort string `json:"effort"`
					} `json:"reasoning"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				if r.URL.Path != "/openai/v1/responses" || r.Header.Get("Authorization") != "Bearer k" || !req.Stream ||
					len(req.Input) != 2 || req.Input[0].Role != "developer" || !strings.HasPrefix(req.Input[0].Content, "sys") ||
					req.Input[1].Content != "user" || req.Reasoning.Effort != tc.want {
					t.Errorf("bad request %s %s %+v", r.URL.Path, r.Header.Get("Authorization"), req)
				}
				w.Header().Set("content-type", "text/event-stream")
				for _, ev := range []string{
					`{"type":"response.created"}`,
					`{"type":"response.output_text.delta","delta":"{\"email\":"}`,
					`{"type":"response.output_text.delta","delta":"\"a@b.c\"}"}`,
					`{"type":"response.completed"}`,
				} {
					_, _ = w.Write([]byte("event: x\ndata: " + ev + "\n\n"))
				}
			}))
			defer srv.Close()
			keyFile := filepath.Join(t.TempDir(), "key")
			_ = os.WriteFile(keyFile, []byte("k\n"), 0o600)
			c := New(Config{API: "responses", BaseURL: srv.URL + "/openai", APIKeyFile: keyFile, Model: "m", ReasoningEffort: tc.effort})
			var out struct{ Email string }
			if err := c.JSON(context.Background(), "sys", "user", &out); err != nil || out.Email != "a@b.c" {
				t.Fatalf("out = %+v, %v", out, err)
			}
		})
	}
}

func TestResponsesAPIFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`data: {"type":"response.failed","response":{"error":{"message":"boom"}}}` + "\n\n"))
	}))
	defer srv.Close()
	keyFile := filepath.Join(t.TempDir(), "key")
	_ = os.WriteFile(keyFile, []byte("k"), 0o600)
	c := New(Config{API: "responses", BaseURL: srv.URL, APIKeyFile: keyFile, Model: "m"})
	if _, err := c.Complete(context.Background(), "sys", "user", 10); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
}

// A Messages API that answers the n-th request with replies[n] and records each request's max_tokens.
func truncatingServer(t *testing.T, replies ...map[string]any) (*Client, *[]int) {
	t.Helper()
	var seen []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" { // a node's port probe (node/ports.go), not this test's client
			http.NotFound(w, r)
			return
		}
		var req struct {
			MaxTokens int `json:"max_tokens"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		seen = append(seen, req.MaxTokens)
		reply := replies[min(len(seen), len(replies))-1]
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content":     []any{map[string]any{"type": "text", "text": reply["text"]}},
			"stop_reason": reply["stop"],
		})
	}))
	t.Cleanup(srv.Close)
	keyFile := filepath.Join(t.TempDir(), "key")
	_ = os.WriteFile(keyFile, []byte("k\n"), 0o600)
	return New(Config{BaseURL: srv.URL, APIKeyFile: keyFile, Model: "m"}), &seen
}

func TestJSONMaxRetriesACutOffReplyWithMoreRoom(t *testing.T) {
	c, seen := truncatingServer(t,
		map[string]any{"text": `{"summary":"half wri`, "stop": "max_tokens"},
		map[string]any{"text": `{"summary":"whole"}`, "stop": "end_turn"})
	var out struct{ Summary string }
	if err := c.JSONMax(context.Background(), "sys", "user", 100, &out); err != nil || out.Summary != "whole" {
		t.Fatalf("out = %+v, %v", out, err)
	}
	if want := []int{100, 200}; !equalInts(*seen, want) {
		t.Errorf("max_tokens = %v, want %v", *seen, want)
	}
}

func TestJSONMaxSaysTheReplyWasCutOff(t *testing.T) {
	c, seen := truncatingServer(t, map[string]any{"text": `thinking… {"summary":"half`, "stop": "max_tokens"})
	var out struct{ Summary string }
	err := c.JSONMax(context.Background(), "sys", "user", 100, &out)
	if !errors.Is(err, ErrTruncated) || !strings.Contains(err.Error(), "max_tokens 200") {
		t.Fatalf("err = %v, want ErrTruncated at 200", err)
	}
	if len(*seen) != 2 {
		t.Errorf("requests = %v, want one retry", *seen)
	}
}

func TestJSONMaxTakesAUsableReplyWithoutRetry(t *testing.T) {
	for _, tc := range []struct {
		name, text, stop, want string
	}{
		{"a complete object from a cut-off reply", `{"summary":"done"} and then some more chatter that ran o`, "max_tokens", "done"},
		{"a quote escaped as in JavaScript", `{"summary":"it\'s done"}`, "end_turn", "it's done"},
		// A model writing a summary in paragraphs puts the line breaks into the string as they are, not as \n (#4872).
		{"a line break typed into a string (#4872)", "{\"summary\":\"第一段\n\n第二段\"}", "end_turn", "第一段\n\n第二段"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, seen := truncatingServer(t, map[string]any{"text": tc.text, "stop": tc.stop})
			var out struct{ Summary string }
			if err := c.JSONMax(context.Background(), "sys", "user", 100, &out); err != nil || out.Summary != tc.want {
				t.Fatalf("out = %+v, %v", out, err)
			}
			if len(*seen) != 1 {
				t.Errorf("requests = %v, want no retry", *seen)
			}
		})
	}
}

func TestJSONMaxDoesNotRetryAWholeReplyWithoutJSON(t *testing.T) {
	c, seen := truncatingServer(t, map[string]any{"text": "no json here", "stop": "end_turn"})
	var out struct{}
	err := c.JSONMax(context.Background(), "sys", "user", 100, &out)
	if err == nil || errors.Is(err, ErrTruncated) || !strings.Contains(err.Error(), "no JSON object") {
		t.Fatalf("err = %v", err)
	}
	if len(*seen) != 1 {
		t.Errorf("requests = %v, want one", *seen)
	}
}

// A refusal (stop_reason "refusal", no text) is ErrRefused, asked once: not a reply without JSON, nor one to retry.
func TestJSONMaxSaysTheModelRefused(t *testing.T) {
	c, seen := truncatingServer(t, map[string]any{"text": "", "stop": "refusal"})
	var out struct{}
	err := c.JSONMax(context.Background(), "sys", "user", 100, &out)
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v, want ErrRefused", err)
	}
	if len(*seen) != 1 {
		t.Errorf("requests = %v, want one", *seen)
	}
}

func TestUnmarshalReplyRepairsOnlyWhatJSONLacks(t *testing.T) {
	cases := map[string]string{
		`{"s":"it\'s"}`:                        "it's",
		`{"s":"C:\Users\me"}`:                  `C:\Users\me`,
		`{"s":"tab\tquote\"slash\/\u00e9\\n"}`: "tab\tquote\"slash/é\\n",
		`{"s":"mixed \' and \"real\" and \d"}`: `mixed ' and "real" and \d`,
		// Control characters written into a string as they are: JSON allows none of them there.
		"{\"s\":\"line one\nline two\"}":        "line one\nline two",
		"{\"s\":\"a\tb\r\nc\"}":                 "a\tb\r\nc",
		"{\"s\":\"bell\x07 and \x1f\"}":         "bell\x07 and \x1f",
		"{\n  \"s\": \"two\nlines\"\n}":         "two\nlines", // the line breaks between the fields stay as they are
		"{\"s\":\"it\\'s\nmine\"}":              "it's\nmine",
		"{\"s\":\"a real \\n and a typed \n\"}": "a real \n and a typed \n",
	}
	for in, want := range cases {
		var out struct{ S string }
		if err := unmarshalReply([]byte(in), &out); err != nil || out.S != want {
			t.Errorf("unmarshalReply(%q) = %q, %v; want %q", in, out.S, err, want)
		}
	}
}

func TestUnmarshalReplyRepairsMalformedUnicodeEscapes(t *testing.T) {
	cases := map[string]string{
		`{"s":"C:\users\me"}`:        `C:\users\me`,
		`{"s":"C:\users\me\u00e9"}`:  "C:\\users\\meé",
		`{"s":"\u12"}`:               `\u12`,
		`{"s":"\u123g"}`:             `\u123g`,
		`{"s":"tail\u"}`:             `tail\u`,
		`{"s":"\u0041\u004A\u006a"}`: "AJj",
	}
	for in, want := range cases {
		var out struct{ S string }
		if err := unmarshalReply([]byte(in), &out); err != nil || out.S != want {
			t.Errorf("unmarshalReply(%q) = %q, %v; want %q", in, out.S, err, want)
		}
	}
}

func TestUnmarshalReplyRepairsUnescapedInteriorQuotes(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     string
	}{
		{"cjk interior quotes", `{"s":"已完成"报告"输出"}`, `已完成"报告"输出`},
		{"interior comma not followed by key", `{"s":"看到 "foo", bar 这样写"}`, `看到 "foo", bar 这样写`},
		{"interior quoted key-like prose", `{"s":"包含 "a", "b" 说明"}`, `包含 "a", "b" 说明`},
		{"interior key with colon", `{"s":"a"b":"c"}`, ""},
	} {
		if tc.name == "interior key with colon" {
			var out map[string]string
			if err := unmarshalReply([]byte(`{"a"b":"c"}`), &out); err != nil || out[`a"b`] != "c" {
				t.Errorf("%s: out = %+v, %v", tc.name, out, err)
			}
			continue
		}
		var out struct{ S string }
		if err := unmarshalReply([]byte(tc.in), &out); err != nil || out.S != tc.want {
			t.Errorf("%s: unmarshalReply(%q) = %q, %v; want %q", tc.name, tc.in, out.S, err, tc.want)
		}
	}

	var arrOut struct {
		Items []string `json:"items"`
	}
	for _, tc := range []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "repair followed by valid second element",
			in:   `{"items":["第一条 "测试", 继续","第二条"]}`,
			want: []string{`第一条 "测试", 继续`, `第二条`},
		},
		{
			name: "quoted comma list in prose stays single item",
			in:   `{"items":["包含 "a", "b" 说明"]}`,
			want: []string{`包含 "a", "b" 说明`},
		},
		{
			name: "multi-item quoted comma list in prose stays single item",
			in:   `{"items":["包含 "a", "b", "c" 说明","第二条"]}`,
			want: []string{`包含 "a", "b", "c" 说明`, `第二条`},
		},
		{
			name: "prose keyword or number unit stays single item",
			in:   `{"items":["等待 "alpha", true story 20ms"]}`,
			want: []string{`等待 "alpha", true story 20ms`},
		},
		{
			name: "prose numeric suffix stays single item",
			in:   `{"items":["等待 "alpha", 20ms 结束"]}`,
			want: []string{`等待 "alpha", 20ms 结束`},
		},
		{
			name: "separator preserved before later string with interior quotes",
			in:   `{"items":["first","bad "quote" text"]}`,
			want: []string{`first`, `bad "quote" text`},
		},
		{
			name: "separator preserved before later string with raw newline and quotes",
			in:   "{\"items\":[\"first\",\"line1\n\"bad\" line2\",\"third\"]}",
			want: []string{`first`, "line1\n\"bad\" line2", `third`},
		},
		{
			name: "separator preserved before nested object with repairable value",
			in:   `{"items":["first",{"msg":"ok "now""},"third"]}`,
			want: []string{`first`},
		},
	} {
		arrOut.Items = nil
		if tc.name == "separator preserved before nested object with repairable value" {
			var mixed struct {
				Items []any `json:"items"`
			}
			if err := unmarshalReply([]byte(tc.in), &mixed); err != nil || len(mixed.Items) != 3 || mixed.Items[0] != "first" || mixed.Items[2] != "third" {
				t.Fatalf("%s: mixed unmarshalReply = %+v, %v", tc.name, mixed.Items, err)
			}
			continue
		}
		if err := unmarshalReply([]byte(tc.in), &arrOut); err != nil || !equalStrings(arrOut.Items, tc.want) {
			t.Fatalf("%s: array unmarshalReply = %+v, %v; want %+v", tc.name, arrOut.Items, err, tc.want)
		}
	}

	// Verify O(N) repair scaling on large arrays with an unrelated repairable escape.
	const nLarge = 4000
	elems := make([]string, nLarge)
	for i := range elems {
		elems[i] = `"item "q" v"`
	}
	largeIn := `{"note":"it\'s ok","items":[` + strings.Join(elems, ",") + `]}`
	var largeOut struct {
		Note  string   `json:"note"`
		Items []string `json:"items"`
	}
	if err := unmarshalReply([]byte(largeIn), &largeOut); err != nil || len(largeOut.Items) != nLarge || largeOut.Items[nLarge-1] != `item "q" v` {
		t.Fatalf("large array unmarshalReply: len=%d err=%v", len(largeOut.Items), err)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestJSONRequestToleratesInteriorQuotesWrappingBraces(t *testing.T) {
	for _, reply := range []string{
		`{"summary":"修复 "foo}" 逻辑"} trailing chatter`,
		`prefix {"summary":"修复 "foo" 缺少闭括号" } trailing`,
	} {
		c, seen := truncatingServer(t, map[string]any{"text": reply, "stop": "end_turn"})
		var out struct{ Summary string }
		if err := c.JSONMax(context.Background(), "sys", "user", 100, &out); err != nil || out.Summary == "" {
			t.Fatalf("reply %q -> out = %+v, %v", reply, out, err)
		}
		if len(*seen) != 1 {
			t.Errorf("requests = %v, want 1", *seen)
		}
	}
}

func TestUnmarshalReplyKeepsTheFirstErrorWhenTheRepairDoesNotHelp(t *testing.T) {
	var out struct{ S string }
	err := unmarshalReply([]byte(`{"s":"it\'s",}`), &out) // the trailing comma is still wrong after the repair
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) || !strings.Contains(err.Error(), `\'`) {
		t.Fatalf("err = %v, want the syntax error about \\'", err)
	}
	err = unmarshalReply([]byte("{\"s\":\"a\nb\",}"), &out) // the line break is repaired, the trailing comma is not
	if !errors.As(err, &syntax) || !strings.Contains(err.Error(), `'\n'`) {
		t.Fatalf("err = %v, want the syntax error about the line break", err)
	}
	if err := unmarshalReply([]byte(`{"s":1}`), &out); err == nil {
		t.Fatal("a type error is not repaired: want it back")
	} else if errors.As(err, &syntax) {
		t.Fatalf("err = %v, want the type error", err)
	}
}

func TestCompleteReturnsACutOffReplyAsFarAsItGot(t *testing.T) {
	c, _ := truncatingServer(t, map[string]any{"text": "a long answer that st", "stop": "max_tokens"})
	text, err := c.Complete(context.Background(), "sys", "user", 10)
	if err != nil || text != "a long answer that st" {
		t.Fatalf("text = %q, %v", text, err)
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

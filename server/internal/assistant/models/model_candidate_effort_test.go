package models

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const effortPrompt = `{"messages":[{"role":"user","content":"hello"}],`

func TestModelCandidateEffortValidation(t *testing.T) {
	s, _, defaults := extensionModelService(t, "unexpected")
	asked := candidateGateways(t, s, map[string]string{"a": "unexpected"})
	invalid := []string{
		`"models":["a"],"candidates":[{"model":"a"}]`,
		`"models":[],"candidates":[{"model":"a"}]`,
		`"models":null,"candidates":[{"model":"a"}]`,
		`"models":["a"],"candidates":null`,
		`"candidates":null`, `"candidates":[]`, `"candidates":{}`,
		`"candidates":[null]`, `"candidates":["a"]`,
		`"candidates":[{"model":"a"},{"model":"a","effort":"high"}]`,
		`"candidates":[{"model":"a"},{"model":"bad id"}]`,
		`"candidates":[{"model":"a"},{"model":"` + strings.Repeat("a", 257) + `"}]`,
		`"candidates":[{"model":"a"},{"effort":"max"}]`,
		`"candidates":[{"model":"a","extra":"x"}]`,
		`"candidates":[{"model":"a","Effort":"high"}]`,
		`"candidates":[{"model":"a"},{"model":"b"},{"model":"c"},{"model":"d"},{"model":"e"},{"model":"f"},{"model":"g"},{"model":"h"},{"model":"i"}]`,
	}
	for _, value := range []string{"false", "null", `""`, `"LOW"`, `" low"`, `"none"`, `"disabled"`} {
		invalid = append(invalid, `"candidates":[{"model":"a","effort":`+value+`}]`)
	}
	for _, fields := range invalid {
		_, err := completeAs(s, "kb-curator", effortPrompt+fields+"}")
		if rpcCode(err) != "invalid_params" || !strings.Contains(err.Error(), "candidates") {
			t.Errorf("%s: %v", fields, err)
		}
	}
	if len(asked()) != 0 || len(defaults()) != 0 {
		t.Fatalf("invalid params reached a provider: %v, %d default calls", asked(), len(defaults()))
	}
	p := assistantwire.ModelCompleteParams{Messages: []assistantwire.ModelMessage{{Role: "user", Content: "hello"}}}
	for i, level := range []assistantwire.ModelEffort{"off", "minimal", "low", "medium", "high", "xhigh", "max", ""} {
		p.Candidates = append(p.Candidates, assistantwire.ModelCandidate{Model: string(rune('a' + i)), Effort: level})
	}
	if _, err := CheckModelCall(p); err != nil {
		t.Fatalf("valid maximum list: %v", err)
	}
	p.Candidates[0].Effort = "unsupported"
	if _, err := CheckModelCall(p); rpcCode(err) != "invalid_params" {
		t.Fatalf("typed effort: %v", err)
	}
	p.Candidates[0].Effort = "high"
	p.Models = []string{"a"}
	if _, err := CheckModelCall(p); rpcCode(err) != "invalid_params" {
		t.Fatalf("mixed lists: %v", err)
	}
}

// effortGateway records the protocol fields the provider receives. The saved
// default makes accidental inheritance and leaks across candidates observable.
func effortGateway(t *testing.T, s *Component, api string, models ...proto.ProviderModel) func() []string {
	t.Helper()
	calls := make(chan string, 32)
	srv := httptest.NewServer(noCatalog(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model     string
			Thinking  struct{ Type string }
			Output    struct{ Effort string } `json:"output_config"`
			Chat      string                  `json:"reasoning_effort"`
			Reasoning struct{ Effort string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("%s %s: %v", r.Method, r.URL.Path, err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		calls <- body.Model + ":" + body.Thinking.Type + body.Output.Effort + body.Chat + body.Reasoning.Effort
		switch {
		case body.Model == "busy" || body.Model == "busy-on-retry" && body.Output.Effort == "low":
			w.Header().Set("Retry-After", "60")
			http.Error(w, `{"error":{"type":"rate_limit_error","message":"busy"}}`, http.StatusTooManyRequests)
		case body.Model == "exhausted" || body.Model == "also-empty" || body.Model == "busy-on-retry":
			_, _ = w.Write([]byte(map[string]string{
				"chat":      `data: {"choices":[{"delta":{},"finish_reason":"length"}]}` + "\n\ndata: [DONE]\n\n",
				"responses": `data: {"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}` + "\n\n",
				"messages":  `{"stop_reason":"max_tokens","content":[{"type":"thinking","thinking":"partial"}],"usage":{"output_tokens":100}}`,
			}[api]))
		case body.Model == "fail":
			http.Error(w, `{"error":{"message":"synthetic failure"}}`, http.StatusBadRequest)
		case body.Model == "retry" && body.Thinking.Type != "":
			http.Error(w, `{"error":{"message":"Unsupported parameter: 'thinking'"}}`, http.StatusBadRequest)
		case api == "chat":
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
		case api == "responses":
			_, _ = w.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\ndata: {\"type\":\"response.completed\"}\n\n"))
		default:
			text := "ok"
			if body.Model == "json" {
				text = `{"ok":true}`
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"model": body.Model, "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": text}}})
		}
	}))
	t.Cleanup(srv.Close)
	putLaunchers(t, s, StoredLauncher{KeySealed: mustSeal(t, s, "synthetic-key"), ManagedLauncher: proto.ManagedLauncher{
		Name: "fixture", Kind: "api", API: api, BaseURL: srv.URL, Model: "default", Effort: "medium", Models: models,
	}})
	return func() []string {
		var got []string
		for len(calls) > 0 {
			got = append(got, <-calls)
		}
		return got
	}
}

func TestModelCandidateEffortRequestScope(t *testing.T) {
	for _, tc := range []struct {
		requested        assistantwire.ModelEffort
		resolved         string
		disable, observe bool
	}{
		{"off", "off", true, true}, {"off", "low", true, true}, {"off", "", false, true},
		{"high", "high", false, true}, {"", "off", false, false},
	} {
		cand := modelCandidate{requestedEffort: tc.requested}
		cand.config.Model, cand.config.ReasoningEffort = "fixture", tc.resolved
		var effective assistantwire.ModelEffort
		req := cand.request(&effective)
		if tc.requested == "off" && req.TryLowEffort(cand.config) {
			t.Fatalf("off resolved to %q must not enable a low effort retry", tc.resolved)
		}
		if req.DisableThinking != tc.disable || (req.OnEffort != nil) != tc.observe {
			t.Errorf("requested %q resolved %q: disable %v, observe %v", tc.requested, tc.resolved, req.DisableThinking, req.OnEffort != nil)
		}
	}
}

func TestFallbackSchemaRetryUsesExecutingTarget(t *testing.T) {
	for _, tc := range []struct {
		first, from, to string
		want            []string
	}{
		{"busy", "high", "off", []string{"busy:high", "exhausted:disabled"}},
		{"busy-on-retry", "high", "off", []string{"busy-on-retry:high", "busy-on-retry:low", "exhausted:disabled"}},
		{"busy", "low", "high", []string{"busy:low", "exhausted:high", "exhausted:low"}},
	} {
		s, _, _ := extensionModelService(t, "unused")
		calls := effortGateway(t, s, "messages", proto.ProviderModel{ID: tc.first}, proto.ProviderModel{ID: "exhausted"})
		chain := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "chain", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{
			{Provider: "launcher.fixture", Model: tc.first, Effort: tc.from},
			{Provider: "launcher.fixture", Model: "exhausted", Effort: tc.to},
		}}}
		putLaunchers(t, s, append(s.StoredLaunchers(t.Context()), chain)...)
		if err := s.SaveModelRecord(t.Context(), "kb", 0, assistantwire.ModelBinding{Provider: "launcher.chain"}); err != nil {
			t.Fatal(err)
		}
		_, err := completeAs(s, "kb-curator", effortPrompt+`"json_schema":{"type":"object"}}`)
		if got := calls(); rpcCode(err) != assistantwire.CodeInvalidOutput || !slices.Equal(got, tc.want) {
			t.Fatalf("calls %v, want %v, error %v", got, tc.want, err)
		}
	}
}

func TestEmptyTruncationCandidateFailover(t *testing.T) {
	s, _, _ := extensionModelService(t, "unused")
	calls := effortGateway(t, s, "messages", proto.ProviderModel{ID: "exhausted"}, proto.ProviderModel{ID: "also-empty"}, proto.ProviderModel{ID: "json"})
	const start = effortPrompt + `"json_schema":{"type":"object"},"candidates":[{"model":"exhausted","effort":"high"},`
	out, err := completeAs(s, "kb-curator", start+`{"model":"json","effort":"high"}]}`)
	if got := calls(); err != nil || out.Candidate != "json" || string(out.JSON) != `{"ok":true}` || out.Usage.Requests != 3 ||
		!slices.Equal(attemptCodes(out.Attempts), []string{"exhausted=invalid_output"}) || out.Attempts[0].Effort != "low" || out.Attempts[0].Usage.Requests != 2 ||
		!slices.Equal(got, []string{"exhausted:high", "exhausted:low", "json:high"}) {
		t.Fatalf("failover: %v, %+v, %v", got, out, err)
	}
	_, err = completeAs(s, "kb-curator", start+`{"model":"also-empty","effort":"low"}]}`)
	var failure *rpc.Error
	var data assistantwire.ModelCandidatesFailed
	if got := calls(); !errors.As(err, &failure) || failure.Code != assistantwire.CodeModelCandidatesFailed || json.Unmarshal(failure.Data, &data) != nil ||
		data.Usage.Requests != 3 || data.Usage.OutputTokens != 300 ||
		!slices.Equal(attemptCodes(data.Attempts), []string{"exhausted=invalid_output", "also-empty=invalid_output"}) ||
		data.Attempts[0].Usage.Requests != 2 || data.Attempts[1].Usage.Requests != 1 ||
		!slices.Equal(got, []string{"exhausted:high", "exhausted:low", "also-empty:low"}) {
		t.Fatalf("aggregate: %v, %+v, %v", got, data, err)
	}
}

func TestModelCandidateEffortFailover(t *testing.T) {
	s, _, _ := extensionModelService(t, "unused")
	calls := effortGateway(t, s, "messages", proto.ProviderModel{ID: "fail"}, proto.ProviderModel{ID: "prose"}, proto.ProviderModel{ID: "json"})
	out, err := completeAs(s, "kb-curator", effortPrompt+`"json_schema":{"type":"object"},"candidates":[{"model":"missing","effort":"low"},{"model":"fail","effort":"high"},{"model":"prose","effort":"off"},{"model":"json","effort":"max"}]}`)
	if err != nil || out.Candidate != "json" || out.Effort != "max" || len(out.Attempts) != 3 || out.Attempts[0].Effort != "" || out.Attempts[1].Effort != "high" || out.Attempts[2].Effort != "off" {
		t.Fatalf("failover: %+v, %v", out, err)
	}
	if got := calls(); !slices.Equal(got, []string{"fail:high", "prose:disabled", "prose:disabled", "json:max"}) {
		t.Fatalf("provider calls %v", got)
	}
	_, err = completeAs(s, "kb-curator", effortPrompt+`"candidates":[{"model":"fail","effort":"off"},{"model":"missing","effort":"high"}]}`)
	var failure *rpc.Error
	var data assistantwire.ModelCandidatesFailed
	if !errors.As(err, &failure) || failure.Code != assistantwire.CodeModelCandidatesFailed || json.Unmarshal(failure.Data, &data) != nil || len(data.Attempts) != 2 || data.Attempts[0].Effort != "off" || data.Attempts[1].Effort != "" || strings.Count(string(failure.Data), `"effort"`) != 1 {
		t.Fatalf("aggregate error: %v, %+v", err, data)
	}
}

func TestModelCandidateEffortCapabilities(t *testing.T) {
	for _, api := range []string{"messages", "chat", "responses"} {
		t.Run(api, func(t *testing.T) {
			s, _, _ := extensionModelService(t, "unused")
			calls := effortGateway(t, s, api, proto.ProviderModel{ID: "plain"}, proto.ProviderModel{ID: "fixed", NoEffort: true},
				proto.ProviderModel{ID: "limited", AllEfforts: []string{"high", "low"}}, proto.ProviderModel{ID: "retry"},
				proto.ProviderModel{ID: "exhausted", AllEfforts: []string{"high", "low"}})
			check := func(model, level, want string, sent ...string) {
				t.Helper()
				res, err := completeAs(s, "kb-curator", effortPrompt+`"candidates":[{"model":"`+model+`","effort":"`+level+`"}]}`)
				if got := calls(); err != nil || string(res.Effort) != want || !slices.Equal(got, sent) {
					t.Errorf("%s %s: got %+v, %v, calls %v, want %s and %v", model, level, res, err, got, want, sent)
				}
			}
			check("fixed", "off", "", "fixed:")
			check("fixed", "high", "", "fixed:")
			check("limited", "max", "", "limited:")
			check("plain", "high", "high", "plain:high")
			if api == "messages" {
				check("plain", "off", "off", "plain:disabled")
				check("plain", "minimal", "", "plain:")
				check("limited", "off", "off", "limited:disabled")
				check("retry", "off", "", "retry:disabled", "retry:")
				check("retry", "off", "", "retry:")
			} else {
				check("plain", "off", "off", "plain:none")
				check("plain", "minimal", "minimal", "plain:minimal")
				check("limited", "off", "", "limited:")
				_, err := completeAs(s, "kb-curator", effortPrompt+`"json_schema":{"type":"object"},"candidates":[{"model":"exhausted","effort":"off"}]}`)
				wantCode, hint := assistantwire.CodeInvalidOutput, "max_tokens"
				if api == "responses" {
					wantCode, hint = assistantwire.CodeModelFailed, "response.incomplete"
				}
				if got := calls(); rpcCode(err) != wantCode || !strings.Contains(err.Error(), hint) || !slices.Equal(got, []string{"exhausted:"}) {
					t.Fatalf("filtered off: %v, %v", got, err)
				}
			}
		})
	}
}

func TestModelCandidateEffortOmissionAndUserPrecedence(t *testing.T) {
	s, _, defaults := extensionModelService(t, "default")
	calls := effortGateway(t, s, "messages", proto.ProviderModel{ID: "fail"}, proto.ProviderModel{ID: "answer"})
	var legacy string
	for _, fields := range []string{`"models":["fail","answer"]`, `"candidates":[{"model":"fail"},{"model":"answer"}]`} {
		res, err := completeAs(s, "kb-curator", effortPrompt+fields+"}")
		if err != nil || len(res.Attempts) != 1 || res.Candidate != "answer" {
			t.Fatalf("%+v: %v", res, err)
		}
		res.Attempts[0].Seconds = 0 // Only elapsed time varies between the two calls.
		raw, _ := json.Marshal(res)
		if strings.Contains(string(raw), `"effort"`) || legacy != "" && legacy != string(raw) {
			t.Fatalf("changed reply %s, legacy %s", raw, legacy)
		}
		legacy = string(raw)
		if got := calls(); !slices.Equal(got, []string{"fail:medium", "answer:medium"}) {
			t.Fatalf("default effort: %v", got)
		}
	}
	mixed := effortPrompt + `"candidates":[{"model":"fail","effort":"high"},{"model":"answer"}]}`
	res, err := completeAs(s, "kb-curator", mixed)
	if err != nil || res.Effort != "" || len(res.Attempts) != 1 || res.Attempts[0].Effort != "high" {
		t.Fatalf("mixed chain: %+v, %v", res, err)
	}
	if got := calls(); !slices.Equal(got, []string{"fail:high", "answer:medium"}) {
		t.Fatalf("mixed efforts: %v", got)
	}
	request := effortPrompt + `"candidates":[{"model":"answer","effort":"off"}]}`
	if r := modelRequest(s, "PATCH", "extension.kb-curator", `{"revision":0,"candidates":{"mode":"off"}}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	res, err = completeAs(s, "kb-curator", request)
	if err != nil || res.Effort != "" || res.Candidate != "" || len(defaults()) != 1 || len(calls()) != 0 {
		t.Fatalf("disabled: %+v, %v", res, err)
	}
	if r := modelRequest(s, "PATCH", "extension.kb-curator", `{"revision":1,"candidates":{"mode":"custom","custom":[{"provider":"launcher.fixture","model":"answer"}]}}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	res, err = completeAs(s, "kb-curator", request)
	if got := calls(); err != nil || res.Effort != "" || res.Candidate != "answer" || !slices.Equal(got, []string{"answer:medium"}) {
		t.Fatalf("custom: %+v, %v, calls %v", res, err, got)
	}
}

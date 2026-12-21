package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type refusalTestCandidateSpec struct {
	model   string
	api     string // "" (messages) or "responses"
	handler func(w http.ResponseWriter, r *http.Request, model string)
}

func setupRefusalCandidateGateways(t *testing.T, s *Component, specs []refusalTestCandidateSpec) func() map[string]int {
	t.Helper()
	var mu sync.Mutex
	counts := make(map[string]int, len(specs))
	list := make([]StoredLauncher, 0, len(specs))
	for _, spec := range specs {
		spec := spec
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/" {
				http.NotFound(w, r)
				return
			}
			mu.Lock()
			counts[spec.model]++
			mu.Unlock()
			spec.handler(w, r, spec.model)
		}))
		t.Cleanup(srv.Close)
		key, err := s.SealKey("synthetic-key")
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, StoredLauncher{
			KeySealed: key,
			ManagedLauncher: proto.ManagedLauncher{
				Name:    "gw-" + spec.model,
				Kind:    "api",
				API:     spec.api,
				BaseURL: srv.URL,
				Model:   spec.model,
				Models:  []proto.ProviderModel{{ID: spec.model}},
			},
		})
	}
	putLaunchers(t, s, list...)
	return func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]int, len(counts))
		for k, v := range counts {
			out[k] = v
		}
		return out
	}
}

func writeMessagesOK(w http.ResponseWriter, model, text string) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"model":       model,
		"stop_reason": "end_turn",
		"content":     []any{map[string]any{"type": "text", "text": text}},
		"usage":       map[string]any{"input_tokens": 25, "output_tokens": 5},
	})
}

func writeMessagesRefusal(w http.ResponseWriter, model string) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"model":       model,
		"stop_reason": "refusal",
		"content":     []any{},
		"usage":       map[string]any{"input_tokens": 40, "output_tokens": 3},
	})
}

func writeResponsesContentFilter(w http.ResponseWriter, model string) {
	_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.incomplete\",\"response\":{\"model\":%q,\"incomplete_details\":{\"reason\":\"content_filter\"},\"usage\":{\"input_tokens\":30,\"output_tokens\":2}}}\n\n", model)
}

func TestIsContentPolicyRefusalClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"bare ai.ErrRefused", ai.ErrRefused, true},
		{"wrapped ai.ErrRefused", fmt.Errorf("upstream: %w", ai.ErrRefused), true},
		{"ai.RefusalError refusal", &ai.RefusalError{StopReason: "refusal"}, true},
		{"ai.RefusalError content_filter", &ai.RefusalError{StopReason: "content_filter"}, true},
		{"rpc CodeModelRefused", &rpc.Error{Code: assistantwire.CodeModelRefused, Message: "refused"}, true},
		{"wrapped rpc CodeModelRefused", fmt.Errorf("wrap: %w", &rpc.Error{Code: assistantwire.CodeModelRefused}), true},
		{"rpc CodeModelFailed", &rpc.Error{Code: assistantwire.CodeModelFailed, Message: "503"}, false},
		{"rpc CodeModelTimeout", &rpc.Error{Code: assistantwire.CodeModelTimeout, Message: "timeout"}, false},
		{"rpc CodeModelPaused", &rpc.Error{Code: assistantwire.CodeModelPaused, Message: "paused"}, false},
		{"rpc CodeModelUnavailable", &rpc.Error{Code: assistantwire.CodeModelUnavailable, Message: "unavailable"}, false},
		{"rpc CodeInvalidOutput", &rpc.Error{Code: assistantwire.CodeInvalidOutput, Message: "invalid"}, false},
		{"rpc CodeImageInputUnsupported", &rpc.Error{Code: assistantwire.CodeImageInputUnsupported, Message: "no image"}, false},
		{"plain error", errors.New("http 503 service unavailable"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isContentPolicyRefusal(tc.err); got != tc.want {
				t.Fatalf("isContentPolicyRefusal(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestModelCandidatesStopImmediatelyOnContentPolicyRefusal(t *testing.T) {
	cases := []struct {
		name           string
		api            string
		wantStopReason string
		firstHandler   func(w http.ResponseWriter, r *http.Request, model string)
	}{
		{
			name:           "messages stop_reason refusal stops chain",
			api:            "",
			wantStopReason: "refusal",
			firstHandler:   func(w http.ResponseWriter, _ *http.Request, model string) { writeMessagesRefusal(w, model) },
		},
		{
			name:           "responses content_filter stops chain",
			api:            "responses",
			wantStopReason: "content_filter",
			firstHandler:   func(w http.ResponseWriter, _ *http.Request, model string) { writeResponsesContentFilter(w, model) },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := extensionModelService(t, "unused")
			counts := setupRefusalCandidateGateways(t, s, []refusalTestCandidateSpec{
				{model: "m-refuse", api: tc.api, handler: tc.firstHandler},
				{model: "m-backup", handler: func(w http.ResponseWriter, _ *http.Request, model string) {
					writeMessagesOK(w, model, "should never be called")
				}},
			})

			_, err := completeAs(s, "kb-curator", `{"messages":[{"role":"user","content":"declined input"}],"models":["m-refuse","m-backup"]}`)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != assistantwire.CodeModelRefused {
				t.Fatalf("err = %v, want rpc error code %s", err, assistantwire.CodeModelRefused)
			}
			var data assistantwire.ModelRefusal
			if err := json.Unmarshal(re.Data, &data); err != nil {
				t.Fatalf("unmarshal ModelRefusal: %v", err)
			}
			if data.StopReason != tc.wantStopReason {
				t.Fatalf("stop_reason = %q, want %q", data.StopReason, tc.wantStopReason)
			}
			if data.Usage.Requests != 1 {
				t.Fatalf("usage requests = %d, want 1", data.Usage.Requests)
			}
			gotCounts := counts()
			if gotCounts["m-refuse"] != 1 || gotCounts["m-backup"] != 0 {
				t.Fatalf("candidate call counts = %v, want m-refuse=1 m-backup=0", gotCounts)
			}
		})
	}
}

func TestModelCandidatesFailoverThenStopOnSecondCandidateRefusal(t *testing.T) {
	s, _, _ := extensionModelService(t, "unused")
	counts := setupRefusalCandidateGateways(t, s, []refusalTestCandidateSpec{
		{
			model: "m-503",
			handler: func(w http.ResponseWriter, _ *http.Request, _ string) {
				http.Error(w, `{"type":"error","error":{"type":"api_error","message":"service unavailable"}}`, http.StatusServiceUnavailable)
			},
		},
		{
			model: "m-refuse",
			handler: func(w http.ResponseWriter, _ *http.Request, model string) {
				writeMessagesRefusal(w, model)
			},
		},
		{
			model: "m-third",
			handler: func(w http.ResponseWriter, _ *http.Request, model string) {
				writeMessagesOK(w, model, "must not run after refusal")
			},
		},
	})

	_, err := completeAs(s, "kb-curator", `{"messages":[{"role":"user","content":"declined input"}],"models":["m-503","m-refuse","m-third"]}`)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeModelRefused {
		t.Fatalf("err = %v, want %s", err, assistantwire.CodeModelRefused)
	}
	gotCounts := counts()
	if gotCounts["m-503"] < 1 || gotCounts["m-refuse"] != 1 || gotCounts["m-third"] != 0 {
		t.Fatalf("candidate call counts = %v, want m-503>=1, m-refuse=1, m-third=0", gotCounts)
	}
}

func TestModelCandidatesStillFailoverOnAvailabilityFailures(t *testing.T) {
	cases := []struct {
		name         string
		wantCode     string
		firstHandler func(w http.ResponseWriter, r *http.Request, model string)
	}{
		{
			name:     "http 503 fails over",
			wantCode: assistantwire.CodeModelPaused,
			firstHandler: func(w http.ResponseWriter, _ *http.Request, _ string) {
				http.Error(w, `{"type":"error","error":{"type":"api_error","message":"service unavailable"}}`, http.StatusServiceUnavailable)
			},
		},
		{
			name:     "http 500 fails over",
			wantCode: assistantwire.CodeModelFailed,
			firstHandler: func(w http.ResponseWriter, _ *http.Request, _ string) {
				http.Error(w, `{"type":"error","error":{"type":"api_error","message":"internal error"}}`, http.StatusInternalServerError)
			},
		},
		{
			name:     "http 429 rate limit fails over",
			wantCode: assistantwire.CodeModelPaused,
			firstHandler: func(w http.ResponseWriter, _ *http.Request, _ string) {
				w.Header().Set("Retry-After", "60")
				http.Error(w, `{"type":"error","error":{"type":"rate_limit_error","message":"rate limited"}}`, http.StatusTooManyRequests)
			},
		},
		{
			name:     "timeout fails over",
			wantCode: assistantwire.CodeModelTimeout,
			firstHandler: func(_ http.ResponseWriter, r *http.Request, _ string) {
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := extensionModelService(t, "unused")
			counts := setupRefusalCandidateGateways(t, s, []refusalTestCandidateSpec{
				{model: "m-primary", handler: tc.firstHandler},
				{model: "m-backup", handler: func(w http.ResponseWriter, _ *http.Request, model string) {
					writeMessagesOK(w, model, "backup succeeded")
				}},
			})

			res, err := completeAs(s, "kb-curator", `{"messages":[{"role":"user","content":"normal input"}],"timeout_seconds":1,"models":["m-primary","m-backup"]}`)
			if err != nil {
				t.Fatalf("expected failover to succeed, got err = %v", err)
			}
			if res.Text != "backup succeeded" || res.Candidate != "m-backup" {
				t.Fatalf("unexpected result: %+v", res)
			}
			if len(res.Attempts) != 1 {
				t.Fatalf("attempts = %+v, want 1 failed attempt", res.Attempts)
			}
			if tc.wantCode == assistantwire.CodeModelPaused {
				if res.Attempts[0].Code != assistantwire.CodeModelPaused && res.Attempts[0].Code != assistantwire.CodeModelFailed {
					t.Fatalf("attempt code = %q, want paused or failed", res.Attempts[0].Code)
				}
			} else if res.Attempts[0].Code != tc.wantCode {
				t.Fatalf("attempt code = %q, want %q", res.Attempts[0].Code, tc.wantCode)
			}
			gotCounts := counts()
			if gotCounts["m-primary"] < 1 || gotCounts["m-backup"] != 1 {
				t.Fatalf("counts = %v, want m-primary>=1 and m-backup=1", gotCounts)
			}
		})
	}
}

func TestModelCandidatesExplicitContinueOnRefusalOptIn(t *testing.T) {
	s, _, _ := extensionModelService(t, "unused")
	counts := setupRefusalCandidateGateways(t, s, []refusalTestCandidateSpec{
		{model: "m-refuse", handler: func(w http.ResponseWriter, _ *http.Request, model string) {
			writeMessagesRefusal(w, model)
		}},
		{model: "m-backup", handler: func(w http.ResponseWriter, _ *http.Request, model string) {
			writeMessagesOK(w, model, "opt-in backup succeeded")
		}},
	})

	call, err := CheckModelCall(assistantwire.ModelCompleteParams{
		Messages: []assistantwire.ModelMessage{{Role: ai.RoleUser, Content: "input"}},
		Models:   []string{"m-refuse", "m-backup"},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.RunModelCall(context.Background(), "extension.kb-curator", "test", "test", call.WithContinueOnRefusal())
	if err != nil {
		t.Fatalf("opt-in continue on refusal failed: %v", err)
	}
	if res.Text != "opt-in backup succeeded" || res.Candidate != "m-backup" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if got := attemptCodes(res.Attempts); !slices.Equal(got, []string{"m-refuse=model_refused"}) {
		t.Fatalf("attempts = %v, want [m-refuse=model_refused]", got)
	}
	gotCounts := counts()
	if gotCounts["m-refuse"] != 1 || gotCounts["m-backup"] != 1 {
		t.Fatalf("counts = %v, want m-refuse=1 m-backup=1", gotCounts)
	}
}

func TestModelCandidatesRefusalAndFailoverConcurrentRace(t *testing.T) {
	s, _, _ := extensionModelService(t, "unused")
	var backupAfterRefusal atomic.Int64
	setupRefusalCandidateGateways(t, s, []refusalTestCandidateSpec{
		{model: "m-refuse", handler: func(w http.ResponseWriter, _ *http.Request, model string) {
			writeMessagesRefusal(w, model)
		}},
		{model: "m-never", handler: func(w http.ResponseWriter, _ *http.Request, model string) {
			backupAfterRefusal.Add(1)
			writeMessagesOK(w, model, "unexpected")
		}},
		{model: "m-503", handler: func(w http.ResponseWriter, _ *http.Request, _ string) {
			http.Error(w, `{"type":"error","error":{"type":"api_error","message":"temporary outage"}}`, http.StatusServiceUnavailable)
		}},
		{model: "m-ok", handler: func(w http.ResponseWriter, _ *http.Request, model string) {
			writeMessagesOK(w, model, "ok")
		}},
	})

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, err := completeAs(s, "kb-curator", `{"messages":[{"role":"user","content":"blocked"}],"models":["m-refuse","m-never"]}`)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != assistantwire.CodeModelRefused {
				errs <- fmt.Errorf("refusal call got %v, want %s", err, assistantwire.CodeModelRefused)
			}
		}()
		go func() {
			defer wg.Done()
			res, err := completeAs(s, "kb-curator", `{"messages":[{"role":"user","content":"normal"}],"models":["m-503","m-ok"]}`)
			if err != nil || res.Text != "ok" || res.Candidate != "m-ok" {
				errs <- fmt.Errorf("failover call got res=%+v err=%v", res, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if n := backupAfterRefusal.Load(); n != 0 {
		t.Fatalf("backup candidate after refusal was invoked %d times, want 0", n)
	}
}

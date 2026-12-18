package secondopinion

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestReviewUsesOnlyTheBoundTicket(test *testing.T) {
	host := exttest.Start(test, Manifest, exttest.Serve(test, Program()))
	const ticket = "0123456789abcdef0123456789abcdef"
	var calls atomic.Int32
	host.Answer("review.run", func(raw json.RawMessage) (any, error) {
		calls.Add(1)
		var request wire.ReviewRunParams
		if json.Unmarshal(raw, &request) != nil || request.Ticket != ticket || request.MaxOutputTokens != 16384 || !strings.Contains(request.Instructions, "strictly advisory") || strings.Contains(string(raw), "private-input") {
			test.Errorf("unexpected request: %s", raw)
		}
		return wire.ReviewRunResult{
			Snapshot: wire.ReviewSnapshot{Kind: wire.ReviewSourceKindPlan, ContentHash: "sha256:" + strings.Repeat("a", 64), Files: []wire.ReviewFileReceipt{}},
			Text:     `{"outcome":"no_blocking_found","summary":"Limited evidence","findings":[],"uncovered_scope":["deployment"]}`,
			Provider: "example", Model: "review", Used: 1, Limit: 10, ResetsAt: time.Now().UTC(),
		}, nil
	})
	var result wire.MCPToolCallResult
	call := func(args, key string) error {
		return host.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: tool, Args: wire.MCPToolArguments(args), ReviewTicket: wire.ReviewTicket(key)}, &result)
	}
	const input = `{"kind":"plan","plan_id":"private-input","focus":"private-input"}`
	if err := call(input, ""); err == nil {
		test.Fatal("missing ticket accepted")
	}
	for _, args := range []string{`{"kind":"plan","plan_id":"plan","draft_tasks":[]}`, `{"kind":"plan","plan_id":"plan","lang":"en"}`, `{"kind":"plan","plan_id":"plan","todo_id":"todo"}`, `{"kind":"decision","plan_id":"plan"}`} {
		if err := call(args, ticket); err == nil {
			test.Errorf("accepted %s", args)
		}
	}
	var report response
	if err := call(input, ticket); err != nil || json.Unmarshal([]byte(result.Text), &report) != nil || !report.AdvisoryOnly || report.PlanID != "private-input" || report.Quota.Used != 1 || calls.Load() != 1 {
		test.Fatalf("review: %+v, calls=%d, err=%v", result, calls.Load(), err)
	}
}

func TestRejectUnusableReview(test *testing.T) {
	input := request{Kind: "plan", PlanID: "plan"}
	for _, result := range []wire.ReviewRunResult{
		{Snapshot: wire.ReviewSnapshot{Kind: "decision", ContentHash: "hash"}},
		{Snapshot: wire.ReviewSnapshot{Kind: "plan", ContentHash: "hash"}, Truncated: true},
	} {
		result.Text = `{"outcome":"no_blocking_found","summary":"Not reliable"}`
		if _, err := input.report(result, "en"); err == nil {
			test.Fatal("accepted incomplete or mismatched review")
		}
	}
}

func TestAdvisoryReportLocales(test *testing.T) {
	input := request{Kind: "decision", TodoID: "decision"}
	result := wire.ReviewRunResult{Snapshot: wire.ReviewSnapshot{Kind: "decision", ContentHash: "hash"}, Text: `{"outcome":"approve","findings":[]}`}
	for lang, labels := range messages {
		report, err := input.report(result, lang)
		if err != nil || report.Outcome != SecondOpinionNoBlockingFound || len(report.UncoveredScope) != 1 || !report.AdvisoryOnly {
			test.Fatalf("%s: %+v, %v", lang, report, err)
		}
		for key := range messages["en"] {
			if labels[key] == "" {
				test.Errorf("missing %s: %s", lang, key)
			}
		}
		for _, key := range []string{"advisory", "default_summary_clear", "default_uncovered", "files", "none"} {
			if !strings.Contains(report.ReportMarkdown, labels[key]) {
				test.Errorf("%s: missing %s", lang, key)
			}
		}
	}
}

// The review route answers a reply that is not a complete review with 422, so the host can tell it from an
// unavailable reviewer; a mismatched snapshot stays a 502 (#34734).
func TestReviewRouteStatus(test *testing.T) {
	plan := wire.ReviewSnapshot{Kind: wire.ReviewSourceKindPlan, ContentHash: "sha256:" + strings.Repeat("a", 64)}
	const good = `{"outcome":"no_blocking_found","summary":"Fine","findings":[],"uncovered_scope":[]}`
	for _, tc := range []struct {
		name   string
		result wire.ReviewRunResult
		status int
	}{
		{"complete", wire.ReviewRunResult{Snapshot: plan, Text: good}, http.StatusOK},
		{"truncated", wire.ReviewRunResult{Snapshot: plan, Text: good, Truncated: true}, http.StatusUnprocessableEntity},
		{"not JSON", wire.ReviewRunResult{Snapshot: plan, Text: "The plan looks fine but"}, http.StatusUnprocessableEntity},
		{"mismatched snapshot", wire.ReviewRunResult{Snapshot: wire.ReviewSnapshot{Kind: wire.ReviewSourceKindDecision, ContentHash: plan.ContentHash}, Text: good}, http.StatusBadGateway},
	} {
		test.Run(tc.name, func(test *testing.T) {
			raw, _ := json.Marshal(card{Kind: "plan", PlanID: "plan", Lang: "en", Result: &tc.result})
			out := httptest.NewRecorder()
			routes().ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/api/v1/modules/second-opinion/review", bytes.NewReader(raw)))
			if out.Code != tc.status {
				test.Fatalf("status %d, want %d: %s", out.Code, tc.status, out.Body)
			}
		})
	}
}

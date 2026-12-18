package codereview_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestResolveAutoReviewTargetPrecedenceAndLegacyPermission(t *testing.T) {
	cases := []struct {
		name       string
		rc         assistantwire.ModelBinding
		explicitRC bool
		legacy     assistantwire.ReviewConfig
		want       assistantwire.AutoReviewTarget
	}{
		{
			name: "strict opt-in when neither review.code nor agents.review is set",
			want: assistantwire.AutoReviewTarget{},
		},
		{
			name:   "non-launcher review.code provider ignored without legacy",
			rc:     assistantwire.ModelBinding{Provider: "legacy.ai", Model: "gpt-5"},
			legacy: assistantwire.ReviewConfig{},
			want:   assistantwire.AutoReviewTarget{},
		},
		{
			name:       "explicit review.code alone enforces plan",
			rc:         assistantwire.ModelBinding{Provider: "launcher.codex", Model: "gpt-5", Effort: "high"},
			explicitRC: true,
			legacy:     assistantwire.ReviewConfig{},
			want: assistantwire.AutoReviewTarget{
				Launcher:       "codex",
				Model:          "gpt-5",
				Effort:         "high",
				Permission:     proto.ModePlan,
				Configured:     true,
				FromReviewCode: true,
			},
		},
		{
			name:       "explicit review.code overrides different legacy launcher and forces plan",
			rc:         assistantwire.ModelBinding{Provider: "launcher.codex", Model: "gpt-5", Effort: "high"},
			explicitRC: true,
			legacy:     assistantwire.ReviewConfig{Launcher: "claude", Model: "sonnet", Permission: "bypassPermissions"},
			want: assistantwire.AutoReviewTarget{
				Launcher:       "codex",
				Model:          "gpt-5",
				Effort:         "high",
				Permission:     proto.ModePlan,
				Configured:     true,
				FromReviewCode: true,
			},
		},
		{
			name:       "explicit review.code with SAME launcher as legacy forces plan and never inherits legacy permission or model",
			rc:         assistantwire.ModelBinding{Provider: "launcher.claude", Model: "opus-4"},
			explicitRC: true,
			legacy:     assistantwire.ReviewConfig{Launcher: "claude", Model: "sonnet", Effort: "medium", Permission: "bypassPermissions"},
			want: assistantwire.AutoReviewTarget{
				Launcher:       "claude",
				Model:          "opus-4",
				Permission:     proto.ModePlan,
				Configured:     true,
				FromReviewCode: true,
			},
		},
		{
			name:       "non-explicit fallback from legacy preserves non-plan legacy permission for backward compatibility",
			rc:         assistantwire.ModelBinding{Provider: "launcher.claude", Model: "sonnet"},
			explicitRC: false,
			legacy:     assistantwire.ReviewConfig{Launcher: "claude", Model: "sonnet", Effort: "medium", Permission: "acceptEdits"},
			want: assistantwire.AutoReviewTarget{
				Launcher:         "claude",
				Model:            "sonnet",
				Effort:           "medium",
				Permission:       "acceptEdits",
				Configured:       true,
				LegacyPermission: true,
			},
		},
		{
			name:   "legacy alone with empty permission enforces plan and requires readonly check",
			legacy: assistantwire.ReviewConfig{Launcher: "codex", Model: "gpt-5"},
			want: assistantwire.AutoReviewTarget{
				Launcher:   "codex",
				Model:      "gpt-5",
				Permission: proto.ModePlan,
				Configured: true,
			},
		},
		{
			name:   "legacy alone with custom permission preserves legacy permission",
			legacy: assistantwire.ReviewConfig{Launcher: "claude", Permission: "bypassPermissions"},
			want: assistantwire.AutoReviewTarget{
				Launcher:         "claude",
				Permission:       "bypassPermissions",
				Configured:       true,
				LegacyPermission: true,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := codereview.ResolveAutoReviewTarget(tc.rc, tc.explicitRC, tc.legacy); got != tc.want {
				t.Fatalf("ResolveAutoReviewTarget = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestEvaluatePolicyAndDirectionPolicyCodecs(t *testing.T) {
	if run, unavail, _ := codereview.EvaluatePolicy(assistantwire.AutoReviewPolicyOff, true); run || unavail {
		t.Fatalf("off policy should skip: run=%v unavail=%v", run, unavail)
	}
	if run, unavail, _ := codereview.EvaluatePolicy(assistantwire.AutoReviewPolicyOnDemand, true); run || unavail {
		t.Fatalf("on_demand policy should skip automatic run: run=%v unavail=%v", run, unavail)
	}
	if run, unavail, _ := codereview.EvaluatePolicy(assistantwire.AutoReviewPolicyInherit, true); !run || unavail {
		t.Fatalf("inherit with configured model should run")
	}
	if run, unavail, _ := codereview.EvaluatePolicy(assistantwire.AutoReviewPolicyInherit, false); run || unavail {
		t.Fatalf("inherit without configured model should stay opt-in off")
	}
	if run, unavail, _ := codereview.EvaluatePolicy(assistantwire.AutoReviewPolicyBeforeLeader, true); !run || unavail {
		t.Fatalf("before_leader with configured model should run")
	}
	if run, unavail, reason := codereview.EvaluatePolicy(assistantwire.AutoReviewPolicyBeforeLeader, false); run || !unavail || reason == "" {
		t.Fatalf("before_leader without model must fail open as unavailable: run=%v unavail=%v reason=%q", run, unavail, reason)
	}

	if got := codereview.DisplayDirectionPolicy(assistantwire.AutoReviewPolicyInherit); got != "inherit" {
		t.Fatalf("DisplayDirectionPolicy(inherit) = %q", got)
	}
	for _, tc := range []struct {
		raw  string
		want assistantwire.AutoReviewPolicy
	}{
		{`""`, assistantwire.AutoReviewPolicyInherit},
		{`"inherit"`, assistantwire.AutoReviewPolicyInherit},
		{`"off"`, assistantwire.AutoReviewPolicyOff},
		{`"on_demand"`, assistantwire.AutoReviewPolicyOnDemand},
		{`"before_leader"`, assistantwire.AutoReviewPolicyBeforeLeader},
	} {
		got, err := codereview.ParseDirectionPolicy(json.RawMessage(tc.raw))
		if err != nil || got != tc.want {
			t.Fatalf("ParseDirectionPolicy(%s) = (%q, %v), want %q", tc.raw, got, err, tc.want)
		}
	}
	for _, bad := range []string{`null`, `123`, `"always"`, `{"policy":"off"}`} {
		if got, err := codereview.ParseDirectionPolicy(json.RawMessage(bad)); err == nil {
			t.Fatalf("ParseDirectionPolicy(%s) unexpectedly succeeded: %q", bad, got)
		}
	}

	req := httptest.NewRequest(http.MethodPut, "/policy", strings.NewReader(`{"auto_review_policy":"before_leader"}`))
	decoded, err := codereview.DecodeDirectionPolicyRequest(req)
	if err != nil || decoded.AutoReviewPolicy != assistantwire.AutoReviewPolicyBeforeLeader {
		t.Fatalf("DecodeDirectionPolicyRequest valid = (%+v, %v)", decoded, err)
	}
	for _, bad := range []string{`{"auto_review_policy":"off","extra":1}`, `{"auto_review_policy":"bad"}`, `{"auto_review_policy":"off"}{}`} {
		r := httptest.NewRequest(http.MethodPut, "/policy", strings.NewReader(bad))
		if got, err := codereview.DecodeDirectionPolicyRequest(r); err == nil {
			t.Fatalf("DecodeDirectionPolicyRequest(%s) unexpectedly succeeded: %+v", bad, got)
		}
	}
}

func TestRejectWorkerReviewSkip(t *testing.T) {
	for _, okBody := range []string{``, `{"kind":"done","summary":"finished"}`, `{bad json`} {
		if err := codereview.RejectWorkerReviewSkip(json.RawMessage(okBody)); err != nil {
			t.Fatalf("unexpected rejection for %q: %v", okBody, err)
		}
	}
	for _, badBody := range []string{
		`{"kind":"done","skip_review":true}`,
		`{"kind":"done","skip_auto_review":false}`,
		`{"kind":"done","auto_review_policy":"off"}`,
		`{"kind":"done","disable_auto_review":true}`,
	} {
		if err := codereview.RejectWorkerReviewSkip(json.RawMessage(badBody)); err == nil {
			t.Fatalf("expected rejection for %s", badBody)
		}
	}
}

func TestIsActivelyRunningGuardAndFormatters(t *testing.T) {
	start := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	deadline := start.Add(30 * time.Minute)
	now := start.Add(5 * time.Minute)

	// Zero StartedAt fixture MUST fail open (protects TestInternalAcceptedReviewDisposition).
	if codereview.IsActivelyRunning("running", time.Time{}, time.Time{}, now, 30*time.Minute) {
		t.Fatalf("zero StartedAt must fail open")
	}
	// Expired deadline MUST fail open.
	if codereview.IsActivelyRunning("running", start, deadline, deadline.Add(time.Second), 30*time.Minute) {
		t.Fatalf("expired review must fail open")
	}
	// Active within deadline MUST refuse AI leader accept.
	if !codereview.IsActivelyRunning("running", start, deadline, now, 30*time.Minute) {
		t.Fatalf("active review should report running")
	}
	in := assistantwire.AutoReviewViewInput{
		TodoID:     wireids.TodoID("t1"),
		RunState:   assistantwire.AutoReviewRunStateRunning,
		Launcher:   "codex",
		Model:      "gpt-5",
		StartedAt:  start,
		DeadlineAt: deadline,
		Now:        now,
	}
	if err := codereview.RunningAcceptRefusal(in, 30*time.Minute); err == nil || !strings.Contains(err.Error(), "codex (gpt-5)") {
		t.Fatalf("RunningAcceptRefusal = %v", err)
	}
	if s := codereview.FormatTodoLineSuffix(in, 30*time.Minute); !strings.Contains(s, "auto_review_running") || !strings.Contains(s, "codex (gpt-5)") {
		t.Fatalf("FormatTodoLineSuffix(running) = %q", s)
	}
	if s := codereview.FormatTodoGetSection(in, time.UTC, 30*time.Minute); !strings.Contains(s, "auto_review_running: true") {
		t.Fatalf("FormatTodoGetSection(running) = %q", s)
	}
	if s := codereview.FormatReportDoneSuffix(in, 30*time.Minute); !strings.Contains(s, "auto_review_running") {
		t.Fatalf("FormatReportDoneSuffix(running) = %q", s)
	}

	doneIn := assistantwire.AutoReviewViewInput{
		TodoID:      wireids.TodoID("t1"),
		RunState:    assistantwire.AutoReviewRunStateBlocking,
		Outcome:     assistantwire.AutoReviewOutcomeReworkCapReached,
		Launcher:    "codex",
		Model:       "gpt-5",
		Count:       3,
		Blocking:    1,
		ReworkRound: 2,
		Turns:       8,
		ToolCalls:   14,
	}
	if s := codereview.FormatTodoLineSuffix(doneIn, 30*time.Minute); !strings.Contains(s, "rework_cap_reached") || !strings.Contains(s, "rework_round 2") {
		t.Fatalf("FormatTodoLineSuffix(done) = %q", s)
	}
	if s := codereview.FormatTodoGetSection(doneIn, time.UTC, 30*time.Minute); !strings.Contains(s, "outcome=rework_cap_reached") || !strings.Contains(s, "turns=8 tool_calls=14") {
		t.Fatalf("FormatTodoGetSection(done) = %q", s)
	}

	// Failed and same-model warnings surface clearly in both line suffix and todo_get section.
	failedSame := assistantwire.AutoReviewViewInput{
		TodoID:           wireids.TodoID("t2"),
		RunState:         assistantwire.AutoReviewRunStateFailed,
		Outcome:          assistantwire.AutoReviewOutcomeTimedOut,
		Launcher:         "claude",
		Model:            "claude-opus-5-5",
		WorkerLauncher:   "claude",
		WorkerModel:      "claude-opus-5-5",
		SameModelWarning: true,
		FailureText:      codereview.WhyTimeout,
	}
	if s := codereview.FormatTodoLineSuffix(failedSame, 30*time.Minute); !strings.Contains(s, "[review_failed]") || !strings.Contains(s, "[same_model_review]") {
		t.Fatalf("FormatTodoLineSuffix(failed+same) = %q", s)
	}
	if s := codereview.FormatTodoGetSection(failedSame, time.UTC, 30*time.Minute); !strings.Contains(s, `warning="independent automatic review failed; do NOT treat as passed or self-merge"`) ||
		!strings.Contains(s, "same_model_warning=true") || !strings.Contains(s, "claude (claude-opus-5-5)") {
		t.Fatalf("FormatTodoGetSection(failed+same) = %q", s)
	}

	// Running with same-model warning also flags [same_model_review] and same_model_warning=true.
	runningSame := in
	runningSame.WorkerLauncher = "codex"
	runningSame.WorkerModel = "gpt-5"
	runningSame.SameModelWarning = true
	if s := codereview.FormatTodoLineSuffix(runningSame, 30*time.Minute); !strings.Contains(s, "[same_model_review]") || strings.Contains(s, "[review_failed]") {
		t.Fatalf("FormatTodoLineSuffix(running+same) = %q", s)
	}
	if s := codereview.FormatTodoGetSection(runningSame, time.UTC, 30*time.Minute); !strings.Contains(s, "same_model_warning=true") || !strings.Contains(s, "codex (gpt-5)") {
		t.Fatalf("FormatTodoGetSection(running+same) = %q", s)
	}

	// Clean without SameModelWarning emits neither warning.
	clean := assistantwire.AutoReviewViewInput{TodoID: wireids.TodoID("t3"), RunState: assistantwire.AutoReviewRunStateClean, Outcome: assistantwire.AutoReviewOutcomeClean}
	if s := codereview.FormatTodoLineSuffix(clean, 30*time.Minute); strings.Contains(s, "[review_failed]") || strings.Contains(s, "[same_model_review]") {
		t.Fatalf("FormatTodoLineSuffix(clean) leaked warning: %q", s)
	}
	if s := codereview.FormatTodoGetSection(clean, time.UTC, 30*time.Minute); strings.Contains(s, "warning=") || strings.Contains(s, "same_model_warning=") {
		t.Fatalf("FormatTodoGetSection(clean) leaked warning: %q", s)
	}
}

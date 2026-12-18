package codereview

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ResolveAutoReviewTarget resolves the automated reviewer target for #2173 using unified precedence:
//  1. Explicit review.code model binding (launcher.*, indicated by explicitReviewCode=true)
//  2. Legacy manager.json agents.review (only when r.On())
//  3. Unconfigured (strict opt-in; never falls back to agent.new or assistant)
//
// Backward compatibility: legacy agents.review.permission (when non-empty and != "plan") is preserved ONLY when
// review.code is not explicitly configured with a launcher. Whenever review.code explicitly sets a launcher (even if
// it has the same name as agents.review.launcher), permission_mode is strictly forced to "plan" and undergoes
// ValidateReadonlyReviewer before creating a worktree snapshot.
func ResolveAutoReviewTarget(reviewCode assistantwire.ModelBinding, explicitReviewCode bool, legacy assistantwire.ReviewConfig) assistantwire.AutoReviewTarget {
	rcLauncher := ""
	if cut, ok := strings.CutPrefix(strings.TrimSpace(reviewCode.Provider), "launcher."); ok {
		rcLauncher = strings.TrimSpace(cut)
	}
	rcModel := strings.TrimSpace(reviewCode.Model)
	rcEffort := strings.TrimSpace(reviewCode.Effort)

	legacyLauncher := strings.TrimSpace(legacy.Launcher)
	legacyModel := strings.TrimSpace(legacy.Model)
	legacyEffort := strings.TrimSpace(legacy.Effort)
	legacyPerm := strings.TrimSpace(legacy.Permission)

	if rcLauncher == "" && !legacy.On() {
		return assistantwire.AutoReviewTarget{}
	}

	out := assistantwire.AutoReviewTarget{
		Configured: true,
		Permission: proto.ModePlan,
	}
	if explicitReviewCode && rcLauncher != "" {
		out.FromReviewCode = true
		out.Launcher = rcLauncher
		out.Model = rcModel
		out.Effort = rcEffort
		return out
	}
	if legacy.On() {
		out.Launcher = legacyLauncher
		out.Model = legacyModel
		out.Effort = legacyEffort
		if legacyPerm != "" && legacyPerm != proto.ModePlan {
			out.Permission = legacyPerm
			out.LegacyPermission = true
		}
		return out
	}
	out.FromReviewCode = true
	out.Launcher = rcLauncher
	out.Model = rcModel
	out.Effort = rcEffort
	return out
}

// EvaluatePolicy decides whether automated code review should run for a supervised task under a direction policy.
// When policy is before_leader and no reviewer is configured, EvaluatePolicy fails open with unavailable=true so
// the task proceeds to pending_review (awaiting_leader) with an explicit unavailable reason instead of stalling.
func EvaluatePolicy(policy assistantwire.AutoReviewPolicy, configured bool) (shouldRun bool, unavailable bool, reason string) {
	switch policy {
	case assistantwire.AutoReviewPolicyOff, assistantwire.AutoReviewPolicyOnDemand:
		return false, false, ""
	case assistantwire.AutoReviewPolicyBeforeLeader:
		if configured {
			return true, false, ""
		}
		return false, true, "方向策略要求自动评审（before_leader），但未配置 review.code 评审模型（已降级交主管验收）" // i18n-ignore: supervisor prompt
	default:
		return configured, false, ""
	}
}

// DisplayDirectionPolicy renders a direction auto-review policy for settings readouts and approval cards.
func DisplayDirectionPolicy(p assistantwire.AutoReviewPolicy) string {
	if p == assistantwire.AutoReviewPolicyInherit {
		return "inherit"
	}
	return string(p)
}

// ParseDirectionPolicy decodes and validates a direction auto-review policy JSON value.
// Accepts "", "inherit" (normalized to ""), "off", "on_demand", or "before_leader".
func ParseDirectionPolicy(raw json.RawMessage) (assistantwire.AutoReviewPolicy, error) {
	var v *string
	if err := json.Unmarshal(raw, &v); err != nil || v == nil {
		return "", errors.New(`value must be a string: "inherit" (or ""), "off", "on_demand", or "before_leader"`)
	}
	s := strings.TrimSpace(*v)
	if s == "inherit" {
		return assistantwire.AutoReviewPolicyInherit, nil
	}
	p := assistantwire.AutoReviewPolicy(s)
	if !p.Valid() {
		return "", fmt.Errorf(`invalid auto_review_policy %q: must be "inherit" (or ""), "off", "on_demand", or "before_leader"`, s)
	}
	return p, nil
}

// DecodeDirectionPolicyRequest decodes and validates PUT /api/v1/assistant/directions/{id}/auto-review-policy.
func DecodeDirectionPolicyRequest(r *http.Request) (assistantwire.DirectionAutoReviewPolicyRequest, error) {
	if r == nil || r.Body == nil {
		return assistantwire.DirectionAutoReviewPolicyRequest{}, errors.New("request body is required")
	}
	var req assistantwire.DirectionAutoReviewPolicyRequest
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return assistantwire.DirectionAutoReviewPolicyRequest{}, err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return assistantwire.DirectionAutoReviewPolicyRequest{}, errors.New("unexpected trailing request body")
	}
	s := strings.TrimSpace(string(req.AutoReviewPolicy))
	if s == "inherit" {
		s = ""
	}
	req.AutoReviewPolicy = assistantwire.AutoReviewPolicy(s)
	if !req.AutoReviewPolicy.Valid() {
		return assistantwire.DirectionAutoReviewPolicyRequest{}, fmt.Errorf(`invalid auto_review_policy %q: must be "", "off", "on_demand", or "before_leader"`, s)
	}
	return req, nil
}

// RejectWorkerReviewSkip prevents workers from self-skipping or overriding automated code review in
// report_to_supervisor payloads (conflict-of-interest guard).
func RejectWorkerReviewSkip(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil // let the caller's normal argument unmarshaling report malformed JSON
	}
	for k := range fields {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "skip_review", "skip_auto_review", "auto_review_policy", "disable_auto_review":
			return fmt.Errorf("workers cannot skip or override automated code review (forbidden field %q)", k)
		}
	}
	return nil
}

// IsActivelyRunning reports whether an automatic code review is currently active and within its deadline.
// Synthetic fixtures with a zero StartedAt and expired runs fail open (return false) to prevent deadlocks.
func IsActivelyRunning(state string, startedAt, deadlineAt, now time.Time, fallbackTimeout time.Duration) bool {
	if state != string(assistantwire.AutoReviewRunStateRunning) || startedAt.IsZero() {
		return false
	}
	effectiveDeadline := effectiveReviewDeadline(startedAt, deadlineAt, fallbackTimeout)
	return now.Before(effectiveDeadline)
}

func effectiveReviewDeadline(startedAt, deadlineAt time.Time, fallbackTimeout time.Duration) time.Time {
	if !deadlineAt.IsZero() {
		return deadlineAt
	}
	if fallbackTimeout <= 0 {
		fallbackTimeout = DefaultMaxDuration
	}
	return startedAt.Add(fallbackTimeout)
}

// RunningAcceptRefusal returns a refusal error when an AI leader attempts task_review(accepted) while an
// automatic review is actively running within its deadline. Returns nil otherwise (fail-open).
func RunningAcceptRefusal(in assistantwire.AutoReviewViewInput, fallbackTimeout time.Duration) error {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if !IsActivelyRunning(string(in.RunState), in.StartedAt, in.DeadlineAt, now, fallbackTimeout) {
		return nil
	}
	deadline := effectiveReviewDeadline(in.StartedAt, in.DeadlineAt, fallbackTimeout)
	elapsed := max(0, now.Sub(in.StartedAt)).Round(time.Second)
	reviewer := cmp.Or(reviewerLabel(in.Launcher, in.Model), "reviewer")
	return fmt.Errorf(
		"cannot accept task %s while independent auto-review is still running (reviewer %s, elapsed %s, deadline %s): "+
			"wait for the review to finish (or use cancelled/rework/needs_user if you need to intervene)",
		in.TodoID, reviewer, elapsed, deadline.UTC().Format(time.RFC3339),
	)
}

// FormatTodoLineSuffix formats a concise inline auto-review summary for todo_list / todo_get header lines.
func FormatTodoLineSuffix(in assistantwire.AutoReviewViewInput, fallbackTimeout time.Duration) string {
	if in.RunState == "" {
		return ""
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	reviewer := reviewerLabel(in.Launcher, in.Model)
	if in.RunState == assistantwire.AutoReviewRunStateRunning {
		var parts []string
		if reviewer != "" {
			parts = append(parts, reviewer)
		}
		if !in.StartedAt.IsZero() {
			elapsed := max(0, now.Sub(in.StartedAt)).Round(time.Second)
			deadline := effectiveReviewDeadline(in.StartedAt, in.DeadlineAt, fallbackTimeout)
			parts = append(parts, fmt.Sprintf("elapsed %s, deadline %s", elapsed, deadline.UTC().Format(time.RFC3339)))
		}
		out := " · auto_review_running"
		if len(parts) > 0 {
			out += " (" + strings.Join(parts, ", ") + ")"
		}
		if in.SameModelWarning {
			out += " [same_model_review]"
		}
		return out
	}
	outcome := string(in.Outcome)
	if outcome == "" {
		outcome = string(in.RunState)
	}
	var parts []string
	parts = append(parts, outcome)
	if in.Count > 0 || in.Blocking > 0 {
		parts = append(parts, fmt.Sprintf("%d findings/%d blocking", in.Count, in.Blocking))
	}
	if in.ReworkRound > 0 {
		parts = append(parts, fmt.Sprintf("rework_round %d", in.ReworkRound))
	}
	out := " · auto_review " + strings.Join(parts, ", ")
	if in.RunState == assistantwire.AutoReviewRunStateFailed {
		out += " [review_failed]"
	}
	if in.SameModelWarning {
		out += " [same_model_review]"
	}
	return out
}

// FormatTodoGetSection formats multi-line auto-review details for todo_get output.
func FormatTodoGetSection(in assistantwire.AutoReviewViewInput, loc *time.Location, fallbackTimeout time.Duration) string {
	if in.RunState == "" {
		return ""
	}
	if loc == nil {
		loc = time.UTC
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	reviewer := reviewerLabel(in.Launcher, in.Model)
	var b strings.Builder
	if in.RunState == assistantwire.AutoReviewRunStateRunning {
		b.WriteString("auto_review_running: true")
		if reviewer != "" {
			fmt.Fprintf(&b, " (reviewer: %s", reviewer)
			if !in.StartedAt.IsZero() {
				elapsed := max(0, now.Sub(in.StartedAt)).Round(time.Second)
				deadline := effectiveReviewDeadline(in.StartedAt, in.DeadlineAt, fallbackTimeout)
				fmt.Fprintf(&b, ", elapsed: %s, deadline: %s", elapsed, deadline.In(loc).Format("2006-01-02 Mon 15:04"))
			}
			b.WriteString(")")
		} else if !in.StartedAt.IsZero() {
			elapsed := max(0, now.Sub(in.StartedAt)).Round(time.Second)
			deadline := effectiveReviewDeadline(in.StartedAt, in.DeadlineAt, fallbackTimeout)
			fmt.Fprintf(&b, " (elapsed: %s, deadline: %s)", elapsed, deadline.In(loc).Format("2006-01-02 Mon 15:04"))
		}
		if in.DedupJoined {
			b.WriteString(" [dedup]")
		}
		if in.SameModelWarning {
			fmt.Fprintf(&b, " same_model_warning=true (reviewer=%s matches worker=%s)", cmp.Or(reviewer, "same launcher"), cmp.Or(reviewerLabel(in.WorkerLauncher, in.WorkerModel), "worker"))
		}
		b.WriteString("\n")
		return b.String()
	}
	outcome := string(in.Outcome)
	if outcome == "" {
		outcome = string(in.RunState)
	}
	fmt.Fprintf(&b, "auto_review: state=%s outcome=%s findings=%d blocking=%d", in.RunState, outcome, in.Count, in.Blocking)
	if in.ReworkRound > 0 {
		fmt.Fprintf(&b, " rework_round=%d", in.ReworkRound)
	}
	if reviewer != "" {
		fmt.Fprintf(&b, " reviewer=%s", reviewer)
	}
	if in.Turns > 0 || in.ToolCalls > 0 {
		fmt.Fprintf(&b, " turns=%d tool_calls=%d", in.Turns, in.ToolCalls)
	}
	if in.FailureText != "" {
		fmt.Fprintf(&b, " error=%s", in.FailureText)
	}
	if in.SameModelWarning {
		fmt.Fprintf(&b, " same_model_warning=true (reviewer=%s matches worker=%s)", cmp.Or(reviewer, "same launcher"), cmp.Or(reviewerLabel(in.WorkerLauncher, in.WorkerModel), "worker"))
	}
	if in.RunState == assistantwire.AutoReviewRunStateFailed {
		b.WriteString(` warning="independent automatic review failed; do NOT treat as passed or self-merge"`)
	}
	b.WriteString("\n")
	return b.String()
}

// FormatReportDoneSuffix formats a concise suffix appended to report_to_supervisor(done) when auto-review is active.
func FormatReportDoneSuffix(in assistantwire.AutoReviewViewInput, fallbackTimeout time.Duration) string {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if !IsActivelyRunning(string(in.RunState), in.StartedAt, in.DeadlineAt, now, fallbackTimeout) {
		return ""
	}
	deadline := effectiveReviewDeadline(in.StartedAt, in.DeadlineAt, fallbackTimeout)
	elapsed := max(0, now.Sub(in.StartedAt)).Round(time.Second)
	reviewer := cmp.Or(reviewerLabel(in.Launcher, in.Model), "reviewer")
	return fmt.Sprintf(" Note: independent auto_review_running (%s, elapsed %s, deadline %s); your done report is held until the review finishes.",
		reviewer, elapsed, deadline.UTC().Format(time.RFC3339))
}

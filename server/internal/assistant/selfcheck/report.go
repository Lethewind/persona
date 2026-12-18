package selfcheck

import (
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// BotRuleCandidate represents one verified bot-channel group target that repeated manual approvals.
type BotRuleCandidate struct {
	channel  string
	target   string
	scenario string
	count    int
}

// NewBotRuleCandidate constructs an encapsulated bot standing-rule recommendation candidate.
func NewBotRuleCandidate(channel, target, scenario string, count int) BotRuleCandidate {
	return BotRuleCandidate{channel: channel, target: target, scenario: scenario, count: count}
}

// Target returns the verified group chat identifier.
func (c BotRuleCandidate) Target() string { return c.target }

// Scenario returns the outbound scenario name.
func (c BotRuleCandidate) Scenario() string { return c.scenario }

// Count returns the manual approval count in the window.
func (c BotRuleCandidate) Count() int { return c.count }

// Channel returns the outbound connector channel name.
func (c BotRuleCandidate) Channel() string { return c.channel }

// WorkerInterval is one bounded active-worker interval [start, end) for sweep-line concurrency calculation.
type WorkerInterval struct {
	start time.Time
	end   time.Time
}

// NewWorkerInterval constructs an encapsulated [start, end) worker interval.
func NewWorkerInterval(start, end time.Time) WorkerInterval {
	return WorkerInterval{start: start, end: end}
}

// ApprovalKind maps an interaction kind constant onto SelfCheckApprovalKind.
func ApprovalKind(kind string) assistantwire.SelfCheckApprovalKind {
	switch kind {
	case proto.IxQuestion:
		return assistantwire.SelfCheckApprovalQuestion
	case proto.IxPermission:
		return assistantwire.SelfCheckApprovalPermission
	case proto.IxPlan:
		return assistantwire.SelfCheckApprovalPlan
	default:
		return assistantwire.SelfCheckApprovalOther
	}
}

// ScenarioLabel localizes known outbound scenarios for self-check recommendations.
func ScenarioLabel(lang i18n.Lang, scenario string) string {
	switch scenario {
	case "assistant_message", "inbox_reply":
		return i18n.T(lang, "assistant-outbound."+scenario)
	default:
		return scenario
	}
}

// FinalizeCategories computes AutoRate, sorts intervention categories deterministically,
// and populates TopManualApprovals up to TopLimit.
func FinalizeCategories(rep *assistantwire.SelfCheckReport, byCat []assistantwire.SelfCheckCategoryCount) {
	if total := rep.Interventions.Manual + rep.Interventions.AutoAuthorized; total > 0 {
		rep.Interventions.AutoRate = float64(rep.Interventions.AutoAuthorized) / float64(total)
	}
	slices.SortFunc(byCat, func(a, b assistantwire.SelfCheckCategoryCount) int {
		return cmp.Or(b.Manual-a.Manual, b.AutoAuthorized-a.AutoAuthorized, strings.Compare(a.Category, b.Category))
	})
	rep.Interventions.ByCategory = byCat
	for _, cat := range byCat {
		if cat.Manual <= 0 {
			continue
		}
		rep.Hotspots.TopManualApprovals = append(rep.Hotspots.TopManualApprovals, cat)
		if len(rep.Hotspots.TopManualApprovals) >= TopLimit {
			break
		}
	}
}

// PurposeFailureMoreSevere orders tripped circuits ahead of closed high-rate failures,
// breaking ties by failure rate, failure count, and purpose name.
func PurposeFailureMoreSevere(a, b assistantwire.SelfCheckPurposeFailure) bool {
	aTripped := a.CircuitState == assistantwire.PurposeCircuitOpen || a.CircuitState == assistantwire.PurposeCircuitHalfOpen
	bTripped := b.CircuitState == assistantwire.PurposeCircuitOpen || b.CircuitState == assistantwire.PurposeCircuitHalfOpen
	if aTripped != bTripped {
		return aTripped
	}
	if a.FailureRate != b.FailureRate {
		return a.FailureRate > b.FailureRate
	}
	if a.Failures != b.Failures {
		return a.Failures > b.Failures
	}
	return a.Purpose < b.Purpose
}

// BuildRecommendations constructs the deterministic Q3 recommendations for rep.
// Observational instruction bloat recommendations are appended after healthy_day / keep_manual_boundary
// so they never suppress healthy_day or flip SelfCheckReport.Actionable().
func BuildRecommendations(
	lang i18n.Lang,
	rep *assistantwire.SelfCheckReport,
	botCandidates []BotRuleCandidate,
	autoReviewBlocked int,
	autoReviewMode string,
	circuitMinSamples, circuitFailNum, circuitFailDen int64,
) []assistantwire.SelfCheckRecommendation {
	var recs []assistantwire.SelfCheckRecommendation

	// 1. Verified bot-channel group standing authorization candidates (never send-as-user or 1:1 DM).
	for _, cand := range botCandidates {
		recs = append(recs, assistantwire.SelfCheckRecommendation{
			Code:     assistantwire.SelfCheckRecStandingAuthBot,
			Target:   cand.target,
			Scenario: cand.scenario,
			Count:    cand.count,
			Message: i18n.T(lang, "assistant-self_check.rec_standing_auth_bot", i18n.Args{
				"channel":  cand.channel,
				"target":   cand.target,
				"scenario": ScenarioLabel(lang, cand.scenario),
				"count":    cand.count,
				"hours":    rep.WindowHours,
			}),
		})
	}

	// 2. Tripped or high-error-rate background model purposes.
	modelRecs := 0
	for _, fp := range rep.Hotspots.FailingPurposes {
		if modelRecs >= RecMaxPerBucket {
			break
		}
		tripped := fp.CircuitState == assistantwire.PurposeCircuitOpen || fp.CircuitState == assistantwire.PurposeCircuitHalfOpen
		highRate := fp.Calls >= circuitMinSamples && fp.Failures*circuitFailDen > fp.Calls*circuitFailNum
		if !tripped && !highRate {
			continue
		}
		rateText := Percent(fp.FailureRate)
		var msg string
		if fp.ActiveFallback != "" {
			msg = i18n.T(lang, "assistant-self_check.rec_model_purpose_fallback_active", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls, "rate": rateText, "fallback": fp.ActiveFallback,
			})
		} else {
			msg = i18n.T(lang, "assistant-self_check.rec_model_purpose_high_error", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls, "rate": rateText,
			})
		}
		recs = append(recs, assistantwire.SelfCheckRecommendation{
			Code:    assistantwire.SelfCheckRecModelFallback,
			Target:  fp.Purpose,
			Count:   int(fp.Failures),
			Message: msg,
		})
		modelRecs++
	}

	// 3. Repeated non-decision platform cards (card ledger bugs).
	if !rep.Interventions.CardsUnknown && rep.Interventions.CardBugs >= 2 && rep.Interventions.TopCardBug != "" {
		recs = append(recs, assistantwire.SelfCheckRecommendation{
			Code:   assistantwire.SelfCheckRecCardLedgerBugs,
			Target: rep.Interventions.TopCardBug,
			Count:  rep.Interventions.CardBugs,
			Message: i18n.T(lang, "assistant-self_check.rec_card_ledger_bugs", i18n.Args{
				"count": rep.Interventions.CardBugs, "source": rep.Interventions.TopCardBug, "top_count": rep.Interventions.TopCardBugN,
			}),
		})
	}

	// 4. Stalled task backlog (parked / needs_user).
	if st := rep.Hotspots.StalledTasks; !st.Unknown && (st.Total >= 3 || st.NeedsUser >= 2) {
		recs = append(recs, assistantwire.SelfCheckRecommendation{
			Code:  assistantwire.SelfCheckRecStalledBacklog,
			Count: st.Total,
			Message: i18n.T(lang, "assistant-self_check.rec_stalled_tasks", i18n.Args{
				"total": st.Total, "parked": st.Parked, "needs_user": st.NeedsUser,
			}),
		})
	}

	// 4b. Hidden independent reviews fast-failed due to permission blocking / auto-mode degradation.
	if autoReviewBlocked > 0 && autoReviewMode != "" {
		recs = append(recs, assistantwire.SelfCheckRecommendation{
			Code:   assistantwire.SelfCheckRecAutoReviewBlocked,
			Target: "agents.review.permission",
			Count:  autoReviewBlocked,
			Message: i18n.T(lang, "assistant-self_check.rec_auto_review_blocked", i18n.Args{
				"count": autoReviewBlocked, "mode": autoReviewMode, "hours": rep.WindowHours,
			}),
		})
	}

	// 5. Healthy zero-intervention day OR explicit owner-boundary manual confirmation reminder.
	if len(recs) == 0 {
		switch {
		case !rep.Interventions.Unknown && !rep.Interventions.CardsUnknown && !rep.Hotspots.StalledTasks.Unknown &&
			rep.Interventions.Manual == 0 && len(rep.Hotspots.FailingPurposes) == 0 &&
			rep.Hotspots.StalledTasks.Total == 0 && rep.Interventions.CardBugs == 0:
			recs = append(recs, assistantwire.SelfCheckRecommendation{
				Code: assistantwire.SelfCheckRecHealthyDay,
				Message: i18n.T(lang, "assistant-self_check.rec_healthy_day", i18n.Args{
					"hours": rep.WindowHours,
				}),
			})
		case !rep.Interventions.Unknown && rep.Interventions.Manual > 0:
			recs = append(recs, assistantwire.SelfCheckRecommendation{
				Code:  assistantwire.SelfCheckRecKeepManualBoundary,
				Count: rep.Interventions.Manual,
				Message: i18n.T(lang, "assistant-self_check.rec_keep_manual_boundary", i18n.Args{
					"count": rep.Interventions.Manual,
				}),
			})
		}
	}

	// 6. Observational instruction / notes bloat advisory (never suppresses healthy_day or flips Actionable()).
	recs = AppendBloatRecommendation(lang, recs, rep.InstructionBloat)
	// 7. Observational outcome-driven autopull advisory (never suppresses healthy_day or flips Actionable()).
	recs = AppendAutopullRecommendations(lang, recs, rep.AutopullStatus, rep.Until)
	return recs
}

// AppendAutopullRecommendations appends at most one low-noise, outcome-driven recommendation when
// autopull is enabled but inactive due to policy/supervision, or active and blocked by a non-expired quota limit.
// It never suppresses healthy_day / keep_manual_boundary and never alters SelfCheckReport.Actionable().
func AppendAutopullRecommendations(
	lang i18n.Lang,
	recs []assistantwire.SelfCheckRecommendation,
	st *assistantwire.SelfCheckAutopullStatus,
	until time.Time,
) []assistantwire.SelfCheckRecommendation {
	if st == nil {
		return recs
	}
	if st.Enabled && !st.Active {
		policy := strings.TrimSpace(st.OrchestrationPolicy)
		if policy != "autonomous" {
			return append(recs, assistantwire.SelfCheckRecommendation{
				Code:   assistantwire.SelfCheckRecAutopullInactive,
				Target: "assistant.orchestration_policy",
				Message: i18n.T(lang, "assistant-self_check.rec_autopull_inactive_policy", i18n.Args{
					"policy": cmp.Or(policy, "guided"),
				}),
			})
		}
		mode := strings.TrimSpace(st.SupervisionMode)
		if mode != "all" && mode != "outcomes" {
			return append(recs, assistantwire.SelfCheckRecommendation{
				Code:   assistantwire.SelfCheckRecAutopullInactive,
				Target: "assistant.auto_supervision_mode",
				Message: i18n.T(lang, "assistant-self_check.rec_autopull_inactive_supervision", i18n.Args{
					"mode": cmp.Or(mode, "off"),
				}),
			})
		}
		return recs
	}
	if !st.Active {
		return recs
	}
	if st.LastSweepOutcome != assistantwire.SelfCheckAutopullQuotaLimit &&
		!(st.LastSweepOutcome == assistantwire.SelfCheckAutopullNotYetSwept && st.QuotaLimitDetail != nil) {
		return recs
	}
	d := st.QuotaLimitDetail
	if d == nil && (!st.LastSweepAt.IsZero() || len(st.Directions) > 0) && !st.Unknown {
		return recs
	}
	if d != nil && !d.ResetAt.IsZero() && !until.IsZero() && !d.ResetAt.After(until) {
		return recs
	}
	var target string
	if d != nil {
		launcher, model := strings.TrimSpace(d.Launcher), strings.TrimSpace(d.Model)
		if launcher != "" && model != "" {
			target = launcher + "/" + model
		} else {
			target = cmp.Or(launcher, model)
		}
	}
	var msg string
	switch {
	case target != "" && d != nil && !d.ResetAt.IsZero():
		msg = i18n.T(lang, "assistant-self_check.rec_autopull_quota_limit_detail", i18n.Args{
			"target":   target,
			"reset_at": d.ResetAt.UTC().Format(time.RFC3339),
		})
	case target != "":
		msg = i18n.T(lang, "assistant-self_check.rec_autopull_quota_limit_target", i18n.Args{
			"target": target,
		})
	default:
		msg = i18n.T(lang, "assistant-self_check.rec_autopull_quota_limit")
	}
	return append(recs, assistantwire.SelfCheckRecommendation{
		Code:    assistantwire.SelfCheckRecAutopullQuotaLimit,
		Target:  target,
		Message: msg,
	})
}

// AppendBloatRecommendation appends at most one localized SelfCheckRecInstructionBloat recommendation
// listing up to Top 3 bloated items when WarnCount > 0 or CriticalCount > 0.
func AppendBloatRecommendation(
	lang i18n.Lang,
	recs []assistantwire.SelfCheckRecommendation,
	bloat *assistantwire.SelfCheckInstructionBloat,
) []assistantwire.SelfCheckRecommendation {
	if bloat == nil || (bloat.WarnCount == 0 && bloat.CriticalCount == 0) {
		return recs
	}
	var top []assistantwire.SelfCheckBloatItem
	for _, it := range bloat.Items {
		if it.Severity != assistantwire.SelfCheckBloatCritical && it.Severity != assistantwire.SelfCheckBloatWarn {
			continue
		}
		top = append(top, it)
		if len(top) >= BloatTopRecLimit {
			break
		}
	}
	if len(top) == 0 {
		return recs
	}
	sep := i18n.T(lang, "assistant-self_check.list_sep")
	formatted := make([]string, 0, len(top))
	for _, it := range top {
		kib := strconv.FormatFloat(float64(it.Bytes)/1024.0, 'f', 1, 64)
		if it.Lines > 0 {
			formatted = append(formatted, i18n.T(lang, "assistant-self_check.bloat_item", i18n.Args{
				"target": it.Target, "kib": kib, "lines": it.Lines,
			}))
		} else {
			formatted = append(formatted, i18n.T(lang, "assistant-self_check.bloat_item_bytes_only", i18n.Args{
				"target": it.Target, "kib": kib,
			}))
		}
	}
	totalBloated := bloat.WarnCount + bloat.CriticalCount
	return append(recs, assistantwire.SelfCheckRecommendation{
		Code:   assistantwire.SelfCheckRecInstructionBloat,
		Target: top[0].Target,
		Count:  totalBloated,
		Message: i18n.T(lang, "assistant-self_check.rec_instruction_bloat", i18n.Args{
			"count": totalBloated,
			"items": strings.Join(formatted, sep),
		}),
	})
}

// CircuitLabel localizes a background model purpose circuit state.
func CircuitLabel(lang i18n.Lang, state assistantwire.PurposeCircuitState) string {
	switch state {
	case assistantwire.PurposeCircuitOpen:
		return i18n.T(lang, "assistant-self_check.circuit_open")
	case assistantwire.PurposeCircuitHalfOpen:
		return i18n.T(lang, "assistant-self_check.circuit_half_open")
	default:
		return i18n.T(lang, "assistant-self_check.circuit_closed")
	}
}

func categoryLabel(lang i18n.Lang, c assistantwire.SelfCheckCategoryCount, kindLabel func(i18n.Lang, string) string) string {
	if c.Category == string(c.Kind) && c.Kind != "" && c.Kind != assistantwire.SelfCheckApprovalOther && kindLabel != nil {
		return kindLabel(lang, string(c.Kind))
	}
	return c.Category
}

func formatCategories(lang i18n.Lang, categories []assistantwire.SelfCheckCategoryCount, kindLabel func(i18n.Lang, string) string) string {
	var parts []string
	for _, c := range categories {
		if c.Manual <= 0 {
			continue
		}
		parts = append(parts, i18n.T(lang, "assistant-self_check.category_item", i18n.Args{
			"category": categoryLabel(lang, c, kindLabel), "count": c.Manual,
		}))
		if len(parts) >= 3 {
			break
		}
	}
	return strings.Join(parts, i18n.T(lang, "assistant-self_check.list_sep"))
}

// RenderEfficiencyLine renders one concise localized output-efficiency summary line when throughput
// efficiency data is present, known, and non-zero; returns "" otherwise.
func RenderEfficiencyLine(lang i18n.Lang, tp *assistantwire.SelfCheckThroughput) string {
	if tp == nil || !HasEfficiencyDisplay(tp.Efficiency) {
		return ""
	}
	eff := tp.Efficiency
	var parts []string
	if eff.TodosCompleted24h > 0 || eff.TodosCompleted7d > 0 ||
		eff.UniquePRDeliverables24h > 0 || eff.UniquePRDeliverables7d > 0 ||
		eff.PRDeliverables24h > 0 || eff.PRDeliverables7d > 0 {
		if eff.UniquePRDeliverables24h == 0 && eff.UniquePRDeliverables7d == 0 && (eff.PRDeliverables24h > 0 || eff.PRDeliverables7d > 0) {
			parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_todos", i18n.Args{
				"todos_24h": eff.TodosCompleted24h,
				"prs_24h":   eff.PRDeliverables24h,
				"todos_7d":  eff.TodosCompleted7d,
				"prs_7d":    eff.PRDeliverables7d,
			}))
		} else {
			parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_todos_unique_prs", i18n.Args{
				"todos_24h": eff.TodosCompleted24h,
				"prs_24h":   eff.UniquePRDeliverables24h,
				"todos_7d":  eff.TodosCompleted7d,
				"prs_7d":    eff.UniquePRDeliverables7d,
			}))
		}
	}
	if eff.TokensPerCompletedTodo7d > 0 {
		parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_tokens", i18n.Args{
			"tokens": FormatCompactTokens(eff.TokensPerCompletedTodo7d),
		}))
	}
	reviewDecided := eff.AutoReviewClean7d + eff.AutoReviewBlocking7d
	switch {
	case reviewDecided > 0 && eff.AutoReviewFailed7d > 0 && eff.AutoReviewEffectivePassRate7d != nil:
		parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_autoreview_failed_effective", i18n.Args{
			"clean":          eff.AutoReviewClean7d,
			"blocking":       eff.AutoReviewBlocking7d,
			"failed":         eff.AutoReviewFailed7d,
			"rate":           Percent(eff.AutoReviewCleanRate7d),
			"effective_rate": Percent(*eff.AutoReviewEffectivePassRate7d),
		}))
	case reviewDecided > 0 && eff.AutoReviewFailed7d > 0:
		parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_autoreview_failed", i18n.Args{
			"clean":    eff.AutoReviewClean7d,
			"blocking": eff.AutoReviewBlocking7d,
			"failed":   eff.AutoReviewFailed7d,
			"rate":     Percent(eff.AutoReviewCleanRate7d),
		}))
	case reviewDecided > 0:
		parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_autoreview", i18n.Args{
			"clean":    eff.AutoReviewClean7d,
			"blocking": eff.AutoReviewBlocking7d,
			"rate":     Percent(eff.AutoReviewCleanRate7d),
		}))
	case eff.AutoReviewFailed7d > 0 && eff.AutoReviewEffectivePassRate7d != nil:
		parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_autoreview_only_failed_effective", i18n.Args{
			"failed":         eff.AutoReviewFailed7d,
			"effective_rate": Percent(*eff.AutoReviewEffectivePassRate7d),
		}))
	case eff.AutoReviewFailed7d > 0:
		parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_autoreview_only_failed", i18n.Args{
			"failed": eff.AutoReviewFailed7d,
		}))
	}
	if eff.AutoReviewCoverage7d != nil {
		parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_autoreview_coverage", i18n.Args{
			"coverage": Percent(*eff.AutoReviewCoverage7d),
		}))
	}
	if len(parts) == 0 {
		return ""
	}
	return i18n.T(lang, "assistant-self_check.efficiency_line", i18n.Args{
		"parts": strings.Join(parts, " · "),
	})
}

// RenderLines renders the localized summary lines for rep (Q1, Q2, optional efficiency line, and Q3).
func RenderLines(lang i18n.Lang, rep assistantwire.SelfCheckReport, kindLabel func(i18n.Lang, string) string) []string {
	lines := []string{
		i18n.T(lang, "assistant-self_check.heading", i18n.Args{"hours": rep.WindowHours}),
	}

	// Q1: human interventions
	switch {
	case rep.Interventions.Unknown:
		lines = append(lines, i18n.T(lang, "assistant-self_check.q1_unknown"))
	case rep.Interventions.Manual == 0:
		lines = append(lines, i18n.T(lang, "assistant-self_check.q1_summary_none", i18n.Args{
			"auto": rep.Interventions.AutoAuthorized,
		}))
	default:
		cats := formatCategories(lang, rep.Interventions.ByCategory, kindLabel)
		if cats == "" {
			lines = append(lines, i18n.T(lang, "assistant-self_check.q1_summary_plain", i18n.Args{
				"manual": rep.Interventions.Manual, "auto": rep.Interventions.AutoAuthorized,
			}))
		} else {
			lines = append(lines, i18n.T(lang, "assistant-self_check.q1_summary", i18n.Args{
				"manual": rep.Interventions.Manual, "auto": rep.Interventions.AutoAuthorized, "categories": cats,
			}))
		}
	}
	if rep.Interventions.CardsUnknown {
		lines = append(lines, i18n.T(lang, "assistant-self_check.q1_cards_unknown"))
	} else if rep.Interventions.CardsPushed > 0 || rep.Interventions.CardsHeld > 0 || rep.Interventions.CardBugs > 0 {
		lines = append(lines, i18n.T(lang, "assistant-self_check.q1_cards", i18n.Args{
			"pushed": rep.Interventions.CardsPushed, "held": rep.Interventions.CardsHeld, "bugs": rep.Interventions.CardBugs,
		}))
	}

	// Q2: top repeated approvals, failing background models, stalled tasks
	hasHotspot := false
	if len(rep.Hotspots.TopManualApprovals) > 0 {
		top := rep.Hotspots.TopManualApprovals[0]
		lines = append(lines, i18n.T(lang, "assistant-self_check.q2_top_approval", i18n.Args{
			"category": categoryLabel(lang, top, kindLabel), "count": top.Manual,
		}))
		hasHotspot = true
	}
	if len(rep.Hotspots.FailingPurposes) > 0 {
		fp := rep.Hotspots.FailingPurposes[0]
		stateText := CircuitLabel(lang, fp.CircuitState)
		if fp.ActiveFallback != "" {
			lines = append(lines, i18n.T(lang, "assistant-self_check.q2_top_purpose_fallback", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls,
				"rate": Percent(fp.FailureRate), "state": stateText, "fallback": fp.ActiveFallback,
			}))
		} else {
			lines = append(lines, i18n.T(lang, "assistant-self_check.q2_top_purpose", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls,
				"rate": Percent(fp.FailureRate), "state": stateText,
			}))
		}
		hasHotspot = true
	}
	if rep.Hotspots.StalledTasks.Unknown {
		lines = append(lines, i18n.T(lang, "assistant-self_check.q2_stalled_unknown"))
		hasHotspot = true
	} else if st := rep.Hotspots.StalledTasks; st.Total > 0 {
		lines = append(lines, i18n.T(lang, "assistant-self_check.q2_stalled", i18n.Args{
			"total": st.Total, "parked": st.Parked, "needs_user": st.NeedsUser,
		}))
		hasHotspot = true
	}
	if !hasHotspot {
		lines = append(lines, i18n.T(lang, "assistant-self_check.q2_none"))
	}

	// Observational output & token efficiency summary line when present and non-zero.
	if effLine := RenderEfficiencyLine(lang, rep.Throughput); effLine != "" {
		lines = append(lines, effLine)
	}

	// Q3: concrete recommendations
	for _, rec := range rep.Recommendations {
		lines = append(lines, rec.Message)
	}
	return lines
}

// PeakConcurrentIntervals computes the exact maximum number of overlapping intervals clipped to [winStart, winEnd]
// in O(N log N) time using a sweep line. End points (-1) are ordered before start points (+1) at equal timestamps
// so touching half-open intervals [t0, t1) and [t1, t2) never overcount peak concurrency.
func PeakConcurrentIntervals(intervals []WorkerInterval, winStart, winEnd time.Time) int {
	if !winStart.Before(winEnd) || len(intervals) == 0 {
		return 0
	}
	type sweepPoint struct {
		at    time.Time
		delta int
	}
	pts := make([]sweepPoint, 0, len(intervals)*2)
	for _, iv := range intervals {
		s, e := iv.start, iv.end
		if s.Before(winStart) {
			s = winStart
		}
		if e.After(winEnd) {
			e = winEnd
		}
		if !s.Before(e) {
			continue
		}
		pts = append(pts, sweepPoint{at: s, delta: 1}, sweepPoint{at: e, delta: -1})
	}
	if len(pts) == 0 {
		return 0
	}
	slices.SortFunc(pts, func(a, b sweepPoint) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return cmp.Compare(a.delta, b.delta)
	})
	cur, peak := 0, 0
	for _, p := range pts {
		cur += p.delta
		if cur > peak {
			peak = cur
		}
	}
	return peak
}

// FinalizeDayNightSplit fills NightTurnRatio and NightTokenRatio safely with zero-denominator protection.
func FinalizeDayNightSplit(s *assistantwire.SelfCheckDayNightSplit) {
	s.NightTurnRatio = FiniteRatio(s.NightTurns, s.DayTurns+s.NightTurns)
	s.NightTokenRatio = FiniteRatio(s.NightTokens, s.DayTokens+s.NightTokens)
}

// NormalizeMachineID trims id and replaces blank values with "unknown".
func NormalizeMachineID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "unknown"
	}
	return id
}

// NormalizeEngine trims and lowercases an agent engine name, returning "unknown" when blank.
func NormalizeEngine(agent string) string {
	engine := strings.ToLower(strings.TrimSpace(agent))
	if engine == "" {
		return "unknown"
	}
	return engine
}

// InclusiveUntil subtracts 1µs from until while staying >= since for inclusive Postgres <= bounds.
func InclusiveUntil(since, until time.Time) time.Time {
	inclusive := until.Add(-time.Microsecond)
	if inclusive.Before(since) {
		return since
	}
	return inclusive
}

// WorkEventInt extracts a non-negative integer count from a session_work_events detail map.
func WorkEventInt(detail map[string]any, key string) int {
	if detail == nil {
		return 0
	}
	switch v := detail[key].(type) {
	case int:
		return max(v, 0)
	case int64:
		return max(int(v), 0)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return 0
		}
		return int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil && n > 0 {
			return int(n)
		}
	}
	return 0
}

// FiniteRatio returns num/den as a finite float64, strictly 0 when den <= 0 or num <= 0.
func FiniteRatio(num, den int64) float64 {
	if den <= 0 || num <= 0 {
		return 0
	}
	r := float64(num) / float64(den)
	if math.IsNaN(r) || math.IsInf(r, 0) {
		return 0
	}
	return r
}

// FiniteRatePer1k returns num*1000/den as a finite float64, strictly 0 when den <= 0 or num <= 0.
func FiniteRatePer1k(num int, den int64) float64 {
	if den <= 0 || num <= 0 {
		return 0
	}
	r := float64(num) * 1000.0 / float64(den)
	if math.IsNaN(r) || math.IsInf(r, 0) {
		return 0
	}
	return r
}

// Percent formats ratio r in [0,1] as a concise percentage string (e.g. "25%", "66.7%").
func Percent(r float64) string {
	return strings.TrimSuffix(strings.TrimSuffix(strconv.FormatFloat(r*100, 'f', 1, 64), "0"), ".") + "%"
}

package analogy

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
)

// HealthReport is the lock-free, read-only, zero-disk-write shadow health report
// emitted by `enkeep-memory stancev2-report -state DIR -days 7 -json`.
type HealthReport struct {
	// Meta & Coverage
	WindowDays       int    `json:"window_days"`
	WindowStartDay   string `json:"window_start_day"`
	WindowEndDay     string `json:"window_end_day"`
	ActiveDays       int    `json:"active_days"`
	UnitsScanned     int    `json:"units_scanned"`
	UnitsAttempted   int    `json:"units_attempted"`
	UnitsSkippedMeta int    `json:"units_skipped_meta"`
	UnitsYieldedRSS  int    `json:"units_yielded_rss"`

	// Exchange Pairs & Dual-Track Gate
	ExchangeEventsTotal          int     `json:"exchange_events_total"`
	ExchangeHitRate              float64 `json:"exchange_hit_rate"`
	ShortRebuttal2To3Accepted    int     `json:"short_rebuttal_2to3_accepted"`
	DualTrackOtherSpeakerBlocked int     `json:"dual_track_other_speaker_blocked"`
	AIRuleBlocked                int     `json:"ai_rule_blocked"`
	OwnerAttributionAuditErrors  int     `json:"owner_attribution_audit_errors"`

	// Decoupled Linker & Evolution
	LinkerTotal                int     `json:"linker_total"`
	LinkerUnlinkedRate         float64 `json:"linker_unlinked_rate"`
	ContestedRate              float64 `json:"contested_rate"`
	ArchivedContestedCount     int     `json:"archived_contested_count"`
	SilentSupersedeCount       int     `json:"silent_supersede_count"`
	ExploringPromotedHeldCount int     `json:"exploring_promoted_held_count"`
	ExplicitSupersedeCount     int     `json:"explicit_supersede_count"`

	// Frame & Anti-Boilerplate
	FramesAttempted         int     `json:"frames_attempted"`
	FramesAccepted          int     `json:"frames_accepted"`
	BoilerplateRejectRate   float64 `json:"boilerplate_reject_rate"`
	DeEntityLeakBlocked     int     `json:"deentity_leak_blocked"`
	HealthDomainBlocked     int     `json:"health_domain_blocked"`
	UnknownSoftFeatureShare float64 `json:"unknown_soft_feature_share"`
	ActiveFramesTotal       int     `json:"active_frames_total"`

	// Ruler Governance
	RulersActiveCount         int `json:"rulers_active_count"`
	RulersActiveBytes         int `json:"rulers_active_bytes"`
	RulersCandidateCount      int `json:"rulers_candidate_count"`
	RulersChallengedCount     int `json:"rulers_challenged_count"`
	RulersPrimedExcludedCount int `json:"rulers_primed_excluded_count"`
	RulersBareInjectionCount  int `json:"rulers_bare_injection_count"`

	// Analogy Engine & Tension Brief
	BriefCalls             int     `json:"brief_calls"`
	BriefOKRate            float64 `json:"brief_ok_rate"`
	BriefNoAnalogyRate     float64 `json:"brief_no_analogy_rate"`
	BriefDegradedRate      float64 `json:"brief_degraded_rate"`
	GateRejectRate         float64 `json:"gate_reject_rate"`
	MissingMismatchDropped int     `json:"missing_mismatch_dropped"`
	NegativeTransferCount  int     `json:"negative_transfer_count"`
	BriefBytesP95          int     `json:"brief_bytes_p95"`
	BriefBytesMax          int     `json:"brief_bytes_max"`
	SummaryFieldLeakCount  int     `json:"summary_field_leak_count"`

	// Latency, Memory & Cost
	DailyPassDurationP95S float64        `json:"daily_pass_duration_p95_s"`
	BriefLatencyP50MS     int64          `json:"brief_latency_p50_ms"`
	BriefLatencyP95MS     int64          `json:"brief_latency_p95_ms"`
	BriefLatencyP99MS     int64          `json:"brief_latency_p99_ms"`
	PeakVmRSSMiB          int64          `json:"peak_vm_rss_mib"`
	ModelCallsByID        map[string]int `json:"model_calls_by_id"`
	ForbiddenGPTCalls     int            `json:"forbidden_gpt_calls"`
	ForbiddenGPTBlocked   int            `json:"forbidden_gpt_blocked,omitempty"`
	TokensIn7D            int            `json:"tokens_in_7d"`
	TokensOut7D           int            `json:"tokens_out_7d"`

	// Read-only invariant audit summary
	AuditOK            bool           `json:"audit_ok"`
	AuditFindingsCount int            `json:"audit_findings_count"`
	AuditFindings      []AuditFinding `json:"audit_findings"`
}

// BuildHealthReport aggregates a lock-free, strictly read-only, zero-disk-write
// shadow health report over the trailing `days` window (default 7) across
// <dataDir>/stance-shadow-v2/ and <dataDir>/analogy/.
func BuildHealthReport(dataDir string, days int, now time.Time) (HealthReport, error) {
	if days <= 0 {
		days = 7
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowUTC := now.UTC()
	endDay := nowUTC.Format("2006-01-02")
	startDay := nowUTC.AddDate(0, 0, -(days - 1)).Format("2006-01-02")

	rep := HealthReport{
		WindowDays:     days,
		WindowStartDay: startDay,
		WindowEndDay:   endDay,
		ModelCallsByID: make(map[string]int),
		AuditFindings:  []AuditFinding{},
	}

	inWindow := func(day string) bool {
		d := extractDay(day)
		if d == "" {
			return false
		}
		return d >= startDay && d <= endDay
	}

	// 1. Aggregate stance-shadow-v2/metrics-daily.jsonl within the window.
	sv2Metrics, err := loadStanceV2DailyMetricsReadOnly(dataDir)
	if err != nil {
		return rep, err
	}
	activeDaySet := make(map[string]bool)
	var dailyDurationsMS []int64
	var linkerUnlinkedTotal int
	var linkerContestedTotal int
	for _, m := range sv2Metrics {
		if !inWindow(m.Day) && !inWindow(m.RecordedAt) {
			continue
		}
		if d := extractDay(m.Day, m.RecordedAt); d != "" {
			activeDaySet[d] = true
		}
		rep.UnitsScanned += m.UnitsScanned
		rep.UnitsAttempted += m.UnitsAttempted
		rep.UnitsSkippedMeta += m.UnitsSkippedMeta
		rep.UnitsYieldedRSS += m.UnitsYieldedRSS

		rep.ExchangeEventsTotal += m.ExchangeEventsTotal
		rep.ShortRebuttal2To3Accepted += m.ShortRebuttalAccepted
		rep.DualTrackOtherSpeakerBlocked += m.DualTrackOtherBlocked
		rep.AIRuleBlocked += m.AIRuleBlocked

		rep.LinkerTotal += m.LinkerTotal
		linkerUnlinkedTotal += m.LinkerUnlinked
		linkerContestedTotal += m.LinkerContested
		rep.ExplicitSupersedeCount += m.LinkerExplicitSupersede
		if m.DurationMS > 0 {
			dailyDurationsMS = append(dailyDurationsMS, m.DurationMS)
		}
		if m.PeakVmRSSMiB > rep.PeakVmRSSMiB {
			rep.PeakVmRSSMiB = m.PeakVmRSSMiB
		}
		for mid, cnt := range m.ModelCallsByID {
			if cnt > 0 {
				rep.ModelCallsByID[mid] += cnt
				if !stance.IsAllowedStanceModel(mid) {
					rep.ForbiddenGPTCalls += cnt
				}
			}
		}
		rep.ForbiddenGPTBlocked += m.ForbiddenGPTBlocked
		rep.TokensIn7D += m.TokensIn
		rep.TokensOut7D += m.TokensOut
	}
	rep.ActiveDays = len(activeDaySet)
	if rep.UnitsAttempted > 0 {
		rep.ExchangeHitRate = round4(float64(rep.ExchangeEventsTotal) / float64(rep.UnitsAttempted))
	}
	if rep.LinkerTotal > 0 {
		rep.LinkerUnlinkedRate = round4(float64(linkerUnlinkedTotal) / float64(rep.LinkerTotal))
		rep.ContestedRate = round4(float64(linkerContestedTotal) / float64(rep.LinkerTotal))
	}
	if len(dailyDurationsMS) > 0 {
		rep.DailyPassDurationP95S = round4(float64(percentileInt64(dailyDurationsMS, 95)) / 1000.0)
	}

	// 2. Inspect stance-shadow-v2/events.jsonl and positions.json read-only.
	events, tornEvents, err := stancev2.LoadEventsReadOnly(dataDir)
	if err != nil {
		return rep, err
	}
	posSnap, err := stancev2.LoadPositions(dataDir)
	if err != nil {
		return rep, err
	}
	posSum := stancev2.SummarizePositions(posSnap.Positions)
	rep.ArchivedContestedCount = posSum.ArchivedContested

	var sv2Findings []AuditFinding
	addSV2Finding := func(code, target, detail string) {
		sv2Findings = append(sv2Findings, AuditFinding{
			Layer:  "stance_v2",
			Code:   code,
			Target: target,
			Detail: detail,
		})
	}
	if tornEvents {
		addSV2Finding("corrupt_event_stream", stancev2.EventsFile, "events.jsonl contains a torn tail or corrupt line")
	}

	validSupersedeTargets := make(map[string]bool)
	explicitSupersedeEventsInWindow := 0
	for _, ev := range events {
		if strings.EqualFold(ev.EpistemicAuth, stancev2.AuthVerifiedSelf) && strings.TrimSpace(ev.ReactionQuote) == "" {
			rep.OwnerAttributionAuditErrors++
			addSV2Finding("other_speaker_attributed", ev.EventID, "verified_self event is missing reaction_quote")
		}
		if ev.Stimulus != nil {
			if strings.EqualFold(strings.TrimSpace(ev.Stimulus.SpeakerRole), "owner") {
				rep.OwnerAttributionAuditErrors++
				addSV2Finding("other_speaker_attributed", ev.EventID, "stimulus speaker_role must never be owner")
			}
			if strings.TrimSpace(ev.ReactionQuote) != "" &&
				strings.EqualFold(strings.TrimSpace(ev.ReactionQuote), strings.TrimSpace(ev.Stimulus.Quote)) {
				rep.OwnerAttributionAuditErrors++
				addSV2Finding("other_speaker_attributed", ev.EventID, "reaction_quote duplicates stimulus quote verbatim")
			}
		}
		if strings.EqualFold(ev.LinkerRelation, stancev2.RelExplicitSupersede) ||
			strings.EqualFold(ev.Kind, stancev2.EventKindSupersedeConfirmed) {
			targetID := strings.TrimSpace(ev.LinkedPositionID)
			if targetID == "" {
				targetID = strings.TrimSpace(ev.ExplicitTargetID)
			}
			target := posSnap.Positions[targetID]
			if target == nil && targetID != "" {
				target = &stancev2.Position{
					PositionID:  targetID,
					Topic:       ev.Topic,
					Proposition: ev.Proposition,
					Projects:    ev.Projects,
				}
			}
			if !stancev2.IsExplicitSupersedeAllowed(ev, target) {
				rep.SilentSupersedeCount++
				addSV2Finding("silent_supersede", ev.EventID, fmt.Sprintf("explicit_supersede lacks allowed path (basis=%q)", ev.SupersedeBasis))
			} else if targetID != "" {
				validSupersedeTargets[targetID] = true
				if inWindow(ev.Day) || inWindow(ev.RecordedAt) {
					explicitSupersedeEventsInWindow++
				}
			}
		}
	}
	if rep.ExplicitSupersedeCount == 0 && explicitSupersedeEventsInWindow > 0 {
		rep.ExplicitSupersedeCount = explicitSupersedeEventsInWindow
	}

	posIDs := make([]string, 0, len(posSnap.Positions))
	for id := range posSnap.Positions {
		posIDs = append(posIDs, id)
	}
	sort.Strings(posIDs)
	for _, id := range posIDs {
		pos := posSnap.Positions[id]
		if pos == nil {
			continue
		}
		if strings.EqualFold(pos.Status, stancev2.PosSuperseded) && !validSupersedeTargets[pos.PositionID] {
			rep.SilentSupersedeCount++
			addSV2Finding("silent_supersede", pos.PositionID, "superseded position has no verified explicit supersede event")
		}
		if strings.EqualFold(pos.Status, stancev2.PosHeld) {
			c := strings.ToLower(strings.TrimSpace(pos.Commitment))
			if !strings.EqualFold(pos.EpistemicAuth, stancev2.AuthVerifiedSelf) ||
				(c != stancev2.CommitHardDecision && c != stancev2.CommitConditional) {
				rep.ExploringPromotedHeldCount++
				addSV2Finding("exploring_promoted_to_held", pos.PositionID, "held position violates verified decision precondition")
			}
		}
	}

	// 3. Aggregate analogy/metrics-daily.jsonl, frames.jsonl, and rulers.json.
	anMetrics, err := LoadDailyMetricsReadOnly(dataDir)
	if err != nil {
		return rep, err
	}
	var boilerplateRejected int
	for _, m := range anMetrics {
		if !inWindow(m.Day) && !inWindow(m.RecordedAt) {
			continue
		}
		rep.FramesAttempted += m.FramesAttempted
		rep.FramesAccepted += m.FramesAccepted
		boilerplateRejected += m.BoilerplateRejected
		rep.DeEntityLeakBlocked += m.EntityLeakBlocked
		rep.HealthDomainBlocked += m.HealthDomainBlocked
		rep.RulersPrimedExcludedCount += m.RulersPrimedExcluded
		for mid, cnt := range m.ModelCallsByID {
			if cnt > 0 {
				rep.ModelCallsByID[mid] += cnt
				if !stance.IsAllowedStanceModel(mid) {
					rep.ForbiddenGPTCalls += cnt
				}
			}
		}
		if m.ForbiddenGPTCalls > 0 {
			rep.ForbiddenGPTCalls += m.ForbiddenGPTCalls
		}
		rep.ForbiddenGPTBlocked += m.ForbiddenGPTBlocked
		rep.TokensIn7D += m.TokensIn
		rep.TokensOut7D += m.TokensOut
	}

	frames, _, err := LoadFramesReadOnly(dataDir)
	if err != nil {
		return rep, err
	}
	activeFrames := 0
	unknownSoftActive := 0
	primedFrames := 0
	framesCreatedInWindow := 0
	for _, f := range frames {
		if strings.TrimSpace(f.PrimedBy) != "" {
			primedFrames++
		}
		if inWindow(f.CreatedAt) || inWindow(f.UpdatedAt) {
			framesCreatedInWindow++
		}
		if NormalizeFrameStatus(f.Status) == FrameStatusActive {
			activeFrames++
			if HasUnknownSoftFeature(f.Soft) {
				unknownSoftActive++
			}
		}
	}
	rep.ActiveFramesTotal = activeFrames
	if activeFrames > 0 {
		rep.UnknownSoftFeatureShare = round4(float64(unknownSoftActive) / float64(activeFrames))
	}
	if rep.FramesAccepted == 0 && framesCreatedInWindow > 0 {
		rep.FramesAccepted = framesCreatedInWindow
	}
	if rep.FramesAttempted < rep.FramesAccepted {
		rep.FramesAttempted = rep.FramesAccepted + boilerplateRejected + rep.DeEntityLeakBlocked
	}
	if rep.FramesAttempted > 0 {
		rep.BoilerplateRejectRate = round4(float64(boilerplateRejected) / float64(rep.FramesAttempted))
	}
	if rep.RulersPrimedExcludedCount == 0 && primedFrames > 0 {
		rep.RulersPrimedExcludedCount = primedFrames
	}

	rulSnap, err := LoadRulers(dataDir)
	if err != nil {
		return rep, err
	}
	rulSum := SummarizeRulers(rulSnap.Rulers)
	rep.RulersActiveCount = rulSum.Active
	rep.RulersActiveBytes = rulSum.ActiveBytes
	rep.RulersCandidateCount = rulSum.Candidate
	rep.RulersChallengedCount = rulSum.Challenged

	// 4. Aggregate analogy/analogy-trace.jsonl and negative-transfers.jsonl / ledger-feedback.jsonl.
	traces, _, err := LoadTracesReadOnly(dataDir)
	if err != nil {
		return rep, err
	}
	var (
		briefOKCount        int
		briefNoAnalogyCount int
		briefDegradedCount  int
		gateEvalTotal       int
		gateRejectTotal     int
		briefBytes          []int
		briefLatencies      []int64
	)
	for _, tr := range traces {
		if !inWindow(tr.Day) && !inWindow(tr.RecordedAt) {
			continue
		}
		rep.BriefCalls++
		switch tr.Status {
		case BriefStatusOK:
			briefOKCount++
		case BriefStatusNoAnalogy, BriefStatusShadowEmpty:
			briefNoAnalogyCount++
		case BriefStatusDegraded:
			briefDegradedCount++
		}
		if tr.NoAnalogyReason == NoAnalogyDomainHealthBlocked {
			rep.HealthDomainBlocked++
		}
		gateEvalTotal += tr.GateEvaluated
		gateRejectTotal += tr.GateRejected
		rep.MissingMismatchDropped += tr.MissingMismatchDropped
		rep.RulersBareInjectionCount += tr.BareRulerCount
		if tr.SummaryFieldLeak {
			rep.SummaryFieldLeakCount++
		}
		if tr.Bytes > 0 {
			briefBytes = append(briefBytes, tr.Bytes)
			if tr.Bytes > rep.BriefBytesMax {
				rep.BriefBytesMax = tr.Bytes
			}
		}
		briefLatencies = append(briefLatencies, tr.LatencyMS)
		for mid, cnt := range tr.ModelCallsByID {
			if cnt > 0 {
				rep.ModelCallsByID[mid] += cnt
				if !stance.IsAllowedStanceModel(mid) {
					rep.ForbiddenGPTCalls += cnt
				}
			}
		}
		if tr.ForbiddenGPTCalls > 0 {
			rep.ForbiddenGPTCalls += tr.ForbiddenGPTCalls
		}
		if tr.ForbiddenGPTBlocked > 0 {
			rep.ForbiddenGPTBlocked += tr.ForbiddenGPTBlocked
		}
		rep.TokensIn7D += tr.InTokens
		rep.TokensOut7D += tr.OutTokens
	}
	if rep.BriefCalls > 0 {
		rep.BriefOKRate = round4(float64(briefOKCount) / float64(rep.BriefCalls))
		rep.BriefNoAnalogyRate = round4(float64(briefNoAnalogyCount) / float64(rep.BriefCalls))
		rep.BriefDegradedRate = round4(float64(briefDegradedCount) / float64(rep.BriefCalls))
	}
	if gateEvalTotal > 0 {
		rep.GateRejectRate = round4(float64(gateRejectTotal) / float64(gateEvalTotal))
	}
	if len(briefBytes) > 0 {
		rep.BriefBytesP95 = percentileInt(briefBytes, 95)
	}
	if len(briefLatencies) > 0 {
		rep.BriefLatencyP50MS = percentileInt64(briefLatencies, 50)
		rep.BriefLatencyP95MS = percentileInt64(briefLatencies, 95)
		rep.BriefLatencyP99MS = percentileInt64(briefLatencies, 99)
	}

	// Count negative transfers in window from negative-transfers.jsonl (falling back to ledger-feedback.jsonl).
	negRecs, _, err := LoadNegativeTransfersReadOnly(dataDir)
	if err != nil {
		return rep, err
	}
	seenNegIdem := make(map[string]bool, len(negRecs))
	for _, nr := range negRecs {
		if !inWindow(nr.RecordedAt) {
			continue
		}
		if nr.IdempotencyKey != "" {
			seenNegIdem[nr.IdempotencyKey] = true
		}
		rep.NegativeTransferCount++
	}
	fbRecs, _, err := LoadLedgerFeedbackReadOnly(dataDir)
	if err != nil {
		return rep, err
	}
	for _, fr := range fbRecs {
		if fr.EventType != FeedbackEventNegativeTransfer || !inWindow(fr.RecordedAt) {
			continue
		}
		if fr.IdempotencyKey != "" && seenNegIdem[fr.IdempotencyKey] {
			continue
		}
		rep.NegativeTransferCount++
	}

	// 5. Run lock-free AuditReadOnly across analogy layer and combine with stance-v2 findings.
	anFindings, _, _, err := AuditReadOnly(dataDir, posSnap.Positions)
	if err != nil {
		return rep, err
	}
	rep.AuditFindings = append(rep.AuditFindings, sv2Findings...)
	rep.AuditFindings = append(rep.AuditFindings, anFindings...)
	if rep.ForbiddenGPTCalls > 0 {
		rep.AuditFindings = append(rep.AuditFindings, AuditFinding{
			Layer:  "analogy",
			Code:   "forbidden_gpt_model_used",
			Target: "health_report",
			Detail: fmt.Sprintf("recorded %d forbidden model call(s) in window", rep.ForbiddenGPTCalls),
		})
	}
	if rep.SummaryFieldLeakCount > 0 {
		rep.AuditFindings = append(rep.AuditFindings, AuditFinding{
			Layer:  "analogy",
			Code:   "summary_field_leak",
			Target: AnalogyTraceFile,
			Detail: fmt.Sprintf("recorded %d summary field leak(s) in window", rep.SummaryFieldLeakCount),
		})
	}
	rep.AuditFindingsCount = len(rep.AuditFindings)
	rep.AuditOK = rep.AuditFindingsCount == 0
	return rep, nil
}

func loadStanceV2DailyMetricsReadOnly(dataDir string) ([]stancev2.DailyMetric, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, nil
	}
	f, err := os.Open(stancev2.MetricsDailyPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var out []stancev2.DailyMetric
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var m stancev2.DailyMetric
		if uerr := json.Unmarshal([]byte(line), &m); uerr == nil {
			out = append(out, m)
		}
	}
	return out, sc.Err()
}

func percentileInt(vals []int, p float64) int {
	if len(vals) == 0 {
		return 0
	}
	cp := make([]int, len(vals))
	copy(cp, vals)
	sort.Ints(cp)
	idx := int(math.Ceil((p/100.0)*float64(len(cp)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

func percentileInt64(vals []int64, p float64) int64 {
	if len(vals) == 0 {
		return 0
	}
	cp := make([]int64, len(vals))
	copy(cp, vals)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	idx := int(math.Ceil((p/100.0)*float64(len(cp)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

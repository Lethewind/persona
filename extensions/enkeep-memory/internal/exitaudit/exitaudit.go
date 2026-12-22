// Package exitaudit checks what the exits hand to the assistant against the
// three applicability readings (where, who is doing, when) and against the
// user's own past applicability corrections.
//
// It is pure: the caller loads the state, compiles the exits, reads the
// correction log and passes them in; nothing here reads a file, a clock or a
// model. Every reading goes through settle.ReadEntryClaims (the legacy-freeze
// path for entries without a stored claims record) and settle.MatchClaims, so
// the audit sees an entry the way an exit will once the readings are wired.
package exitaudit

import (
	"errors"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Line is one line of an exit as the assistant receives it.
type Line struct {
	// ID is the line's own id: a curated entry id, or the id of a ledger
	// rule, an overview pattern or a portrait claim.
	ID string
	// Text is the line exactly as the exit carries it.
	Text string
	// Entries are the curated entries the line rests on, derived independently
	// from state for the contract side of the audit. A line whose own id is an
	// entry rests on that entry only.
	Entries []string
	// ExitEntries optionally records the exact entry ID list the exit itself
	// passed to exitline when reading this line. When set, the audit's exit
	// side evaluates ExitEntries independently from Entries so flattened or
	// missing backing lists trigger members_contract_mismatch.
	ExitEntries []string
}

// Exit is one exit and the session it is delivered into.
type Exit struct {
	Name  string
	Facts settle.SessionFacts
	// Room is the exit's byte budget, reported beside the measured bytes
	// (0 when the exit has none).
	Room  int
	Lines []Line
	// QuoteList marks an exit that lists phrases the assistant must not
	// quote: its lines are counted, not read or checked.
	QuoteList bool
}

// Input is everything one audit reads.
type Input struct {
	// Today is the as-of day (YYYY-MM-DD) every session is read at.
	Today string
	Exits []Exit
	// Entries are the curated entries by id. Only live entries take part;
	// an entry missing here is treated as gone.
	Entries map[string]*entry.Entry
	// CarrierGroups maps active carrier group IDs (such as ledger rule IDs or
	// exported overview exit IDs) to their backing curated entry IDs so
	// correction log and regression checks recognize carrier-keyed events.
	CarrierGroups map[string][]string
	// CarrierAliases maps active carrier or entry group IDs to predecessor
	// aliases resolved from merge and exit-class transition chains.
	CarrierAliases map[string][]settle.CorrectionAlias
	// CarrierTransitions describes inactive, transitioned, or broken-chain
	// correction-log group IDs resolved through the shared carrier resolver.
	CarrierTransitions map[string]CarrierTransition
	// Base carries the context shared by every reading (known projects,
	// main space names). Its ID, Seed and Corrections are filled per entry;
	// whether an entry is a fact about the user is read from the entry.
	Base settle.ClaimsContext
	// Log is the applicability correction log in file order and LogIssues
	// the lines its reader could not take.
	Log       []settle.ApplicabilityLogEvent
	LogIssues []settle.ApplicabilityLogIssue
	// GroupOf maps an entry id to its same-text group key; nil means every
	// entry is its own group.
	GroupOf func(string) string
	// LineStats are the shared line formatter's own counts (whole lines left
	// out over budget, tails cut or dropped), nil when not provided. The audit
	// only reports them.
	LineStats *exitline.AuditStats
	// Skipped are exits that could not be built to be read; each counts as
	// one unchecked line.
	Skipped []Skipped
	// PerTurn says which per-turn list was audited at which room.
	PerTurn PerTurn
	// NotSeen names what the exits take into account that this audit does
	// not see, reported as given.
	NotSeen []string
	// ClaimsRead selects per-group claims reading ("on") vs legacy adapter
	// ("off" / "shadow", default "off") for both the contract and wired exits.
	ClaimsRead string
	// ClaimsReadSource records where ClaimsRead came from ("flag", "env", or
	// "default") for offline CLI reporting.
	ClaimsReadSource string
	// ClaimsAudit carries the read-only per-group claims health, wire-fold, and
	// legacy-vs-claims comparison counts (or explicit not_applicable / error
	// status) reported alongside an exit audit. Pure counts and entry/event IDs;
	// never raw text.
	ClaimsAudit *ClaimsAuditReport
	// WireAssumptions records the Hub capabilities assumed when recomputing
	// wire applicability offline, nil when not provided.
	WireAssumptions *WireAssumptions
	// WireAudit carries the snapshot-scoped wire applicability omission,
	// degradation, and fold violation counts recomputed through the shared
	// memsrc wire boundary, nil when omitted. Any non-zero fold violation
	// count fails CheckWireFoldViolation.
	WireAudit *memsrc.WireApplicabilityAudit
}

// ClaimsAudit evaluation status values reported on ClaimsAuditReport.Status.
const (
	ClaimsAuditStatusEvaluated     = "evaluated"
	ClaimsAuditStatusNotApplicable = "not_applicable"
	ClaimsAuditStatusError         = "error"
)

// ClaimsAuditReport holds count- and ID-only claims storage health, fold, and
// legacy-vs-claims comparison counters reported alongside an exit audit.
type ClaimsAuditReport struct {
	Status                              string              `json:"status,omitempty"`
	Reason                              string              `json:"reason,omitempty"`
	TotalLiveEntries                    int                 `json:"total_live_entries,omitempty"`
	HubSystemMismatch                   bool                `json:"hub_system_mismatch,omitempty"`
	FoldInexactCount                    int                 `json:"fold_inexact_count,omitempty"`
	FoldInexactByReason                 map[string]int      `json:"fold_inexact_by_reason,omitempty"`
	UserExclusionsOver32Count           int                 `json:"user_exclusions_over_32_count,omitempty"`
	UserExclusionsOver32IDs             []string            `json:"user_exclusions_over_32_ids,omitempty"`
	NoSendCount                         int                 `json:"no_send_count,omitempty"`
	NoSendIDs                           []string            `json:"no_send_ids,omitempty"`
	GroupsOver16Count                   int                 `json:"groups_over_16_count,omitempty"`
	GroupsOver16IDs                     []string            `json:"groups_over_16_ids,omitempty"`
	VersionOrSeenMismatchCount          int                 `json:"version_or_seen_mismatch_count,omitempty"`
	VersionOrSeenMismatchIDs            []string            `json:"version_or_seen_mismatch_ids,omitempty"`
	RejectedClaimsCount                 int                 `json:"rejected_claims_count,omitempty"`
	RejectedClaimsIDs                   []string            `json:"rejected_claims_ids,omitempty"`
	MalformedGroupsCount                int                 `json:"malformed_groups_count,omitempty"`
	MalformedGroupsIDs                  []string            `json:"malformed_groups_ids,omitempty"`
	FallbackByReason                    map[string]int      `json:"fallback_by_reason,omitempty"`
	MemberExclusionFoldDiffCount        int                 `json:"member_exclusion_fold_diff_count,omitempty"`
	MemberExclusionFoldDiffIDs          []string            `json:"member_exclusion_fold_diff_ids,omitempty"`
	MemberWidensDropped                 map[string][]string `json:"member_widens_dropped,omitempty"`
	LegacyMainSpaceExclusionMissedCount int                 `json:"legacy_main_space_exclusion_missed_count,omitempty"`
	LegacyMainSpaceExclusionMissedIDs   []string            `json:"legacy_main_space_exclusion_missed_ids,omitempty"`
	ShownDiffCount                      int                 `json:"shown_diff_count,omitempty"`
	ShownDiffIDs                        []string            `json:"shown_diff_ids,omitempty"`
	CiteDiffCount                       int                 `json:"cite_diff_count,omitempty"`
	CiteDiffIDs                         []string            `json:"cite_diff_ids,omitempty"`
	SettleV2VtMismatchCount             int                 `json:"settle_v2_vt_mismatch_count,omitempty"`
	SettleV2VtMismatchIDs               []string            `json:"settle_v2_vt_mismatch_ids,omitempty"`
	UserPartialExclusionCount           int                 `json:"user_partial_exclusion_count,omitempty"`
	UserPartialExclusionByReason        map[string]int      `json:"user_partial_exclusion_by_reason,omitempty"`
	UserPartialExclusionIDs             []string            `json:"user_partial_exclusion_ids,omitempty"`
	PersonCardFilteredCount             int                 `json:"person_card_filtered_count,omitempty"`
	PersonCardFilteredByReason          map[string]int      `json:"person_card_filtered_by_reason,omitempty"`
	PersonCardFilteredIDs               []string            `json:"person_card_filtered_ids,omitempty"`
	SynthesisFilteredCount              int                 `json:"synthesis_filtered_count,omitempty"`
	SynthesisFilteredByReason           map[string]int      `json:"synthesis_filtered_by_reason,omitempty"`
	SynthesisFilteredIDs                []string            `json:"synthesis_filtered_ids,omitempty"`
	WireUnavailableFilteredCount        int                 `json:"wire_unavailable_filtered_count,omitempty"`
	WireUnavailableFilteredByReason     map[string]int      `json:"wire_unavailable_filtered_by_reason,omitempty"`
	WireUnavailableFilteredIDs          []string            `json:"wire_unavailable_filtered_ids,omitempty"`
}

// Wire evaluation status values reported on WireAssumptions.Status.
const (
	WireStatusEvaluated = "evaluated"
	WireStatusSkipped   = "skipped"
	WireStatusError     = "error"
)

// Wire places sidecar cache status values reported on
// WireAssumptions.PlacesCacheStatus during offline exit-audit.
const (
	WirePlacesCacheLoaded    = "loaded"
	WirePlacesCacheMissing   = "missing"
	WirePlacesCacheDiscarded = "discarded"
)

// WireAssumptions records which Hub handshake capabilities the offline
// wire-boundary audit assumed and whether wire evaluation ran.
type WireAssumptions struct {
	HubCapabilities   []string `json:"hub_capabilities"`
	HubReincluded     bool     `json:"hub_reincluded"`
	Status            string   `json:"status,omitempty"`
	Reason            string   `json:"reason,omitempty"`
	PlacesCacheStatus string   `json:"places_cache_status,omitempty"`
	PlacesCacheReason string   `json:"places_cache_reason,omitempty"`
}

// ResolveWireEvaluation is the single decision function mapping assumed Hub
// capabilities, an optional wire-boundary audit, and an optional evaluation
// error into canonical WireAssumptions status/reason, a cloned audit, and
// whether the wire_not_evaluated hard check triggers.
//
// Exit-code invariant: exit-audit exits 0 (notEvaluated=false) ONLY when wire
// applicability was actually evaluated (status="evaluated" with non-nil audit).
// Both skipped runs (such as -wire-hub-caps none) and evaluation errors return
// notEvaluated=true so callers checking only exit code never mistake a skipped
// or errored wire check for a pass; JSON status/reason distinguishes "skipped"
// from "error".
func ResolveWireEvaluation(hubCaps []string, audit *memsrc.WireApplicabilityAudit, evalErr error) (*WireAssumptions, *memsrc.WireApplicabilityAudit, bool) {
	caps := make([]string, len(hubCaps))
	copy(caps, hubCaps)
	hubActive := memsrc.HubSupportsWireApplicability(caps)
	hubReincluded := hubActive && memsrc.HubSupportsWireReincluded(caps)
	assumptions := &WireAssumptions{
		HubCapabilities: caps,
		HubReincluded:   hubReincluded,
	}
	if !hubActive {
		assumptions.Status = WireStatusSkipped
		assumptions.Reason = "hub lacks " + wire.HubCapabilityMemoryApplicability + " capability"
		return assumptions, nil, true
	}
	if evalErr != nil {
		assumptions.Status = WireStatusError
		assumptions.Reason = strings.TrimSpace(evalErr.Error())
		if assumptions.Reason == "" {
			assumptions.Reason = "wire boundary evaluation failed"
		}
		return assumptions, nil, true
	}
	if audit == nil {
		assumptions.Status = WireStatusError
		assumptions.Reason = "wire applicability audit unavailable"
		return assumptions, nil, true
	}
	assumptions.Status = WireStatusEvaluated
	cp := audit.Clone()
	return assumptions, &cp, false
}

// Skipped is an exit that was not read, and why.
type Skipped struct {
	Name string `json:"name"`
	Why  string `json:"why"`
}

// PerTurn is the per-turn list audited and the room it was compiled at.
type PerTurn struct {
	List string `json:"list"`
	Room int    `json:"room"`
	// TargetCeiling, WireBytes, YieldedByTier, and BudgetSkipped are populated
	// only when List is StandingProfileApplicability (omitted under legacy and
	// core15 so existing audit JSON stays byte-identical).
	TargetCeiling int                        `json:"target_ceiling,omitempty"`
	WireBytes     int                        `json:"wire_bytes,omitempty"`
	YieldedByTier *memsrc.StandingYieldStats `json:"yielded_by_tier,omitempty"`
	BudgetSkipped *int                       `json:"budget_skipped,omitempty"`
}

// Hard check names, in report order. A report passes only when every one
// of them is zero.
const (
	CheckUnchecked          = "lines_unchecked"
	CheckNothingChecked     = "no_line_checked"
	CheckMismatch           = "applicability_mismatch"
	CheckDangling           = "dangling_reference"
	CheckExpired            = "expired"
	CheckConditionDropped   = "condition_dropped"
	CheckLogUnreadable      = "log_unreadable"
	CheckGroupMissing       = "correction_group_missing"
	CheckRegression         = "correction_regression"
	CheckUnverifiable       = "correction_unverifiable"
	CheckWireFoldViolation  = "wire_fold_violation"
	CheckWireNotEvaluated   = "wire_not_evaluated"
	CheckBudgetSkipped      = "per_turn_budget_skipped"
	CheckCarrierChainBroken = "carrier_chain_broken"
	CheckCorrectionOrphaned = "correction_orphaned"
)

// CarrierTransition describes the resolved inactive or transitioned state of a
// correction-log group ID that no longer maps to a live entry or active carrier
// under its original ID.
type CarrierTransition struct {
	// Reason is the mutually exclusive transition or inactivation reason.
	Reason string
	// Successor is the active successor group ID when a merge or 1-to-1
	// exit-class/category transition resolved to an active target, or "".
	Successor string
	// OrigBacking lists the original carrier or entry's backing entry IDs,
	// used to detect orphaned active user exclusions whose backing overlaps an
	// active carrier without a merge link.
	OrigBacking []string
	// ChainBroken is true when resolving the merge chain hit a cycle or the
	// hop limit. Broken chains always fail CheckCarrierChainBroken and never
	// produce aliases.
	ChainBroken bool
	// HasMergeHop is true when at least one hop in the transition chain was a
	// merge (many-to-one semantics: only user-grade exclusions/revokes follow).
	HasMergeHop bool
	// OtherMergedSources counts other merged predecessors or additional backing
	// entries on Successor besides this transitioned group, used to mark
	// potential over-exclusion on re-import candidates.
	OtherMergedSources int
}

// Report is the audit's result.
type Report struct {
	Today            string `json:"today"`
	Pass             bool   `json:"pass"`
	ClaimsRead       string `json:"claims_read,omitempty"`
	ClaimsReadSource string `json:"claims_read_source,omitempty"`
	// LinesChecked and LinesUnchecked count the exit lines read and those
	// with nothing under them to read (a skipped exit counts as one).
	// ReadingsFit says lines were read, every line of every exit was read,
	// and each fits: no mismatch, no expired line, no unchecked line. An
	// unchecked line fails the audit.
	LinesChecked   int  `json:"lines_checked"`
	LinesUnchecked int  `json:"lines_unchecked"`
	ReadingsFit    bool `json:"readings_fit"`
	// LinesWithoutEntry counts the lines resting on no curated entry (listed
	// per exit); they are checked for dangling references only.
	LinesWithoutEntry int `json:"lines_without_entry"`
	// MembersContractMismatch counts the lines whose reading by the claims
	// contract differs from the exits' own (listed per exit). It is
	// reported, not a failure, and is zero once the exits are wired to the
	// contract.
	MembersContractMismatch int `json:"members_contract_mismatch"`
	// Failures are the hard checks that are not at zero, with their counts.
	Failures []Failure `json:"failures"`
	// PerTurn is the per-turn list audited and its room; Skipped the exits
	// not read; NotSeen what the exits use that this audit does not see.
	PerTurn    PerTurn          `json:"per_turn"`
	Skipped    []Skipped        `json:"skipped"`
	NotSeen    []string         `json:"not_seen"`
	Exits      []ExitReport     `json:"exits"`
	Log        LogReport        `json:"corrections_log"`
	Regression RegressionReport `json:"regression"`
	// LineStats are reported as given; LineStatsProvided is false when the
	// caller had none.
	LineStatsProvided bool                 `json:"line_stats_provided"`
	LineStats         *exitline.AuditStats `json:"line_stats"`
	// LineOverBudget summarizes whole lines omitted because the complete
	// formatted line exceeded MaxText (populated from LineStats.OverBudgetDropped;
	// omitted when zero so legacy JSON remains unchanged).
	LineOverBudget int `json:"line_over_budget,omitempty"`
	// OverBudgetBuckets partitions over-budget dropped line IDs by protection
	// class (pure ID lists, zero raw text; omitted when empty).
	OverBudgetBuckets *OverBudgetBuckets `json:"over_budget_buckets,omitempty"`
	// MissingCarrierSituationIDs lists protected synthesized carriers whose own
	// situation was empty and fell back to backing member situations (zero raw text).
	MissingCarrierSituationIDs []string `json:"missing_carrier_situation_ids,omitempty"`
	// HardProtectedTrimmedIDs lists confirmed-hard lines whose protected clauses
	// exceeded the line cap and omitted whole trailing clauses (zero raw text).
	HardProtectedTrimmedIDs []string `json:"hard_protected_trimmed_ids,omitempty"`
	// ClaimsAudit reports per-group claims health, fold, and legacy-vs-claims
	// comparison counts (or explicit not_applicable / error status).
	ClaimsAudit *ClaimsAuditReport `json:"claims_audit,omitempty"`
	// WireAssumptions states the Hub capabilities assumed during offline wire
	// boundary evaluation (omitted when not evaluated).
	WireAssumptions *WireAssumptions `json:"wire_assumptions,omitempty"`
	// WireAudit holds the wire applicability omission, degradation, and fold
	// self-check violation counts when recomputed offline.
	WireAudit *memsrc.WireApplicabilityAudit `json:"wire_applicability,omitempty"`
}

// OverBudgetBuckets partitions over-budget dropped line IDs by protection class.
// Pure ID lists only; never raw text.
type OverBudgetBuckets struct {
	Hard           []string `json:"hard,omitempty"`
	Guardrail      []string `json:"guardrail,omitempty"`
	PinnedIdentity []string `json:"pinned_identity,omitempty"`
	Other          []string `json:"other,omitempty"`
}

func (b *OverBudgetBuckets) isEmpty() bool {
	return b == nil || (len(b.Hard) == 0 && len(b.Guardrail) == 0 && len(b.PinnedIdentity) == 0 && len(b.Other) == 0)
}

func sortedUniqueAuditIDs(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, id := range in {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

// Failure is one hard check that is not at zero.
type Failure struct {
	Check string `json:"check"`
	Count int    `json:"count"`
}

// Run audits the exits and the correction log.
func Run(in Input) Report {
	a := newAuditor(in)
	rep := Report{
		Today:             strings.TrimSpace(in.Today),
		ClaimsRead:        strings.TrimSpace(in.ClaimsRead),
		ClaimsReadSource:  strings.TrimSpace(in.ClaimsReadSource),
		Exits:             make([]ExitReport, 0, len(in.Exits)),
		LineStatsProvided: in.LineStats != nil,
		LineStats:         in.LineStats,
		PerTurn: PerTurn{
			List:          in.PerTurn.List,
			Room:          in.PerTurn.Room,
			TargetCeiling: in.PerTurn.TargetCeiling,
			WireBytes:     in.PerTurn.WireBytes,
			YieldedByTier: in.PerTurn.YieldedByTier.Clone(),
		},
		Skipped:     append(make([]Skipped, 0, len(in.Skipped)), in.Skipped...),
		NotSeen:     append(make([]string, 0, len(in.NotSeen)), in.NotSeen...),
		ClaimsAudit: in.ClaimsAudit,
	}
	if in.LineStats != nil {
		if in.LineStats.OverBudgetDropped > 0 {
			rep.LineOverBudget = in.LineStats.OverBudgetDropped
		}
		buckets := &OverBudgetBuckets{
			Hard:           sortedUniqueAuditIDs(in.LineStats.OverBudgetHardIDs),
			Guardrail:      sortedUniqueAuditIDs(in.LineStats.OverBudgetGuardrailIDs),
			PinnedIdentity: sortedUniqueAuditIDs(in.LineStats.OverBudgetPinnedIDs),
			Other:          sortedUniqueAuditIDs(in.LineStats.OverBudgetOtherIDs),
		}
		if !buckets.isEmpty() {
			rep.OverBudgetBuckets = buckets
		}
		rep.MissingCarrierSituationIDs = sortedUniqueAuditIDs(in.LineStats.MissingCarrierSituationIDs)
		rep.HardProtectedTrimmedIDs = sortedUniqueAuditIDs(in.LineStats.HardProtectedTrimmedIDs)
	}
	var wireNotEvaluated bool
	if in.WireAssumptions != nil {
		var evalErr error
		if strings.TrimSpace(in.WireAssumptions.Status) == WireStatusError {
			msg := strings.TrimSpace(in.WireAssumptions.Reason)
			if msg == "" {
				msg = "wire boundary evaluation failed"
			}
			evalErr = errors.New(msg)
		}
		rep.WireAssumptions, rep.WireAudit, wireNotEvaluated = ResolveWireEvaluation(in.WireAssumptions.HubCapabilities, in.WireAudit, evalErr)
		if rep.WireAssumptions != nil {
			rep.WireAssumptions.PlacesCacheStatus = in.WireAssumptions.PlacesCacheStatus
			rep.WireAssumptions.PlacesCacheReason = in.WireAssumptions.PlacesCacheReason
		}
	} else if in.WireAudit != nil {
		cp := in.WireAudit.Clone()
		rep.WireAudit = &cp
	}
	for _, x := range in.Exits {
		rep.Exits = append(rep.Exits, a.exit(x))
	}
	rep.Log = a.log()
	rep.Regression = a.regression()

	counts := map[string]int{}
	for _, x := range rep.Exits {
		rep.LinesChecked += x.Checked
		rep.LinesUnchecked += len(x.Unchecked)
		rep.LinesWithoutEntry += len(x.NoEntry)
		rep.MembersContractMismatch += len(x.ContractMismatch)
		counts[CheckMismatch] += len(x.Mismatch)
		counts[CheckDangling] += len(x.Dangling) + len(x.DanglingMarked)
		counts[CheckExpired] += len(x.Expired)
		counts[CheckConditionDropped] += len(x.ConditionDropped)
	}
	rep.LinesUnchecked += len(in.Skipped)
	counts[CheckUnchecked] = rep.LinesUnchecked
	if rep.LinesChecked == 0 {
		counts[CheckNothingChecked] = 1
	}
	counts[CheckLogUnreadable] = len(rep.Log.Unreadable)
	counts[CheckGroupMissing] = len(rep.Log.MissingGroups)
	counts[CheckCarrierChainBroken] = len(rep.Log.BrokenCarrierChains)
	counts[CheckCorrectionOrphaned] = len(rep.Log.OrphanedCorrections)
	counts[CheckRegression] = len(rep.Regression.Violations)
	counts[CheckUnverifiable] = len(rep.Regression.Unverifiable)
	if wireNotEvaluated {
		counts[CheckWireNotEvaluated] = 1
	} else if rep.WireAudit != nil {
		counts[CheckWireFoldViolation] = rep.WireAudit.TotalViolations()
	}
	if memsrc.NormalizeStandingProfile(rep.PerTurn.List) == memsrc.StandingProfileApplicability {
		if rep.PerTurn.TargetCeiling <= 0 {
			rep.PerTurn.TargetCeiling = memsrc.ApplicabilityMaxResidentBytes
		}
		if rep.PerTurn.YieldedByTier == nil {
			rep.PerTurn.YieldedByTier = &memsrc.StandingYieldStats{}
		}
		wireBytes, skipped := measurePerTurnHubBudget(in.Exits, rep.PerTurn.Room)
		rep.PerTurn.WireBytes = wireBytes
		rep.PerTurn.BudgetSkipped = &skipped
		if skipped > 0 {
			counts[CheckBudgetSkipped] = skipped
		}
	}
	rep.Failures = make([]Failure, 0)
	for _, c := range []string{CheckUnchecked, CheckNothingChecked, CheckMismatch, CheckDangling, CheckExpired, CheckConditionDropped, CheckLogUnreadable, CheckGroupMissing, CheckRegression, CheckUnverifiable, CheckWireFoldViolation, CheckWireNotEvaluated, CheckBudgetSkipped, CheckCarrierChainBroken, CheckCorrectionOrphaned} {
		if n := counts[c]; n > 0 {
			rep.Failures = append(rep.Failures, Failure{Check: c, Count: n})
		}
	}
	rep.Pass = len(rep.Failures) == 0
	rep.ReadingsFit = rep.LinesChecked > 0 && rep.LinesUnchecked == 0 && counts[CheckMismatch] == 0 && counts[CheckExpired] == 0
	return rep
}

// measurePerTurnHubBudget simulates the hub's standing-memory byte cap against
// the per_turn exit lines (each line takes len(Text) + 3 wire bytes for "- "
// and "\n"). Any line that cannot fit within room counts as budget_skipped.
func measurePerTurnHubBudget(exits []Exit, room int) (wireBytes int, skipped int) {
	const hubLineOverhead = 3
	for _, x := range exits {
		if x.Name != "per_turn" {
			continue
		}
		used := 0
		for _, l := range x.Lines {
			sz := len(l.Text) + hubLineOverhead
			wireBytes += sz
			if room > 0 && used+sz > room {
				skipped++
				continue
			}
			used += sz
		}
		break
	}
	return wireBytes, skipped
}

// auditor holds the indexes one run shares.
type auditor struct {
	in        Input
	today     string
	useClaims bool
	groups    map[string][]string // group key -> live entry ids, sorted
	carriers  map[string][]string // carrier group key -> live backing entry ids
	corrIdx   *settle.ApplicabilityCorrectionIndex
}

func newAuditor(in Input) *auditor {
	useClaims := exitline.NormalizeClaimsRead(in.ClaimsRead) == exitline.ClaimsReadOn
	if len(in.Base.KnownProjects) > 0 && !in.Base.KnownProjectSet.ValidFor(in.Base.KnownProjects) {
		in.Base.KnownProjectSet = settle.BindKnownProjectSet(in.Base.KnownProjects)
	}
	if !in.Base.MainSpaceNameSet.ValidFor(in.Base.MainSpaceNames) {
		in.Base.MainSpaceNameSet = settle.BindMainSpaceNameSet(in.Base.MainSpaceNames)
	}
	a := &auditor{
		in:        in,
		today:     strings.TrimSpace(in.Today),
		useClaims: useClaims,
		groups:    map[string][]string{},
		carriers:  map[string][]string{},
		corrIdx:   settle.NewApplicabilityCorrectionIndex(in.Log),
	}
	ids := make([]string, 0, len(in.Entries))
	for id, e := range in.Entries {
		if e != nil && e.Live() {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		g := settle.ApplicabilityGroupOf(id, in.GroupOf)
		if g == "" {
			continue
		}
		a.groups[g] = append(a.groups[g], id)
	}
	if len(in.CarrierGroups) > 0 {
		cids := make([]string, 0, len(in.CarrierGroups))
		for cid := range in.CarrierGroups {
			cids = append(cids, cid)
		}
		sort.Strings(cids)
		for _, cid := range cids {
			g := settle.ApplicabilityGroupOf(cid, in.GroupOf)
			if g == "" {
				continue
			}
			live := liveIDs(a, in.CarrierGroups[cid])
			if len(live) == 0 {
				continue
			}
			a.carriers[g] = liveIDs(a, append(a.carriers[g], live...))
		}
	}
	return a
}

// live returns the live entry with id, or nil.
func (a *auditor) live(id string) *entry.Entry {
	e := a.in.Entries[strings.TrimSpace(id)]
	if e == nil || !e.Live() {
		return nil
	}
	return e
}

// corrections are the entry's group corrections with their grade, selected
// through the shared alias-aware index selector. When claims_read is on, log
// order is preserved directly for two-grade claims reading; otherwise reading
// events are ordered ahead of user events for legacy ApplicabilityFromEntry
// replay while still honoring any resolved CarrierAliases.
func (a *auditor) corrections(id string) []settle.ClaimsCorrection {
	sel := a.corrIdx.SelectWithAliases(id, a.in.GroupOf, a.in.CarrierAliases)
	if a.useClaims || len(sel) == 0 {
		return sel
	}
	reading := make([]settle.ClaimsCorrection, 0, len(sel))
	user := make([]settle.ClaimsCorrection, 0, len(sel))
	for _, c := range sel {
		if c.Reading {
			reading = append(reading, c)
		} else {
			user = append(user, c)
		}
	}
	return append(reading, user...)
}

// reading reads one entry with its group corrections: persisted e.Claims when
// claims_read is on, or legacy-freeze nil otherwise.
func (a *auditor) reading(e *entry.Entry) settle.ClaimsReading {
	ctx := a.in.Base
	ctx.ID = e.ID
	ctx.Seed = e.Seed
	ctx.Corrections = a.corrections(e.ID)
	var stored *entry.Claims
	if a.useClaims {
		stored = e.Claims
		ctx.MainSpaceNames = settle.NormalizeMainSpaceNames(ctx.MainSpaceNames)
	}
	return settle.ReadEntryClaims(e, stored, entry.ClaimBirthChannel(e), ctx)
}

// match reads an entry at one session.
func (a *auditor) match(e *entry.Entry, f settle.SessionFacts) settle.MatchResult {
	return settle.MatchClaims(a.reading(e), f)
}

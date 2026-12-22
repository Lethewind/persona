package curate

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Thresholds that adapt to the user's amount of data (design 4.4). Every one counts chances (times the kind of
// situation came up) and active days (days with any source data for this user), never calendar time, so a user who
// works with Persona one day a week is not held back by the calendar and a heavy user does not take chance for habit.
// The quality gates (the abstract gate, 5.3) and the gates that widen what is decided for the user do not adapt.
const (
	recentActiveDays       = 20   // the window counter-examples are looked for in ("the last 4 weeks" before)
	shiftingShare          = 0.25 // of the chances in that window that went against an entry: it is shifting
	dormantActiveDays      = 90   // quiet this many active days: dormant for one-off / transient entries (matches ruleDormantDays)
	dormantEstablishedDays = 180  // quiet this many active days: dormant for established / durable entries
	stableMinDays          = 2    // a stable entry rests on at least this many active days
)

// StableK is how many consistent occurrences an entry needs to be stable, given n chances: 2 below 5 chances, 3 for
// 5 to 20, and 15% of the chances (at least 3) above 20.
func StableK(n int) int {
	switch {
	case n < 5:
		return 2
	case n <= 20:
		return 3
	}
	return max(3, int(math.Ceil(float64(n)*0.15)))
}

// occurrence is one (unit, day) an entry was seen in: what counts once (5.0 "one per entry, session and day").
type occurrence struct{ ref, day string }

// Tally is what an entry's counts rest on: the occurrences of its own evidence (or its members'), and those of the
// actions that went against it.
type Tally struct {
	For     []occurrence
	Against []occurrence
	Days    []string // active days with any occurrence, for or against
	Kinds   []string
	Refs    []string
}

// recentDays are the last n active days up to today (all days with data when the state has no active days yet).
func recentDays(s *store.State, today string, n int) []string {
	days := s.ActiveDays
	i := sort.SearchStrings(days, today)
	if i < len(days) && days[i] == today {
		i++
	}
	return days[max(0, i-n):i]
}

// quietDays counts the active days after last, up to today.
func quietDays(s *store.State, last, today string) int {
	if last == "" {
		return 0
	}
	n := 0
	for _, d := range s.ActiveDays {
		if d > last && d <= today {
			n++
		}
	}
	return n
}

// Decision of the thresholds for one entry, with the reason the page and the event log show.
type Decision struct {
	Status entry.Status
	Why    string
}

// Settle decides an entry's status as of today from its tally under the v0.5 three-clock lifecycle:
//   - Clock A (ClockGuardrail): rules, guardrails, cognitive patterns, and universal contracts NEVER transition to
//     Dormant from quiet active days alone (even after 365+ active days). They shift only on >=25% and >=3 recent
//     counter-examples (unless Pinned or hard seed).
//   - Clock B (ClockDeclaration): direct user declarations, stable portrait traits, confirmed fact/preference seeds,
//     and persistent entity facts stay awake without time-based dormancy unless they carry an explicit Expiring window
//     ("recent": 30 active days -> Dormant; "role": 90 active days -> review prompt).
//   - Clock C (ClockEphemeral): ephemeral items strictly exit active recall at 14 days and sleep at 30 days;
//     ops_runbook entries sleep at 60 days; behavioral hypotheses sleep after 90/180 active days (Rooted asks once).
//
// Retired entries and user-pinned ones keep what they have. ask says the weekly report should ask the user about it.
func Settle(s *store.State, e *entry.Entry, t Tally, today string) (d Decision, ask bool) {
	if e.Status == entry.Retired || !e.Live() && e.Status != "" {
		return Decision{e.Status, "not live"}, false
	}
	// History-era isolation: an entry whose evidence is entirely era=history must
	// never reach Stable through the legacy curate.Settle shortcuts — frequency
	// promotion, SelfFact/PersonFact, the durable flag, oneShot, or the Clock A
	// guardrail branch. The ONLY path that promotes a history-derived stable slot
	// is the pure settler in internal/settle (stable empty-slot fill with the era
	// mark), driven by the history executor. Mixed live+history entries are not
	// blocked here; their tally already excludes history occurrences via
	// HistoryFreeOccurrences.
	if s.EntryAllHistoryEvidence(e) {
		return Decision{Status: entry.Candidate, Why: "history-era evidence stays candidate outside the history-era settler path"}, false
	}
	clock := s.EntryClockOf(e)
	recent := recentDays(s, today, recentActiveDays)
	inRecent := func(o occurrence) bool { return len(recent) == 0 || o.day >= recent[0] && o.day <= today }
	var forRecent, againstRecent int
	for _, o := range t.For {
		if inRecent(o) {
			forRecent++
		}
	}
	for _, o := range t.Against {
		if inRecent(o) {
			againstRecent++
		}
	}
	hardSeed := e.Origin == entry.Seed && e.Seed != nil && e.Seed.Hard
	minCounters := 1
	if clock == entry.ClockGuardrail {
		minCounters = 3
	}
	if againstRecent >= minCounters && float64(againstRecent) >= shiftingShare*float64(forRecent+againstRecent) && !e.Pinned && !hardSeed {
		return Decision{entry.Shifting, "recent counter-examples"}, false
	}

	// Clock C explicit calendar decay windows: ephemeral 14d/30d, ops_runbook 60d.
	if clock == entry.ClockEphemeral && !e.Pinned {
		if entry.ShouldDormantEphemeral(e, today) {
			return Decision{entry.Dormant, "clock C ephemeral quiet for 30 days"}, false
		}
		if entry.ShouldDormantOpsRunbook(e, today) {
			return Decision{entry.Dormant, "clock C ops_runbook quiet for 60 days"}, false
		}
		if entry.EphemeralExpiredRecall(e, today) {
			return Decision{entry.Candidate, "clock C ephemeral exited active recall after 14 days"}, false
		}
	}

	confirmed := e.Pinned || userConfirmed(e)
	limit := dormantLimitWithState(s, e, t)

	// Explicit seed expiry windows ("role": 90d review prompt; "recent": 30d dormant) take precedence over the
	// generic quiet-days fallback so a role declaration asks for review rather than sleeping silently at 90d.
	if e.Origin == entry.Seed && seedExpired(s, e, today) {
		if e.Seed != nil && e.Seed.Expiring == "role" {
			return Decision{e.Status, "clock B role declaration period reached: ask once"}, !slices.Contains(e.Flags, flagAskedDormant)
		}
		return Decision{entry.Dormant, "a seed that dates (" + e.Seed.Expiring + ") with nothing new for its period"}, false
	}

	// Clock A (ClockGuardrail) never goes dormant from quiet days alone; Clock B permanent declarations stay awake
	// unless governed by an explicit Expiring window.
	if !clock.NeverTimeDormant() {
		permanentDecl := clock == entry.ClockDeclaration && !hasExplicitExpiring(e) && isPermanentDeclaration(s, e, confirmed)
		if !permanentDecl && quietDays(s, e.Last, today) >= limit {
			if confirmed || e.Origin == entry.SelfReport || e.Origin == entry.FromOnboarding {
				return Decision{e.Status, "quiet, confirmed: ask once"}, !slices.Contains(e.Flags, flagAskedDormant)
			}
			// A core principle (evidence in four ISO weeks, or a lasting cross-project principle) is not said again and
			// again: quiet days alone do not put it to sleep; the user is asked once, as for a confirmed one.
			if e.Status == entry.Stable && entry.Rooted(e, tallyDays(t)) {
				return Decision{e.Status, "quiet, rooted: ask once"}, !slices.Contains(e.Flags, flagAskedDormant)
			}
			return Decision{entry.Dormant, fmt.Sprintf("quiet for %d active days", limit)}, false
		}
	}

	if e.Origin == entry.Seed {
		// A seed: user-confirmed trust-level seeds take effect immediately while legacy
		// seeds (empty TrustLevel) wait for seedMinDays corroboration.
		if strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustUserConfirmed) {
			return Decision{entry.Stable, "user-confirmed seed"}, false
		}
		if strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustHypothesis) {
			if confirmed {
				return Decision{entry.Stable, "user-confirmed historical hypothesis"}, false
			}
			return Decision{entry.Candidate, "historical hypothesis awaiting user confirmation"}, false
		}
		days := map[string]bool{}
		for _, o := range t.For {
			days[o.day] = true
		}
		if len(days) >= seedMinDays {
			return Decision{entry.Stable, "a seed borne out by the user's own records"}, false
		}
		return Decision{entry.Candidate, "a seed waiting for the user's own records"}, false
	}
	if e.Origin == entry.SelfReport || e.Origin == entry.FromOnboarding {
		return Decision{entry.Stable, "the user's own words"}, false
	}
	if e.Pinned {
		return Decision{entry.Stable, "pinned"}, false
	}
	if clock == entry.ClockGuardrail {
		if e.Status == entry.Stable {
			return Decision{entry.Stable, "clock A guardrail: never time-dormant"}, false
		}
		if (entry.IsGuardrailExempt(e) || strings.EqualFold(strings.TrimSpace(e.Type), entry.LedgerKindGuardrail)) && hasDirectSelfEvidence(s, e) {
			return Decision{entry.Stable, "clock A guardrail directly stated by the user"}, false
		}
	}
	if e.Grain == entry.Action && oneShotWithState(s, e) {
		return Decision{entry.Stable, "proved once by a tool result or a quoted fact"}, false
	}
	if e.Grain == entry.Action && s.EntrySelfFact(e) {
		return Decision{entry.Stable, "a fact the user stated about themself"}, false
	}
	if e.Grain == entry.Action && s.EntryPersonFact(e) {
		return Decision{entry.Stable, "a fact or a promise on the person's or the user's own line"}, false
	}
	if e.Grain == entry.Action && slices.Contains(e.Flags, "durable") && slices.ContainsFunc(s.EntryEvidence(e), func(x entry.Evidence) bool {
		return x.Who == entry.WhoSelf && !entry.IsExcludedOwnerQuoteAllowSeed(x, s.QuoteHint(x.Ref), entry.ProfileDefault)
	}) {
		return Decision{entry.Stable, "the user said it holds from now on"}, false
	}
	n := len(t.For) + len(t.Against)
	if len(t.For) >= StableK(n) && againstRecent == 0 && len(t.Days) >= stableMinDays {
		return Decision{entry.Stable, "consistent often enough"}, false
	}
	return Decision{entry.Candidate, "not yet enough"}, false
}

// SettleWithMode dispatches to legacy Settle when mode is off/shadow and to
// settleScoped when applicability_merge is on.
func SettleWithMode(s *store.State, e *entry.Entry, t Tally, today, mode string) (Decision, bool) {
	if NormalizeApplicabilityMerge(mode) == ApplicabilityMergeOn {
		return settleScoped(s, e, t, today)
	}
	return Settle(s, e, t, today)
}

// SettleWithClaimsSource settles e using a pre-built ClaimsSource (carrying a
// pass-level O(1) ApplicabilityCorrectionIndex and hot+cold entry lookup).
func SettleWithClaimsSource(
	s *store.State,
	e *entry.Entry,
	t Tally,
	today, mergeMode string,
	src *exitline.ClaimsSource,
) (Decision, bool) {
	if src == nil || !src.Active() {
		return SettleWithMode(s, e, t, today, mergeMode)
	}
	if e.Status == entry.Retired || e.Deleted || e.MergedInto != "" {
		return Decision{e.Status, "not live"}, false
	}
	if s.EntryAllHistoryEvidence(e) {
		return Decision{Status: entry.Candidate, Why: "history-era evidence stays candidate outside the slot settler path"}, false
	}
	if today != "" {
		r, corr := ReadStateEntryClaimsWithSource(src, e)
		if _, expired, notYetStarted := settle.ClaimsEffectiveValidTime(r, corr, today); expired {
			return Decision{Status: entry.Retired, Why: "all claim groups expired"}, false
		} else if notYetStarted {
			return Decision{Status: entry.Candidate, Why: "claim group start not yet reached"}, false
		}
	}
	if NormalizeApplicabilityMerge(mergeMode) == ApplicabilityMergeOn {
		return settleScopedAfterTime(s, e, t, today)
	}
	return Settle(s, e, t, today)
}

// settleScoped settles an entry's lifecycle using only its own valid-time
// bounds via internal/settle (never retiring or sleeping by category/clock
// quiet days). Past explicit end -> Retired; before explicit start -> Candidate
// (matching settle_v2); entries whose supporting evidence or members were
// removed still fall back to Candidate just like legacy Settle.
func settleScoped(s *store.State, e *entry.Entry, t Tally, today string) (Decision, bool) {
	if e.Status == entry.Retired || e.Deleted || e.MergedInto != "" {
		return Decision{e.Status, "not live"}, false
	}
	if s.EntryAllHistoryEvidence(e) {
		return Decision{Status: entry.Candidate, Why: "history-era evidence stays candidate outside the history-era settler path"}, false
	}

	if today != "" {
		appIn := settle.ApplicabilityFromEntryWithEvidence(e, s.EntryEvidence(e), EntryLegacyDefaultGlobalInState(s, e), nil, nil)
		ta := settle.ComputeApplicability(appIn).Time
		if ta.Vt != nil {
			tp := settle.TimePoint(today)
			if !settle.Valid(ta.Vt, tp) {
				if strings.TrimSpace(ta.Vt.T) != "" && !settle.Valid(&entry.ValidTime{T: ta.Vt.T, P: ta.Vt.P}, tp) {
					return Decision{Status: entry.Retired, Why: "valid-time end reached"}, false
				}
				return Decision{Status: entry.Candidate, Why: "valid-time start not yet reached"}, false
			}
		}
	}
	return settleScopedAfterTime(s, e, t, today)
}

func settleScopedAfterTime(s *store.State, e *entry.Entry, t Tally, today string) (Decision, bool) {
	if !e.Live() && e.Status != "" {
		return Decision{e.Status, "not live"}, false
	}

	clock := s.EntryClockOf(e)
	recent := recentDays(s, today, recentActiveDays)
	inRecent := func(o occurrence) bool { return len(recent) == 0 || o.day >= recent[0] && o.day <= today }
	var forRecent, againstRecent int
	for _, o := range t.For {
		if inRecent(o) {
			forRecent++
		}
	}
	for _, o := range t.Against {
		if inRecent(o) {
			againstRecent++
		}
	}
	hardSeed := e.Origin == entry.Seed && e.Seed != nil && e.Seed.Hard
	minCounters := 1
	if clock == entry.ClockGuardrail {
		minCounters = 3
	}
	if againstRecent >= minCounters && float64(againstRecent) >= shiftingShare*float64(forRecent+againstRecent) && !e.Pinned && !hardSeed {
		return Decision{entry.Shifting, "recent counter-examples"}, false
	}

	confirmed := e.Pinned || userConfirmed(e)
	if e.Origin == entry.Seed {
		if strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustUserConfirmed) {
			return Decision{entry.Stable, "user-confirmed seed"}, false
		}
		if strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustHypothesis) {
			if confirmed {
				return Decision{entry.Stable, "user-confirmed historical hypothesis"}, false
			}
			return Decision{entry.Candidate, "historical hypothesis awaiting user confirmation"}, false
		}
		days := map[string]bool{}
		for _, o := range t.For {
			days[o.day] = true
		}
		if len(days) >= seedMinDays {
			return Decision{entry.Stable, "a seed borne out by the user's own records"}, false
		}
		return Decision{entry.Candidate, "a seed waiting for the user's own records"}, false
	}
	if e.Origin == entry.SelfReport || e.Origin == entry.FromOnboarding {
		return Decision{entry.Stable, "the user's own words"}, false
	}
	if e.Pinned {
		return Decision{entry.Stable, "pinned"}, false
	}
	if clock == entry.ClockGuardrail &&
		(entry.IsGuardrailExempt(e) || strings.EqualFold(strings.TrimSpace(e.Type), entry.LedgerKindGuardrail)) &&
		hasDirectSelfEvidence(s, e) {
		return Decision{entry.Stable, "clock A guardrail directly stated by the user"}, false
	}
	if e.Grain == entry.Action && oneShotWithState(s, e) {
		return Decision{entry.Stable, "proved once by a tool result or a quoted fact"}, false
	}
	if e.Grain == entry.Action && s.EntrySelfFact(e) {
		return Decision{entry.Stable, "a fact the user stated about themself"}, false
	}
	if e.Grain == entry.Action && s.EntryPersonFact(e) {
		return Decision{entry.Stable, "a fact or a promise on the person's or the user's own line"}, false
	}
	if e.Grain == entry.Action && slices.Contains(e.Flags, "durable") && slices.ContainsFunc(s.EntryEvidence(e), func(x entry.Evidence) bool {
		return x.Who == entry.WhoSelf && !entry.IsExcludedOwnerQuoteAllowSeed(x, s.QuoteHint(x.Ref), entry.ProfileDefault)
	}) {
		return Decision{entry.Stable, "the user said it holds from now on"}, false
	}
	n := len(t.For) + len(t.Against)
	if len(t.For) >= StableK(n) && againstRecent == 0 && len(t.Days) >= stableMinDays {
		return Decision{entry.Stable, "consistent often enough"}, false
	}
	return Decision{entry.Candidate, "not yet enough"}, false
}

// classifyQuietDormancyPrevented identifies entries that legacy Settle would
// put to sleep or remove from active recall due to category/clock quiet days
// while settleScoped keeps them live (neither Dormant nor Retired).
func classifyQuietDormancyPrevented(s *store.State, e *entry.Entry, legacyDec, scopedDec Decision) (string, bool) {
	if scopedDec.Status == entry.Dormant || scopedDec.Status == entry.Retired {
		return "", false
	}
	if legacyDec.Status == entry.Dormant {
		switch {
		case strings.Contains(legacyDec.Why, "clock C ephemeral quiet"):
			return "ephemeral_30d", true
		case strings.Contains(legacyDec.Why, "clock C ops_runbook quiet"):
			return "ops_runbook_60d", true
		case strings.HasPrefix(legacyDec.Why, "a seed that dates ("):
			exp := "unknown"
			if e != nil && e.Seed != nil && strings.TrimSpace(e.Seed.Expiring) != "" {
				exp = strings.TrimSpace(e.Seed.Expiring)
			}
			return "seed_" + exp, true
		case strings.HasPrefix(legacyDec.Why, "quiet for "):
			return "quiet_active_days:" + string(s.EntryClockOf(e)), true
		default:
			return "dormant_other:" + string(s.EntryClockOf(e)), true
		}
	}
	if legacyDec.Status == entry.Candidate && strings.Contains(legacyDec.Why, "clock C ephemeral exited active recall") {
		return "ephemeral_recall_14d", true
	}
	return "", false
}

func hasExplicitExpiring(e *entry.Entry) bool {
	return e != nil && e.Seed != nil && strings.TrimSpace(e.Seed.Expiring) != ""
}

func hasDirectSelfEvidence(s *store.State, e *entry.Entry) bool {
	if e == nil {
		return false
	}
	for _, ev := range s.EntryEvidence(e) {
		if entry.IsExcludedOwnerQuoteAllowSeed(ev, s.QuoteHint(ev.Ref), entry.ProfileDefault) {
			continue
		}
		if ev.Authority.IsDirectUser() || ev.Who == entry.WhoSelf {
			return true
		}
	}
	return false
}

func isPermanentDeclaration(s *store.State, e *entry.Entry, confirmed bool) bool {
	if e == nil {
		return false
	}
	if confirmed || e.Origin == entry.SelfReport || e.Origin == entry.FromOnboarding ||
		(e.Origin == entry.Seed && strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustUserConfirmed)) {
		return true
	}
	if e.MemoryClass == entry.ClassCoreProfile || e.MemoryClass == entry.ClassEntityDossier || entry.IsSkeletonPredicate(e.Predicate) {
		return true
	}
	if s.EntrySelfFact(e) || slices.Contains(e.Flags, "durable") {
		return true
	}
	if e.Status == entry.Stable && !e.Inferred && hasDirectSelfEvidence(s, e) {
		return true
	}
	return false
}

// seedMinDays: the active days of the user's own records a seed needs to be stable.
const seedMinDays = 1

// Seed expiry periods: what the user is doing now dates after recentSeedDays active days with
// nothing new, responsibilities after roleSeedDays; lasting identity, values and guardrails never by themselves.
const (
	recentSeedDays = 30
	roleSeedDays   = 90
)

// seedExpired: a dating seed with no occurrence of its own for its period of active days since it was confirmed (or
// last seen, when later).
func seedExpired(s *store.State, e *entry.Entry, today string) bool {
	if e.Seed == nil {
		return false
	}
	n := 0
	switch e.Seed.Expiring {
	case "recent":
		n = recentSeedDays
	case "role":
		n = roleSeedDays
	default:
		return false
	}
	since := e.Seed.Confirmed
	if e.Last > since {
		since = e.Last
	}
	return since != "" && quietDays(s, since, today) >= n
}

// oneShot: an action entry that one sighting proves: a pitfall and its fix shown by the tool results (② from a dug
// segment, 5.5), or a quoted fact about the world (⑤, kept with its single-source mark, 4.4).
func oneShot(e *entry.Entry) bool {
	return oneShotWithState(nil, e)
}

func oneShotWithState(s *store.State, e *entry.Entry) bool {
	if e == nil {
		return false
	}
	switch e.Facet {
	case entry.Tools:
		pitfall, fix := s.EntryPitfallFix(e)
		return slices.Contains(e.Kinds, entry.SrcTools) && pitfall != "" && fix != ""
	case entry.World:
		// A reported or explicitly third-party quote stays a candidate until it has the
		// corroboration ordinary world facts need: one ambient recording is not a direct
		// statement that proves the fact, and promoting it here also prevents the
		// recording-upgrade path from retiring the previous candidate version.
		return slices.ContainsFunc(s.EntryEvidence(e), func(x entry.Evidence) bool {
			return x.HasQuote() && !x.Reported && x.Authority != entry.AuthReportedByOther
		})
	}
	return false
}

func userConfirmed(e *entry.Entry) bool {
	for i := len(e.Verdicts) - 1; i >= 0; i-- {
		if e.Verdicts[i].By == "user" {
			return e.Verdicts[i].Mark == "right"
		}
	}
	return false
}

// dormantLimit returns how many quiet active days put e to sleep: established or durable entries (classes, abstracts,
// durable rules, self/person facts, or entries corroborated on multiple active days) stay awake for
// dormantEstablishedDays; one-off / transient entries go dormant after dormantActiveDays.
func dormantLimit(e *entry.Entry, t Tally) int {
	return dormantLimitWithState(nil, e, t)
}

func dormantLimitWithState(s *store.State, e *entry.Entry, t Tally) int {
	if e.Grain == entry.Class || e.Grain == entry.Abstract ||
		slices.Contains(e.Flags, "durable") ||
		s.EntrySelfFact(e) || s.EntryPersonFact(e) ||
		len(t.Days) >= stableMinDays || s.EntryActiveDaysCount(e) >= stableMinDays {
		return dormantEstablishedDays
	}
	return dormantActiveDays
}

// flagAskedDormant: the weekly report has asked the user once whether a quiet, confirmed entry still holds.
const flagAskedDormant = "asked_dormant"

// tallyDays are the days of t's own occurrences, for entry.Rooted.
func tallyDays(t Tally) []string {
	out := make([]string, 0, len(t.For))
	for _, o := range t.For {
		out = append(out, o.day)
	}
	return out
}

// ---------------------------------------------------------------------------
// History-era isolation predicates. The history executor stamps every evidence
// row of the entries it produces with entry.EraHistory. These predicates are
// the curate side of history-era isolation: history evidence never counts toward the
// user's active-day set and never feeds rule/trait frequency promotion. The slot
// adjudication half (volatile slots not turned, stable empty slots filled with
// a historical mark) lives in internal/settle/history_era.go.
// ---------------------------------------------------------------------------

// EvidenceIsHistory reports whether one evidence row carries the history lane's
// history-era stamp. The empty era (the live daily lane and every legacy row)
// is not history.
func EvidenceIsHistory(ev entry.Evidence) bool {
	return ev.Era == entry.EraHistory
}

// EntryAllHistoryEvidence reports whether e has at least one evidence row and
// every row is stamped era=history (the shape of an entry produced wholesale by
// the history executor). A mixed or unstamped entry returns false so the gate never
// isolates ordinary live entries by accident.
func EntryAllHistoryEvidence(e *entry.Entry) bool {
	if e == nil || len(e.Evidence) == 0 {
		return false
	}
	for _, ev := range e.Evidence {
		if ev.Era != entry.EraHistory {
			return false
		}
	}
	return true
}

// HistoryFreeOccurrences is occurrences(e) excluding history-era rows:
// distinct (ref, day) occurrences anchored only by non-history evidence rows.
// History-stamped rows are skipped, so a historical (unit, day) never counts as
// a live active day or as a recurrence for promotion. Dedup keeps the same
// "one per entry, session and day" semantics as occurrences.
func HistoryFreeOccurrences(e *entry.Entry) []occurrence {
	if e == nil {
		return nil
	}
	return HistoryFreeOccurrencesOf(e.Evidence)
}

// HistoryFreeOccurrencesInState is the lazy-evidence-aware equivalent of HistoryFreeOccurrences.
func HistoryFreeOccurrencesInState(s *store.State, e *entry.Entry) []occurrence {
	if e == nil {
		return nil
	}
	return HistoryFreeOccurrencesOf(s.EntryEvidence(e))
}

func HistoryFreeOccurrencesOf(evs []entry.Evidence) []occurrence {
	if len(evs) == 0 {
		return nil
	}
	var out []occurrence
	seen := map[occurrence]bool{}
	for _, ev := range evs {
		if ev.Era == entry.EraHistory {
			continue
		}
		o := occurrence{ref: ev.Ref, day: ev.Day}
		if ev.Day != "" && !seen[o] {
			seen[o] = true
			out = append(out, o)
		}
	}
	return out
}

// HistoryOnlyRuleOrTrait reports whether e is a v2 rule or trait whose
// entire evidence set is history-era. Such an entry must not reach Stable via
// the recurrence/frequency channel because historical repetitions of a rule-like
// or trait-like statement are dated past records, not current rules/traits.
func HistoryOnlyRuleOrTrait(e *entry.Entry) bool {
	return HistoryOnlyRuleOrTraitInState(nil, e)
}

// HistoryOnlyRuleOrTraitInState is HistoryOnlyRuleOrTrait using st.EntryAllHistoryEvidence
// in O(1) so serve-mode lazy entries are never truncated.
func HistoryOnlyRuleOrTraitInState(st *store.State, e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if e.Kind != entry.KindRule && e.Kind != entry.KindTrait {
		return false
	}
	return st.EntryAllHistoryEvidence(e)
}

// noteActiveDaysHistoryAware is the history-aware variant of Curator.noteActiveDays used
// by the streaming daily consolidation path: it inserts the distinct days of
// action entries' NON-history occurrences into the global state.ActiveDays set.
// History-era days are never inserted, so the one-pass 6-7 year backfill cannot
// move the live lane's recent-window, quiet-day or dormancy math. The history
// executor itself never invokes the daily active-day path.
func noteActiveDaysHistoryAware(s *store.State, day string) {
	if s == nil {
		return
	}
	add := func(d string) {
		if d == "" || len(d) != 10 {
			return
		}
		i := sort.SearchStrings(s.ActiveDays, d)
		if i < len(s.ActiveDays) && s.ActiveDays[i] == d {
			return
		}
		s.ActiveDays = slices.Insert(s.ActiveDays, i, d)
	}
	for _, e := range s.Entries {
		if e == nil || e.Grain != entry.Action || e.First > day {
			continue
		}
		for _, o := range HistoryFreeOccurrencesInState(s, e) {
			if o.day <= day {
				add(o.day)
			}
		}
	}
}

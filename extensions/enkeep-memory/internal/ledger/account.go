package ledger

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Accounting thresholds.
const (
	RecentViolationDays      = 14 // rolling window (inclusive) for RecentViol14d
	PromoteHardRecentViol    = 2  // RecentViol14d >= 2 triggers rule_promote_hard / rule_sharpen
	PromoteHardTotalViol     = 3  // ViolationCount >= 3 across >= 2 days also triggers rule_promote_hard
	PromoteHardTotalViolDays = 2  // distinct violation days paired with PromoteHardTotalViol
	// PromoteHardTotalRecencyDays bounds criterion (b): the cumulative >= 3 violations across >= 2 days only
	// escalate to [硬] while the latest violation on or before asOfDay is at most this many days old. A long-standing
	// issue that stayed quiet longer than this keeps its plain active status and does not take a [硬] slot.
	PromoteHardTotalRecencyDays = 60
	CounterDemoteWindowDays     = 20   // recent active days window for counter-example evaluation
	CounterDemoteMinCount       = 3    // Clock A requires >= 3 real counters
	CounterDemoteMinShare       = 0.25 // ... AND >= 25% share to demote active (or propose demote on hard)
	SameRuleTextJaccard         = 0.72 // deterministic fallback match threshold when ledger_ref is omitted
	MaxStoredSightings          = 40   // bound stored violation/counter event history per rule
)

// ObservationEvent is one normalized observation, correction, counter-example, or seed entering the ledger.
type ObservationEvent struct {
	EntryID         string   // L0 entry ID or seed identifier (deduplicated per rule)
	LedgerRef       string   // existing LedgerRule ID when matched by daily extraction or mapping
	Rel             string   // reinforce | violation | counter (empty infers from IsViolation)
	Kind            RuleKind // rule | guardrail | cognitive_pattern (default KindRule)
	Scope           string   // "global" | "project:<name>" | "runtime:<name>"
	Polarity        string   // act | check | communicate | route
	Text            string   // canonical rule wording
	CompactText     string   // optional compact wording
	Exception       string   // explicit exception clause, when stated
	Situation       string   // optional trigger situation clause for condition-action rendering
	ScenarioTags    []string // optional canonical entry.Scenarios codes (capped at entry.MaxScenarioTags)
	Day             string   // YYYY-MM-DD local date of the sighting
	Scene           string   // distinct scene token (e.g. "p:<project>", "s:<source>", or unit ref)
	Quote           string   // user's verbatim quote (used in proposals, never translated)
	Origin          string   // extracted | seed_confirmed | seed_hypothesis | user_authored | corroborated_clue
	Hard            bool     // explicit hard flag (seed_hard or user-confirmed hard)
	GuardrailExempt bool     // true for pure anti-misread interaction guardrails
	Categories      []string // sensitive categories when payload discloses private facts
	OriginSpace     string   // restricted space slug when applicable
	Subjects        []string // retrieval subjects for memory.entries
	IsViolation     bool     // true when sighting is a user correction / rule violation
	UserConfirmed   bool     // true when directly authored or confirmed by the user
	Provenance      string   // external provenance label (e.g. seed:<source>/<id>)

	// v0.6 provenance and safety metadata (all optional; zero values preserve legacy caller compatibility).
	Source             string                 // S1..S13 evidence source code
	EvidenceRef        string                 // exact backing evidence Ref (may differ from normalized Scene)
	EvidenceDay        string                 // exact backing evidence Day (YYYY-MM-DD, when from a backing row)
	EvidenceUnmatched  bool                   // true when no backing row matched the current sighting scope
	Speaker            string                 // per-message speaker label on the backing evidence row
	Era                string                 // evidence era on the backing evidence row (e.g. "history")
	Ch                 entry.Channel          // evidence channel on the backing evidence row (e.g. ChannelASR)
	SessionClass       entry.SessionClass     // direct_human | coding_agent | dispatched_task | meta_dev | scheduled
	Authority          entry.SpeakerAuthority // direct_self_statement | direct_self_correction | ...
	Role               string                 // user | assistant | ...
	Who                string                 // WhoSelf | person:<id> | ""
	Reported           bool                   // true when third-party reported speech
	SessionHint        entry.SessionQuoteHint // optional pre-resolved session hint when st is nil
	Workspace          string                 // optional workspace identifier
	Domain             string                 // work | life
	MemoryClassV06     entry.MemoryClass      // universal_contract | workflow_policy | env_procedure | ephemeral
	PermissionPolarity string                 // grant_or_relax | restrict_or_verify | neutral
	IsAdhocShell       bool                   // true when flagged as one-off incident shell

	// Explicit hard-rule cue provenance (shared across AccountFromEntry, map, and daily paths).
	// Emits a PropRulePromoteHard proposal (never StatusHard directly) only when all three
	// conditions hold: strict direct owner quote + root entry + independent explicitHardCue,
	// and the target rule clears IsRuleBlockedBySafetyGates.
	ExplicitHardCue         bool
	ExplicitHardCueRoot     bool
	ExplicitHardCueQuote    string
	explicitHardCueVerified bool
}

// AccountResult reports what Record changed and any high-leverage confirmation proposals generated.
type AccountResult struct {
	RuleID     string
	Created    bool
	Matched    bool
	Promoted   bool
	Demoted    bool
	Tombstoned bool
	Proposals  []RuleProposal
}

// Record deterministically accounts ev into s as of asOfDay (YYYY-MM-DD; defaults to ev.Day or UTC today)
// using DefaultPolicy() (shadow mode for auto-promotion; explicit user/seed confirmations take effect immediately).
func Record(s *State, ev ObservationEvent, asOfDay string) AccountResult {
	return RecordWithPolicy(s, ev, asOfDay, DefaultPolicy())
}

// RecordWithPolicy deterministically accounts ev into s as of asOfDay under pol:
//   - Checks shared lineage tombstones first so rejected lineages never resurrect;
//   - Canonicalizes event identity to (L0_ID, day, ref) with legacy bare-ID dedup so 3-path cross-replay never double-counts;
//   - Promotes a rule in-place in active mode only when this observation itself transitions the rule from
//     ineligible to eligible (leaving pre-existing eligible backlog rules for bounded batch re-evaluation).
func RecordWithPolicy(s *State, ev ObservationEvent, asOfDay string, pol Policy) AccountResult {
	return recordObservationWithPolicy(s, nil, nil, ev, asOfDay, pol)
}

// RecordWithStorePolicy is like RecordWithPolicy, supplying st so safety gates
// and session-hint lookups see the same store state across direct Record, map,
// and AccountFromEntry entry points without double-hydrating entries.
func RecordWithStorePolicy(s *State, st *store.State, ev ObservationEvent, asOfDay string, pol Policy) AccountResult {
	return recordObservationWithPolicy(s, st, nil, ev, asOfDay, pol)
}

// isChildMemberInStore reports whether id is listed as a member of any live
// parent entry in st.
func isChildMemberInStore(st *store.State, id string) bool {
	if st == nil || strings.TrimSpace(id) == "" {
		return false
	}
	for _, other := range st.Entries {
		if other == nil || !other.Live() || other.ID == id {
			continue
		}
		if slices.Contains(other.Members, id) {
			return true
		}
	}
	return false
}

func isRootEntryInStore(st *store.State, e *entry.Entry) bool {
	if !entry.IsRootEntryForExplicitHardCue(e) {
		return false
	}
	return !isChildMemberInStore(st, e.ID)
}

// PopulateExplicitHardCue evaluates the three-condition explicit hard-rule cue
// check on e (strict direct owner quote + root entry + independent
// explicitHardCue) and writes the result into ev so daily, map, and
// AccountFromEntry share one exact predicate.
func PopulateExplicitHardCue(st *store.State, e *entry.Entry, ev *ObservationEvent) {
	if ev == nil {
		return
	}
	ev.ExplicitHardCue = false
	ev.ExplicitHardCueRoot = false
	ev.ExplicitHardCueQuote = ""
	ev.explicitHardCueVerified = false
	if !isRootEntryInStore(st, e) {
		return
	}
	ev.ExplicitHardCueRoot = true
	var lookup entry.SessionHintLookup
	var quoteOf func(entry.Evidence) string
	if st != nil {
		lookup = st.QuoteHintLookup()
		quoteOf = st.QuoteOf
	}
	if q, ok := entry.FindRootEntryExplicitHardCueWithEvidence(e, st.EntryEvidence(e), lookup, quoteOf); ok {
		ev.ExplicitHardCue = true
		ev.ExplicitHardCueQuote = q
		ev.explicitHardCueVerified = true
	}
}

func (s *State) isPromoteHardBlocked(r *LedgerRule, st *store.State, evMemClass entry.MemoryClass) (bool, string) {
	if blocked, reason := s.IsRuleBlockedBySafetyGates(r, st); blocked {
		return true, reason
	}
	if !r.GuardrailExempt && !IsUserOrSeedConfirmed(r) {
		switch evMemClass {
		case entry.ClassEnvProcedure, entry.ClassOpsRunbook, entry.ClassEphemeral:
			return true, string(evMemClass)
		}
	}
	return false, ""
}

// mergeStricterSessionHint merges caller-provided and store-resolved session
// hints fail-closed: any untrusted session class, legacy revocation, persona
// dispatch, relay/origin taint, or weak task/todo Cwd on either side wins.
func mergeStricterSessionHint(caller, stHint entry.SessionQuoteHint) entry.SessionQuoteHint {
	out := caller
	switch {
	case stHint.SessionClass.IsUntrusted():
		out.SessionClass = stHint.SessionClass
	case !out.SessionClass.IsUntrusted() && stHint.StickyBy == entry.ReasonRevokedUnverifiedLegacy:
		out.SessionClass = ""
	case !out.SessionClass.Valid() && stHint.SessionClass.Valid():
		out.SessionClass = stHint.SessionClass
	}
	out.ByPersona = out.ByPersona || stHint.ByPersona
	out.FirstMsgOrigin = entry.StrongerFirstMsgOrigin(out.FirstMsgOrigin, stHint.FirstMsgOrigin)
	out.FirstMsgRelay = entry.StrongerFirstMsgRelay(out.FirstMsgRelay, stHint.FirstMsgRelay)
	if stHint.StickyBy == entry.ReasonRevokedUnverifiedLegacy || out.StickyBy == "" {
		out.StickyBy = stHint.StickyBy
	}
	if entry.HasWeakTaskTodoPath(stHint.Cwd) || out.Cwd == "" {
		out.Cwd = stHint.Cwd
	}
	if cls, reason, ok := entry.ExplicitAutomatedSessionOverride(caller, stHint); ok {
		out.SessionClass, out.StickyBy = cls, reason
	}
	return out
}

func resolveExplicitHardCueProposal(st *store.State, hydrateEntry *entry.Entry, ev ObservationEvent) (string, bool) {
	if hydrateEntry != nil && !isRootEntryInStore(st, hydrateEntry) {
		return "", false
	}
	if !ev.ExplicitHardCueRoot {
		return "", false
	}
	if ev.ExplicitHardCue {
		q := strings.TrimSpace(ev.ExplicitHardCueQuote)
		if q == "" {
			q = strings.TrimSpace(ev.Quote)
		}
		if !entry.MatchesExplicitHardCue(q) {
			return "", false
		}
		if ev.explicitHardCueVerified {
			return q, true
		}
		evRef := strings.TrimSpace(ev.EvidenceRef)
		if evRef == "" {
			evRef = strings.TrimSpace(ev.Scene)
		}
		hint := ev.SessionHint
		if st != nil && evRef != "" {
			hint = mergeStricterSessionHint(hint, st.QuoteHint(evRef))
		}
		eRow := entry.Evidence{
			Source:       ev.Source,
			Ref:          evRef,
			Day:          ev.Day,
			Speaker:      ev.Speaker,
			Era:          ev.Era,
			Ch:           ev.Ch,
			Who:          ev.Who,
			Role:         ev.Role,
			Reported:     ev.Reported,
			SessionClass: ev.SessionClass,
			Authority:    ev.Authority,
		}
		if entry.ExplicitHardCueEvidenceHit(eRow, hint, q) {
			return q, true
		}
		return "", false
	}
	// Fallback for direct Record/RecordWithPolicy callers that supply root + strict
	// evidence metadata on ObservationEvent without calling PopulateExplicitHardCue.
	if hydrateEntry != nil {
		return "", false
	}
	q := strings.TrimSpace(ev.ExplicitHardCueQuote)
	if q == "" {
		q = strings.TrimSpace(ev.Quote)
	}
	if q == "" {
		return "", false
	}
	evRef := strings.TrimSpace(ev.EvidenceRef)
	if evRef == "" {
		evRef = strings.TrimSpace(ev.Scene)
	}
	hint := ev.SessionHint
	if st != nil && evRef != "" {
		hint = mergeStricterSessionHint(hint, st.QuoteHint(evRef))
	}
	eRow := entry.Evidence{
		Source:       ev.Source,
		Ref:          evRef,
		Day:          ev.Day,
		Speaker:      ev.Speaker,
		Era:          ev.Era,
		Ch:           ev.Ch,
		Who:          ev.Who,
		Role:         ev.Role,
		Reported:     ev.Reported,
		SessionClass: ev.SessionClass,
		Authority:    ev.Authority,
	}
	if entry.ExplicitHardCueEvidenceHit(eRow, hint, q) {
		return q, true
	}
	return "", false
}

func (s *State) standingPromotionEligible(r *LedgerRule, st *store.State, asOf string) (bool, *PromotionBasis) {
	if r == nil || r.Status != StatusProposed {
		return false, nil
	}
	ok, basis, _ := s.MeetsSchemeA(r, st, asOf)
	return ok, basis
}

// grantHintBlockedByRestriction reports whether an existing polarity or the rule's own text
// classifies as restrictive, in which case an observation grant hint must not be adopted.
func grantHintBlockedByRestriction(existing, text string) bool {
	return existing == PermissionRestrictOrVerify ||
		entry.ClassifyPermissionPolarity(text, "") == PermissionRestrictOrVerify
}

// resolveObservationPermissionPolarity applies an observation hint without weakening an existing
// grant_or_relax rule. A grant hint is not adopted when the existing polarity or the rule's own
// text classifies as restrict_or_verify; other hints follow the normal classification precedence.
func resolveObservationPermissionPolarity(existing, text, hint string) string {
	if existing == PermissionGrantOrRelax {
		return existing
	}
	permPol := entry.ClassifyPermissionPolarity(text, hint)
	if permPol == PermissionGrantOrRelax && grantHintBlockedByRestriction(existing, text) {
		if existing == "" {
			if textPol := entry.ClassifyPermissionPolarity(text, ""); textPol == PermissionRestrictOrVerify {
				return textPol
			}
		}
		return existing
	}
	if permPol == PermissionGrantOrRelax || existing == "" {
		return permPol
	}
	return existing
}

func recordObservationWithPolicy(s *State, st *store.State, hydrateEntry *entry.Entry, ev ObservationEvent, asOfDay string, pol Policy) AccountResult {
	var res AccountResult
	if s == nil {
		return res
	}
	// Daily, weekly and replay callers share this boundary. A summary or dispatch
	// can be context, but cannot register a new occurrence of a personal rule.
	if ev.Authority == entry.AuthAutomatedDispatch || ev.Source == entry.SrcMemory || strings.HasPrefix(ev.EvidenceRef, "memory/") {
		return res
	}
	s.init()
	pol = pol.Normalized()
	ev.Text = strings.TrimSpace(ev.Text)
	if ev.Text == "" && strings.TrimSpace(ev.LedgerRef) == "" {
		return res
	}
	if ev.IsAdhocShell || entry.IsAdhocIncidentShellText(ev.Text) {
		return res
	}
	if ev.Origin == OriginCorroboratedClue && entry.IsAssistantReportingScriptText(ev.Text) {
		return res
	}
	day := dayPrefix(ev.Day)
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		asOf = day
	}
	if asOf == "" {
		asOf = time.Now().UTC().Format("2006-01-02")
	}
	if day == "" {
		day = asOf
	}
	kind := ev.Kind
	if !kind.Valid() {
		kind = KindRule
	}
	scope := normalizeScope(ev.Scope)
	rulePol := NormalizePolarity(ev.Polarity)
	rel := NormalizeRel(ev.Rel)
	if rel == "" {
		if ev.IsViolation {
			rel = RelViolation
		} else {
			rel = RelReinforce
		}
	}
	origin := strings.TrimSpace(ev.Origin)
	if origin == "" {
		origin = OriginExtracted
	}

	// 0. Shared lineage tombstone gate: rejected lineages never resurrect across rewordings or seed re-imports.
	baseEntryID := BaseEntryID(ev.EntryID)
	candRuleID := strings.TrimSpace(ev.LedgerRef)
	if candRuleID == "" && ev.Text != "" {
		candRuleID = RuleID(kind, scope, ev.Text)
	}
	// Resolve the explicit/text-derived target before applying the lineage gate so a confirmed-hard
	// rule is judged by its own rule-page retirement policy rather than by a shared evidence rejection.
	var gateRule *LedgerRule
	if strings.TrimSpace(ev.LedgerRef) != "" {
		gateRule = s.Resolve(ev.LedgerRef)
	}
	if gateRule == nil {
		gateRule = s.Resolve(candRuleID)
	}
	tombstoned := false
	if IsConfirmedHardRule(gateRule) {
		tombstoned = s.IsRuleTombstoned(gateRule)
	} else {
		tombstoned = s.IsLineageTombstoned(candRuleID, nonEmptySlice(baseEntryID), ev.Text) ||
			(ev.LedgerRef != "" && s.IsLineageTombstoned(ev.LedgerRef, nil, ""))
	}
	if tombstoned {
		existing := gateRule
		if existing == nil {
			existing = s.Resolve(candRuleID)
		}
		if existing != nil {
			existing.Status = StatusRetired
			existing.PendingPortraitRestore = nil
			res.RuleID = existing.ID
		} else {
			res.RuleID = candRuleID
		}
		res.Tombstoned = true
		return res
	}

	// 1. Resolve target rule: explicit LedgerRef (following MergedInto) > provenance > text match.
	r := findTargetRule(s, ev, kind, scope)
	if r != nil {
		if s.IsRuleTombstoned(r) {
			r.Status = StatusRetired
			r.PendingPortraitRestore = nil
			res.RuleID = r.ID
			res.Tombstoned = true
			return res
		}
		res.Matched = true
	} else {
		if ev.Text == "" {
			return res
		}
		id := RuleID(kind, scope, ev.Text)
		if existing := s.Resolve(id); existing != nil && existing.Status != StatusRetired {
			r = existing
			res.Matched = true
		} else {
			normTags := entry.NormalizeScenarioTags(ev.ScenarioTags)
			if len(normTags) == 0 {
				normTags = nil
			}
			r = &LedgerRule{
				ID:             id,
				Kind:           kind,
				Scope:          scope,
				Polarity:       rulePol,
				Text:           ev.Text,
				CompactText:    strings.TrimSpace(ev.CompactText),
				Exception:      strings.TrimSpace(ev.Exception),
				Situation:      clipRunes(strings.TrimSpace(ev.Situation), mapSituationMaxRunes),
				ScenarioTags:   normTags,
				Status:         initialStatus(kind, origin, ev.Hard, ev.UserConfirmed),
				Origin:         origin,
				FirstSeen:      day,
				LastEvidenceAt: day,
				Provenance:     strings.TrimSpace(ev.Provenance),
			}
			applyAuthorityMetadata(r, origin, ev.Hard, ev.UserConfirmed, day)
			applyGuardrailAndSensitivity(r, ev.GuardrailExempt, ev.Categories, ev.OriginSpace)
			s.Rules[r.ID] = r
			res.Created = true
		}
	}
	res.RuleID = r.ID

	// Snapshot eligibility BEFORE recording this observation so per-observation in-place promotion
	// fires only when this observation itself crosses the standing threshold (pre-existing
	// already-eligible backlog rules remain queued for bounded batch re-evaluation).
	wasStandingEligible := false
	if res.Matched {
		wasStandingEligible, _ = s.standingPromotionEligible(r, st, asOf)
	}

	// Upgrade metadata on matched rule without violating T0 UserEdited lock.
	if res.Matched {
		if r.Polarity == "" && rulePol != "" {
			r.Polarity = rulePol
		}
		if !r.UserEdited && r.Exception == "" && strings.TrimSpace(ev.Exception) != "" {
			r.Exception = strings.TrimSpace(ev.Exception)
		}
		if !r.UserEdited && !isSupervisorOwned(r) && r.CompactText == "" && strings.TrimSpace(ev.CompactText) != "" {
			r.CompactText = strings.TrimSpace(ev.CompactText)
		}
		if !r.UserEdited && strings.TrimSpace(r.Situation) == "" && strings.TrimSpace(ev.Situation) != "" {
			r.Situation = clipRunes(strings.TrimSpace(ev.Situation), mapSituationMaxRunes)
		}
		if len(entry.NormalizeScenarioTags(r.ScenarioTags)) == 0 {
			if normTags := entry.NormalizeScenarioTags(ev.ScenarioTags); len(normTags) > 0 {
				r.ScenarioTags = normTags
			}
		}
		if r.Provenance == "" && strings.TrimSpace(ev.Provenance) != "" {
			r.Provenance = strings.TrimSpace(ev.Provenance)
		}
		// A user-confirmed seed or direct user confirmation upgrades a matched proposed/active rule.
		if origin == OriginSeedConfirmed || origin == OriginUserAuthored || ev.UserConfirmed {
			supervisorOwned := isSupervisorOwned(r)
			if !supervisorOwned && (r.Status == StatusProposed || r.Status == StatusDemoted) {
				r.Status = StatusActive
				res.Promoted = true
			}
			if !supervisorOwned && ev.Hard && r.Status != StatusHard {
				r.Status = StatusHard
				res.Promoted = true
			}
			if !supervisorOwned {
				applyAuthorityMetadata(r, origin, ev.Hard, ev.UserConfirmed, day)
			}
		}
		if ev.GuardrailExempt && r.Kind == KindGuardrail {
			applyGuardrailAndSensitivity(r, true, ev.Categories, ev.OriginSpace)
		} else if r.Kind != KindRule && !r.GuardrailExempt {
			r.Categories = addSortedUnique(r.Categories, ev.Categories...)
			if r.OriginSpace == "" && strings.TrimSpace(ev.OriginSpace) != "" {
				r.OriginSpace = strings.TrimSpace(ev.OriginSpace)
			}
		}
	}
	r.Subjects = addUnique(r.Subjects, ev.Subjects...)

	// Update permission polarity conservatively: grant_or_relax can never be weakened automatically,
	// and restrictive existing values or rule text do not adopt a grant hint.
	r.PermissionPolarity = resolveObservationPermissionPolarity(r.PermissionPolarity, r.Text, ev.PermissionPolarity)
	if ev.MemoryClassV06 == entry.ClassWorkflowPolicy && r.ReviewBy == "" && asOf != "" {
		r.ReviewBy = dayAdd(asOf, WorkflowPolicyReviewDays)
	}

	// 2. Deterministic accumulator updates with unified canonical event identity (L0_ID, day, ref).
	scene := strings.TrimSpace(ev.Scene)
	evID := CanonicalSightingID(ev.EntryID, day, scene)
	if evID == "" {
		evID = syntheticSightingID(r.ID, rel, day, scene, ev.Quote, ev.Text)
	}

	switch rel {
	case RelCounter:
		cid := resolveLegacySightingID(r.CounterIDs, r.CounterDays, nil, baseEntryID, day, "", evID)
		r.CounterIDs = addUnique(r.CounterIDs, cid)
		r.CounterCount = max(r.CounterCount, len(r.CounterIDs))
		if day != "" {
			r.CounterDays = addSortedUnique(r.CounterDays, day)
		}
		r.CounterEvents = appendSighting(r.CounterEvents, SightingEvent{ID: cid, Day: day, Quote: clipRunes(ev.Quote, 140)})
	case RelViolation:
		// Compute verified direct provenance and canonical sighting day FIRST so
		// CanonicalSightingID, resolveLegacySightingID, violationKeyOwner,
		// ViolationDays, LastViolationAt, and ViolationEvents stay aligned on
		// the exact backing row's date and redacted-safe quote.
		resolvedQuote := ev.Quote
		if st != nil && resolvedQuote != "" {
			resolvedQuote = st.QuoteOf(entry.Evidence{Quote: resolvedQuote})
		}
		verifiedDirect := false
		if !ev.EvidenceUnmatched && origin != OriginCorroboratedClue &&
			ev.Who == entry.WhoSelf && strings.EqualFold(strings.TrimSpace(ev.Role), "user") {
			evRef := strings.TrimSpace(ev.EvidenceRef)
			if evRef == "" {
				evRef = scene
			}
			evDay := dayPrefix(ev.EvidenceDay)
			if evDay == "" {
				evDay = day
			}
			hint := ev.SessionHint
			if st != nil && evRef != "" {
				hint = mergeStricterSessionHint(hint, st.QuoteHint(evRef))
			}
			row := entry.Evidence{
				Source:       ev.Source,
				Ref:          evRef,
				Day:          evDay,
				Speaker:      ev.Speaker,
				Era:          ev.Era,
				Ch:           ev.Ch,
				Who:          ev.Who,
				Role:         ev.Role,
				Reported:     ev.Reported,
				SessionClass: ev.SessionClass,
				Authority:    ev.Authority,
				Quote:        resolvedQuote,
			}
			verifiedDirect = entry.IsDirectUserCorrectionEvidenceResolved(row, hint, resolvedQuote, true)
		}
		sightingDay := day
		if verifiedDirect {
			if evDay := dayPrefix(ev.EvidenceDay); evDay != "" && evDay < sightingDay {
				sightingDay = evDay
			}
		}
		violEvID := CanonicalSightingID(ev.EntryID, sightingDay, scene)
		if violEvID == "" {
			violEvID = syntheticSightingID(r.ID, rel, sightingDay, scene, resolvedQuote, ev.Text)
		}
		clippedQuote := clipRunes(resolvedQuote, 140)
		// A violation is both an evidence sighting showing the rule still applies and a recorded violation.
		eid := resolveLegacySightingID(r.EvidenceIDs, r.DistinctDays, r.DistinctScenes, baseEntryID, sightingDay, scene, violEvID)
		vid := resolveLegacySightingID(r.ViolationIDs, r.ViolationDays, r.DistinctScenes, baseEntryID, sightingDay, scene, violEvID)
		// One correction split into several L0 entries (e.g. a work and a life copy of the same message) carries the
		// same (day, quote): it is one violation and one evidence sighting, so reuse the stored event's ID for both.
		if owner := violationKeyOwner(r.ViolationEvents, SightingEvent{ID: vid, Day: sightingDay, Quote: clippedQuote}); owner != "" {
			vid = owner
			eid = owner
		}
		r.EvidenceIDs = addUnique(r.EvidenceIDs, eid)
		r.EvidenceCount = max(r.EvidenceCount, len(r.EvidenceIDs))
		r.ViolationIDs = addUnique(r.ViolationIDs, vid)
		r.ViolationCount = max(r.ViolationCount, len(r.ViolationIDs))
		if sightingDay != "" {
			r.DistinctDays = addSortedUnique(r.DistinctDays, sightingDay)
			r.ViolationDays = addSortedUnique(r.ViolationDays, sightingDay)
			if r.FirstSeen == "" || sightingDay < r.FirstSeen {
				r.FirstSeen = sightingDay
			}
			if sightingDay > r.LastEvidenceAt {
				r.LastEvidenceAt = sightingDay
			}
			if sightingDay > r.LastViolationAt {
				r.LastViolationAt = sightingDay
			}
		}
		if scene != "" {
			r.DistinctScenes = addSortedUnique(r.DistinctScenes, scene)
		}
		r.ViolationEvents = appendSighting(r.ViolationEvents, SightingEvent{
			ID:             vid,
			Day:            sightingDay,
			Quote:          clippedQuote,
			VerifiedDirect: verifiedDirect,
		})
		accumulateEventHydration(r, st.QuoteHintLookup(), ev, sightingDay, scene)
	default: // RelReinforce
		eid := resolveLegacySightingID(r.EvidenceIDs, r.DistinctDays, r.DistinctScenes, baseEntryID, day, scene, evID)
		r.EvidenceIDs = addUnique(r.EvidenceIDs, eid)
		r.EvidenceCount = max(r.EvidenceCount, len(r.EvidenceIDs))
		if day != "" {
			r.DistinctDays = addSortedUnique(r.DistinctDays, day)
			if r.FirstSeen == "" || day < r.FirstSeen {
				r.FirstSeen = day
			}
			if day > r.LastEvidenceAt {
				r.LastEvidenceAt = day
			}
		}
		if scene != "" {
			r.DistinctScenes = addSortedUnique(r.DistinctScenes, scene)
		}
		accumulateEventHydration(r, st.QuoteHintLookup(), ev, day, scene)
	}

	if hydrateEntry != nil {
		HydrateFromEntry(r, st, hydrateEntry)
	}

	// 3. Recompute rolling 14-day violation count.
	r.RecentViol14d = CountRecentViolations(r, asOf, RecentViolationDays)

	// 4. Unified tiered promotion engine (replaces legacy >=2 distinct-day auto-promotion).
	// Shadow mode (default) blocks automatic standing promotion; automatic violation-count
	// escalation to StatusHard is disabled and surfaced only via PropRulePromoteHard proposals.
	// Per-observation in-place promotion applies only when a single direct observation itself
	// crosses the bar; attaching an aggregate entry (Class or Abstract) without direct inline
	// evidence pulls in historical member provenance at once rather than representing a single
	// new observation, so standing promotion defers to bounded batch re-evaluation.
	isAggregateWithoutInlineEvidence := hydrateEntry != nil &&
		(hydrateEntry.Grain == entry.Class || hydrateEntry.Grain == entry.Abstract) &&
		st.EntryEvidenceCount(hydrateEntry) == 0
	if pol.IsActive() && !isAggregateWithoutInlineEvidence {
		if r.Status == StatusProposed && !wasStandingEligible {
			if ok, basis := s.standingPromotionEligible(r, st, asOf); ok {
				r.Status = StatusActive
				if r.ConfirmedBy == "" {
					r.ConfirmedBy = "evidence_auto"
				}
				if r.ConfirmedAt == "" {
					r.ConfirmedAt = asOf
				}
				r.PromotionBasis = basis
				if RuleMemoryClassV06(r, st) == entry.ClassWorkflowPolicy && asOf != "" {
					r.ReviewBy = dayAdd(asOf, WorkflowPolicyReviewDays)
				}
				res.Promoted = true
			}
		}
	}

	// 5. Generate high-leverage confirmation proposals.
	if res.Created && r.Kind == KindGuardrail && r.Status == StatusProposed {
		res.Proposals = append(res.Proposals, RuleProposal{
			Kind:   PropGuardrailNew,
			RuleID: r.ID,
			Title:  "确认新的防误读边界：" + clipRunes(r.EffectiveText(), 48),
			Detail: fmt.Sprintf("提炼到新的防误读边界（%s），确认后将进入常驻 [界] 保底槽。", r.ID),
			Quotes: nonEmptySlice(clipRunes(ev.Quote, 140)),
			Day:    asOf,
		})
	}
	promoteHardEmitted := false
	if rel == RelViolation {
		if r.Status != StatusHard && r.Status != StatusRetired {
			if MeetsHardViolationThreshold(r, asOf) {
				if blocked, _ := s.isPromoteHardBlocked(r, st, ev.MemoryClassV06); !blocked {
					res.Proposals = append(res.Proposals, RuleProposal{
						Kind:   PropRulePromoteHard,
						RuleID: r.ID,
						Title:  "升级为硬红线规则：" + clipRunes(r.EffectiveText(), 48),
						Detail: fmt.Sprintf("近 14 天违规 %d 次（累计 %d 次 / %d 天），建议升级为【硬】规则并优先进入常驻。",
							r.RecentViol14d, r.ViolationCount, len(r.ViolationDays)),
						Quotes: recentViolationQuotes(r, 3),
						Day:    asOf,
					})
					promoteHardEmitted = true
				}
			}
		} else if r.Status == StatusHard && r.RecentViol14d >= PromoteHardRecentViol {
			res.Proposals = append(res.Proposals, RuleProposal{
				Kind:   PropRuleSharpen,
				RuleID: r.ID,
				Title:  "强化硬红线规则措辞：" + clipRunes(r.EffectiveText(), 48),
				Detail: fmt.Sprintf("已是【硬】规则但近 14 天仍违规 %d 次，建议结合最新纠错原话强化措辞。", r.RecentViol14d),
				Quotes: recentViolationQuotes(r, 3),
				Day:    asOf,
			})
		}
	}
	if !promoteHardEmitted && r.Status != StatusHard && r.Status != StatusRetired {
		if cueQuote, ok := resolveExplicitHardCueProposal(st, hydrateEntry, ev); ok {
			if blocked, _ := s.isPromoteHardBlocked(r, st, ev.MemoryClassV06); !blocked {
				res.Proposals = append(res.Proposals, RuleProposal{
					Kind:   PropRulePromoteHard,
					RuleID: r.ID,
					Title:  "升级为硬红线规则：" + clipRunes(r.EffectiveText(), 48),
					Detail: fmt.Sprintf("本人直接原话在根条目中明确提出硬规则信号（%s），建议升级为【硬】规则并优先进入常驻。", r.ID),
					Quotes: nonEmptySlice(clipRunes(cueQuote, 140)),
					Day:    asOf,
				})
			}
		}
	}

	s.UpdatedAt = asOf
	return res
}

// resolveLegacySightingID prevents double-counting when a rule already stores a legacy bare L0 ID
// (from pre-v0.6 state) covering the exact same (baseID, day, scene) sighting.
func resolveLegacySightingID(existingIDs, existingDays, existingScenes []string, baseID, day, scene, canonicalID string) string {
	if baseID == "" || canonicalID == baseID {
		return canonicalID
	}
	if slices.Contains(existingIDs, canonicalID) {
		return canonicalID
	}
	if slices.Contains(existingIDs, baseID) && day != "" && slices.Contains(existingDays, day) {
		if scene == "" || len(existingScenes) == 0 || slices.Contains(existingScenes, scene) {
			return baseID
		}
	}
	return canonicalID
}

// accumulateEventHydration merges non-S6 user-quote ISO week and SceneType metadata carried on ev
// into r's v0.6 Hydrated* sets during real-time Record() calls.
func accumulateEventHydration(r *LedgerRule, hints entry.SessionHintLookup, ev ObservationEvent, day, scene string) {
	if r == nil {
		return
	}
	if day != "" {
		r.HydratedDays = addSortedUnique(r.HydratedDays, day)
	}
	if ev.EvidenceUnmatched {
		return
	}
	evRef := strings.TrimSpace(ev.EvidenceRef)
	if evRef == "" {
		evRef = scene
	}
	evDay := dayPrefix(ev.EvidenceDay)
	if evDay == "" {
		evDay = day
	}
	obsEv := entry.Evidence{
		Source:       ev.Source,
		Ref:          evRef,
		Day:          evDay,
		Speaker:      ev.Speaker,
		Era:          ev.Era,
		Ch:           ev.Ch,
		Role:         ev.Role,
		Who:          ev.Who,
		Reported:     ev.Reported,
		Authority:    ev.Authority,
		SessionClass: ev.SessionClass,
		Workspace:    ev.Workspace,
	}
	hint := mergeStricterSessionHint(ev.SessionHint, entry.LookupSessionHint(hints, evRef))
	if sc := entry.SceneTypeOfEvidenceWithHint(obsEv, hint); sc != "" {
		r.HydratedSceneTypes = addSortedUnique(r.HydratedSceneTypes, sc)
	}
	if entry.IsOwnerQuote(obsEv, hint, entry.ProfileDefault) {
		if w := entry.ISOWeekOfDay(evDay); w != "" {
			r.HydratedWeeks = addSortedUnique(r.HydratedWeeks, w)
		}
	}
}

func initialStatus(kind RuleKind, origin string, hard, userConfirmed bool) RuleStatus {
	if origin == OriginSeedHypothesis {
		return StatusProposed
	}
	if origin == OriginSeedConfirmed || origin == OriginUserAuthored || userConfirmed {
		if hard {
			return StatusHard
		}
		return StatusActive
	}
	if kind == KindGuardrail {
		return StatusProposed
	}
	return StatusProposed
}

func applyAuthorityMetadata(r *LedgerRule, origin string, hard, userConfirmed bool, day string) {
	switch {
	case origin == OriginSeedConfirmed:
		if r.ConfirmedBy == "" {
			r.ConfirmedBy = "seed"
		}
		if r.ConfirmedAt == "" {
			r.ConfirmedAt = day
		}
		if hard && r.HardReason == "" {
			r.HardReason = HardSeedHard
		}
	case origin == OriginUserAuthored || userConfirmed:
		r.ConfirmedBy = "user"
		if r.ConfirmedAt == "" {
			r.ConfirmedAt = day
		}
		if hard {
			r.HardReason = HardUserConfirmed
		}
	}
}

func applyGuardrailAndSensitivity(r *LedgerRule, wantExempt bool, cats []string, originSpace string) {
	// Rule rows keep their own payload-derived sensitivity handling. Observation categories and the
	// originating space describe the source event and must not be copied onto a KindRule aggregate.
	if r.Kind == KindRule {
		return
	}
	if r.Kind == KindGuardrail && wantExempt && len(cats) == 0 && len(entry.PayloadCategories(entry.Persona, r.Text)) == 0 {
		r.GuardrailExempt = true
		r.Categories = nil
		r.OriginSpace = ""
		return
	}
	r.Categories = addSortedUnique(r.Categories, cats...)
	if r.OriginSpace == "" {
		r.OriginSpace = strings.TrimSpace(originSpace)
	}
}

func findTargetRule(s *State, ev ObservationEvent, kind RuleKind, scope string) *LedgerRule {
	if ref := strings.TrimSpace(ev.LedgerRef); ref != "" {
		if r := s.Resolve(ref); r != nil && r.Status != StatusRetired {
			return r
		}
	}
	if prov := strings.TrimSpace(ev.Provenance); prov != "" {
		for _, r := range s.Sorted(nil) {
			if r.MergedInto == "" && r.Status != StatusRetired && r.Provenance == prov {
				return r
			}
		}
	}
	if ev.Text == "" {
		return nil
	}
	evSet := norm.NewBigramSet(ev.Text)
	q := evSet.Canon()
	var best *LedgerRule
	bestSim := SameRuleTextJaccard
	for _, r := range s.Sorted(func(r *LedgerRule) bool {
		return r.MergedInto == "" && r.Status != StatusRetired && r.Kind == kind && normalizeScope(r.Scope) == scope
	}) {
		textSet, compactSet := norm.NewBigramSet(r.Text), norm.NewBigramSet(r.CompactText)
		if q != "" && (textSet.Canon() == q || compactSet.Canon() == q) {
			return r
		}
		sim := norm.JaccardSets(textSet, evSet)
		if r.CompactText != "" {
			if cs := norm.JaccardSets(compactSet, evSet); cs > sim {
				sim = cs
			}
		}
		if sim >= bestSim {
			best, bestSim = r, sim
		}
	}
	return best
}

func syntheticSightingID(ruleID, rel, day, scene, quote, text string) string {
	return fmt.Sprintf("syn:%s:%s:%s:%s", rel, day, RuleID(KindRule, scene, quote+"|"+text), ruleID)
}

// mergeSightingFields merges incoming ev into dst monotonically without ever
// downgrading VerifiedDirect or splicing an unverified quote/day onto a verified
// sighting.
func mergeSightingFields(dst *SightingEvent, ev SightingEvent) {
	if dst == nil {
		return
	}
	if dst.VerifiedDirect {
		if !ev.VerifiedDirect {
			return
		}
		if dst.Day == "" && ev.Day != "" {
			dst.Day = ev.Day
		}
		if ev.Quote != "" && (dst.Quote == "" || (!entry.HasDirectCorrectionCue(dst.Quote) && entry.HasDirectCorrectionCue(ev.Quote))) {
			dst.Quote = ev.Quote
		}
		return
	}
	if ev.VerifiedDirect {
		dst.VerifiedDirect = true
		if ev.Quote != "" {
			dst.Quote = ev.Quote
		}
		if ev.Day != "" {
			dst.Day = ev.Day
		}
		return
	}
	if dst.Quote == "" && ev.Quote != "" {
		dst.Quote = ev.Quote
	}
	if dst.Day == "" && ev.Day != "" {
		dst.Day = ev.Day
	}
}

func appendSightingUnbounded(events []SightingEvent, ev SightingEvent) []SightingEvent {
	for i := range events {
		if events[i].ID == ev.ID {
			mergeSightingFields(&events[i], ev)
			return events
		}
	}
	return append(events, ev)
}

func appendSighting(events []SightingEvent, ev SightingEvent) []SightingEvent {
	events = appendSightingUnbounded(events, ev)
	if len(events) > MaxStoredSightings {
		events = slices.Clone(events[len(events)-MaxStoredSightings:])
	}
	return events
}

// violationEventKey is the identity of one violation: (day, norm.Q(quote)) when the quote normalizes to
// something, else the event ID. Two L0 entries split from one correction share the key; two different
// corrections on the same day do not.
func violationEventKey(ev SightingEvent) string {
	if q := norm.Q(ev.Quote); q != "" {
		return "q|" + ev.Day + "|" + q
	}
	return "id|" + ev.ID
}

// violationKeyOwner returns the ID of a stored event that has ev's (day, quote) key under another ID, or "".
func violationKeyOwner(events []SightingEvent, ev SightingEvent) string {
	key := violationEventKey(ev)
	if strings.HasPrefix(key, "id|") {
		return ""
	}
	for _, e := range events {
		if e.ID != ev.ID && violationEventKey(e) == key {
			return e.ID
		}
	}
	return ""
}

// duplicateViolationEvents counts stored violation events whose (day, quote) key an earlier event already has.
func duplicateViolationEvents(events []SightingEvent) int {
	seen := make(map[string]bool, len(events))
	dup := 0
	for _, ev := range events {
		k := violationEventKey(ev)
		if seen[k] {
			dup++
			continue
		}
		seen[k] = true
	}
	return dup
}

// UniqueViolationEvents counts events with distinct (day, quote) keys.
func UniqueViolationEvents(events []SightingEvent) int {
	return len(events) - duplicateViolationEvents(events)
}

// EffectiveViolationCount is r's violation count with repeated (day, quote) events counted once. It is pure,
// so ledgers stored before the dedup (an inflated violation_count and duplicate violation_events) read right.
func EffectiveViolationCount(r *LedgerRule) int {
	if r == nil {
		return 0
	}
	n := max(r.ViolationCount, len(r.ViolationIDs)) - duplicateViolationEvents(r.ViolationEvents)
	return max(n, 0)
}

// NormalizeViolations rewrites r's stored violations on the (day, quote) identity: it drops repeated events, the
// IDs only those repeats carried, and sets ViolationCount to EffectiveViolationCount. It reports how many events
// it dropped; a second call drops none.
func NormalizeViolations(r *LedgerRule) int {
	if r == nil || len(r.ViolationEvents) == 0 {
		return 0
	}
	eff := EffectiveViolationCount(r)
	seenIdx := make(map[string]int, len(r.ViolationEvents))
	kept := r.ViolationEvents[:0:0]
	keptIDs := map[string]bool{}
	var dropped []string
	for _, ev := range r.ViolationEvents {
		k := violationEventKey(ev)
		if idx, dup := seenIdx[k]; dup {
			mergeSightingFields(&kept[idx], ev)
			dropped = append(dropped, ev.ID)
			continue
		}
		seenIdx[k] = len(kept)
		kept = append(kept, ev)
		keptIDs[ev.ID] = true
	}
	if len(dropped) == 0 {
		r.ViolationCount = max(r.ViolationCount, len(r.ViolationIDs))
		return 0
	}
	r.ViolationEvents = kept
	ids := r.ViolationIDs[:0:0]
	for _, id := range r.ViolationIDs {
		if slices.Contains(dropped, id) && !keptIDs[id] {
			continue
		}
		ids = append(ids, id)
	}
	r.ViolationIDs = ids
	r.ViolationCount = max(eff, len(r.ViolationIDs))
	return len(dropped)
}

// NormalizeViolationCounts applies NormalizeViolations to every rule of s and refreshes RecentViol14d as of
// asOfDay; it reports how many duplicate events it dropped.
func NormalizeViolationCounts(s *State, asOfDay string) int {
	if s == nil {
		return 0
	}
	n := 0
	for _, r := range s.Rules {
		if r == nil {
			continue
		}
		n += NormalizeViolations(r)
	}
	RecomputeRecentViolations(s, asOfDay)
	return n
}

// CountRecentViolations deterministically counts violation sightings within the inclusive rolling window
// [asOfDay-(windowDays-1), asOfDay]. Uses ViolationEvents when recorded (one per (day, quote) key) and falls
// back to ViolationDays.
func CountRecentViolations(r *LedgerRule, asOfDay string, windowDays int) int {
	if r == nil {
		return 0
	}
	if windowDays <= 0 {
		windowDays = RecentViolationDays
	}
	asOf := strings.TrimSpace(asOfDay)
	if asOf == "" {
		asOf = r.LastViolationAt
	}
	if asOf == "" {
		asOf = r.LastEvidenceAt
	}
	if asOf == "" {
		return 0
	}
	from := dayAdd(asOf, -(windowDays - 1))
	if len(r.ViolationEvents) > 0 {
		seen := map[string]bool{}
		for _, ev := range r.ViolationEvents {
			if ev.Day != "" && ev.Day >= from && ev.Day <= asOf {
				seen[violationEventKey(ev)] = true
			}
		}
		return len(seen)
	}
	n := 0
	for _, d := range r.ViolationDays {
		if d >= from && d <= asOf {
			n++
		}
	}
	return n
}

// RecomputeRecentViolations refreshes RecentViol14d across all rules in s as of asOfDay.
func RecomputeRecentViolations(s *State, asOfDay string) {
	if s == nil {
		return
	}
	for _, r := range s.Rules {
		if r == nil {
			continue
		}
		r.RecentViol14d = CountRecentViolations(r, asOfDay, RecentViolationDays)
	}
}

func recentViolationQuotes(r *LedgerRule, limit int) []string {
	var out []string
	for i := len(r.ViolationEvents) - 1; i >= 0 && len(out) < limit; i-- {
		q := strings.TrimSpace(r.ViolationEvents[i].Quote)
		if q != "" && !slices.Contains(out, q) {
			out = append(out, q)
		}
	}
	return out
}

func nonEmptySlice(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return []string{strings.TrimSpace(s)}
}

// EvaluateCounters enforces Clock A counter-example demotion:
//   - Ledger rules NEVER transition to dormant from quiet days alone;
//   - When recent 20 active days have >= 3 real counter-examples representing >= 25% of sightings:
//   - StatusActive transitions to StatusDemoted;
//   - StatusHard is NOT auto-demoted; instead a rule_reconcile confirmation proposal is emitted.
func EvaluateCounters(r *LedgerRule, activeDays []string, asOfDay string) (demoted bool, prop *RuleProposal) {
	if r == nil || r.MergedInto != "" || r.Status == StatusRetired || r.Status == StatusDemoted {
		return false, nil
	}
	if r.CounterCount < CounterDemoteMinCount {
		return false, nil
	}
	cutoff := recentActiveCutoff(activeDays, asOfDay, CounterDemoteWindowDays)
	recentCounters := countSightingsSince(r.CounterEvents, r.CounterDays, cutoff, asOfDay)
	if recentCounters < CounterDemoteMinCount {
		return false, nil
	}
	recentEv := countDaysSince(r.DistinctDays, cutoff, asOfDay)
	if recentEv == 0 && len(r.ViolationEvents) > 0 {
		recentEv = countSightingsSince(r.ViolationEvents, r.ViolationDays, cutoff, asOfDay)
	}
	total := recentEv + recentCounters
	if total == 0 || float64(recentCounters) < CounterDemoteMinShare*float64(total) {
		return false, nil
	}
	if r.Status == StatusHard || isSupervisorOwned(r) {
		title := "主管定过的规矩出现多条反例，是否调整：" + clipRunes(r.EffectiveText(), 42)
		if r.Status == StatusHard {
			title = "硬红线规则出现多条反例，是否降级：" + clipRunes(r.EffectiveText(), 42)
		}
		return false, &RuleProposal{
			Kind:   PropRuleReconcile,
			RuleID: r.ID,
			Title:  title,
			Detail: fmt.Sprintf("近 %d 活跃日内出现 %d 条反例（占比 %.0f%%），硬规则和主管决定的规矩不会自动降级；过期默认维持生效。",
				CounterDemoteWindowDays, recentCounters, float64(recentCounters)*100/float64(total)),
			Day: asOfDay,
		}
	}
	if r.Status == StatusActive {
		r.Status = StatusDemoted
		return true, nil
	}
	return false, nil
}

func recentActiveCutoff(activeDays []string, asOfDay string, n int) string {
	if len(activeDays) == 0 || n <= 0 {
		return ""
	}
	i := sort.SearchStrings(activeDays, asOfDay)
	if i < len(activeDays) && activeDays[i] == asOfDay {
		i++
	}
	if i == 0 {
		return ""
	}
	start := i - n
	if start < 0 {
		start = 0
	}
	return activeDays[start]
}

func countSightingsSince(events []SightingEvent, days []string, cutoff, asOf string) int {
	inWin := func(d string) bool {
		if d == "" {
			return false
		}
		if cutoff != "" && d < cutoff {
			return false
		}
		if asOf != "" && d > asOf {
			return false
		}
		return true
	}
	if len(events) > 0 {
		n := 0
		for _, ev := range events {
			if inWin(ev.Day) {
				n++
			}
		}
		return n
	}
	n := 0
	for _, d := range days {
		if inWin(d) {
			n++
		}
	}
	return n
}

func countDaysSince(days []string, cutoff, asOf string) int {
	n := 0
	for _, d := range days {
		if d == "" {
			continue
		}
		if cutoff != "" && d < cutoff {
			continue
		}
		if asOf != "" && d > asOf {
			continue
		}
		n++
	}
	return n
}

// AccountFromEntry translates an L0 entry into an ObservationEvent and records it in s.
func AccountFromEntry(s *State, e *entry.Entry, rel, asOfDay string) AccountResult {
	return AccountFromEntryWith(s, nil, e, rel, asOfDay)
}

// AccountFromEntryWith is like AccountFromEntry, resolving externalized Evidence quotes via st when provided.
func AccountFromEntryWith(s *State, st *store.State, e *entry.Entry, rel, asOfDay string) AccountResult {
	return AccountFromEntryWithPolicy(s, st, e, rel, asOfDay, DefaultPolicy())
}

// AccountFromEntryWithPolicy accounts an L0 entry into s under pol and hydrates multi-day/week/scene-type
// sets into Hydrated* without mutating legacy DistinctDays or double-counting sightings.
func AccountFromEntryWithPolicy(s *State, st *store.State, e *entry.Entry, rel, asOfDay string, pol Policy) AccountResult {
	return accountFromEntryWithPolicyOpts(s, st, e, rel, asOfDay, pol, true)
}

type entryObservationOverride struct {
	evidence *entry.Evidence
	quote    string
	ruleID   string
	day      string
}

// AccountEntryToRuleWithPolicy accounts an entry through the normal builder but
// forces an explicit target instead of text/provenance matching.
func AccountEntryToRuleWithPolicy(s *State, st *store.State, e *entry.Entry, rel, asOfDay string, pol Policy, ruleID string) AccountResult {
	return accountFromEntryWithPolicyOpts(s, st, e, rel, asOfDay, pol, true, entryObservationOverride{ruleID: ruleID})
}

// AccountEvidenceToRuleWithPolicy replays one exact backing evidence row through
// the same observation builder and forces its ledger target.
func AccountEvidenceToRuleWithPolicy(s *State, st *store.State, e *entry.Entry, ev entry.Evidence, quote, rel, asOfDay, ruleID string) AccountResult {
	return accountFromEntryWithPolicyOpts(s, st, e, rel, asOfDay, DefaultPolicy(), true,
		entryObservationOverride{evidence: &ev, quote: quote, ruleID: ruleID, day: dayPrefix(ev.Day)})
}

func accountFromEntryWithPolicyOpts(s *State, st *store.State, e *entry.Entry, rel, asOfDay string, pol Policy, deriveScenarioTags bool, overrides ...entryObservationOverride) AccountResult {
	if s == nil || e == nil || !e.Live() {
		return AccountResult{}
	}
	kind := RuleKindOfEntry(e)
	scope := entryScopeString(e)
	origin := OriginExtracted
	userConfirmed := entry.IsTrueUserOwned(e)
	switch {
	case e.Origin == entry.SelfReport || e.Origin == entry.FromOnboarding:
		origin = OriginUserAuthored
		userConfirmed = true
	case e.Origin == entry.Seed:
		if strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustHypothesis) {
			origin = OriginSeedHypothesis
			userConfirmed = false
		} else {
			origin = OriginSeedConfirmed
			userConfirmed = true
		}
	case entry.IsAssistantNote(e.Origin):
		origin = OriginCorroboratedClue
		userConfirmed = false
	}

	isViolation := (e.Facet == entry.Interaction || e.Facet == entry.Judgement || e.Facet == entry.Workflow || e.Facet == entry.Tools) &&
		strings.EqualFold(e.Type, "correction")
	effectiveRel := NormalizeRel(rel)
	if effectiveRel == "" && isViolation {
		effectiveRel = RelViolation
	}
	var latestEv entry.Evidence
	var quote string
	var override entryObservationOverride
	if len(overrides) > 0 {
		override = overrides[0]
	}
	if override.evidence != nil {
		latestEv, quote = *override.evidence, override.quote
	} else if effectiveRel == RelViolation {
		latestEv, quote, _ = SelectObservationEvidence(st, e, "", "")
	} else {
		var matched bool
		latestEv, quote, matched = SelectObservationEvidence(st, e, "", dayPrefix(e.Last))
		if !matched {
			latestEv, quote, _ = SelectObservationEvidence(st, e, "", "")
		}
	}
	day := dayPrefix(e.Last)
	if override.day != "" {
		day = override.day
	} else if day == "" {
		day = dayPrefix(latestEv.Day)
	}
	datelessMultiRow := st.EntryEvidenceCount(e) > 1 && dayPrefix(latestEv.Day) == "" && dayPrefix(e.Last) != ""
	scene := strings.TrimSpace(latestEv.Ref)
	if scope != "global" && scene == "" {
		scene = scope
	}
	hard := (e.Seed != nil && e.Seed.Hard && origin == OriginSeedConfirmed) || e.Pinned

	var scenarioTags []string
	if deriveScenarioTags {
		scenarioTags = entry.DeriveEntryScenarioTags(e)
	}
	if len(overrides) == 0 {
		override.ruleID = e.LedgerRef
	}
	obs := ObservationEvent{
		EntryID:            e.ID,
		LedgerRef:          override.ruleID,
		Rel:                rel,
		Kind:               kind,
		Scope:              scope,
		Text:               e.Shown(),
		Exception:          e.Exception,
		Situation:          strings.TrimSpace(e.Situation),
		ScenarioTags:       scenarioTags,
		Day:                day,
		Scene:              scene,
		Quote:              quote,
		Origin:             origin,
		Hard:               hard,
		GuardrailExempt:    entry.IsGuardrailExempt(e),
		Categories:         e.Cats(),
		OriginSpace:        e.OriginSpace,
		IsViolation:        isViolation,
		UserConfirmed:      userConfirmed,
		Source:             latestEv.Source,
		EvidenceRef:        latestEv.Ref,
		EvidenceDay:        dayPrefix(latestEv.Day),
		EvidenceUnmatched:  datelessMultiRow,
		Speaker:            latestEv.Speaker,
		Era:                latestEv.Era,
		Ch:                 latestEv.Ch,
		SessionClass:       latestEv.SessionClass,
		Authority:          latestEv.Authority,
		Role:               latestEv.Role,
		Who:                latestEv.Who,
		Reported:           latestEv.Reported,
		SessionHint:        st.QuoteHint(latestEv.Ref),
		Workspace:          latestEv.Workspace,
		Domain:             e.Domain,
		MemoryClassV06:     entry.ClassifyMemoryClassV06(e),
		PermissionPolarity: entry.ClassifyEntryPermissionPolarity(e, ""),
		IsAdhocShell:       entry.IsAdhocIncidentShell(e),
	}
	PopulateExplicitHardCue(st, e, &obs)
	return recordObservationWithPolicy(s, st, e, obs, asOfDay, pol)
}

// SelectObservationEvidence selects a single self-contained backing evidence row
// and that exact row's resolved quote from e so provenance fields and Quote are
// never combined across different rows. When ref or day is non-empty it scopes
// selection to rows matching (ref, day) and sets matchedScope=true only when at
// least one row matches that scope.
func SelectObservationEvidence(st *store.State, e *entry.Entry, ref, day string) (ev entry.Evidence, quote string, matchedScope bool) {
	if e == nil {
		return entry.Evidence{}, "", false
	}
	evs := st.EntryEvidence(e)
	if len(evs) == 0 {
		return entry.Evidence{}, "", false
	}
	quoteOf := func(row entry.Evidence) string {
		if st != nil {
			return strings.TrimSpace(st.QuoteOf(row))
		}
		return strings.TrimSpace(row.Quote)
	}
	hintOf := func(rowRef string) entry.SessionQuoteHint {
		if st != nil {
			return st.QuoteHint(rowRef)
		}
		return entry.SessionQuoteHint{}
	}
	pickBest := func(rows []entry.Evidence) (entry.Evidence, string) {
		// 1. Prefer the row whose own provenance and resolved quote verify as
		// direct user correction evidence, breaking ties by greatest non-empty
		// day and then latest index so a backfilled or dateless row never hides
		// a newer dated verified correction.
		bestIdx := -1
		bestDay := ""
		bestQuote := ""
		for i := len(rows) - 1; i >= 0; i-- {
			r := rows[i]
			q := quoteOf(r)
			if !entry.IsDirectUserCorrectionEvidenceResolved(r, hintOf(r.Ref), q, true) {
				continue
			}
			rd := dayPrefix(r.Day)
			if bestIdx == -1 || (rd != "" && (bestDay == "" || rd > bestDay)) {
				bestIdx = i
				bestDay = rd
				bestQuote = q
			}
		}
		if bestIdx >= 0 {
			return rows[bestIdx], bestQuote
		}
		// 2. Otherwise prefer the latest owner quote row that has its own non-empty quote.
		for i := len(rows) - 1; i >= 0; i-- {
			r := rows[i]
			if q := quoteOf(r); q != "" && entry.IsOwnerQuote(r, hintOf(r.Ref), entry.ProfileDefault) {
				return r, q
			}
		}
		// 3. Otherwise prefer the latest owner quote row with its own (empty) quote,
		// never borrowing a quote from a different non-owner or untrusted row.
		for i := len(rows) - 1; i >= 0; i-- {
			r := rows[i]
			if entry.IsOwnerQuote(r, hintOf(r.Ref), entry.ProfileDefault) {
				return r, ""
			}
		}
		// 4. Otherwise fall back to the latest row with a non-empty quote.
		for i := len(rows) - 1; i >= 0; i-- {
			r := rows[i]
			if q := quoteOf(r); q != "" {
				return r, q
			}
		}
		// 5. Finally return the latest row with empty quote.
		return rows[len(rows)-1], ""
	}

	wantRef := strings.TrimSpace(ref)
	wantDay := dayPrefix(day)
	if wantRef != "" || wantDay != "" {
		var scoped []entry.Evidence
		for _, r := range evs {
			if (wantRef == "" || strings.TrimSpace(r.Ref) == wantRef) &&
				(wantDay == "" || dayPrefix(r.Day) == wantDay) {
				scoped = append(scoped, r)
			}
		}
		if len(scoped) > 0 {
			chosen, q := pickBest(scoped)
			return chosen, q, true
		}
		chosen, q := pickBest(evs)
		return chosen, q, false
	}
	chosen, q := pickBest(evs)
	return chosen, q, true
}

// AbsorbSeed absorbs a seed rule or guardrail into the ledger under the v0.5 two-tier seed protocol:
//   - user_confirmed: guardrail -> StatusActive (GuardrailExempt when non-sensitive); rule -> StatusHard (if hard) or StatusActive;
//   - hypothesis: ALWAYS StatusProposed (0 resident injection until user confirmation).
func AbsorbSeed(s *State, seedEntryID, seedKind, text, scope, polarity, confirmed, provenance string, hard, isHypothesis bool, cats []string, nowDay string) AccountResult {
	kind := KindRule
	guardrailExempt := false
	switch strings.ToLower(strings.TrimSpace(seedKind)) {
	case "guardrail":
		kind = KindGuardrail
		guardrailExempt = len(cats) == 0 && len(entry.PayloadCategories(entry.Persona, text)) == 0
	case "cognitive_pattern":
		kind = KindCognitivePattern
	}
	origin := OriginSeedConfirmed
	userConfirmed := true
	if isHypothesis {
		origin = OriginSeedHypothesis
		userConfirmed = false
		hard = false
	}
	day := strings.TrimSpace(confirmed)
	if day == "" {
		day = strings.TrimSpace(nowDay)
	}
	return Record(s, ObservationEvent{
		EntryID:         seedEntryID,
		Rel:             RelReinforce,
		Kind:            kind,
		Scope:           scope,
		Polarity:        polarity,
		Text:            text,
		Day:             day,
		Scene:           "seed",
		Origin:          origin,
		Hard:            hard,
		GuardrailExempt: guardrailExempt,
		Categories:      cats,
		UserConfirmed:   userConfirmed,
		Provenance:      provenance,
	}, nowDay)
}

// RuleKindOfEntry infers the LedgerRule kind for an L0 entry.
func RuleKindOfEntry(e *entry.Entry) RuleKind {
	if e == nil {
		return KindRule
	}
	if entry.IsGuardrailExempt(e) {
		return KindGuardrail
	}
	t := strings.ToLower(strings.TrimSpace(e.Type))
	switch t {
	case "guardrail", "boundary", "anti_misread":
		return KindGuardrail
	case "cognitive_pattern", "communication_pattern":
		return KindCognitivePattern
	}
	if e.Seed != nil && strings.EqualFold(e.Seed.Kind, "guardrail") {
		return KindGuardrail
	}
	return KindRule
}

func entryScopeString(e *entry.Entry) string {
	if e == nil || len(e.Scopes) == 0 {
		return "global"
	}
	for _, sc := range e.Scopes {
		if sc.Kind == entry.ScopeGlobal {
			return "global"
		}
	}
	sc := e.Scopes[0]
	if sc.Kind != "" && strings.TrimSpace(sc.Name) != "" {
		return sc.Kind + ":" + strings.TrimSpace(sc.Name)
	}
	return "global"
}

// ConfirmRule promotes a proposed or demoted rule to active (or hard when hard==true).
func (s *State) ConfirmRule(id, by, at string, hard bool) bool {
	if by == ConfirmedBySupervisor {
		return s.ConfirmSupervisorRule(id, hard, at)
	}
	r := s.Resolve(id)
	if r == nil || r.Status == StatusRetired {
		return false
	}
	if hard {
		r.Status = StatusHard
		if r.HardReason == "" {
			r.HardReason = HardUserConfirmed
		}
	} else if r.Status != StatusHard {
		r.Status = StatusActive
	}
	if by != "" {
		r.ConfirmedBy = by
	}
	r.SupervisorDecidedAt = ""
	if at != "" {
		r.ConfirmedAt = at
		s.UpdatedAt = at
	}
	r.Revision++
	return true
}

// PromoteHard promotes a live rule to StatusHard with reason and updates timestamps.
func (s *State) PromoteHard(id, reason, at string) bool {
	r := s.Resolve(id)
	if r == nil || r.Status == StatusRetired {
		return false
	}
	r.Status = StatusHard
	r.SupervisorDecidedAt = ""
	if reason != "" {
		r.HardReason = reason
	}
	if at != "" {
		r.ConfirmedAt = at
		s.UpdatedAt = at
	}
	r.Revision++
	return true
}

// DemoteRule steps a live rule down to StatusDemoted.
func (s *State) DemoteRule(id, at string) bool {
	r := s.Resolve(id)
	if r == nil || r.Status == StatusRetired {
		return false
	}
	r.Status = StatusDemoted
	r.SupervisorDecidedAt = ""
	if at != "" {
		s.UpdatedAt = at
	}
	r.Revision++
	return true
}

// RetireRule retires a rule (e.g. user rejected it) and records a shared lineage tombstone.
func (s *State) RetireRule(id, at string) bool {
	return s.RetireRuleWithTombstone(id, "ledger_retire", at, "retired")
}

// EditRuleText locks user wording by default. Supervisor edits use the shared
// authority transition below instead of claiming a personal user edit.
func (s *State) EditRuleText(id, newText, at string, actor ...string) bool {
	r := s.Resolve(id)
	newText = strings.TrimSpace(newText)
	if r == nil || newText == "" {
		return false
	}
	by := "user"
	if len(actor) > 0 && strings.TrimSpace(actor[0]) != "" {
		by = strings.TrimSpace(actor[0])
	}
	oldText, oldUser := r.Text, supervisorPriorUser(r)
	oldStatus := r.Status
	r.Text, r.CompactText, r.UserEdited = newText, newText, by == "user"
	if by != ConfirmedBySupervisor {
		r.SupervisorDecidedAt = ""
	}
	if by == ConfirmedBySupervisor {
		applySupervisorConfirmation(r, oldText, oldUser, oldStatus, at)
	}
	if at != "" {
		s.UpdatedAt = at
	}
	r.Revision++
	return true
}

// ConfirmSupervisorRule changes status and records authority in one place.
func (s *State) ConfirmSupervisorRule(id string, hard bool, at string) bool {
	r := s.Resolve(id)
	if r == nil || r.Status == StatusRetired {
		return false
	}
	oldText, oldUser := r.Text, supervisorPriorUser(r)
	oldStatus := r.Status
	if hard {
		r.Status = StatusHard
	} else {
		r.Status = StatusActive
	}
	applySupervisorConfirmation(r, oldText, oldUser, oldStatus, at)
	if at != "" {
		s.UpdatedAt = at
	}
	r.Revision++
	return true
}

// RouteRule records an external destination and demotes the rule through the
// same authority transition as other supervisor decisions.
func (s *State) RouteRule(id, scope, at string) bool {
	r := s.Resolve(id)
	if r == nil || r.Status == StatusRetired {
		return false
	}
	oldText, oldUser := r.Text, supervisorPriorUser(r)
	oldStatus := r.Status
	r.Scope = scope
	if !s.DemoteRule(id, at) {
		return false
	}
	applySupervisorConfirmation(r, oldText, oldUser, oldStatus, at)
	return true
}

// IsSupervisorOwned reports whether a supervisor decision still owns automatic
// edits to this rule. Confirmation labels are display/authority metadata only.
func IsSupervisorOwned(r *LedgerRule) bool {
	return r != nil && r.SupervisorDecidedAt != ""
}

func isSupervisorOwned(r *LedgerRule) bool {
	return IsSupervisorOwned(r)
}

func supervisorPriorUser(r *LedgerRule) bool {
	if r.ConfirmedBy == ConfirmedBySupervisor || r.HardReason == HardSupervisorConfirmed {
		return false
	}
	return r.ConfirmedBy == "user" || r.ConfirmedBy == "seed" ||
		r.HardReason == HardUserConfirmed || r.HardReason == HardSeedHard ||
		r.Origin == OriginUserAuthored || r.Origin == OriginSeedConfirmed
}

// applySupervisorConfirmation is the single authority transition for supervisor
// harden/catalog/rewrite/merge decisions. Unchanged wording and level preserve
// an earlier user/seed confirmation.
func applySupervisorConfirmation(r *LedgerRule, oldText string, oldUser bool, oldStatus RuleStatus, at string) {
	wordingChanged := oldText != r.Text
	statusChanged := oldStatus != r.Status && r.Status != StatusRetired
	if oldUser && (wordingChanged || statusChanged) && r.UserConfirmedText == "" {
		r.UserConfirmedText = oldText
	}
	if oldUser && !wordingChanged && !statusChanged {
		if r.Status == StatusHard && r.HardReason == "" {
			if r.ConfirmedBy == "seed" {
				r.HardReason = HardSeedHard
			} else {
				r.HardReason = HardUserConfirmed
			}
		}
		return
	}
	r.ConfirmedBy = ConfirmedBySupervisor
	if r.Status == StatusHard {
		r.HardReason = HardSupervisorConfirmed
	} else {
		r.HardReason = ""
	}
	if at != "" {
		r.ConfirmedAt = at
	}
}

func sameExecutorAllowlist(a, b []string) bool {
	setA := make(map[string]struct{}, len(a))
	setB := make(map[string]struct{}, len(b))
	for _, role := range a {
		setA[role] = struct{}{}
	}
	for _, role := range b {
		setB[role] = struct{}{}
	}
	if len(setA) != len(setB) {
		return false
	}
	for role := range setA {
		if _, ok := setB[role]; !ok {
			return false
		}
	}
	return true
}

func resolveMergeDrops(s *State, keep *LedgerRule, dropIDs []string, automatic, namedHard bool) ([]*LedgerRule, string) {
	seen := map[string]bool{}
	var out []*LedgerRule
	var merged, skipped []string
	for _, did := range dropIDs {
		d := s.Resolve(did)
		reason := ""
		switch {
		case d == nil:
			reason = "未找到"
		case d.ID == keep.ID:
			reason = "与保留规矩相同"
		case d.Status == StatusHard && !namedHard:
			reason = "是硬规矩"
		case d.Status == StatusRetired:
			reason = "已退役"
		case d.UserEdited:
			reason = "是你改过的"
		case automatic && isSupervisorOwned(d):
			reason = "主管已定过"
		case seen[d.ID]:
			reason = "重复来源"
		}
		if reason != "" {
			label := ""
			if d != nil {
				label = "「" + clipRunes(strings.ReplaceAll(strings.TrimSpace(d.Text), "\n", " "), 20) + "」"
			}
			skipped = append(skipped, label+reason+"（"+did+"）")
			if reason == "是硬规矩" {
				logHardPolicyEvent(d, "hard_merge_blocked", "status_hard")
			}
			continue
		}
		seen[d.ID] = true
		merged = append(merged, "「"+clipRunes(strings.ReplaceAll(strings.TrimSpace(d.Text), "\n", " "), 20)+"」（"+d.ID+"）")
		out = append(out, d)
	}
	report := strings.Join(skipped, "；")
	if len(merged) > 0 {
		report = "已合并：" + strings.Join(merged, "；")
		if len(skipped) > 0 {
			report += "；未合并：" + strings.Join(skipped, "；")
		}
	}
	return out, report
}

// MergeRules folds dropIDs into keepID, preserving the union of evidence, days, scenes, violations,
// and counters without overwriting a T0 UserEdited or hard rule's wording, and without merging away
// UserEdited or hard rules.
// MergeOptions lets the explicit supervisor path name hard rules. Automatic
// callers keep the original protection by leaving NamedHard false.
type MergeOptions struct {
	Actor     string
	NamedHard bool
	Report    *string
}

func (s *State) MergeRules(keepID string, dropIDs []string, mergedText, compactText, exception string, poles []Pole, asOfDay string, opts ...MergeOptions) error {
	keep := s.Resolve(keepID)
	if keep == nil || keep.Status == StatusRetired {
		return fmt.Errorf("保留规矩 %q 不存在或已退役", keepID)
	}
	var opt MergeOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	supervisor := opt.Actor == ConfirmedBySupervisor
	automatic := opt.Actor == ""
	keepOldText, keepOldUser := keep.Text, supervisorPriorUser(keep)
	keepOldStatus := keep.Status
	if automatic && isSupervisorOwned(keep) {
		return nil
	}
	drops, report := resolveMergeDrops(s, keep, dropIDs, automatic, opt.NamedHard)
	for _, d := range drops {
		if !sameExecutorAllowlist(keep.Executors, d.Executors) {
			return fmt.Errorf("合并失败：%s 与 %s 的执行范围不同，请先统一 who 设置", keep.ID, d.ID)
		}
	}
	mergedCount := 0
	droppedSet := map[string]bool{}
	var inheritedSuperseded []string
	for _, d := range drops {
		droppedSet[d.ID] = true
		dropOldText, dropOldUser := d.Text, supervisorPriorUser(d)
		dropOldStatus := d.Status
		inheritedSuperseded = append(inheritedSuperseded, d.AllSupersededRuleIDs()...)
		keep.EvidenceIDs = addUnique(keep.EvidenceIDs, d.EvidenceIDs...)
		keep.DistinctDays = addSortedUnique(keep.DistinctDays, d.DistinctDays...)
		keep.DistinctScenes = addSortedUnique(keep.DistinctScenes, d.DistinctScenes...)
		keep.HydratedDays = addSortedUnique(keep.HydratedDays, d.HydratedDays...)
		keep.HydratedWeeks = addSortedUnique(keep.HydratedWeeks, d.HydratedWeeks...)
		keep.HydratedSceneTypes = addSortedUnique(keep.HydratedSceneTypes, d.HydratedSceneTypes...)
		if d.PermissionPolarity == PermissionGrantOrRelax {
			keep.PermissionPolarity = PermissionGrantOrRelax
		} else if keep.PermissionPolarity == "" && d.PermissionPolarity != "" {
			keep.PermissionPolarity = d.PermissionPolarity
		}
		if keep.PromotionBasis == nil && d.PromotionBasis != nil {
			cp := *d.PromotionBasis
			keep.PromotionBasis = &cp
		}
		keep.ViolationIDs = addUnique(keep.ViolationIDs, d.ViolationIDs...)
		keep.ViolationDays = addSortedUnique(keep.ViolationDays, d.ViolationDays...)
		for _, ve := range d.ViolationEvents {
			keep.ViolationEvents = appendSightingUnbounded(keep.ViolationEvents, ve)
		}
		// Duplicates of one (day, quote) across keep and d are dropped below by NormalizeViolations
		// before enforcing MaxStoredSightings so VerifiedDirect is never truncated away pre-dedup.
		keep.CounterIDs = addUnique(keep.CounterIDs, d.CounterIDs...)
		keep.CounterDays = addSortedUnique(keep.CounterDays, d.CounterDays...)
		for _, ce := range d.CounterEvents {
			keep.CounterEvents = appendSighting(keep.CounterEvents, ce)
		}
		keep.Subjects = addUnique(keep.Subjects, d.Subjects...)
		if d.FirstSeen != "" && (keep.FirstSeen == "" || d.FirstSeen < keep.FirstSeen) {
			keep.FirstSeen = d.FirstSeen
		}
		if d.LastEvidenceAt > keep.LastEvidenceAt {
			keep.LastEvidenceAt = d.LastEvidenceAt
		}
		if d.LastViolationAt > keep.LastViolationAt {
			keep.LastViolationAt = d.LastViolationAt
		}
		if d.Status == StatusActive && keep.Status == StatusProposed {
			keep.Status = StatusActive
		}
		if keep.Polarity == "" && d.Polarity != "" {
			keep.Polarity = d.Polarity
		}
		if !keep.UserEdited && keep.Exception == "" && d.Exception != "" {
			keep.Exception = d.Exception
		}
		if !keep.UserEdited && strings.TrimSpace(keep.Situation) == "" && strings.TrimSpace(d.Situation) != "" {
			keep.Situation = clipRunes(strings.TrimSpace(d.Situation), mapSituationMaxRunes)
		}
		if !keep.UserEdited || len(entry.NormalizeScenarioTags(keep.ScenarioTags)) == 0 {
			if mergedTags := mergeRuleScenarioTags(keep.ScenarioTags, d.ScenarioTags); len(mergedTags) > 0 {
				keep.ScenarioTags = mergedTags
			}
		}
		if len(keep.Poles) == 0 && len(d.Poles) > 0 {
			keep.Poles = cleanPoles(d.Poles)
		}
		d.Status = StatusRetired
		d.MergedInto = keep.ID
		if supervisor {
			applySupervisorConfirmation(d, dropOldText, dropOldUser, dropOldStatus, asOfDay)
		}
		d.PendingPortraitRestore = nil
		d.Revision++
		mergedCount++
	}
	if mergedCount == 0 {
		if !automatic && len(dropIDs) > 0 {
			return fmt.Errorf("一条都没合并：%s", report)
		}
		return nil
	}
	if opt.Report != nil && len(dropIDs) > len(drops) {
		*opt.Report = report
	}
	if opt.Actor == "user" {
		keep.SupervisorDecidedAt = ""
	}
	if len(inheritedSuperseded) > 0 || len(keep.AllSupersededRuleIDs()) > 0 {
		combined := make([]string, 0, len(keep.AllSupersededRuleIDs())+len(inheritedSuperseded))
		for _, tid := range keep.AllSupersededRuleIDs() {
			if tid == keep.ID || droppedSet[tid] {
				continue
			}
			combined = append(combined, tid)
		}
		for _, tid := range inheritedSuperseded {
			if tid == keep.ID || droppedSet[tid] {
				continue
			}
			combined = append(combined, tid)
		}
		keep.SetSupersededRuleIDs(combined)
	}
	keep.Revision++
	keep.EvidenceCount = max(keep.EvidenceCount, len(keep.EvidenceIDs))
	keep.ViolationCount = max(keep.ViolationCount, len(keep.ViolationIDs))
	NormalizeViolations(keep)
	if len(keep.ViolationEvents) > MaxStoredSightings {
		keep.ViolationEvents = slices.Clone(keep.ViolationEvents[len(keep.ViolationEvents)-MaxStoredSightings:])
	}
	keep.CounterCount = max(keep.CounterCount, len(keep.CounterIDs))
	keep.RecentViol14d = CountRecentViolations(keep, asOfDay, RecentViolationDays)
	if !keep.UserEdited && (keep.Status != StatusHard || supervisor) {
		if t := strings.TrimSpace(mergedText); t != "" && t != keep.Text {
			keep.Text = t
			keep.CompactText = t
		}
		if ct := strings.TrimSpace(compactText); ct != "" {
			keep.CompactText = ct
		}
	}
	if supervisor {
		applySupervisorConfirmation(keep, keepOldText, keepOldUser, keepOldStatus, asOfDay)
	}
	if ex := strings.TrimSpace(exception); ex != "" && keep.Exception == "" && !keep.UserEdited {
		keep.Exception = ex
	}
	if ps := cleanPoles(poles); len(ps) == 2 {
		keep.Poles = ps
	}
	if asOfDay != "" {
		s.UpdatedAt = asOfDay
	}
	return nil
}

// CorroboratedS6Candidates returns S6 assistant_note rules eligible for controlled ledger backflow
// under DefaultPolicy() (corroborated S6 backflow enabled with all three hard conditions).
func CorroboratedS6Candidates(st *store.State) []*entry.Entry {
	return CorroboratedS6CandidatesWithPolicy(st, DefaultPolicy())
}

// CorroboratedS6CandidatesWithPolicy enforces the three mandatory S6 backflow conditions:
//   - Controlled by pol.AllowS6CorroboratedFourFacets (true: 4 behavioral facets; false: Interaction only);
//   - Condition 1 (hard): EVERY entry MUST carry >= 1 non-S6 direct user quote corroboration (or explicit
//     user "right" verdict); uncorroborated S6 entries are strictly blocked regardless of count;
//   - Condition 2 (hard): MUST pass IsAssistantReportingScript, IsAdhocIncidentShell, IsEphemeral, and
//     v0.6 memory class screening (never env_procedure/ephemeral);
//   - Condition 3 (hard): In shadow mode, callers record candidates in ShadowPromotionManifest only and
//     never auto-promote them to standing.
func CorroboratedS6CandidatesWithPolicy(st *store.State, pol Policy) []*entry.Entry {
	if st == nil {
		return nil
	}
	var out []*entry.Entry
	for _, e := range st.Entries {
		if e == nil || !e.Live() || !entry.IsAssistantNote(e.Origin) {
			continue
		}
		if pol.AllowS6CorroboratedFourFacets {
			if !entry.IsWorkMethodFacet(e.Facet) {
				continue
			}
		} else if e.Facet != entry.Interaction {
			continue
		}
		if e.Predicate != "" {
			continue
		}
		// Condition 2: strict S6 reporting-script, adhoc-incident-shell, ephemeral, and env_procedure gates.
		if entry.IsAssistantReportingScript(e) || entry.IsAdhocIncidentShell(e) || entry.IsEphemeral(e) {
			continue
		}
		mc := entry.ClassifyMemoryClassV06(e)
		if !entry.IsGuardrailExempt(e) && mc != entry.ClassUniversalContract && mc != entry.ClassWorkflowPolicy {
			continue
		}
		if len(e.Cats()) > 0 && !entry.IsGuardrailExempt(e) {
			continue
		}
		// Condition 1: non-S6 user quote corroboration (or explicit user "right" verdict) is strictly mandatory.
		if !hasNonS6UserQuoteForEntry(st, e) {
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func hasNonS6UserQuoteForEntry(st *store.State, e *entry.Entry) bool {
	if e == nil {
		return false
	}
	for i := len(e.Verdicts) - 1; i >= 0; i-- {
		if e.Verdicts[i].By == "user" {
			return e.Verdicts[i].Mark == "right"
		}
	}
	for _, item := range expandEntryForHydration(st, e) {
		if weeks, _ := st.EntryObservedProvenance(item); len(weeks) > 0 {
			return true
		}
		for _, ev := range st.EntryEvidence(item) {
			if entry.IsOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
				return true
			}
		}
	}
	if e.Grain == entry.Abstract && st.EntryEvidenceCount(e) == 0 {
		if ms := st.MemberSummaryOf(e); ms != nil && ms.Ledger != nil && ms.Ledger.Hydrate != nil {
			h := ms.Ledger.Hydrate
			if len(h.Weeks) > 0 || h.NonS6Quotes > 0 {
				return true
			}
		}
	}
	return false
}

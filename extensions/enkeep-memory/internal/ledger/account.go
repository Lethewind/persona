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
	PromoteActiveMinDays     = 2  // extracted rules auto-promote proposed -> active at >= 2 distinct days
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
		hint := ev.SessionHint
		if st != nil && strings.TrimSpace(ev.Scene) != "" {
			if stHint := st.QuoteHint(ev.Scene); stHint != (entry.SessionQuoteHint{}) {
				hint = stHint
			}
		}
		eRow := entry.Evidence{
			Source:       ev.Source,
			Ref:          ev.Scene,
			Day:          ev.Day,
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
	hint := ev.SessionHint
	if st != nil && strings.TrimSpace(ev.Scene) != "" {
		if stHint := st.QuoteHint(ev.Scene); stHint != (entry.SessionQuoteHint{}) {
			hint = stHint
		}
	}
	eRow := entry.Evidence{
		Source:       ev.Source,
		Ref:          ev.Scene,
		Day:          ev.Day,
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
		if !r.UserEdited && r.CompactText == "" && strings.TrimSpace(ev.CompactText) != "" {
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
			if r.Status == StatusProposed || r.Status == StatusDemoted {
				r.Status = StatusActive
				res.Promoted = true
			}
			if ev.Hard && r.Status != StatusHard {
				r.Status = StatusHard
				res.Promoted = true
			}
			applyAuthorityMetadata(r, origin, ev.Hard, ev.UserConfirmed, day)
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
		// A violation is both an evidence sighting showing the rule still applies and a recorded violation.
		eid := resolveLegacySightingID(r.EvidenceIDs, r.DistinctDays, r.DistinctScenes, baseEntryID, day, scene, evID)
		vid := resolveLegacySightingID(r.ViolationIDs, r.ViolationDays, r.DistinctScenes, baseEntryID, day, scene, evID)
		// One correction split into several L0 entries (e.g. a work and a life copy of the same message) carries the
		// same (day, quote): it is one violation and one evidence sighting, so reuse the stored event's ID for both.
		if owner := violationKeyOwner(r.ViolationEvents, SightingEvent{ID: vid, Day: day, Quote: clipRunes(ev.Quote, 140)}); owner != "" {
			vid = owner
			eid = owner
		}
		r.EvidenceIDs = addUnique(r.EvidenceIDs, eid)
		r.EvidenceCount = max(r.EvidenceCount, len(r.EvidenceIDs))
		r.ViolationIDs = addUnique(r.ViolationIDs, vid)
		r.ViolationCount = max(r.ViolationCount, len(r.ViolationIDs))
		if day != "" {
			r.DistinctDays = addSortedUnique(r.DistinctDays, day)
			r.ViolationDays = addSortedUnique(r.ViolationDays, day)
			if r.FirstSeen == "" || day < r.FirstSeen {
				r.FirstSeen = day
			}
			if day > r.LastEvidenceAt {
				r.LastEvidenceAt = day
			}
			if day > r.LastViolationAt {
				r.LastViolationAt = day
			}
		}
		if scene != "" {
			r.DistinctScenes = addSortedUnique(r.DistinctScenes, scene)
		}
		r.ViolationEvents = appendSighting(r.ViolationEvents, SightingEvent{ID: vid, Day: day, Quote: clipRunes(ev.Quote, 140)})
		accumulateEventHydration(r, st.QuoteHintLookup(), ev, day, scene)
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
	obsEv := entry.Evidence{
		Source:       ev.Source,
		Ref:          scene,
		Day:          day,
		Role:         ev.Role,
		Who:          ev.Who,
		Reported:     ev.Reported,
		Authority:    ev.Authority,
		SessionClass: ev.SessionClass,
		Workspace:    ev.Workspace,
	}
	hint := ev.SessionHint
	if hint == (entry.SessionQuoteHint{}) {
		hint = entry.LookupSessionHint(hints, scene)
	}
	if sc := entry.SceneTypeOfEvidenceWithHint(obsEv, hint); sc != "" {
		r.HydratedSceneTypes = addSortedUnique(r.HydratedSceneTypes, sc)
	}
	if entry.IsOwnerQuote(obsEv, hint, entry.ProfileDefault) {
		if w := entry.ISOWeekOfDay(day); w != "" {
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
	q := norm.Q(ev.Text)
	var best *LedgerRule
	bestSim := SameRuleTextJaccard
	for _, r := range s.Sorted(nil) {
		if r.MergedInto != "" || r.Status == StatusRetired || r.Kind != kind {
			continue
		}
		if normalizeScope(r.Scope) != scope {
			continue
		}
		if q != "" && (norm.Q(r.Text) == q || (r.CompactText != "" && norm.Q(r.CompactText) == q)) {
			return r
		}
		sim := norm.Jaccard(r.Text, ev.Text)
		if r.CompactText != "" {
			if cs := norm.Jaccard(r.CompactText, ev.Text); cs > sim {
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

func appendSighting(events []SightingEvent, ev SightingEvent) []SightingEvent {
	for i := range events {
		if events[i].ID == ev.ID {
			if events[i].Quote == "" && ev.Quote != "" {
				events[i].Quote = ev.Quote
			}
			return events
		}
	}
	events = append(events, ev)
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
	seen := make(map[string]bool, len(r.ViolationEvents))
	kept := r.ViolationEvents[:0:0]
	keptIDs := map[string]bool{}
	var dropped []string
	for _, ev := range r.ViolationEvents {
		k := violationEventKey(ev)
		if seen[k] {
			dropped = append(dropped, ev.ID)
			continue
		}
		seen[k] = true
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
	if r.Status == StatusHard {
		return false, &RuleProposal{
			Kind:   PropRuleReconcile,
			RuleID: r.ID,
			Title:  "硬红线规则出现多条反例，是否降级：" + clipRunes(r.EffectiveText(), 42),
			Detail: fmt.Sprintf("近 %d 活跃日内出现 %d 条反例（占比 %.0f%%），硬规则不会自动退场；过期默认维持生效。",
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

func accountFromEntryWithPolicyOpts(s *State, st *store.State, e *entry.Entry, rel, asOfDay string, pol Policy, deriveScenarioTags bool) AccountResult {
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

	day := dayPrefix(e.Last)
	scene := ""
	quote := ""
	var latestEv entry.Evidence
	foundLatestEv := false
	evs := st.EntryEvidence(e)
	for i := len(evs) - 1; i >= 0; i-- {
		ev := evs[i]
		if !foundLatestEv && entry.IsOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
			latestEv = ev
			foundLatestEv = true
		}
		if day == "" && ev.Day != "" {
			day = dayPrefix(ev.Day)
		}
		if quote == "" {
			if q := st.QuoteOf(ev); strings.TrimSpace(q) != "" {
				quote = q
			}
		}
		if scene == "" && ev.Ref != "" {
			scene = ev.Ref
		}
	}
	if !foundLatestEv && len(evs) > 0 {
		latestEv = evs[len(evs)-1]
	}
	if scope != "global" && scene == "" {
		scene = scope
	}
	isViolation := (e.Facet == entry.Interaction || e.Facet == entry.Judgement || e.Facet == entry.Workflow || e.Facet == entry.Tools) &&
		strings.EqualFold(e.Type, "correction")
	hard := (e.Seed != nil && e.Seed.Hard && origin == OriginSeedConfirmed) || e.Pinned

	var scenarioTags []string
	if deriveScenarioTags {
		scenarioTags = entry.DeriveEntryScenarioTags(e)
	}
	obs := ObservationEvent{
		EntryID:            e.ID,
		LedgerRef:          e.LedgerRef,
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
	if at != "" {
		r.ConfirmedAt = at
		s.UpdatedAt = at
	}
	return true
}

// PromoteHard promotes a live rule to StatusHard with reason and updates timestamps.
func (s *State) PromoteHard(id, reason, at string) bool {
	r := s.Resolve(id)
	if r == nil || r.Status == StatusRetired {
		return false
	}
	r.Status = StatusHard
	if reason != "" {
		r.HardReason = reason
	}
	if at != "" {
		r.ConfirmedAt = at
		s.UpdatedAt = at
	}
	return true
}

// DemoteRule steps a live rule down to StatusDemoted.
func (s *State) DemoteRule(id, at string) bool {
	r := s.Resolve(id)
	if r == nil || r.Status == StatusRetired {
		return false
	}
	r.Status = StatusDemoted
	if at != "" {
		s.UpdatedAt = at
	}
	return true
}

// RetireRule retires a rule (e.g. user rejected it) and records a shared lineage tombstone.
func (s *State) RetireRule(id, at string) bool {
	return s.RetireRuleWithTombstone(id, "ledger_retire", at, "retired")
}

// EditRuleText locks the rule wording as user-edited (T0); curation compression will not overwrite it.
func (s *State) EditRuleText(id, newText, at string) bool {
	r := s.Resolve(id)
	newText = strings.TrimSpace(newText)
	if r == nil || newText == "" {
		return false
	}
	r.Text = newText
	r.CompactText = newText
	r.UserEdited = true
	if at != "" {
		s.UpdatedAt = at
	}
	return true
}

// MergeRules folds dropIDs into keepID, preserving the union of evidence, days, scenes, violations,
// and counters without overwriting a T0 UserEdited or hard rule's wording, and without merging away
// UserEdited or hard rules.
func (s *State) MergeRules(keepID string, dropIDs []string, mergedText, compactText, exception string, poles []Pole, asOfDay string) error {
	keep := s.Resolve(keepID)
	if keep == nil || keep.Status == StatusRetired {
		return fmt.Errorf("ledger merge: keep rule %q not found", keepID)
	}
	mergedCount := 0
	for _, did := range dropIDs {
		d := s.Resolve(did)
		if d != nil && d.ID != keep.ID && d.Status == StatusHard {
			logHardPolicyEvent(d, "hard_merge_blocked", "status_hard")
			continue
		}
		if d == nil || d.ID == keep.ID || d.Status == StatusRetired || d.UserEdited {
			continue
		}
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
			keep.ViolationEvents = appendSighting(keep.ViolationEvents, ve)
		}
		// Duplicates of one (day, quote) across keep and d are dropped below by NormalizeViolations.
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
		mergedCount++
	}
	if mergedCount == 0 {
		return nil
	}
	keep.EvidenceCount = max(keep.EvidenceCount, len(keep.EvidenceIDs))
	keep.ViolationCount = max(keep.ViolationCount, len(keep.ViolationIDs))
	NormalizeViolations(keep)
	keep.CounterCount = max(keep.CounterCount, len(keep.CounterIDs))
	keep.RecentViol14d = CountRecentViolations(keep, asOfDay, RecentViolationDays)
	if !keep.UserEdited && keep.Status != StatusHard {
		if t := strings.TrimSpace(mergedText); t != "" {
			keep.Text = t
		}
		if ct := strings.TrimSpace(compactText); ct != "" {
			keep.CompactText = ct
		}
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

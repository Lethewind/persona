// Package ovmigrate hands the periodic overview's used patterns to the ledger and the portrait, so the overview stops
// feeding the standing set directly (single-source standing):
//
//   - principle -> ledger rule Kind=principle; contract -> ledger rule Kind=rule, judged on two routes: the
//     corroboration gate (scheme_a: >= 3 user ISO weeks, >= 2 scene types, >= 1 direct user line, all from the same leaf
//     evidence) and the violation route to [硬] (the same-source correction days, deduplicated by (day, normalized
//     quote), judged by ledger.MeetsHardViolationThreshold). The violation route alone never makes a rule stand;
//     grant_or_relax rules never auto-promote. A pattern an existing rule already says (wording) or a
//     standing-qualified rule already rests on (lineage) is carried by that rule. Permission polarity comes from the
//     wording, else from the ledger rules over the same leaf evidence, else it stays unknown (blocked, reviewed).
//   - profile core, profile and pure boundary patterns -> portrait claims (identity_stage or guardrails), confirmed
//     only when the same gate holds and at least one quote of the user's own is attached.
//   - Every product carries Origin=overview_synth, and its first entity version is valid from the pattern's created
//     day, never earlier.
//   - Rules never rest on abstract entries: abstract evidence is replaced by up to 4 passing depth-1 classes, each
//     checked against the wording on its own; borderline cases go to a review list.
//
// Everything is deterministic: 0 model calls. Migrate never mutates its inputs; it returns migrated copies.
package ovmigrate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// RunLabel is the created_by_run label of versions written by the migration.
const RunLabel = "migrate-v07"

// Case A: a pattern whose wording matches an existing live ledger rule is already covered by that rule.
const (
	CoveredJaccard = 0.40
	CoveredOverlap = 0.60
)

// Targets of a pattern.
const (
	TargetLedgerRule    = "ledger_rule"
	TargetPortraitClaim = "portrait_claim"
	TargetCovered       = "covered_by_existing_rule" // Case A: the existing rule speaks for it
	TargetRecallOnly    = "recall_only"              // sensitive / runbook: it never stood, it stays in recall
	TargetSkipped       = "skipped"                  // untrusted agent-only, or empty wording
)

// Routes of a contract.
const (
	RouteSchemeA   = "scheme_a"
	RouteViolation = "violation"
	RouteBoth      = "scheme_a+violation"
	RouteNone      = "none"
)

// Input is what the migration reads. Nothing in it is changed.
type Input struct {
	St       *store.State
	Overview *overview.State
	Ledger   *ledger.State
	Portrait *portrait.Portrait
}

// Options configure one migration.
type Options struct {
	Today      string // as-of day YYYY-MM-DD (defaults to the last active day of St)
	Thresholds ledger.ClassThresholds
	Run        string // created_by_run of the versions (default RunLabel)
	// Policy decides which existing rules are standing-qualified (zero value: ledger.DefaultPolicy()).
	Policy ledger.Policy
	// RebindLedger also re-binds existing ledger rules that rest on abstract entries (default in migrate-v07).
	RebindLedger bool
}

// Outcome is what happened to one used pattern (IDs only, never wording).
type Outcome struct {
	PatternID        string   `json:"pattern_id"`
	ExitID           string   `json:"exit_id,omitempty"`
	Class            string   `json:"class"` // overview.ExitClass*
	Target           string   `json:"target"`
	TargetID         string   `json:"target_id,omitempty"`
	Status           string   `json:"status,omitempty"`
	HardReason       string   `json:"hard_reason,omitempty"`
	Route            string   `json:"route,omitempty"`
	SchemeA          bool     `json:"scheme_a"`
	SchemeAReason    string   `json:"scheme_a_reason,omitempty"`
	ViolationRoute   bool     `json:"violation_route"`           // ledger.MeetsHardViolationThreshold on the rule's same-source violations
	PolaritySource   string   `json:"polarity_source,omitempty"` // text | same_source | unknown
	CoveredBy        string   `json:"covered_by,omitempty"`      // wording | lineage | synth_duplicate (Target == covered_by_existing_rule)
	ViolationDays60  int      `json:"violation_days_60d"`
	PatternViolation int      `json:"pattern_violation_count"`
	GrantOrRelax     bool     `json:"grant_or_relax,omitempty"`
	Weeks            int      `json:"weeks"`
	SceneTypes       int      `json:"scene_types"`
	Quotes           int      `json:"quotes"`
	QuotesAttached   int      `json:"quotes_attached,omitempty"`
	ValidFrom        string   `json:"valid_from,omitempty"`
	AbstractRefs     int      `json:"abstract_refs,omitempty"`
	BoundClasses     int      `json:"bound_classes,omitempty"`
	AuditViolations  int      `json:"audit_violations,omitempty"`
	Review           []string `json:"review,omitempty"`
}

// ReviewItem is one case left for a person to look at.
type ReviewItem struct {
	Kind   string `json:"kind"` // pattern | rule | class
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// Stats are the migration's counts.
type Stats struct {
	Patterns           int            `json:"patterns_used"`
	ByClass            map[string]int `json:"by_class"`
	ByTarget           map[string]int `json:"by_target"`
	RulesNew           int            `json:"rules_new"`
	RulesActive        int            `json:"rules_active"`
	RulesHard          int            `json:"rules_hard"`
	RulesProposed      int            `json:"rules_proposed"`
	ClaimsNew          int            `json:"claims_new"`
	ClaimsConfirmed    int            `json:"claims_confirmed"`
	ClaimsProposed     int            `json:"claims_proposed"`
	CoveredExisting    int            `json:"covered_by_existing"`
	GrantOrRelaxHeld   int            `json:"grant_or_relax_held"`
	ViolationOnly      int            `json:"violation_route_only"` // passes the violation route but not the corroboration gate: held
	PolarityInherited  int            `json:"polarity_same_source"` // permission polarity taken from same-source ledger rules
	PolarityUnknown    int            `json:"polarity_unknown"`     // still unknown: blocked from auto standing, reviewed
	RebindRules        int            `json:"rebind_rules"`
	RebindBound        int            `json:"rebind_classes_bound"`
	AbstractBoundAfter int            `json:"rules_bound_to_abstract_after"`
	AuditViolations    int            `json:"day_week_audit_violations"`
	Versions           int            `json:"versions"`
	BackdatedVersions  int            `json:"backdated_versions"` // ValidFrom earlier than the pattern's created day: must be 0
	ReviewItems        int            `json:"review_items"`
}

// Result is the migrated copies and the account of every decision.
type Result struct {
	Today    string                 `json:"today"`
	Ledger   *ledger.State          `json:"-"`
	Portrait *portrait.Portrait     `json:"-"`
	Versions []ledger.EntityVersion `json:"-"`
	Outcomes []Outcome              `json:"outcomes"`
	Rebinds  []ledger.RebindResult  `json:"rebinds,omitempty"`
	Review   []ReviewItem           `json:"review,omitempty"`
	Stats    Stats                  `json:"stats"`
}

// SynthRuleIDs returns the IDs of the ledger rules the migration made.
func (r *Result) SynthRuleIDs() map[string]bool {
	out := map[string]bool{}
	for _, o := range r.Outcomes {
		if o.Target == TargetLedgerRule && o.TargetID != "" {
			out[o.TargetID] = true
		}
	}
	return out
}

// SynthClaimIDs returns the IDs of the portrait claims the migration made.
func (r *Result) SynthClaimIDs() map[string]bool {
	out := map[string]bool{}
	for _, o := range r.Outcomes {
		if o.Target == TargetPortraitClaim && o.TargetID != "" {
			out[o.TargetID] = true
		}
	}
	return out
}

// OutcomeByExitID indexes outcomes by the pattern's memory.entries ID.
func (r *Result) OutcomeByExitID() map[string]Outcome {
	out := map[string]Outcome{}
	for _, o := range r.Outcomes {
		if o.ExitID != "" {
			out[o.ExitID] = o
		}
	}
	return out
}

// Migrate hands every used pattern of in.Overview to copies of in.Ledger and in.Portrait (0 model calls).
func Migrate(in Input, opts Options) *Result {
	st := in.St
	today := dayPrefix(opts.Today)
	if today == "" && st != nil && len(st.ActiveDays) > 0 {
		today = dayPrefix(st.ActiveDays[len(st.ActiveDays)-1])
	}
	if today == "" {
		today = time.Now().UTC().Format("2006-01-02")
	}
	run := opts.Run
	if run == "" {
		run = RunLabel
	}
	th := opts.Thresholds.Normalized()
	ls := in.Ledger.Clone()
	pt := clonePortrait(in.Portrait)
	res := &Result{Today: today, Ledger: ls, Portrait: pt,
		Stats: Stats{ByClass: map[string]int{}, ByTarget: map[string]int{}}}
	review := map[string]ReviewItem{}
	addReview := func(kind, id, reason string) {
		k := kind + "|" + id + "|" + reason
		review[k] = ReviewItem{Kind: kind, ID: id, Reason: reason}
	}

	// 1. Existing rules resting on abstract entries are re-bound to classes first, so the per-class cap counts them.
	if opts.RebindLedger && st != nil {
		res.Rebinds = ls.RebindAbstractRules(st, th)
		for _, rb := range res.Rebinds {
			res.Stats.RebindRules++
			res.Stats.RebindBound += len(rb.Binding.Bound)
			for _, why := range rb.Binding.Review {
				addReview("rule", rb.RuleID, why)
			}
		}
	}

	// Existing live rules a pattern may already be covered by (Case A), indexed before any synth rule is added.
	var existing []*ledger.LedgerRule
	for _, r := range ls.Sorted(func(r *ledger.LedgerRule) bool {
		return r.MergedInto == "" && r.Status.Live() && r.Origin != ledger.OriginOverviewSynth
	}) {
		existing = append(existing, r)
	}

	polIdx := polarityIndex(st, existing)
	pol := opts.Policy
	if pol.StandingAutoPromoteMode == "" {
		pol = ledger.DefaultPolicy()
	}
	linIdx := qualifiedLineageIndex(st, ls, existing, today, pol.Normalized())

	var patterns []*overview.Pattern
	if in.Overview != nil {
		patterns = in.Overview.Sorted(func(p *overview.Pattern) bool { return p.Used() })
	}
	classUse := ls.ClassUse()
	for _, p := range patterns {
		res.Stats.Patterns++
		class := overview.ExitClass(st, p)
		res.Stats.ByClass[class]++
		o := Outcome{PatternID: p.ID, ExitID: overview.ExitID(st, p), Class: class, PatternViolation: p.ViolationCount}
		switch class {
		case overview.ExitClassUntrusted:
			o.Target = TargetSkipped
		case overview.ExitClassSensitive, overview.ExitClassRunbook:
			o.Target = TargetRecallOnly
		case overview.ExitClassContract, overview.ExitClassPrinciple:
			o = migrateRule(st, ls, p, o, existing, polIdx, linIdx, classUse, th, today, run, res, addReview)
		case overview.ExitClassGuardrail, overview.ExitClassProfile:
			o = migrateClaim(st, pt, p, o, classUse, th, today, run, res, addReview)
		default:
			o.Target = TargetSkipped
		}
		res.Stats.ByTarget[o.Target]++
		res.Outcomes = append(res.Outcomes, o)
	}

	// 2. Invariants over the migrated ledger: no live rule rests on an abstract entry, and every same-source rule's
	// days and weeks come from its counted events.
	if st != nil {
		for _, r := range ls.Sorted(func(r *ledger.LedgerRule) bool { return r.MergedInto == "" && r.Status != ledger.StatusRetired }) {
			if len(ledger.AbstractBoundIDs(r, st)) > 0 {
				res.Stats.AbstractBoundAfter++
				addReview("rule", r.ID, "still_bound_to_abstract")
			}
			if ledger.UsesV07Provenance(r) {
				res.Stats.AuditViolations += ledger.AuditProvenanceV07(ledger.CollectRuleProvenanceV07(r, st))
			}
		}
	}
	for c, n := range ls.ClassUse() {
		if n > ledger.MaxRulesPerClass {
			addReview("class", c, "class_over_referenced")
		}
	}
	res.Stats.Versions = len(res.Versions)
	keys := make([]string, 0, len(review))
	for k := range review {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		res.Review = append(res.Review, review[k])
	}
	res.Stats.ReviewItems = len(res.Review)
	if pt != nil {
		pt.Normalize()
	}
	return res
}

// patternRoots splits p's evidence into the roots a migrated product rests on (abstract entries replaced by
// passing classes) and reports the binding. It reserves nothing: classUse counts committed rules only, and
// migrateRule adds a rule's classes once the rule is written to the ledger.
func patternRoots(st *store.State, p *overview.Pattern, text string, th ledger.ClassThresholds, classUse map[string]int) (evidence []string, bound []string, b ledger.ClassBinding) {
	ids := append(slices.Clone(p.EvidenceIDs), p.CoveredIDs...)
	var abs []string
	for _, id := range ids {
		base := ledger.BaseEntryID(id)
		if base == "" {
			continue
		}
		if st != nil {
			if e := st.Entries[base]; e != nil && e.Grain == entry.Abstract {
				if !slices.Contains(abs, base) {
					abs = append(abs, base)
				}
				continue
			}
		}
		if !slices.Contains(evidence, base) {
			evidence = append(evidence, base)
		}
	}
	sort.Strings(evidence)
	if len(abs) > 0 {
		b = ledger.BindClasses(st, text, abs, th, classUse)
		bound = slices.Clone(b.Bound)
	}
	return evidence, bound, b
}

func patternText(p *overview.Pattern) string {
	var parts []string
	for _, s := range []string{p.Text, p.Situation, p.Choice} {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

func migrateRule(st *store.State, ls *ledger.State, p *overview.Pattern, o Outcome, existing []*ledger.LedgerRule,
	polIdx map[string]map[string]bool, linIdx map[string][]*ledger.LedgerRule, classUse map[string]int, th ledger.ClassThresholds, today, run string, res *Result, addReview func(kind, id, reason string)) Outcome {
	text := strings.TrimSpace(p.Text)
	if text == "" {
		o.Target = TargetSkipped
		return o
	}
	kind := ledger.KindRule
	if o.Class == overview.ExitClassPrinciple {
		kind = ledger.KindPrinciple
	}
	// Case A: an existing live rule already says it. The pattern stands only through that rule's own standing, so a
	// rule blocked by the standing gate or grant_or_relax is never let through by the overview's lineage.
	if cov := coveringRule(existing, kind, text); cov != nil {
		o.Target = TargetCovered
		o.CoveredBy = "wording"
		o.TargetID = cov.ID
		o.Status = string(cov.Status)
		res.Stats.CoveredExisting++
		return o
	}
	evidence, bound, binding := patternRoots(st, p, patternText(p), th, classUse)
	o.AbstractRefs = len(binding.AbstractIDs)
	o.BoundClasses = len(bound)
	for _, why := range binding.Review {
		o.Review = append(o.Review, why)
		addReview("pattern", p.ID, why)
	}
	// Case A by lineage: a standing-qualified rule already rests on the same evidence. A synth rule beside it would
	// only compete with it for the same lines (and could cover it away from the standing set), so it carries the
	// pattern.
	if cov := lineageCoveringRule(st, linIdx, append(slices.Clone(evidence), bound...)); cov != nil {
		o.Target = TargetCovered
		o.TargetID = cov.ID
		o.Status = string(cov.Status)
		o.CoveredBy = "lineage"
		res.Stats.CoveredExisting++
		return o
	}
	id := ledger.RuleID(kind, "global", text)
	if prev := ls.Rules[id]; prev != nil && prev.Origin != ledger.OriginOverviewSynth {
		// Same wording already in the ledger (exact key): that rule speaks for it.
		o.Target = TargetCovered
		o.CoveredBy = "wording"
		o.TargetID = id
		o.Status = string(prev.Status)
		res.Stats.CoveredExisting++
		return o
	}
	created := dayPrefix(p.Created)
	if created == "" {
		created = today
	}
	r := &ledger.LedgerRule{
		ID:           id,
		Kind:         kind,
		Scope:        "global",
		Text:         text,
		Exception:    strings.TrimSpace(p.Exception),
		Status:       ledger.StatusProposed,
		Origin:       ledger.OriginOverviewSynth,
		EvidenceIDs:  evidence,
		BoundClasses: bound,
		FirstSeen:    created,
		Subjects:     overview.EnrichSubjects(p),
		Provenance:   "overview:" + p.ID,
	}
	if kind == ledger.KindRule {
		r.Polarity = ledger.NormalizePolarity(p.Polarity)
	}
	for _, pole := range p.Poles {
		r.Poles = append(r.Poles, ledger.Pole{When: pole.When, Choice: pole.Choice})
	}
	prov := ledger.CollectRuleProvenanceV07(r, st)
	// Permission polarity: the wording first (grant_or_relax cues always win); otherwise the polarity the same leaf
	// evidence already carries through existing ledger rules; otherwise unknown, which blocks auto standing.
	ruleText := strings.TrimSpace(text + " " + r.Exception)
	r.PermissionPolarity = entry.ClassifyPermissionPolarity(ruleText, "")
	o.PolaritySource = "text"
	if r.PermissionPolarity == "" {
		if hint := sameSourcePolarity(polIdx, prov.Leaves); hint != "" {
			r.PermissionPolarity = entry.ClassifyPermissionPolarity(ruleText, hint)
			o.PolaritySource = "same_source"
			res.Stats.PolarityInherited++
		}
	}
	if r.PermissionPolarity == "" {
		o.PolaritySource = "unknown"
		res.Stats.PolarityUnknown++
		addReview("pattern", p.ID, "permission_polarity_unknown")
	}
	r.EvidenceCount = len(prov.Events)
	r.DistinctDays = slices.Clone(prov.Days)
	r.LastEvidenceAt = firstNonEmpty(prov.LatestActivityDay, dayPrefix(p.LastEvidence), created)
	o.Weeks, o.SceneTypes, o.Quotes = len(prov.UserWeeks), len(prov.SceneTypes), prov.Quotes
	o.AuditViolations = ledger.AuditProvenanceV07(prov)

	// Violation route (contracts only): the same-source correction days, judged by the one [硬] criterion the ledger
	// uses everywhere (MeetsHardViolationThreshold); the 60-day count is reported alongside.
	if kind == ledger.KindRule {
		events, days60, _ := ledger.ViolationRouteV07(st, ledger.RuleRootIDs(r), today)
		o.ViolationDays60 = days60
		for _, ev := range events {
			r.ViolationEvents = append(r.ViolationEvents, ev)
			r.ViolationIDs = append(r.ViolationIDs, ev.ID)
			if !slices.Contains(r.ViolationDays, ev.Day) {
				r.ViolationDays = append(r.ViolationDays, ev.Day)
			}
			if ev.Day > r.LastViolationAt {
				r.LastViolationAt = ev.Day
			}
		}
		r.ViolationCount = len(r.ViolationDays)
		r.RecentViol14d = ledger.CountRecentViolations(r, today, ledger.RecentViolationDays)
		o.ViolationRoute = ledger.MeetsHardViolationThreshold(r, today)
	}

	ok, basis, why := ls.MeetsSchemeA(r, st, today)
	o.SchemeA, o.SchemeAReason = ok, why
	o.GrantOrRelax = ledger.EffectivePermissionPolarity(r) == ledger.PermissionGrantOrRelax
	switch {
	case o.GrantOrRelax:
		// grant_or_relax never auto-promotes, whatever its evidence.
		res.Stats.GrantOrRelaxHeld++
		addReview("pattern", p.ID, "grant_or_relax_held")
	case ok:
		r.Status = ledger.StatusActive
		r.ConfirmedBy = "evidence_auto"
		r.ConfirmedAt = today
		basis.Method = ledger.PromotionMethodOverviewSynth
		r.PromotionBasis = basis
	case o.ViolationRoute:
		res.Stats.ViolationOnly++
		addReview("pattern", p.ID, "violation_route_without_scheme_a")
	}
	switch {
	case ok && o.ViolationRoute && kind == ledger.KindRule && !o.GrantOrRelax:
		o.Route = RouteBoth
	case ok && !o.GrantOrRelax:
		o.Route = RouteSchemeA
	case o.ViolationRoute:
		o.Route = RouteViolation
	default:
		o.Route = RouteNone
	}
	if p.ViolationCount >= HighViolationCount && r.Status != ledger.StatusHard {
		addReview("pattern", p.ID, "high_violation_not_hard")
	}
	if dup := ls.Rules[id]; dup != nil {
		// The same synthesized wording from another pattern: keep the first, account for the second.
		o.Target = TargetCovered
		o.CoveredBy = "synth_duplicate"
		o.TargetID = id
		o.Status = string(dup.Status)
		res.Stats.CoveredExisting++
		return o
	}
	ls.Rules[id] = r
	for _, c := range bound {
		classUse[c]++ // the rule is committed: its classes now count toward MaxRulesPerClass
	}
	res.Stats.RulesNew++
	switch r.Status {
	case ledger.StatusHard:
		res.Stats.RulesHard++
	case ledger.StatusActive:
		res.Stats.RulesActive++
	default:
		res.Stats.RulesProposed++
	}
	o.Target, o.TargetID, o.Status, o.HardReason = TargetLedgerRule, id, string(r.Status), r.HardReason
	v := ledger.VersionOfRule(r, st, created, run)
	o.ValidFrom = v.ValidFrom
	if v.ValidFrom < created {
		res.Stats.BackdatedVersions++
	}
	res.Versions = append(res.Versions, v)
	return o
}

// HighViolationCount marks the patterns whose carry-over is checked one by one (the >= 30 correction-day contracts).
const HighViolationCount = 30

func coveringRule(existing []*ledger.LedgerRule, kind ledger.RuleKind, text string) *ledger.LedgerRule {
	var best *ledger.LedgerRule
	bestScore := 0.0
	for _, r := range existing {
		if kind == ledger.KindRule && r.Kind != ledger.KindRule {
			continue
		}
		for _, t := range []string{r.Text, r.CompactText} {
			if strings.TrimSpace(t) == "" {
				continue
			}
			j, ov := norm.Jaccard(text, t), norm.Overlap(text, t)
			if j >= CoveredJaccard || ov >= CoveredOverlap {
				if s := max(j, ov); s > bestScore {
					best, bestScore = r, s
				}
			}
		}
	}
	return best
}

func migrateClaim(st *store.State, pt *portrait.Portrait, p *overview.Pattern, o Outcome,
	classUse map[string]int, th ledger.ClassThresholds, today, run string, res *Result, addReview func(kind, id, reason string)) Outcome {
	text := strings.TrimSpace(p.Text)
	if text == "" || pt == nil {
		o.Target = TargetSkipped
		return o
	}
	dim := entry.PortraitDimIdentityStage
	if o.Class == overview.ExitClassGuardrail {
		dim = entry.PortraitDimGuardrails
	}
	evidence, bound, binding := patternRoots(st, p, patternText(p), th, classUse)
	o.AbstractRefs = len(binding.AbstractIDs)
	o.BoundClasses = len(bound)
	for _, why := range binding.Review {
		o.Review = append(o.Review, why)
		addReview("pattern", p.ID, why)
	}
	roots := append(slices.Clone(evidence), bound...)
	prov := ledger.CollectLeafProvenanceV07(st, roots)
	o.Weeks, o.SceneTypes, o.Quotes = len(prov.UserWeeks), len(prov.SceneTypes), prov.Quotes
	o.AuditViolations = ledger.AuditProvenanceV07(prov)
	o.GrantOrRelax = entry.ClassifyPermissionPolarity(text, "") == entry.PermissionGrantOrRelax
	pass := prov.Quotes >= ledger.SchemeAMinNonS6Quotes && len(prov.UserWeeks) >= ledger.SchemeAMinISOWeeks &&
		len(prov.SceneTypes) >= ledger.SchemeAMinSceneTypes
	o.SchemeA = pass
	if !pass {
		o.SchemeAReason = "same_source_gate"
	}
	quotes := hydrateQuotes(st, prov, 3)
	o.QuotesAttached = len(quotes)
	status := entry.PortraitStatusProposed
	if pass && !o.GrantOrRelax && len(quotes) > 0 {
		status = entry.PortraitStatusConfirmed
	}
	if o.GrantOrRelax {
		res.Stats.GrantOrRelaxHeld++
		addReview("pattern", p.ID, "grant_or_relax_held")
	}
	created := dayPrefix(p.Created)
	if created == "" {
		created = today
	}
	cl := portrait.PortraitClaim{
		ID:              portrait.ClaimID(dim, text),
		Dimension:       dim,
		Text:            text,
		Status:          status,
		SourceKind:      portrait.SourceOverviewSynth,
		Confidence:      portrait.ConfidenceMedium,
		GuardrailExempt: dim == entry.PortraitDimGuardrails,
		EvidenceIDs:     roots,
		Subjects:        overview.EnrichSubjects(p),
		Quotes:          quotes,
		UpdatedAt:       firstNonEmpty(dayPrefix(p.LastEvidence), created),
	}
	if status == entry.PortraitStatusConfirmed {
		cl.Confidence = portrait.ConfidenceHigh
	}
	if existingClaim(pt, cl) {
		o.Target = TargetCovered
		o.TargetID = cl.ID
		res.Stats.CoveredExisting++
		return o
	}
	if !addClaim(pt, cl) {
		o.Target = TargetSkipped
		return o
	}
	res.Stats.ClaimsNew++
	if status == entry.PortraitStatusConfirmed {
		res.Stats.ClaimsConfirmed++
	} else {
		res.Stats.ClaimsProposed++
	}
	o.Target, o.TargetID, o.Status, o.Route = TargetPortraitClaim, cl.ID, status, RouteNone
	if pass {
		o.Route = RouteSchemeA
	}
	v := ledger.EntityVersion{
		EntityKind:   ledger.EntityPortraitClaim,
		EntityID:     cl.ID,
		ValidFrom:    created,
		Status:       status,
		Origin:       ledger.OriginOverviewSynth,
		Scope:        "global",
		MemoryClass:  claimMemoryClass(dim),
		PermPolarity: entry.ClassifyPermissionPolarity(text, ""),
		Text:         text,
		ProvSnapshot: ledger.VersionProv{ISOWeeks: len(prov.UserWeeks), SceneTypes: prov.SceneTypes, QuoteCnt: prov.Quotes},
		CreatedByRun: run,
	}
	v.VersionID = ledger.VersionIDOf(v)
	o.ValidFrom = v.ValidFrom
	if v.ValidFrom < created {
		res.Stats.BackdatedVersions++
	}
	res.Versions = append(res.Versions, v)
	return o
}

func claimMemoryClass(dim string) string {
	if dim == entry.PortraitDimGuardrails {
		return string(entry.ClassUniversalContract)
	}
	return string(entry.ClassCoreProfile)
}

// hydrateQuotes picks up to n of the user's own lines among prov's events, newest first, one per (day, ref).
func hydrateQuotes(st *store.State, prov ledger.RuleProvenanceV07, n int) []portrait.PortraitQuote {
	if st == nil || n <= 0 {
		return nil
	}
	var out []portrait.PortraitQuote
	for i := len(prov.Events) - 1; i >= 0 && len(out) < n; i-- {
		ev := prov.Events[i]
		leaf := st.Entries[ev.LeafID]
		if leaf == nil {
			continue
		}
		for _, e := range st.EntryEvidence(leaf) {
			if dayPrefix(e.Day) != ev.Day || strings.TrimSpace(e.Ref) != ev.Ref || !entry.IsOwnerQuote(e, st.QuoteHint(e.Ref), entry.ProfileDefault) {
				continue
			}
			q := strings.TrimSpace(st.QuoteOf(e))
			if q == "" {
				continue
			}
			out = append(out, portrait.PortraitQuote{Text: q, Ref: e.Ref, Day: ev.Day, Source: e.Source})
			break
		}
	}
	return out
}

func existingClaim(pt *portrait.Portrait, cl portrait.PortraitClaim) bool {
	for _, c := range pt.AllClaims() {
		if c.ID == cl.ID {
			return true
		}
		if c.Dimension == cl.Dimension && c.Status != entry.PortraitStatusRejected &&
			(norm.Jaccard(c.Shown(), cl.Text) >= CoveredJaccard || norm.Overlap(c.Shown(), cl.Text) >= CoveredOverlap) {
			return true
		}
	}
	return false
}

func addClaim(pt *portrait.Portrait, cl portrait.PortraitClaim) bool {
	for i := range pt.Sections {
		if pt.Sections[i].Dimension == cl.Dimension {
			pt.Sections[i].Claims = append(pt.Sections[i].Claims, cl)
			return true
		}
	}
	return false
}

// clonePortrait deep-copies p (the live snapshot must never be touched by a shadow migration).
func clonePortrait(p *portrait.Portrait) *portrait.Portrait {
	if p == nil {
		return portrait.New("")
	}
	b, err := json.Marshal(p)
	if err != nil {
		return portrait.New(p.Lang)
	}
	cp := &portrait.Portrait{}
	if err := json.Unmarshal(b, cp); err != nil {
		return portrait.New(p.Lang)
	}
	cp.Normalize()
	return cp
}

func dayPrefix(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

// AnonID is a short stable opaque label of an ID for reports (no wording, no raw IDs needed).
func AnonID(id string) string {
	h := sha256.Sum256([]byte(id))
	return hex.EncodeToString(h[:])[:10]
}

// polarityIndex maps every leaf entry of the existing live rules (and every entry linked to one by LedgerRef) to the
// known permission polarities of those rules.
func polarityIndex(st *store.State, existing []*ledger.LedgerRule) map[string]map[string]bool {
	idx := map[string]map[string]bool{}
	if st == nil {
		return idx
	}
	add := func(id, pol string) {
		if idx[id] == nil {
			idx[id] = map[string]bool{}
		}
		idx[id][pol] = true
	}
	byID := map[string]string{}
	for _, r := range existing {
		pol := ledger.EffectivePermissionPolarity(r)
		if pol == "" {
			continue
		}
		byID[r.ID] = pol
		leaves, _ := ledger.LeafEntriesV07(st, ledger.RuleRootIDs(r))
		for _, e := range leaves {
			add(e.ID, pol)
		}
	}
	for id, e := range st.Entries {
		if e == nil || e.LedgerRef == "" {
			continue
		}
		if pol, ok := byID[strings.TrimSpace(e.LedgerRef)]; ok {
			add(id, pol)
		}
	}
	return idx
}

// sameSourcePolarity is the permission polarity the leaves already carry: grant_or_relax if any rule over them grants
// or relaxes, else restrict_or_verify if any restricts, else neutral; "" when no known rule rests on them.
func sameSourcePolarity(idx map[string]map[string]bool, leaves []string) string {
	seen := map[string]bool{}
	for _, l := range leaves {
		for pol := range idx[l] {
			seen[pol] = true
		}
	}
	switch {
	case seen[ledger.PermissionGrantOrRelax]:
		return ledger.PermissionGrantOrRelax
	case seen[ledger.PermissionRestrictOrVerify]:
		return ledger.PermissionRestrictOrVerify
	case seen[ledger.PermissionNeutral]:
		return ledger.PermissionNeutral
	}
	return ""
}

// lineageIDs expands ids the way the standing compiler matches lineage (memsrc expandLineageIDs): each base ID, the
// ledger rule its entry links to, and its direct members.
func lineageIDs(st *store.State, ids []string) []string {
	var out []string
	add := func(id string) {
		if id = ledger.BaseEntryID(strings.TrimSpace(id)); id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for _, raw := range ids {
		b := ledger.BaseEntryID(raw)
		if b == "" {
			continue
		}
		add(b)
		if st == nil {
			continue
		}
		if e := st.Entries[b]; e != nil {
			add(e.LedgerRef)
			for _, m := range e.Members {
				add(m)
			}
		}
	}
	return out
}

// qualifiedLineageIndex maps every lineage ID of the existing standing-qualified rules to those rules.
func qualifiedLineageIndex(st *store.State, ls *ledger.State, existing []*ledger.LedgerRule, today string,
	pol ledger.Policy) map[string][]*ledger.LedgerRule {
	idx := map[string][]*ledger.LedgerRule{}
	if st == nil || ls == nil {
		return idx
	}
	for _, r := range existing {
		if !ls.StandingQualified(r, st, today, pol) {
			continue
		}
		ids := append(lineageIDs(st, ledger.RuleRootIDs(r)), r.ID)
		for _, id := range ids {
			if !slices.Contains(idx[id], r) {
				idx[id] = append(idx[id], r)
			}
		}
	}
	return idx
}

// lineageCoveringRule returns the strongest standing-qualified rule sharing lineage with roots ([硬] before active,
// then ID order), or nil.
func lineageCoveringRule(st *store.State, idx map[string][]*ledger.LedgerRule, roots []string) *ledger.LedgerRule {
	var best *ledger.LedgerRule
	rank := func(r *ledger.LedgerRule) int {
		if r.Status == ledger.StatusHard {
			return 0
		}
		return 1
	}
	for _, id := range lineageIDs(st, roots) {
		for _, r := range idx[id] {
			if best == nil || rank(r) < rank(best) || (rank(r) == rank(best) && r.ID < best.ID) {
				best = r
			}
		}
	}
	return best
}

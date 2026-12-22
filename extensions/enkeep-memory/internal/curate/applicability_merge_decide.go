package curate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const siblingIDSuffix = "-ap"

// SameTextGroupID strips a trailing applicability-split suffix ("-ap<N>", N >= 1)
// so entries sharing a canonical base ID resolve to one group ID. Retained with
// its stable signature for cross-package callers.
func SameTextGroupID(id string) string {
	idx := strings.LastIndex(id, siblingIDSuffix)
	if idx <= 0 {
		return id
	}
	num := id[idx+len(siblingIDSuffix):]
	if len(num) == 0 || num[0] == '0' {
		return id
	}
	for i := 0; i < len(num); i++ {
		if num[i] < '0' || num[i] > '9' {
			return id
		}
	}
	return id[:idx]
}

// PlaceClass classifies a single entry's standalone PlaceApplicability
// computed by internal/settle (never inspecting raw scope fields directly).
type PlaceClass string

const (
	PlaceClassUnlimited     PlaceClass = "unlimited"      // explicit global or person fact
	PlaceClassLimited       PlaceClass = "limited"        // bound to concrete place node(s)
	PlaceClassUnstatedPlace PlaceClass = "unstated_place" // unstated, concrete UsedAt location, no main root
	PlaceClassUnstatedMain  PlaceClass = "unstated_main"  // unstated, MainRootSystems non-empty
	PlaceClassUnstatedNone  PlaceClass = "unstated_none"  // unstated, unlocated or empty UsedAt, no main root
)

// MergeTableCell names each unordered row (1..11) of the applicability merge
// decision table.
type MergeTableCell string

const (
	MergeCellRow1UnlimitedUnlimited   MergeTableCell = "row1_unlimited_unlimited"
	MergeCellRow2UnlimitedLimited     MergeTableCell = "row2_unlimited_limited"
	MergeCellRow3UnlimitedUnstated    MergeTableCell = "row3_unlimited_unstated"
	MergeCellRow4LimitedLimited       MergeTableCell = "row4_limited_limited"
	MergeCellRow5LimitedUnstatedPlace MergeTableCell = "row5_limited_unstated_place"
	MergeCellRow6LimitedUnstatedMain  MergeTableCell = "row6_limited_unstated_main"
	MergeCellRow7LimitedUnstatedNone  MergeTableCell = "row7_limited_unstated_none"
	MergeCellRow8UnstatedPlacePair    MergeTableCell = "row8_unstated_place_pair"
	MergeCellRow9UnstatedPlaceMain    MergeTableCell = "row9_unstated_place_main"
	MergeCellRow10UnstatedWithNone    MergeTableCell = "row10_unstated_with_none"
	MergeCellRow11UnstatedMainPair    MergeTableCell = "row11_unstated_main_pair"
)

// MergeKeepSeparateReason reports why DecideApplicabilityMerge chose to keep
// two same-statement entries separate rather than merging them.
type MergeKeepSeparateReason string

const (
	KeepSeparateNone              MergeKeepSeparateReason = ""
	KeepSeparateUnlimitedLimited  MergeKeepSeparateReason = "unlimited_plus_limited"
	KeepSeparateLimitedUnstated   MergeKeepSeparateReason = "limited_plus_unstated"
	KeepSeparateReachMismatch     MergeKeepSeparateReason = "binding_reach_mismatch"
	KeepSeparateActorTimeMismatch MergeKeepSeparateReason = "actor_or_time_mismatch"
	KeepSeparateConditionMismatch MergeKeepSeparateReason = "condition_clause_mismatch"
	KeepSeparateCrossSystem       MergeKeepSeparateReason = "cross_system_limited"
	KeepSeparatePostCheckMismatch MergeKeepSeparateReason = "post_check_mismatch"
)

// ApplicabilityMergeOptions provides optional read-only context to
// DecideApplicabilityMerge. Nil slices are safe and lean conservatively toward
// keeping entries separate. Applicability corrections are intentionally not
// compared here (handled at the same-text group level in a follow-up package).
type ApplicabilityMergeOptions struct {
	State          *store.State
	KnownProjects  []string
	MainSpaceNames []string
	// AdjustInput is an optional pure hook allowing callers or tests to supply
	// fields that settle.ApplicabilityFromEntry leaves unset (AddressedActors,
	// TodoEnd, TimeUnlimitedStated). Corrections are always ignored.
	AdjustInput func(e *entry.Entry, in *settle.ApplicabilityInput)
}

// ApplicabilityMergeDecision is the deterministic, order-independent result of
// DecideApplicabilityMerge. Swapping (a, b) yields identical Merge, Reason,
// Cell, MergedScopes, MergedScopeDefaulted, CandidateLegacyDefaultGlobal,
// MergedReach, MergedHorizon, and MergedVt.
type ApplicabilityMergeDecision struct {
	Merge                        bool
	Reason                       MergeKeepSeparateReason
	Cell                         MergeTableCell
	ClassA                       PlaceClass
	ClassB                       PlaceClass
	MergedScopes                 []entry.Scope
	MergedScopeDefaulted         bool
	CandidateLegacyDefaultGlobal bool
	MergedReach                  string
	MergedHorizon                string
	MergedVt                     *entry.ValidTime
	Candidate                    *entry.Entry
}

// decideApplicabilityMergeSafe invokes DecideApplicabilityMerge for read-only
// shadow telemetry with panic recovery so an unexpected error can never
// interrupt legacy merge execution.
func decideApplicabilityMergeSafe(a, b *entry.Entry, opts ApplicabilityMergeOptions, logf func(string, ...any)) (dec ApplicabilityMergeDecision, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			ok = false
			shadowDecisionPanicCount.Add(1)
			if logf != nil {
				logf("curate: shadow DecideApplicabilityMerge recovered panic: %v", r)
			}
		}
	}()
	return DecideApplicabilityMerge(a, b, opts), true
}

// DecideApplicabilityMerge is the single pure decision function governing
// whether two entries with differing applicability may merge under
// applicability_merge=on (and how shadow mode counts them). It performs no I/O,
// calls no model, ignores applicability corrections, and does not depend on
// which argument is the host.
//
// Intentional legacy entry-level reading: this function evaluates write-time
// merge compatibility of two candidate entries before they are merged (when
// their per-group claims have not yet been combined). Per-group legacy-vs-claims
// comparisons (ShownDiff/CiteDiff/FoldInexact) are not run in RunDaily; they
// are produced offline by AuditClaimsState (invoked by exit-audit under
// claims_read=shadow or on).
//
// Merge rules (all must hold, otherwise keep separate):
//  1. Table cell in rows 1, 3, 4, 8-11 (limited only merges with limited:
//     row 2 unlimited+limited and rows 5-7 limited+unstated stay separate).
//  2. Binding reach values (project, one_off) must match across both parties;
//     non-binding values ("", task_kind, cross_project, every_turn) merge by
//     fixed order [task_kind, cross_project, every_turn]. Horizon does not
//     block merges and takes the shorter non-empty value.
//  3. Actor compares only (Value, LimitedTo, Excluded, ExcludeAll), ignoring
//     SeenAt/Basis. Time compares only upper bounds (Vt.T, TodoEnd); start
//     date (Vt.F) takes the earlier bound (unbounded "" is earliest).
//  4. Normalized Situation and Exception clauses must match (empty vs
//     non-empty counts as different).
//  5. Limited merges (row 4) spanning multiple systems stay separate.
//  6. Recomputing internal/settle on an order-independent read-only candidate
//     merged entry (no flags written, no evidence truncation) must match the
//     table row, preserve the exact union of LimitedTo and MainRootSystems,
//     and preserve Actor and Time upper bounds.
func DecideApplicabilityMerge(a, b *entry.Entry, opts ApplicabilityMergeOptions) ApplicabilityMergeDecision {
	inA := buildPartyApplicabilityInput(a, opts)
	inB := buildPartyApplicabilityInput(b, opts)
	appA := settle.ComputeApplicability(inA)
	appB := settle.ComputeApplicability(inB)

	classA := classifyPlace(appA.Place)
	classB := classifyPlace(appB.Place)
	cell := mergeTableCell(classA, classB)

	dec := ApplicabilityMergeDecision{
		Cell:   cell,
		ClassA: classA,
		ClassB: classB,
	}

	// Condition 1: limited only merges with limited (row 2 and rows 5-7 stay separate).
	if cell == MergeCellRow2UnlimitedLimited {
		dec.Reason = KeepSeparateUnlimitedLimited
		return dec
	}
	if isLimitedUnstatedCell(cell) {
		dec.Reason = KeepSeparateLimitedUnstated
		return dec
	}

	// Condition 2: symmetric binding-reach check; non-binding reaches and horizon merge deterministically.
	mergedReach, reachOK := entry.MergeReachScoped(leverageReachOf(a), leverageReachOf(b))
	if !reachOK {
		dec.Reason = KeepSeparateReachMismatch
		return dec
	}
	mergedHorizon := entry.MergeHorizonScoped(leverageHorizonOf(a), leverageHorizonOf(b))

	// Condition 3: actor (4 binding fields only) and time upper bounds (Vt.T, TodoEnd) must match.
	if !actorBindingEqual(appA.Actor, appB.Actor) || !timeUpperBoundsEqual(appA.Time, appB.Time) {
		dec.Reason = KeepSeparateActorTimeMismatch
		return dec
	}

	// Condition 4: normalized Situation and Exception clauses must match.
	if !conditionClausesEqual(a, b) {
		dec.Reason = KeepSeparateConditionMismatch
		return dec
	}

	// Condition 5: limited merges spanning multiple systems lose their system
	// coordinate in internal/settle and would widen; keep separate.
	if cell == MergeCellRow4LimitedLimited && len(combinedEntrySystems(opts.State, a, b)) > 1 {
		dec.Reason = KeepSeparateCrossSystem
		return dec
	}

	// Condition 5b (unresolved project scope names): when KnownProjects is not
	// passed here, a project scope name that fails to resolve against local
	// evidence/seed could later resolve at an exit with a non-empty project
	// catalog. Exempt PersonFact parties (for whom scope names are citations
	// only); otherwise require both parties' unresolved-name sets (normalized
	// with normCoord) and evidence system sets to match identically, and reject
	// mixing unlimited with a non-unlimited unresolved-name party.
	unresA := unresolvedProjectScopeNames(inA)
	unresB := unresolvedProjectScopeNames(inB)
	if len(unresA) > 0 || len(unresB) > 0 {
		if !slices.Equal(unresA, unresB) {
			dec.Reason = KeepSeparatePostCheckMismatch
			return dec
		}
		if !stringSetEqual(combinedEntrySystems(opts.State, a), combinedEntrySystems(opts.State, b)) {
			dec.Reason = KeepSeparatePostCheckMismatch
			return dec
		}
		if (classA == PlaceClassUnlimited) != (classB == PlaceClassUnlimited) {
			dec.Reason = KeepSeparatePostCheckMismatch
			return dec
		}
	}

	// Condition 6: build an order-independent read-only candidate merged entry
	// (no flags written, no 60-row truncation since it is never persisted) and
	// verify internal/settle invariants.
	mergedVt := mergeValidTimeBounds(appA.Time.Vt, appB.Time.Vt)
	cand := buildOrderIndependentCandidate(a, b, cell, mergedReach, mergedHorizon, mergedVt, opts)
	candLegacyDefaultGlobal := hasGlobalScope(cand.Scopes) && !(EntryHasExplicitGlobalInState(opts.State, a) || EntryHasExplicitGlobalInState(opts.State, b))
	inMerged := settle.ApplicabilityFromEntry(cand, candLegacyDefaultGlobal, nil, opts.KnownProjects)
	inMerged.MainSpaceNames = opts.MainSpaceNames
	if len(inA.AddressedActors) > 0 {
		inMerged.AddressedActors = slices.Clone(inA.AddressedActors)
	}
	if inA.TodoEnd != nil {
		te := *inA.TodoEnd
		inMerged.TodoEnd = &te
	}
	inMerged.TimeUnlimitedStated = inA.TimeUnlimitedStated && inB.TimeUnlimitedStated

	mergedApp := settle.ComputeApplicability(inMerged)
	wantClass := expectedMergedPlaceClass(cell, classA, classB)
	if classifyPlace(mergedApp.Place) != wantClass {
		dec.Reason = KeepSeparatePostCheckMismatch
		dec.Candidate = cand
		dec.CandidateLegacyDefaultGlobal = candLegacyDefaultGlobal
		return dec
	}
	if !inMerged.PersonFact {
		unresMerged := unresolvedProjectScopeNames(inMerged)
		if !slices.Equal(unresMerged, unresA) {
			dec.Reason = KeepSeparatePostCheckMismatch
			dec.Candidate = cand
			dec.CandidateLegacyDefaultGlobal = candLegacyDefaultGlobal
			return dec
		}
	}
	if cell == MergeCellRow4LimitedLimited {
		wantLimited := unionPlaces(appA.Place.LimitedTo, appB.Place.LimitedTo)
		if mergedApp.Place.Value != settle.TriLimited || !placeSliceEqual(mergedApp.Place.LimitedTo, wantLimited) {
			dec.Reason = KeepSeparatePostCheckMismatch
			dec.Candidate = cand
			dec.CandidateLegacyDefaultGlobal = candLegacyDefaultGlobal
			return dec
		}
	} else if len(mergedApp.Place.LimitedTo) != 0 {
		dec.Reason = KeepSeparatePostCheckMismatch
		dec.Candidate = cand
		dec.CandidateLegacyDefaultGlobal = candLegacyDefaultGlobal
		return dec
	}
	wantMainRoots := unionSortedStrings(appA.Place.MainRootSystems, appB.Place.MainRootSystems)
	if !slices.Equal(mergedApp.Place.MainRootSystems, wantMainRoots) {
		dec.Reason = KeepSeparatePostCheckMismatch
		dec.Candidate = cand
		dec.CandidateLegacyDefaultGlobal = candLegacyDefaultGlobal
		return dec
	}
	if !actorBindingEqual(mergedApp.Actor, appA.Actor) || !timeUpperBoundsEqual(mergedApp.Time, appA.Time) {
		dec.Reason = KeepSeparatePostCheckMismatch
		dec.Candidate = cand
		dec.CandidateLegacyDefaultGlobal = candLegacyDefaultGlobal
		return dec
	}

	dec.Merge = true
	dec.Reason = KeepSeparateNone
	dec.MergedScopes = slices.Clone(cand.Scopes)
	dec.MergedScopeDefaulted = cand.ScopeDefaulted
	dec.CandidateLegacyDefaultGlobal = candLegacyDefaultGlobal
	dec.MergedReach = mergedReach
	dec.MergedHorizon = mergedHorizon
	if mergedVt != nil {
		vt := *mergedVt
		dec.MergedVt = &vt
	}
	dec.Candidate = cand
	return dec
}

// EntryDecisionSignature computes a deterministic feature key capturing the
// decision-relevant dimensions of one entry (place class, binding reach,
// actor/time keys, normalized condition-clause digest, system set, and concrete
// scope names). Distinct signature count within a same-text group provides the
// shadow-mode upper bound on sibling count under applicability_merge=on.
func EntryDecisionSignature(e *entry.Entry, opts ApplicabilityMergeOptions) string {
	if e == nil {
		return ""
	}
	in := buildPartyApplicabilityInput(e, opts)
	app := settle.ComputeApplicability(in)
	cls := classifyPlace(app.Place)
	reach := leverageReachOf(e)
	reachKey := "nonbinding"
	if entry.IsBindingReach(reach) {
		reachKey = "binding:" + reach
	}
	actorKey := fmt.Sprintf("%s|%v|%v|%v", app.Actor.Value, app.Actor.LimitedTo, app.Actor.Excluded, app.Actor.ExcludeAll)
	vtT, todoID, todoAt := "", "", ""
	if app.Time.Vt != nil {
		vtT = strings.TrimSpace(app.Time.Vt.T)
	}
	if app.Time.TodoEnd != nil {
		todoID = strings.TrimSpace(app.Time.TodoEnd.TodoID)
		todoAt = strings.TrimSpace(app.Time.TodoEnd.ResolvedAt)
	}
	timeKey := vtT + "|" + todoID + "|" + todoAt
	condHash := sha256.Sum256([]byte(normalizeConditionClause(e.Situation) + "\x00" + normalizeConditionClause(e.Exception)))
	sysMap := combinedEntrySystems(opts.State, e)
	sysList := make([]string, 0, len(sysMap))
	for s := range sysMap {
		sysList = append(sysList, s)
	}
	sort.Strings(sysList)
	var concreteNames []string
	for _, sc := range e.Scopes {
		if sc.Kind != "" && sc.Kind != entry.ScopeGlobal {
			concreteNames = append(concreteNames, sc.Kind+":"+norm.Q(sc.Name))
		}
	}
	sort.Strings(concreteNames)
	unresNames := unresolvedProjectScopeNames(in)
	return strings.Join([]string{
		string(cls),
		reachKey,
		actorKey,
		timeKey,
		hex.EncodeToString(condHash[:8]),
		strings.Join(sysList, ","),
		strings.Join(concreteNames, ","),
		strings.Join(unresNames, ","),
	}, "||")
}

// normalizeConditionClause normalizes a Situation or Exception clause for
// merge-compatibility comparison: trims surrounding whitespace, unifies
// full-width and half-width ASCII/CJK punctuation, and collapses consecutive
// whitespace into single ASCII spaces.
func normalizeConditionClause(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\u3000':
			b.WriteByte(' ')
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(r - 0xFEE0)
		case r == '，' || r == '、':
			b.WriteByte(',')
		case r == '。':
			b.WriteByte('.')
		case r == '；':
			b.WriteByte(';')
		case r == '：':
			b.WriteByte(':')
		case r == '！':
			b.WriteByte('!')
		case r == '？':
			b.WriteByte('?')
		case r == '（':
			b.WriteByte('(')
		case r == '）':
			b.WriteByte(')')
		case r == '【' || r == '「' || r == '『':
			b.WriteByte('[')
		case r == '】' || r == '」' || r == '』':
			b.WriteByte(']')
		case r == '“' || r == '”':
			b.WriteByte('"')
		case r == '‘' || r == '’':
			b.WriteByte('\'')
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func conditionClausesEqual(a, b *entry.Entry) bool {
	sa, ea := "", ""
	if a != nil {
		sa, ea = a.Situation, a.Exception
	}
	sb, eb := "", ""
	if b != nil {
		sb, eb = b.Situation, b.Exception
	}
	return normalizeConditionClause(sa) == normalizeConditionClause(sb) &&
		normalizeConditionClause(ea) == normalizeConditionClause(eb)
}

func classifyPlace(p settle.PlaceApplicability) PlaceClass {
	switch p.Value {
	case settle.TriUnlimited:
		return PlaceClassUnlimited
	case settle.TriLimited:
		return PlaceClassLimited
	default:
		if len(p.MainRootSystems) > 0 {
			return PlaceClassUnstatedMain
		}
		for _, u := range p.UsedAt {
			if strings.TrimSpace(u.System) != "" &&
				(strings.TrimSpace(u.Space) != "" || strings.TrimSpace(u.Project) != "" || strings.TrimSpace(u.Task) != "") {
				return PlaceClassUnstatedPlace
			}
		}
		return PlaceClassUnstatedNone
	}
}

func placeClassOrder(c PlaceClass) int {
	switch c {
	case PlaceClassUnlimited:
		return 0
	case PlaceClassLimited:
		return 1
	case PlaceClassUnstatedPlace:
		return 2
	case PlaceClassUnstatedMain:
		return 3
	default:
		return 4
	}
}

func mergeTableCell(a, b PlaceClass) MergeTableCell {
	if placeClassOrder(b) < placeClassOrder(a) {
		a, b = b, a
	}
	switch {
	case a == PlaceClassUnlimited && b == PlaceClassUnlimited:
		return MergeCellRow1UnlimitedUnlimited
	case a == PlaceClassUnlimited && b == PlaceClassLimited:
		return MergeCellRow2UnlimitedLimited
	case a == PlaceClassUnlimited:
		return MergeCellRow3UnlimitedUnstated
	case a == PlaceClassLimited && b == PlaceClassLimited:
		return MergeCellRow4LimitedLimited
	case a == PlaceClassLimited && b == PlaceClassUnstatedPlace:
		return MergeCellRow5LimitedUnstatedPlace
	case a == PlaceClassLimited && b == PlaceClassUnstatedMain:
		return MergeCellRow6LimitedUnstatedMain
	case a == PlaceClassLimited && b == PlaceClassUnstatedNone:
		return MergeCellRow7LimitedUnstatedNone
	case a == PlaceClassUnstatedPlace && b == PlaceClassUnstatedPlace:
		return MergeCellRow8UnstatedPlacePair
	case a == PlaceClassUnstatedPlace && b == PlaceClassUnstatedMain:
		return MergeCellRow9UnstatedPlaceMain
	case a == PlaceClassUnstatedMain && b == PlaceClassUnstatedMain:
		return MergeCellRow11UnstatedMainPair
	default:
		return MergeCellRow10UnstatedWithNone
	}
}

func isLimitedUnstatedCell(cell MergeTableCell) bool {
	return cell == MergeCellRow5LimitedUnstatedPlace ||
		cell == MergeCellRow6LimitedUnstatedMain ||
		cell == MergeCellRow7LimitedUnstatedNone
}

func expectedMergedPlaceClass(cell MergeTableCell, a, b PlaceClass) PlaceClass {
	switch cell {
	case MergeCellRow1UnlimitedUnlimited, MergeCellRow3UnlimitedUnstated:
		return PlaceClassUnlimited
	case MergeCellRow4LimitedLimited:
		return PlaceClassLimited
	case MergeCellRow8UnstatedPlacePair:
		return PlaceClassUnstatedPlace
	case MergeCellRow9UnstatedPlaceMain, MergeCellRow11UnstatedMainPair:
		return PlaceClassUnstatedMain
	case MergeCellRow10UnstatedWithNone:
		if a == PlaceClassUnstatedMain || b == PlaceClassUnstatedMain {
			return PlaceClassUnstatedMain
		}
		if a == PlaceClassUnstatedPlace || b == PlaceClassUnstatedPlace {
			return PlaceClassUnstatedPlace
		}
		return PlaceClassUnstatedNone
	default:
		return PlaceClassUnstatedNone
	}
}

func leverageReachOf(e *entry.Entry) string {
	if e == nil || e.Leverage == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(e.Leverage.Reach))
}

func leverageHorizonOf(e *entry.Entry) string {
	if e == nil || e.Leverage == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(e.Leverage.Horizon))
}

// actorBindingEqual compares only the four binding actor fields (Value,
// LimitedTo, Excluded, ExcludeAll), deliberately ignoring SeenAt and Basis.
func actorBindingEqual(a, b settle.ActorApplicability) bool {
	return a.Value == b.Value &&
		a.ExcludeAll == b.ExcludeAll &&
		slices.Equal(a.LimitedTo, b.LimitedTo) &&
		slices.Equal(a.Excluded, b.Excluded)
}

func todoEndEqual(a, b *settle.TodoEndRef) bool {
	ai, ar := "", ""
	if a != nil {
		ai = strings.TrimSpace(a.TodoID)
		ar = strings.TrimSpace(a.ResolvedAt)
	}
	bi, br := "", ""
	if b != nil {
		bi = strings.TrimSpace(b.TodoID)
		br = strings.TrimSpace(b.ResolvedAt)
	}
	return ai == bi && ar == br
}

// timeUpperBoundsEqual compares only the two time upper bounds (Vt.T end date
// and TodoEnd), ignoring start date Vt.F, RoughHorizon, SeedExpiring, and Basis.
func timeUpperBoundsEqual(a, b settle.TimeApplicability) bool {
	at, bt := "", ""
	if a.Vt != nil {
		at = strings.TrimSpace(a.Vt.T)
	}
	if b.Vt != nil {
		bt = strings.TrimSpace(b.Vt.T)
	}
	return at == bt && todoEndEqual(a.TodoEnd, b.TodoEnd)
}

// mergeValidTimeBounds combines two valid-time blocks whose end dates match:
// start date takes the earlier bound (unbounded "" is earlier than any finite
// date); end date is the shared T; precision preserves the finer precision.
func mergeValidTimeBounds(a, b *entry.ValidTime) *entry.ValidTime {
	af, at, ap, ab := "", "", "", ""
	if a != nil {
		af = strings.TrimSpace(a.F)
		at = strings.TrimSpace(a.T)
		ap = strings.TrimSpace(a.P)
		ab = strings.TrimSpace(a.B)
	}
	bf, bt, bp, bb := "", "", "", ""
	if b != nil {
		bf = strings.TrimSpace(b.F)
		bt = strings.TrimSpace(b.T)
		bp = strings.TrimSpace(b.P)
		bb = strings.TrimSpace(b.B)
	}
	mergedT := at
	if mergedT == "" {
		mergedT = bt
	}
	var mergedF string
	switch {
	case af == "" || bf == "":
		// Either party has an open start (-inf); union starts unbounded.
		mergedF = ""
	case compareStartDate(af, bf) <= 0:
		mergedF = af
	default:
		mergedF = bf
	}
	if mergedF == "" && mergedT == "" {
		return nil
	}
	mergedP := pickFinerVTPrec(ap, bp)
	mergedB := ab
	if mergedB == "" || (bb != "" && bb < mergedB) {
		mergedB = bb
	}
	return &entry.ValidTime{F: mergedF, T: mergedT, P: mergedP, B: mergedB}
}

func padStartDate(s string) string {
	s = strings.TrimSpace(s)
	switch len(s) {
	case 4:
		return s + "-01-01"
	case 7:
		return s + "-01"
	default:
		return s
	}
}

func compareStartDate(a, b string) int {
	pa, pb := padStartDate(a), padStartDate(b)
	if pa < pb {
		return -1
	}
	if pa > pb {
		return 1
	}
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func vtPrecRank(p string) int {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case entry.VTPrecDay:
		return 3
	case entry.VTPrecMonth:
		return 2
	case entry.VTPrecYear:
		return 1
	default:
		return 0
	}
}

func pickFinerVTPrec(a, b string) string {
	ra, rb := vtPrecRank(a), vtPrecRank(b)
	if ra > rb {
		return a
	}
	if rb > ra {
		return b
	}
	if a != "" {
		return a
	}
	return b
}

func entryEffectiveEvidence(st *store.State, e *entry.Entry) []entry.Evidence {
	if e == nil {
		return nil
	}
	if st == nil || len(e.Members) == 0 {
		return st.EntryEvidence(e)
	}
	var out []entry.Evidence
	out = append(out, st.EntryEvidence(e)...)
	var walk func(mids []string, depth int)
	walk = func(mids []string, depth int) {
		if depth >= 2 {
			return
		}
		for _, id := range mids {
			m := st.Entries[id]
			if m == nil || m.Deleted {
				continue
			}
			out = append(out, st.EntryEvidence(m)...)
			if len(m.Members) > 0 {
				walk(m.Members, depth+1)
			}
		}
	}
	walk(e.Members, 0)
	return out
}

func buildPartyApplicabilityInput(e *entry.Entry, opts ApplicabilityMergeOptions) settle.ApplicabilityInput {
	evs := entryEffectiveEvidence(opts.State, e)
	in := settle.ApplicabilityFromEntryWithEvidence(e, evs, EntryLegacyDefaultGlobalInState(opts.State, e), nil, opts.KnownProjects)
	in.MainSpaceNames = opts.MainSpaceNames
	if opts.AdjustInput != nil {
		opts.AdjustInput(e, &in)
		in.Corrections = nil // applicability corrections never participate in merge judgment
	}
	return in
}

func combinedEntrySystems(st *store.State, entries ...*entry.Entry) map[string]bool {
	out := map[string]bool{}
	for _, e := range entries {
		if e == nil {
			continue
		}
		for _, ev := range entryEffectiveEvidence(st, e) {
			if sys := strings.ToLower(strings.TrimSpace(settle.SystemOfSource(ev.Source, ev.Ref))); sys != "" {
				out[sys] = true
			}
		}
		if e.Seed != nil {
			if src := strings.ToLower(strings.TrimSpace(e.Seed.Source)); src != "" {
				out[src] = true
			}
		}
	}
	return out
}

// buildOrderIndependentCandidate constructs a deterministic, order-independent
// read-only merged Entry projection for DecideApplicabilityMerge post-checking.
// Never writes Flags and does not truncate evidence (never persisted).
func buildOrderIndependentCandidate(a, b *entry.Entry, _ MergeTableCell, mergedReach, mergedHorizon string, mergedVt *entry.ValidTime, opts ApplicabilityMergeOptions) *entry.Entry {
	st := opts.State
	cand := &entry.Entry{}

	// 1. Scopes: deduplicated, sorted with global first, order-independent display.
	cand.Scopes = mergeScopesOrderIndependent(scopesOfEntry(a), scopesOfEntry(b))
	partyA := ScopeParty{Scopes: scopesOfEntry(a), Defaulted: a != nil && a.ScopeDefaulted, ExplicitGlobal: EntryHasExplicitGlobalInState(st, a)}
	partyB := ScopeParty{Scopes: scopesOfEntry(b), Defaulted: b != nil && b.ScopeDefaulted, ExplicitGlobal: EntryHasExplicitGlobalInState(st, b)}
	cand.ScopeDefaulted = resolveScopeDefaulted(cand.Scopes, partyA, partyB)

	// 2. Evidence: order-independent dedup + sort without 60-row truncation.
	cand.Evidence = mergeEvidenceDedupSorted(entryEffectiveEvidence(st, a), entryEffectiveEvidence(st, b))

	// 4. Seed: order-independent selection if present. When the union start is
	//    unbounded (mergedVt == nil or mergedVt.F == ""), clear Seed.Effective on
	//    the candidate copy so a seed start date cannot restrict an unbounded partner.
	cand.Seed = pickSeedOrderIndependent(a, b)
	if cand.Seed != nil && (mergedVt == nil || strings.TrimSpace(mergedVt.F) == "") {
		cand.Seed.Effective = ""
	}

	// 5. PersonFact preservation (OR of the two parties, order-independent).
	if (a != nil && a.MemoryClass == entry.ClassCoreProfile) || (b != nil && b.MemoryClass == entry.ClassCoreProfile) {
		cand.MemoryClass = entry.ClassCoreProfile
	}
	aSelf := a != nil && st.EntrySelfFact(a)
	bSelf := b != nil && st.EntrySelfFact(b)
	switch {
	case aSelf && bSelf:
		cand.Facet = entry.Persona
		if a.Type <= b.Type {
			cand.Type = a.Type
		} else {
			cand.Type = b.Type
		}
	case aSelf:
		cand.Facet = a.Facet
		cand.Type = a.Type
	case bSelf:
		cand.Facet = b.Facet
		cand.Type = b.Type
	}

	// 6. Reach, Horizon, and merged valid-time block.
	if mergedReach != "" || mergedHorizon != "" {
		cand.Leverage = &entry.Leverage{Reach: mergedReach, Horizon: mergedHorizon}
	}
	if mergedVt != nil {
		vt := *mergedVt
		cand.Vt = &vt
	}
	return cand
}

func scopesOfEntry(e *entry.Entry) []entry.Scope {
	if e == nil {
		return nil
	}
	return e.Scopes
}

func mergeScopesOrderIndependent(a, b []entry.Scope) []entry.Scope {
	type key struct {
		kind string
		name string
	}
	byKey := map[key]entry.Scope{}
	add := func(list []entry.Scope) {
		for _, sc := range list {
			k := strings.TrimSpace(sc.Kind)
			if k == "" {
				continue
			}
			n := strings.TrimSpace(sc.Name)
			if k == entry.ScopeGlobal {
				n = ""
			}
			ck := key{kind: k, name: norm.Q(n)}
			clean := entry.Scope{Kind: k, Name: n}
			if prev, exists := byKey[ck]; !exists || clean.Name < prev.Name {
				byKey[ck] = clean
			}
		}
	}
	add(a)
	add(b)
	if len(byKey) == 0 {
		return nil
	}
	out := make([]entry.Scope, 0, len(byKey))
	for _, sc := range byKey {
		out = append(out, sc)
	}
	sort.Slice(out, func(i, j int) bool {
		gi := out[i].Kind == entry.ScopeGlobal
		gj := out[j].Kind == entry.ScopeGlobal
		if gi != gj {
			return gi
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		qi, qj := norm.Q(out[i].Name), norm.Q(out[j].Name)
		if qi != qj {
			return qi < qj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func normScopeCoord(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), " ")
}

func stringSetEqual(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// unresolvedProjectScopeNames mirrors internal/settle's ScopeProject name
// resolution check. PersonFact inputs are exempt (scope names are citations
// only and never bind place).
func unresolvedProjectScopeNames(in settle.ApplicabilityInput) []string {
	if in.PersonFact || in.Seed != nil {
		return nil
	}
	known := map[string]bool{}
	for _, p := range in.KnownProjects {
		if k := normScopeCoord(p); k != "" {
			known[k] = true
		}
	}
	evWS := map[string]bool{}
	for _, ev := range in.Evidence {
		if k := normScopeCoord(ev.Workspace); k != "" {
			evWS[k] = true
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, sc := range in.Scopes {
		if sc.Kind != entry.ScopeProject {
			continue
		}
		n := normScopeCoord(sc.Name)
		if n == "" || known[n] || evWS[n] || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func evidenceLess(a, b entry.Evidence) bool {
	if a.Day != b.Day {
		return a.Day < b.Day
	}
	if a.Ref != b.Ref {
		return a.Ref < b.Ref
	}
	if a.N != b.N {
		return a.N < b.N
	}
	if a.Seq != b.Seq {
		return a.Seq < b.Seq
	}
	if a.Source != b.Source {
		return a.Source < b.Source
	}
	if a.Workspace != b.Workspace {
		return a.Workspace < b.Workspace
	}
	if a.Space != b.Space {
		return a.Space < b.Space
	}
	if a.Era != b.Era {
		return a.Era < b.Era
	}
	if a.Who != b.Who {
		return a.Who < b.Who
	}
	if a.Role != b.Role {
		return a.Role < b.Role
	}
	if a.SessionClass != b.SessionClass {
		return a.SessionClass < b.SessionClass
	}
	if a.Authority != b.Authority {
		return a.Authority < b.Authority
	}
	if a.Quote != b.Quote {
		return a.Quote < b.Quote
	}
	return a.QuoteRef < b.QuoteRef
}

func evidenceDedupKey(ev entry.Evidence) string {
	return fmt.Sprintf("%s\x00%s\x00%d\x00%d\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s",
		ev.Day, ev.Ref, ev.N, ev.Seq, ev.Source, ev.Workspace, ev.Space, ev.Era,
		ev.Who, ev.Role, ev.Quote, string(ev.SessionClass), string(ev.Authority))
}

func evidenceAuthorityRank(a entry.SpeakerAuthority) int {
	if a.IsDirectUser() {
		return 3 + a.Weight()
	}
	if w := a.Weight(); w > 0 {
		return w
	}
	if strings.TrimSpace(string(a)) != "" {
		return 1
	}
	return 0
}

// evidenceBetter chooses the richer row on dedup-key collision: prefer non-empty
// Quote, stronger Authority, non-empty QuoteRef, then deterministic evidenceLess.
func evidenceBetter(cand, prev entry.Evidence) bool {
	cq, pq := strings.TrimSpace(cand.Quote) != "", strings.TrimSpace(prev.Quote) != ""
	if cq != pq {
		return cq
	}
	ca, pa := evidenceAuthorityRank(cand.Authority), evidenceAuthorityRank(prev.Authority)
	if ca != pa {
		return ca > pa
	}
	cr, pr := strings.TrimSpace(cand.QuoteRef) != "", strings.TrimSpace(prev.QuoteRef) != ""
	if cr != pr {
		return cr
	}
	return evidenceLess(cand, prev)
}

func mergeEvidenceDedupSorted(a, b []entry.Evidence) []entry.Evidence {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	byKey := map[string]entry.Evidence{}
	add := func(list []entry.Evidence) {
		for _, ev := range list {
			k := evidenceDedupKey(ev)
			if prev, exists := byKey[k]; !exists || evidenceBetter(ev, prev) {
				byKey[k] = ev
			}
		}
	}
	add(a)
	add(b)
	out := make([]entry.Evidence, 0, len(byKey))
	for _, ev := range byKey {
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool { return evidenceLess(out[i], out[j]) })
	return out
}

func seedCompareKey(s *entry.SeedInfo) string {
	if s == nil {
		return ""
	}
	return strings.Join([]string{s.Source, s.ID, s.Confirmed, s.Effective, s.Expiring}, "\x00")
}

func pickSeedOrderIndependent(a, b *entry.Entry) *entry.SeedInfo {
	var sa, sb *entry.SeedInfo
	if a != nil {
		sa = a.Seed
	}
	if b != nil {
		sb = b.Seed
	}
	switch {
	case sa == nil && sb == nil:
		return nil
	case sa != nil && sb == nil:
		cp := *sa
		return &cp
	case sa == nil && sb != nil:
		cp := *sb
		return &cp
	default:
		if seedCompareKey(sa) <= seedCompareKey(sb) {
			cp := *sa
			return &cp
		}
		cp := *sb
		return &cp
	}
}

func placeCanonKey(p settle.Place) string {
	return strings.Join([]string{
		strings.ToLower(strings.TrimSpace(p.System)),
		strings.ToLower(strings.TrimSpace(p.Space)),
		strings.ToLower(strings.TrimSpace(p.Project)),
		strings.ToLower(strings.TrimSpace(p.Task)),
	}, "\x1f")
}

func unionPlaces(a, b []settle.Place) []settle.Place {
	byKey := map[string]settle.Place{}
	for _, p := range append(slices.Clone(a), b...) {
		k := placeCanonKey(p)
		if prev, exists := byKey[k]; !exists || p.Project < prev.Project || (p.Project == prev.Project && p.Task < prev.Task) {
			byKey[k] = p
		}
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]settle.Place, 0, len(keys))
	for _, k := range keys {
		out = append(out, byKey[k])
	}
	return out
}

func placeSliceEqual(a, b []settle.Place) bool {
	if len(a) != len(b) {
		return false
	}
	ka := make([]string, len(a))
	kb := make([]string, len(b))
	for i := range a {
		ka[i] = placeCanonKey(a[i])
		kb[i] = placeCanonKey(b[i])
	}
	sort.Strings(ka)
	sort.Strings(kb)
	return slices.Equal(ka, kb)
}

func unionSortedStrings(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(slices.Clone(a), b...) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

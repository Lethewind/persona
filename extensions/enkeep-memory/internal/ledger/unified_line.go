package ledger

import (
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// ExportOptions configures optional unified exit-line behavior for ledger
// exports. Its zero value (UnifiedLine == false) runs the legacy export path
// byte-identically.
type ExportOptions struct {
	UnifiedLine              bool
	PreserveCoreProfileClass bool
	LineOptions              exitline.Options
	ClaimsCtx                settle.ClaimsContext
	ClaimsSource             *exitline.ClaimsSource
	Audit                    *exitline.AuditStats
}

// FormattedRule pairs one formatted exitline.LineResult with its winning
// primary LedgerRule and merged covered evidence IDs for standalone ledger exits.
type FormattedRule struct {
	Primary    *LedgerRule
	Line       exitline.LineResult
	CoveredIDs []string
}

// ruleLane returns the classification routing lane for r so same-body merging
// occurs strictly within the same routing lane (never merging across guardrail,
// rule, principle, cognitive_pattern, or sensitive-vs-general boundaries).
func ruleLane(r *LedgerRule) string {
	if r == nil {
		return ""
	}
	kind := strings.ToLower(strings.TrimSpace(string(r.Kind)))
	if kind == "" {
		kind = string(KindRule)
	}
	if r.GuardrailExempt && r.Kind == KindGuardrail {
		return "guardrail"
	}
	if len(r.Categories) > 0 || strings.TrimSpace(r.OriginSpace) != "" {
		return kind + ":restricted"
	}
	return kind
}

// ruleIdentity returns the canonical exitline.Identity for r using the shared
// ranking: Hard > Guardrail > Normal, and Active/Hard > Proposed.
func ruleIdentity(r *LedgerRule) exitline.Identity {
	if r == nil {
		return exitline.Identity{}
	}
	id := exitline.Identity{Tier: exitline.IdentityNormal, Status: exitline.StatusOther}
	switch {
	case r.Status == StatusHard:
		id.Tier = exitline.IdentityHard
	case r.GuardrailExempt || r.Kind == KindGuardrail:
		id.Tier = exitline.IdentityGuardrail
	}
	switch r.Status {
	case StatusHard, StatusActive:
		id.Status = exitline.StatusActive
	case StatusProposed:
		id.Status = exitline.StatusProposed
	}
	return id
}

// FormatRuleLine formats one LedgerRule through the shared exitline formatter
// using the legacy applicability adapter over its backing entries in st.
func FormatRuleLine(st *store.State, r *LedgerRule, ctx settle.ClaimsContext, opts exitline.Options) exitline.LineResult {
	if r == nil {
		return exitline.LineResult{Dropped: true, DropReason: exitline.DropEmptyBody}
	}
	return exitline.FormatLine(ruleToExitItem(st, r, ctx), opts)
}

// FormatResidentLines renders resident-eligible ledger rules directly through
// exitline.FormatLines for standalone rule-ledger exits (merging same-body
// rules strictly within the same routing lane and keeping the strongest
// identity via exitline.IdentityStronger).
func (s *State) FormatResidentLines(st *store.State, asOfDay string, pol Policy, opts ExportOptions) []FormattedRule {
	if s == nil || len(s.Rules) == 0 {
		return nil
	}
	pol = pol.Normalized()
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		asOf = latestStateDay(s)
	}
	batch := newExportBatchCtx(s, st, asOf, pol, opts.PreserveCoreProfileClass)
	return formatFilteredUnified(s, st, asOf, opts, func(r *LedgerRule) bool {
		return s.keepResidentExportRuleWith(r, st, asOf, pol, opts.PreserveCoreProfileClass, batch)
	}, func(r *LedgerRule) bool {
		// Band 0 hot-slot winners keep their legacy carrier situation/exception.
		return !s.hotSlotEligibleWith(r, st, asOf, pol, opts.PreserveCoreProfileClass, batch)
	})
}

// FormatAllLines renders all unmerged non-retired ledger rules directly through
// exitline.FormatLines for standalone rule-ledger exits.
func (s *State) FormatAllLines(st *store.State, asOfDay string, pol Policy, opts ExportOptions) []FormattedRule {
	pol = pol.Normalized()
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		asOf = latestStateDay(s)
	}
	return formatFilteredUnified(s, st, asOf, opts, func(r *LedgerRule) bool {
		return r.MergedInto == "" && r.Status != StatusRetired && strings.TrimSpace(r.EffectiveText()) != ""
	}, nil)
}

// ExportResidentWithOptions projects resident-eligible ledger rules into the
// upstream carrier slice []entry.ResidentLedgerItem consumed by memsrc.
// When opts.UnifiedLine is false it delegates to ExportResidentWithPolicy
// unchanged. When opts.UnifiedLine is true it emits raw fields (full unclipped
// Text, raw Exception, raw structured Poles, curated CompactText untouched, and
// backing CoveredIDs) without pre-formatting conditions or citation tails so
// the final exit layer formats every line exactly once.
func (s *State) ExportResidentWithOptions(st *store.State, asOfDay string, pol Policy, opts ExportOptions) []entry.ResidentLedgerItem {
	if !opts.UnifiedLine && !opts.PreserveCoreProfileClass {
		return s.ExportResidentWithPolicy(st, asOfDay, pol)
	}
	if s == nil || len(s.Rules) == 0 {
		return nil
	}
	pol = pol.Normalized()
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		asOf = latestStateDay(s)
	}
	batch := newExportBatchCtx(s, st, asOf, pol, opts.PreserveCoreProfileClass)
	keep := func(r *LedgerRule) bool {
		return s.keepResidentExportRuleWith(r, st, asOf, pol, opts.PreserveCoreProfileClass, batch)
	}
	if !opts.UnifiedLine {
		return exportFilteredWithBatch(s, st, asOf, pol, opts.PreserveCoreProfileClass, batch, keep)
	}
	return exportRawUnifiedCarrierWithBatch(s, st, asOf, pol, opts.PreserveCoreProfileClass, batch, keep)
}

// ExportAllWithOptions projects all unmerged non-retired ledger rules into the
// upstream carrier slice []entry.ResidentLedgerItem consumed by memsrc.
// When opts.UnifiedLine and opts.PreserveCoreProfileClass are both false it
// delegates to ExportAllWithPolicy unchanged. When opts.UnifiedLine is true it
// emits raw unformatted fields so the final exit layer formats every line once.
func (s *State) ExportAllWithOptions(st *store.State, asOfDay string, pol Policy, opts ExportOptions) []entry.ResidentLedgerItem {
	if !opts.UnifiedLine && !opts.PreserveCoreProfileClass {
		return s.ExportAllWithPolicy(st, asOfDay, pol)
	}
	if s == nil || len(s.Rules) == 0 {
		return nil
	}
	pol = pol.Normalized()
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		asOf = latestStateDay(s)
	}
	batch := newExportBatchCtx(s, st, asOf, pol, opts.PreserveCoreProfileClass)
	keep := func(r *LedgerRule) bool {
		return r.MergedInto == "" && r.Status != StatusRetired && strings.TrimSpace(r.EffectiveText()) != ""
	}
	if !opts.UnifiedLine {
		return exportFilteredWithBatch(s, st, asOf, pol, opts.PreserveCoreProfileClass, batch, keep)
	}
	return exportRawUnifiedCarrierWithBatch(s, st, asOf, pol, opts.PreserveCoreProfileClass, batch, keep)
}

// ExportResidentWithOptions returns resident-eligible carrier items from the
// holder's current read-only snapshot under pol and opts.
func (h *Holder) ExportResidentWithOptions(st *store.State, asOfDay string, pol Policy, opts ExportOptions) []entry.ResidentLedgerItem {
	return h.Snapshot().ExportResidentWithOptions(st, asOfDay, pol, opts)
}

// ExportAllWithOptions returns all unmerged non-retired carrier items from the
// holder's current read-only snapshot under pol and opts.
func (h *Holder) ExportAllWithOptions(st *store.State, asOfDay string, pol Policy, opts ExportOptions) []entry.ResidentLedgerItem {
	return h.Snapshot().ExportAllWithOptions(st, asOfDay, pol, opts)
}

func exportRawUnifiedCarrier(s *State, st *store.State, asOf string, pol Policy, preserveCoreProfile bool, keep func(*LedgerRule) bool) []entry.ResidentLedgerItem {
	if s == nil || len(s.Rules) == 0 {
		return nil
	}
	batch := newExportBatchCtx(s, st, asOf, pol, preserveCoreProfile)
	return exportRawUnifiedCarrierWithBatch(s, st, asOf, pol, preserveCoreProfile, batch, keep)
}

func exportRawUnifiedCarrierWithBatch(s *State, st *store.State, asOf string, pol Policy, preserveCoreProfile bool, batch *exportBatchCtx, keep func(*LedgerRule) bool) []entry.ResidentLedgerItem {
	if s == nil || len(s.Rules) == 0 {
		return nil
	}
	rules := s.Sorted(keep)
	if len(rules) == 0 {
		return nil
	}
	if batch == nil {
		batch = newExportBatchCtx(s, st, asOf, pol, preserveCoreProfile)
	}
	recallTier1 := batch.recallTier1
	out := make([]entry.ResidentLedgerItem, 0, len(rules))
	for _, r := range rules {
		item := toResidentItemWithBatch(s, st, r, asOf, pol, preserveCoreProfile, batch)
		// Preserve full raw Text, raw Exception, and raw structured Poles; keep
		// CompactText strictly as the rule's own curated compact wording.
		item.Text = strings.TrimSpace(r.Text)
		if item.Text == "" {
			item.Text = strings.TrimSpace(r.EffectiveText())
		}
		item.CompactText = strings.TrimSpace(r.CompactText)
		if exc := strings.TrimSpace(r.Exception); exc != "" || !recallTier1 {
			item.Exception = exc
		}
		item.Poles = rawLedgerPoles(r.Poles)
		out = append(out, item)
	}
	return out
}

func rawLedgerPoles(ps []Pole) []entry.LedgerPole {
	var out []entry.LedgerPole
	for _, p := range ps {
		w, c := strings.TrimSpace(p.When), strings.TrimSpace(p.Choice)
		if w != "" && c != "" {
			out = append(out, entry.LedgerPole{When: w, Choice: c})
		}
	}
	return out
}

func ruleToExitItem(st *store.State, r *LedgerRule, ctx settle.ClaimsContext) exitline.Item {
	return ruleToExitItemWithSource(st, r, ctx, nil)
}

func ruleToExitItemWithSource(st *store.State, r *LedgerRule, ctx settle.ClaimsContext, src *exitline.ClaimsSource) exitline.Item {
	return ruleToExitItemWithProjection(st, r, ctx, src, true)
}

func ruleToExitItemWithProjection(st *store.State, r *LedgerRule, ctx settle.ClaimsContext, src *exitline.ClaimsSource, allowRecallProjection bool) exitline.Item {
	body := strings.TrimSpace(r.Text)
	if body == "" {
		body = strings.TrimSpace(r.EffectiveText())
	}
	var poles []exitline.Pole
	for _, p := range r.Poles {
		if strings.TrimSpace(p.When) != "" && strings.TrimSpace(p.Choice) != "" {
			poles = append(poles, exitline.Pole{Context: p.When, Choice: p.Choice})
		}
	}
	item := exitline.Item{
		ID:                   r.ID,
		Lane:                 ruleLane(r),
		Identity:             ruleIdentity(r),
		Body:                 body,
		Exception:            strings.TrimSpace(r.Exception),
		Poles:                poles,
		IsSynthesizedCarrier: true,
		ProtectedCore:        r.Status == StatusHard || r.Kind == KindGuardrail,
		IsConfirmedHard:      entry.IsConfirmedHardLedger(string(r.Status), r.Origin, r.ConfirmedBy, r.HardReason, r.UserEdited),
	}
	var lookup func(string) *entry.Entry
	if src != nil {
		lookup = src.Lookup
	}
	backing := ledgerBackingEntriesWithLookup(st, r.BaseEvidenceIDs(), lookup)
	if len(backing) > 0 {
		if st != nil && st.HasLazyEvidence() {
			if ctx.EntryEvidence == nil {
				ctx.EntryEvidence = st.EntryEvidence
			}
			if ctx.EntrySelfFact == nil {
				ctx.EntrySelfFact = st.EntrySelfFact
			}
			if ctx.EntryEvidenceCount == nil {
				ctx.EntryEvidenceCount = st.EntryEvidenceCount
			}
		}
		effSrc := src.WithUncachedLookup(store.EntryLookup(st)).WithHotLookup(store.HotEntryLookup(st))
		res := exitline.ReadingFromEntriesResolved(effSrc, r.ID, backing, ctx)
		item.Reading = &res.Reading
		item.Corrections = res.Corrections
	} else if sc := exitline.HumanScopeLabel(r.Scope); sc != "" {
		item.Situation = sc
	}
	if allowRecallProjection && RecallTier1Enabled() && r.Status == StatusProposed {
		if sit := strings.TrimSpace(r.Situation); sit != "" {
			item.Situation = sit
		} else if !r.UserEdited {
			if sit := shortestBackingSituation(body, backing); sit != "" {
				item.Situation = sit
			}
		}
		if item.Exception == "" && !r.UserEdited {
			item.Exception = uniqueBackingException(body, backing)
		}
	}
	return item
}

func ledgerBackingEntries(st *store.State, ids []string) []*entry.Entry {
	return ledgerBackingEntriesWithLookup(st, ids, nil)
}

func ledgerBackingEntriesWithLookup(st *store.State, ids []string, lookup func(string) *entry.Entry) []*entry.Entry {
	if st == nil || len(ids) == 0 {
		return nil
	}
	if lookup == nil {
		lookup = store.EntryLookup(st)
	}
	out := make([]*entry.Entry, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if e := lookup(id); e != nil && e.Live() {
			out = append(out, e)
		}
	}
	return out
}

func formatFilteredUnified(s *State, st *store.State, asOf string, opts ExportOptions, keep func(*LedgerRule) bool, allowProjection func(*LedgerRule) bool) []FormattedRule {
	if s == nil || len(s.Rules) == 0 {
		return nil
	}
	rules := s.Sorted(keep)
	if len(rules) == 0 {
		return nil
	}
	lineOpts := opts.LineOptions
	if lineOpts.Now == "" {
		lineOpts.Now = asOf
	}
	items := make([]exitline.Item, 0, len(rules))
	byID := make(map[string]*LedgerRule, len(rules))
	for _, r := range rules {
		byID[r.ID] = r
		allow := allowProjection == nil || allowProjection(r)
		items = append(items, ruleToExitItemWithProjection(st, r, opts.ClaimsCtx, opts.ClaimsSource, allow))
	}
	results, stats := exitline.FormatLines(items, lineOpts)
	if opts.Audit != nil {
		opts.Audit.Merge(stats)
	}
	out := make([]FormattedRule, 0, len(results))
	for _, res := range results {
		if res.Dropped || res.Text == "" {
			continue
		}
		primary := byID[res.ID]
		if primary == nil {
			continue
		}
		cov := primary.BaseEvidenceIDs()
		if len(res.MergedIDs) > 1 {
			covSeen := make(map[string]bool, len(cov))
			for _, id := range cov {
				covSeen[id] = true
			}
			for _, mid := range res.MergedIDs {
				if mid == primary.ID {
					continue
				}
				if mr := byID[mid]; mr != nil {
					for _, cid := range mr.BaseEvidenceIDs() {
						if cid != "" && !covSeen[cid] {
							covSeen[cid] = true
							cov = append(cov, cid)
						}
					}
				}
			}
		}
		out = append(out, FormattedRule{
			Primary:    primary,
			Line:       res,
			CoveredIDs: cov,
		})
	}
	return out
}

// ledgerBackingProjection is the deterministic, zero-LLM lossless metadata recovered
// from a rule's live backing L0 entries. It is populated only for recall-active
// rules so the legacy standing projection remains untouched.
type ledgerBackingProjection struct {
	Facet               string
	Situation           string
	Action              string
	Exception           string
	InheritedSubjects   []string
	BlockProjectScopes  bool
	AllowedProjectScope string
}

func projectLedgerBacking(r *LedgerRule, st *store.State) ledgerBackingProjection {
	return projectLedgerBackingWith(r, st, nil)
}

func projectLedgerBackingWith(r *LedgerRule, st *store.State, batch *exportBatchCtx) ledgerBackingProjection {
	var out ledgerBackingProjection
	if r == nil {
		return out
	}
	backing := batch.backingEntries(r, st)
	isGlobal := isGlobalLedgerScope(r.Scope)
	isGenericProj := isGenericProjectLedgerScope(r.Scope)
	blockProjectScopes := isGlobal || isGenericProj

	var ownProjectScope string
	if !blockProjectScopes {
		for _, term := range ledgerScopeSubjects(r.Scope) {
			if isLedgerProjectScopeSubject(term) {
				ownProjectScope = "scope:project:" + canonicalScopeName(term)
				break
			}
		}
	}

	var allowedProjectScope string
	if ownProjectScope != "" {
		allowedProjectScope = ownProjectScope
	} else if !blockProjectScopes {
		// Unregistered runtime/object rules inherit a backing project scope only when
		// every live backing entry unanimously carries the exact same single project.
		liveCount := 0
		consistent := true
		unanimous := ""
		for _, e := range backing {
			if e == nil || !e.Live() {
				continue
			}
			liveCount++
			entryProj := ""
			multi := false
			for _, scope := range e.Scopes {
				if !strings.EqualFold(strings.TrimSpace(scope.Kind), entry.ScopeProject) {
					continue
				}
				if name := canonicalScopeName(scope.Name); name != "" {
					ps := "scope:project:" + name
					if entryProj == "" {
						entryProj = ps
					} else if entryProj != ps {
						multi = true
					}
				}
			}
			if multi || entryProj == "" {
				consistent = false
				break
			}
			if unanimous == "" {
				unanimous = entryProj
			} else if unanimous != entryProj {
				consistent = false
				break
			}
		}
		if consistent && liveCount > 0 {
			allowedProjectScope = unanimous
		}
	}

	facetCounts := make(map[string]int)
	subjects := make([]string, 0, entryMaxSubjects)
	seenSubjects := make(map[string]bool)
	addSubject := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" || len(raw) > entryMaxSubjectBytes {
			return
		}
		if strings.HasPrefix(strings.ToLower(raw), "scope:project:") {
			if blockProjectScopes {
				return
			}
			name := canonicalScopeName(raw)
			if name == "" {
				return
			}
			ps := "scope:project:" + name
			if allowedProjectScope == "" || ps != allowedProjectScope {
				return
			}
			raw = ps
		}
		key := strings.ToLower(raw)
		if seenSubjects[key] {
			return
		}
		seenSubjects[key] = true
		subjects = append(subjects, raw)
	}
	if !isGlobal {
		for _, scope := range ledgerScopeSubjects(r.Scope) {
			addSubject(scope)
		}
	}
	for _, e := range backing {
		if e == nil || !e.Live() {
			continue
		}
		if f := strings.TrimSpace(string(e.Facet)); f != "" {
			facetCounts[f]++
		}
		addSubject(e.Object)
		addSubject(e.Impact.Object)
		for _, scope := range e.Scopes {
			if strings.EqualFold(strings.TrimSpace(scope.Kind), entry.ScopeProject) {
				if blockProjectScopes || allowedProjectScope == "" {
					continue
				}
				name := canonicalScopeName(scope.Name)
				if name == "" || "scope:project:"+name != allowedProjectScope {
					continue
				}
			}
			for _, term := range entryScopeSubjects(scope) {
				addSubject(term)
			}
		}
		for _, word := range ledgerMomentSubjects(e.Impact.Moment) {
			addSubject(word)
		}
	}
	effectiveBody := strings.TrimSpace(r.EffectiveText())
	if effectiveBody == "" {
		effectiveBody = strings.TrimSpace(r.Text)
	}
	out.Facet = majorityBackingFacet(facetCounts)
	out.Situation = shortestBackingSituation(effectiveBody, backing)
	out.Action = shortestBackingAction(st, effectiveBody, backing)
	out.Exception = uniqueBackingException(effectiveBody, backing)
	out.InheritedSubjects = subjects
	out.BlockProjectScopes = blockProjectScopes
	if ownProjectScope != "" {
		out.AllowedProjectScope = ownProjectScope
	} else if !blockProjectScopes && len(backing) > 0 {
		out.AllowedProjectScope = allowedProjectScope
		if allowedProjectScope == "" {
			out.BlockProjectScopes = true
		}
	}
	return out
}

// MergeSubjects unions existing rule subjects with inherited terms, reserving the
// final slot for a project-scope marker when one is present.
func (p ledgerBackingProjection) MergeSubjects(base []string) []string {
	candidates := make([][]string, 0, 2)
	candidates = append(candidates, base)
	candidates = append(candidates, p.InheritedSubjects)
	allowProjectMarker := func(s string) (string, bool) {
		if p.BlockProjectScopes {
			return "", false
		}
		name := canonicalScopeName(s)
		if name == "" {
			return "", false
		}
		ps := "scope:project:" + name
		if p.AllowedProjectScope != "" && ps != p.AllowedProjectScope {
			return "", false
		}
		return ps, true
	}
	reserved := ""
	if !p.BlockProjectScopes {
		for _, list := range candidates {
			for _, s := range list {
				if isLedgerProjectScopeSubject(s) {
					if ps, ok := allowProjectMarker(s); ok {
						reserved = ps
						break
					}
				}
			}
			if reserved != "" {
				break
			}
		}
	}
	out := make([]string, 0, entryMaxSubjects)
	seen := make(map[string]bool)
	hasProject := false
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" || len(raw) > entryMaxSubjectBytes || len(out) >= entryMaxSubjects {
			return
		}
		hasPrefix := strings.HasPrefix(strings.ToLower(raw), "scope:project:")
		isProject := false
		if hasPrefix {
			ps, ok := allowProjectMarker(raw)
			if !ok {
				return
			}
			raw = ps
			isProject = true
		}
		if !isProject && reserved != "" && !hasProject && len(out) >= entryMaxSubjects-1 {
			return
		}
		key := strings.ToLower(raw)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, raw)
		if isProject {
			hasProject = true
		}
	}
	for _, list := range candidates {
		for _, s := range list {
			add(s)
		}
	}
	if reserved != "" && !hasProject && len(out) < entryMaxSubjects {
		add(reserved)
	}
	return out
}

const (
	entryMaxSubjects     = 16
	entryMaxSubjectBytes = 80
)

func majorityBackingFacet(counts map[string]int) string {
	priority := map[string]int{
		string(entry.Workflow):    5,
		string(entry.Judgement):   4,
		string(entry.Tools):       3,
		string(entry.Interaction): 2,
		string(entry.Persona):     1,
	}
	best := ""
	bestCount, bestPriority := 0, -1
	for facet, count := range counts {
		p := priority[facet]
		if count > bestCount ||
			(count == bestCount && p > bestPriority) ||
			(count == bestCount && p == bestPriority && facet < best) {
			best, bestCount, bestPriority = facet, count, p
		}
	}
	return best
}

func shortestBackingSituation(ruleText string, backing []*entry.Entry) string {
	best := ""
	for _, e := range backing {
		if e == nil || !e.Live() {
			continue
		}
		candidates := make([]string, 0, 1+len(e.Situations))
		candidates = append(candidates, e.Situation)
		candidates = append(candidates, e.Situations...)
		for _, candidate := range candidates {
			candidate = strings.TrimSpace(candidate)
			if candidate == "" || strings.Contains(ruleText, candidate) || entry.ClassifyPermissionPolarity(candidate, "") == PermissionGrantOrRelax {
				continue
			}
			if best == "" || utf8RuneLen(candidate) < utf8RuneLen(best) ||
				(utf8RuneLen(candidate) == utf8RuneLen(best) && candidate < best) {
				best = candidate
			}
		}
	}
	return best
}

func shortestBackingAction(st *store.State, ruleText string, backing []*entry.Entry) string {
	best := ""
	for _, e := range backing {
		if e == nil || !e.Live() {
			continue
		}
		action := strings.TrimSpace(st.EntryImpactAction(e))
		if action == "" || strings.Contains(ruleText, action) {
			continue
		}
		if best == "" || utf8RuneLen(action) < utf8RuneLen(best) ||
			(utf8RuneLen(action) == utf8RuneLen(best) && action < best) {
			best = action
		}
	}
	return best
}

// uniqueBackingException inherits an exception only when all eligible backing
// entries agree on one non-grant clause. Any grant_or_relax exception is dropped
// fail-closed, and multiple unrelated exceptions stay out to avoid changing the
// rule's meaning through an arbitrary merge.
func uniqueBackingException(ruleText string, backing []*entry.Entry) string {
	unique := make(map[string]bool)
	for _, e := range backing {
		if e == nil || !e.Live() {
			continue
		}
		exc := strings.TrimSpace(e.Exception)
		if exc == "" {
			continue
		}
		if entry.ClassifyPermissionPolarity(exc, "") == PermissionGrantOrRelax {
			return ""
		}
		if strings.Contains(ruleText, exc) {
			continue
		}
		unique[exc] = true
	}
	if len(unique) != 1 {
		return ""
	}
	for exc := range unique {
		return exc
	}
	return ""
}

func utf8RuneLen(s string) int {
	return utf8.RuneCountInString(s)
}

func ledgerScopeSubjects(scope string) []string {
	scope = strings.TrimSpace(scope)
	if scope == "" || strings.EqualFold(scope, "global") {
		return nil
	}
	kind, name := splitScopeToken(scope)
	name = canonicalScopeNameForKind(kind, name)
	if name == "" {
		return nil
	}
	return scopeTerms(kind, name)
}

func entryScopeSubjects(scope entry.Scope) []string {
	if strings.TrimSpace(scope.Name) == "" || strings.EqualFold(scope.Kind, entry.ScopeGlobal) {
		return nil
	}
	kind := strings.ToLower(strings.TrimSpace(scope.Kind))
	name := canonicalScopeNameForKind(kind, scope.Name)
	if name == "" {
		return nil
	}
	return scopeTerms(kind, name)
}

func splitScopeToken(token string) (kind, name string) {
	lower := strings.ToLower(token)
	for _, candidate := range []struct {
		prefix string
		kind   string
	}{
		{"scope:project:", entry.ScopeProject},
		{"project:", entry.ScopeProject},
		{"runtime:", entry.ScopeRuntime},
		{"object:", entry.ScopeObject},
	} {
		if strings.HasPrefix(lower, candidate.prefix) {
			return candidate.kind, strings.TrimSpace(token[len(candidate.prefix):])
		}
	}
	return "", token
}

func stripLedgerScopePrefixes(raw string) string {
	s := strings.TrimSpace(raw)
	for i := 0; i < 6; i++ {
		lower := strings.ToLower(s)
		stripped := false
		for _, prefix := range []string{"scope:project:", "project:", "runtime:", "object:"} {
			if strings.HasPrefix(lower, prefix) {
				s = strings.TrimSpace(s[len(prefix):])
				stripped = true
				break
			}
		}
		if !stripped {
			break
		}
	}
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func isGlobalLedgerScope(scope string) bool {
	sc := strings.TrimSpace(scope)
	if sc == "" || strings.EqualFold(sc, "global") {
		return true
	}
	kind, name := splitScopeToken(sc)
	if kind != entry.ScopeProject {
		return false
	}
	return stripLedgerScopePrefixes(name) == "global"
}

func isGenericProjectLedgerScope(scope string) bool {
	kind, name := splitScopeToken(strings.TrimSpace(scope))
	return kind == entry.ScopeProject && canonicalScopeName(name) == ""
}

// genericScopeNames mirrors memsrc.genericProjectSlugs so project-scope projection
// rejects workspace placeholder names directly instead of relying on downstream filtering.
var genericScopeNames = map[string]struct{}{
	"project": {}, "projects": {},
	"runtime": {}, "runtimes": {},
	"workspace": {}, "workspaces": {},
	"repo": {}, "repos": {}, "repository": {}, "repositories": {},
	"system": {}, "systems": {},
	"default": {}, "defaults": {},
	"general": {},
	"tool":    {}, "tools": {},
	"work":   {},
	"object": {}, "objects": {},
	"global": {},
	"main":   {},
}

// GenericProjectScopeNames returns a sorted copy of the generic project-scope placeholder
// blocklist for cross-package consistency verification.
func GenericProjectScopeNames() []string {
	out := make([]string, 0, len(genericScopeNames))
	for k := range genericScopeNames {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func isLedgerProjectScopeSubject(s string) bool {
	trimmed := strings.TrimSpace(s)
	return len(trimmed) > len("scope:project:") &&
		strings.EqualFold(trimmed[:len("scope:project:")], "scope:project:") &&
		canonicalScopeName(trimmed) != ""
}

// canonicalScopeName strips nested scope prefixes, collapses internal whitespace, and rejects
// generic project-scope placeholders that would otherwise produce noisy scope:project: markers.
func canonicalScopeName(raw string) string {
	s := stripLedgerScopePrefixes(raw)
	if s == "" {
		return ""
	}
	if _, generic := genericScopeNames[s]; generic {
		return ""
	}
	return s
}

// canonicalNonProjectScopeName preserves runtime/object recall terms (such as "tools",
// "system", "default", "repo", "work") while rejecting bare scope kind placeholders.
func canonicalNonProjectScopeName(raw string) string {
	s := stripLedgerScopePrefixes(raw)
	switch s {
	case "", "global", "project", "runtime", "object":
		return ""
	default:
		return s
	}
}

func canonicalScopeNameForKind(kind, raw string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case entry.ScopeRuntime, entry.ScopeObject:
		return canonicalNonProjectScopeName(raw)
	default:
		return canonicalScopeName(raw)
	}
}

func scopeTerms(kind, name string) []string {
	kind = strings.ToLower(strings.TrimSpace(kind))
	name = canonicalScopeNameForKind(kind, name)
	if name == "" {
		return nil
	}
	out := []string{name}
	switch kind {
	case entry.ScopeProject:
		out = append(out, "project:"+name, "scope:project:"+name)
	case entry.ScopeRuntime:
		out = append(out, "runtime:"+name)
	case entry.ScopeObject:
		out = append(out, "object:"+name)
	}
	return out
}

func ledgerMomentSubjects(moment string) []string {
	moment = strings.ToLower(strings.TrimSpace(moment))
	if moment == "" {
		return nil
	}
	if code, ok := entry.CanonicalScenarioTag(moment); ok {
		return entry.ScenarioSubjects([]string{code})
	}
	switch moment {
	case "use_object":
		return []string{"工具", "tool"}
	case "reply_person":
		return []string{"回复", "reply"}
	case "kb_lookup":
		return []string{"查询", "lookup"}
	case "every_turn":
		return []string{"每次", "always"}
	default:
		return nil
	}
}

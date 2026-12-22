package overview

import (
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	settlepkg "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// ExitStateFor is the single shared rule for passing live store state to
// overview exits: st is supplied if and only if applicability_merge is on or
// unifiedLine is enabled; otherwise nil is returned so the default path stays
// byte-identical across live and offline/evaluation entry points.
func ExitStateFor(st *store.State, unifiedLine bool) *store.State {
	if unifiedLine || exitApplicabilityMerge() == ApplicabilityMergeOn {
		return st
	}
	return nil
}

// ExitOptions configures optional unified exit-line behavior for overview
// exits. Its zero value (UnifiedLine == false) runs the legacy path unchanged.
type ExitOptions struct {
	UnifiedLine  bool
	RecallOnly   bool
	LineOptions  exitline.Options
	ClaimsCtx    settlepkg.ClaimsContext
	ClaimsSource *exitline.ClaimsSource
	Audit        *exitline.AuditStats
}

// FormattedPattern pairs one formatted exitline.LineResult with its winning
// primary Pattern, exit classification lane, and merged backing IDs for
// standalone overview exits.
type FormattedPattern struct {
	Primary     *Pattern
	Class       string
	Line        exitline.LineResult
	EvidenceIDs []string
	CoveredIDs  []string
}

// patternLane returns the routing lane for p so same-body merging occurs
// strictly within the same classification lane (never merging guardrail with
// sensitive, or contract with principle).
func patternLane(st *store.State, p *Pattern) string {
	return ExitClass(st, p)
}

// patternIdentity projects p onto the shared exitline.Identity ranking
// (Hard > Guardrail > Normal; Active).
func patternIdentity(st *store.State, p *Pattern) exitline.Identity {
	if p == nil {
		return exitline.Identity{}
	}
	id := exitline.Identity{Tier: exitline.IdentityNormal, Status: exitline.StatusActive}
	guardExempt, boundaryProfileExempt := exitExemptions(st, p)
	switch {
	case p.Hard:
		id.Tier = exitline.IdentityHard
	case guardExempt || boundaryProfileExempt:
		id.Tier = exitline.IdentityGuardrail
	}
	return id
}

// FormatPatternLine formats one overview Pattern through the shared exitline
// formatter using the legacy applicability adapter over its backing entries in st.
func FormatPatternLine(st *store.State, p *Pattern, ctx settlepkg.ClaimsContext, opts exitline.Options) exitline.LineResult {
	if p == nil {
		return exitline.LineResult{Dropped: true, DropReason: exitline.DropEmptyBody}
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = memsrc.MaxText
	}
	return exitline.FormatLine(patternToExitItem(st, p, patternPrefix(p, opts.Lang), ctx), opts)
}

// FormatPatternLines formats used overview patterns directly through
// exitline.FormatLines for standalone overview exits. Same-body merging occurs
// strictly within the same ExitClass routing lane and retains the strongest
// identity via exitline.IdentityStronger.
func FormatPatternLines(st *store.State, s *State, opts ExitOptions) []FormattedPattern {
	if s == nil {
		return nil
	}
	patterns := s.Sorted(func(p *Pattern) bool { return p.Used() })
	var kept []*Pattern
	for _, p := range patterns {
		if patternIsUntrustedAgentOnly(st, p) {
			continue
		}
		kept = append(kept, p)
	}
	if len(kept) == 0 {
		return nil
	}
	lineOpts := opts.LineOptions
	if lineOpts.MaxBytes <= 0 {
		lineOpts.MaxBytes = memsrc.MaxText
	}
	items := make([]exitline.Item, 0, len(kept))
	byID := make(map[string]*Pattern, len(kept))
	for _, p := range kept {
		byID[p.ID] = p
		items = append(items, patternToExitItemWithSource(st, p, patternPrefix(p, lineOpts.Lang), opts.ClaimsCtx, opts.ClaimsSource))
	}
	results, stats := exitline.FormatLines(items, lineOpts)
	if opts.Audit != nil {
		opts.Audit.Merge(stats)
	}
	out := make([]FormattedPattern, 0, len(results))
	for _, res := range results {
		if res.Dropped || res.Text == "" {
			continue
		}
		primary := byID[res.ID]
		if primary == nil {
			continue
		}
		evidence := slices.Clone(primary.EvidenceIDs)
		covered := expandedCoveredIDs(st, primary)
		if len(res.MergedIDs) > 1 {
			evSeen := make(map[string]bool, len(evidence))
			for _, id := range evidence {
				evSeen[id] = true
			}
			covSeen := make(map[string]bool, len(covered))
			for _, id := range covered {
				covSeen[id] = true
			}
			for _, mid := range res.MergedIDs {
				if mid == primary.ID {
					continue
				}
				if mp := byID[mid]; mp != nil {
					for _, id := range mp.EvidenceIDs {
						if id != "" && !evSeen[id] {
							evSeen[id] = true
							evidence = append(evidence, id)
						}
					}
					for _, id := range expandedCoveredIDs(st, mp) {
						if id != "" && !covSeen[id] {
							covSeen[id] = true
							covered = append(covered, id)
						}
					}
				}
			}
		}
		out = append(out, FormattedPattern{
			Primary:     primary,
			Class:       ExitClass(st, primary),
			Line:        res,
			EvidenceIDs: evidence,
			CoveredIDs:  covered,
		})
	}
	return out
}

// ExitsWithOptions exports overview patterns into the upstream carrier slice
// []memsrc.Extra using ExitStateFor. When opts.UnifiedLine is false it
// delegates to ExitsRecallOnly or ExitsWithState unchanged. When
// opts.UnifiedLine is true it emits raw unformatted fields (Body, Situation,
// Exception, Poles, and expanded CoveredIDs) without pre-formatting conditions
// or citation tails so the final exit layer formats every line exactly once.
func ExitsWithOptions(st *store.State, s *State, opts ExitOptions) []memsrc.Extra {
	effSt := ExitStateFor(st, opts.UnifiedLine)
	if !opts.UnifiedLine {
		if opts.RecallOnly {
			return ExitsRecallOnly(effSt, s)
		}
		return ExitsWithState(effSt, s)
	}
	if s == nil {
		return nil
	}
	patterns := s.Sorted(func(p *Pattern) bool { return p.Used() })
	out := make([]memsrc.Extra, 0, len(patterns))
	for _, p := range patterns {
		if patternIsUntrustedAgentOnly(effSt, p) {
			continue
		}
		extra := buildRawUnifiedOverviewExtra(effSt, p)
		if opts.RecallOnly {
			extra.Kind = ""
			extra.L1Kind = ""
			extra.Hard = false
		}
		out = append(out, extra)
	}
	return out
}

func patternPrefix(p *Pattern, lang string) string {
	if strings.EqualFold(strings.TrimSpace(lang), "en") {
		return "Pattern (" + p.Facet + "): "
	}
	return "跨事模式（" + facetLabel[p.Facet] + "）："
}

func patternExitPoles(ps []Pole) []exitline.Pole {
	var poles []exitline.Pole
	for _, po := range ps {
		if strings.TrimSpace(po.When) != "" && strings.TrimSpace(po.Choice) != "" {
			poles = append(poles, exitline.Pole{Context: po.When, Choice: po.Choice})
		}
	}
	return poles
}

func patternToExitItem(st *store.State, p *Pattern, prefix string, ctx settlepkg.ClaimsContext) exitline.Item {
	return patternToExitItemWithSource(st, p, prefix, ctx, nil)
}

func patternToExitItemWithSource(st *store.State, p *Pattern, prefix string, ctx settlepkg.ClaimsContext, src *exitline.ClaimsSource) exitline.Item {
	item := exitline.Item{
		ID:                   p.ID,
		Lane:                 patternLane(st, p),
		Identity:             patternIdentity(st, p),
		Prefix:               prefix,
		Body:                 strings.TrimSpace(p.Text),
		Situation:            strings.TrimSpace(p.Situation),
		Exception:            strings.TrimSpace(p.Exception),
		Poles:                patternExitPoles(p.Poles),
		IsSynthesizedCarrier: true,
		ProtectedCore:        p.Hard || patternIsGuardrailExempt(st, p),
		IsConfirmedHard:      false,
	}
	// Under claims_read=on, pass the pattern's unflattened backing IDs so
	// class/abstract containers expand via the member contract with container
	// exclusions intact instead of duplicating members bare at top level.
	var backingIDs []string
	if src != nil && src.Active() {
		backingIDs = overviewDirectIDs(p)
	} else {
		backingIDs = expandedCoveredIDs(st, p)
	}
	var lookup func(string) *entry.Entry
	if src != nil {
		lookup = src.Lookup
	}
	if backing := overviewBackingEntriesWithLookup(st, backingIDs, lookup); len(backing) > 0 {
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
		res := exitline.ReadingFromEntriesResolved(effSrc, p.ID, backing, ctx)
		item.Reading = &res.Reading
		item.Corrections = res.Corrections
	}
	return item
}

func overviewDirectIDs(p *Pattern) []string {
	if p == nil {
		return nil
	}
	out := make([]string, 0, len(p.EvidenceIDs)+len(p.CoveredIDs))
	seen := make(map[string]bool, len(p.EvidenceIDs)+len(p.CoveredIDs))
	for _, list := range [][]string{p.EvidenceIDs, p.CoveredIDs} {
		for _, id := range list {
			id = strings.TrimSpace(id)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func overviewBackingEntries(st *store.State, ids []string) []*entry.Entry {
	return overviewBackingEntriesWithLookup(st, ids, nil)
}

func overviewBackingEntriesWithLookup(st *store.State, ids []string, lookup func(string) *entry.Entry) []*entry.Entry {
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

func buildRawUnifiedOverviewExtra(st *store.State, p *Pattern) memsrc.Extra {
	hex := strings.TrimPrefix(p.ID, "ov:")
	x := memsrc.Entry{
		Text:     clip(Text(p), memsrc.MaxText),
		Facet:    p.Facet,
		Status:   "active",
		Subjects: EnrichSubjects(p),
	}
	kind := ""
	l1Kind := ""
	guardExempt, boundaryProfileExempt := exitExemptions(st, p)
	if guardExempt {
		x.ID = "ov:guardrail:" + hex
		x.Rank = rankTop
		kind = entry.KindRules
		l1Kind = memsrc.BucketGuardrail
	} else if !boundaryProfileExempt && (len(p.Categories) > 0 || p.OriginSpace != "") {
		cat := "space"
		if len(p.Categories) > 0 {
			cat = p.Categories[0]
		}
		x.ID = "ov:cat:" + cat + ":" + hex
		x.Categories = p.Categories[:min(len(p.Categories), memsrc.MaxCats)]
		x.OriginSpace = p.OriginSpace
		x.Rank = rankCat
	} else if p.IsOpsRunbook() || patternIsOpsRunbook(p) {
		x.ID = "ov:runbook:" + hex
		x.Rank = min(rankRunbookTop, rankRunbookBottom+p.ScenesCount*p.SourcesCount*4)
	} else if p.IsProfileCore() {
		x.ID = "ov:profile:" + hex
		x.Rank = rankTop
		kind = entry.KindUnderstanding
		l1Kind = memsrc.BucketProfile
	} else {
		x.ID = "ov:pattern:" + hex
		x.Rank = min(rankTop, rankBottom+p.ScenesCount*p.SourcesCount/2)
		kind = entry.KindOfFacet(p.Facet)
		if p.IsContract() {
			l1Kind = memsrc.BucketContract
		} else {
			l1Kind = memsrc.BucketPrinciple
		}
	}
	return memsrc.Extra{
		Entry:           x,
		Last:            p.LastEvidence,
		Score:           Score(p),
		Kind:            kind,
		Evidence:        slices.Clone(p.EvidenceIDs),
		L1Kind:          l1Kind,
		Hard:            p.Hard,
		Polarity:        p.Polarity,
		Dimension:       p.Dimension,
		Group:           contractGroup(p),
		Quotes:          independentQuotes(p),
		Body:            strings.TrimSpace(p.Text),
		Suffix:          "",
		Prefix:          patternPrefix(p, ""),
		Situation:       strings.TrimSpace(p.Situation),
		Exception:       strings.TrimSpace(p.Exception),
		Poles:           patternExitPoles(p.Poles),
		CoveredIDs:      expandedCoveredIDs(st, p),
		ViolationCount:  p.ViolationCount,
		GuardrailExempt: guardExempt || boundaryProfileExempt,
	}
}

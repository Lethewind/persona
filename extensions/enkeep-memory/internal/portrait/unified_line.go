package portrait

import (
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// ExportOptions configures optional unified exit-line behavior for portrait
// exports. Its zero value (UnifiedLine == false) runs the legacy ExportView
// path byte-identically.
type ExportOptions struct {
	UnifiedLine  bool
	LineOptions  exitline.Options
	ClaimsCtx    settle.ClaimsContext
	ClaimsSource *exitline.ClaimsSource
	Audit        *exitline.AuditStats
}

// FormattedClaim pairs one formatted exitline.LineResult with its winning
// primary PortraitClaim, dimension metadata, and merged evidence IDs for
// standalone portrait exits.
type FormattedClaim struct {
	Primary     PortraitClaim
	Dimension   string
	Group       string
	Line        exitline.LineResult
	EvidenceIDs []string
}

// claimLane returns the dimension routing lane for a portrait claim so
// same-body merging occurs strictly within the same canonical dimension.
func claimLane(spec DimSpec) string {
	return spec.Key
}

// claimIdentity projects a portrait claim onto the shared exitline.Identity
// ranking (Guardrail > Normal; Confirmed/Active > Proposed).
func claimIdentity(spec DimSpec, cl PortraitClaim) exitline.Identity {
	id := exitline.Identity{Tier: exitline.IdentityNormal, Status: exitline.StatusOther}
	if spec.Group == GroupGuardrails || cl.GuardrailExempt {
		id.Tier = exitline.IdentityGuardrail
	}
	switch cl.Status {
	case entry.PortraitStatusConfirmed:
		id.Status = exitline.StatusActive
	case entry.PortraitStatusProposed:
		id.Status = exitline.StatusProposed
	}
	return id
}

// FormatClaimLine formats one PortraitClaim through the shared exitline
// formatter using the legacy applicability adapter over its backing entries in st.
func FormatClaimLine(st *store.State, cl PortraitClaim, ctx settle.ClaimsContext, opts exitline.Options) exitline.LineResult {
	spec, _ := DimSpecOf(cl.Dimension)
	return exitline.FormatLine(claimToExitItem(st, spec, cl, ctx), opts)
}

// ExportViewWithOptions exports the upstream portrait carrier view consumed by
// memsrc. Both off and on modes keep raw unformatted claim text and backing
// EvidenceIDs so the final exit layer formats every line exactly once without
// double-formatting chained exits.
func (p *Portrait) ExportViewWithOptions(st *store.State, opts ExportOptions) entry.PortraitExportView {
	_ = st
	_ = opts
	return p.ExportView()
}

// FormatViewLines renders non-rejected portrait claims directly through
// exitline.FormatLines for standalone portrait exits. Same-body merging occurs
// strictly within the same canonical dimension and retains the strongest
// identity (Guardrail > Normal; Confirmed > Proposed) via
// exitline.IdentityStronger.
func (p *Portrait) FormatViewLines(st *store.State, opts ExportOptions) []FormattedClaim {
	if p == nil {
		return nil
	}
	type claimRecord struct {
		claim PortraitClaim
		spec  DimSpec
	}
	var items []exitline.Item
	byKey := make(map[string]claimRecord)
	for _, sec := range p.Sections {
		spec, ok := DimSpecOf(sec.Dimension)
		if !ok {
			continue
		}
		for _, cl := range sec.Claims {
			if cl.Status == entry.PortraitStatusRejected {
				continue
			}
			shown := cleanLine(cl.Shown())
			if shown == "" {
				continue
			}
			lane := claimLane(spec)
			byKey[lane+"\x1f"+cl.ID] = claimRecord{claim: cl, spec: spec}
			items = append(items, claimToExitItemWithSource(st, spec, cl, opts.ClaimsCtx, opts.ClaimsSource))
		}
	}
	if len(items) == 0 {
		return nil
	}
	results, stats := exitline.FormatLines(items, opts.LineOptions)
	if opts.Audit != nil {
		opts.Audit.Merge(stats)
	}
	out := make([]FormattedClaim, 0, len(results))
	for _, res := range results {
		if res.Dropped || res.Text == "" {
			continue
		}
		rec, ok := byKey[res.Lane+"\x1f"+res.ID]
		if !ok {
			continue
		}
		evIDs := slices.Clone(rec.claim.EvidenceIDs)
		if len(res.MergedIDs) > 1 {
			seen := make(map[string]bool, len(evIDs))
			for _, id := range evIDs {
				seen[id] = true
			}
			for _, mid := range res.MergedIDs {
				if mid == rec.claim.ID {
					continue
				}
				if mrec, exists := byKey[res.Lane+"\x1f"+mid]; exists {
					for _, id := range mrec.claim.EvidenceIDs {
						if id != "" && !seen[id] {
							seen[id] = true
							evIDs = append(evIDs, id)
						}
					}
				}
			}
		}
		out = append(out, FormattedClaim{
			Primary:     rec.claim,
			Dimension:   rec.spec.Key,
			Group:       rec.spec.Group,
			Line:        res,
			EvidenceIDs: evIDs,
		})
	}
	return out
}

func claimToExitItem(st *store.State, spec DimSpec, cl PortraitClaim, ctx settle.ClaimsContext) exitline.Item {
	return claimToExitItemWithSource(st, spec, cl, ctx, nil)
}

func claimToExitItemWithSource(st *store.State, spec DimSpec, cl PortraitClaim, ctx settle.ClaimsContext, src *exitline.ClaimsSource) exitline.Item {
	item := exitline.Item{
		ID:                   cl.ID,
		Lane:                 claimLane(spec),
		Identity:             claimIdentity(spec, cl),
		Body:                 cleanLine(cl.Shown()),
		IsSynthesizedCarrier: true,
		ProtectedCore:        (cl.Dimension == entry.PortraitDimGuardrails && cl.Status == entry.PortraitStatusConfirmed) || cl.Dimension == entry.PortraitDimIdentityStage,
		IsConfirmedHard:      false,
	}
	var lookup func(string) *entry.Entry
	if src != nil {
		lookup = src.Lookup
	}
	if backing := portraitBackingEntriesWithLookup(st, cl.EvidenceIDs, lookup); len(backing) > 0 {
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
		res := exitline.ReadingFromEntriesResolved(effSrc, cl.ID, backing, ctx)
		item.Reading = &res.Reading
		item.Corrections = res.Corrections
	}
	return item
}

func portraitBackingEntries(st *store.State, ids []string) []*entry.Entry {
	return portraitBackingEntriesWithLookup(st, ids, nil)
}

func portraitBackingEntriesWithLookup(st *store.State, ids []string, lookup func(string) *entry.Entry) []*entry.Entry {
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

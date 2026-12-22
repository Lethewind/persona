package curate

import (
	"slices"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// stageLeaseSpec declares the minimum cold-tier, full-entry-hydration, and lazy-ledger leases
// required by a single weekly stage.
type stageLeaseSpec struct {
	needsCold        bool
	needsFullHydrate bool
	ledgerDomains    []store.LedgerDomain
}

func (s stageLeaseSpec) empty() bool {
	return !s.needsCold && !s.needsFullHydrate && len(s.ledgerDomains) == 0
}

func (s stageLeaseSpec) equal(o stageLeaseSpec) bool {
	return s.needsCold == o.needsCold &&
		s.needsFullHydrate == o.needsFullHydrate &&
		slices.Equal(s.ledgerDomains, o.ledgerDomains)
}

// holdCold loads the store's cold tier for a pass that reads or changes every entry (matching, merging, settling,
// forgetting) and returns the release. The outermost release re-tiers: what is cold now moves back to the segment
// files and the published snapshot is taken again without it, so the pages and exits keep reading the hot tier only.
// Call both with the store's lock held. A failed load leaves the pass on the hot tier only, which the caller reports.
func (c *Curator) holdCold() (func(), error) {
	if c == nil || c.St == nil {
		return func() {}, nil
	}
	rel, err := c.St.AcquireCold()
	if err != nil {
		return func() {}, err
	}
	return func() {
		rel()
		if err := c.St.ColdErr(); err != nil {
			c.logf("cold tier: re-tier: %v", err)
		}
		if c.St.HasColdTier() && !c.St.ColdLoaded() {
			c.Publish()
		}
	}, nil
}

// holdLedgers acquires on-demand leases for the named historical ledger domains.
// Call both acquire and release with c.St.Lock() held.
func (c *Curator) holdLedgers(domains ...store.LedgerDomain) (func(), error) {
	if c == nil || c.St == nil || len(domains) == 0 {
		return func() {}, nil
	}
	rel, err := c.St.AcquireLedger(domains...)
	if err != nil {
		return func() {}, err
	}
	return rel, nil
}

// holdAllLedgers acquires on-demand leases for every lazy historical ledger domain and hydrates
// lazy entry evidence, MemberSummary, and serve-stripped entry cold fields for full batch passes.
// Call both acquire and release with c.St.Lock() held.
func (c *Curator) holdAllLedgers() (func(), error) {
	rel, err := c.holdLedgers(store.AllLazyLedgerDomains()...)
	if err != nil {
		return func() {}, err
	}
	if c != nil && c.St != nil {
		if herr := c.St.HydrateAllEntriesLocked(); herr != nil {
			rel()
			return func() {}, herr
		}
	}
	return rel, nil
}

// holdStageLease acquires only the cold-tier, lazy-ledger, and full-hydration leases declared by spec.
// Call both acquire and release with c.St.Lock() held.
func (c *Curator) holdStageLease(spec stageLeaseSpec) (func(), error) {
	if c == nil || c.St == nil || spec.empty() {
		return func() {}, nil
	}
	var relCold func()
	if spec.needsCold {
		var err error
		relCold, err = c.holdCold()
		if err != nil {
			return func() {}, err
		}
	}
	var relLedgers func()
	if len(spec.ledgerDomains) > 0 {
		var err error
		relLedgers, err = c.holdLedgers(spec.ledgerDomains...)
		if err != nil {
			if relCold != nil {
				relCold()
			}
			return func() {}, err
		}
	}
	if spec.needsFullHydrate {
		if herr := c.St.HydrateAllEntriesLocked(); herr != nil {
			if relLedgers != nil {
				relLedgers()
			}
			if relCold != nil {
				relCold()
			}
			return func() {}, herr
		}
	}
	released := false
	return func() {
		if released {
			return
		}
		released = true
		// Release stage ledgers first, then release cold (which re-tiers and releases its internal
		// Digests lease, driving totalLedgerRefs to 0 so pendingDehydrateEntries re-dehydrates before
		// holdCold publishes the slim hot snapshot).
		if relLedgers != nil {
			relLedgers()
		}
		if relCold != nil {
			relCold()
		}
	}, nil
}

// weeklyLeaseHolder tracks the currently active per-stage lease during RunWeekly.
// Identical consecutive stage specs (e.g. S02->S03->S04->S05) reuse the held lease without
// redundant cold load/re-tier churn; any spec change releases the previous lease completely first
// (driving totalLedgerRefs and coldRefs to 0 so ReleaseLedger re-dehydrates and re-tiers cleanly)
// before acquiring the next stage's minimal lease.
type weeklyLeaseHolder struct {
	c      *Curator
	active bool
	spec   stageLeaseSpec
	rel    func()
}

func (h *weeklyLeaseHolder) releaseLocked() {
	if h == nil || !h.active {
		return
	}
	rel := h.rel
	h.active = false
	h.spec = stageLeaseSpec{}
	h.rel = nil
	if rel != nil {
		rel()
	}
}

func (h *weeklyLeaseHolder) release() {
	if h == nil || h.c == nil || h.c.St == nil || !h.active {
		return
	}
	h.c.St.Lock()
	h.releaseLocked()
	h.c.St.Unlock()
}

func (h *weeklyLeaseHolder) transition(next stageLeaseSpec) error {
	if h == nil || h.c == nil || h.c.St == nil {
		return nil
	}
	if h.active && h.spec.equal(next) {
		return nil
	}
	h.c.St.Lock()
	defer h.c.St.Unlock()
	h.releaseLocked()
	if next.empty() {
		return nil
	}
	rel, err := h.c.holdStageLease(next)
	if err != nil {
		return err
	}
	h.active = true
	h.spec = next
	h.rel = rel
	return nil
}

package extmgr

import (
	"slices"

	"github.com/nwverse/persona/server/internal/extension"
)

// movedToOfficial is the official market's entry for p, a plugin installed from market mid that no longer lists it
// (#36381): mid is still registered, verified and read, and lists neither p's ID nor a successor for it, while the
// official market, verified with its pinned key, lists the same ID from the same publisher. A move changes which market
// the hub trusts for p, so its version is only offered for the owner to confirm, never installed by itself
// (docs/extensions/extensions.md "Auto-upgrade"). A removed source market stays paused, and an unreadable one is not a
// move.
func (h *Manager) movedToOfficial(mid string, p *extension.Extension) (extension.MarketRecord, *extension.MarketEntry, bool) {
	id := p.Record.ID
	if p.Manifest == nil || p.Manifest.Publisher == "" || p.Record.Origin != extension.MarketOrigin(mid, id) {
		return extension.MarketRecord{}, nil, false
	}
	publisher := p.Manifest.Publisher
	ms := h.marketsState()
	ms.mu.Lock()
	defer ms.mu.Unlock()
	src := ms.byID[mid]
	if src == nil || src.index == nil || !marketVerified(src.rec) || extension.IsOfficialMarket(src.rec.Spec) {
		return extension.MarketRecord{}, nil, false
	}
	for i := range src.index.Extensions {
		if e := &src.index.Extensions[i]; e.Replaces == id || e.Parsed != nil && e.Parsed.ID == id {
			return extension.MarketRecord{}, nil, false
		}
	}
	official := make([]*marketState, 0, 1)
	for _, s := range ms.byID {
		if s.rec.ID != mid && s.index != nil && extension.IsOfficialMarket(s.rec.Spec) && s.rec.HasTrustedSignature() && marketVerified(s.rec) {
			official = append(official, s)
		}
	}
	slices.SortFunc(official, func(a, b *marketState) int { return marketBefore(a.rec, b.rec) })
	for _, s := range official {
		for i := range s.index.Extensions {
			if e := &s.index.Extensions[i]; e.Parsed != nil && e.Parsed.ID == id && e.Replaces == "" && e.Parsed.Publisher == publisher {
				return s.rec, e, true
			}
		}
	}
	return extension.MarketRecord{}, nil, false
}

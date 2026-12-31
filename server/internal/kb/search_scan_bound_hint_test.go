package kb

import (
	"testing"
	"time"
)

// An indexed date bounds a record only while the index, the stat and the reader speak of the same bytes. The directory
// is built by hand, so this also holds on a host that has no directory watch to give.
func TestScoreBoundNeedsTheIndexedBytes(t *testing.T) {
	const rel = "docs/file.json"
	type parts struct {
		scan *tieredScan
		dir  *searchDirectory
		st   fileTime
	}
	stated := boundNow.Add(-30 * 24 * time.Hour)
	build := func() *parts {
		st := fileTime{mod: boundNow.Add(-time.Hour).UnixNano(), size: 10, ok: true}
		hint := sourceHint{stamp: st, at: stated, bodyless: true}
		hint.checksum = hint.check(rel)
		snap := &searchSnap{log: map[string]*builtDoc{rel: {segDoc: segDoc{name: rel, mod: st.mod, size: st.size}}}}
		dir := &searchDirectory{snap: snap, hints: map[string]sourceHint{rel: hint}}
		return &parts{dir: dir, st: st, scan: &tieredScan{ws: []string{"harbor"}, now: boundNow, filter: &searchFilter{snap: snap},
			req: &searchRequest{directory: dir, dirty: map[string]bool{}}}}
	}
	d := newDirEnt("docs", "file.json", false)
	p := build()
	if score, at, bodyless := p.scan.scoreBound(&d, p.st); score != 4*searchDecay(boundNow, stated) || !at.Equal(stated) || !bodyless {
		t.Fatalf("bound %v at %v, bodyless %v; want a title of %v without a body", score, at, bodyless, stated)
	}
	for name, change := range map[string]func(p *parts){
		"no stat":           func(p *parts) { p.st.ok = false },
		"dirty":             func(p *parts) { p.scan.req.dirty[rel] = true },
		"scrubbed":          func(p *parts) { p.scan.scrubText = func(_, raw string) string { return raw } },
		"masked lines":      func(p *parts) { p.scan.skips = []func(string) bool{func(string) bool { return false }} },
		"alias":             func(p *parts) { p.scan.alias = &aliasQuery{} },
		"no directory":      func(p *parts) { p.scan.req.directory = nil },
		"other index":       func(p *parts) { p.scan.filter = &searchFilter{snap: &searchSnap{}} },
		"rewritten file":    func(p *parts) { p.st.mod++ },
		"no noted date":     func(p *parts) { p.dir.hints = nil },
		"date of old bytes": func(p *parts) { h := p.dir.hints[rel]; h.stamp.size++; h.checksum = h.check(rel); p.dir.hints[rel] = h },
		"damaged date":      func(p *parts) { h := p.dir.hints[rel]; h.at = h.at.Add(-time.Hour); p.dir.hints[rel] = h },
	} {
		p := build()
		change(p)
		if score, _, bodyless := p.scan.scoreBound(&d, p.st); score != 0 || bodyless {
			t.Errorf("%s: bound %v, bodyless %v; want none, so that the file is read", name, score, bodyless)
		}
	}
}

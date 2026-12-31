package kb

import (
	"slices"
	"testing"
)

// A worker that finds the group full can pass over a file while another still reads a later one. The group must read
// the file after all: the scan never comes back to it.
func TestScanGroupReadsPassedOverFile(t *testing.T) {
	const match = 2
	e := reopen(t, roomDays(t, 20, func(i int) string {
		if i == match {
			return "harbor-light\n"
		}
		return "amber\n"
	}))
	p := scanCase{query: "harbor-light", limit: 10}.plan(t.Context(), e)
	s := p.stages[0]
	lanes := s.lanes(s.req.order, nil)
	batch := lanes.next(nil)[:8]
	passed := slices.IndexFunc(batch, func(c *scanCandidate) bool { return c.d.rel == roomDay(match) })
	if passed < 0 || passed > len(batch)-3 {
		t.Fatalf("the match is at %d of the group", passed)
	}
	g := scanGroup{scan: s, workers: 2, size: len(batch)}
	g.readNext = func(i int) {
		if i != passed && i != passed+1 {
			g.readFile(i)
		}
	}
	p.scanBatch(batch, &g)
	if s.matched != 1 {
		t.Fatalf("%d matches, want the one in the file passed over", s.matched)
	}
}

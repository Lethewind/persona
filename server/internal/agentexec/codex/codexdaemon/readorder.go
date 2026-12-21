package codexdaemon

import (
	"cmp"
	"slices"
	"time"
)

// ReadFact is one loaded thread's ordering facts for a refresh's thread/read
// dispatch (codexRemote.readOrder). The underlying record stays unexported
// (exposed through the alias) so the library adds no exported-field record.
type ReadFact = readFact

type readFact struct {
	Busy bool
	// Read/Cut are the last own-ended and cut-short read stamps; the zero
	// time sorts oldest first.
	Read time.Time
	Cut  time.Time
}

// SortReadOrder orders a refresh's reads into the order they go out in, which
// matters only when the refresh's time cannot cover them all (#12517): first
// the threads with a turn running or a request waiting, whose next state is
// the one Unread and pushes wait for; then the others by when each was last
// read, never read first. A read the refresh's time cut short does not count as
// read, but among threads last read at the same time goes behind those not
// asked, and the loaded list's order breaks the remaining ties. So a thread
// left unread goes ahead of those read in its place, and a long loaded list
// does not cut the same threads on every refresh.
//
// facts maps raw thread id -> its ordering facts. The sort is stable, so the
// caller's loaded-list order is the final tie-break.
func SortReadOrder(reads []string, facts map[string]ReadFact) {
	slices.SortStableFunc(reads, func(a, b string) int {
		fa, fb := facts[a], facts[b]
		if fa.Busy != fb.Busy {
			if fa.Busy {
				return -1
			}
			return 1
		}
		if c := cmp.Or(fa.Read.Compare(fb.Read), fa.Cut.Compare(fb.Cut)); c != 0 {
			return c
		}
		return 0
	})
}

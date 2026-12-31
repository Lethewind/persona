package transcript

import (
	"maps"

	"github.com/nwverse/persona/server/internal/proto"
)

// foldIndex holds what the folds of one page need from the whole page, read once for all of them. It serves one fold of
// a page that nobody changes meanwhile, and is not safe for concurrent use.
type foldIndex struct {
	items     []proto.Item
	paired    map[int]*proto.Item
	ambiguous map[int]bool
	uses      map[string]int
	places    []foldPlace
	keys      map[int]string

	// failed is the operations that failed in the round open at item next and have no clean retry yet, each with the
	// index of its failed result.
	failed map[string]int
	next   int
}

// foldPlace is where one item stands in its page: the first item of its error recovery round, and for a tool result
// the last call before it with the same id, -1 for none.
type foldPlace struct{ round, call int }

func newFoldIndex(items []proto.Item) *foldIndex {
	return &foldIndex{items: items, keys: make(map[int]string), failed: make(map[string]int)}
}

// ownerAlertIn is hasOwnerAlertAttemptInRange with the page paired once.
func (x *foldIndex) ownerAlertIn(start, end int) bool {
	if x.paired == nil {
		x.paired, x.ambiguous = PairedToolResults(x.items)
		x.uses = toolUseIndex(x.items)
	}
	return hasOwnerAlertAttemptInRange(x.items, start, end, x.paired, x.ambiguous, x.uses)
}

func (x *foldIndex) place(i int) foldPlace {
	if x.places == nil {
		x.places = make([]foldPlace, len(x.items))
		calls := make(map[string]int)
		round := 0
		for k := range x.items {
			it := &x.items[k]
			x.places[k] = foldPlace{round: round, call: -1}
			switch {
			case it.Kind == proto.KindToolUse && it.ToolUseID != "":
				calls[it.ToolUseID] = k
			case it.Kind == proto.KindToolResult:
				if call, ok := calls[it.ToolUseID]; ok {
					x.places[k].call = call
				}
			}
			if isErrorRecoveryRoundBoundary(*it) {
				round = k + 1
			}
		}
	}
	return x.places[i]
}

// operation is the key of the call that the result at index i answers (canonicalToolOpKey) and that call's index. A
// call before round is another round's and does not count: "" then, as for a call that has no key.
func (x *foldIndex) operation(i, round int) (string, int) {
	call := x.place(i).call
	if call < round {
		return "", -1
	}
	key, ok := x.keys[call]
	if !ok {
		key = canonicalToolOpKey(x.items[call])
		x.keys[call] = key
	}
	return key, call
}

// retried takes the operation that the clean result at index i answers out of failed, when that call came after the
// failure, and reports whether it did.
func (x *foldIndex) retried(failed map[string]int, i, round int) bool {
	key, call := x.operation(i, round)
	if key == "" {
		return false
	}
	if at, had := failed[key]; !had || call <= at {
		return false
	}
	delete(failed, key)
	return true
}

// failedBefore is the operations left failed in the round open at start, every item before start taken as unfolded.
// The segments of a page come in order, so each item is read once for all of them.
func (x *foldIndex) failedBefore(start int) map[string]int {
	for ; x.next < start; x.next++ {
		it := &x.items[x.next]
		switch {
		case isErrorRecoveryRoundBoundary(*it):
			clear(x.failed)
		case it.Kind != proto.KindToolResult:
		case it.IsError:
			key, _ := x.operation(x.next, x.place(x.next).round)
			x.failed[key] = x.next
		case len(x.failed) > 0:
			x.retried(x.failed, x.next, x.place(x.next).round)
		}
	}
	return x.failed
}

// recoversPriorRawErrors is the ids of the clean results in items[start:end] that retry an operation whose failure
// stays on the page: one earlier in the round, or one in the segment that no fold takes (collapses, by segment index).
func (x *foldIndex) recoversPriorRawErrors(start, end int, collapses []bool) map[string]bool {
	failed := maps.Clone(x.failedBefore(start))
	recovers := make(map[string]bool)
	for i := start; i < end; i++ {
		it := &x.items[i]
		switch {
		case it.Kind == proto.KindToolUse && it.ToolUseID != "": // inside a segment a call never ends the round
		case it.Kind != proto.KindToolResult:
			if isErrorRecoveryRoundBoundary(*it) {
				clear(failed)
			}
		case it.IsError:
			if !collapses[i-start] {
				key, _ := x.operation(i, x.place(start).round)
				failed[key] = i
			}
		case len(failed) > 0 && x.retried(failed, i, x.place(start).round):
			recovers[it.ToolUseID] = true
		}
	}
	return recovers
}

// unrecoveredErrorIn reports whether any failed tool call inside items[start:end] remains unrecovered by a later clean
// retry of the same tool operation within the enclosing round, stopping at every round boundary (queued/image/text user
// inputs, wake, model switch, compact, background fold). A reused id never lends a result an earlier or later call's
// operation (Carbon P1-1, R9-04).
func (x *foldIndex) unrecoveredErrorIn(start, end int) bool {
	failed := make(map[string]int)
	round := x.place(start).round
	for i := start; i < len(x.items); i++ {
		it := &x.items[i]
		if i >= end && (len(failed) == 0 || isErrorRecoveryRoundBoundary(*it)) {
			break
		}
		switch {
		case it.Kind == proto.KindToolResult && !it.IsError:
			if len(failed) > 0 {
				x.retried(failed, i, round)
			}
		case i >= end:
		case it.Kind == proto.KindToolResult:
			key, _ := x.operation(i, round)
			failed[key] = i
		}
	}
	return len(failed) > 0
}

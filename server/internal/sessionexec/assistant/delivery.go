package assistant

// DeliveryBlock computes the context block for one snapshot from the
// conversation's delivered-section baseline and retained open-to-do index.
// full is true when no section baseline exists (a new conversation or one whose
// state was compacted); after compaction the retained index still supplies the
// single comparison baseline for one-in/one-out index deltas. The caller owns
// the locks and commits the returned next baseline only after the message is
// sent.
func DeliveryBlock(seen map[string]string, openTodoIndex, snapshot string) (block string, next map[string]string, full bool) {
	full = seen == nil
	history := seen
	if full && openTodoIndex != "" {
		history = map[string]string{OpenTodoIndexKey: openTodoIndex}
	}
	block, next = ContextDeltaMode(history, full, snapshot)
	return block, next, full
}

// CommitDelivery records the next section baseline of a sent block and retains
// its raw open-to-do index for the next comparison. A block without an index
// forgets the previous index. It returns the updated tables; the caller keeps
// them per conversation and supplies the locking.
func CommitDelivery(seen map[string]map[string]string, openIndex map[string]string, id string, next map[string]string) (map[string]map[string]string, map[string]string) {
	if seen == nil {
		seen = map[string]map[string]string{}
	}
	seen[id] = next
	if index := next[OpenTodoIndexKey]; index != "" {
		if openIndex == nil {
			openIndex = map[string]string{}
		}
		openIndex[id] = index
	} else {
		delete(openIndex, id)
	}
	return seen, openIndex
}

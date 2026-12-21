package assistant

// Delivery is the per-conversation snapshot delivery state: the last block
// delivered (section key → raw section text) and the retained open-to-do index
// comparison baseline. The Node owns its locks and recovery/view-error
// embellishments; this value object owns the whole-vs-delta state transitions
// so the lifecycle rules are testable without a *Node.
type Delivery struct {
	seen      map[string]map[string]string
	openIndex map[string]string
}

// NewDelivery returns an empty delivery table.
func NewDelivery() *Delivery { return &Delivery{} }

// Block computes the block for one snapshot. full is true when the
// conversation has no delivered baseline (a new conversation or one whose
// state was compacted); a retained open-to-do index still supplies the single
// comparison baseline after compaction. It returns the block and the next
// section map to commit (the caller commits only after the message is sent).
func (d *Delivery) Block(id, snapshot string) (block string, next map[string]string, full bool) {
	seen := d.seen[id]
	full = seen == nil
	history := seen
	if full && d.openIndex[id] != "" {
		history = map[string]string{OpenTodoIndexKey: d.openIndex[id]}
	}
	block, next = ContextDeltaMode(history, full, snapshot)
	return block, next, full
}

// Commit records the sections the block carried and retains the raw open-to-do
// index as the next comparison baseline.
func (d *Delivery) Commit(id string, next map[string]string) {
	if d.seen == nil {
		d.seen = map[string]map[string]string{}
	}
	d.seen[id] = next
	if index := next[OpenTodoIndexKey]; index != "" {
		if d.openIndex == nil {
			d.openIndex = map[string]string{}
		}
		d.openIndex[id] = index
	} else if d.openIndex != nil {
		delete(d.openIndex, id)
	}
}

// Compacted forgets the delivered baseline for a conversation (a compaction
// summarizes the old blocks away) while keeping the open-to-do index baseline
// so the next full block still emits one-in/one-out index deltas.
func (d *Delivery) Compacted(id string) { delete(d.seen, id) }

// Reset drops all state, modeling a node restart.
func (d *Delivery) Reset() {
	d.seen = nil
	d.openIndex = nil
}

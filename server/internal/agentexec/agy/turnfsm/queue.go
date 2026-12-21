package turnfsm

// EntryState is the unique ledger state of one queued input. Every entry is in
// exactly one state at any instant (I1 conservation). It is a closed value
// object rather than a bare string.
type EntryState struct{ v string }

// String returns the stable state code.
func (s EntryState) String() string { return s.v }

var (
	StateQueued    = EntryState{v: "queued"}
	StateInFlight  = EntryState{v: "in_flight"}
	StateSettled   = EntryState{v: "settled"}
	StateCancelled = EntryState{v: "cancelled"}
)

// ResumeState describes the recovery outcome for an entry rebuilt from the
// durable journal. Recovered entries are not auto-dispatched until an explicit
// resume validation succeeds (the production `recovered` head rule); they must
// always retain a deterministic, retryable resume path (D11).
type ResumeState struct{ v string }

// String returns the stable resume code.
func (s ResumeState) String() string { return s.v }

var (
	ResumeNone   = ResumeState{v: ""}
	ResumeNeeded = ResumeState{v: "needs_resume"}
	ResumeReady  = ResumeState{v: "resume_ready"}
)

// QueueReason is the closed result family for queue operations.
type QueueReason struct{ v string }

// String returns the stable reason code.
func (r QueueReason) String() string { return r.v }

var (
	QueueOK              = QueueReason{v: ""}
	QueueDuplicate       = QueueReason{v: "duplicate"}
	QueueNotFound        = QueueReason{v: "not_found"}
	QueueVersionConflict = QueueReason{v: "version_conflict"}
	QueueNotQueued       = QueueReason{v: "not_queued"}
	QueueNeedsResume     = QueueReason{v: "needs_resume"}
	QueueResumeReview    = QueueReason{v: "resume_review"}
)

// Entry is one strongly typed queued input. There is no map[string]any payload:
// the fields that decide dispatch, dedup, concurrency and recovery are typed.
type Entry struct {
	id          string
	clientMsgID string
	state       EntryState
	// version is the optimistic-concurrency version; Edit requires the caller's
	// expected version to equal it.
	version uint64
	// digest is the content/settings fingerprint used by echo/confirm.
	digest string
	// recovered marks an entry rebuilt from a durable journal after a crash.
	recovered bool
	resume    ResumeState
}

// ID is the stable input identifier.
func (e Entry) ID() string { return e.id }

// State is the ledger state.
func (e Entry) State() EntryState { return e.state }

// Version is the optimistic-concurrency version.
func (e Entry) Version() uint64 { return e.version }

// Recovered reports a journal-rebuilt entry.
func (e Entry) Recovered() bool { return e.recovered }

// Resume is the recovery barrier state.
func (e Entry) Resume() ResumeState { return e.resume }

// QueueCounts is the conservation ledger. Total == Queued+InFlight+Settled+
// Cancelled at every instant.
type QueueCounts struct {
	queued    int
	inFlight  int
	settled   int
	cancelled int
}

// Queued is the number waiting in FIFO.
func (c QueueCounts) Queued() int { return c.queued }

// InFlight is the number dequeued and not terminal.
func (c QueueCounts) InFlight() int { return c.inFlight }

// Settled is the number terminal-settled.
func (c QueueCounts) Settled() int { return c.settled }

// Cancelled is the number terminal-cancelled.
func (c QueueCounts) Cancelled() int { return c.cancelled }

// Total is the number of distinct inputs ever admitted.
func (c QueueCounts) Total() int {
	return c.queued + c.inFlight + c.settled + c.cancelled
}

// QueueSnapshot is the atomically persisted queue state (the temp+fsync+rename
// journal contents). It is a value so a crash can restore an exact boundary.
// Order is the FIFO sequence of queued ids; InFlight is the dispatch order of
// ids currently being processed. Both are needed to restore a boundary where
// the active head was dequeued but not yet settled.
type QueueSnapshot struct {
	entries  []Entry
	order    []string
	inFlight []string
}

// Entries returns the snapshotted entries in stable order.
func (s QueueSnapshot) Entries() []Entry { return s.entries }

// Order returns the queued FIFO ids.
func (s QueueSnapshot) Order() []string { return s.order }

// InFlight returns the in-flight ids in dispatch order.
func (s QueueSnapshot) InFlight() []string { return s.inFlight }

// DispatchQueue is the pure FIFO dispatch ledger (I1 + D11). `order` is the
// strictly-queued FIFO; `inFlight` holds dequeued, not-yet-terminal ids.
type DispatchQueue struct {
	entries  map[string]Entry
	order    []string
	inFlight []string
}

// NewDispatchQueue returns an empty queue.
func NewDispatchQueue() *DispatchQueue {
	return &DispatchQueue{entries: map[string]Entry{}}
}

// Enqueue appends a new input at the tail. A duplicate ID or client message id
// is an idempotent no-op returning QueueDuplicate and the existing entry.
func (q *DispatchQueue) Enqueue(id, clientMsgID string) (Entry, QueueReason) {
	if id == "" {
		return Entry{}, QueueNotFound
	}
	if existing, ok := q.entries[id]; ok {
		return existing, QueueDuplicate
	}
	for _, e := range q.entries {
		if clientMsgID != "" && e.clientMsgID == clientMsgID {
			return e, QueueDuplicate
		}
	}
	e := Entry{id: id, clientMsgID: clientMsgID, state: StateQueued, version: 1}
	q.entries[id] = e
	q.order = append(q.order, id)
	return e, QueueOK
}

// Edit applies an optimistic-concurrency update to Digest. It succeeds only
// when expectedVersion equals the current version; a stale edit changes
// nothing.
func (q *DispatchQueue) Edit(id string, expectedVersion uint64, digest string) (Entry, QueueReason) {
	e, ok := q.entries[id]
	if !ok {
		return Entry{}, QueueNotFound
	}
	if e.version != expectedVersion {
		return e, QueueVersionConflict
	}
	e.digest = digest
	e.version++
	q.entries[id] = e
	return e, QueueOK
}

// Head returns the first queued id in FIFO order, including recovered entries
// (inspection only). The boolean is false when no queued entry exists.
func (q *DispatchQueue) Head() (Entry, bool) {
	if len(q.order) == 0 {
		return Entry{}, false
	}
	return q.entries[q.order[0]], true
}

// DispatchHead dequeues the first queued head into in-flight. A recovered head
// that still needs resume validation is reported with QueueNeedsResume rather
// than skipped silently: the caller must drive Resume. The head is never
// removed or bypassed while the barrier is unresolved.
func (q *DispatchQueue) DispatchHead() (Entry, QueueReason) {
	if len(q.order) == 0 {
		return Entry{}, QueueNotQueued
	}
	id := q.order[0]
	e := q.entries[id]
	if e.recovered && e.resume == ResumeNeeded {
		return e, QueueNeedsResume
	}
	q.order = q.order[1:]
	e.state = StateInFlight
	q.entries[id] = e
	q.inFlight = append(q.inFlight, id)
	return e, QueueOK
}

// Resume validates a recovered entry before it may dispatch. valid=true clears
// the recovery barrier (resume_ready); valid=false is a retryable review/drift
// outcome that keeps the entry at the head and never drops it (D11).
func (q *DispatchQueue) Resume(id string, valid bool) (Entry, QueueReason) {
	e, ok := q.entries[id]
	if !ok {
		return Entry{}, QueueNotFound
	}
	if e.state != StateQueued || !e.recovered {
		return e, QueueNotQueued
	}
	if !valid {
		e.resume = ResumeNeeded
		q.entries[id] = e
		return e, QueueResumeReview
	}
	e.resume = ResumeReady
	q.entries[id] = e
	return e, QueueOK
}

// Confirm marks an in-flight entry settled (terminal, removed from dispatch).
func (q *DispatchQueue) Confirm(id string) (Entry, QueueReason) {
	e, ok := q.entries[id]
	if !ok {
		return Entry{}, QueueNotFound
	}
	if e.state != StateInFlight {
		return e, QueueNotQueued
	}
	e.state = StateSettled
	q.entries[id] = e
	q.removeInFlightLocked(id)
	return e, QueueOK
}

// Requeue returns an in-flight entry to the queued tail (echo/digest mismatch
// retry). It is not lost and remains counted.
func (q *DispatchQueue) Requeue(id string) (Entry, QueueReason) {
	e, ok := q.entries[id]
	if !ok {
		return Entry{}, QueueNotFound
	}
	if e.state != StateInFlight {
		return e, QueueNotQueued
	}
	e.state = StateQueued
	q.entries[id] = e
	q.removeInFlightLocked(id)
	q.order = append(q.order, id)
	return e, QueueOK
}

// Cancel moves a queued or in-flight entry to cancelled and removes it from
// the active dispatch sequences.
func (q *DispatchQueue) Cancel(id string) (Entry, QueueReason) {
	e, ok := q.entries[id]
	if !ok {
		return Entry{}, QueueNotFound
	}
	if e.state == StateSettled || e.state == StateCancelled {
		return e, QueueNotQueued
	}
	e.state = StateCancelled
	q.entries[id] = e
	q.removeFromOrderLocked(id)
	q.removeInFlightLocked(id)
	return e, QueueOK
}

func (q *DispatchQueue) removeFromOrderLocked(id string) {
	out := q.order[:0]
	for _, cur := range q.order {
		if cur != id {
			out = append(out, cur)
		}
	}
	q.order = out
}

func (q *DispatchQueue) removeInFlightLocked(id string) {
	out := q.inFlight[:0]
	for _, cur := range q.inFlight {
		if cur != id {
			out = append(out, cur)
		}
	}
	q.inFlight = out
}

// Entry returns a copy of one entry.
func (q *DispatchQueue) Entry(id string) (Entry, bool) {
	e, ok := q.entries[id]
	return e, ok
}

// QueuedOrder returns the FIFO ids currently waiting.
func (q *DispatchQueue) QueuedOrder() []string {
	return append([]string(nil), q.order...)
}

// InFlightOrder returns the in-flight ids in dispatch order.
func (q *DispatchQueue) InFlightOrder() []string {
	return append([]string(nil), q.inFlight...)
}

// Counts returns the conservation ledger.
func (q *DispatchQueue) Counts() QueueCounts {
	var c QueueCounts
	for _, e := range q.entries {
		switch e.state {
		case StateQueued:
			c.queued++
		case StateInFlight:
			c.inFlight++
		case StateSettled:
			c.settled++
		case StateCancelled:
			c.cancelled++
		}
	}
	return c
}

// Snapshot returns the durable, value-semantics snapshot for an atomic write.
// Entries are emitted in a stable order: queued FIFO, then in-flight, then
// terminal entries.
func (q *DispatchQueue) Snapshot() QueueSnapshot {
	snap := QueueSnapshot{
		order:    append([]string(nil), q.order...),
		inFlight: append([]string(nil), q.inFlight...),
	}
	seen := map[string]bool{}
	emit := func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		if e, ok := q.entries[id]; ok {
			snap.entries = append(snap.entries, e)
		}
	}
	for _, id := range q.order {
		emit(id)
	}
	for _, id := range q.inFlight {
		emit(id)
	}
	// Include settled/cancelled entries too so the ledger survives restart.
	for id := range q.entries {
		emit(id)
	}
	return snap
}

// Reconcile restores a queue from a durable snapshot after a crash (TLA
// ReconcileTs). Every entry is rebuilt and the exact queued FIFO order is
// restored. Entries that were in flight at the boundary are returned to the
// FRONT of the queue in dispatch order and flagged recovered so they pass the
// deterministic resume gate rather than silently re-sending. The head is never
// dropped (M3 is the one-line mutation that deletes it).
func Reconcile(snap QueueSnapshot) *DispatchQueue {
	q := NewDispatchQueue()
	for _, e := range snap.entries {
		e := e
		if e.state == StateInFlight {
			// A fresh crash boundary reopens whether the in-flight side effect
			// happened, so even an entry validated before the previous crash
			// must pass the resume gate again.
			e.state = StateQueued
			e.recovered = true
			e.resume = ResumeNeeded
		}
		q.entries[e.id] = e
	}
	// Recovered in-flight heads go first, preserving dispatch order, then the
	// previously queued tail.
	q.order = make([]string, 0, len(snap.inFlight)+len(snap.order))
	q.order = append(q.order, snap.inFlight...)
	q.order = append(q.order, snap.order...)
	return q
}

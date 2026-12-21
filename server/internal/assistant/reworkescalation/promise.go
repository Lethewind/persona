package reworkescalation

// PromiseLedger tracks commitments across turns for the observation-only marker.
// It is the small stateful-in-process adapter the hub can back with its existing
// review/work-event store; the policy Evaluate itself stays stateless. A promise is
// keyed by its normalized wording cluster; delivery clears it. Repeated undelivered
// promises surface as the third allowed suspect pattern. No model call or clock is
// used; the hub supplies ordering and windowing.
type PromiseLedger struct {
	entries map[string]*promiseState
}

type promiseState struct {
	occurrences int
	delivered   bool
	eventIDs    []string
}

// NewPromiseLedger creates an empty ledger.
func NewPromiseLedger() *PromiseLedger {
	return &PromiseLedger{entries: map[string]*promiseState{}}
}

// Observe records one promise event. delivered reports whether the hub already
// observed implementation evidence for that commitment. It returns the cluster key
// and the running occurrence count.
func (l *PromiseLedger) Observe(text, eventID string, delivered bool) (key string, occurrences int) {
	key = NormalizeSemantic(text)
	if key == "" {
		return "", 0
	}
	st, ok := l.entries[key]
	if !ok {
		st = &promiseState{}
		l.entries[key] = st
	}
	st.occurrences++
	if delivered {
		st.delivered = true
	}
	if eventID != "" && !containsString(st.eventIDs, eventID) {
		st.eventIDs = append(st.eventIDs, eventID)
	}
	return key, st.occurrences
}

// Mark returns repeated (>=2) promises that still have no delivery evidence.
// Delivered promises are excluded even if repeated (real follow-through).
func (l *PromiseLedger) Mark() []StallMark {
	var out []StallMark
	for key, st := range l.entries {
		if st.occurrences >= 2 && !st.delivered {
			out = append(out, StallMark{typ: MarkRepeatedPromiseUnfulfilled, key: key,
				occurrences: st.occurrences, eventIDs: slicesClone(st.eventIDs)})
		}
	}
	return out
}

// ClearDelivery records implementation evidence for a promise cluster.
func (l *PromiseLedger) ClearDelivery(text string) {
	if st, ok := l.entries[NormalizeSemantic(text)]; ok {
		st.delivered = true
	}
}

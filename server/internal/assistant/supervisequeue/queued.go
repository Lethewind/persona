package supervisequeue

import (
	"maps"
	"slices"
)

// Supervision's messages among those that wait in the relay (conversation/relay): which may be taken back, what of them is
// told again, and what one becomes when its signals changed. M is a message, G a signal. The relay keeps queues and
// signals in one save and never lets these rules take out a message that is being sent or may have arrived.

// Mail reads and marks supervision's messages.
type Mail[M, G any] interface {
	// Ours reports whether msg is supervision's. Every other message is left alone.
	Ours(msg M) bool
	// Signals is what msg tells. A message from before signals were kept with it is not structured.
	Signals(msg M) (signals []G, structured bool)
	Carrying(msg M, signals []G) M
	Struck(msg M) bool
	// Strike marks msg so that it is not sent again; replay is told again if it did not arrive.
	Strike(msg M, replay []G) M
}

// SwitchedOff takes back everything automatic supervision still has to say.
type SwitchedOff[M, G any] struct {
	mail            Mail[M, G]
	queued, pending int
}

func NewSwitchedOff[M, G any](mail Mail[M, G]) *SwitchedOff[M, G] {
	return &SwitchedOff[M, G]{mail: mail}
}

// Taken is how many queued messages and pending signals it took back.
func (w *SwitchedOff[M, G]) Taken() (queued, pending int) { return w.queued, w.pending }

func (w *SwitchedOff[M, G]) Take(_ string, msg M) (M, bool) {
	if !w.mail.Ours(msg) {
		return msg, true
	}
	w.queued++
	return msg, false
}

// Strike keeps a message whose outcome is open, so that a late line of it is still recognised, with nothing to replay.
func (w *SwitchedOff[M, G]) Strike(_ string, msg M) (M, bool) {
	if !w.mail.Ours(msg) {
		return msg, false
	}
	return w.mail.Strike(msg, []G{}), true
}

func (w *SwitchedOff[M, G]) Enter(entries map[string]G) bool {
	w.pending += len(entries)
	clear(entries)
	return true
}

// OutcomesOnly takes back the routine signals. A message that also tells an outcome stays whole, and so does one that
// cannot be judged.
type OutcomesOnly[M, G any] struct {
	mail            Mail[M, G]
	routine         func(G) bool
	queued, pending int
	took, stays     map[string]bool // by receiver: a message was taken from it, one of supervision's stays there
}

func NewOutcomesOnly[M, G any](mail Mail[M, G], routine func(G) bool) *OutcomesOnly[M, G] {
	return &OutcomesOnly[M, G]{mail: mail, routine: routine, took: map[string]bool{}, stays: map[string]bool{}}
}

// Taken is how many queued messages and pending signals it took back.
func (w *OutcomesOnly[M, G]) Taken() (queued, pending int) { return w.queued, w.pending }

// Emptied is the receivers it took the last message of supervision from.
func (w *OutcomesOnly[M, G]) Emptied() []string {
	return slices.DeleteFunc(slices.Collect(maps.Keys(w.took)), func(to string) bool { return w.stays[to] })
}

func (w *OutcomesOnly[M, G]) onlyRoutine(msg M) bool {
	signals, structured := w.mail.Signals(msg)
	return structured && len(signals) > 0 && !slices.ContainsFunc(signals, func(g G) bool { return !w.routine(g) })
}

func (w *OutcomesOnly[M, G]) Take(to string, msg M) (M, bool) {
	if !w.mail.Ours(msg) {
		return msg, true
	}
	if !w.onlyRoutine(msg) {
		w.stays[to] = true
		return msg, true
	}
	w.queued++
	w.took[to] = true
	return msg, false
}

func (w *OutcomesOnly[M, G]) Strike(to string, msg M) (M, bool) {
	if !w.mail.Ours(msg) {
		return msg, false
	}
	w.stays[to] = true
	if w.mail.Struck(msg) { // nothing of it is sent again: only what it would replay is judged
		signals, _ := w.mail.Signals(msg)
		if !slices.ContainsFunc(signals, w.routine) {
			return msg, false
		}
		return w.mail.Carrying(msg, slices.DeleteFunc(signals, w.routine)), true
	}
	if !w.onlyRoutine(msg) {
		return msg, false
	}
	return w.mail.Strike(msg, []G{}), true
}

func (w *OutcomesOnly[M, G]) Enter(entries map[string]G) bool {
	before := len(entries)
	maps.DeleteFunc(entries, func(_ string, g G) bool { return w.routine(g) })
	w.pending += before - len(entries)
	return len(entries) != before
}

// Dropped takes chosen signals out of a queue. What else their messages told is told again.
type Dropped[M, G any] struct {
	mail          Mail[M, G]
	pick          func(msg M) (taken, rest []G, hit bool)
	replay        func(entries map[string]G, taken, regather []G) bool
	queued        int
	out, regather []G
}

// NewDropped drops what pick takes of a message: hit is false for one it leaves alone, rest is what else that one tells.
// replay, if any, changes the pending signals in the same save.
func NewDropped[M, G any](mail Mail[M, G], pick func(msg M) (taken, rest []G, hit bool), replay func(entries map[string]G, taken, regather []G) bool) *Dropped[M, G] {
	return &Dropped[M, G]{mail: mail, pick: pick, replay: replay}
}

// Taken is how many messages left the queue, the signals it dropped, and those that still have to be told.
func (w *Dropped[M, G]) Taken() (queued int, dropped, regather []G) {
	return w.queued, w.out, w.regather
}

func (w *Dropped[M, G]) Take(_ string, msg M) (M, bool) {
	taken, rest, hit := w.pick(msg)
	if !hit {
		return msg, true
	}
	w.queued++
	w.out, w.regather = append(w.out, taken...), append(w.regather, rest...)
	return msg, false
}

// Strike keeps the text of a message whose outcome is open, for the send under way only: once a signal of it is dropped the
// text is stale for a later try, and the others are told again if it did not arrive (#5732).
func (w *Dropped[M, G]) Strike(_ string, msg M) (M, bool) {
	taken, rest, hit := w.pick(msg)
	if !hit {
		return msg, false
	}
	w.out = append(w.out, taken...)
	return w.mail.Strike(msg, rest), true
}

func (w *Dropped[M, G]) Enter(entries map[string]G) bool {
	return w.replay != nil && w.replay(entries, w.out, w.regather)
}

// Assignment says whom signals are meant for after supervisors changed.
type Assignment[M, G any] interface {
	ID(g G) string
	// Meant is g for whom it is meant now, and whether that changed it.
	Meant(g G) (G, bool)
	// Leaves reports whether g, which is now meant as now, may not stay in to's queue.
	Leaves(to string, g, now G) bool
	// Stale reports whether msg, a message without structured signals, has nothing left to tell to.
	Stale(to string, msg M) bool
	Merge(older, newer []G) []G
}

// Retarget updates the address fields of a non-ask signal. Escalations
// retain their owner, and replies bound to a conversation follow only
// an explicit direction handoff. Reset batching for a fresh destination.
func Retarget(old, target string, to, recipient, raisedBy *string, escalation, bound, review bool, destination func() string) (changed, reset bool) {
	replace := func(address *string) {
		if old != "" && *address == old {
			*address, changed = target, true
		}
	}
	switch {
	case escalation:
		replace(raisedBy)
		replace(recipient)
	case bound && old != "":
		replace(to)
		reset = changed
	case destination() == target || old != "" && (*to == old || *recipient == old):
		changed, reset = *to != target, true
		*to = target
		if review && *recipient != "" && *recipient != target {
			*recipient, changed = target, true
		}
		replace(recipient)
		replace(raisedBy)
	}
	return changed, reset
}

// Reassign adapts the service's routing rules to the same queue rewrite as a static assignment.
func Reassign[M, G any](mail Mail[M, G], fresh []G, live map[string]G, id func(G) string, merge func([]G, []G) []G,
	meant func(G) (G, bool), leaves func(string, G, G) bool, stale func(string, M) bool) *Reassigned[M, G] {
	return &Reassigned[M, G]{mail: mail, fresh: fresh, live: live,
		id: id, merge: merge, meant: meant, leaves: leaves, stale: stale}
}

// Reassigned takes the signals an assignment moves out of the queues, and has them pending for whom they are meant now.
type Reassigned[M, G any] struct {
	mail                   Mail[M, G]
	id                     func(G) string
	merge                  func([]G, []G) []G
	meant                  func(G) (G, bool)
	leaves                 func(string, G, G) bool
	stale                  func(string, M) bool
	fresh                  []G
	live                   map[string]G
	moved, queued, pending []G
}

// NewReassigned also has fresh pending, and live, the signals gathered in memory.
func NewReassigned[M, G any](mail Mail[M, G], to Assignment[M, G], fresh []G, live map[string]G) *Reassigned[M, G] {
	return Reassign(mail, fresh, live, to.ID, to.Merge, to.Meant, to.Leaves, to.Stale)
}

// Changed is the signals that left a queue, those it changed in one, and those it changed while they were pending.
func (w *Reassigned[M, G]) Changed() (moved, queued, pending []G) {
	return w.moved, w.queued, w.pending
}

func (w *Reassigned[M, G]) Take(to string, msg M) (M, bool) {
	if !w.mail.Ours(msg) {
		return msg, true
	}
	signals, structured := w.mail.Signals(msg)
	if !structured {
		return msg, !w.stale(to, msg)
	}
	var kept []G
	for _, g := range signals {
		now, changed := w.meant(g)
		if changed {
			w.queued = append(w.queued, now)
		}
		if w.leaves(to, g, now) {
			w.moved = w.merge(w.moved, []G{now})
		} else {
			kept = append(kept, now)
		}
	}
	if len(kept) == 0 {
		return msg, false
	}
	return w.mail.Carrying(msg, kept), true
}

// Enter merges what is pending over what left the queues: a pending signal is newer than a queued one.
func (w *Reassigned[M, G]) Enter(entries map[string]G) bool {
	next := w.merge(w.moved, w.fresh)
	for _, from := range []map[string]G{entries, w.live} {
		for _, g := range from {
			now, changed := w.meant(g)
			if changed {
				w.pending = append(w.pending, now)
			}
			next = w.merge(next, []G{now})
		}
	}
	clear(entries)
	for _, g := range next {
		entries[w.id(g)] = g
	}
	return true
}

// Tells reports whether msg is supervision's and names its signals: only then can it go to another receiver.
func Tells[M, G any](mail Mail[M, G], msg M) bool {
	signals, structured := mail.Signals(msg)
	return mail.Ours(msg) && structured && len(signals) > 0
}

// Locate is queue without absorbed, and where msg is in rest; false when msg or any absorbed entry is missing.
// Only with anywhere may msg be behind the first place, and absorbed entries never consume queue[0] or the located msg.
func Locate[M any](queue []M, msg M, absorbed []M, anywhere bool, same func(a, b M) bool) (rest []M, at int, ok bool) {
	at = slices.IndexFunc(queue, func(queued M) bool { return same(queued, msg) })
	if at < 0 || at > 0 && !anywhere {
		return nil, 0, false
	}
	if len(absorbed) == 0 {
		return queue, at, true
	}
	if at == 0 {
		rest, ok = RemoveAbsorbed(queue, absorbed, same)
		return rest, 0, ok
	}
	if len(queue) <= len(absorbed)+1 {
		return nil, 0, false
	}
	matched := make([]bool, len(queue))
	for _, target := range absorbed {
		found := false
		for i := 1; i < len(queue); i++ {
			if i == at || matched[i] {
				continue
			}
			if same(queue[i], target) {
				matched[i] = true
				found = true
				break
			}
		}
		if !found {
			return nil, 0, false
		}
	}
	rest = make([]M, 0, len(queue)-len(absorbed))
	newAt := 0
	for i, m := range queue {
		if matched[i] {
			continue
		}
		if i == at {
			newAt = len(rest)
		}
		rest = append(rest, m)
	}
	return rest, newAt, true
}

// Undelivered is moved without the messages whose every signal their receiver has: has tells. It is false when a receiver
// has some of a message's signals only, as the text cannot be taken apart: the message is looked at again.
func Undelivered[M, G any](moved map[string]M, signals map[string][]G, has func(to string, g G) bool) (map[string]M, bool) {
	left := map[string]M{}
	for to, msg := range moved {
		known := 0
		for _, g := range signals[to] {
			if has(to, g) {
				known++
			}
		}
		switch known {
		case 0:
			left[to] = msg
		case len(signals[to]):
		default:
			return nil, false
		}
	}
	return left, true
}

package supervisequeue

import (
	"cmp"
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
)

// Result joins an asynchronous confirmation to consumers that can arrive on
// either side of it. Callbacks may reenter the manager, so run them unlocked.
type Result[T any] struct {
	mu             sync.Mutex
	done, draining bool
	value          T
	waiting        []func(T)
}

func (r *Result[T]) Then(use func(T)) {
	if value, ready := r.subscribe(use); ready {
		use(value)
	}
}

func (r *Result[T]) subscribe(use func(T)) (T, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ready := r.done && !r.draining
	if !ready {
		r.waiting = append(r.waiting, use)
	}
	return r.value, ready
}

func (r *Result[T]) Complete(value T) {
	r.mu.Lock()
	if r.done {
		r.mu.Unlock()
		return
	}
	r.value, r.done, r.draining = value, true, true
	for len(r.waiting) > 0 {
		use := r.waiting
		r.waiting = nil
		r.mu.Unlock()
		for _, f := range use {
			f(value)
		}
		r.mu.Lock()
	}
	r.draining = false
	r.mu.Unlock()
}

// Receipt belongs to one installation. A node can name a fork before the
// transcript becomes readable. Only a confirmed receiver can consume an end.
type Receipt struct {
	mu                  sync.Mutex
	base, receiver      string
	confirmed, restored bool
	generation          uint64
	attempt             time.Time
	accepted            bool
	cursor              [2]int
	published, draining bool
	ends                []pendingEnd
}

// Only a verified end may be journaled. An incomplete page can reserve a
// position for the following wake, but cannot advance the live generation.
type pendingEnd struct {
	session          string
	generation       uint64
	verified, retain bool
	consume          func(string) func()
}

func Sending(base string, attempt time.Time) *Receipt {
	return &Receipt{base: base, attempt: attempt}
}

// Legacy receipts have no recorded receiver. Only the base and its attested
// forks can consume them, and only with a matching closed input.
func Legacy(base string) *Receipt { return &Receipt{base: base, confirmed: true} }

func (r *Receipt) Route() (base, receiver string, confirmed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.base, cmp.Or(r.receiver, r.base), r.confirmed
}

// Bind is serialized with the manager's durable lease updates.
func (r *Receipt) Bind(receiver string, confirmed bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.confirmed {
		return false
	}
	receiver = cmp.Or(receiver, r.base)
	if receiver != r.receiver {
		r.cursor = [2]int{}
	}
	r.receiver, r.confirmed = receiver, confirmed
	return true
}

// BindAndSave runs under the manager lock. A failed write leaves the attempt
// unconfirmed so that a later queue scan may retry the same receipt.
func (r *Receipt) BindAndSave(receiver string, confirmed bool, save func() error) bool {
	if !r.Bind(receiver, confirmed) {
		return false
	}
	if save() != nil {
		r.mu.Lock()
		r.confirmed = false
		r.mu.Unlock()
		return false
	}
	return true
}

// A timer can release only the generation it retained. The next background
// stop transfers that right even if the first timer has yet to run.
func (r *Receipt) HoldForWake() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.generation++
	return r.generation
}

func (r *Receipt) Owns(generation uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return generation == r.generation
}

// Confirm publishes the receiving session, or an empty session when this attempt retires.
func (r *Receipt) Confirm(receiver string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.published {
		r.mu.Unlock()
		return
	}
	r.published, r.draining = true, true
	// Take every registered end before notifying timers. A stale timer
	// releasing a retained stop must not steal the next end's generation.
	var notify []func()
	for len(r.ends) != 0 {
		end := r.ends[0]
		r.mu.Unlock()
		notify = append(notify, end.consume(receiver))
		r.mu.Lock()
		r.ends[0] = pendingEnd{}
		r.ends = r.ends[1:]
	}
	r.ends, r.draining = nil, false
	r.mu.Unlock()
	for _, f := range notify {
		f()
	}
}

// ScanFork keeps fork history independent of the base cursor on the queue
// head. A replacement installation has its own machine, receiver and cursor.
func (r *Receipt) ScanFork(receiver string, scan func(int, int) (bool, error, int, int), save func()) (bool, error) {
	if r == nil {
		found, err, _, _ := scan(0, 0)
		return found, err
	}
	r.mu.Lock()
	cursor := r.cursor
	r.mu.Unlock()
	found, err, from, through := scan(cursor[0], cursor[1])
	if err == nil {
		from, through = 0, 0
	}
	next := [2]int{from, through}
	r.mu.Lock()
	changed := r.receiver == receiver && cursor == r.cursor && next != cursor
	if changed {
		r.cursor = next
	}
	r.mu.Unlock()
	if changed {
		save()
	}
	return found, err
}

// LeaseDocument keeps the aggregate readable by older managers. Only entries
// carrying delivery identity need the extra per-attempt records. A pending-only
// conversation has no active aggregate, so its old-format timestamp is absent.
type LeaseDocument[H any] struct {
	live      map[*Receipt]bool
	scans     map[string]map[string][2]int
	attempts  map[string]map[string]time.Time
	wakes     map[string]map[string]uint64
	next      map[string]map[string]uint64
	delivered map[string]map[string]bool
	aggregate map[string]H
	details   map[string]map[string]map[string][]H
}

func NewLeaseDocument[H any](holds map[string]H) LeaseDocument[H] {
	return LeaseDocument[H]{
		live: make(map[*Receipt]bool), scans: make(map[string]map[string][2]int),
		wakes: make(map[string]map[string]uint64), next: make(map[string]map[string]uint64),
		aggregate: holds, details: make(map[string]map[string]map[string][]H),
		delivered: make(map[string]map[string]bool), attempts: make(map[string]map[string]time.Time),
	}
}

// Read loads a private snapshot and reports whether aggregate holds may need legacy routing.
func (d *LeaseDocument[H]) Read(ctx context.Context, store reportStore, key string) (bool, error) {
	if store == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := store.Setting(ctx, key, d)
	return err == nil && len(d.aggregate) > 0, err
}

// Stage writes the decision on the old installation before compacting it.
// A zero successor consumes the lease. A positive successor keeps the wake.
func (d LeaseDocument[H]) Stage(r *Receipt, relay string, retain bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var next uint64
	if retain {
		// Record may already know the terminal end behind this stop.
		if _, verified := d.next[r.base][relay]; verified {
			return
		}
		next = r.generation + 1
	}
	d.successor(r.base, relay, next)
}

func (d LeaseDocument[H]) successor(base, relay string, next uint64) {
	if d.next[base] == nil {
		d.next[base] = make(map[string]uint64)
	}
	d.next[base][relay] = next
}

func (d *LeaseDocument[H]) Track(t *Retirements) {
	d.delivered = t.delivered
	for base := range d.delivered {
		if d.details[base] == nil {
			d.details[base] = make(map[string]map[string][]H)
		}
	}
}

func (d LeaseDocument[H]) Record(h H, r *Receipt, relay string, pending, queued bool) {
	if r == nil {
		return
	}
	d.live[r] = true
	r.mu.Lock()
	defer r.mu.Unlock()
	base, receiver, confirmed := r.base, r.receiver, r.confirmed
	if r.cursor[0] != 0 {
		if d.scans[base] == nil {
			d.scans[base] = make(map[string][2]int)
		}
		d.scans[base][relay] = r.cursor
	}
	if r.generation != 0 {
		if d.wakes[base] == nil {
			d.wakes[base] = make(map[string]uint64)
		}
		d.wakes[base][relay] = r.generation
	}
	// Confirmation and the closed input it unlocks must survive together.
	// Keep the live receipt until its callbacks run in this process.
	if confirmed {
		generation := r.generation
		for _, end := range r.ends {
			if !end.verified || end.session != receiver || end.generation != generation {
				continue
			}
			if !end.retain {
				d.successor(base, relay, 0)
				break
			}
			generation++
			d.successor(base, relay, generation)
		}
	} else if queued && !r.attempt.IsZero() {
		if d.attempts[base] == nil {
			d.attempts[base] = make(map[string]time.Time)
		}
		d.attempts[base][relay] = r.attempt
	}
	phase := "active"
	if queued {
		phase = "queued"
	} else if pending {
		phase = "pending"
	}
	if !confirmed {
		phase += "_sending"
	}
	if d.details[base] == nil {
		d.details[base] = make(map[string]map[string][]H)
	}
	if d.details[base][phase] == nil {
		d.details[base][phase] = make(map[string][]H)
	}
	byReceiver := d.details[base][phase]
	byReceiver[receiver] = append(byReceiver[receiver], h)
}

func (d LeaseDocument[H]) Committed(t *Retirements) {
	t.delivered = d.delivered
	t.Commit(d.live)
}

func (d LeaseDocument[H]) MarshalJSON() ([]byte, error) {
	records := make(map[string]json.RawMessage)
	for base, h := range d.aggregate {
		encoded, err := json.Marshal(h)
		if err != nil {
			return nil, err
		}
		records[base] = encoded
	}
	for base, detail := range d.details {
		entry := make(map[string]json.RawMessage)
		if raw, ok := records[base]; ok {
			if err := json.Unmarshal(raw, &entry); err != nil {
				return nil, err
			}
		}
		leases, err := json.Marshal(detail)
		if err != nil {
			return nil, err
		}
		entry["leases"] = leases
		for name, value := range map[string]any{
			"lease_attempts": d.attempts[base], "lease_next": d.next[base], "lease_wakes": d.wakes[base], "lease_scans": d.scans[base], "lease_delivered": d.delivered[base],
		} {
			raw, err := json.Marshal(value)
			if err != nil {
				return nil, err
			}
			if string(raw) != "null" {
				entry[name] = raw
			}
		}
		encoded, err := json.Marshal(entry)
		if err != nil {
			return nil, err
		}
		records[base] = encoded
	}
	return json.Marshal(records)
}

func (d *LeaseDocument[H]) UnmarshalJSON(data []byte) error {
	var records map[string]map[string]json.RawMessage
	if err := json.Unmarshal(data, &records); err != nil {
		return err
	}
	*d = NewLeaseDocument(make(map[string]H))
	if err := json.Unmarshal(data, &d.aggregate); err != nil {
		return err
	}
	for base, entry := range records {
		if raw := entry["leases"]; raw != nil {
			var detail map[string]map[string][]H
			if err := json.Unmarshal(raw, &detail); err != nil {
				return err
			}
			d.details[base] = detail
			if err := decodeLeaseMap(entry, base, "lease_attempts", d.attempts); err != nil {
				return err
			}
			if err := decodeLeaseMap(entry, base, "lease_wakes", d.wakes); err != nil {
				return err
			}
			if err := decodeLeaseMap(entry, base, "lease_next", d.next); err != nil {
				return err
			}
			if err := decodeLeaseMap(entry, base, "lease_scans", d.scans); err != nil {
				return err
			}
			if err := decodeLeaseMap(entry, base, "lease_delivered", d.delivered); err != nil {
				return err
			}
			if entry["at"] == nil {
				delete(d.aggregate, base)
			}
		}
	}
	return nil
}

func decodeLeaseMap[V any](entry map[string]json.RawMessage, base, key string, dst map[string]map[string]V) error {
	if raw := entry[key]; raw != nil {
		var values map[string]V
		if err := json.Unmarshal(raw, &values); err != nil {
			return err
		}
		dst[base] = values
	}
	return nil
}

func (d LeaseDocument[H]) Compact(rebuild func(string)) {
	for base := range d.next {
		rebuild(base)
	}
}

func (d LeaseDocument[H]) Restore(identity func(H) string, install func(string, H, *Receipt, bool, bool)) map[string]H {
	for base, detail := range d.details {
		for phase, byReceiver := range detail {
			confirmed := phase == "active" || phase == "pending" || phase == "queued"
			queued := phase == "queued" || phase == "queued_sending"
			pending := queued || phase == "pending" || phase == "pending_sending"
			for receiver, list := range byReceiver {
				for _, h := range list {
					id := identity(h)
					r := Sending(base, d.attempts[base][id])
					r.cursor = d.scans[base][id]
					r.generation = d.wakes[base][id]
					if next, ok := d.next[base][id]; ok {
						if next == 0 {
							continue
						}
						r.generation = next
					}
					d.live[r] = true
					r.accepted = queued
					r.receiver, r.confirmed, r.restored = receiver, confirmed, !confirmed
					if confirmed {
						r.Confirm(receiver)
					}
					install(base, h, r, pending, queued)
				}
			}
		}
	}
	if d.aggregate == nil {
		return make(map[string]H)
	}
	return d.aggregate
}

// Observations keep lease identity even when an installation moves between
// the active set and the queue. The manager records them before any waits.
type Observations[H any] struct{ leases []observedLease[H] }
type observedLease[H any] struct {
	receipt        *Receipt
	machine, relay string
	installed      time.Time
	generation     uint64
	promised       map[string]uint64
	hold           H
}

func (o *Observations[H]) Include(h H, receipt *Receipt, machine, relay string, installed time.Time) {
	if receipt != nil {
		receipt.mu.Lock()
		defer receipt.mu.Unlock()
		var promised map[string]uint64
		for _, end := range receipt.ends {
			if end.retain {
				if promised == nil {
					promised = make(map[string]uint64)
				}
				promised[end.session] = end.generation + 1
			}
		}
		o.leases = append(o.leases, observedLease[H]{
			receipt: receipt, machine: machine, relay: relay, installed: installed, hold: h,
			generation: receipt.generation, promised: promised,
		})
	}
}

// Recover reconnects a persisted dispatch to its durable queue, or lets
// complete transcript evidence replace a sender lost during restart.
func (o Observations[H]) Recover(lookup func(base, id string, hold H) (present, known bool), check func(string, string, string, H)) {
	for _, lease := range o.leases {
		r := lease.receipt
		r.mu.Lock()
		restored := r.restored && !r.confirmed
		base, receiver := r.base, cmp.Or(r.receiver, r.base)
		r.mu.Unlock()
		if !restored {
			continue
		}
		present, known := lookup(base, lease.relay, lease.hold)
		if !known {
			continue
		}
		if !present {
			check(base, lease.machine, receiver, lease.hold)
		}
	}
}

// match uses only the observation at this edge, including when the first
// complete page becomes available after dispatch. A promise names the
// generation to compare, never authority to create it.
func (l observedLease[H]) match(session, relay string, kind int) (uint64, bool) {
	if kind == supervisepure.WakeInput || kind == supervisepure.UnknownInput {
		expected := max(l.generation, l.promised[session])
		return expected, kind == supervisepure.WakeInput && expected != 0
	}
	return l.generation, relay != "" && relay == l.relay
}

// ResolveEnd trusts the machine at dispatch and the original observation
// cutoff captured by read. Before the node replies the receiver is unknown.
// An early fork must prove the delivery and await the same installation.
func ResolveEnd[H, T any](o Observations[H], machine, session, key string, same func(string, string) bool,
	read func(string) (string, int), take func(string, H, uint64, bool) T, discard func(string, H, uint64), reconnect func(string, H), startupAfter time.Time, continuing bool) (T, *Result[T]) {
	var zero T
	var candidate observedLease[H]
	var relay string
	var kind int
	var checked, direct, recoverHead bool
	for _, lease := range o.leases {
		r := lease.receipt
		if !same(lease.machine, machine) {
			continue
		}
		r.mu.Lock()
		receiver, confirmed := r.receiver, r.confirmed
		restored := r.restored && !confirmed
		r.mu.Unlock()
		legacy := confirmed && receiver == ""
		if receiver != "" && receiver != session || legacy && (key != r.base || lease.relay == "" && session != r.base) {
			continue
		}
		if !checked {
			relay, kind = read(lease.machine)
			checked = true
		}
		held := lease.generation != 0
		_, match := lease.match(session, relay, kind)
		if legacy && lease.relay == "" {
			opening := kind == supervisepure.StartupInput || kind == supervisepure.InterruptedInput && relay == ""
			match = held && kind == supervisepure.WakeInput || !held && opening && !lease.installed.Before(startupAfter)
		}
		if !match && (kind != supervisepure.UnknownInput || confirmed || restored) {
			if held && (kind == supervisepure.OrdinaryInput || kind == supervisepure.RelayInput) {
				discard(r.base, lease.hold, lease.generation)
			}
			continue
		}
		if lease.installed.After(candidate.installed) {
			candidate, direct, recoverHead = lease, legacy, restored
		}
	}
	r := candidate.receipt
	if r == nil {
		return zero, nil
	}
	if direct {
		return take(r.base, candidate.hold, candidate.generation, kind == supervisepure.InterruptedInput), nil
	}
	result := new(Result[T])
	generation, verified := candidate.match(session, relay, kind)
	pending := pendingEnd{session: session, generation: generation, verified: verified, retain: continuing && kind != supervisepure.InterruptedInput}
	pending.consume = func(owner string) func() {
		var value T
		if owner == session {
			if kind == supervisepure.UnknownInput {
				relay, kind = read(candidate.machine)
			}
			if expected, ok := candidate.match(session, relay, kind); ok {
				value = take(r.base, candidate.hold, expected, kind == supervisepure.InterruptedInput)
			}
		}
		return func() { result.Complete(value) }
	}
	r.mu.Lock()
	ready := r.published && !r.draining
	if !ready {
		r.ends = append(r.ends, pending)
	}
	owner := r.receiver
	r.mu.Unlock()
	if ready {
		notify := pending.consume(owner)
		notify()
	} else if recoverHead {
		reconnect(r.base, candidate.hold)
	}
	result.mu.Lock()
	defer result.mu.Unlock()
	if result.done {
		return result.value, nil
	}
	return zero, result
}

// Track only the receipts represented by the last successful write. Removal
// via pruning, explicit cancellation and replacement has the same semantics.
type Retirements struct {
	live               map[*Receipt]bool
	removed            []*Receipt
	delivered          map[string]map[string]bool
	pending, committed []func()
}

func (t *Retirements) Commit(next map[*Receipt]bool) {
	for r := range t.live {
		if next[r] {
			continue
		}
		if _, _, confirmed := r.Route(); !confirmed {
			t.removed = append(t.removed, r)
		}
	}
	t.live = next
	t.committed = append(t.committed, t.pending...)
	t.pending = nil
}

func (t *Retirements) Unlock(mu *sync.Mutex) {
	removed, callbacks := t.removed, t.committed
	t.removed, t.committed = nil, nil
	mu.Unlock()
	for _, r := range removed {
		r.Confirm("")
	}
	for _, f := range callbacks {
		f()
	}
}

// AfterCommit releases results only after a successful whole-document write.
func (t *Retirements) AfterCommit(f func()) { t.pending = append(t.pending, f) }

// Remember an acknowledged head until its independent queue commit succeeds.
func (t *Retirements) Remember(base, id string) {
	if t.delivered == nil {
		t.delivered = make(map[string]map[string]bool)
	}
	if t.delivered[base] == nil {
		t.delivered[base] = make(map[string]bool)
	}
	t.delivered[base][id] = true
}

func (t *Retirements) Delivered(base, id string) bool { return t.delivered[base][id] }

func (t *Retirements) Forget(base, id string) bool {
	if !t.Delivered(base, id) {
		return false
	}
	delete(t.delivered[base], id)
	if len(t.delivered[base]) == 0 {
		delete(t.delivered, base)
	}
	return true
}

// Outstanding returns a stable copy for reconciliation outside the manager lock.
func (t *Retirements) Outstanding() [][2]string {
	var out [][2]string
	for base, ids := range t.delivered {
		for id := range ids {
			out = append(out, [2]string{base, id})
		}
	}
	return out
}
